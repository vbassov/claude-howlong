package rates

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/testkit"
)

const model = testkit.Model

func f(p *float64) float64 {
	if p == nil {
		return math.NaN()
	}
	return *p
}

// workSession is `loops` x (Bash fails -> Read -> Edit -> Bash passes), then `bigWrites` turns writing 40 lines.
func workSession(tr *testkit.Transcript, loops, bigWrites int) *testkit.Transcript {
	tr.Human("go", 1, false, false)
	ctx := int64(20_000)
	type step struct {
		name string
		in   testkit.Obj
		err  bool
	}
	for range loops {
		for _, s := range []step{
			{"Bash", testkit.Obj{"command": "python run.py"}, true},
			{"Read", testkit.Obj{"file_path": "a.py"}, false},
			{"Edit", testkit.Obj{"new_string": "x\ny"}, false},
			{"Bash", testkit.Obj{"command": "python run.py"}, false},
		} {
			tool := tr.Tool(s.name, s.in)
			tr.TurnWith(testkit.TurnOpts{Dur: 5, Ctx: ctx, Out: 200}, tool)
			gap := 1.0
			if s.name == "Bash" {
				gap = 4.0
			}
			tr.ResultWith(tool, testkit.ResultOpts{Gap: gap, Error: s.err})
			ctx += 1000
		}
	}
	for range bigWrites {
		lines := ""
		for i := range 40 {
			if i > 0 {
				lines += "\n"
			}
			lines += "line"
		}
		tool := tr.Tool("Write", testkit.Obj{"content": lines})
		tr.TurnWith(testkit.TurnOpts{Dur: 10, Ctx: ctx, Out: 2000}, tool)
		tr.ResultWith(tool, testkit.ResultOpts{Gap: 1})
		ctx += 1000
	}
	return tr
}

func finish(t *testing.T, trs ...*testkit.Transcript) *Rates {
	t.Helper()
	acc := NewAccumulator()
	ps := cclog.NewParser(cclog.DefaultOptions())
	for _, tr := range trs {
		for _, s := range ps.Parse(tr.Bytes(false)).Streams {
			acc.AddStream(s.CWD, s.Events, s.Name == "main")
		}
	}
	return acc.Finish()
}

