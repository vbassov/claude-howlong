// Package regress is the regression time model: it predicts the log of the active minutes of a request from how
// many calls of each kind it makes and from what the per-call simulation says. It has no dependencies, so the
// rates file can hold a fitted model and both the simulation and the backtest can use it.
package regress

import (
	"fmt"
	"math"
	"sort"
)

// The regression models predict the log of the active minutes of a request from how many calls of each kind it
// makes. They need no random numbers: the spread of the answer is the spread of the residuals the fit left on the
// requests it learned from.

// Features are what the estimator knows about a request before it starts.
type Features struct {
	Reads, Searches, Edits float64
	Commands               float64 // shell calls, reruns and background commands included
	FixLoops               float64
	Other                  float64 // calls of other tools (agents, web, ...), bookkeeping left out
	WriteLines             float64
	Ctx                    float64 // context tokens when the work starts
	Sim                    float64 // median minutes of the per-call simulation (only for UseSim fits)
	Effort, Model          string

	// What the per-call simulation says beyond its total, and the shape of the request (only for Rich fits).
	// Parts are median seconds of the simulation: model turns, tools, shell commands, long writes; Turns its model turns.
	PModel, PTools, PCmds, PWrite, PTurns float64
	Spread                                float64 // log(P90 / P10) of the simulation
	Distinct, ToolKinds                   float64 // different shell commands and different tools used
	Background, Bookkeeping               float64 // background launches and task-list calls
}

// Sample is one past request: its features and its real active minutes.
type Sample struct {
	F       Features
	Minutes float64
	Start   float64 // when the request began (Unix seconds); only the forward fit looks at it
}

// Regression is a ridge fit of log(minutes) on log1p of the counts, plus the residuals it left.
type Regression struct {
	Efforts   []string    `json:"efforts"` // effort levels with their own coefficient
	Models    []string    `json:"models"`  // model names with their own coefficient (the first is the reference)
	Beta      []float64   `json:"beta"`
	Lambda    float64     `json:"lambda"`
	N         int         `json:"n"`
	UseSim    bool        `json:"use_sim,omitempty"`
	Rich      bool        `json:"rich,omitempty"` // the simulation's parts and spread and the request's shape are features too
	Residuals []float64   `json:"residuals"`      // sorted, thinned to at most MaxResiduals evenly spaced values
	Bands     [][]float64 `json:"residuals_by_band,omitempty"`
}

const (
	// MinCategory is how many training requests an effort level or a model needs to get a coefficient.
	MinCategory = 30
	// MaxResiduals bounds the residual list kept in rates.json.
	MaxResiduals = 400
	// RidgeLambda shrinks every coefficient except the intercept.
	RidgeLambda = 1.0
)

// Band is the size band of a predicted P50 in minutes: 0 below 5, 1 below 20, 2 beyond.
func Band(minutes float64) int {
	switch {
	case minutes < 5:
		return 0
	case minutes < 20:
		return 1
	}
	return 2
}

