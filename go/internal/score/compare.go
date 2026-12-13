package score

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/estimate"
	"claude-howlong/internal/measure"
	"claude-howlong/internal/model"
	"claude-howlong/internal/rates"
)

// Fields are the counts an estimate predicts and a window measures, in the order the report prints them.
var Fields = []string{"reads", "searches", "edits", "other_calls", "bookkeeping", "commands", "fix_loops", "write_lines"}

func fmtf(x float64, digits int) string { return strconv.FormatFloat(x, 'f', digits, 64) }

func round2(x float64) *float64 { v := rates.Round(x, 2); return &v }

// ActualCounts are the measured counts by field name.
func ActualCounts(c measure.Counts) map[string]int {
	return map[string]int{"reads": c.Reads, "searches": c.Searches, "edits": c.Edits, "other_calls": c.OtherCalls,
		"bookkeeping": c.Bookkeeping, "commands": c.Commands, "fix_loops": c.FixLoops, "write_lines": c.WriteLines}
}

func predictedCounts(lc model.LikelyCounts) map[string]float64 {
	return map[string]float64{"reads": lc.Reads, "searches": lc.Searches, "edits": lc.Edits, "other_calls": lc.OtherCalls,
		"bookkeeping": lc.Bookkeeping, "commands": lc.Commands, "fix_loops": lc.FixLoops, "write_lines": lc.WriteLines}
}

func scenarioName(s *model.Scenario) string {
	if s.Name == "" {
		return "single"
	}
	return s.Name
}

// plan is what an estimate said it would do, read back from its counts.
type plan struct {
	scenarios []model.Scenario
	commands  map[string]bool
}

func planOf(est estimate.Record) (*plan, error) {
	data, err := json.Marshal(est.Counts)
	if err != nil {
		return nil, err
	}
	in, err := model.Parse(data)
	if err != nil {
		return nil, err
	}
	sc, err := model.ScenariosOf(in)
	if err != nil {
		return nil, err
	}
	return &plan{sc, model.CommandNames(in)}, nil
}

func (p *plan) likely(s *model.Scenario) map[string]float64 {
	return predictedCounts(s.Likely(p.commands, func(k string) bool { return cclog.BookkeepingTools[k] }))
}

// closest is the scenario whose likely counts are nearest (in log space) to what happened.
func (p *plan) closest(act map[string]int) string {
	best, bestD := 0, math.Inf(1)
	for i := range p.scenarios {
		pred := p.likely(&p.scenarios[i])
		d := 0.0
		for _, f := range Fields {
			d += math.Abs(math.Log((float64(act[f]) + 1) / (pred[f] + 1)))
		}
		if d < bestD {
			best, bestD = i, d
		}
	}
	return scenarioName(&p.scenarios[best])
}

