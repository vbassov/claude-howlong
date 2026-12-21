// Package estimate is what `ate estimate` does around the time model: the self-correction learned from scored
// estimates, the record of named long jobs, the log of every estimate, and the text the agent copies its answer from.
package estimate

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/model"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/store"
)

const (
	// Simulations is the number of draws behind a shown range (the regression path draws counts 500 times and
	// spreads the rest over residuals, so more draws only make the percentiles steadier).
	Simulations = 20000
	// MinScored scored estimates are needed before shown ranges correct themselves.
	MinScored = 10
	// RecentScored: the correction learns from the newest scored estimates only.
	RecentScored = 20
	// TargetInside is the share of real times a P10-P90 range should hold.
	TargetInside = 0.8
	// RecentJobRuns: the newest recorded runs of a named job are its samples.
	RecentJobRuns = 20
)

// ---------- named long jobs ----------

// Job is one measured run of a named long job (a test suite, a corpus run, a release build...).
type Job struct {
	Name    string  `json:"name"`
	Seconds float64 `json:"seconds"`
	TS      float64 `json:"ts"`
}

// RecordJob stores one measured run.
func RecordJob(name string, seconds float64) (Job, error) {
	name = strings.TrimSpace(name)
	if name == "" || !(seconds > 0) {
		return Job{}, errors.New("a job needs a name and a positive number of seconds")
	}
	row := Job{Name: name, Seconds: math.Round(seconds*10) / 10, TS: float64(time.Now().UnixNano()) / 1e9}
	db, err := store.Open()
	if err != nil {
		return Job{}, err
	}
	return row, db.AddJob(row.Name, row.Seconds, row.TS)
}

// LoadJobs is {job name (lower case): the newest RecentJobRuns recorded seconds}.
func LoadJobs() map[string][]float64 {
	runs := map[string][]float64{}
	db, err := store.Open()
	if err != nil {
		return runs
	}
	all, err := db.Jobs()
	if err != nil {
		return runs
	}
	for _, j := range all {
		k := strings.ToLower(strings.TrimSpace(j.Name))
		runs[k] = append(runs[k], j.Seconds)
	}
	for k, v := range runs {
		if len(v) > RecentJobRuns {
			runs[k] = v[len(v)-RecentJobRuns:]
		}
	}
	return runs
}

// JobLines lists the recorded jobs, one line each.
func JobLines(jobs map[string][]float64) []string {
	names := make([]string, 0, len(jobs))
	for n := range jobs {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		runs := jobs[n]
		out = append(out, fmt.Sprintf("%s: n=%d | median %.0f s | newest %.0f s", n, len(runs), rates.Median(runs), runs[len(runs)-1]))
	}
	if len(out) == 0 {
		out = append(out, fmt.Sprintf("No recorded jobs (%s).", store.Path()))
	}
	return out
}

// ---------- scored estimates and the self-correction ----------

// Scored is a scored row (written by compare and the Stop hook): an estimate with what really happened.
// Status "final" (or none, for rows from before statuses), "open" (the window is still running), "unscored" (no
// window could measure it; Reason says why) or "invalid" (marked by hand; InvalidReason says why).
type Scored struct {
	EstimateID        string             `json:"estimate_id"`
	Session           string             `json:"session,omitempty"`
	ExactSession      *bool              `json:"exact_session,omitempty"`
	Task              string             `json:"task"`
	TaskType          string             `json:"task_type"`
	P10               float64            `json:"p10"`
	P50               float64            `json:"p50"`
	P90               float64            `json:"p90"`
	RawP10            *float64           `json:"raw_p10,omitempty"`
	RawP50            *float64           `json:"raw_p50,omitempty"`
	RawP90            *float64           `json:"raw_p90,omitempty"`
	ActiveMin         *float64           `json:"active_min,omitempty"`
	HumanMin          *float64           `json:"human_min,omitempty"`
	BackgroundWaitMin *float64           `json:"background_wait_min,omitempty"`
	Turns             *int               `json:"turns,omitempty"`
	SubagentCalls     *int               `json:"subagent_calls,omitempty"`
	Baseline          *float64           `json:"baseline"`
	MainScenario      string             `json:"main_scenario,omitempty"`
	ClosestScenario   string             `json:"closest_scenario,omitempty"`
	Predicted         map[string]float64 `json:"predicted,omitempty"`
	Actual            map[string]int     `json:"actual,omitempty"`
	Status            string             `json:"status,omitempty"`
	Window            string             `json:"window,omitempty"`
	Reason            string             `json:"reason,omitempty"`
	InvalidReason     string             `json:"invalid_reason,omitempty"`
}

