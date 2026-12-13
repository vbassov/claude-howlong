package measure

import (
	"math"
	"path/filepath"
	"reflect"
	"testing"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/testkit"
)

const build = "npm run build"

// The estimator's own program (run by its path in the data folder) is not work; a project that is merely called
// claude-howlong is.
func TestTheEstimatorsOwnProgramIsNotWork(t *testing.T) {
	for cmd, want := range map[string]bool{
		`~/.claude/claude-howlong/bin/ate estimate -`:                 true,
		`C:\Users\me\.claude\claude-howlong\bin\ate.exe compare`:      true,
		`/home/me/.claude/claude-howlong/bin/ate history -everywhere`: true,
		`cd ~/code/claude-howlong/go && go test ./...`:                false,
		`go build ./...`: false,
	} {
		if got := estimatorCommand(cmd); got != want {
			t.Errorf("estimatorCommand(%q) = %v, want %v", cmd, got, want)
		}
	}
}

func events(t *testing.T, tr *testkit.Transcript, opts cclog.Options) []cclog.Event {
	t.Helper()
	path := tr.Write(filepath.Join(t.TempDir(), "p", "s.jsonl"), false)
	f, err := cclog.NewParser(opts).LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return f.Main().Events
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-3 {
		t.Errorf("%s = %.4f, want %.4f", what, got, want)
	}
}

const base = 1_000_000.0

// backgroundRequest is a typed request that starts a background build, ends its turn and is woken by the notice.
func backgroundRequest(tr *testkit.Transcript, runS float64) testkit.Obj {
	tr.Human("continue", 5, true, false)
	run := tr.Tool("Bash", testkit.Obj{"command": build, "run_in_background": true})
	tr.TurnWith(testkit.TurnOpts{Dur: 4}, run)
	tr.ResultWith(run, testkit.ResultOpts{Gap: 0.5, Text: "Command running in background with ID: b1"})
	tr.TurnWith(testkit.TurnOpts{Dur: 3})
	tr.Notification(run, runS)
	tr.TurnWith(testkit.TurnOpts{Dur: 6})
	return run
}

func TestIdleWaitForABackgroundCommandIsNotActiveTime(t *testing.T) {
	tr := testkit.New(base)
	backgroundRequest(tr, 600)
	a := Measure(events(t, tr, cclog.DefaultOptions()), nil, base, math.Inf(1))
	near(t, "background wait", a.BackgroundWaitMin*60, 600)
	near(t, "active", a.ActiveMin*60, 4+0.5+3+6)
	if !reflect.DeepEqual(a.Background, map[string]int{build: 1}) || len(a.Runs) != 0 || a.Counts.Commands != 1 {
		t.Errorf("background=%v runs=%v commands=%d", a.Background, a.Runs, a.Counts.Commands)
	}
	if !reflect.DeepEqual(a.BackgroundCommands, []string{build}) {
		t.Errorf("background commands = %v", a.BackgroundCommands)
	}
}

func TestForegroundCommandStaysActiveTime(t *testing.T) {
	tr := testkit.New(base)
	tr.Human("go", 0, true, false)
	run := tr.Tool("Bash", testkit.Obj{"command": build})
	tr.TurnWith(testkit.TurnOpts{Dur: 4}, run)
	tr.ResultWith(run, testkit.ResultOpts{Gap: 600}) // the session waited on its own command
	tr.TurnWith(testkit.TurnOpts{Dur: 6})
	a := Measure(events(t, tr, cclog.DefaultOptions()), nil, base, math.Inf(1))
	near(t, "active", a.ActiveMin*60, 4+600+6)
	if a.BackgroundWaitMin != 0 || !reflect.DeepEqual(a.Runs, map[string]int{build: 1}) {
		t.Errorf("bgwait=%v runs=%v", a.BackgroundWaitMin, a.Runs)
	}
	near(t, "tool time in the split", a.Split.ToolS, 600)
	near(t, "model time in the split", a.Split.ModelS, 10)
	near(t, "single slow call", a.Split.SlowToolS, 600)
}

