package score

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"claude-howlong/internal/estimate"
	"claude-howlong/internal/measure"
	"claude-howlong/internal/testkit"
)

const estID = "E20260101-000000-abc"

func (e *env) twoScenarioEstimate() estimate.Record {
	smooth := obj{"name": "smooth", "weight": 0.3, "reads": 1, "edits": 1, "runs": obj{"python run.py": 1}}
	rough := obj{"name": "rough", "weight": 0.7, "reads": 8, "edits": 9, "fix_loops": 4, "runs": obj{"python run.py": 1}}
	b := 0.8
	return estimate.Record{ID: estID, TS: e.base, Project: "c:/work/demo", Model: testkit.Model, Task: "t", TaskType: "bugfix",
		Counts: counts(nil, smooth, rough), P10: 0.5, P50: 1.5, P90: 3.0, MedianTurns: 9, Baseline: &b}
}

// workedSession: "go" at +10, Read, failing Bash, Edit, passing Bash (ends +60), 100 s human wait, one more turn (+170).
func workedSession(base float64, withID bool) *testkit.Transcript {
	tr := testkit.New(base)
	tr.Human("go", 10, true, false)
	read := tr.Tool("Read", obj{"file_path": "a.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 10}, read)
	text := "ok"
	if withID {
		text = "Estimate " + estID + " | ..."
	}
	tr.ResultWith(read, testkit.ResultOpts{Gap: 1, Text: text})
	b1 := tr.Tool("Bash", obj{"command": "python run.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 9}, b1)
	tr.ResultWith(b1, testkit.ResultOpts{Gap: 10, Error: true})
	edit := tr.Tool("Edit", obj{"new_string": "x\ny"})
	tr.TurnWith(testkit.TurnOpts{Dur: 5}, edit)
	tr.ResultWith(edit, testkit.ResultOpts{Gap: 1})
	b2 := tr.Tool("Bash", obj{"command": "python run.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 4}, b2)
	tr.ResultWith(b2, testkit.ResultOpts{Gap: 10})
	tr.Human("thanks, one more thing", 100, true, false)
	tr.TurnWith(testkit.TurnOpts{Dur: 10})
	return tr
}

func compareSetup(t *testing.T) (*env, estimate.Record) {
	e := setup(t)
	est := e.twoScenarioEstimate()
	e.writeEstimates(est)
	return e, est
}

func TestMeasureExcludesHumanWait(t *testing.T) {
	e, _ := compareSetup(t)
	e.write(workedSession(e.base, true))
	main, side := SessionStreams(e.session, e.base)
	act := measure.Measure(main, side, e.base, inf)
	near(t, "active s", act.ActiveMin*60, 60, 0.01)
	near(t, "human s", act.HumanMin*60, 100, 0.01)
	near(t, "model s", act.ModelMin*60, 10+9+5+4+10, 0.01)
	want := map[string]int{"reads": 1, "searches": 0, "edits": 1, "other_calls": 0, "bookkeeping": 0, "commands": 2, "fix_loops": 1, "write_lines": 2}
	if act.Turns != 5 {
		t.Errorf("turns %d", act.Turns)
	}
	got := ActualCounts(act.Counts)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %d, want %d", k, got[k], v)
		}
	}
}

func TestPipedFailureIsAFixLoopAndBookkeepingIsSeparate(t *testing.T) {
	e, _ := compareSetup(t)
	tr := testkit.New(e.base)
	tr.Human("go", 1, true, false)
	for _, text := range []string{"FAILED (failures=1)", "OK"} {
		todo := tr.Tool("TaskUpdate", obj{"taskId": "1", "status": "in_progress"})
		run := tr.Tool("Bash", obj{"command": "python -m unittest discover -s tests 2>&1 | tail -5"})
		tr.TurnWith(testkit.TurnOpts{Dur: 3}, todo, run)
		tr.ResultWith(todo, testkit.ResultOpts{Gap: 0.1})
		tr.ResultWith(run, testkit.ResultOpts{Gap: 2, Text: text}) // exit status 0: tail succeeded
		if text != "OK" {
			fix := tr.Tool("Edit", obj{"new_string": "fixed"})
			tr.TurnWith(testkit.TurnOpts{Dur: 2}, fix)
			tr.ResultWith(fix, testkit.ResultOpts{Gap: 0.5})
		}
	}
	e.write(tr)
	main, side := SessionStreams(e.session, e.base)
	c := measure.Measure(main, side, e.base, inf).Counts
	if c.FixLoops != 1 || c.Bookkeeping != 2 || c.OtherCalls != 0 {
		t.Errorf("%+v", c)
	}
}

func TestUntilCutsOffLaterActivity(t *testing.T) {
	e, _ := compareSetup(t)
	e.write(workedSession(e.base, true))
	main, side := SessionStreams(e.session, e.base)
	act := measure.Measure(main, side, e.base, e.base+100)
	near(t, "active s", act.ActiveMin*60, 50, 0.01)
	if act.Turns != 4 {
		t.Errorf("turns %d", act.Turns)
	}
}

func TestFindSessionByID(t *testing.T) {
	e, est := compareSetup(t)
	workedSession(e.base, false).Write(filepath.Join(cclogProjects(), "C--Work-demo", "other.jsonl"), false)
	e.write(workedSession(e.base, true))
	got, exact, ok := FindSession(est)
	if !ok || !exact || got != e.session {
		t.Errorf("%s %v %v", got, exact, ok)
	}
}

func TestIDOnlyInASubagentMapsToTheParentSession(t *testing.T) {
	e, est := compareSetup(t)
	e.write(workedSession(e.base, false))
	side := testkit.NewSide(e.base+15, "a1")
	read := side.Tool("Read", obj{"file_path": "x"})
	side.TurnWith(testkit.TurnOpts{Dur: 2}, read)
	side.ResultWith(read, testkit.ResultOpts{Text: estID})
	side.Write(filepath.Join(filepath.Dir(e.session), "s1", "subagents", "agent-a1.jsonl"), false)
	got, exact, ok := FindSession(est)
	if !ok || !exact || got != e.session {
		t.Errorf("%s %v %v", got, exact, ok)
	}
	main, sides := SessionStreams(e.session, e.base)
	act := measure.Measure(main, sides, e.base, inf)
	if act.SubagentTurns != 1 || act.SubagentCalls != 1 {
		t.Errorf("subagent %d turns %d calls", act.SubagentTurns, act.SubagentCalls)
	}
}

func TestGuessByProjectWhenTheIDIsMissing(t *testing.T) {
	e, est := compareSetup(t)
	e.write(workedSession(e.base, false))
	other := testkit.New(e.base)
	other.CWD = `D:\elsewhere`
	other.Human("hi", 1, true, false)
	other.Write(filepath.Join(cclogProjects(), "D--elsewhere", "x.jsonl"), false)
	got, exact, ok := FindSession(est)
	if !ok || exact || got != e.session {
		t.Errorf("%s %v %v", got, exact, ok)
	}
}

func TestClosestScenario(t *testing.T) {
	e, est := compareSetup(t)
	e.write(workedSession(e.base, true))
	main, side := SessionStreams(e.session, e.base)
	act := measure.Measure(main, side, e.base, inf)
	p, err := planOf(est)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.closest(ActualCounts(act.Counts)); got != "smooth" {
		t.Errorf("closest %q", got)
	}
}

func runCompare(t *testing.T, o CompareOptions) (string, error) {
	t.Helper()
	var out bytes.Buffer
	if o.Until == 0 {
		o.Until = inf
	}
	err := Compare(&out, o)
	return out.String(), err
}

func TestCompareScoresLogsAndRescoringReplaces(t *testing.T) {
	e, _ := compareSetup(t)
	e.write(workedSession(e.base, true))
	printed, err := runCompare(t, CompareOptions{ID: estID})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"matched by estimate id", "Actual AI time 1.0 min -> inside P10-P90",
		"most like scenario 'smooth' (you gave it 30%)"} {
		if !strings.Contains(printed, want) {
			t.Errorf("missing %q in\n%s", want, printed)
		}
	}
	if _, err := runCompare(t, CompareOptions{}); err != nil { // the latest estimate, scored again
		t.Fatal(err)
	}
	if n := len(estimate.LoadScored()); n != 1 {
		t.Fatalf("%d rows", n)
	}
	row := e.actuals()[estID]
	if row.MainScenario != "rough" || row.ClosestScenario != "smooth" || row.ExactSession == nil || !*row.ExactSession {
		t.Errorf("%+v", row)
	}
	// an estimate from before self-correction: its raw numbers are the shown ones
	if *row.RawP10 != 0.5 || *row.RawP50 != 1.5 || *row.RawP90 != 3.0 {
		t.Errorf("raw %v %v %v", *row.RawP10, *row.RawP50, *row.RawP90)
	}
	if row.Status != "final" || row.Window != "session" {
		t.Errorf("status %q window %q", row.Status, row.Window)
	}
}

func TestCompareUntilOption(t *testing.T) {
	e, _ := compareSetup(t)
	e.write(workedSession(e.base, true))
	if _, err := runCompare(t, CompareOptions{Until: e.base + 100}); err != nil {
		t.Fatal(err)
	}
	near(t, "active s", *e.actuals()[estID].ActiveMin*60, 50, 1)
}

func TestReport(t *testing.T) {
	e, _ := compareSetup(t)
	e.write(workedSession(e.base, true))
	if _, err := runCompare(t, CompareOptions{}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Report(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Comparisons: 1 | inside P10-P90: 1/1", "Runs that did not follow the main scenario: 1/1", "full model closer in"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
}

func TestReportAcceptsRowsFromBeforeTheBookkeepingField(t *testing.T) {
	e, _ := compareSetup(t)
	old := map[string]any{"estimate_id": "E-old", "task_type": "bugfix", "p10": 1, "p50": 2, "p90": 4, "active_min": 2,
		"predicted": map[string]float64{"reads": 1, "searches": 1, "edits": 1, "other_calls": 1, "commands": 1, "fix_loops": 1, "write_lines": 1},
		"actual":    map[string]int{"reads": 1, "searches": 1, "edits": 1, "other_calls": 1, "commands": 1, "fix_loops": 1, "write_lines": 1}}
	b, _ := json.Marshal(old)
	e.putRaw("E-old", "final", b)
	var out bytes.Buffer
	if err := Report(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), "bookkeeping 1.00") {
		t.Error(out.String())
	}
}

func TestReportWithoutRowsAndUnknownIDFail(t *testing.T) {
	compareSetup(t)
	if err := Report(&bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "No comparisons yet") {
		t.Errorf("report: %v", err)
	}
	if _, err := runCompare(t, CompareOptions{ID: "E-nope"}); err == nil {
		t.Error("an unknown id scored")
	}
}

func TestWorkBeforeALaterHumanMessageIsCounted(t *testing.T) {
	// In-session flow: the worker proceeds right after the estimate, a human message comes later.
	e, _ := compareSetup(t)
	tr := testkit.New(e.base)
	ed(tr) // a change: the worker did not wait for a go
	for range 5 {
		rd(tr, 10, 2) // 60 s of work, no human message yet
	}
	tr.Human("follow-up question", 300, true, false)
	tr.TurnWith(testkit.TurnOpts{Dur: 5})
	e.write(tr)
	main, side := SessionStreams(e.session, e.base)
	act := measure.Measure(main, side, e.base, inf)
	if act.Counts.Reads != 5 {
		t.Errorf("reads %d", act.Counts.Reads)
	}
	near(t, "start", act.Start, e.base, 0.001)
	near(t, "human s", act.HumanMin*60, 300, 0.001)
	near(t, "active s", act.ActiveMin*60, 66.1, 0.001)
}

func TestPresentingTheEstimateThenWaitingForGoIsNotWork(t *testing.T) {
	e, _ := compareSetup(t)
	tr := testkit.New(e.base)
	tr.TurnWith(testkit.TurnOpts{Dur: 8})
	todo := tr.Tool("TaskUpdate", obj{"taskId": "1", "status": "completed"})
	tr.TurnWith(testkit.TurnOpts{Dur: 2}, todo)
	tr.ResultWith(todo, testkit.ResultOpts{Gap: 0.5})
	tr.Human("go", 600, true, false)
	rd(tr, 10, 1)
	e.write(tr)
	main, side := SessionStreams(e.session, e.base)
	act := measure.Measure(main, side, e.base, inf)
	near(t, "start", act.Start, e.base+10.5+600, 0.001)
	near(t, "active s", act.ActiveMin*60, 11, 0.001)
	if act.Counts.Reads != 1 {
		t.Errorf("reads %d", act.Counts.Reads)
	}
}
