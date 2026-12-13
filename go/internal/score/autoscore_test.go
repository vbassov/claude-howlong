package score

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"claude-howlong/internal/estimate"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/testkit"
)

func scenarioOnly(id string, ts float64) estimate.Record {
	return estimate.Record{ID: id, TS: ts, Project: "c:/work/demo", Model: testkit.Model, Task: id, TaskType: "other",
		Counts: counts(nil, obj{"name": "only", "reads": 1, "runs": obj{"python run.py": 1}}),
		P10:    0.1, P50: 0.5, P90: 1.0, MedianTurns: 3}
}

// twoEstimates: E1 shown at +0, 30 s of work; E2 shown at +100, 20 s of work.
func twoEstimates(base float64) *testkit.Transcript {
	tr := testkit.New(base)
	for _, c := range []struct {
		id    string
		start float64
		work  int
	}{{"E1", base, 3}, {"E2", base + 100, 2}} {
		tr.T = c.start
		run := tr.Tool("Bash", obj{"command": "~/.claude/claude-howlong/bin/ate estimate -"})
		tr.TurnWith(testkit.TurnOpts{Dur: 1}, run)
		tr.ResultWith(run, testkit.ResultOpts{Gap: 0.001, Text: "Estimate " + c.id + " | P50 ..."})
		ed(tr) // the worker proceeds at once: it changes something, not just reads
		for range c.work {
			rd(tr, 9, 1)
		}
	}
	return tr
}

func scoreIDs(t *testing.T, e *env, now float64) []string {
	t.Helper()
	rows, err := ScoreSession(e.session, now, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.EstimateID)
	}
	return ids
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSupersededEstimateIsNotScored(t *testing.T) {
	// The estimator re-ran estimate (agent Step 4) before anyone replied: only the second id counts.
	e := setup(t)
	e.writeEstimates(scenarioOnly("E1", e.base+0.5), scenarioOnly("E2", e.base+100.5))
	e.write(twoEstimates(e.base))
	eq(t, scoreIDs(t, e, e.base+500), []string{"E2"})
}

func TestEachEstimateWindowEndsAtTheNextOne(t *testing.T) {
	e := setup(t)
	e.writeEstimates(scenarioOnly("E1", e.base+0.5), scenarioOnly("E2", e.base+100.5), scenarioOnly("E-other", e.base))
	tr := twoEstimates(e.base)
	// a reply between the two estimates: it goes in after E1's last result (2 lines for the estimate, 2 for the
	// edit, 2 for each of the 3 reads)
	reply := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "ok"},
		"timestamp": tr.Lines[9]["timestamp"], "cwd": tr.CWD, "isSidechain": false}
	tr.Lines = append(tr.Lines[:10], append([]testkit.Obj{reply}, tr.Lines[10:]...)...)
	e.write(tr)
	eq(t, scoreIDs(t, e, e.base+500), []string{"E1", "E2"})
	got := e.actuals()
	if len(got) != 2 || got["E1"].Actual["reads"] != 3 || got["E2"].Actual["reads"] != 2 {
		t.Errorf("%+v", got)
	}
	near(t, "E1 active s", *got["E1"].ActiveMin*60, 31.1, 1) // 30 s of reading plus the edit
	if got["E1"].ExactSession == nil || !*got["E1"].ExactSession {
		t.Error("session not exact")
	}
}

func TestRescoringReplacesAndOldEstimatesAreFinal(t *testing.T) {
	e := setup(t)
	e.writeEstimates(scenarioOnly("E1", e.base+0.5))
	e.write(twoEstimates(e.base))
	scoreIDs(t, e, e.base+500)
	scoreIDs(t, e, e.base+600)
	if n := len(estimate.LoadScored()); n != 1 {
		t.Errorf("%d rows", n)
	}
	eq(t, scoreIDs(t, e, e.base+2*86400), nil)
}