func TestLaunchTextAloneMarksAnAgentAsBackground(t *testing.T) {
	tr := testkit.New(base)
	tr.Human("go", 0, true, false)
	agent := tr.Tool("Agent", testkit.Obj{"prompt": "fix it", "description": "fix"}) // no run_in_background flag
	tr.TurnWith(testkit.TurnOpts{Dur: 3}, agent)
	tr.ResultWith(agent, testkit.ResultOpts{Gap: 1, Text: "Async agent launched successfully. agentId: a1"})
	tr.TurnWith(testkit.TurnOpts{Dur: 2})
	tr.Notification(agent, 300)
	tr.TurnWith(testkit.TurnOpts{Dur: 4})
	a := Measure(events(t, tr, cclog.DefaultOptions()), nil, base, math.Inf(1))
	near(t, "background wait", a.BackgroundWaitMin*60, 300)
	if !reflect.DeepEqual(a.Background, map[string]int{"Agent": 1}) {
		t.Errorf("background = %v", a.Background)
	}
}

func TestWaitingForABackgroundAgentIsNotActiveTime(t *testing.T) {
	tr := testkit.New(base)
	tr.Human("go", 1, true, false)
	agent := tr.Tool("Agent", testkit.Obj{"prompt": "research", "run_in_background": true})
	tr.TurnWith(testkit.TurnOpts{Dur: 3}, agent)
	tr.ResultWith(agent, testkit.ResultOpts{Gap: 1, Text: "Agent launched in background"})
	tr.TurnWith(testkit.TurnOpts{Dur: 2})
	tr.Notification(agent, 120)
	for i := 0; i < 2; i++ {
		read := tr.Tool("Read", testkit.Obj{"file_path": "a.py"})
		tr.TurnWith(testkit.TurnOpts{Dur: 5}, read)
		tr.Result(read)
	}
	a := Measure(events(t, tr, cclog.DefaultOptions()), nil, base, math.Inf(1))
	if a.HumanMin != 0 {
		t.Errorf("human = %v", a.HumanMin)
	}
	near(t, "background wait", a.BackgroundWaitMin*60, 120)
	near(t, "active", a.ActiveMin*60, 3+1+2+2*6)
	if a.Counts.OtherCalls != 1 || a.Counts.Reads != 2 || !reflect.DeepEqual(a.Background, map[string]int{"Agent": 1}) || len(a.Tools) != 0 {
		t.Errorf("counts=%+v background=%v tools=%v", a.Counts, a.Background, a.Tools)
	}
}

