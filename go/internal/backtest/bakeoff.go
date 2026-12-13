package backtest

import (
	"fmt"
	"math"
	"sort"

	"claude-howlong/internal/measure"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/regress"
)

// FeaturesOf are the regression features of a measured request.
func FeaturesOf(a *measure.Actual) regress.Features {
	c := a.Counts
	return regress.Features{Reads: float64(c.Reads), Searches: float64(c.Searches), Edits: float64(c.Edits),
		Commands: float64(c.Commands), FixLoops: float64(c.FixLoops), Other: float64(c.OtherCalls),
		WriteLines: float64(c.WriteLines), Ctx: float64(a.FirstCtx), Effort: a.Effort, Model: a.Model}
}

// Pred is one prediction of one model for one tested request.
type Pred struct {
	P10, P50, P90 float64
	Row           Row
}

// Candidate is a time model: fitted on the training requests of a fold, then asked about the tested ones.
type Candidate struct {
	Name string
	// Fit returns a predictor, or an error when the fold has too little to learn from. It sees the plain
	// per-call prediction of every row (Row.P50) as well as the real counts.
	Fit func(train []Row) (func(test Row) (p10, p50, p90 float64, ok bool), error)
}

// featuresOfRow adds the per-call simulation's median (the row's own plain prediction) to the counts.
func featuresOfRow(r Row) regress.Features {
	f := FeaturesOf(r.Act)
	f.Sim = r.P50
	f.PModel, f.PTools, f.PCmds, f.PWrite, f.PTurns = r.Parts[0], r.Parts[1], r.Parts[2], r.Parts[3], r.Parts[4]
	if r.P10 > 0 && r.P90 > r.P10 {
		f.Spread = math.Log(r.P90 / r.P10)
	}
	f.Distinct, f.ToolKinds, f.Background, f.Bookkeeping = r.Shape.Commands, r.Shape.Tools, r.Shape.Background, r.Shape.Bookkeeping
	return f
}

// Samples are the regression training samples of replayed requests.
func Samples(rows []Row) []regress.Sample {
	out := make([]regress.Sample, 0, len(rows))
	for _, r := range rows {
		out = append(out, regress.Sample{F: featuresOfRow(r), Minutes: r.Actual, Start: r.Act.Start})
	}
	return out
}

// Calls is how many tool calls a request made, bookkeeping left out.
func Calls(a *measure.Actual) int {
	c := a.Counts
	return c.Reads + c.Searches + c.Edits + c.Commands + c.OtherCalls
}

func ratioQuantiles(train []Row, base func(Row) (float64, bool)) (lo, mid, hi float64, n int) {
	var ratios []float64
	for _, r := range train {
		if b, ok := base(r); ok && r.Actual > 0 {
			ratios = append(ratios, r.Actual/b)
		}
	}
	sort.Float64s(ratios)
	return regress.Quantile(ratios, 0.1), regress.Quantile(ratios, 0.5), regress.Quantile(ratios, 0.9), len(ratios)
}

func baselineOf(r Row) (float64, bool) {
	if r.Baseline == nil || *r.Baseline <= 0 {
		return 0, false
	}
	return *r.Baseline, true
}

// Candidates are the models of the bake-off. M0 (the faithful simulation with the speed spread) is the control
// and is not listed here: its predictions come from the replay itself.
func Candidates() []Candidate {
	return []Candidate{
		{"M1 baseline x ratio quantiles", func(train []Row) (func(Row) (float64, float64, float64, bool), error) {
			lo, mid, hi, n := ratioQuantiles(train, baselineOf)
			if n < MinFactors {
				return nil, fmt.Errorf("only %d requests with a baseline", n)
			}
			return func(r Row) (float64, float64, float64, bool) {
				b, ok := baselineOf(r)
				return b * lo, b * mid, b * hi, ok
			}, nil
		}},
		regression("M2 log-linear regression + residual quantiles", regress.FitOptions{}, false),
		regression("M3 regression, residuals by size band", regress.FitOptions{}, true),
		regression("M2f regression + forecast residuals", regress.FitOptions{Forward: true}, false),
		regression("M3f regression, forecast residuals by size band", regress.FitOptions{Forward: true}, true),
		regression("M6 M2f + the per-call simulation as a feature", regress.FitOptions{Forward: true, UseSim: true}, false),
		regression("M7 M3f + the per-call simulation as a feature", regress.FitOptions{Forward: true, UseSim: true}, true),
		regression("F2 M6 + the simulation's parts and spread + the request's shape",
			regress.FitOptions{Forward: true, UseSim: true, Rich: true, Lambda: regress.RichLambda}, false),
	}
}

