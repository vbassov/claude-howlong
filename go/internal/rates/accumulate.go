// Package rates measures unit rates (seconds per model turn, per tool, per command) from Claude Code
// transcripts. It keeps one accumulator per file (merged in file order, so the result does not depend on how many
// workers ran), a per-file cache, and a deterministic thinning of the stored samples.
package rates

import (
	"claude-howlong/internal/cclog"
)

// Thresholds.
const (
	BucketTokens    = 25_000 // context-size bucket width for turn latency
	MaxSamples      = 400    // samples kept per bucket / command
	MinModelTurns   = 20
	MinSessionCalls = 10 // a main session needs this many tool calls to give a seconds-per-call rate
	MinPoolSamples  = 20 // shell runs needed before unmeasured commands draw from the measured pool
	// Format is written first in rates.json. 3 means thinned samples are evenly spaced order statistics; a file
	// with another number is recalibrated at once.
	Format = 3
)

// Turn is one measured model turn.
type Turn struct {
	Ctx    int64
	Out    int64
	Dur    float64
	Big    bool // wrote BigWriteLines+ lines: timed by output speed, not by the turn pool
	Effort string
}

// ModelAcc is everything measured for one model.
type ModelAcc struct {
	Turns        []Turn
	StartCtx     []int64
	Growth       []int64
	TokPerLine   []float64
	ToolTurns    int
	ToolCalls    int
	SessionRates []float64
}

// Accumulator holds the raw measurements of any number of streams. All fields are exported so it can be cached.
type Accumulator struct {
	Models         map[string]*ModelAcc
	Tools          map[string][]float64
	Commands       map[string]map[string][]float64 // project (or "*") -> command key -> seconds
	Loops          []int
	Launches       []float64 // seconds the session spent starting background work
	Pools          map[string][]float64
	TurnsSeen      int
	TurnsWithUsage int
}

// NewAccumulator returns an empty accumulator.
func NewAccumulator() *Accumulator {
	return &Accumulator{
		Models:   map[string]*ModelAcc{},
		Tools:    map[string][]float64{},
		Commands: map[string]map[string][]float64{},
		Pools:    map[string][]float64{},
	}
}

// Merge appends the measurements of o after those of a. Merging files in a fixed order gives the same lists
// as one sequential pass.
func (a *Accumulator) Merge(o *Accumulator) {
	for name, m := range o.Models {
		t := a.Models[name]
		if t == nil {
			t = &ModelAcc{}
			a.Models[name] = t
		}
		t.Turns = append(t.Turns, m.Turns...)
		t.StartCtx = append(t.StartCtx, m.StartCtx...)
		t.Growth = append(t.Growth, m.Growth...)
		t.TokPerLine = append(t.TokPerLine, m.TokPerLine...)
		t.ToolTurns += m.ToolTurns
		t.ToolCalls += m.ToolCalls
		t.SessionRates = append(t.SessionRates, m.SessionRates...)
	}
	for k, v := range o.Tools {
		a.Tools[k] = append(a.Tools[k], v...)
	}
	for project, cmds := range o.Commands {
		t := a.Commands[project]
		if t == nil {
			t = map[string][]float64{}
			a.Commands[project] = t
		}
		for k, v := range cmds {
			t[k] = append(t[k], v...)
		}
	}
	a.Loops = append(a.Loops, o.Loops...)
	a.Launches = append(a.Launches, o.Launches...)
	for k, v := range o.Pools {
		a.Pools[k] = append(a.Pools[k], v...)
	}
	a.TurnsSeen += o.TurnsSeen
	a.TurnsWithUsage += o.TurnsWithUsage
}

func (a *Accumulator) model(name string) *ModelAcc {
	m := a.Models[name]
	if m == nil {
		m = &ModelAcc{}
		a.Models[name] = m
	}
	return m
}

// pendingCall is a tool call waiting for its result.
type pendingCall struct {
	tool   cclog.Tool
	model  string
	turnNo int
}

// finishedCall is a tool call whose result arrived. Background work waits here for its completion notice.
type finishedCall struct {
	call   pendingCall
	launch float64 // result time minus call time
	res    cclog.Result
}

