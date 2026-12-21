package model

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"claude-howlong/internal/rates"
)

// With makeRates(): turn 10 s (<25k ctx) / 20 s (>=25k), Read 1 s, Grep 0.5 s,
// Edit 2 s, 'python run.py' 30 s, 1 call per turn, start ctx 20k, +1000 per turn, 10 tokens/line, 100 tok/s.

const (
	testModel = "claude-test"
	runCmd    = "python run.py"
)

func fp(v float64) *float64 { return &v }

func rep(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

type tweak func(*rates.Rates, *rates.ModelRates)

func makeRates(tw ...tweak) (*rates.Rates, *rates.ModelRates) {
	mr := &rates.ModelRates{Turns: 100, MedianTurnSeconds: fp(10),
		TurnSecondsByCtx:   map[string][]float64{"0": rep(10, 20), "25000": rep(20, 20)},
		MedianOutputTokens: fp(500), TokensPerSecond: fp(100), TokensPerWrittenLine: fp(10),
		StartContextTokens: fp(20000), ContextGrowthPerTurn: fp(1000), CallsPerTurn: 1, SecondsPerCall: fp(15)}
	tool := func(v float64, n int) rates.ToolRates {
		return rates.ToolRates{N: n, Median: fp(v), Samples: rep(v, n)}
	}
	r := &rates.Rates{BucketTokens: 25000, Models: map[string]*rates.ModelRates{testModel: mr},
		Tools:        map[string]rates.ToolRates{"Read": tool(1, 5), "Grep": tool(0.5, 5), "Edit": tool(2, 5), "Agent": tool(60, 5)},
		Commands:     map[string]map[string][]float64{"*": {"python run.py": rep(30, 3)}, "c:/work/demo": {"npm test": rep(12, 3)}},
		FixLoopCalls: rates.FixLoops{N: 10, Median: fp(2)}}
	for _, f := range tw {
		f(r, mr)
	}
	return r, mr
}

func parse(t *testing.T, js string) *Input {
	t.Helper()
	in, err := Parse([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// run builds the input: scenarios plus a verify command.
func run(t *testing.T, scenarios string, top string, tw ...tweak) *Result {
	t.Helper()
	r, mr := makeRates(tw...)
	js := `{"commands":[{"cmd":"` + runCmd + `","verify":true}],"scenarios":` + scenarios + top + `}`
	res, err := Simulate(parse(t, js), r, mr, "c:/other", Options{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

const (
	scA = `{"reads":2,"edits":1,"runs":{"python run.py":1}}`               // 4 calls -> 5 turns: 50+4+30 = 84 s
	scB = `{"reads":2,"edits":1,"fix_loops":1,"runs":{"python run.py":1}}` // 7 calls -> 8 turns: 110+8+60 = 178 s
)

func wantSeconds(t *testing.T, res *Result, sec float64) {
	t.Helper()
	for name, v := range map[string]float64{"p10": res.P10, "p50": res.P50, "p90": res.P90} {
		if math.Abs(v*60-sec) > 1e-6 {
			t.Errorf("%s = %.6f s, want %.6f", name, v*60, sec)
		}
	}
}

func TestSimpleScenario(t *testing.T) {
	res := run(t, `[`+scA+`]`, "")
	wantSeconds(t, res, 84)
	if res.MedianParts.Turns != 5 {
		t.Errorf("turns = %v", res.MedianParts.Turns)
	}
}

func TestFixLoopAddsCallsEditsAndAVerifyRerun(t *testing.T) {
	wantSeconds(t, run(t, `[`+scB+`]`, ""), 178) // 3 turns cross into the 25k bucket
}

func TestLongWriteTimeBeyondTypicalTurnOutput(t *testing.T) {
	// 1 Write -> 2 turns (20 s) + edit 2 s + (100 lines*10 tok - 500 typical) / 100 tok/s = 5 s
	res := run(t, `[{"edits":1,"write_lines":100}]`, "")
	wantSeconds(t, res, 27)
	if math.Abs(res.MedianParts.Writes-5) > 1e-9 {
		t.Errorf("writes = %v", res.MedianParts.Writes)
	}
}

func TestEmptyScenarioIsOneTurn(t *testing.T) { wantSeconds(t, run(t, `[{}]`, ""), 10) }

func TestReadLinesPushTurnsIntoSlowerBucket(t *testing.T) {
	a := run(t, `[`+scA+`]`, "")
	b := run(t, `[{"reads":2,"edits":1,"read_lines":5000,"runs":{"python run.py":1}}]`, "")
	if !(b.P50 > a.P50) {
		t.Errorf("read_lines did not slow the run: %v vs %v", b.P50, a.P50)
	}
}

func TestBaselineIsLikelyCallsTimesSecondsPerCall(t *testing.T) {
	res := run(t, `[`+scA+`]`, "")
	if res.LikelyCalls != 4 || res.Baseline == nil || math.Abs(*res.Baseline-4*15.0/60) > 1e-12 {
		t.Errorf("likely %v baseline %v", res.LikelyCalls, res.Baseline)
	}
}

func TestDeterministic(t *testing.T) {
	sc := `[{"reads":{"low":0,"likely":2,"high":10},"edits":1,"runs":{"python run.py":1}},` +
		`{"reads":2,"edits":1,"fix_loops":1,"weight":0.5,"runs":{"python run.py":1}}]`
	a, b := run(t, sc, ""), run(t, sc, "")
	if a.P50 != b.P50 || a.P10 != b.P10 || a.P90 != b.P90 {
		t.Error("two runs differ")
	}
}

func TestWeightsNormalizedAndByScenarioMedians(t *testing.T) {
	res := run(t, `[`+strings.Replace(scA, `{`, `{"name":"a","weight":2,`, 1)+`,`+strings.Replace(scB, `{`, `{"name":"b","weight":6,`, 1)+`]`, "")
	if len(res.ByScenario) != 2 {
		t.Fatal(res.ByScenario)
	}
	a, b := res.ByScenario[0], res.ByScenario[1]
	if a.Name != "a" || math.Abs(a.Weight-0.25) > 1e-9 || math.Round(a.MedianMin*60) != 84 ||
		b.Name != "b" || math.Abs(b.Weight-0.75) > 1e-9 || math.Round(b.MedianMin*60) != 178 {
		t.Errorf("by scenario: %+v", res.ByScenario)
	}
	if res.P10*60 > 84+1e-6 || math.Abs(res.P90*60-178) > 1e-6 {
		t.Errorf("p10 %v p90 %v", res.P10*60, res.P90*60)
	}
}

func TestMissingWeightDefaultsToEqual(t *testing.T) {
	sc, err := ScenariosOf(parse(t, `{"scenarios":[{},{}]}`))
	if err != nil || sc[0].NormWeight() != 0.5 || sc[1].NormWeight() != 0.5 {
		t.Errorf("%v %v", sc, err)
	}
}

func TestRangesSpreadThePercentiles(t *testing.T) {
	res := run(t, `[{"reads":{"low":0,"likely":2,"high":30},"edits":1}]`, "")
	if !(res.P10 < res.P90) {
		t.Errorf("p10 %v p90 %v", res.P10, res.P90)
	}
}

func TestRangeSortsItsThreeValues(t *testing.T) {
	var r Range
	if err := json.Unmarshal([]byte(`{"low":5,"likely":1,"high":3}`), &r); err != nil || r != (Range{1, 3, 5}) {
		t.Errorf("%+v %v", r, err)
	}
	if err := json.Unmarshal([]byte(`null`), &r); err != nil || r != (Range{}) {
		t.Errorf("null: %+v %v", r, err)
	}
}

func TestLikelyCounts(t *testing.T) {
	in := parse(t, `{"scenarios":[{"reads":{"low":1,"likely":3,"high":9},"fix_loops":2,"runs":{"python run.py":1,"x":2},`+
		`"tools":{"WebFetch":2,"Agent":1}}]}`)
	sc, _ := ScenariosOf(in)
	bk := func(k string) bool { return k == "TaskUpdate" || k == "TaskCreate" }
	got := sc[0].Likely(nil, bk)
	if got.Reads != 3 || got.Commands != 5 || got.OtherCalls != 3 || got.Bookkeeping != 0 {
		t.Errorf("%+v", got)
	}
	in = parse(t, `{"scenarios":[{"tools":{"TaskUpdate":4,"TaskCreate":2,"WebFetch":1}}]}`)
	sc, _ = ScenariosOf(in)
	got = sc[0].Likely(nil, bk)
	if got.OtherCalls != 1 || got.Bookkeeping != 6 {
		t.Errorf("%+v", got)
	}
}

func TestExpectedScenarioIsHeaviest(t *testing.T) {
	sc, _ := ScenariosOf(parse(t, `{"scenarios":[{"name":"x","weight":1},{"name":"y","weight":3}]}`))
	if ExpectedScenario(sc).Name != "y" {
		t.Error("not the heaviest")
	}
}

func TestCommandScopeAndUnmeasured(t *testing.T) {
	r, _ := makeRates()
	if _, src := commandSamples(r, "c:/work/demo", "npm test", fp(5)); !strings.Contains(src, "this project") {
		t.Error(src)
	}
	if _, src := commandSamples(r, "c:/work/demo", "python run.py -v", fp(5)); !strings.Contains(src, "other projects") {
		t.Error(src)
	}
	s, src := commandSamples(r, "c:/x", "make all", fp(7))
	if len(s) != 1 || s[0] != 7 || src != "UNMEASURED (fallback_seconds)" {
		t.Error(s, src)
	}
}

func hasNote(res *Result, sub string) bool {
	for _, n := range res.Notes {
		if strings.Contains(n, sub) {
			return true
		}
	}
	return false
}

func TestUnmeasuredCommandUsesFallbackInTotal(t *testing.T) {
	r, mr := makeRates()
	in := parse(t, `{"commands":[{"cmd":"make all","fallback_seconds":7}],"scenarios":[{"runs":{"make all":1}}]}`)
	res, _ := Simulate(in, r, mr, "c:/other", Options{})
	wantSeconds(t, res, 2*10+7) // 1 call -> 2 turns
	if !hasNote(res, "UNMEASURED") {
		t.Error(res.Notes)
	}
}

func TestTaskAliasFindsAgentSamplesAndUnmeasuredToolFallback(t *testing.T) {
	r, mr := makeRates()
	in := parse(t, `{"tools":[{"tool":"WebSearch","fallback_seconds":9}],"scenarios":[{"tools":{"Task":1,"WebSearch":1}}]}`)
	res, _ := Simulate(in, r, mr, "c:/other", Options{})
	wantSeconds(t, res, 3*10+60+9)
	if !hasNote(res, "measured 'Agent'") {
		t.Error(res.Notes)
	}
}

func TestPickModel(t *testing.T) {
	r, mr := makeRates()
	small := *mr
	small.Turns = 5
	r.Models["claude-test-small"] = &small
	if name, _, note, err := PickModel(r, "TEST"); err != nil || name != testModel || note != "" {
		t.Errorf("%v %v %v", name, note, err)
	}
	if _, _, _, err := PickModel(r, "gpt"); err == nil {
		t.Error("no error for an unknown model")
	}
}

func TestAModelNotYetMeasuredBorrowsTheClosestRates(t *testing.T) {
	_, mr := makeRates()
	rs := func(models map[string]int) *rates.Rates {
		r := &rates.Rates{Models: map[string]*rates.ModelRates{}}
		for n, turns := range models {
			m := *mr
			m.Turns = turns
			r.Models[n] = &m
		}
		return r
	}
	all := rs(map[string]int{"claude-sonnet-4-6": 900, "claude-sonnet-5-5": 100, "claude-opus-5-5": 500, "claude-haiku-4-5-20251001": 30})
	for _, c := range []struct {
		wanted, want string
		borrowed     bool
	}{
		{"claude-sonnet-5-5", "claude-sonnet-5-5", false},
		{"claude-sonnet-5-5[1m]", "claude-sonnet-5-5", false},
		{"claude-haiku-4-5", "claude-haiku-4-5-20251001", false}, // the release date is not a version
		{"sonnet", "claude-sonnet-4-6", false},                   // an alias: the most measured
		{"claude-sonnet-5-6", "claude-sonnet-5-5", true},         // the newest older version, not the most measured
		{"claude-sonnet-5", "claude-sonnet-4-6", true},           // "5" is not "5-5"
		{"claude-opus-4-8", "claude-opus-5-5", true},             // nothing older: the oldest newer one
		{"claude-fable-5-2", "claude-sonnet-4-6", true},          // a family never measured: the most measured
		{"claude-nova-1", "claude-sonnet-4-6", true},             // a family that does not exist yet
	} {
		name, got, note, err := PickModel(all, c.wanted)
		if err != nil || name != c.want || got != all.Models[c.want] || (note != "") != c.borrowed {
			t.Errorf("%s: got %q note %q err %v, want %q borrowed %v", c.wanted, name, note, err, c.want, c.borrowed)
		}
	}
	for _, bad := range []string{"nonsense", "gpt"} {
		if _, _, _, err := PickModel(all, bad); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	if _, _, _, err := PickModel(rs(nil), "claude-sonnet-5-6"); err == nil {
		t.Error("no rates at all must stay an error")
	}
}

func TestNoUsableBucketPoolsSamplesAndNotesIt(t *testing.T) {
	res := run(t, `[`+scA+`]`, "", func(_ *rates.Rates, mr *rates.ModelRates) {
		mr.TurnSecondsByCtx = map[string][]float64{"0": rep(10, 3)}
	})
	wantSeconds(t, res, 84)
	if !hasNote(res, "without context adjustment") {
		t.Error(res.Notes)
	}
}

func TestMeasuredZeroFixLoopSizeIsUsed(t *testing.T) {
	// A fix loop of 0 calls = straight rerun: 5 calls -> 6 turns (50 + 20) + tools 4 + commands 60 = 134 s.
	res := run(t, `[`+scB+`]`, "", func(r *rates.Rates, _ *rates.ModelRates) { r.FixLoopCalls.Median = fp(0) })
	wantSeconds(t, res, 134)
	if hasNote(res, "fix-loop size not measured") {
		t.Error(res.Notes)
	}
}

func TestUnmeasuredFixLoopSizeFallsBackTo2(t *testing.T) {
	res := run(t, `[`+scB+`]`, "", func(r *rates.Rates, _ *rates.ModelRates) { r.FixLoopCalls.Median = nil })
	wantSeconds(t, res, 178)
	if !hasNote(res, "fix-loop size not measured") {
		t.Error(res.Notes)
	}
}

func TestUnmeasuredModelRatesUseDefaults(t *testing.T) {
	res := run(t, `[{"edits":1,"write_lines":100}]`, "", func(_ *rates.Rates, mr *rates.ModelRates) {
		mr.StartContextTokens, mr.ContextGrowthPerTurn, mr.TokensPerWrittenLine = nil, nil, nil
	})
	// 12 tok/line -> 1200 - 500 = 700 tokens at 100 tok/s = 7 s; 20k start ctx, 1500 growth -> 10 s turns
	wantSeconds(t, res, 20+2+7)
}

func TestMeasuredZeroGrowthIsKept(t *testing.T) {
	res := run(t, `[{"reads":1}]`, "", func(_ *rates.Rates, mr *rates.ModelRates) {
		mr.StartContextTokens, mr.ContextGrowthPerTurn = fp(24000), fp(0)
	})
	wantSeconds(t, res, 2*10+1)
}

// The speed spread, known waits and background work.

func spreadOf(factors ...float64) *rates.SpeedFactors {
	return &rates.SpeedFactors{N: 99, Bands: []rates.SpeedBand{{Label: "all", Factors: factors}}}
}

func TestSpeedSpreadScalesTheRunButNotAKnownWait(t *testing.T) {
	r, mr := makeRates()
	r.SpeedFactors = spreadOf(2)
	in := parse(t, `{"commands":[{"cmd":"sleep 60","fixed_seconds":60}],"scenarios":[{"reads":2,"runs":{"sleep 60":1}}]}`)
	res, _ := Simulate(in, r, mr, "c:/other", Options{})
	// 3 calls... reads 2 + 1 command = 3 calls -> 4 turns = 40 s + 2 s reads = 42 s, x2 = 84 s, + 60 s known wait.
	wantSeconds(t, res, 84+60)
	if math.Abs(res.Floor*60-60) > 1e-9 {
		t.Errorf("floor %v", res.Floor*60)
	}
	off, _ := Simulate(parse(t, `{"speed_spread":false,`+
		`"commands":[{"cmd":"sleep 60","fixed_seconds":60}],"scenarios":[{"reads":2,"runs":{"sleep 60":1}}]}`),
		r, mr, "c:/other", Options{})
	wantSeconds(t, off, 42+60)
}

func TestBackgroundWorkCostsOnlyItsLaunchAndGivesAWallClock(t *testing.T) {
	r, mr := makeRates(func(r *rates.Rates, _ *rates.ModelRates) { r.BackgroundLaunchSeconds = fp(3) })
	in := parse(t, `{"scenarios":[{"background":{"Agent":1}}]}`)
	res, _ := Simulate(in, r, mr, "c:/other", Options{})
	wantSeconds(t, res, 2*10+3) // 1 call -> 2 turns, launch 3 s
	if res.Wall == nil || math.Abs(res.Wall.P50*60-60) > 1e-9 {
		t.Errorf("wall %+v", res.Wall)
	}
	if !hasNote(res, "background tool 'Agent'") {
		t.Error(res.Notes)
	}
}

func TestRecordedJobBeatsFallback(t *testing.T) {
	r, mr := makeRates()
	in := parse(t, `{"commands":[{"cmd":"corpus run"}],"scenarios":[{"runs":{"corpus run":1}}]}`)
	res, _ := Simulate(in, r, mr, "c:/other", Options{Jobs: map[string][]float64{"corpus run": {100, 100}}})
	wantSeconds(t, res, 2*10+100)
	if !hasNote(res, "MEASURED job 'corpus run'") {
		t.Error(res.Notes)
	}
}

func TestNoScenariosIsAnError(t *testing.T) {
	r, mr := makeRates()
	if _, err := Simulate(parse(t, `{}`), r, mr, "c:/other", Options{}); err == nil {
		t.Error("expected an error")
	}
}

func TestTriangularStaysInsideItsRange(t *testing.T) {
	rng := newRNG(1)
	sum := 0.0
	for range 20000 {
		v := triangular(rng, 2, 10, 3)
		if v < 2 || v > 10 {
			t.Fatalf("out of range: %v", v)
		}
		sum += v
	}
	if mean := sum / 20000; math.Abs(mean-5) > 0.1 { // (2+10+3)/3
		t.Errorf("mean %v, want ~5", mean)
	}
}