// regression builds a candidate that fits regress.Regression; byBand takes the residuals of the predicted size band.
func regression(name string, o regress.FitOptions, byBand bool) Candidate {
	return Candidate{name, func(train []Row) (func(Row) (float64, float64, float64, bool), error) {
		if o.Lambda == 0 {
			o.Lambda = regress.RidgeLambda
		}
		reg, err := regress.Fit(Samples(train), o)
		if err != nil {
			return nil, err
		}
		return func(r Row) (float64, float64, float64, bool) {
			var q []float64
			if byBand {
				q = reg.QuantilesByBand(featuresOfRow(r), 0.1, 0.5, 0.9)
			} else {
				q = reg.Quantiles(featuresOfRow(r), 0.1, 0.5, 0.9)
			}
			return q[0], q[1], q[2], true
		}, nil
	}}
}

// Keep returns the predictions whose request passes the filter.
func Keep(preds []Pred, keep func(Row) bool) []Pred {
	var out []Pred
	for _, p := range preds {
		if keep(p.Row) {
			out = append(out, p)
		}
	}
	return out
}

// IntervalScores is the Winkler score of each prediction, keyed by the measured request, for paired comparisons.
func IntervalScores(preds []Pred) map[*measure.Actual]float64 {
	out := make(map[*measure.Actual]float64, len(preds))
	for _, p := range preds {
		a := p.Row.Actual
		if a <= 0 || p.P10 <= 0 || p.P50 <= 0 || p.P90 <= 0 {
			continue
		}
		out[p.Row.Act] = math.Log(p.P90/p.P10) + winklerWeight*math.Max(math.Log(p.P10)-math.Log(a), 0) +
			winklerWeight*math.Max(math.Log(a)-math.Log(p.P90), 0)
	}
	return out
}

// PairedGain is the mean interval-score difference (control minus model, so positive favours the model) over the
// requests both answered, with its 95% half-width from the spread of the paired differences.
func PairedGain(scores, control map[*measure.Actual]float64) (gain, half float64, n int) {
	var d []float64
	for k, v := range scores {
		if c, ok := control[k]; ok {
			d = append(d, c-v)
		}
	}
	if len(d) < 2 {
		return 0, 0, len(d)
	}
	mean := 0.0
	for _, x := range d {
		mean += x
	}
	mean /= float64(len(d))
	ss := 0.0
	for _, x := range d {
		ss += (x - mean) * (x - mean)
	}
	return mean, 1.96 * math.Sqrt(ss/float64(len(d)-1)/float64(len(d))), len(d)
}

// FinalName labels the estimator as it ships (the chosen regression through the real simulation path).
const FinalName = "SHIPPED: F2 through the simulation path"

// Table is the outcome of a bake-off: for each model, its predictions pooled over the folds.
type Table struct {
	Names []string
	Preds map[string][]Pred
}