// PrintScore tells how an estimate compared with what happened, and returns the scenario the run looked most like.
func PrintScore(w io.Writer, est estimate.Record, a *measure.Actual, session string, exact bool, p *plan) string {
	main := model.ExpectedScenario(p.scenarios)
	pred := p.likely(main)
	act := ActualCounts(a.Counts)
	verdict := "inside P10-P90"
	if a.ActiveMin > est.P90 {
		verdict = "ABOVE P90"
	} else if a.ActiveMin < est.P10 {
		verdict = "BELOW P10"
	}
	p10 := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }
	p10("Estimate %s [%s]: %s", est.ID, orOther(est.TaskType), est.Task)
	how := "guessed"
	if exact {
		how = "matched by estimate id"
	}
	p10("Session: %s (%s)", filepath.Base(session), how)
	if !exact {
		p10("WARNING: estimate id not found in any transcript; session guessed by project. Pass --session to be sure.")
	}
	base := ""
	if est.Baseline != nil && *est.Baseline != 0 {
		base = " | simple baseline " + fmtf(*est.Baseline, 1) + " min"
	}
	p10("Predicted P10 %.1f | P50 %.1f | P90 %.1f min%s", est.P10, est.P50, est.P90, base)
	p10("Actual AI time %.1f min -> %s  (wall %.1f, human waits %.1f and waits for background work %.1f excluded)",
		a.ActiveMin, verdict, a.WallMin, a.HumanMin, a.BackgroundWaitMin)
	p10("Actual split: model %.1f min in %d turns (predicted ~%.0f) | tools+commands %.1f min",
		a.ModelMin, a.Turns, est.MedianTurns, a.ActiveMin-a.ModelMin)
	if a.SubagentCalls > 0 {
		p10("Inside subagents: %d turns, %d tool calls (their time is already inside the Task/Agent calls)", a.SubagentTurns, a.SubagentCalls)
	}
	p10("%-12s%10s%8s   (predicted = main scenario '%s')", "count", "predicted", "actual", scenarioName(main))
	for _, f := range Fields {
		p10("%-12s%10.0f%8d", f, pred[f], act[f])
	}
	closest := p.closest(act)
	if len(p.scenarios) > 1 {
		for i := range p.scenarios {
			if scenarioName(&p.scenarios[i]) == closest {
				p10("The run looked most like scenario '%s' (you gave it %.0f%%).", closest, p.scenarios[i].NormWeight()*100)
				break
			}
		}
	}
	worst, worstMiss := "", 0.0
	for _, f := range Fields {
		miss := math.Log((float64(act[f]) + 1) / (pred[f] + 1))
		if math.Abs(miss) > math.Abs(worstMiss) || worst == "" {
			worst, worstMiss = f, miss
		}
	}
	if math.Abs(worstMiss) > math.Log(1.5) {
		word := "over"
		if worstMiss > 0 {
			word = "under"
		}
		p10("Biggest miss: %s %s-counted (%.0f vs %d). Fix the counting rule, not a multiplier.", worst, word, pred[worst], act[worst])
	}
	if a.Turns > 0 {
		p10("Seconds per model turn this run: %.1f (if far from calibration, run `ate calibrate`)", a.ModelMin*60/float64(a.Turns))
	}
	return closest
}

func orOther(s string) string {
	if s == "" {
		return "other"
	}
	return s
}

// ScoreAndLog measures the window after an estimate, prints the score to w, and stores it in the scored rows
// (replacing an earlier score of the same estimate). status "open": the window is still running, so the row is not
// learned from yet. It returns the stored row.
func ScoreAndLog(w io.Writer, est estimate.Record, session string, exact bool, until float64,
	events []cclog.Event, side [][]cclog.Event, status, window string) (estimate.Scored, error) {
	p, err := planOf(est)
	if err != nil {
		return StoreUnscored(est, session, "the estimate has no scenarios to compare with")
	}
	a := measure.Measure(events, side, est.TS, until)
	closest := PrintScore(w, est, a, session, exact, p)
	main := model.ExpectedScenario(p.scenarios)
	turns, sub := a.Turns, a.SubagentCalls
	row := estimate.Scored{EstimateID: est.ID, Session: session, ExactSession: &exact, Task: est.Task, TaskType: orOther(est.TaskType),
		P10: est.P10, P50: est.P50, P90: est.P90,
		RawP10: ptr(rawOf(est, est.RawP10, est.P10)), RawP50: ptr(rawOf(est, est.RawP50, est.P50)), RawP90: ptr(rawOf(est, est.RawP90, est.P90)),
		ActiveMin: round2(a.ActiveMin), HumanMin: round2(a.HumanMin), BackgroundWaitMin: round2(a.BackgroundWaitMin),
		Turns: &turns, SubagentCalls: &sub, Baseline: est.Baseline, MainScenario: scenarioName(main), ClosestScenario: closest,
		Predicted: p.likely(main), Actual: ActualCounts(a.Counts), Status: status, Window: window}
	return StoreRow(row)
}