func (r *Regression) vector(f Features) []float64 {
	v := []float64{1, math.Log1p(f.Reads), math.Log1p(f.Searches), math.Log1p(f.Edits), math.Log1p(f.Commands),
		math.Log1p(f.FixLoops), math.Log1p(f.Other), math.Log1p(f.WriteLines) / 3, math.Log1p(f.Ctx / 1000)}
	if r.UseSim {
		v = append(v, math.Log1p(f.Sim))
	}
	if r.Rich {
		v = append(v, f.Spread, math.Log1p(f.PModel/60), math.Log1p(f.PTools/60), math.Log1p(f.PCmds/60), math.Log1p(f.PWrite/60),
			math.Log1p(f.PTurns), math.Log1p(f.Distinct), math.Log1p(f.ToolKinds), math.Log1p(f.Background), math.Log1p(f.Bookkeeping))
	}
	for _, e := range r.Efforts {
		v = append(v, b2f(f.Effort == e))
	}
	for _, m := range r.Models[min(1, len(r.Models)):] {
		v = append(v, b2f(f.Model == m))
	}
	return v
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Mu is the predicted log minutes (before the residual quantile is added).
func (r *Regression) Mu(f Features) float64 {
	t := 0.0
	for i, x := range r.vector(f) {
		t += r.Beta[i] * x
	}
	return t
}

// Quantiles are the minutes at the given quantiles of the residuals: exp(mu + q).
func (r *Regression) Quantiles(f Features, qs ...float64) []float64 {
	mu := r.Mu(f)
	out := make([]float64, len(qs))
	for i, q := range qs {
		out[i] = math.Exp(mu + Quantile(r.Residuals, q))
	}
	return out
}

// QuantilesByBand is like Quantiles but takes the residuals of the size band the median prediction falls in
// (the model "M3"); a band with fewer than MinBandResiduals residuals falls back to all of them.
func (r *Regression) QuantilesByBand(f Features, qs ...float64) []float64 {
	mu := r.Mu(f)
	res := r.Residuals
	if b := Band(math.Exp(mu + Quantile(r.Residuals, 0.5))); len(r.Bands) > b && len(r.Bands[b]) >= MinBandResiduals {
		res = r.Bands[b]
	}
	out := make([]float64, len(qs))
	for i, q := range qs {
		out[i] = math.Exp(mu + Quantile(res, q))
	}
	return out
}

// MinBandResiduals is the least residuals a size band needs before it has its own spread.
const MinBandResiduals = 20

// Quantile of a sorted list: the first value at which the running share reaches q (unit weights).
func Quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(q*float64(len(sorted)))) - 1
	return sorted[max(0, min(i, len(sorted)-1))]
}

// ForwardBlocks is how many time-ordered blocks FitRegressionForward cuts the history into.
const ForwardBlocks = 6

// FitRegression fits the ridge regression on the samples; the spread of its answer is the residuals the fit left
// on those same requests. It returns an error when there are too few samples or the equations are singular.
func FitRegression(samples []Sample, lambda float64) (*Regression, error) {
	return Fit(samples, FitOptions{Lambda: lambda})
}

// FitOptions choose the variant of the regression.
type FitOptions struct {
	Lambda  float64
	Forward bool // the spread comes from forecast errors (see FitRegressionForward)
	UseSim  bool // the per-call simulation's median (Features.Sim) is one more feature
	Rich    bool // the simulation's parts and spread and the request's shape are features as well
}

// RichLambda is the ridge strength of the rich fit: more columns, so more shrinkage (measured: 5 beats 1 and 0.3).
const RichLambda = 5.0

// Fit fits the regression variant the options ask for.
func Fit(samples []Sample, o FitOptions) (*Regression, error) {
	if o.Forward {
		return fitForward(samples, o)
	}
	kept, err := usable(samples)
	if err != nil {
		return nil, err
	}
	r, err := fitBeta(kept, o)
	if err != nil {
		return nil, err
	}
	res := make([]float64, len(kept))
	for i, s := range kept {
		res[i] = math.Log(s.Minutes) - r.Mu(s.F)
	}
	r.setResiduals(kept, res)
	return r, nil
}

// FitRegressionForward is FitRegression with the residuals of forecasts instead of the residuals of the fit: the
// history (sorted by Start) is cut into ForwardBlocks blocks, each block is predicted by a model that has seen only
// the blocks before it, and the pooled errors of those forecasts give the spread. The coefficients that are kept
// are the ones fitted on everything. The in-sample residuals are too narrow once the habits of the user drift:
// the newest requests are not like the ones the model learned from.
func FitRegressionForward(samples []Sample, lambda float64) (*Regression, error) {
	return Fit(samples, FitOptions{Lambda: lambda, Forward: true})
}

func fitForward(samples []Sample, o FitOptions) (*Regression, error) {
	kept, err := usable(samples)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].Start < kept[j].Start })
	full, err := fitBeta(kept, o)
	if err != nil {
		return nil, err
	}
	var res []float64
	var forecast []Sample
	size := len(kept) / ForwardBlocks
	for b := 1; b < ForwardBlocks; b++ {
		past, block := kept[:b*size], kept[b*size:min(len(kept), (b+1)*size)]
		if b == ForwardBlocks-1 {
			block = kept[b*size:]
		}
		if len(past) < 3*MinCategory {
			continue
		}
		m, err := fitBeta(past, o)
		if err != nil {
			continue
		}
		for _, s := range block {
			res = append(res, math.Log(s.Minutes)-m.Mu(s.F))
			forecast = append(forecast, s)
		}
	}
	if len(res) < 3*MinCategory { // too little history to forecast: keep the in-sample spread
		for _, s := range kept {
			res = append(res, math.Log(s.Minutes)-full.Mu(s.F))
		}
		forecast = kept
	}
	full.setResiduals(forecast, res)
	return full, nil
}

