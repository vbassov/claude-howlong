package estimate

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/store"
	"claude-howlong/internal/testkit"
)

func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldP, oldD := cclog.ProjectsDir, cclog.DataDir
	cclog.ProjectsDir, cclog.DataDir = filepath.Join(dir, "projects"), filepath.Join(dir, "data")
	t.Cleanup(func() { store.Reset(); cclog.ProjectsDir, cclog.DataDir = oldP, oldD })
	if err := os.MkdirAll(cclog.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return cclog.DataDir
}

// seedScored stores scored rows the way the Stop hook does.
func seedScored(t *testing.T, rows ...Scored) {
	t.Helper()
	db, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	err = db.UpdateActuals(func(a *store.ActualRows) error {
		for i, r := range rows {
			b, _ := json.Marshal(r)
			if err := a.Put(fmt.Sprintf("E%03d", i), "final", b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func fp(v float64) *float64 { return &v }

func rep(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// writeRates stores rates simple enough to compute by hand: the scenario below takes 84 s = 1.4 min.
func writeRates(t *testing.T) {
	t.Helper()
	mr := &rates.ModelRates{Turns: 100, MedianTurnSeconds: fp(10),
		TurnSecondsByCtx:   map[string][]float64{"0": rep(10, 20), "25000": rep(20, 20)},
		MedianOutputTokens: fp(500), TokensPerSecond: fp(100), TokensPerWrittenLine: fp(10),
		StartContextTokens: fp(20000), ContextGrowthPerTurn: fp(1000), CallsPerTurn: 1, SecondsPerCall: fp(15)}
	tool := func(v float64) rates.ToolRates { return rates.ToolRates{N: 5, Median: fp(v), Samples: rep(v, 5)} }
	r := &rates.Rates{BucketTokens: 25000, Generated: "2026-01-01T00:00:00", Models: map[string]*rates.ModelRates{"claude-test": mr},
		Tools:        map[string]rates.ToolRates{"Read": tool(1), "Grep": tool(0.5), "Edit": tool(2)},
		Commands:     map[string]map[string][]float64{"*": {"python run.py": rep(30, 3)}},
		FixLoopCalls: rates.FixLoops{N: 10, Median: fp(2)}}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(cclog.DataDir, "rates.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeEffortRates is writeRates for the model of the synthetic transcripts, with turn times per effort:
// max 20 s, high 5 s, everything pooled 10 s (the scenario "2 reads" is 3 turns + 2 s of reads).
func writeEffortRates(t *testing.T) {
	t.Helper()
	by := func(v float64) rates.EffortRates {
		return rates.EffortRates{Turns: 40, MedianTurnSeconds: fp(v), TurnSecondsByCtx: map[string][]float64{"0": rep(v, 20), "25000": rep(v, 20)}}
	}
	mr := &rates.ModelRates{Turns: 100, MedianTurnSeconds: fp(10),
		TurnSecondsByCtx:   map[string][]float64{"0": rep(10, 20), "25000": rep(10, 20)},
		ByEffort:           map[string]rates.EffortRates{"max": by(20), "high": by(5)},
		StartContextTokens: fp(20000), ContextGrowthPerTurn: fp(1000), CallsPerTurn: 1, SecondsPerCall: fp(15)}
	r := &rates.Rates{BucketTokens: 25000, Models: map[string]*rates.ModelRates{testkit.Model: mr},
		Tools:        map[string]rates.ToolRates{"Read": {N: 5, Median: fp(1), Samples: rep(1, 5)}},
		FixLoopCalls: rates.FixLoops{N: 10, Median: fp(2)}}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(cclog.DataDir, "rates.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeSession stores a session of the demo project whose newest model turn has this effort and context.
func writeSession(t *testing.T, name, effort string, ctx int64, age time.Duration) {
	t.Helper()
	tr := testkit.New(float64(time.Now().Add(-time.Hour).Unix()))
	tr.Human("go", 1, true, false)
	for range 2 {
		read := tr.Tool("Read", testkit.Obj{"file_path": "a.py"})
		tr.TurnWith(testkit.TurnOpts{Dur: 5, Effort: effort, Ctx: ctx}, read)
		tr.Result(read)
	}
	path := tr.Write(filepath.Join(cclog.ProjectsDir, "C--Work-demo", name), false)
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func TestEstimateUsesTheAskingSession(t *testing.T) {
	isolate(t)
	writeEffortRates(t)
	writeSession(t, "old.jsonl", "high", 10000, 500*time.Second)
	writeSession(t, "new.jsonl", "max", 10000, 10*time.Second)
	res, err := Run([]byte(`{"task":"t","project":"/c/Work/demo","scenarios":[{"reads":2}]}`), clock)
	if err != nil {
		t.Fatal(err)
	}
	if res.Record.Model != testkit.Model || res.Record.Effort != "max" || !strings.Contains(res.Text, "at effort max") {
		t.Errorf("model %q effort %q\n%s", res.Record.Model, res.Record.Effort, res.Text)
	}
	if want := round2((3*20 + 2) / 60.0); res.Record.P50 != want {
		t.Errorf("p50 %v, want %v", res.Record.P50, want)
	}
}

func TestExplicitWorkerSettingsWin(t *testing.T) {
	isolate(t)
	writeEffortRates(t)
	writeSession(t, "s.jsonl", "max", 10000, 0)
	res, err := Run([]byte(`{"project":"/c/Work/demo","worker_model":"test","worker_effort":"high","scenarios":[{"reads":2}]}`), clock)
	if err != nil {
		t.Fatal(err)
	}
	if res.Record.Effort != "high" || res.Record.P50 != round2((3*5+2)/60.0) {
		t.Errorf("effort %q p50 %v", res.Record.Effort, res.Record.P50)
	}
}

func TestWorkerContinuesWithTheAskingSessionsContext(t *testing.T) {
	isolate(t)
	writeEffortRates(t)
	writeSession(t, "s.jsonl", "max", 300_000, 0)
	for name, c := range map[string]struct {
		extra string
		want  any
	}{"session context": {``, 300000.0}, "fresh worker": {`,"fresh_worker":true`, nil}, "explicit": {`,"start_context_tokens":5`, 5.0}} {
		res, err := Run([]byte(`{"project":"/c/Work/demo","scenarios":[{"reads":1}]`+c.extra+`}`), clock)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Record.Counts["start_context_tokens"]; got != c.want {
			t.Errorf("%s: start_context_tokens %v, want %v", name, got, c.want)
		}
	}
}

func row(actual, p50, low, high float64, rawNumbers bool) Scored {
	s := Scored{ActiveMin: &actual, P10: p50 * low, P50: p50, P90: p50 * high}
	if rawNumbers {
		s.RawP10, s.RawP50, s.RawP90 = fp(p50*low), fp(p50), fp(p50*high)
	}
	return s
}

func rows(n int, s Scored) []Scored {
	out := make([]Scored, n)
	for i := range out {
		out[i] = s
	}
	return out
}

func TestNeedsTenScoredEstimates(t *testing.T) {
	if Learn(rows(MinScored-1, row(2, 1, 0.5, 2, true))) != nil {
		t.Error("a correction from fewer than ten rows")
	}
}

func TestConsistentUnderestimateShiftsWithoutWidening(t *testing.T) {
	c := Learn(rows(12, row(2, 1, 0.5, 2, true)))
	if c == nil || c.N != 12 || c.Shift != 2 || c.Width != 0.5 {
		t.Errorf("%+v", c)
	}
}

func TestScatteredResultsWidenJustEnough(t *testing.T) {
	// real = 1x or 4x the prediction -> shift 2.5; needs w*ln2 >= ln(2.5) -> w = 1.35 (the first step >= 1.32)
	var in []Scored
	for range 6 {
		in = append(in, row(1, 1, 0.5, 2, true), row(4, 1, 0.5, 2, true))
	}
	c := Learn(in)
	if c == nil || c.Shift != 2.5 || c.Width != 1.35 {
		t.Errorf("%+v", c)
	}
}

func TestOnlyTheNewestTwentyCount(t *testing.T) {
	in := append(rows(30, row(50, 1, 0.5, 2, true)), rows(RecentScored, row(2, 1, 0.5, 2, true))...)
	if c := Learn(in); c == nil || c.Shift != 2 {
		t.Errorf("%+v", c)
	}
}

func TestRowsWithoutRawNumbersUseTheShownOnes(t *testing.T) {
	if c := Learn(rows(10, row(3, 1, 0.5, 2, false))); c == nil || c.Shift != 3 {
		t.Errorf("%+v", c)
	}
}

func TestOpenAndInvalidRowsAreNotLearnedFrom(t *testing.T) {
	open := row(2, 1, 0.5, 2, true)
	open.Status = "open"
	if Learn(rows(12, open)) != nil {
		t.Error("open rows must not count")
	}
	bad := row(2, 1, 0.5, 2, true)
	bad.Status = "invalid"
	if TrackRecord(rows(3, bad)) != "no scored estimates yet" {
		t.Error("invalid rows must not count")
	}
	unscored := Scored{Status: "unscored", P50: 1}
	if unscored.IsFinal() {
		t.Error("a row without minutes is not final")
	}
}

func TestCorrectedRange(t *testing.T) {
	p10, p50, p90 := Correction{Shift: 1.5, Width: 2}.Apply(1, 2, 4)
	if math.Abs(p50-3) > 1e-9 || math.Abs(p10-3*math.Exp(-2*math.Log(2))) > 1e-9 || math.Abs(p90-3*math.Exp(2*math.Log(2))) > 1e-9 {
		t.Errorf("%v %v %v", p10, p50, p90)
	}
}

func TestTrackRecord(t *testing.T) {
	if got := TrackRecord(nil); got != "no scored estimates yet" {
		t.Error(got)
	}
	in := []Scored{row(1, 1, 0.5, 2, true), row(9, 1, 0.5, 2, true), row(0.6, 1, 0.5, 2, true)}
	if got := TrackRecord(in); got != "2 of 3 past estimates landed inside their range" {
		t.Error(got)
	}
}

const counts = `{"task":"t","worker_model":"test","scenarios":[{"reads":2,"edits":1,"runs":{"python run.py":1}}],` +
	`"commands":[{"cmd":"python run.py"}]}`

var clock = time.Date(2026, 3, 4, 5, 6, 7, 0, time.Local)

// lastRecord is the newest stored estimate, as the plain JSON object it was saved as.
func lastRecord(t *testing.T) map[string]any {
	t.Helper()
	db, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	all, err := db.Estimates()
	if err != nil || len(all) == 0 {
		t.Fatalf("no stored estimate: %v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(all[len(all)-1], &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestEstimatePrintsAndLogsCorrectedAndRawNumbers(t *testing.T) {
	isolate(t)
	writeRates(t)
	seedScored(t, rows(12, row(2, 1, 0.5, 2, true))...)

	res, err := Run([]byte(counts), clock)
	if err != nil {
		t.Fatal(err)
	}
	rec := lastRecord(t)
	if rec["raw_p50"] != 1.4 || rec["p50"] != 2.8 || rec["correction"].(map[string]any)["n"] != 12.0 {
		t.Errorf("record %v", rec)
	}
	for _, want := range []string{"P50 2.8 min", "Corrected from the last 12 scored estimates", "Track record: 12 of 12 past estimates landed inside their range.",
		"Estimate E20260304-050607-", "rates from 2026-01-01T00:00:00", "Time excludes human waits"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("missing %q in\n%s", want, res.Text)
		}
	}
	if rec["task"] != "t" || rec["task_type"] != "other" || rec["worker"] != "session" || rec["model"] != "claude-test" {
		t.Errorf("record fields: %v", rec)
	}
}

func TestNoCorrectionBeforeEnoughScores(t *testing.T) {
	isolate(t)
	writeRates(t)
	res, err := Run([]byte(counts), clock)
	if err != nil {
		t.Fatal(err)
	}
	rec := lastRecord(t)
	if rec["p50"] != 1.4 || rec["raw_p50"] != 1.4 || rec["correction"] != nil {
		t.Errorf("record %v", rec)
	}
	if strings.Contains(res.Text, "Corrected") || !strings.Contains(res.Text, "Track record: no scored estimates yet.") {
		t.Errorf("text:\n%s", res.Text)
	}
	if !strings.Contains(res.Text, "Simple baseline: 4 likely calls x 15.0 s = 1.0 min") ||
		!strings.Contains(res.Text, "By scenario (median): #1 1.4 min (100%)") ||
		!strings.Contains(res.Text, "Median breakdown: 5 model turns 0.8 min | tools 0.1 min | shell commands 0.5 min | long writes 0.0 min") {
		t.Errorf("text:\n%s", res.Text)
	}
}

func TestKnownWaitsAreShiftedOnlyAroundTheFloor(t *testing.T) {
	isolate(t)
	writeRates(t)
	seedScored(t, rows(12, row(2, 1, 0.5, 2, true))...)
	js := `{"worker_model":"test","commands":[{"cmd":"sleep 60","fixed_seconds":60}],"scenarios":[{"reads":2,"runs":{"sleep 60":1}}]}`
	if _, err := Run([]byte(js), clock); err != nil {
		t.Fatal(err)
	}
	rec := lastRecord(t)
	// 1 min of known wait + a modelled part of (raw - 1) min, that part shifted by 2: the wait is not doubled.
	raw, shown := rec["raw_p50"].(float64), rec["p50"].(float64)
	if math.Abs(shown-(1+2*(raw-1))) > 0.011 {
		t.Errorf("raw %v shown %v", raw, shown)
	}
}

func TestAModelNotYetMeasuredStillGetsAnEstimateThatSaysSo(t *testing.T) {
	isolate(t)
	writeRates(t)
	res, err := Run([]byte(`{"worker_model":"claude-sonnet-5-6","scenarios":[{"reads":1}]}`), clock)
	if err != nil {
		t.Fatal(err)
	}
	if res.Record.Model != "claude-test" || res.Record.WantedModel != "claude-sonnet-5-6" ||
		!strings.Contains(res.Text, "Approximate: no measured turns for claude-sonnet-5-6 yet") {
		t.Errorf("model %q wanted %q\n%s", res.Record.Model, res.Record.WantedModel, res.Text)
	}
	if res, err = Run([]byte(`{"worker_model":"claude-test","scenarios":[{"reads":1}]}`), clock); err != nil ||
		res.Record.WantedModel != "" || strings.Contains(res.Text, "Approximate") {
		t.Errorf("a measured model is not approximate: %v", err)
	}
}

func TestWorkerDefaultsToOpusAndAnUnknownNameIsAnError(t *testing.T) {
	isolate(t)
	writeRates(t)
	// no session to copy: "opus", which these rates do not have, so another model stands in and it says so
	if res, err := Run([]byte(`{"scenarios":[{"reads":1}]}`), clock); err != nil || res.Record.WantedModel != "opus" {
		t.Errorf("err %v", err)
	}
	if _, err := Run([]byte(`{"worker_model":"nonsense","scenarios":[{"reads":1}]}`), clock); err == nil ||
		!strings.Contains(err.Error(), "no calibrated model matches 'nonsense'") {
		t.Errorf("err %v", err)
	}
	if _, err := Run([]byte(`[1]`), clock); err == nil {
		t.Error("a JSON array is not counts")
	}
}

func TestMissingRatesAsksForACalibration(t *testing.T) {
	isolate(t)
	if _, err := Run([]byte(counts), clock); err == nil || !strings.Contains(err.Error(), "ate calibrate") {
		t.Errorf("err %v", err)
	}
}

func TestRecordListAndUseAJob(t *testing.T) {
	isolate(t)
	writeRates(t)
	for _, s := range []float64{280, 320} {
		if _, err := RecordJob("full-suite", s); err != nil {
			t.Fatal(err)
		}
	}
	db, _ := store.Open()
	if all, _ := db.Jobs(); len(all) != 2 {
		t.Errorf("%d rows", len(all))
	}
	if got := JobLines(LoadJobs()); len(got) != 1 || !strings.HasPrefix(got[0], "full-suite: n=2 | median 300 s") {
		t.Errorf("%v", got)
	}
	js := `{"task":"t","worker_model":"test","commands":[{"cmd":"full-suite","fallback_seconds":9000}],` +
		`"scenarios":[{"runs":{"full-suite":1}}],"speed_spread":false}`
	res, err := Run([]byte(js), clock)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "MEASURED job 'full-suite' n=2") {
		t.Errorf("text:\n%s", res.Text)
	}
	if res.Record.P90 >= 10 { // minutes, not the 150-minute fallback
		t.Errorf("p90 %v", res.Record.P90)
	}
}

func TestBadJobInputIsRefused(t *testing.T) {
	isolate(t)
	for _, c := range []struct {
		name string
		secs float64
	}{{"x", -5}, {" ", 10}, {"y", 0}} {
		if _, err := RecordJob(c.name, c.secs); err == nil {
			t.Errorf("%q %v accepted", c.name, c.secs)
		}
	}
	if db, _ := store.Open(); db != nil {
		if all, _ := db.Jobs(); len(all) != 0 {
			t.Error("a refused job was stored")
		}
	}
	if got := JobLines(LoadJobs()); len(got) != 1 || !strings.HasPrefix(got[0], "No recorded jobs") {
		t.Errorf("%v", got)
	}
}

func TestOnlyTheNewestRunsOfAJobCount(t *testing.T) {
	isolate(t)
	for i := range RecentJobRuns + 5 {
		if _, err := RecordJob("Suite", float64(100+i)); err != nil {
			t.Fatal(err)
		}
	}
	runs := LoadJobs()["suite"]
	if len(runs) != RecentJobRuns || runs[0] != 105 {
		t.Errorf("%d runs, first %v", len(runs), runs[0])
	}
}
