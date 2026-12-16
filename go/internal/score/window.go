package score

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/estimate"
	"claude-howlong/internal/measure"
)

// Which window measures an estimate. The work of a background agent is in that agent's own transcript, not in the
// session that asked; work spread over days fits no single window. Such estimates are scored on the right window or
// left unscored with a reason - never stored with a wrong actual time.
const (
	MultiSessionMin      = 480.0  // a model P50 over a working day spans sessions: unscored unless an end is given
	AgentQuietSeconds    = 1800.0 // an agent transcript silent this long has ended its run
	UnmatchedGraceSecond = 3600.0 // time an agent named by an estimate gets to start before it is left unscored
)

var inf = math.Inf(1)

func isSubagentPath(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == "subagents" {
			return true
		}
	}
	return false
}

func parseOpts(since, until float64) cclog.Options {
	o := cclog.DefaultOptions()
	o.Since, o.Until = since, until
	return o
}

func loadStreams(path string, since, until float64) []*cclog.Stream {
	f, err := cclog.NewParser(parseOpts(since, until)).LoadFile(path)
	if err != nil {
		return nil
	}
	return f.Streams
}

// FindSession is the session whose transcript contains this estimate's id (exact). It falls back to the busiest
// session of the same project, flagged as a guess (exact false). ok is false when there is none.
func FindSession(est estimate.Record) (path string, exact, ok bool) {
	files := cclog.FindTranscripts(est.TS)
	id := []byte(est.ID)
	var mainHits, subHits []string
	for _, p := range files {
		data, err := os.ReadFile(p)
		if err != nil || !bytes.Contains(data, id) {
			continue
		}
		if isSubagentPath(p) {
			subHits = append(subHits, p)
		} else {
			mainHits = append(mainHits, p)
		}
	}
	if len(mainHits) > 0 {
		best, bestTime := "", time.Time{}
		for _, p := range mainHits {
			if info, err := os.Stat(p); err == nil && (best == "" || info.ModTime().After(bestTime)) {
				best, bestTime = p, info.ModTime()
			}
		}
		return best, true, best != ""
	}
	for _, p := range subHits { // <project>/<session>/subagents/agent-x.jsonl -> <project>/<session>.jsonl
		dir := filepath.Dir(filepath.Dir(p))
		parent := filepath.Join(filepath.Dir(dir), filepath.Base(dir)+".jsonl")
		if _, err := os.Stat(parent); err == nil {
			return parent, true, true
		}
	}
	best, bestN := "", -1
	for _, p := range files {
		if isSubagentPath(p) {
			continue
		}
		for _, s := range loadStreams(p, est.TS, inf) {
			if s.Name == "main" && cclog.NormPath(s.CWD) == est.Project && len(s.Events) > bestN {
				best, bestN = p, len(s.Events)
			}
		}
	}
	return best, false, best != ""
}

func subagentFiles(session string) []string {
	dir := filepath.Join(filepath.Dir(session), strings.TrimSuffix(filepath.Base(session), filepath.Ext(session)), "subagents")
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	sort.Strings(files)
	return files
}

// SessionStreams are the main-session events, plus the event lists of every subagent of that session.
func SessionStreams(path string, since float64) (main []cclog.Event, side [][]cclog.Event) {
	for _, s := range loadStreams(path, since, inf) {
		if s.Name == "main" {
			main = s.Events
		} else {
			side = append(side, s.Events)
		}
	}
	for _, sub := range subagentFiles(path) {
		for _, s := range loadStreams(sub, since, inf) {
			side = append(side, s.Events)
		}
	}
	return main, side
}

// AgentRun is one subagent transcript of a session, with the name, description and type it was launched with
// (agent-x.meta.json next to agent-x.jsonl; empty when Claude Code wrote none).
type AgentRun struct {
	Path, ID, Name, Description, Type string
	Finished                          bool
}

// AgentRuns lists every subagent transcript of a session.
func AgentRuns(session string) []AgentRun {
	var runs []AgentRun
	for _, p := range subagentFiles(session) {
		stem := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		var meta struct {
			Name        any `json:"name"`
			Description any `json:"description"`
			AgentType   any `json:"agentType"`
			Finished    any `json:"finished"`
		}
		if data, err := os.ReadFile(strings.TrimSuffix(p, ".jsonl") + ".meta.json"); err == nil {
			_ = json.Unmarshal(data, &meta)
		}
		runs = append(runs, AgentRun{Path: p, ID: strings.TrimPrefix(stem, "agent-"), Name: text(meta.Name),
			Description: text(meta.Description), Type: text(meta.AgentType), Finished: truthy(meta.Finished)})
	}
	return runs
}

func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	}
	return false
}