func usable(samples []Sample) ([]Sample, error) {
	var kept []Sample
	for _, s := range samples {
		if s.Minutes > 0 {
			kept = append(kept, s)
		}
	}
	if len(kept) < 3*MinCategory {
		return nil, fmt.Errorf("a regression needs at least %d requests, have %d", 3*MinCategory, len(kept))
	}
	return kept, nil
}

// setResiduals stores the sorted residuals and splits them by the size band of the (full model's) median
// prediction for the request they belong to.
func (r *Regression) setResiduals(rows []Sample, res []float64) {
	sorted := append([]float64(nil), res...)
	sort.Float64s(sorted)
	median := Quantile(sorted, 0.5)
	byBand := make([][]float64, 3)
	for i, s := range rows {
		b := Band(math.Exp(r.Mu(s.F) + median))
		byBand[b] = append(byBand[b], res[i])
	}
	r.Residuals = thinSorted(sorted, MaxResiduals)
	r.Bands = nil
	for _, b := range byBand {
		sort.Float64s(b)
		r.Bands = append(r.Bands, thinSorted(b, MaxResiduals))
	}
}

// fitBeta fits the coefficients (and the effort and model categories) on already filtered samples.
func fitBeta(kept []Sample, o FitOptions) (*Regression, error) {
	lambda := o.Lambda
	r := &Regression{Lambda: lambda, N: len(kept), UseSim: o.UseSim, Rich: o.Rich}
	efforts, models := map[string]int{}, map[string]int{}
	for _, s := range kept {
		if s.F.Effort != "" {
			efforts[s.F.Effort]++
		}
		models[s.F.Model]++
	}
	for e, n := range efforts {
		if n >= MinCategory {
			r.Efforts = append(r.Efforts, e)
		}
	}
	for m, n := range models {
		if n >= MinCategory && m != "" {
			r.Models = append(r.Models, m)
		}
	}
	sort.Strings(r.Efforts)
	sort.Strings(r.Models)

	k := len(r.vector(Features{}))
	a := make([][]float64, k)
	for i := range a {
		a[i] = make([]float64, k+1)
	}
	for _, s := range kept {
		x, y := r.vector(s.F), math.Log(s.Minutes)
		for i := range k {
			for j := range k {
				a[i][j] += x[i] * x[j]
			}
			a[i][k] += x[i] * y
		}
	}
	for i := 1; i < k; i++ {
		a[i][i] += lambda
	}
	beta, err := solve(a)
	if err != nil {
		return nil, err
	}
	r.Beta = beta
	return r, nil
}

// thinSorted keeps n evenly spaced order statistics of a sorted list (all of it when it is short).
func thinSorted(v []float64, n int) []float64 {
	if len(v) <= n {
		return v
	}
	out := make([]float64, n)
	for i := range n {
		out[i] = v[int(math.Round(float64(i)*float64(len(v)-1)/float64(n-1)))]
	}
	return out
}

// solve does Gaussian elimination with partial pivoting on an augmented n x (n+1) matrix.
func solve(m [][]float64) ([]float64, error) {
	n := len(m)
	for i := range n {
		p := i
		for k := i + 1; k < n; k++ {
			if math.Abs(m[k][i]) > math.Abs(m[p][i]) {
				p = k
			}
		}
		if math.Abs(m[p][i]) < 1e-12 {
			return nil, fmt.Errorf("the regression is singular")
		}
		m[i], m[p] = m[p], m[i]
		for k := i + 1; k < n; k++ {
			f := m[k][i] / m[i][i]
			for j := i; j <= n; j++ {
				m[k][j] -= f * m[i][j]
			}
		}
	}
	x := make([]float64, n)
	for i := n - 1; i >= 0; i-- {
		s := m[i][n]
		for j := i + 1; j < n; j++ {
			s -= m[i][j] * x[j]
		}
		x[i] = s / m[i][i]
	}
	return x, nil
}