func TestANoticeIsNotTheGo(t *testing.T) {
	tr := testkit.New(base)
	tr.TurnWith(testkit.TurnOpts{Dur: 4}) // the estimate is shown
	tr.Notification(nil, 30)              // some earlier background task ends
	tr.Human("go", 300, true, false)
	read := tr.Tool("Read", testkit.Obj{"file_path": "a.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 5}, read)
	tr.Result(read)
	got := WorkStart(events(t, tr, cclog.DefaultOptions()), base, math.Inf(1))
	near(t, "work start", got, base+4+30+300)
}

func goTime(t *testing.T, evs []cclog.Event) float64 {
	t.Helper()
	for i := range evs {
		if evs[i].Kind == cclog.KindHuman {
			return evs[i].TS
		}
	}
	t.Fatal("no human message")
	return 0
}

// Right after the estimate the worker often reads, measures or reports: that is not the task. The go starts it.
func TestReadsAndCommandsAfterTheEstimateDoNotStartTheWork(t *testing.T) {
	tr := testkit.New(base)
	tr.TurnWith(testkit.TurnOpts{Dur: 4}) // the estimate is shown
	read := tr.Tool("Read", testkit.Obj{"file_path": "a.py"})
	run := tr.Tool("Bash", testkit.Obj{"command": "jq . usage.json"})
	tr.TurnWith(testkit.TurnOpts{Dur: 5}, read, run)
	tr.Result(read)
	tr.Result(run)
	tr.Human("go", 300, true, false)
	edit := tr.Tool("Edit", testkit.Obj{"file_path": "a.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 5}, edit)
	tr.Result(edit)
	evs := events(t, tr, cclog.DefaultOptions())
	near(t, "work start", WorkStart(evs, base, math.Inf(1)), goTime(t, evs))
	if !WorkBegun(evs, base, math.Inf(1)) {
		t.Error("the go was given, so the work has begun")
	}
}

// A worker that changes a file before any human message started the task by itself: the work began at the estimate.
func TestAnEditBeforeTheGoStartsTheWorkAtTheEstimate(t *testing.T) {
	tr := testkit.New(base)
	edit := tr.Tool("Edit", testkit.Obj{"file_path": "a.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 5}, edit)
	tr.Result(edit)
	evs := events(t, tr, cclog.DefaultOptions())
	near(t, "no human yet", WorkStart(evs, base, math.Inf(1)), base)
	if !WorkBegun(evs, base, math.Inf(1)) {
		t.Error("an edit shows the work has begun")
	}
	tr.Human("thanks", 60, true, false)
	evs = events(t, tr, cclog.DefaultOptions())
	near(t, "with a later message", WorkStart(evs, base, math.Inf(1)), base)
}

// An estimate that was only shown (a text answer, some reading) has not started any work.
func TestAnEstimateThatWasOnlyShownHasNotStartedTheWork(t *testing.T) {
	tr := testkit.New(base)
	read := tr.Tool("Read", testkit.Obj{"file_path": "a.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 5}, read)
	tr.Result(read)
	evs := events(t, tr, cclog.DefaultOptions())
	if WorkBegun(evs, base, math.Inf(1)) {
		t.Error("reading is not the task")
	}
}

func TestCompactionIsNotAHumanWait(t *testing.T) {
	tr := testkit.New(base)
	tr.Human("go", 1, true, false)
	tr.TurnWith(testkit.TurnOpts{Dur: 5})
	tr.Compact(40) // compaction takes model time, not user time
	tr.TurnWith(testkit.TurnOpts{Dur: 5})
	a := Measure(events(t, tr, cclog.DefaultOptions()), nil, base, math.Inf(1))
	if a.HumanMin != 0 {
		t.Errorf("human = %v", a.HumanMin)
	}
	near(t, "active", a.ActiveMin*60, 50)
}

// A message from another session, flagged isMeta, ends an idle wait: the wait is not counted as work.
func TestIsMetaPeerMessageEndsAnIdleWait(t *testing.T) {
	tr := testkit.New(base)
	tr.Human("go", 1, true, false)
	tr.TurnWith(testkit.TurnOpts{Dur: 5}) // ends its turn, nothing running: idle
	tr.PeerMessage(900)                   // 15 minutes later another session writes
	tr.TurnWith(testkit.TurnOpts{Dur: 4})
	a := Measure(events(t, tr, cclog.DefaultOptions()), nil, base, math.Inf(1))
	near(t, "active", a.ActiveMin*60, 5+4)
	near(t, "idle wait", a.BackgroundWaitMin*60, 900)
}

func TestRequestsAndHumanWaits(t *testing.T) {
	tr := testkit.New(base)
	tr.Human("first", 0, true, false)
	q := tr.Tool("AskUserQuestion", testkit.Obj{})
	tr.TurnWith(testkit.TurnOpts{Dur: 5}, q)
	tr.ResultWith(q, testkit.ResultOpts{Gap: 200}) // the user answers
	tr.TurnWith(testkit.TurnOpts{Dur: 5})
	tr.Human("second", 50, true, false)
	tr.TurnWith(testkit.TurnOpts{Dur: 5})
	evs := events(t, tr, cclog.DefaultOptions())
	reqs := Requests(evs)
	if len(reqs) != 2 || reqs[0].Text != "first" || reqs[1].Text != "second" || !math.IsInf(reqs[1].Until, 1) {
		t.Fatalf("requests = %+v", reqs)
	}
	a := Measure(evs, nil, reqs[0].Start, reqs[0].Until)
	near(t, "human wait", a.HumanMin*60, 200)
	near(t, "active", a.ActiveMin*60, 5+5)
}