// WorkerOf says who does the estimated work: "session" (the session that asked, the default), "agent:<name>" (a
// background agent launched with that name or description) or "multi_session" (spread over sessions or days).
func WorkerOf(est estimate.Record) string {
	w := strings.TrimSpace(text(est.Counts["worker"]))
	if w == "" {
		w = strings.TrimSpace(est.Worker)
	}
	if w == "" {
		return "session"
	}
	return w
}

// TaskEnd: the task ends where the user's next message begins a new request. Without one it is still running.
func TaskEnd(events []cclog.Event, start float64) float64 {
	for i := range events {
		if events[i].Kind == cclog.KindHuman && events[i].TS > start {
			return events[i].TS - 0.001
		}
	}
	return inf
}

// Window is the part of a transcript that measures an estimate.
type Window struct {
	Kind   string // "session", "agent", "unscored" or "none" (no work yet)
	Final  bool   // unscored only: the reason will not change, so store it
	Reason string // unscored only
	Worker string // agent only
	Events []cclog.Event
	Side   [][]cclog.Event
	Until  float64
	Closed bool // the window cannot grow any more, so its score is final
}

func eventTime(e *cclog.Event) float64 {
	if e.Kind == cclog.KindTurn {
		return e.End
	}
	return e.TS
}

// ResolveWindow decides which window measures an estimate. kind "session" runs from the go to the user's next
// message or the next estimate; "agent" is the named agent's own transcripts; "unscored" comes with a reason. until
// is an explicit end (compare --until), which also makes a multi-session estimate scorable.
func ResolveWindow(est estimate.Record, session string, now, nextTS, until float64, forceClosed bool) Window {
	worker := WorkerOf(est)
	rawP50 := est.RawP50
	if rawP50 == 0 {
		rawP50 = est.P50
	}
	if math.IsInf(until, 1) && (worker == "multi_session" || rawP50 > MultiSessionMin) {
		return Window{Kind: "unscored", Final: true,
			Reason: "spans several sessions (P50 " + fmtf(rawP50, 0) + " min); score it with `ate compare --until`"}
	}
	runs := AgentRuns(session)
	name := ""
	if strings.HasPrefix(worker, "agent:") {
		name = strings.TrimSpace(worker[len("agent:"):])
	}
	if name == "" && worker == "session" { // an estimate named after an agent it launched
		task := strings.ToLower(strings.TrimSpace(est.Task))
		if task != "" {
			for _, r := range runs {
				if task == strings.ToLower(r.Name) || task == strings.ToLower(r.Description) {
					name = task
					break
				}
			}
		}
	}
	if name != "" {
		wanted := strings.ToLower(name)
		type found struct {
			run    AgentRun
			events []cclog.Event
		}
		var all []found
		for _, r := range runs {
			if wanted != strings.ToLower(r.Name) && wanted != strings.ToLower(r.Description) && wanted != strings.ToLower(r.ID) {
				continue
			}
			var events []cclog.Event
			for _, s := range loadStreams(r.Path, est.TS, until) {
				events = append(events, s.Events...)
			}
			if len(events) > 0 {
				all = append(all, found{r, events})
			}
		}
		if len(all) == 0 {
			return Window{Kind: "unscored", Final: forceClosed || now-est.TS > UnmatchedGraceSecond,
				Reason: "no transcript of agent '" + name + "' after the estimate"}
		}
		sort.SliceStable(all, func(i, j int) bool { return eventTime(&all[i].events[0]) < eventTime(&all[j].events[0]) })
		var events []cclog.Event
		last, allDone := 0.0, true
		for _, f := range all {
			events = append(events, f.events...)
			allDone = allDone && f.run.Finished
		}
		for i := range events {
			last = math.Max(last, eventTime(&events[i]))
		}
		closed := forceClosed || !math.IsInf(until, 1) || allDone || now-last > AgentQuietSeconds
		return Window{Kind: "agent", Worker: name, Events: events, Until: until, Closed: closed}
	}
	main, side := SessionStreams(session, est.TS)
	hasTurn := false
	for i := range main {
		if main[i].Kind == cclog.KindTurn {
			hasTurn = true
			break
		}
	}
	// A Codex Stop also fires when the assistant only presented the estimate.
	// Avoid learning the cost of the answer while the user considers it.
	if cclog.Codex && !measure.WorkBegun(main, est.TS, until) {
		hasTurn = false
		for _, e := range main {
			for i := range e.Tools {
				if measure.IsWork(&e.Tools[i]) {
					hasTurn = true
				}
			}
		}
	}
	if !hasTurn {
		return Window{Kind: "none"}
	}
	end := math.Min(nextTS, until)
	end = math.Min(end, TaskEnd(main, measure.WorkStart(main, est.TS, end)))
	return Window{Kind: "session", Events: main, Side: side, Until: end, Closed: forceClosed || !math.IsInf(end, 1)}
}