func TestModelRates(t *testing.T) {
	m := finish(t, workSession(testkit.New(1_000_000), 5, 5)).Models[model]
	checks := []struct {
		name      string
		got, want float64
	}{
		{"turns", float64(m.Turns), 25},
		{"calls per turn", m.CallsPerTurn, 1},
		{"median turn", f(m.MedianTurnSeconds), 5},
		{"start ctx", f(m.StartContextTokens), 20_000},
		{"growth", f(m.ContextGrowthPerTurn), 1000},
		{"tokens/s", f(m.TokensPerSecond), 200}, // 2000 tokens in 10 s
		{"tokens/line", f(m.TokensPerWrittenLine), 50},
		{"median output", f(m.MedianOutputTokens), 200}, // big writes excluded
		// all-in seconds per call: (20*5 + 5*10 turn s) + (10*4 + 15*1 tool s) over 25 calls
		{"seconds per call", f(m.SecondsPerCall), round((150+55)/25.0, 2)},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	// Big-write turns are left out of the context buckets (timed by output speed instead).
	n := 0
	for _, v := range m.TurnSecondsByCtx {
		n += len(v)
	}
	if n != 20 {
		t.Errorf("bucketed turns = %d, want 20", n)
	}
}

func TestToolsCommandsAndFixLoops(t *testing.T) {
	r := finish(t, workSession(testkit.New(1_000_000), 5, 5))
	if got := r.Tools["Read"]; f(got.Median) != 1 || got.N != 5 {
		t.Errorf("Read = %+v", got)
	}
	if _, ok := r.Tools["Bash"]; ok {
		t.Error("Bash must not be a tool entry")
	}
	four := []float64{4, 4, 4, 4, 4, 4, 4, 4, 4, 4}
	if got := r.Commands["c:/work/demo"]["python run.py"]; !reflect.DeepEqual(got, four) {
		t.Errorf("project command = %v", got)
	}
	if got := r.Commands["*"]["python run.py"]; !reflect.DeepEqual(got, four) {
		t.Errorf("global command = %v", got)
	}
	if r.FixLoopCalls.N != 5 || f(r.FixLoopCalls.Median) != 2 {
		t.Errorf("fix loops = %+v", r.FixLoopCalls)
	}
}

func TestTooFewTurnsDropsModel(t *testing.T) {
	if got := finish(t, workSession(testkit.New(1_000_000), 2, 0)).Models; len(got) != 0 {
		t.Errorf("models = %v", got)
	}
}

func TestHumanToolsSlowQuickToolsAndSyntheticModelIgnored(t *testing.T) {
	tr := workSession(testkit.New(1_000_000), 5, 5)
	ask := tr.Tool("AskUserQuestion", testkit.Obj{"questions": []any{}})
	tr.TurnWith(testkit.TurnOpts{Dur: 2}, ask)
	tr.ResultWith(ask, testkit.ResultOpts{Gap: 300}) // human answer time, never a tool rate
	slow := tr.Tool("Read", testkit.Obj{"file_path": "b.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 2}, slow)
	tr.ResultWith(slow, testkit.ResultOpts{Gap: 120}) // waited on a permission prompt
	tr.TurnWith(testkit.TurnOpts{Dur: 2, Model: "<synthetic>"})
	r := finish(t, tr)
	if _, ok := r.Tools["AskUserQuestion"]; ok {
		t.Error("a human tool must not be a tool entry")
	}
	if r.Tools["Read"].N != 5 {
		t.Errorf("Read n = %d, want 5", r.Tools["Read"].N)
	}
	if len(r.Models) != 1 || r.Models[model] == nil {
		t.Errorf("models = %v", r.Models)
	}
}

func TestStalledTurnNotASample(t *testing.T) {
	tr := workSession(testkit.New(1_000_000), 5, 5)
	tr.TurnWith(testkit.TurnOpts{Dur: cclog.StallSeconds + 1})
	if got := finish(t, tr).Models[model].Turns; got != 25 {
		t.Errorf("turns = %d, want 25", got)
	}
}

func TestSubagentStreamIsNotASessionStartNorABaselineRate(t *testing.T) {
	m := finish(t, workSession(testkit.NewSide(1_000_000, "x"), 5, 5)).Models[model]
	if m.StartContextTokens != nil || m.SecondsPerCall != nil {
		t.Errorf("start=%v per call=%v, want both null", m.StartContextTokens, m.SecondsPerCall)
	}
}

func TestParallelCallsCountTheirSlowestCallOnce(t *testing.T) {
	tr := workSession(testkit.New(1_000_000), 5, 5)
	a := tr.Tool("Read", testkit.Obj{"file_path": "x"})
	b := tr.Tool("Bash", testkit.Obj{"command": "sleep-ish job"})
	tr.TurnWith(testkit.TurnOpts{Dur: 4}, a, b)
	tr.ResultWith(a, testkit.ResultOpts{Gap: 1})
	tr.ResultWith(b, testkit.ResultOpts{Gap: 99}) // ran alongside the Read: 100 s after the call, not 101
	m := finish(t, tr).Models[model]
	if got, want := f(m.SecondsPerCall), round((150+55+4+100)/27.0, 2); got != want {
		t.Errorf("seconds per call = %v, want %v", got, want)
	}
}

func TestBaselineRateIsMedianOverSessions(t *testing.T) {
	fast := workSession(testkit.New(1_000_000), 5, 5)
	slow := workSession(testkit.New(2_000_000), 5, 5)
	slower := workSession(testkit.New(3_000_000), 5, 5)
	for _, c := range []struct {
		tr    *testkit.Transcript
		extra float64
	}{{slow, 500}, {slower, 2000}} { // one long command in the session
		run := c.tr.Tool("Bash", testkit.Obj{"command": "make all"})
		c.tr.TurnWith(testkit.TurnOpts{Dur: 1}, run)
		c.tr.ResultWith(run, testkit.ResultOpts{Gap: c.extra})
	}
	m := finish(t, fast, slow, slower).Models[model]
	if got, want := f(m.SecondsPerCall), round((150+55+1+500)/26.0, 2); got != want { // the middle one
		t.Errorf("seconds per call = %v, want %v", got, want)
	}
}

// Background work: the session spends its launch, the run time is a sample of the command.
func TestBackgroundRunIsASampleButTheSessionSpendsOnlyTheLaunch(t *testing.T) {
	tr := workSession(testkit.New(1_000_000), 5, 5)
	for _, gap := range []float64{0.4, 0.6, 0.8} {
		run := tr.Tool("Bash", testkit.Obj{"command": "npm run build", "run_in_background": true})
		tr.TurnWith(testkit.TurnOpts{Dur: 2}, run)
		tr.ResultWith(run, testkit.ResultOpts{Gap: gap, Text: "Command running in background with ID: b2"})
	}
	r := finish(t, tr)
	if got := f(r.BackgroundLaunchSeconds); got != 0.6 {
		t.Errorf("launch seconds = %v, want 0.6", got)
	}
	if _, ok := r.Commands["*"]["npm run build"]; ok {
		t.Error("a launch with no completion notice is no run-time sample")
	}
	// ... and with a notice it is one: 600 s run, 5 s launch.
	tr2 := testkit.New(1_000_000)
	run := tr2.Tool("Bash", testkit.Obj{"command": "npm run build", "run_in_background": true})
	tr2.TurnWith(testkit.TurnOpts{Dur: 2}, run)
	tr2.ResultWith(run, testkit.ResultOpts{Gap: 5, Text: "Command running in background with ID: b3"})
	tr2.Notification(run, 595)
	acc := NewAccumulator()
	for _, s := range cclog.NewParser(cclog.DefaultOptions()).Parse(tr2.Bytes(false)).Streams {
		acc.AddStream(s.CWD, s.Events, true)
	}
	if got := acc.Commands["*"]["npm run build"]; !reflect.DeepEqual(got, []float64{600}) {
		t.Errorf("run time sample = %v, want [600]", got)
	}
}

func TestThinKeepsAnEvenlySpacedDeterministicSample(t *testing.T) {
	var values []float64
	for i := range 1000 {
		values = append(values, float64((i*7919)%1000)/10) // shuffled 0.0 .. 99.9
	}
	a, b := thin(values), thin(values)
	if len(a) != MaxSamples || !reflect.DeepEqual(a, b) {
		t.Fatalf("len=%d, deterministic=%v", len(a), reflect.DeepEqual(a, b))
	}
	if !sort.Float64sAreSorted(a) || a[0] != 0 || a[len(a)-1] != 99.9 {
		t.Errorf("sample is not the sorted spread of the values: first %v last %v", a[0], a[len(a)-1])
	}
	if got, want := median(a), median(values); math.Abs(got-want) > 0.2 {
		t.Errorf("median of the sample = %v, of the values = %v", got, want)
	}
	short := []float64{3.14159, 1.005, 2}
	if got := thin(short); !reflect.DeepEqual(got, []float64{3.14, 1.0, 2}) { // rounded, order kept
		t.Errorf("short list = %v", got)
	}
}

func TestRoundingIsExactAndHalfEven(t *testing.T) {
	for _, c := range []struct {
		x      float64
		digits int
		want   float64
	}{{2.675, 2, 2.67}, {0.125, 2, 0.12}, {1.0005, 3, 1.0}, {2.5, 0, 2}, {1.2345, 3, 1.234}} { // exact binary values, ties to even
		if got := round(c.x, c.digits); got != c.want {
			t.Errorf("round(%v, %d) = %v, want %v", c.x, c.digits, got, c.want)
		}
	}
	if got := median([]float64{1, 2, 3, 4}); got != 2.5 {
		t.Errorf("median of an even count = %v", got)
	}
}

func TestMergeInFileOrderEqualsOnePass(t *testing.T) {
	a := workSession(testkit.New(1_000_000), 5, 5)
	b := workSession(testkit.New(2_000_000), 4, 3)
	one := finish(t, a, b)
	ps := cclog.NewParser(cclog.DefaultOptions())
	merged := NewAccumulator()
	for _, tr := range []*testkit.Transcript{a, b} {
		acc := NewAccumulator()
		for _, s := range ps.Parse(tr.Bytes(false)).Streams {
			acc.AddStream(s.CWD, s.Events, s.Name == "main")
		}
		merged.Merge(acc)
	}
	x, _ := json.Marshal(one)
	y, _ := json.Marshal(merged.Finish())
	if string(x) != string(y) {
		t.Errorf("merged result differs from one pass:\n%s\n%s", x, y)
	}
}

// ---- Measure: files, window, cache ----

func isolate(t *testing.T) (projects, data string) {
	t.Helper()
	dir := t.TempDir()
	oldP, oldD := cclog.ProjectsDir, cclog.DataDir
	cclog.ProjectsDir, cclog.DataDir = filepath.Join(dir, "projects"), filepath.Join(dir, "data")
	t.Cleanup(func() { cclog.ProjectsDir, cclog.DataDir = oldP, oldD })
	return cclog.ProjectsDir, cclog.DataDir
}

func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func TestMeasureReadsTranscripts(t *testing.T) {
	projects, _ := isolate(t)
	workSession(testkit.New(now()-5000), 5, 5).Write(filepath.Join(projects, "p", "s.jsonl"), false)
	res, err := Measure(Options{Parser: cclog.DefaultOptions()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rates.Models[model] == nil || res.Rates.Models[model].Turns != 25 {
		t.Errorf("models = %+v", res.Rates.Models)
	}
	if res.Rates.Days != 60 || res.Rates.Files != 1 || res.Rates.Format != Format {
		t.Errorf("days=%d files=%d format=%d", res.Rates.Days, res.Rates.Files, res.Rates.Format)
	}
	enc, _ := json.Marshal(res.Rates)
	if len(enc) < 2 || string(enc[:10]) != `{"format":` {
		t.Errorf("format must be the first key, got %.30s", enc)
	}
}

func TestDaysWindowExcludesOldActivity(t *testing.T) {
	projects, _ := isolate(t)
	workSession(testkit.New(now()-5*86400), 5, 5).Write(filepath.Join(projects, "p", "s.jsonl"), false) // mtime is now
	res, err := Measure(Options{Days: 1, Parser: cclog.DefaultOptions()})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rates.Models) != 0 {
		t.Errorf("models = %v", res.Rates.Models)
	}
}

func TestFormatCheckSignals(t *testing.T) {
	projects, _ := isolate(t)
	tr := testkit.New(now() - 100)
	tr.Human("hello", 1, false, false)
	tr.Human("again", 5, false, false)
	tr.Write(filepath.Join(projects, "p", "s.jsonl"), false)
	res, err := Measure(Options{Parser: cclog.DefaultOptions()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stats.Files != 1 || res.Acc.TurnsSeen != 0 {
		t.Errorf("files=%d turns seen=%d", res.Stats.Files, res.Acc.TurnsSeen)
	}
}

func TestCacheReusesUnchangedFilesAndKeepsTheResult(t *testing.T) {
	projects, data := isolate(t)
	base := now() - 5000
	var b *testkit.Transcript
	for i, name := range []string{"a", "b", "c"} {
		tr := workSession(testkit.New(base+float64(i)*3000), 5, 5)
		tr.Write(filepath.Join(projects, "p", name+".jsonl"), false)
		if name == "b" {
			b = tr
		}
	}
	opts := Options{Parser: cclog.DefaultOptions(), CachePath: filepath.Join(data, "cache.gob"), Now: now()}
	first, err := Measure(opts)
	if err != nil {
		t.Fatal(err)
	}
	if first.Stats.Parsed != 3 || first.Stats.FromCache != 0 {
		t.Fatalf("first run: %+v", first.Stats)
	}
	second, err := Measure(opts)
	if err != nil {
		t.Fatal(err)
	}
	if second.Stats.Parsed != 0 || second.Stats.FromCache != 3 {
		t.Fatalf("second run: %+v", second.Stats)
	}
	second.Rates.Generated, first.Rates.Generated = "", ""
	x, _ := json.Marshal(first.Rates)
	y, _ := json.Marshal(second.Rates)
	if string(x) != string(y) {
		t.Errorf("cached result differs from the first pass")
	}
	// A file that grew is parsed again; the others stay cached.
	before := len(b.Bytes(false))
	b.TurnWith(testkit.TurnOpts{Dur: 3})
	fh, _ := os.OpenFile(filepath.Join(projects, "p", "b.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	fh.Write(b.Bytes(false)[before:])
	fh.Close()
	third, _ := Measure(opts)
	if third.Stats.Parsed != 1 || third.Stats.FromCache != 2 {
		t.Errorf("after an append: %+v", third.Stats)
	}
	if got := third.Rates.Models[model].Turns; got != 76 {
		t.Errorf("turns after the append = %d, want 76", got)
	}
}

// A file that starts before the window cannot come from a cache made with another window start.
func TestCacheIsNotUsedForAFileTheWindowCuts(t *testing.T) {
	projects, data := isolate(t)
	t0 := now()
	workSession(testkit.New(t0-3*86400), 5, 5).Write(filepath.Join(projects, "p", "s.jsonl"), false)
	opts := Options{Parser: cclog.DefaultOptions(), CachePath: filepath.Join(data, "cache.gob"), Now: t0}
	opts.Days = 10 // the whole file is inside
	all, _ := Measure(opts)
	opts.Days = 2 // the window now starts after the file's lines
	cut, _ := Measure(opts)
	if all.Rates.Models[model] == nil || len(cut.Rates.Models) != 0 {
		t.Errorf("all=%v cut=%v", all.Rates.Models, cut.Rates.Models)
	}
	if cut.Stats.Parsed != 1 {
		t.Errorf("a cut file must be parsed again: %+v", cut.Stats)
	}
	// Moving the window start by a second, with every line inside, keeps the entry.
	opts.Days = 10
	opts.Now = t0 + 1
	again, _ := Measure(opts)
	opts.Now = t0 + 2
	last, _ := Measure(opts)
	if last.Stats.FromCache != 1 {
		t.Errorf("a window moved by a second must reuse the cache (after %+v): %+v", again.Stats, last.Stats)
	}
}
