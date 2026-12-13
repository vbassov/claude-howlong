package score

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-howlong/internal/estimate"
	"claude-howlong/internal/testkit"
)

// lead shows the estimates, launches a named agent in the background and ends its turn.
func (e *env) lead(thenHuman bool, ids ...string) *testkit.Transcript {
	tr := testkit.New(e.base)
	run := tr.Tool("Bash", obj{"command": "~/.claude/claude-howlong/bin/ate estimate -"})
	tr.TurnWith(testkit.TurnOpts{Dur: 1}, run)
	tr.ResultWith(run, testkit.ResultOpts{Gap: 0.001, Text: "Estimate " + strings.Join(ids, " Estimate ")})
	agent := tr.Tool("Agent", obj{"prompt": "fix it", "run_in_background": true, "name": "fixer"})
	tr.TurnWith(testkit.TurnOpts{Dur: 3}, agent)
	tr.ResultWith(agent, testkit.ResultOpts{Gap: 1, Text: "Spawned successfully."})
	tr.TurnWith(testkit.TurnOpts{Dur: 2})
	edit := tr.Tool("Edit", obj{"file_path": "plan.md"}) // the lead changes something: the task has begun
	tr.TurnWith(testkit.TurnOpts{Dur: 1}, edit)
	tr.ResultWith(edit, testkit.ResultOpts{Gap: 0.5})
	if thenHuman {
		tr.Human("next thing", 600, true, false)
		tr.TurnWith(testkit.TurnOpts{Dur: 2})
	}
	e.write(tr)
	return tr
}

type agentOpts struct {
	name, id, description string
	reads                 int
	start                 float64
	running               bool
}

