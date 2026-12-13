package backtest

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/measure"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/testkit"
)

func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldP, oldD := cclog.ProjectsDir, cclog.DataDir
	cclog.ProjectsDir, cclog.DataDir = filepath.Join(dir, "projects"), filepath.Join(dir, "data")
	t.Cleanup(func() { cclog.ProjectsDir, cclog.DataDir = oldP, oldD })
	return cclog.ProjectsDir
}

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// requests writes n typed requests of three tool calls each into one transcript.
func requests(tr *testkit.Transcript, n int) {
	ctx := int64(20_000)
	for i := range n {
		tr.Human("fix the thing "+strings.Repeat("x", i%3), 60, true, false)
		for _, name := range []string{"Read", "Edit", "Bash"} {
			in := testkit.Obj{"file_path": "a.py"}
			switch name {
			case "Edit":
				in = testkit.Obj{"new_string": "x\ny"}
			case "Bash":
				in = testkit.Obj{"command": "python run.py"}
			}
			tool := tr.Tool(name, in)
			tr.TurnWith(testkit.TurnOpts{Dur: 5, Ctx: ctx, Out: 200}, tool)
			tr.ResultWith(tool, testkit.ResultOpts{Gap: 2})
			ctx += 500
		}
	}
}

func TestSpeedFactorsNeedEnoughRequestsAndThinLongLists(t *testing.T) {
	few := make([]Row, MinFactors-1)
	for i := range few {
		few[i] = Row{Actual: 1, P50: 1}
	}
	if SpeedFactors(few) != nil {
		t.Error("a spread from too few requests must be nil")
	}
	var rows []Row
	for i := range 500 { // 500 small requests, factors 0.001 .. 0.5; 25 mid requests, factor 2; 3 long
		rows = append(rows, Row{Actual: float64(i+1) / 1000, P50: 1})
	}
	for range 25 {
		rows = append(rows, Row{Actual: 20, P50: 10})
	}
	for range 3 {
		rows = append(rows, Row{Actual: 90, P50: 30})
	}
	sf := SpeedFactors(rows)
	if sf == nil || sf.N != 528 || len(sf.Bands) != 3 {
		t.Fatalf("%+v", sf)
	}
	small, mid, long := sf.Bands[0], sf.Bands[1], sf.Bands[2]
	if len(small.Factors) != rates.MaxSamples || small.MaxP50 == nil || *small.MaxP50 != 5 {
		t.Errorf("small band: %d factors, max %v", len(small.Factors), small.MaxP50)
	}
	if small.Factors[0] != 0.001 || small.Factors[len(small.Factors)-1] != 0.5 { // thinning keeps both ends
		t.Errorf("small band ends %v .. %v", small.Factors[0], small.Factors[len(small.Factors)-1])
	}
	if len(mid.Factors) != 25 || mid.Factors[0] != 2 || *mid.MaxP50 != 20 {
		t.Errorf("mid band: %v", mid)
	}
	if long.MaxP50 != nil || len(long.Factors) != rates.MaxSamples { // 3 < 20 requests: it borrows all factors
		t.Errorf("long band: max %v, %d factors", long.MaxP50, len(long.Factors))
	}
}

func TestSummaryByHand(t *testing.T) {
	rows := []Row{
		{Actual: 1, P10: 0.5, P50: 1, P90: 2},   // inside, error 0
		{Actual: 4, P10: 1, P50: 2, P90: 3},     // above, error 0.5
		{Actual: 1, P10: 2, P50: 3, P90: 4},     // below, error 2
		{Actual: 3, P10: 1, P50: 2.4, P90: 3.5}, // inside, error 0.2
	}
	got := Summary(rows)
	// inside 2/4 = 50%, below 1/4, above 1/4; errors 0, .5, 2, .2 -> median .35; actual/P50 1, 2, .333, 1.25 -> 1.125
	for _, want := range []string{"n=   4", "inside P10-P90   50% (below 25%, above 25%)", "median P50 error   35%", "median actual/P50 1.12"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q not in %q", want, got)
		}
	}
}