// IsFinal: a scored estimate the self-correction, the track record and the report may use: measured on a closed
// window and not marked invalid. Rows written before row statuses existed count as final.
func (s Scored) IsFinal() bool {
	return (s.Status == "" || s.Status == "final") && s.ActiveMin != nil
}

func raw(s Scored, q int) float64 {
	pick := [3]*float64{s.RawP10, s.RawP50, s.RawP90}[q]
	if pick != nil {
		return *pick
	}
	return [3]float64{s.P10, s.P50, s.P90}[q]
}

// LoadScored reads the scored rows in the order they were last written (the newest last). A row that cannot be
// read is skipped.
func LoadScored() []Scored {
	db, err := store.Open()
	if err != nil {
		return nil
	}
	blobs, err := db.Actuals()
	if err != nil {
		return nil
	}
	var out []Scored
	for _, b := range blobs {
		var s Scored
		if json.Unmarshal(b, &s) == nil {
			out = append(out, s)
		}
	}
	return out
}

// LoadEstimates reads the estimates that were given, oldest first.
func LoadEstimates() []Record {
	db, err := store.Open()
	if err != nil {
		return nil
	}
	blobs, err := db.Estimates()
	if err != nil {
		return nil
	}
	var out []Record
	for _, b := range blobs {
		var r Record
		if json.Unmarshal(b, &r) == nil && r.ID != "" {
			out = append(out, r)
		}
	}
	return out
}

// Correction is learned from the newest scored estimates: Shift is the median real / predicted time; Width the
// smallest log-space widening (or narrowing) of the model's range that would have held about 80% of those real
// times. Measured from this machine's own results, not a safety factor.
type Correction struct {
	N     int     `json:"n"`
	Shift float64 `json:"shift"`
	Width float64 `json:"width"`
}

func logSpans(p10, p50, p90 float64) (lo, hi float64) {
	if p10 > 0 && p50 > 0 {
		lo = math.Log(p50 / p10)
	}
	if p50 > 0 && p90 > 0 {
		hi = math.Log(p90 / p50)
	}
	return math.Max(lo, 0.05), math.Max(hi, 0.05)
}

// Learn returns the correction of the scored estimates, or nil with fewer than MinScored usable ones.
func Learn(all []Scored) *Correction {
	var rows []Scored
	for _, s := range all {
		if s.IsFinal() && *s.ActiveMin > 0 && raw(s, 1) > 0 {
			rows = append(rows, s)
		}
	}
	if len(rows) > RecentScored {
		rows = rows[len(rows)-RecentScored:]
	}
	if len(rows) < MinScored {
		return nil
	}
	ratios := make([]float64, len(rows))
	for i, s := range rows {
		ratios[i] = *s.ActiveMin / raw(s, 1)
	}
	shift := rates.Median(ratios)
	type span struct{ z, lo, hi float64 }
	spans := make([]span, len(rows))
	for i, s := range rows {
		lo, hi := logSpans(raw(s, 0), raw(s, 1), raw(s, 2))
		spans[i] = span{math.Log(*s.ActiveMin / (shift * raw(s, 1))), lo, hi}
	}
	width := 4.0
	for step := 10; step <= 80; step++ { // 0.5 .. 4.0
		n := 0
		for _, sp := range spans {
			if -float64(step)/20*sp.lo <= sp.z && sp.z <= float64(step)/20*sp.hi {
				n++
			}
		}
		if float64(n) >= TargetInside*float64(len(rows)) {
			width = float64(step) / 20
			break
		}
	}
	return &Correction{N: len(rows), Shift: math.Round(shift*1000) / 1000, Width: width}
}

// Apply shifts and widens a range.
func (c Correction) Apply(p10, p50, p90 float64) (float64, float64, float64) {
	lo, hi := logSpans(p10, p50, p90)
	mid := p50 * c.Shift
	return mid * math.Exp(-c.Width*lo), mid, mid * math.Exp(c.Width*hi)
}