// Bakeoff scores every candidate (and the control) on the folds of a rolling-origin backtest. Folds a candidate
// cannot be fitted on are skipped for it and listed in Skipped.
func Bakeoff(folds []*Result) (*Table, []string) {
	t := &Table{Preds: map[string][]Pred{}}
	add := func(name string, p Pred) {
		if _, ok := t.Preds[name]; !ok {
			t.Names = append(t.Names, name)
		}
		t.Preds[name] = append(t.Preds[name], p)
	}
	var skipped []string
	cands := Candidates()
	for fi, f := range folds {
		for i, r := range f.Plain {
			add("M0a per-call simulation only", Pred{r.P10, r.P50, r.P90, r})
			if i < len(f.WithSpread) {
				s := f.WithSpread[i]
				add("M0 per-call simulation x speed spread (control)", Pred{s.P10, s.P50, s.P90, s})
			}
		}
		for _, r := range f.Final {
			add(FinalName, Pred{r.P10, r.P50, r.P90, r})
		}
		for _, c := range cands {
			predict, err := c.Fit(f.Train)
			if err != nil {
				skipped = append(skipped, fmt.Sprintf("%s skipped on fold %d: %v", c.Name, fi+1, err))
				continue
			}
			for _, r := range f.Plain {
				if p10, p50, p90, ok := predict(r); ok {
					add(c.Name, Pred{p10, p50, p90, r})
				}
			}
		}
	}
	return t, skipped
}

// Score is how a model did on a set of predictions.
type Score struct {
	N             int
	Inside        float64
	P50Error      float64 // median |P50 - actual| / actual
	LogError      float64 // median |log(P50 / actual)|
	Interval      float64 // mean Winkler score on the log scale (lower is better)
	BaselineError float64 // median error of the simple baseline on the same requests
	Closer        float64 // share of requests where P50 is closer than the baseline
}

// winklerWeight is 2 / alpha for an 80% interval.
const winklerWeight = 10

// ScoreOf scores predictions. Predictions with a non-positive bound are left out of the interval score.
func ScoreOf(preds []Pred) Score {
	var s Score
	var perr, lerr, baseErr, wink []float64
	inside, closer, paired := 0, 0, 0
	for _, p := range preds {
		a := p.Row.Actual
		if a <= 0 || p.P10 <= 0 || p.P50 <= 0 || p.P90 <= 0 {
			continue
		}
		s.N++
		if p.P10 <= a && a <= p.P90 {
			inside++
		}
		perr = append(perr, math.Abs(p.P50-a)/a)
		lerr = append(lerr, math.Abs(math.Log(p.P50/a)))
		wink = append(wink, math.Log(p.P90/p.P10)+winklerWeight*math.Max(math.Log(p.P10)-math.Log(a), 0)+
			winklerWeight*math.Max(math.Log(a)-math.Log(p.P90), 0))
		if b, ok := baselineOf(p.Row); ok {
			paired++
			baseErr = append(baseErr, math.Abs(b-a)/a)
			if math.Abs(p.P50-a) < math.Abs(b-a) {
				closer++
			}
		}
	}
	if s.N == 0 {
		return s
	}
	s.Inside = float64(inside) / float64(s.N)
	s.P50Error, s.LogError = rates.Median(perr), rates.Median(lerr)
	sum := 0.0
	for _, w := range wink {
		sum += w
	}
	s.Interval = sum / float64(len(wink))
	if paired > 0 {
		s.BaselineError = rates.Median(baseErr)
		s.Closer = float64(closer) / float64(paired)
	}
	return s
}

// OnBaseline keeps the predictions of requests the simple baseline can also answer, so every model is judged on
// the same requests.
func OnBaseline(preds []Pred) []Pred {
	var out []Pred
	for _, p := range preds {
		if _, ok := baselineOf(p.Row); ok {
			out = append(out, p)
		}
	}
	return out
}

// Verdict applies the acceptance rule of the bake-off to a model: it must beat the control on the interval
// score, keep the overall inside-rate between 78% and 88%, and have a P50 error no worse than the baseline's.
type Verdict struct {
	BeatsControl, InsideOK, BeatsBaseline bool
}

// Accepted is true when all three conditions hold.
func (v Verdict) Accepted() bool { return v.BeatsControl && v.InsideOK && v.BeatsBaseline }

// Judge applies the rule to a model's score against the control's.
func Judge(s, control Score) Verdict {
	return Verdict{BeatsControl: s.Interval < control.Interval, InsideOK: s.Inside >= 0.78 && s.Inside <= 0.88,
		BeatsBaseline: s.P50Error <= s.BaselineError}
}
