package model

import (
	"math"
	"testing"

	"claude-howlong/internal/rates"
	"claude-howlong/internal/regress"
)

// The regression path, checked against hand-computed totals. Coefficient order of regress.Regression.Beta:
// 0 intercept, 1 reads, 2 searches, 3 edits, 4 commands, 5 fix loops, 6 other tools, 7 write lines / 3,
// 8 context (k tokens), then the per-call simulation (when UseSim), then efforts, then models after the first.
// Every feature enters as log1p, so with one coefficient set to 1 and the intercept 0 the answer is 1 + the count.

func withRegression(reg *regress.Regression) tweak {
	return func(r *rates.Rates, _ *rates.ModelRates) { r.Regression = reg }
}

func beta(n int, set map[int]float64) []float64 {
	b := make([]float64, n)
	for i, v := range set {
		b[i] = v
	}
	return b
}

func runWith(t *testing.T, js string, opt Options, tw ...tweak) *Result {
	t.Helper()
	r, mr := makeRates(tw...)
	res, err := Simulate(parse(t, js), r, mr, "c:/other", opt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

const scenarioA = `"commands":[{"cmd":"python run.py","verify":true}],"scenarios":[` + scA + `]`

func TestRegressionPathAnswersFromTheFittedModel(t *testing.T) {
	reg := &regress.Regression{Beta: beta(9, map[int]float64{0: math.Log(2)}), Residuals: []float64{0}}
	res := runWith(t, `{`+scenarioA+`}`, Options{}, withRegression(reg))
	wantSeconds(t, res, 120) // exp(ln 2) = 2 minutes, whatever the counts
	if res.Method != "regression" || !hasNote(res, "regression on") {
		t.Errorf("method %q, notes %v", res.Method, res.Notes)
	}
	if res.MedianParts.Turns != 5 { // the breakdown still comes from the per-call simulation
		t.Errorf("turns %v", res.MedianParts.Turns)
	}
}

func TestRegressionCanBeSwitchedOff(t *testing.T) {
	reg := &regress.Regression{Beta: beta(9, map[int]float64{0: math.Log(2)}), Residuals: []float64{0}}
	off := runWith(t, `{`+scenarioA+`}`, Options{NoRegression: true}, withRegression(reg))
	wantSeconds(t, off, 84)
	if off.Method != "per-call" {
		t.Errorf("method %q", off.Method)
	}
	noSpread := runWith(t, `{"speed_spread":false,`+scenarioA+`}`, Options{}, withRegression(reg))
	wantSeconds(t, noSpread, 84)
	empty := runWith(t, `{`+scenarioA+`}`, Options{}, withRegression(&regress.Regression{Beta: beta(9, nil)}))
	wantSeconds(t, empty, 84) // a regression without residuals cannot answer
}

func TestPerCallSimulationIsAFeatureOfTheRegression(t *testing.T) {
	// Scenario A takes 84 s = 1.4 minutes per call; with coefficient 1 on log1p(sim) the answer is 1 + 1.4 = 2.4 min.
	reg := &regress.Regression{UseSim: true, Beta: beta(10, map[int]float64{9: 1}), Residuals: []float64{0}}
	wantSeconds(t, runWith(t, `{`+scenarioA+`}`, Options{}, withRegression(reg)), 144)
}

func TestSpreadComesFromTheResiduals(t *testing.T) {
	reg := &regress.Regression{Beta: beta(9, map[int]float64{0: math.Log(2)}), Residuals: []float64{-0.5, 0, 0.5}}
	res := runWith(t, `{`+scenarioA+`}`, Options{}, withRegression(reg))
	for q, want := range map[string][2]float64{"p10": {res.P10, 120 * math.Exp(-0.5)}, "p50": {res.P50, 120}, "p90": {res.P90, 120 * math.Exp(0.5)}} {
		if math.Abs(want[0]*60-want[1]) > 1e-6 {
			t.Errorf("%s = %.4f s, want %.4f", q, want[0]*60, want[1])
		}
	}
}

func TestFeaturesAreBuiltFromTheScenarioCounts(t *testing.T) {
	// B = 2 reads, 1 edit, 1 fix loop, 1 run: a fix loop adds one shell rerun, so commands = 2.
	reg := &regress.Regression{Beta: beta(9, map[int]float64{4: 1}), Residuals: []float64{0}}
	wantSeconds(t, runWith(t, `{"commands":[{"cmd":"python run.py","verify":true}],"scenarios":[`+scB+`]}`, Options{}, withRegression(reg)), 180) // 1 + 2 = 3 min
	// Other tools count, task-list bookkeeping does not.
	reg = &regress.Regression{Beta: beta(9, map[int]float64{6: 1}), Residuals: []float64{0}}
	wantSeconds(t, runWith(t, `{"scenarios":[{"tools":{"Task":1,"TaskUpdate":3}}]}`, Options{}, withRegression(reg)), 120) // 1 + 1
	// Background shell commands are commands, background agents are other tools.
	reg = &regress.Regression{Beta: beta(9, map[int]float64{4: 1, 6: 1}), Residuals: []float64{0}}
	got := runWith(t, `{"commands":[{"cmd":"npm run build"}],"scenarios":[{"background":{"npm run build":1,"Agent":1}}]}`, Options{}, withRegression(reg))
	wantSeconds(t, got, 240) // exp(log1p(1) + log1p(1)) = 4 min
}

func TestRichFeaturesComeFromTheSimulationAndTheShape(t *testing.T) {
	// Rich columns follow the UseSim column (index 9): spread 10, parts 11-15 (model, tools, commands, writes,
	// turns), then distinct commands 16, tools 17, background 18, bookkeeping 19. Scenario A is 84 s with 5 turns.
	run := func(idx int, js string) float64 {
		reg := &regress.Regression{UseSim: true, Rich: true, Beta: beta(20, map[int]float64{idx: 1}), Residuals: []float64{0}}
		return runWith(t, js, Options{}, withRegression(reg)).P50 * 60
	}
	js := `{` + scenarioA + `}`
	if got := run(15, js); math.Abs(got-60*math.Exp(math.Log1p(5))) > 1e-6 { // log1p(turns) = log 6
		t.Errorf("turns feature: %.3f s", got)
	}
	if got := run(16, js); math.Abs(got-60*2) > 1e-6 { // one distinct command: exp(log1p(1)) = 2
		t.Errorf("distinct commands: %.3f s", got)
	}
	two := `{"commands":[{"cmd":"a"},{"cmd":"b"}],"scenarios":[{"reads":2,"runs":{"a":1,"b":1},"tools":{"Task":1,"TaskUpdate":2}}]}`
	if got := run(16, two); math.Abs(got-60*3) > 1e-6 {
		t.Errorf("two distinct commands: %.3f s", got)
	}
	if got := run(17, two); math.Abs(got-60*2) > 1e-6 { // Task counts as a tool kind, TaskUpdate is bookkeeping
		t.Errorf("tool kinds: %.3f s", got)
	}
	if got := run(19, two); math.Abs(got-60*3) > 1e-6 { // two task-list calls: exp(log1p(2)) = 3
		t.Errorf("bookkeeping feature: %.3f s", got)
	}
}

// Turn times follow the worker's effort.
func withEfforts(r *rates.Rates, mr *rates.ModelRates) {
	by := func(v float64) rates.EffortRates {
		return rates.EffortRates{Turns: 40, MedianTurnSeconds: fp(v), TurnSecondsByCtx: map[string][]float64{"0": rep(v, 20), "25000": rep(v, 20)}}
	}
	mr.ByEffort = map[string]rates.EffortRates{"max": by(20), "high": by(5)}
}

func TestEstimateFollowsTheEffort(t *testing.T) {
	p50 := func(effort string) (*Result, float64) {
		res := runWith(t, `{"scenarios":[{"reads":2}],"worker_effort":"`+effort+`"}`, Options{}, withEfforts)
		return res, res.P50 * 60
	}
	for effort, want := range map[string]float64{"max": 3*20 + 2, "high": 3*5 + 2, "xhigh": 3*10 + 2, "": 3*10 + 2} {
		if _, got := p50(effort); math.Abs(got-want) > 1e-6 {
			t.Errorf("effort %q: %.3f s, want %.0f", effort, got, want)
		}
	}
	if res, _ := p50("xhigh"); !hasNote(res, "effort 'xhigh' not measured") {
		t.Errorf("notes %v", res.Notes)
	}
}

func TestModelNameSelectsItsCoefficient(t *testing.T) {
	reg := &regress.Regression{Models: []string{"a", "b"}, Beta: beta(10, map[int]float64{0: math.Log(2), 9: math.Log(3)}), Residuals: []float64{0}}
	wantSeconds(t, runWith(t, `{`+scenarioA+`}`, Options{ModelName: "a"}, withRegression(reg)), 120)
	wantSeconds(t, runWith(t, `{`+scenarioA+`}`, Options{ModelName: "b"}, withRegression(reg)), 360)
}

func TestKnownWaitsAreAddedAfterTheRegression(t *testing.T) {
	reg := &regress.Regression{Beta: beta(9, map[int]float64{0: math.Log(2)}), Residuals: []float64{0}}
	js := `{"commands":[{"cmd":"sleep 60","fixed_seconds":60}],"scenarios":[{"reads":2,"runs":{"sleep 60":1}}]}`
	res := runWith(t, js, Options{}, withRegression(reg))
	wantSeconds(t, res, 120+60)
	if math.Abs(res.Floor*60-60) > 1e-9 {
		t.Errorf("floor %v", res.Floor*60)
	}
}

func TestBackgroundWallClockStillComesFromTheRuns(t *testing.T) {
	reg := &regress.Regression{Beta: beta(9, map[int]float64{0: math.Log(2)}), Residuals: []float64{0}}
	res := runWith(t, `{"scenarios":[{"background":{"Agent":1}}]}`, Options{}, withRegression(reg))
	wantSeconds(t, res, 120)
	if res.Wall == nil || math.Abs(res.Wall.P50*60-120) > 1e-6 && math.Abs(res.Wall.P50*60-60) > 1e-6 {
		t.Fatalf("wall %+v", res.Wall)
	}
	if res.Wall.P50*60 < 120-1e-6 {
		t.Errorf("the wall clock cannot be shorter than the AI time: %v", res.Wall.P50*60)
	}
}

func TestRegressionIsDeterministicAndRangesSpreadIt(t *testing.T) {
	reg := &regress.Regression{UseSim: true, Beta: beta(10, map[int]float64{0: 0.1, 1: 0.2, 9: 0.8}), Residuals: []float64{-0.3, 0, 0.3}}
	js := `{"scenarios":[{"reads":{"low":0,"likely":3,"high":40},"edits":1},{"reads":2,"weight":0.5}]}`
	a, b := runWith(t, js, Options{}, withRegression(reg)), runWith(t, js, Options{}, withRegression(reg))
	if a.P10 != b.P10 || a.P50 != b.P50 || a.P90 != b.P90 {
		t.Error("two runs differ")
	}
	if !(a.P10 < a.P50 && a.P50 < a.P90) {
		t.Errorf("%v %v %v", a.P10, a.P50, a.P90)
	}
	if len(a.ByScenario) != 2 {
		t.Errorf("%+v", a.ByScenario)
	}
}
