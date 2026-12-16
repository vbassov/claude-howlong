// Package measure turns a stream of events into what happened in a time window: counts, active time and where
// the time went. Both the scorer and the backtest use it, so predicted and actual counts share definitions.
package measure

import (
	"math"
	"sort"
	"strings"

	"claude-howlong/internal/cclog"
)

// Counts are the work counted in a window, with the field names `ate estimate` and the agent use.
type Counts struct {
	Reads, Searches, Edits, OtherCalls, Bookkeeping, Commands, FixLoops, WriteLines int
}

// Request is one typed request: from a human message to just before the next one.
type Request struct {
	Start float64
	Until float64 // +Inf for the last one
	Text  string
}

// Requests lists the typed requests of a main stream.
func Requests(events []cclog.Event) []Request {
	var humans []*cclog.Event
	for i := range events {
		if events[i].Kind == cclog.KindHuman {
			humans = append(humans, &events[i])
		}
	}
	reqs := make([]Request, len(humans))
	for i, h := range humans {
		until := math.Inf(1)
		if i+1 < len(humans) {
			until = humans[i+1].TS - 0.001
		}
		reqs[i] = Request{Start: h.TS, Until: until, Text: h.Text}
	}
	return reqs
}

// estimatorCommand: the estimator's own program never counts as work. The agent runs it by its path inside the data
// folder (~/.claude/claude-howlong/bin/ate), so that path is what is matched: a project folder that happens to be
// called claude-howlong is not.
func estimatorCommand(cmd string) bool {
	path := strings.ReplaceAll(cmd, `\`, "/")
	return strings.Contains(path, ".claude/claude-howlong") || (cclog.Codex && (strings.Contains(path, "/bin/ate codex ") || strings.Contains(path, "/bin/ate.ps1") && strings.Contains(path, " codex ")))
}

// IsWork is a tool call that does the task: not task-list bookkeeping, not the estimator's own program.
func IsWork(t *cclog.Tool) bool {
	if cclog.ToolCategory(t.Name) == "bookkeeping" {
		return false
	}
	return !(t.Name == "Bash" && estimatorCommand(t.Command))
}

// FirstHuman is the time of the first human message in [estTS, until]: the "go" that follows an estimate.
func FirstHuman(events []cclog.Event, estTS, until float64) (float64, bool) {
	for i := range events {
		e := &events[i]
		if e.Kind == cclog.KindHuman && estTS <= e.TS && e.TS <= until {
			return e.TS, true
		}
	}
	return 0, false
}

// workBefore says whether the worker changed something (an Edit or Write call) in a turn that ended after the
// estimate and before limit. Reading, searching and running commands do not count: right after an estimate the
// worker often reads, measures or reports while it waits for the go, and that is not the task. Counting them made
// the user's "go" look like a new request, which closed the window before the work began.
func workBefore(events []cclog.Event, estTS, limit float64) bool {
	for i := range events {
		e := &events[i]
		if e.Kind == cclog.KindTurn && estTS <= e.End && e.End < limit {
			for j := range e.Tools {
				if cclog.EditTools[e.Tools[j].Name] {
					return true
				}
			}
		}
	}
	return false
}

// WorkStart is when the work began: normally the first human message after the estimate (the "go"); but if the
// worker already changed something before any human message, the work began at the estimate itself.
func WorkStart(events []cclog.Event, estTS, until float64) float64 {
	firstHuman, found := FirstHuman(events, estTS, until)
	if !found || workBefore(events, estTS, firstHuman) {
		return estTS
	}
	return firstHuman
}

// WorkBegun says whether the estimated work has started: the user gave the go, or the worker already changed
// something. While it is false the session has only shown the estimate.
func WorkBegun(events []cclog.Event, estTS, until float64) bool {
	if _, found := FirstHuman(events, estTS, until); found {
		return true
	}
	return workBefore(events, estTS, math.Inf(1))
}

// Split says where the active time of a window went.
type Split struct {
	ModelS    float64 // model turns
	ToolS     float64 // waiting for tools and commands
	OtherS    float64 // the rest (system lines, gaps)
	SlowToolS float64 // time inside single foreground calls of SlowToolSeconds or more (part of ToolS)
	// Parts of OtherS: time before a turn that no event accounts for (ignored lines), and gaps ending at a
	// system line that was not an idle wake-up.
	OtherTurnS, OtherSystemS float64
	ByTool                   map[string]float64 // ToolS per tool ("Read", "Bash:npm run", ...)
}

// SlowToolSeconds marks a single call as slow.
const SlowToolSeconds = 60.0

// Actual is what happened in a window.
type Actual struct {
	Start, End                           float64
	WallMin, HumanMin, BackgroundWaitMin float64
	ActiveMin, ModelMin                  float64
	Turns                                int
	Counts                               Counts
	SubagentTurns, SubagentCalls         int
	Runs                                 map[string]int // shell commands run, as typed
	RunOrder                             []string       // Runs in order of first appearance
	Tools                                map[string]int // other tools by name
	Background                           map[string]int
	BackgroundCommands                   []string
	FirstCtx                             int64
	Model, Effort                        string
	Split                                Split
}

// counter counts strings and remembers the order of first appearance, so top() breaks ties by it.
type counter struct {
	order []string
	n     map[string]int
}

func newCounter() *counter { return &counter{n: map[string]int{}} }

func (c *counter) add(k string) {
	if _, ok := c.n[k]; !ok {
		c.order = append(c.order, k)
	}
	c.n[k]++
}

func (c *counter) top() string {
	best, bestN := "", 0
	for _, k := range c.order {
		if c.n[k] > bestN {
			best, bestN = k, c.n[k]
		}
	}
	return best
}

type asked struct {
	name string
	ts   float64
}

// Measure reports what happened in one window. Active time = wall time minus human waits minus the time the
// session sat idle waiting for background work. side are the event lists of subagents (may be nil).
func Measure(events []cclog.Event, side [][]cclog.Event, estTS, until float64) *Actual {
	start := WorkStart(events, estTS, until)
	a := &Actual{Runs: map[string]int{}, Tools: map[string]int{}, Background: map[string]int{}}
	a.Split.ByTool = map[string]float64{}
	models, efforts := newCounter(), newCounter()
	bgCmds := map[string]bool{}
	tracker := cclog.NewRetryTracker()
	pendingAsk := map[string]asked{}
	callName := map[string]string{} // tool id -> attribution key
	callTS := map[string]float64{}
	bgIDs := cclog.BackgroundIDs(events)
	running := map[string]bool{}
	idle := false
	var modelS, humanS, bgWaitS float64
	prev, last := start, start
	for i := range events {
		ev := &events[i]
		t := ev.TS
		if ev.Kind == cclog.KindTurn {
			t = ev.End
		}
		if t < start || t > until {
			continue
		}
		gap := math.Max(0, t-prev)
		switch ev.Kind {
		case cclog.KindHuman:
			humanS += gap
			idle = false
		case cclog.KindTurn:
			a.Turns++
			models.add(ev.Model)
			efforts.add(ev.Effort)
			if a.FirstCtx == 0 {
				a.FirstCtx = ev.Ctx
			}
			own := math.Max(0, ev.End-math.Max(ev.Start, start))
			modelS += own
			a.Split.ModelS += own
			if rest := gap - own; rest > 0 {
				a.Split.OtherS += rest
				a.Split.OtherTurnS += rest
			}
			for j := range ev.Tools {
				tool := &ev.Tools[j]
				category := cclog.ToolCategory(tool.Name)
				addCount(&a.Counts, category)
				command := tool.Command
				key := tool.Name
				if tool.Name == "Bash" {
					if ks := cclog.CommandKeys(command); len(ks) > 0 {
						key = "Bash:" + ks[len(ks)-1]
					}
				}
				callName[tool.ID], callTS[tool.ID] = key, tool.TS
				if bgIDs[tool.ID] {
					if category == "commands" {
						a.Background[command]++
						bgCmds[command] = true
					} else {
						a.Background[tool.Name]++
					}
				} else {
					running[tool.ID] = true
					if category == "commands" {
						if _, ok := a.Runs[command]; !ok {
							a.RunOrder = append(a.RunOrder, command)
						}
						a.Runs[command]++
					} else if category == "other_calls" || category == "bookkeeping" {
						a.Tools[tool.Name]++
					}
				}
				if cclog.EditTools[tool.Name] {
					a.Counts.WriteLines += tool.WrittenLines
				}
				if _, ok := tracker.OnCall(tool); ok {
					a.Counts.FixLoops++
				}
				if cclog.HumanTools[tool.Name] || (!bgIDs[tool.ID] && cclog.IsInstant(tool)) {
					pendingAsk[tool.ID] = asked{tool.Name, tool.TS}
				}
			}
			idle = len(ev.Tools) == 0 && len(running) == 0
		case cclog.KindResult:
			humanGap := false
			for _, res := range ev.Results {
				delete(running, res.ID)
				tracker.OnResult(res.ID, res.Error, res.Text)
				q, ok := pendingAsk[res.ID]
				delete(pendingAsk, res.ID)
				// The user answering a question, or an instant call taking 30+ s or marked as answered at a
				// permission prompt, is a human wait, not AI time.
				if cclog.HumanTools[q.name] || (ok && q.name != "" && (res.Prompted || ev.TS-q.ts > cclog.QuickToolMaxSeconds)) {
					humanS += gap
					humanGap = true
				}
			}
			if !humanGap {
				a.Split.ToolS += gap
				share := gap / float64(max(1, len(ev.Results)))
				for _, res := range ev.Results {
					key := callName[res.ID]
					if key == "" {
						key = "(unknown)"
					}
					a.Split.ByTool[key] += share
					if d := ev.TS - callTS[res.ID]; d >= SlowToolSeconds && !bgIDs[res.ID] {
						a.Split.SlowToolS += math.Min(d, gap)
					}
				}
			}
			idle = false
		default: // system
			if idle && ev.Notice {
				bgWaitS += gap
			} else {
				a.Split.OtherS += gap
				a.Split.OtherSystemS += gap
			}
		}
		prev, last = t, t
	}
	for _, stream := range side {
		for i := range stream {
			ev := &stream[i]
			if ev.Kind == cclog.KindTurn && start <= ev.End && ev.End <= until {
				a.SubagentTurns++
				a.SubagentCalls += len(ev.Tools)
			}
		}
	}
	wall := last - start
	a.Start, a.End = start, last
	a.WallMin, a.HumanMin, a.BackgroundWaitMin = wall/60, humanS/60, bgWaitS/60
	a.ActiveMin = (wall - humanS - bgWaitS) / 60
	a.ModelMin = modelS / 60
	for c := range bgCmds {
		a.BackgroundCommands = append(a.BackgroundCommands, c)
	}
	sort.Strings(a.BackgroundCommands)
	a.Model, a.Effort = models.top(), efforts.top()
	return a
}

func addCount(c *Counts, category string) {
	switch category {
	case "reads":
		c.Reads++
	case "searches":
		c.Searches++
	case "edits":
		c.Edits++
	case "commands":
		c.Commands++
	case "bookkeeping":
		c.Bookkeeping++
	default:
		c.OtherCalls++
	}
}
