package regress

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"sort"
	"testing"
)

// synthetic makes n requests whose minutes follow a known law plus noise, in time order.
func synthetic(n int, seed uint64, noise float64) []Sample {
	rng := rand.New(rand.NewPCG(seed, 7))
	out := make([]Sample, n)
	for i := range out {
		f := Features{Reads: float64(rng.IntN(20)), Searches: float64(rng.IntN(10)), Edits: float64(rng.IntN(15)),
			Commands: float64(rng.IntN(12)), Ctx: 20000 + 1000*float64(rng.IntN(50)), Model: "m-a", Effort: "high"}
		if i%3 == 0 {
			f.Model = "m-b"
		}
		if rng.IntN(2) == 0 {
			f.Effort = "medium"
		}
		mu := -1 + 0.5*math.Log1p(f.Reads) + 0.3*math.Log1p(f.Edits) + 0.6*math.Log1p(f.Commands)
		if f.Model == "m-b" {
			mu += 0.4
		}
		out[i] = Sample{F: f, Minutes: math.Exp(mu + noise*rng.NormFloat64()), Start: float64(i)}
	}
	return out
}

func TestQuantileOfASortedList(t *testing.T) {
	v := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	for q, want := range map[float64]float64{0.1: 1, 0.5: 5, 0.9: 9, 1: 10, 0: 1} {
		if got := Quantile(v, q); got != want {
			t.Errorf("Quantile(%v) = %v, want %v", q, got, want)
		}
	}
	if Quantile(nil, 0.5) != 0 {
		t.Error("an empty list has no quantile")
	}
}

func TestBandBoundaries(t *testing.T) {
	for m, want := range map[float64]int{0: 0, 4.99: 0, 5: 1, 19.99: 1, 20: 2, 500: 2} {
		if got := Band(m); got != want {
			t.Errorf("Band(%v) = %d, want %d", m, got, want)
		}
	}
}

func TestTooFewSamplesIsAnError(t *testing.T) {
	if _, err := FitRegression(synthetic(3*MinCategory-1, 1, 0.1), 1); err == nil {
		t.Error("expected an error")
	}
	if _, err := Fit(synthetic(10, 1, 0.1), FitOptions{Lambda: 1, Forward: true}); err == nil {
		t.Error("expected an error for the forward fit too")
	}
}