// TrackRecord is the one-line history of how often the real time fell inside the shown range.
func TrackRecord(all []Scored) string {
	n, inside := 0, 0
	for _, s := range all {
		if s.IsFinal() {
			n++
			if s.P10 <= *s.ActiveMin && *s.ActiveMin <= s.P90 {
				inside++
			}
		}
	}
	if n == 0 {
		return "no scored estimates yet"
	}
	return fmt.Sprintf("%d of %d past estimates landed inside their range", inside, n)
}

// ---------- one estimate ----------

// Record is a stored estimate: what was asked, what was answered, and what the model said by itself.
type Record struct {
	ID          string             `json:"id"`
	TS          float64            `json:"ts"`
	Project     string             `json:"project"`
	Model       string             `json:"model"`
	WantedModel string             `json:"wanted_model,omitempty"` // the worker's model, when Model only stands in for it
	Worker      string             `json:"worker"`
	Effort      string             `json:"effort"`
	Task        string             `json:"task"`
	TaskType    string             `json:"task_type"`
	Counts      map[string]any     `json:"counts"`
	P10         float64            `json:"p10"`
	P50         float64            `json:"p50"`
	P90         float64            `json:"p90"`
	RawP10      float64            `json:"raw_p10"`
	RawP50      float64            `json:"raw_p50"`
	RawP90      float64            `json:"raw_p90"`
	Correction  *Correction        `json:"correction"`
	MedianTurns float64            `json:"median_turns"`
	RatesMade   string             `json:"rates_generated"`
	Wall        map[string]float64 `json:"wall"`
	Baseline    *float64           `json:"baseline"`
	Method      string             `json:"method,omitempty"`
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

func str(v any) string {
	s, _ := v.(string)
	return s
}

// Result is what Run returns: the record that was logged and the text that was printed.
type Result struct {
	Record *Record
	Text   string
}

// Run answers one counts JSON: loads the rates, picks the worker, simulates, applies the self-correction, logs the
// estimate and returns the text for the agent. now is the clock (tests fix it).
func Run(input []byte, now time.Time) (*Result, error) {
	input = bytes.TrimPrefix(input, []byte("\xef\xbb\xbf"))
	var counts map[string]any
	if err := json.Unmarshal(input, &counts); err != nil || counts == nil {
		return nil, fmt.Errorf("the counts must be a JSON object: %v", err)
	}
	ratesPath := filepath.Join(cclog.DataDir, "rates.json")
	data, err := os.ReadFile(ratesPath)
	if err != nil {
		return nil, fmt.Errorf("Missing %s. Run `ate calibrate` first.", ratesPath)
	}
	var r rates.Rates
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s is damaged: %v. Run `ate calibrate` again.", ratesPath, err)
	}
	project := cclog.NormPath(str(counts["project"]))

	// Unless told otherwise, the worker is the session that asked: same model, same reasoning effort, and it
	// carries on with its current context (turns get slower as context grows). "fresh_worker": a new session.
	var session cclog.TurnSettings
	if project != "" {
		session = cclog.LatestTurnSettings(project, 30, 2_000_000)
	}
	if str(counts["worker_model"]) == "" {
		fallback := "opus"
		if cclog.Codex {
			fallback = ""
		}
		counts["worker_model"] = orElse(session.Model, fallback)
	}
	if str(counts["worker_effort"]) == "" && session.Effort != "" {
		counts["worker_effort"] = session.Effort
	}
	if v, _ := counts["start_context_tokens"].(float64); v == 0 && session.Ctx > 0 && counts["fresh_worker"] != true {
		counts["start_context_tokens"] = float64(session.Ctx)
	}
	filled, _ := json.Marshal(counts)
	in, err := model.Parse(filled)
	if err != nil {
		return nil, err
	}
	name, mr, borrowed, err := model.PickModel(&r, str(counts["worker_model"]))
	if err != nil {
		return nil, err
	}
	res, err := model.Simulate(in, &r, mr, project, model.Options{N: Simulations, Jobs: LoadJobs(), ModelName: name})
	if err != nil {
		return nil, err
	}

	scored := LoadScored()
	corr := Learn(scored)
	p10, p50, p90 := res.P10, res.P50, res.P90
	if corr != nil { // known waits: the self-correction shifts only the part around them
		a, b, c := corr.Apply(res.P10-res.Floor, res.P50-res.Floor, res.P90-res.Floor)
		p10, p50, p90 = res.Floor+a, res.Floor+b, res.Floor+c
	}

	var tail [2]byte
	_, _ = rand.Read(tail[:])
	rec := &Record{ID: "E" + now.Format("20060102-150405-") + hex.EncodeToString(tail[:])[:3], TS: float64(now.UnixNano()) / 1e9,
		Project: project, Model: name, Worker: orElse(str(counts["worker"]), "session"), Effort: str(counts["worker_effort"]),
		Task: str(counts["task"]), TaskType: orElse(str(counts["task_type"]), "other"), Counts: counts,
		P10: round2(p10), P50: round2(p50), P90: round2(p90), RawP10: round2(res.P10), RawP50: round2(res.P50), RawP90: round2(res.P90),
		Correction: corr, MedianTurns: res.MedianParts.Turns, RatesMade: r.Generated, Method: res.Method}
	if borrowed != "" {
		rec.WantedModel = str(counts["worker_model"])
		res.Approximate = borrowed
	}
	if res.Wall != nil {
		rec.Wall = map[string]float64{"p10": round2(res.Wall.P10), "p50": round2(res.Wall.P50), "p90": round2(res.Wall.P90)}
	}
	if res.Baseline != nil && *res.Baseline != 0 {
		v := round2(*res.Baseline)
		rec.Baseline = &v
	}
	if err := saveEstimate(rec); err != nil {
		return nil, err
	}
	return &Result{Record: rec, Text: Format(rec, res, corr, scored, p10, p50, p90)}, nil
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func saveEstimate(rec *Record) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	db, err := store.Open()
	if err != nil {
		return err
	}
	return db.AddEstimate(rec.ID, rec.TS, b)
}

// shortFloat prints a float with the fewest digits that keep its value, and at least one decimal (15.0, 14.3).
func shortFloat(v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// Format is the text of an estimate. The agent copies its answer from the "P10 | P50 | P90" and "Track record"
// lines, so those formats must not change.
func Format(rec *Record, res *model.Result, corr *Correction, scored []Scored, p10, p50, p90 float64) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	w("Estimate %s | worker %s at effort %s | %d simulated runs | rates from %s", rec.ID, rec.Model, orElse(rec.Effort, "unknown"), Simulations, rec.RatesMade)
	w("P10 %.1f min | P50 %.1f min | P90 %.1f min", p10, p50, p90)
	if res.Approximate != "" {
		w("Approximate: %s.", res.Approximate)
	}
	if res.Wall != nil {
		w("Wall clock until the last background result: P10 %.1f | P50 %.1f | P90 %.1f min (background work runs on its own; the AI time above counts only its launch)",
			res.Wall.P10, res.Wall.P50, res.Wall.P90)
	}
	if corr != nil {
		w("Corrected from the last %d scored estimates (real/predicted x%.2f, range x%.2f). Model alone: P10 %.1f | P50 %.1f | P90 %.1f min",
			corr.N, corr.Shift, corr.Width, res.P10, res.P50, res.P90)
	}
	w("Track record: %s.", TrackRecord(scored))
	parts := make([]string, len(res.ByScenario))
	for i, s := range res.ByScenario {
		parts[i] = fmt.Sprintf("%s %.1f min (%.0f%%)", s.Name, s.MedianMin, s.Weight*100)
	}
	w("By scenario (median): %s", strings.Join(parts, " | "))
	p := res.MedianParts
	w("Median breakdown: %.0f model turns %.1f min | tools %.1f min | shell commands %.1f min | long writes %.1f min",
		p.Turns, p.Model/60, p.Tools/60, p.Commands/60, p.Writes/60)
	if res.Baseline != nil && *res.Baseline != 0 && res.SecondsPerCall != nil {
		w("Simple baseline: %.0f likely calls x %s s = %.1f min", res.LikelyCalls, shortFloat(*res.SecondsPerCall), *res.Baseline)
	}
	for _, n := range res.Notes {
		w("  - %s", n)
	}
	w("Time excludes human waits (approvals, answers, manual checks).")
	return b.String()
}

// Fprint writes a Result's text.
func Fprint(out io.Writer, r *Result) { _, _ = io.WriteString(out, r.Text) }
