// Package model turns the operation counts of a task (scenarios the agent writes) into P10/P50/P90 minutes by
// Monte Carlo simulation, using the rates measured from the user's own transcripts. This is the per-call
// simulation (the "M0" model); the random numbers come from math/rand/v2's PCG with a fixed seed, so the same
// input always gives the same answer.
package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

// Range is a count that is either one number or {"low", "likely", "high"} (a triangular distribution).
type Range struct{ Low, Likely, High float64 }

// R is a fixed count.
func R(v float64) Range { return Range{v, v, v} }

// UnmarshalJSON accepts a number, null (0) or an object. The three values are sorted,
// so {"low": 5, "likely": 1, "high": 3} reads as 1, 3, 5.
func (r *Range) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*r = Range{}
		return nil
	}
	if b[0] == '{' {
		var o struct{ Low, Likely, High float64 }
		// keys are lower case in the schema
		var raw map[string]float64
		if err := json.Unmarshal(b, &raw); err != nil {
			return err
		}
		o.Low, o.Likely, o.High = raw["low"], raw["likely"], raw["high"]
		v := []float64{o.Low, o.Likely, o.High}
		sort.Float64s(v)
		*r = Range{v[0], v[1], v[2]}
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err != nil {
		return fmt.Errorf("a count must be a number or {low, likely, high}: %w", err)
	}
	*r = Range{v, v, v}
	return nil
}

// Command is a shell command the task runs, declared once so its time can be looked up.
type Command struct {
	Cmd              string   `json:"cmd"`
	Verify           bool     `json:"verify"`
	FallbackSeconds  *float64 `json:"fallback_seconds"`
	FixedSeconds     *float64 `json:"fixed_seconds"`
	RemainingSeconds *float64 `json:"remaining_seconds"`
	Job              string   `json:"job"`
}

// fixed is the known duration of a declared command (fixed_seconds, or remaining_seconds for a job that is
// already running).
func (c *Command) fixed() (float64, bool) {
	switch {
	case c.FixedSeconds != nil:
		return *c.FixedSeconds, true
	case c.RemainingSeconds != nil:
		return *c.RemainingSeconds, true
	}
	return 0, false
}

// ToolDecl declares a non-shell tool with a fallback time for when nothing was measured.
type ToolDecl struct {
	Tool            string   `json:"tool"`
	FallbackSeconds *float64 `json:"fallback_seconds"`
}

// Scenario is one way the task may go, with a weight.
type Scenario struct {
	Name        string           `json:"name"`
	Weight      *float64         `json:"weight"`
	Reads       Range            `json:"reads"`
	Searches    Range            `json:"searches"`
	Edits       Range            `json:"edits"`
	FixLoops    Range            `json:"fix_loops"`
	WriteLines  Range            `json:"write_lines"`
	ReadLines   Range            `json:"read_lines"`
	Runs        map[string]Range `json:"runs"`
	Tools       map[string]Range `json:"tools"`
	Background  map[string]Range `json:"background"`
	normWeight  float64
	displayName string
}

// Input is what the agent hands to the estimator.
type Input struct {
	Task               string     `json:"task"`
	TaskType           string     `json:"task_type"`
	Project            string     `json:"project"`
	Worker             string     `json:"worker"`
	WorkerModel        string     `json:"worker_model"`
	WorkerEffort       string     `json:"worker_effort"`
	FreshWorker        bool       `json:"fresh_worker"`
	StartContextTokens *float64   `json:"start_context_tokens"`
	SpeedSpread        *bool      `json:"speed_spread"`
	Commands           []Command  `json:"commands"`
	Tools              []ToolDecl `json:"tools"`
	Scenarios          []Scenario `json:"scenarios"`
}

// Parse reads an Input from JSON.
func Parse(data []byte) (*Input, error) {
	var in Input
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, err
	}
	return &in, nil
}

// ScenariosOf returns the scenarios with weights that sum to 1 (a missing weight counts as 1).
func ScenariosOf(in *Input) ([]Scenario, error) {
	if len(in.Scenarios) == 0 {
		return nil, fmt.Errorf("the input has no scenarios")
	}
	out := make([]Scenario, len(in.Scenarios))
	copy(out, in.Scenarios)
	total := 0.0
	for _, s := range out {
		total += weightOf(&s)
	}
	for i := range out {
		out[i].normWeight = weightOf(&out[i]) / total
		out[i].displayName = out[i].Name
		if out[i].displayName == "" {
			out[i].displayName = fmt.Sprintf("#%d", i+1)
		}
	}
	return out, nil
}

func weightOf(s *Scenario) float64 {
	if s.Weight == nil {
		return 1
	}
	return *s.Weight
}

// Weight is the normalised weight of a scenario returned by ScenariosOf.
func (s *Scenario) NormWeight() float64 { return s.normWeight }

// ExpectedScenario is the heaviest scenario (the first one on a tie).
func ExpectedScenario(sc []Scenario) *Scenario {
	best := 0
	for i := range sc {
		if sc[i].normWeight > sc[best].normWeight {
			best = i
		}
	}
	return &sc[best]
}

// LikelyCounts are the comparable counts of one scenario (likely values), the same fields compare measures.
type LikelyCounts struct {
	Reads, Searches, Edits, FixLoops, WriteLines, Bookkeeping, OtherCalls, Commands float64
}

// CommandNames are the shell commands an input declares (a background entry named like one is a command,
// otherwise a tool).
func CommandNames(in *Input) map[string]bool {
	m := map[string]bool{}
	for _, c := range in.Commands {
		m[c.Cmd] = true
	}
	return m
}

func sumLikely(m map[string]Range, keep func(string) bool) float64 {
	t := 0.0
	for k, v := range m {
		if keep(k) {
			t += v.Likely
		}
	}
	return t
}

// Likely computes the likely counts of a scenario. `commands` names the declared shell commands.
func (s *Scenario) Likely(commands map[string]bool, bookkeeping func(string) bool) LikelyCounts {
	out := LikelyCounts{Reads: s.Reads.Likely, Searches: s.Searches.Likely, Edits: s.Edits.Likely,
		FixLoops: s.FixLoops.Likely, WriteLines: s.WriteLines.Likely}
	out.Bookkeeping = sumLikely(s.Tools, bookkeeping)
	out.OtherCalls = sumLikely(s.Tools, func(k string) bool { return !bookkeeping(k) }) +
		sumLikely(s.Background, func(k string) bool { return !commands[k] })
	out.Commands = sumLikely(s.Runs, func(string) bool { return true }) + out.FixLoops +
		sumLikely(s.Background, func(k string) bool { return commands[k] })
	return out
}