func TestNextUserMessageEndsTheTask(t *testing.T) {
	// Estimate, worker proceeds at once (3 reads), then a new request (5 more reads) - not this task.
	e := setup(t)
	e.writeEstimates(scenarioOnly("E1", e.base+0.5))
	tr := testkit.New(e.base)
	run := tr.Tool("Bash", obj{"command": "~/.claude/claude-howlong/bin/ate estimate -"})
	tr.TurnWith(testkit.TurnOpts{Dur: 1}, run)
	tr.ResultWith(run, testkit.ResultOpts{Gap: 0.001, Text: "Estimate E1"})
	ed(tr)
	for range 3 {
		rd(tr, 9, 1)
	}
	tr.Human("now something else", 200, true, false)
	for range 5 {
		rd(tr, 9, 1)
	}
	e.write(tr)
	rows, _ := ScoreSession(e.session, e.base+900, nil, false)
	if len(rows) != 1 || rows[0].Actual["reads"] != 3 || *rows[0].HumanMin != 0 {
		t.Errorf("%+v", rows)
	}
}

func TestWaitForGoThenWorkThenNextRequest(t *testing.T) {
	e := setup(t)
	e.writeEstimates(scenarioOnly("E1", e.base+0.5))
	tr := testkit.New(e.base)
	run := tr.Tool("Bash", obj{"command": "~/.claude/claude-howlong/bin/ate estimate -"})
	tr.TurnWith(testkit.TurnOpts{Dur: 1}, run)
	tr.ResultWith(run, testkit.ResultOpts{Gap: 0.001, Text: "Estimate E1"})
	tr.TurnWith(testkit.TurnOpts{Dur: 3}) // shows the estimate, waits
	tr.Human("go", 300, true, false)
	for range 2 {
		rd(tr, 9, 1)
	}
	tr.Human("thanks, next thing", 60, true, false)
	for range 4 {
		rd(tr, 9, 1)
	}
	e.write(tr)
	rows, _ := ScoreSession(e.session, e.base+900, nil, false)
	if len(rows) != 1 || rows[0].Actual["reads"] != 2 {
		t.Fatalf("%+v", rows)
	}
	near(t, "active s", *rows[0].ActiveMin*60, 20, 1)
}

func TestEstimateMadeByTheSubagentIsFound(t *testing.T) {
	e := setup(t)
	e.writeEstimates(scenarioOnly("E-sub", e.base+0.5))
	tr := testkit.New(e.base)
	for range 2 {
		rd(tr, 5, 1)
	}
	e.write(tr)
	side := testkit.NewSide(e.base, "a1")
	run := side.Tool("Bash", obj{"command": "~/.claude/claude-howlong/bin/ate estimate -"})
	side.TurnWith(testkit.TurnOpts{Dur: 1}, run)
	side.ResultWith(run, testkit.ResultOpts{Text: "Estimate E-sub | ..."})
	side.Write(filepath.Join(filepath.Dir(e.session), "s1", "subagents", "agent-a1.jsonl"), false)
	eq(t, scoreIDs(t, e, e.base+500), []string{"E-sub"})
}

func runHook(e *env, stdin string) {
	Hook(strings.NewReader(stdin), 0)
}

func TestHookIsSilentAndLogs(t *testing.T) {
	e := setup(t)
	e.writeEstimates(scenarioOnly("E1", e.base+0.5))
	e.write(twoEstimates(e.base))
	e.writeRates()
	runHook(e, `{"transcript_path": `+jsonString(e.session)+`}`)
	if _, ok := e.actuals()["E1"]; !ok {
		t.Error("E1 not scored")
	}
	log, _ := os.ReadFile(e.data("autoscore.log"))
	if !strings.Contains(string(log), "scored E1") {
		t.Errorf("log: %q", log)
	}
}