// sessionAcc: per model in a stream, the model seconds, the tool calls, and the longest tool of each turn
// (calls issued together run in parallel, so a turn's tool time is its slowest call, not the sum).
type sessionAcc struct {
	turnS   float64
	calls   int
	keys    []int // turn numbers in the order they were first recorded (a float sum depends on its order)
	toolMax map[int]float64
}

func (s *sessionAcc) record(turn int, seconds float64) {
	cur, ok := s.toolMax[turn] // a missing turn starts at 0
	if !ok {
		s.keys = append(s.keys, turn)
	}
	s.toolMax[turn] = max(cur, seconds)
}

func (s *sessionAcc) toolSeconds() float64 {
	total := 0.0
	for _, k := range s.keys {
		total += s.toolMax[k]
	}
	return total
}

func launchSeconds(dur float64) float64 {
	if dur >= 0 && dur <= cclog.QuickToolMaxSeconds {
		return dur
	}
	return 0
}

// AddStream measures one stream (the main conversation or one subagent) of a transcript.
func (a *Accumulator) AddStream(cwd string, events []cclog.Event, isMain bool) {
	project := cclog.NormPath(cwd)
	tracker := cclog.NewRetryTracker()
	pending := map[string]pendingCall{}
	prevCtx := int64(0)
	first := true
	model := ""
	session := map[string]*sessionAcc{}
	var sessionOrder []string
	sess := func(name string) *sessionAcc {
		s := session[name]
		if s == nil {
			s = &sessionAcc{toolMax: map[int]float64{}}
			session[name] = s
			sessionOrder = append(sessionOrder, name)
		}
		return s
	}
	turnNo := 0
	// A tool's duration is known once its result arrives, unless it ran in the background (Agent, Workflow,
	// background Bash...): then its result only says "launched", and the real end is the later completion
	// notice that names its tool_use_id, or, for a named agent, its first message back. So results wait here
	// until the stream ends. The run time of background work is a real sample of that tool or command, but the
	// session only spends the launch on it: session rates count the launch, not the run.
	finished := map[string]*finishedCall{}
	var finishedOrder []*finishedCall // insertion order
	named := map[string]string{}      // agent name -> tool_use_id of its latest launch

	record := func(c pendingCall, dur float64, hasDur bool, res cclog.Result, active float64, hasActive bool) {
		kept := 0.0
		if hasDur {
			kept = a.addToolTime(project, c.tool, dur, &res)
		}
		if hasActive {
			kept = active
		}
		sess(c.model).record(c.turnNo, kept)
	}
	isBackground := func(c pendingCall, res cclog.Result) bool { return res.Launched || c.tool.Background }

	for i := range events {
		ev := &events[i]
		switch ev.Kind {
		case cclog.KindTurn:
			if ev.Model == "" || ev.Model[0] == '<' {
				continue
			}
			model = ev.Model
			m := a.model(model)
			turnNo++
			a.TurnsSeen++
			if ev.Ctx != 0 {
				a.TurnsWithUsage++
			}
			lines := 0
			for k := range ev.Tools {
				if cclog.EditTools[ev.Tools[k].Name] {
					lines += ev.Tools[k].WrittenLines
				}
			}
			dur := ev.End - ev.Start
			if dur > 0 && dur <= cclog.StallSeconds {
				m.Turns = append(m.Turns, Turn{Ctx: ev.Ctx, Out: ev.Out, Dur: dur, Big: lines >= cclog.BigWriteLines, Effort: ev.Effort})
				sess(model).turnS += dur
			}
			if isMain && first && ev.Ctx != 0 {
				m.StartCtx = append(m.StartCtx, ev.Ctx)
			}
			first = false
			if prevCtx != 0 && ev.Ctx > prevCtx {
				m.Growth = append(m.Growth, ev.Ctx-prevCtx)
			}
			if ev.Ctx != 0 {
				prevCtx = ev.Ctx
			}
			if len(ev.Tools) > 0 {
				m.ToolTurns++
				m.ToolCalls += len(ev.Tools)
				sess(model).calls += len(ev.Tools)
			}
			if lines >= cclog.BigWriteLines && ev.Out != 0 {
				m.TokPerLine = append(m.TokPerLine, float64(ev.Out)/float64(lines))
			}
			for k := range ev.Tools {
				t := &ev.Tools[k]
				pending[t.ID] = pendingCall{tool: *t, model: model, turnNo: turnNo}
				if t.AgentName != "" && (t.Name == "Agent" || t.Name == "Task") {
					named[t.AgentName] = t.ID
				}
				if loop, ok := tracker.OnCall(t); ok && loop <= 30 {
					a.Loops = append(a.Loops, loop)
				}
			}
		case cclog.KindResult:
			for _, res := range ev.Results {
				tracker.OnResult(res.ID, res.Error, res.Text)
				c, ok := pending[res.ID]
				if !ok {
					continue
				}
				delete(pending, res.ID)
				fc := &finishedCall{call: c, launch: ev.TS - c.tool.TS, res: res}
				if _, exists := finished[res.ID]; !exists {
					finishedOrder = append(finishedOrder, fc)
				} else {
					// Same key assigned again: it keeps its original position.
					for k, old := range finishedOrder {
						if old == finished[res.ID] {
							finishedOrder[k] = fc
							break
						}
					}
				}
				finished[res.ID] = fc
				if isBackground(c, res) {
					a.Launches = append(a.Launches, launchSeconds(ev.TS-c.tool.TS))
				}
			}
		case cclog.KindSystem:
			toolID := ev.ToolUseID
			if toolID == "" && ev.Teammate != "" {
				if id, ok := named[ev.Teammate]; ok {
					toolID = id
					delete(named, ev.Teammate)
				}
			}
			if fc, ok := finished[toolID]; ok && toolID != "" {
				delete(finished, toolID)
				// background work: runs launch -> notice or first reply; the session spent the launch
				record(fc.call, ev.TS-fc.call.tool.TS, true, fc.res, launchSeconds(fc.launch), true)
			}
		}
	}
	for _, fc := range finishedOrder {
		if finished[fc.res.ID] != fc {
			continue // popped by a notice
		}
		if isBackground(fc.call, fc.res) {
			record(fc.call, 0, false, fc.res, launchSeconds(fc.launch), true) // no notice in this stream: run time unknown
		} else {
			record(fc.call, fc.launch, true, fc.res, 0, false)
		}
	}
	if isMain { // subagent time is already inside the main session's Agent/Task calls
		for _, name := range sessionOrder {
			s := session[name]
			if s.calls >= MinSessionCalls {
				a.model(name).SessionRates = append(a.model(name).SessionRates, (s.turnS+s.toolSeconds())/float64(s.calls))
			}
		}
	}
}

