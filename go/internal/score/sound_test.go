package score

import (
	"testing"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/notify"
	"claude-howlong/internal/testkit"
)

// estimateShown is a session in which the estimator ran and its answer was shown to the user.
func (e *env) estimateShown(id string) *testkit.Transcript {
	tr := testkit.New(e.base)
	run := tr.Tool("Bash", obj{"command": "~/.claude/claude-howlong/bin/ate estimate -"})
	tr.TurnWith(testkit.TurnOpts{Dur: 1}, run)
	tr.ResultWith(run, testkit.ResultOpts{Gap: 0.001, Text: "Estimate " + id})
	tr.TurnWith(testkit.TurnOpts{Dur: 2})
	return tr
}

// work is the turn after the go: one edit that takes dur seconds.
func work(tr *testkit.Transcript, dur float64) {
	edit := tr.Tool("Edit", obj{"file_path": "a.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: dur}, edit)
	tr.ResultWith(edit, testkit.ResultOpts{Gap: 1})
}

func (e *env) stopHook() {
	e.t.Helper()
	e.writeRates()
	runHook(e, `{"transcript_path": `+jsonString(e.session)+`}`)
}

func TestTheTurnThatOnlyShowsTheEstimateMakesNoSound(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	e.write(e.estimateShown("E1"))
	e.stopHook()
	if e.played != 0 {
		t.Errorf("played %d times", e.played)
	}
}

func TestTheWorkTurnAfterTheGoMakesOneSound(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	tr := e.estimateShown("E1")
	tr.Human("go", 30, true, false)
	work(tr, 20)
	e.write(tr)
	e.stopHook()
	if e.played != 1 {
		t.Errorf("played %d times", e.played)
	}
}

func TestShortWorkEndsWithoutASound(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	tr := e.estimateShown("E1")
	tr.Human("go", 30, true, false)
	work(tr, MinSoundSeconds/3)
	e.write(tr)
	e.stopHook()
	if e.played != 0 {
		t.Errorf("played %d times", e.played)
	}
}

func TestATurnAfterANewRequestMakesNoSound(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	tr := e.estimateShown("E1")
	tr.Human("go", 30, true, false)
	work(tr, 20)
	tr.Human("something else", 60, true, false) // a new request closes the window of the estimate
	work(tr, 40)
	e.write(tr)
	e.stopHook()
	if e.played != 0 {
		t.Errorf("played %d times", e.played)
	}
}

func TestAWorkerThatChangesFilesBeforeTheGoStartsTheWorkAtTheEstimate(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	tr := e.estimateShown("E1")
	work(tr, 30) // no go: the worker went ahead
	e.write(tr)
	e.stopHook()
	if e.played != 1 {
		t.Errorf("played %d times", e.played)
	}
}

func TestReadingAfterTheEstimateIsNotTheTask(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	tr := e.estimateShown("E1")
	for range 4 {
		rd(tr, 9, 1) // measuring or looking around after the estimate, before the go
	}
	e.write(tr)
	e.stopHook()
	if e.played != 0 {
		t.Errorf("played %d times", e.played)
	}
	// the go came after the reading: the window that measures the estimate starts there, so the reading is not in it
	tr.Human("go", 30, true, false)
	work(tr, 20)
	e.write(tr)
	rows, err := ScoreSession(e.session, e.base+3600, nil, false)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%v %+v", err, rows)
	}
	if got := rows[0].Actual["reads"]; got != 0 {
		t.Errorf("the reading before the go was counted as work: %d reads", got)
	}
	if got := rows[0].Actual["edits"]; got != 1 {
		t.Errorf("edits = %d, want the one after the go", got)
	}
}

func TestTheSoundCanBeSwitchedOff(t *testing.T) {
	e := setup(t)
	e.writeEstimates(est("E1", e.base+0.5, "t", 1, nil))
	tr := e.estimateShown("E1")
	tr.Human("go", 30, true, false)
	work(tr, 20)
	e.write(tr)
	if err := notify.SetEnabled(cclog.DataDir, false); err != nil {
		t.Fatal(err)
	}
	e.stopHook()
	if e.played != 0 {
		t.Errorf("played %d times with the sound off", e.played)
	}
}

func TestWorkOfABackgroundAgentDoesNotPlayTheSoundOfTheAskingSession(t *testing.T) {
	e := setup(t)
	e.writeEstimates(withWorker(est("E-ag", e.base+0.5, "t", 1, nil), "agent:fixer"))
	tr := e.estimateShown("E-ag")
	tr.Human("go", 30, true, false)
	work(tr, 20)
	e.write(tr)
	e.stopHook()
	if e.played != 0 {
		t.Errorf("played %d times", e.played)
	}
}