func jsonString(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestHookNeverFails(t *testing.T) {
	e := setup(t)
	for _, stdin := range []string{"", "not json", `{"transcript_path": ` + jsonString(filepath.Join(t.TempDir(), "missing.jsonl")) + `}`} {
		runHook(e, stdin)
	}
	log, _ := os.ReadFile(e.data("autoscore.log"))
	if !strings.Contains(string(log), "not JSON") {
		t.Errorf("log: %q", log)
	}
}

func TestRecalibratesOnlyWhenStale(t *testing.T) {
	e := setup(t)
	now := float64(time.Now().UnixNano()) / 1e9
	if started, err := RecalibrateIfStale(now); err != nil || !started || e.spawned != 1 { // no rates.json yet
		t.Errorf("missing file: %v %v %d", started, err, e.spawned)
	}
	e.writeRates()
	if started, _ := RecalibrateIfStale(now); started || e.spawned != 1 { // fresh now
		t.Errorf("fresh file: %v %d", started, e.spawned)
	}
	old := time.Now().Add(-2 * 24 * time.Hour)
	_ = os.Chtimes(e.data("rates.json"), old, old)
	if started, _ := RecalibrateIfStale(now); !started || e.spawned != 2 {
		t.Errorf("day-old file: %v %d", started, e.spawned)
	}
}

func TestRecalibratesRatesInAnOlderFormat(t *testing.T) {
	e := setup(t)
	b, _ := json.Marshal(&rates.Rates{Format: rates.Format - 1})
	_ = os.WriteFile(e.data("rates.json"), b, 0o644)
	if started, _ := RecalibrateIfStale(float64(time.Now().UnixNano()) / 1e9); !started {
		t.Error("an older format was kept")
	}
	if got := RatesFormat(e.data("rates.json")); got != rates.Format-1 {
		t.Errorf("format %d", got)
	}
}

func TestOneCalibrationAtATime(t *testing.T) {
	e := setup(t)
	now := float64(time.Now().UnixNano()) / 1e9
	release, ok := AcquireCalibrateLock(now)
	if !ok {
		t.Fatal("no lock")
	}
	if _, second := AcquireCalibrateLock(now); second {
		t.Error("two calibrations at once")
	}
	if started, _ := RecalibrateIfStale(now); started || e.spawned != 0 {
		t.Errorf("started while locked: %v %d", started, e.spawned)
	}
	release()
	if _, again := AcquireCalibrateLock(now); !again {
		t.Error("the lock was not released")
	}
}

func TestACalibrationLockFromADeadProcessIsTaken(t *testing.T) {
	setup(t)
	if err := os.WriteFile(CalibrateLockPath(), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(CalibrateLockPath(), old, old)
	if _, ok := AcquireCalibrateLock(float64(time.Now().UnixNano()) / 1e9); !ok {
		t.Error("a stale lock blocked calibration")
	}
}

func TestLogLineOnlyOnFirstScoreOrStatusChange(t *testing.T) {
	a := 2.0
	row := estimate.Scored{EstimateID: "E1", ActiveMin: &a, P50: 1.5, Status: "open"}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local)
	if got := LogLine(row, "", at); got != "2026-01-02 03:04:05 scored E1: actual 2.0 min vs P50 1.5 (open)" {
		t.Errorf("%q", got)
	}
	if LogLine(row, "open", at) != "" {
		t.Error("an unchanged re-score was logged")
	}
	row.Status = "final"
	if got := LogLine(row, "open", at); !strings.HasSuffix(got, "vs P50 1.5") {
		t.Errorf("%q", got)
	}
	row = estimate.Scored{EstimateID: "E2", Status: "unscored", Reason: "no window"}
	if got := LogLine(row, "", at); !strings.HasSuffix(got, "unscored E2: no window") {
		t.Errorf("%q", got)
	}
}

// Many scorers at once inside one process (the processes case is in the store package): no row may be lost.
func TestConcurrentScorersLoseNoRow(t *testing.T) {
	e := setup(t)
	const n = 40
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			a := float64(i)
			if _, err := StoreRow(estimate.Scored{EstimateID: "E" + string(rune('A'+i/26)) + string(rune('a'+i%26)), ActiveMin: &a, Status: "final"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := len(e.actuals()); got != n {
		t.Errorf("%d rows of %d", got, n)
	}
}