func TestRequestInputUsesTheRealCalls(t *testing.T) {
	a := &measure.Actual{Counts: measure.Counts{Reads: 3, Searches: 1, Edits: 2, WriteLines: 40},
		Runs: map[string]int{"go test": 2}, RunOrder: []string{"go test"}, Tools: map[string]int{"WebFetch": 1},
		Background: map[string]int{"npm run build": 1}, BackgroundCommands: []string{"npm run build", "go test"},
		FirstCtx: 30000, Effort: "high"}
	in := RequestInput(a)
	sc := in.Scenarios[0]
	if sc.Reads.Likely != 3 || sc.Edits.Likely != 2 || sc.WriteLines.Likely != 40 || sc.FixLoops.Likely != 0 {
		t.Errorf("%+v", sc)
	}
	if sc.Runs["go test"].Likely != 2 || sc.Tools["WebFetch"].Likely != 1 || sc.Background["npm run build"].Likely != 1 {
		t.Errorf("%+v", sc)
	}
	if len(in.Commands) != 2 || in.Commands[0].Cmd != "go test" || in.Commands[1].Cmd != "npm run build" {
		t.Errorf("declared commands %+v", in.Commands)
	}
	if in.StartContextTokens == nil || *in.StartContextTokens != 30000 || in.WorkerEffort != "high" {
		t.Errorf("ctx/effort: %v %q", in.StartContextTokens, in.WorkerEffort)
	}
}