// CompareOptions of a manual comparison.
type CompareOptions struct {
	ID      string  // estimate id (default: the latest)
	Session string  // transcript (default: the one containing the estimate id)
	Until   float64 // ignore activity after this Unix time (+Inf = none)
	Now     float64
}

// Compare scores one estimate by hand, on the whole session after it (or up to Until).
func Compare(w io.Writer, o CompareOptions) error {
	if o.Until == 0 {
		o.Until = inf
	}
	var est *estimate.Record
	all := estimate.LoadEstimates()
	for i := len(all) - 1; i >= 0; i-- {
		if o.ID == "" || all[i].ID == o.ID {
			est = &all[i]
			break
		}
	}
	if est == nil {
		return errors.New("Estimate not found.")
	}
	session, exact := o.Session, true
	if session == "" {
		var ok bool
		if session, exact, ok = FindSession(*est); !ok {
			return errors.New("No session activity found after this estimate. Pass --session.")
		}
	}
	win := ResolveWindow(*est, session, o.Now, inf, o.Until, true)
	switch win.Kind {
	case "unscored":
		if _, err := StoreUnscored(*est, session, win.Reason); err != nil {
			return err
		}
		fmt.Fprintf(w, "Estimate %s left unscored: %s.\n", est.ID, win.Reason)
		return nil
	case "agent":
		fmt.Fprintf(w, "Measured on the transcript of agent '%s', which did the work.\n", win.Worker)
		_, err := ScoreAndLog(w, *est, session, exact, o.Until, win.Events, nil, "final", "agent")
		return err
	}
	main, side := SessionStreams(session, est.TS)
	if len(main) == 0 {
		return fmt.Errorf("No activity after the estimate in %s. Pass --session.", session)
	}
	_, err := ScoreAndLog(w, *est, session, exact, o.Until, main, side, "final", "session")
	return err
}