// addToolTime stores one tool duration and returns the seconds accepted (0 when filtered out). A call whose
// permission prompt a person answered, or that was denied and never ran, is no run time.
func (a *Accumulator) addToolTime(project string, t cclog.Tool, dur float64, res *cclog.Result) float64 {
	quick := cclog.IsInstant(&t)
	limit := float64(cclog.LongToolMaxSeconds)
	if quick {
		limit = cclog.QuickToolMaxSeconds
	}
	if dur < 0 || dur > limit || cclog.HumanTools[t.Name] || (res != nil && (res.Prompted || res.Denied)) {
		return 0
	}
	if t.Name == "Bash" {
		for _, key := range cclog.CommandKeys(t.Command) {
			a.addCommand(project, key, dur)
			a.addCommand("*", key, dur)
		}
		pool := "other"
		if quick {
			pool = "quick"
		}
		a.Pools[pool] = append(a.Pools[pool], dur)
	} else {
		a.Tools[t.Name] = append(a.Tools[t.Name], dur) // every tool keeps its own times: Task/Agent, WebFetch, MCP...
	}
	return dur
}

func (a *Accumulator) addCommand(project, key string, dur float64) {
	m := a.Commands[project]
	if m == nil {
		m = map[string][]float64{}
		a.Commands[project] = m
	}
	m[key] = append(m[key], dur)
}