func (e *env) agent(o agentOpts) {
	if o.name == "" && o.description == "" {
		o.name, o.description = "fixer", "Fix the parser"
	}
	if o.id == "" {
		o.id = "a1"
	}
	if o.reads == 0 {
		o.reads = 5
	}
	if o.start == 0 {
		o.start = 10
	}
	tr := testkit.NewSide(e.base+o.start, o.id)
	tr.Human(`<teammate-message teammate_id="team-lead">`+o.description+`</teammate-message>`, 1, false, false)
	for range o.reads {
		rd(tr, 9, 1)
	}
	folder := filepath.Join(filepath.Dir(e.session), "s1", "subagents")
	tr.Write(filepath.Join(folder, "agent-"+o.id+".jsonl"), false)
	meta := `{"agentType":"general-purpose","name":` + jsonString(o.name) + `,"description":` + jsonString(o.description) +
		`,"finished":` + map[bool]string{true: "false", false: "true"}[o.running] + `}`
	if err := os.WriteFile(filepath.Join(folder, "agent-"+o.id+".meta.json"), []byte(meta), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func withWorker(r estimate.Record, worker string) estimate.Record {
	r.Counts["worker"] = worker
	return r
}

func TestWorkOfANamedAgentIsMeasuredOnItsOwnTranscript(t *testing.T) {
	e := setup(t)
	e.writeEstimates(withWorker(est("E-ag", e.base+0.5, "t", 1, nil), "agent:fixer"))
	e.lead(false, "E-ag")
	e.agent(agentOpts{})
	rows, _ := ScoreSession(e.session, e.base+3000, nil, false)
	if len(rows) != 1 || rows[0].Window != "agent" || rows[0].Status != "final" || rows[0].Actual["reads"] != 5 {
		t.Fatalf("%+v", rows)
	}
	near(t, "active s", *rows[0].ActiveMin*60, 50, 1)
}

func TestEstimateNamedAfterTheAgentItLaunchedUsesThatAgent(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E-name", e.base+0.5, "fixer", 1, nil))
	e.lead(false, "E-name")
	e.agent(agentOpts{})
	rows, _ := ScoreSession(e.session, e.base+3000, nil, false)
	if len(rows) != 1 || rows[0].Window != "agent" || rows[0].Actual["reads"] != 5 {
		t.Errorf("%+v", rows)
	}
}

func TestAgentMatchedByLaunchDescriptionToo(t *testing.T) {
	e := setup(t)
	e.writeEstimates(withWorker(est("E-desc", e.base+0.5, "t", 1, nil), "agent:Fix the parser"))
	e.lead(false, "E-desc")
	e.agent(agentOpts{name: "x", description: "Fix the parser"})
	rows, _ := ScoreSession(e.session, e.base+3000, nil, false)
	if len(rows) != 1 || rows[0].Window != "agent" {
		t.Errorf("%+v", rows)
	}
}

func TestNamedAgentWithoutATranscriptIsUnscoredAfterAGracePeriod(t *testing.T) {
	e := setup(t)
	e.writeEstimates(withWorker(est("E-gone", e.base+0.5, "t", 1, nil), "agent:nobody"))
	e.lead(false, "E-gone")
	if rows, _ := ScoreSession(e.session, e.base+600, nil, false); len(rows) != 0 { // it may still start
		t.Errorf("%+v", rows)
	}
	rows, _ := ScoreSession(e.session, e.base+2*UnmatchedGraceSecond, nil, false)
	if len(rows) != 1 || rows[0].Status != "unscored" || !strings.Contains(rows[0].Reason, "no transcript of agent 'nobody'") || rows[0].ActiveMin != nil {
		t.Errorf("%+v", rows)
	}
}

func TestMultiSessionWorkIsUnscoredUnlessAnEndIsGiven(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E-big", e.base+0.5, "t", MultiSessionMin*3, nil),
		withWorker(est("E-days", e.base+0.6, "t", 1, nil), "multi_session"))
	e.lead(true, "E-big", "E-days")
	rows, _ := ScoreSession(e.session, e.base+900, nil, false)
	if len(rows) != 2 {
		t.Fatalf("%+v", rows)
	}
	for _, r := range rows {
		if r.Status != "unscored" {
			t.Errorf("%s: %s", r.EstimateID, r.Status)
		}
		if r.EstimateID == "E-big" && !strings.Contains(r.Reason, "spans several sessions") {
			t.Errorf("reason %q", r.Reason)
		}
	}
}

func TestExplicitEndScoresAMultiSessionEstimate(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E-big", e.base+0.5, "t", MultiSessionMin*3, nil))
	e.lead(true, "E-big")
	if err := Compare(&bytes.Buffer{}, CompareOptions{ID: "E-big", Until: e.base + 300}); err != nil {
		t.Fatal(err)
	}
	if got := e.actuals()["E-big"].Status; got != "final" {
		t.Errorf("status %q", got)
	}
}

func TestEstimatesForDifferentAgentsDoNotSupersedeEachOther(t *testing.T) {
	e := setup(t)
	e.writeEstimates(withWorker(est("E-a", e.base+0.5, "t", 1, nil), "agent:fixer"),
		withWorker(est("E-b", e.base+0.6, "t", 1, nil), "agent:tester"))
	e.lead(false, "E-a", "E-b")
	e.agent(agentOpts{})
	e.agent(agentOpts{name: "tester", id: "a2", description: "Write the tests", reads: 3})
	rows, _ := ScoreSession(e.session, e.base+3000, nil, false)
	got := map[string]int{}
	for _, r := range rows {
		got[r.EstimateID] = r.Actual["reads"]
	}
	if got["E-a"] != 5 || got["E-b"] != 3 {
		t.Errorf("%v", got)
	}
}

func TestAPlainEstimateStillUsesTheAskingSession(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E-own", e.base+0.5, "t", 1, nil))
	e.lead(true, "E-own")
	e.agent(agentOpts{}) // an agent exists, but the estimate does not name it
	rows, _ := ScoreSession(e.session, e.base+3000, nil, false)
	if len(rows) != 1 || rows[0].Window != "session" || rows[0].Status != "final" || rows[0].Actual["reads"] != 0 {
		t.Errorf("%+v", rows)
	}
}

func TestRescoreMovesAnOldRowToTheRightWindow(t *testing.T) {
	// A row stored by an older version measured the lead's own short window for an agent's work.
	e := setup(t)
	e.writeEstimates(est("E-old", e.base+0.5, "fixer", 1, nil))
	e.lead(true, "E-old")
	e.agent(agentOpts{})
	a := 0.1
	if _, err := StoreRow(estimate.Scored{EstimateID: "E-old", Session: e.session, ActiveMin: &a, P10: 0.5, P50: 1, P90: 2}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	later := e.base + 9*86400 // long after the hook's 24 h window
	if err := Rescore(&out, nil, later); err != nil {
		t.Fatal(err)
	}
	row := e.actuals()["E-old"]
	if row.Window != "agent" || row.Status != "final" || row.Actual["reads"] != 5 {
		t.Errorf("%+v", row)
	}
	if !strings.Contains(out.String(), "E-old: final | agent window") {
		t.Error(out.String())
	}
}

// --- once, quietly ------------------------------------------------------------------------------------------

func TestClosedWindowIsScoredAndLoggedOnce(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	e.lead(true, "E1")
	e.writeRates()
	for range 3 {
		runHook(e, `{"transcript_path": `+jsonString(e.session)+`}`)
	}
	log, _ := os.ReadFile(e.data("autoscore.log"))
	if n := strings.Count(string(log), "scored E1"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, log)
	}
	if got := e.actuals()["E1"].Status; got != "final" {
		t.Errorf("status %q", got)
	}
}

func TestOpenWindowUpdatesSilentlyUntilItCloses(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	e.writeRates()
	tr := e.lead(false, "E1")
	hook := func() string {
		runHook(e, `{"transcript_path": `+jsonString(e.session)+`}`)
		log, _ := os.ReadFile(e.data("autoscore.log"))
		return string(log)
	}
	hook()
	log := hook()
	if n, st := strings.Count(log, "scored E1"), e.actuals()["E1"].Status; n != 1 || st != "open" {
		t.Fatalf("%d lines, status %q", n, st)
	}
	tr.Human("next thing", 600, true, false) // the user's next message closes the window
	e.write(tr)
	log = hook()
	if n, st := strings.Count(log, "scored E1"), e.actuals()["E1"].Status; n != 2 || st != "final" {
		t.Errorf("%d lines, status %q", n, st)
	}
}

func TestOpenWindowOfAQuietSessionBecomesFinal(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	e.lead(false, "E1")
	if _, err := ScoreSession(e.session, e.base+900, nil, false); err != nil {
		t.Fatal(err)
	}
	if got := e.actuals()["E1"].Status; got != "open" {
		t.Fatalf("status %q", got)
	}
	quiet := time.Now().Add(-2 * time.Duration(QuietSeconds) * time.Second)
	_ = os.Chtimes(e.session, quiet, quiet)
	rows, err := FinalizeQuiet(float64(time.Now().UnixNano()) / 1e9)
	if err != nil || len(rows) != 1 || rows[0].EstimateID != "E1" || rows[0].Status != "final" {
		t.Errorf("%+v %v", rows, err)
	}
}

func TestARunningAgentKeepsItsWindowOpen(t *testing.T) {
	e := setup(t)
	e.writeEstimates(withWorker(est("E-ag", e.base+0.5, "t", 1, nil), "agent:fixer"))
	e.lead(false, "E-ag")
	e.agent(agentOpts{running: true, start: 3000}) // still writing its transcript
	rows, _ := ScoreSession(e.session, e.base+3100, nil, false)
	if len(rows) != 1 || rows[0].Status != "open" {
		t.Errorf("%+v", rows)
	}
}

// --- rows marked invalid or still open are never learned from ---------------------------------------------

func scoredRow(active, p50 float64, status string) estimate.Scored {
	return estimate.Scored{EstimateID: "E", ActiveMin: &active, P10: p50 / 2, P50: p50, P90: p50 * 2,
		RawP10: ptr(p50 / 2), RawP50: ptr(p50), RawP90: ptr(p50 * 2), Status: status}
}

func TestCorrectionAndTrackRecordLearnOnlyFromFinalRows(t *testing.T) {
	var good, bad []estimate.Scored
	for range 12 {
		good = append(good, scoredRow(2, 1, ""))
	}
	for range 6 {
		bad = append(bad, scoredRow(50, 1, "invalid"), scoredRow(40, 1, "open"))
	}
	if c := estimate.Learn(append(append([]estimate.Scored{}, good...), bad...)); c == nil || c.Shift != 2 {
		t.Errorf("%+v", c)
	}
	if got := estimate.TrackRecord(bad); got != "no scored estimates yet" {
		t.Errorf("%q", got)
	}
}

func TestInvalidateCommandAndReport(t *testing.T) {
	e := setup(t)
	for _, r := range []estimate.Scored{
		{EstimateID: "E1", ActiveMin: ptr(1), P10: 0.5, P50: 1, P90: 2, TaskType: "other"},
		{EstimateID: "E-wrong", ActiveMin: ptr(30), P10: 0.5, P50: 1, P90: 2, TaskType: "other"},
	} {
		if _, err := StoreRow(r); err != nil {
			t.Fatal(err)
		}
	}
	known, err := Invalidate([]string{"E-wrong", "E-none"}, "agent work")
	if err != nil || !known["E-wrong"] || known["E-none"] {
		t.Fatalf("%v %v", known, err)
	}
	wrong := e.actuals()["E-wrong"]
	if wrong.Status != "invalid" || wrong.InvalidReason != "agent work" || *wrong.ActiveMin != 30 { // kept for the record
		t.Errorf("%+v", wrong)
	}
	var out bytes.Buffer
	if err := Report(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Comparisons: 1 | inside P10-P90: 1/1", "Not counted: 1 invalid"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
}

func TestRescoringKeepsAnInvalidMark(t *testing.T) {
	e := setup(t)
	if _, err := StoreRow(estimate.Scored{EstimateID: "E1", ActiveMin: ptr(30), Status: "invalid", InvalidReason: "x"}); err != nil {
		t.Fatal(err)
	}
	stored, err := StoreRow(estimate.Scored{EstimateID: "E1", ActiveMin: ptr(1), Status: "final"})
	if err != nil || stored.Status != "invalid" || e.actuals()["E1"].InvalidReason != "x" {
		t.Errorf("%+v %v", stored, err)
	}
}