func TestRunTestsOnTheNewestRequestsWithRatesFromTheOlderOnes(t *testing.T) {
	projects := isolate(t)
	start := now() - 30000
	tr := testkit.New(start)
	requests(tr, 90)
	tr.Write(filepath.Join(projects, "p", "s.jsonl"), false)

	res, err := Run(Options{Holdout: 0.2, Workers: 2, Parser: cclog.DefaultOptions()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 1 || len(res.Plain) < 10 || len(res.Plain) > 20 {
		t.Fatalf("files %d, test rows %d", res.Files, len(res.Plain))
	}
	if res.Spread == nil || res.Spread.N != res.TrainRequests || res.TrainRequests < 60 {
		t.Fatalf("spread %+v, train %d", res.Spread, res.TrainRequests)
	}
	if len(res.WithSpread) != len(res.Plain) {
		t.Errorf("rows %d vs %d", len(res.WithSpread), len(res.Plain))
	}
	// Every request is the same size, so the model is nearly exact and nothing may be wildly off.
	for _, r := range res.WithSpread {
		if r.P50 <= 0 || r.Actual <= 0 || r.Actual/r.P50 > 3 || r.Actual/r.P50 < 0.3 {
			t.Errorf("row off: %+v", r)
		}
	}
	// The split is the start of the newest 20% of requests: no test row may predate it.
	if res.Split < start || res.Split > now() {
		t.Errorf("split %v", res.Split)
	}
	// Same input, same numbers (the simulation is seeded).
	again, _ := Run(Options{Holdout: 0.2, Workers: 3, Parser: cclog.DefaultOptions(), Now: 0, Split: res.Split})
	if len(again.Plain) != len(res.Plain) || again.Plain[0].P50 != res.Plain[0].P50 {
		t.Errorf("second run differs: %v vs %v", again.Plain[0], res.Plain[0])
	}
}

func TestRunRollingCutsConsecutiveWindows(t *testing.T) {
	projects := isolate(t)
	tr := testkit.New(now() - 40000)
	requests(tr, 120)
	tr.Write(filepath.Join(projects, "p", "s.jsonl"), false)

	folds, err := RunRolling(Options{Workers: 2, Parser: cclog.DefaultOptions()}, 2, 0.4)
	if err != nil {
		t.Fatal(err)
	}
	if len(folds) != 2 || folds[0].Split >= folds[1].Split {
		t.Fatalf("folds %+v", folds)
	}
	total := len(folds[0].Plain) + len(folds[1].Plain)
	if total < 40 || total > 50 { // 40% of 120 requests
		t.Errorf("tested %d requests, want about 48", total)
	}
	if folds[1].TrainRequests <= folds[0].TrainRequests {
		t.Errorf("a later fold must learn from more requests: %d then %d", folds[0].TrainRequests, folds[1].TrainRequests)
	}
	if _, err := RunRolling(Options{Workers: 2, Parser: cclog.DefaultOptions()}, 20, 0.4); err == nil {
		t.Error("too many folds for the history must be an error")
	}
}

func TestFinalModelIsTheRegressionThroughTheSimulationPath(t *testing.T) {
	projects := isolate(t)
	tr := testkit.New(now() - 60000)
	requests(tr, 220)
	tr.Write(filepath.Join(projects, "p", "s.jsonl"), false)

	res, err := Run(Options{Holdout: 0.2, Workers: 2, Parser: cclog.DefaultOptions()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Regression == nil || len(res.Final) != len(res.Plain) || len(res.Final) == 0 {
		t.Fatalf("regression %v, final %d, plain %d", res.Regression, len(res.Final), len(res.Plain))
	}
	if !res.Regression.UseSim || len(res.Regression.Residuals) == 0 {
		t.Errorf("%+v", res.Regression)
	}
	// All requests look alike, so the fitted model must land close to the real minutes.
	for _, r := range res.Final {
		if r.Actual/r.P50 > 1.6 || r.Actual/r.P50 < 0.6 {
			t.Errorf("row off: actual %.2f vs P50 %.2f", r.Actual, r.P50)
		}
	}
}

func TestBakeoffScoresEveryModelAndAppliesTheRule(t *testing.T) {
	projects := isolate(t)
	tr := testkit.New(now() - 80000)
	requests(tr, 400)
	tr.Write(filepath.Join(projects, "p", "s.jsonl"), false)

	folds, err := RunRolling(Options{Workers: 2, Parser: cclog.DefaultOptions()}, 2, 0.4)
	if err != nil {
		t.Fatal(err)
	}
	table, skipped := Bakeoff(folds)
	if len(skipped) != 0 {
		t.Errorf("skipped: %v", skipped)
	}
	for _, name := range []string{"M0a per-call simulation only", "M0 per-call simulation x speed spread (control)", FinalName,
		"M1 baseline x ratio quantiles", "M2 log-linear regression + residual quantiles", "M6 M2f + the per-call simulation as a feature"} {
		if len(table.Preds[name]) == 0 {
			t.Errorf("no predictions for %q", name)
		}
	}
	control := ScoreOf(OnBaseline(table.Preds["M0 per-call simulation x speed spread (control)"]))
	final := ScoreOf(OnBaseline(table.Preds[FinalName]))
	// Every request is identical, so every model is nearly exact (and its interval has almost no width).
	if final.N == 0 || control.N != final.N || final.P50Error > 0.05 || control.P50Error > 0.05 {
		t.Errorf("control %+v final %+v", control, final)
	}
	v := Judge(Score{Interval: 1, Inside: 0.8, P50Error: 0.3, BaselineError: 0.4}, Score{Interval: 2})
	if !v.Accepted() {
		t.Errorf("a better, well calibrated model must be accepted: %+v", v)
	}
	v = Judge(Score{Interval: 1, Inside: 0.7, P50Error: 0.3, BaselineError: 0.4}, Score{Interval: 2})
	if v.Accepted() || v.InsideOK {
		t.Errorf("70%% inside must be rejected: %+v", v)
	}
	v = Judge(Score{Interval: 1, Inside: 0.8, P50Error: 0.5, BaselineError: 0.4}, Score{Interval: 2})
	if v.Accepted() || v.BeatsBaseline {
		t.Errorf("a P50 worse than the baseline must be rejected: %+v", v)
	}
}

func TestPairedGainIsPositiveWhenTheModelScoresLower(t *testing.T) {
	a, b, c := &measure.Actual{}, &measure.Actual{}, &measure.Actual{}
	model := map[*measure.Actual]float64{a: 1, b: 1.5, c: 2}
	control := map[*measure.Actual]float64{a: 2, b: 2.5, c: 3}
	g, half, n := PairedGain(model, control)
	if n != 3 || g != 1 || half != 0 {
		t.Errorf("gain %v +-%v over %d", g, half, n)
	}
}

func TestReportPrintsBandsBaselineAndWorst(t *testing.T) {
	var out strings.Builder
	w := func(f string, a ...any) {
		out.WriteString(strings.TrimSpace(strings.ReplaceAll(sprintf(f, a...), "\n", " | ")) + "\n")
	}
	one := 1.0
	rows := []Row{{Actual: 1, P10: 0.5, P50: 1, P90: 2, Baseline: &one, Session: "abc", Text: "hello"},
		{Actual: 30, P10: 5, P50: 8, P90: 12, Baseline: &one, Session: "def", Effort: "high", Text: "big"}}
	Report(w, rows, 1)
	got := out.String()
	for _, want := range []string{"all", "P50 < 5 min", "P50 5-20 min", "Simple baseline", "closer than the baseline in 1/2", "miss: actual   30.0 vs P50    8.0 min | def high | big"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q not in\n%s", want, got)
		}
	}
	if strings.Contains(got, "> 20 min") {
		t.Errorf("an empty band must not print:\n%s", got)
	}
}

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }
