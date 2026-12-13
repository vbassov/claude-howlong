// Package backtest tests the time model on the user's own history. Every past request (a typed message up to the
// next one) is replayed: its real tool calls go into model.Simulate as one scenario, and the predicted
// P10/P50/P90 are compared with its real active time. Counts are exact here, so this measures the time model
// alone, not the estimator's counting.
//
// Rates and the speed spread are measured in memory on the requests made BEFORE the test window, so the numbers
// are out-of-sample; no file under ~/.claude is touched. `ate calibrate` also calls Replay and SpeedFactors to
// store the speed spread in rates.json.
package backtest

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/measure"
	"claude-howlong/internal/model"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/regress"
)

// Size bands of the speed spread, by predicted P50 in minutes (an upper limit of +Inf is the open band).
var bands = []struct {
	Low, High float64
	Label     string
}{{0, 5, "< 5 min"}, {5, 20, "5-20 min"}, {20, math.Inf(1), "> 20 min"}}

const (
	MinFactors     = 30 // past requests needed before the speed spread is used at all
	MinBandFactors = 20 // below this, a size band uses the factors of all bands
	TrainSims      = 100
	TestSims       = 200
)

// Past is one typed request of a main session, measured.
type Past struct {
	Path string
	CWD  string
	Req  measure.Request
	Act  *measure.Actual
}

// Row is one replayed request.
type Row struct {
	Actual   float64  `json:"actual"`
	P10      float64  `json:"p10"`
	P50      float64  `json:"p50"`
	P90      float64  `json:"p90"`
	Baseline *float64 `json:"baseline"`
	Model    string   `json:"model"`
	Effort   string   `json:"effort"`
	Session  string   `json:"session"`
	Text     string   `json:"text,omitempty"`
	Project  string   `json:"project,omitempty"`
	// Parts are the median seconds of the simulation by kind: model turns, tools, shell commands, long writes; and its turns.
	Parts   [5]float64  `json:"-"`
	Shape   model.Shape `json:"-"`
	TextLen int         `json:"text_len,omitempty"` // characters of the typed request

	// Act is what was measured for the request (its real counts); the other models are fitted on it.
	Act *measure.Actual `json:"-"`
}

// RequestInput is the model input of one past request: its real calls as one scenario. There are no fix loops:
// the reruns and fix edits of a past request are already among its real calls. Calls that started background
// work go to `background`: the request only spent their launch.
func RequestInput(a *measure.Actual) *model.Input {
	toRanges := func(m map[string]int) map[string]model.Range {
		out := make(map[string]model.Range, len(m))
		for k, v := range m {
			out[k] = model.R(float64(v))
		}
		return out
	}
	sc := model.Scenario{Name: "real", Reads: model.R(float64(a.Counts.Reads)), Searches: model.R(float64(a.Counts.Searches)),
		Edits: model.R(float64(a.Counts.Edits)), WriteLines: model.R(float64(a.Counts.WriteLines)),
		Runs: toRanges(a.Runs), Tools: toRanges(a.Tools), Background: toRanges(a.Background)}
	in := &model.Input{Scenarios: []model.Scenario{sc}, WorkerEffort: a.Effort}
	cmds := append([]string(nil), a.RunOrder...)
	for _, k := range a.BackgroundCommands {
		if _, ok := a.Runs[k]; !ok {
			cmds = append(cmds, k)
		}
	}
	for _, k := range cmds {
		in.Commands = append(in.Commands, model.Command{Cmd: k})
	}
	if a.FirstCtx != 0 {
		v := float64(a.FirstCtx)
		in.StartContextTokens = &v
	}
	return in
}

// Options of a backtest.
type Options struct {
	Days       float64       // history window (default 60)
	Now        float64       // 0 = the clock
	Holdout    float64       // test on this newest share of requests (0 = in-sample)
	Split      float64       // when set, the time the test window starts (overrides Holdout)
	Project    string        // only test requests made in this folder
	Sims       int           // simulated runs per request (default TestSims)
	TrainSims  int           // simulated runs per training request (default TrainSims)
	MinSeconds float64       // skip shorter requests (default 10)
	MaxMTime   float64       // skip files modified at or after this time (for comparing runs on a live machine)
	Parser     cclog.Options // Since and Until are set per pass
	Workers    int
}

func (o *Options) defaults() {
	if o.Days <= 0 {
		o.Days = 60
	}
	if o.Sims <= 0 {
		o.Sims = TestSims
	}
	if o.TrainSims <= 0 {
		o.TrainSims = TrainSims
	}
	if o.MinSeconds <= 0 {
		o.MinSeconds = 10
	}
	if o.Workers <= 0 {
		o.Workers = runtime.NumCPU()
	}
}

func (o *Options) files(since float64) []string {
	files := cclog.FindTranscripts(since)
	if o.MaxMTime == 0 {
		return files
	}
	var kept []string
	for _, p := range files {
		if info, err := os.Stat(p); err == nil && float64(info.ModTime().UnixNano())/1e9 < o.MaxMTime {
			kept = append(kept, p)
		}
	}
	return kept
}

func isSubagent(path string) bool {
	return slicesContains(strings.Split(filepath.ToSlash(path), "/"), "subagents")
}

func slicesContains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// forFiles parses every file with its own parser on a worker pool and hands each parsed file to fn.
func forFiles(files []string, popts cclog.Options, workers int, fn func(idx int, path string, f *cclog.File)) {
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			ps := cclog.NewParser(popts)
			for i := range jobs {
				f, err := ps.LoadFile(files[i])
				if err != nil {
					continue
				}
				fn(i, files[i], f)
			}
		})
	}
	for i := range files {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}

// PastOf measures the typed requests of one parsed transcript (main stream only, not a subagent file).
func PastOf(path string, f *cclog.File, project string) []Past {
	if isSubagent(path) {
		return nil
	}
	main := f.Get("main")
	if main == nil || (project != "" && cclog.NormPath(main.CWD) != project) {
		return nil
	}
	var out []Past
	for _, req := range measure.Requests(main.Events) {
		act := measure.Measure(main.Events, nil, req.Start, req.Until)
		if act.Turns > 0 {
			out = append(out, Past{Path: path, CWD: main.CWD, Req: req, Act: act})
		}
	}
	return out
}

// Collect measures every past request of the transcripts between since and until.
func Collect(o Options, since, until float64) []Past {
	o.defaults()
	files := o.files(since)
	popts := o.Parser
	popts.Since, popts.Until = since, until
	per := make([][]Past, len(files))
	forFiles(files, popts, o.Workers, func(i int, path string, f *cclog.File) { per[i] = PastOf(path, f, o.Project) })
	var all []Past
	for _, p := range per {
		all = append(all, p...)
	}
	return all
}

// HoldoutSplit is the time after which the newest `share` of typed requests were made.
func HoldoutSplit(o Options, since, share float64) float64 {
	starts := RequestStarts(o, since)
	if len(starts) == 0 {
		return o.Now
	}
	return SplitAt(starts, share)
}

// SplitAt is the time after which the newest `share` of the (sorted) request starts were made.
func SplitAt(starts []float64, share float64) float64 {
	return starts[int(float64(len(starts))*(1-share))] - 0.001
}

// RequestStarts lists, sorted, when every typed request of the main sessions began.
func RequestStarts(o Options, since float64) []float64 {
	o.defaults()
	files := o.files(since)
	popts := o.Parser
	popts.Since, popts.Until = since, math.Inf(1)
	per := make([][]float64, len(files))
	forFiles(files, popts, o.Workers, func(i int, path string, f *cclog.File) {
		if isSubagent(path) {
			return
		}
		if main := f.Get("main"); main != nil {
			for j := range main.Events {
				if main.Events[j].Kind == cclog.KindHuman {
					per[i] = append(per[i], main.Events[j].TS)
				}
			}
		}
	})
	var starts []float64
	for _, p := range per {
		starts = append(starts, p...)
	}
	sort.Float64s(starts)
	return starts
}

// Replay simulates every past request and pairs the prediction with what really happened. Requests shorter than
// minSeconds, or run by a model the rates do not know, are skipped. The rows keep the order of `past`.
func Replay(r *rates.Rates, past []Past, sims int, minSeconds float64, workers int) []Row {
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	rows := make([]*Row, len(past))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for i := range jobs {
				a := past[i].Act
				mr := r.Models[a.Model]
				if a.ActiveMin*60 < minSeconds || mr == nil {
					continue
				}
				res, err := model.Simulate(RequestInput(a), r, mr, cclog.NormPath(past[i].CWD), model.Options{N: sims, ModelName: a.Model})
				if err != nil {
					continue
				}
				text := strings.Join(strings.Fields(past[i].Req.Text), " ")
				rows[i] = &Row{Actual: a.ActiveMin, P10: res.P10, P50: res.P50, P90: res.P90, Baseline: res.Baseline,
					Model: a.Model, Effort: a.Effort, Session: stem(past[i].Path), Text: text, Act: a,
					Project: cclog.NormPath(past[i].CWD), TextLen: len([]rune(text)),
					Parts: [5]float64{res.MedianParts.Model, res.MedianParts.Tools, res.MedianParts.Commands, res.MedianParts.Writes, res.MedianParts.Turns}, Shape: res.Shape}
			}
		})
	}
	for i := range past {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	var out []Row
	for _, r := range rows {
		if r != nil {
			if runes := []rune(r.Text); len(runes) > 70 {
				r.Text = string(runes[:70])
			}
			out = append(out, *r)
		}
	}
	return out
}

func stem(path string) string {
	s := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if len(s) > 8 {
		s = s[:8]
	}
	return s
}

// SpeedFactors is the spread of real / predicted time over past requests (real counts in), per predicted size
// band. model.Simulate draws one factor per simulated run, so a whole run is fast or slow together. Lists of
// more than rates.MaxSamples are thinned to evenly spaced order statistics (no random subset, so the result is the same on every run).
func SpeedFactors(rows []Row) *rates.SpeedFactors {
	var pooled []float64
	for _, r := range rows {
		if r.P50 > 0 {
			pooled = append(pooled, r.Actual/r.P50)
		}
	}
	if len(pooled) < MinFactors {
		return nil
	}
	keep := func(values []float64) []float64 {
		out := rates.Thin(values, 3)
		for i, v := range out {
			out[i] = math.Max(0.001, v)
		}
		return out
	}
	sf := &rates.SpeedFactors{N: len(pooled)}
	for _, b := range bands {
		var factors []float64
		for _, r := range rows {
			if r.P50 > 0 && b.Low <= r.P50 && r.P50 < b.High {
				factors = append(factors, r.Actual/r.P50)
			}
		}
		if len(factors) < MinBandFactors {
			factors = pooled
		}
		band := rates.SpeedBand{Label: b.Label, Factors: keep(factors)}
		if !math.IsInf(b.High, 1) {
			h := b.High
			band.MaxP50 = &h
		}
		sf.Bands = append(sf.Bands, band)
	}
	return sf
}

// Result of a backtest.
type Result struct {
	Split             float64
	Files             int
	TrainRequests     int
	Train             []Row // the replayed training requests the speed spread comes from
	Rates             *rates.Rates
	Spread            *rates.SpeedFactors
	Plain, WithSpread []Row // the per-call model alone, and with the speed spread
	// Final is what the estimator shows today: the regression fitted on the training requests, answering through
	// the real simulation path. Empty when there was too little history to fit one.
	Final      []Row
	Regression *regress.Regression
}

func (o *Options) clock() (now, since float64) {
	o.defaults()
	now = o.Now
	if now == 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	o.Now = now
	return now, now - o.Days*86400
}

// Run does one backtest: rates and spread measured before the split, the model tested after it.
func Run(o Options) (*Result, error) {
	now, since := o.clock()
	split := o.Split
	if split == 0 && o.Holdout > 0 {
		split = HoldoutSplit(o, since, o.Holdout)
	}
	if split == 0 {
		return evaluate(o, since, now, now, math.Inf(1), true)
	}
	return evaluate(o, since, now, split, math.Inf(1), false)
}

// RunRolling is a rolling-origin backtest: the newest `share` of requests is cut into `folds` consecutive
// windows; each window is tested with rates and speed spread measured only on everything before it. One split
// can be lucky or unlucky (drift, one long request); the folds show how steady the numbers are.
func RunRolling(o Options, folds int, share float64) ([]*Result, error) {
	now, since := o.clock()
	starts := RequestStarts(o, since)
	if len(starts) < folds*MinFactors {
		return nil, fmt.Errorf("only %d requests in the window: too few for %d folds", len(starts), folds)
	}
	cuts := make([]float64, folds+1)
	for k := range folds {
		cuts[k] = SplitAt(starts, share*float64(folds-k)/float64(folds))
	}
	cuts[folds] = math.Inf(1)
	var out []*Result
	for k := range folds {
		res, err := evaluate(o, since, now, cuts[k], cuts[k+1], false)
		if err != nil {
			return nil, err
		}
		out = append(out, res)
	}
	return out, nil
}

// evaluate measures rates and spread on the transcripts before `split` and tests the model on the requests that
// started in [split, end). With inSample the test window is the whole history instead.
func evaluate(o Options, since, now, split, end float64, inSample bool) (*Result, error) {
	// One pass over the older transcripts gives the rates and, from the same parsed files, the training requests.
	var mu sync.Mutex
	byIdx := map[int][]Past{}
	res, err := rates.Measure(rates.Options{Days: o.Days, Now: now, Until: split, MaxMTime: o.MaxMTime, Parser: o.Parser, Workers: o.Workers,
		PerFile: func(idx int, path string, f *cclog.File) {
			p := PastOf(path, f, "")
			mu.Lock()
			byIdx[idx] = p
			mu.Unlock()
		}})
	if err != nil {
		return nil, err
	}
	idxs := make([]int, 0, len(byIdx))
	for i := range byIdx {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	var train []Past
	for _, i := range idxs {
		train = append(train, byIdx[i]...)
	}
	r := res.Rates
	o.defaults()
	trainRows := Replay(r, train, o.TrainSims, o.MinSeconds, o.Workers)
	spread := SpeedFactors(trainRows)

	testSince := split
	if inSample {
		testSince = since
	}
	var test []Past
	for _, p := range Collect(o, testSince, now) {
		if p.Req.Start < end && (o.Project == "" || cclog.NormPath(p.CWD) == o.Project) {
			test = append(test, p)
		}
	}
	out := &Result{Split: split, Files: res.Stats.Files, TrainRequests: len(trainRows), Train: trainRows, Rates: r, Spread: spread}
	out.Plain = Replay(r, test, o.Sims, o.MinSeconds, o.Workers)
	if spread != nil {
		rs := *r
		rs.SpeedFactors = spread
		out.WithSpread = Replay(&rs, test, o.Sims, o.MinSeconds, o.Workers)
	}
	if reg, err := FitTimeModel(trainRows); err == nil {
		rf := *r
		rf.SpeedFactors, rf.Regression = spread, reg
		out.Regression = reg
		out.Final = Replay(&rf, test, o.Sims, o.MinSeconds, o.Workers)
	}
	return out, nil
}

// FitTimeModel fits the regression that shapes the answer ("F2"): call counts, the per-call simulation (its
// median, its parts by kind and its spread) and the shape of the request, the spread of the answer taken from
// forecast errors. rows are replays made with rates that have no regression.
func FitTimeModel(rows []Row) (*regress.Regression, error) {
	return regress.Fit(Samples(rows), regress.FitOptions{Lambda: regress.RichLambda, Forward: true, UseSim: true, Rich: true})
}

// Summary is one line of the report.
func Summary(rows []Row) string {
	n := float64(len(rows))
	inside, below := 0.0, 0.0
	var errs, ratios []float64
	for _, r := range rows {
		if r.P10 <= r.Actual && r.Actual <= r.P90 {
			inside++
		}
		if r.Actual < r.P10 {
			below++
		}
		errs = append(errs, math.Abs(r.P50-r.Actual)/r.Actual)
		if r.P50 != 0 {
			ratios = append(ratios, r.Actual/r.P50)
		}
	}
	inside, below = inside/n, below/n
	return fmt.Sprintf("n=%4d | inside P10-P90 %4.0f%% (below %.0f%%, above %.0f%%) | median P50 error %4.0f%% | median actual/P50 %.2f",
		len(rows), inside*100, below*100, (1-inside-below)*100, rates.Median(errs)*100, rates.Median(ratios))
}

// Report prints the summary of a row set, overall and by predicted size.
func Report(w func(format string, a ...any), rows []Row, worst int) {
	if len(rows) == 0 {
		w("  No past requests to replay.\n")
		return
	}
	w("  %-13s %s\n", "all", Summary(rows))
	// Grouped by PREDICTED size: grouping by the actual time would make small requests look over-predicted and big
	// ones under-predicted even for a perfect model (regression to the mean).
	for _, b := range bands {
		var band []Row
		for _, r := range rows {
			if b.Low <= r.P50 && r.P50 < b.High {
				band = append(band, r)
			}
		}
		if len(band) > 0 {
			w("  P50 %-9s %s\n", b.Label, Summary(band))
		}
	}
	var baseErrs []float64
	closer, paired := 0, 0
	for _, r := range rows {
		if r.Baseline != nil && *r.Baseline != 0 {
			paired++
			baseErrs = append(baseErrs, math.Abs(*r.Baseline-r.Actual)/r.Actual)
			if math.Abs(r.P50-r.Actual) < math.Abs(*r.Baseline-r.Actual) {
				closer++
			}
		}
	}
	if paired > 0 {
		w("  Simple baseline (calls x seconds per call): median error %.0f%% | P50 closer than the baseline in %d/%d\n",
			rates.Median(baseErrs)*100, closer, paired)
	}
	if worst > 0 {
		sorted := append([]Row(nil), rows...)
		sort.SliceStable(sorted, func(i, j int) bool {
			return math.Abs(sorted[i].P50-sorted[i].Actual)/sorted[i].Actual > math.Abs(sorted[j].P50-sorted[j].Actual)/sorted[j].Actual
		})
		for _, r := range sorted[:min(worst, len(sorted))] {
			eff := r.Effort
			if eff == "" {
				eff = "-"
			}
			w("  miss: actual %6.1f vs P50 %6.1f min | %s %s | %s\n", r.Actual, r.P50, r.Session, eff, r.Text)
		}
	}
}