// Report summarises every final comparison.
func Report(w io.Writer) error {
	every := estimate.LoadScored()
	var rows []estimate.Scored
	left := map[string]int{}
	for _, r := range every {
		if r.IsFinal() {
			rows = append(rows, r)
		} else {
			status := r.Status
			if status == "" {
				status = "unknown"
			}
			left[status]++
		}
	}
	notCounted := ""
	if len(left) > 0 {
		notCounted = fmt.Sprintf("%v", left)
	}
	if len(rows) == 0 {
		msg := "No comparisons yet."
		if notCounted != "" {
			msg += " Not counted: " + notCounted
		}
		return errors.New(msg)
	}
	inside := 0
	var ratios []float64
	for _, r := range rows {
		if r.P10 <= *r.ActiveMin && *r.ActiveMin <= r.P90 {
			inside++
		}
		if r.P50 != 0 {
			ratios = append(ratios, *r.ActiveMin/r.P50)
		}
	}
	medRatio := 0.0
	if len(ratios) > 0 {
		medRatio = rates.Median(ratios)
	}
	fmt.Fprintf(w, "Comparisons: %d | inside P10-P90: %d/%d (aim ~80%%) | median actual/P50: %.2f (1.00 = no bias)\n",
		len(rows), inside, len(rows), medRatio)
	if len(left) > 0 {
		keys := sortedKeys(left)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = fmt.Sprintf("%d %s", left[k], k)
		}
		fmt.Fprintf(w, "Not counted: %s (open = window still running; unscored = no window could measure it; invalid = marked by hand)\n",
			strings.Join(parts, ", "))
	}
	fmt.Fprintln(w, "Median actual/predicted per count (1.00 = unbiased; >1 = estimator under-counts):")
	for _, f := range Fields {
		vals := make([]float64, len(rows))
		for i, r := range rows { // older rows lack new fields
			vals[i] = (float64(r.Actual[f]) + 1) / (r.Predicted[f] + 1)
		}
		fmt.Fprintf(w, "  %-12s%.2f\n", f, rates.Median(vals))
	}
	byType := map[string][]float64{}
	for _, r := range rows {
		if *r.ActiveMin > 0 {
			t := orOther(r.TaskType)
			byType[t] = append(byType[t], math.Abs(r.P50-*r.ActiveMin) / *r.ActiveMin)
		}
	}
	var parts []string
	for _, t := range sortedKeys(byType) {
		parts = append(parts, fmt.Sprintf("%s %.0f%% (n=%d)", t, rates.Median(byType[t])*100, len(byType[t])))
	}
	fmt.Fprintln(w, "Typical P50 error by task type: "+strings.Join(parts, " | "))
	rough := 0
	for _, r := range rows {
		if r.ClosestScenario != "" && r.MainScenario != "" && r.ClosestScenario != r.MainScenario {
			rough++
		}
	}
	fmt.Fprintf(w, "Runs that did not follow the main scenario: %d/%d\n", rough, len(rows))
	var full, simple []float64
	closer := 0
	for _, r := range rows {
		if r.Baseline == nil || *r.Baseline == 0 || *r.ActiveMin <= 0 {
			continue
		}
		a := *r.ActiveMin
		full = append(full, math.Abs(r.P50-a)/a)
		simple = append(simple, math.Abs(*r.Baseline-a)/a)
		if math.Abs(r.P50-a) < math.Abs(*r.Baseline-a) {
			closer++
		}
	}
	if len(full) > 0 {
		fmt.Fprintf(w, "Typical error: full model %.0f%% | simple baseline %.0f%% | full model closer in %d/%d\n",
			rates.Median(full)*100, rates.Median(simple)*100, closer, len(full))
		fmt.Fprintln(w, "If after ~10 tasks the baseline is as accurate, the simulation is not worth keeping.")
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Rescore scores estimates again with the window rules of the Stop hook (the right worker, unscored when no
// window fits, open while running). Without ids it takes every scored estimate. For rows stored by older versions.
func Rescore(w io.Writer, ids []string, now float64) error {
	rows := map[string]estimate.Scored{}
	var order []string
	for _, r := range estimate.LoadScored() {
		if _, ok := rows[r.EstimateID]; !ok {
			order = append(order, r.EstimateID)
		}
		rows[r.EstimateID] = r
	}
	ests := map[string]estimate.Record{}
	for _, e := range estimate.LoadEstimates() {
		ests[e.ID] = e
	}
	wanted := ids
	if len(wanted) == 0 {
		wanted = order
	}
	bySession := map[string]map[string]bool{}
	var sessions []string
	for _, id := range wanted {
		est, ok := ests[id]
		if !ok {
			fmt.Fprintf(w, "%s: no such estimate\n", id)
			continue
		}
		session := rows[id].Session
		if session == "" {
			session, _, ok = FindSession(est)
		}
		if !ok || !isFile(session) {
			fmt.Fprintf(w, "%s: no transcript found\n", id)
			continue
		}
		if bySession[session] == nil {
			bySession[session] = map[string]bool{}
			sessions = append(sessions, session)
		}
		bySession[session][id] = true
	}
	for _, session := range sessions {
		scored, err := ScoreSession(session, now, bySession[session], true)
		if err != nil {
			return err
		}
		got := map[string]estimate.Scored{}
		for _, r := range scored {
			got[r.EstimateID] = r
		}
		for _, id := range sortedKeys(bySession[session]) {
			r, ok := got[id]
			switch {
			case !ok:
				fmt.Fprintf(w, "%s: not scored (superseded by a later estimate, or no work in its window yet)\n", id)
			case r.ActiveMin != nil:
				win := r.Window
				if win == "" {
					win = "session"
				}
				fmt.Fprintf(w, "%s: %s | %s window | actual %.1f min vs P50 %.1f\n", id, r.Status, win, *r.ActiveMin, r.P50)
			default:
				why := r.Reason
				if why == "" {
					why = r.InvalidReason
				}
				fmt.Fprintf(w, "%s: %s | %s\n", id, r.Status, why)
			}
		}
	}
	return nil
}