func TestFitRecoversTheLawAndOrdersTheQuantiles(t *testing.T) {
	train := synthetic(2000, 1, 0.2)
	reg, err := FitRegression(train, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Without noise in the test requests, the median prediction must sit on the law (ridge shrinks a little).
	test := synthetic(200, 2, 0)
	var errs []float64
	for _, s := range test {
		q := reg.Quantiles(s.F, 0.1, 0.5, 0.9)
		if !(q[0] < q[1] && q[1] < q[2]) {
			t.Fatalf("quantiles not ordered: %v", q)
		}
		errs = append(errs, math.Abs(math.Log(q[1]/s.Minutes)))
	}
	sort.Float64s(errs)
	if med := errs[len(errs)/2]; med > 0.12 {
		t.Errorf("median log error %.3f, the fit did not find the law", med)
	}
	// The second model name has its own coefficient: +0.4 in the law.
	same := synthetic(1, 3, 0)[0].F
	same.Model = "m-a"
	other := same
	other.Model = "m-b"
	if d := reg.Mu(other) - reg.Mu(same); d < 0.3 || d > 0.5 {
		t.Errorf("model m-b effect %.2f, want about 0.4", d)
	}
}

func TestResidualSpreadHoldsAboutEightyPercent(t *testing.T) {
	reg, err := FitRegression(synthetic(3000, 1, 0.5), 1)
	if err != nil {
		t.Fatal(err)
	}
	inside, test := 0, synthetic(3000, 9, 0.5)
	for _, s := range test {
		q := reg.Quantiles(s.F, 0.1, 0.9)
		if q[0] <= s.Minutes && s.Minutes <= q[1] {
			inside++
		}
	}
	if share := float64(inside) / float64(len(test)); share < 0.76 || share > 0.84 {
		t.Errorf("inside share %.2f, want about 0.80", share)
	}
}

func TestForwardSpreadSeesAChangeOfHabitsThatTheFitAbsorbs(t *testing.T) {
	// The newest sixth of the requests is e times slower than the law. The fit on everything bends toward it and
	// its in-sample residuals understate the surprise; the forecast of that block by a model that never saw it
	// does not.
	s := synthetic(1800, 1, 0.2)
	for i := 1500; i < len(s); i++ {
		s[i].Minutes *= math.E
	}
	in, err := Fit(s, FitOptions{Lambda: 1})
	if err != nil {
		t.Fatal(err)
	}
	fw, err := Fit(s, FitOptions{Lambda: 1, Forward: true})
	if err != nil {
		t.Fatal(err)
	}
	if hi, was := Quantile(fw.Residuals, 0.9), Quantile(in.Residuals, 0.9); hi < was+0.15 {
		t.Errorf("forecast 90%% residual %.2f does not see the change that in-sample %.2f hides", hi, was)
	}
	if len(fw.Bands) != 3 {
		t.Errorf("bands: %d", len(fw.Bands))
	}
}

func TestUseSimAddsOneCoefficientAndTheFeatureIsUsed(t *testing.T) {
	s := synthetic(900, 1, 0.1)
	for i := range s {
		s[i].F.Sim = s[i].Minutes * math.Exp(0.05*float64(i%5-2)) // the simulation knows the answer, roughly
	}
	plain, _ := Fit(s, FitOptions{Lambda: 1})
	with, err := Fit(s, FitOptions{Lambda: 1, UseSim: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(with.Beta) != len(plain.Beta)+1 || !with.UseSim {
		t.Fatalf("betas %d vs %d", len(with.Beta), len(plain.Beta))
	}
	f := s[0].F
	f2 := f
	f2.Sim = f.Sim * 3
	if with.Mu(f2) <= with.Mu(f) {
		t.Error("a slower simulation must predict a longer request")
	}
	if plain.Mu(f2) != plain.Mu(f) {
		t.Error("a fit without UseSim must ignore Features.Sim")
	}
}

func TestRichFitUsesPartsSpreadAndShape(t *testing.T) {
	s := synthetic(900, 1, 0.1)
	for i := range s {
		s[i].F.Sim = s[i].Minutes
		s[i].F.PCmds = 60 * s[i].Minutes // the commands part tracks the answer
	}
	plain, _ := Fit(s, FitOptions{Lambda: RichLambda, UseSim: true})
	rich, err := Fit(s, FitOptions{Lambda: RichLambda, UseSim: true, Rich: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rich.Beta) != len(plain.Beta)+10 || !rich.Rich {
		t.Fatalf("betas %d vs %d", len(rich.Beta), len(plain.Beta))
	}
	f := s[0].F
	g := f
	g.PCmds *= 4
	if rich.Mu(g) <= rich.Mu(f) || plain.Mu(g) != plain.Mu(f) {
		t.Error("only the rich fit may read the parts")
	}
	b, _ := json.Marshal(rich)
	var back Regression
	if err := json.Unmarshal(b, &back); err != nil || back.Mu(g) != rich.Mu(g) {
		t.Errorf("round trip: %v", err)
	}
}

func TestResidualsAreThinnedAndEndsKept(t *testing.T) {
	reg, err := FitRegression(synthetic(3000, 1, 0.3), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(reg.Residuals) != MaxResiduals || !sort.Float64sAreSorted(reg.Residuals) {
		t.Fatalf("%d residuals, sorted=%v", len(reg.Residuals), sort.Float64sAreSorted(reg.Residuals))
	}
	short := thinSorted([]float64{1, 2, 3}, 400)
	if len(short) != 3 {
		t.Errorf("a short list must stay whole: %v", short)
	}
}

func TestJSONRoundTripGivesTheSamePredictions(t *testing.T) {
	reg, err := Fit(synthetic(900, 4, 0.2), FitOptions{Lambda: 1, Forward: true, UseSim: true})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	var back Regression
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	f := synthetic(1, 5, 0)[0].F
	f.Sim = 2
	if reg.Mu(f) != back.Mu(f) || reg.Quantiles(f, 0.9)[0] != back.Quantiles(f, 0.9)[0] {
		t.Error("a round trip changed the predictions")
	}
}

func TestSingularSystemIsAnErrorNotAPanic(t *testing.T) {
	if _, err := solve([][]float64{{1, 2, 3}, {2, 4, 6}}); err == nil {
		t.Error("expected an error")
	}
}
