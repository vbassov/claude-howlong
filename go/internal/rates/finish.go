package rates

import (
	"math"
	"slices"
	"sort"
	"strconv"

	"claude-howlong/internal/regress"
)

// Rates is the content of rates.json. Format comes first on purpose: the stop hook reads it from the file head.
type Rates struct {
	Format       int                    `json:"format"`
	BucketTokens int                    `json:"bucket_tokens"`
	Models       map[string]*ModelRates `json:"models"`
	Tools        map[string]ToolRates   `json:"tools"`
	// Commands: project (or "*") -> command key -> sampled seconds.
	Commands                map[string]map[string][]float64 `json:"commands"`
	FixLoopCalls            FixLoops                        `json:"fix_loop_calls"`
	BackgroundLaunchSeconds *float64                        `json:"background_launch_seconds"`
	CommandPools            map[string][]float64            `json:"command_pools"`
	// SpeedFactors is filled by the backtest: the spread of real / predicted time over past requests.
	SpeedFactors *SpeedFactors `json:"speed_factors,omitempty"`
	// Regression is the fitted time model that shapes the answer (see internal/regress); absent until
	// `calibrate` has enough past requests, in which case the per-call simulation with the speed spread answers.
	Regression *regress.Regression `json:"regression,omitempty"`
	Generated  string              `json:"generated,omitempty"`
	Days       int                 `json:"days,omitempty"`
	Files      int                 `json:"files,omitempty"`
}

// SpeedFactors is the spread of real / predicted time of past requests, per predicted size band. The simulation
// draws one factor per simulated run, so a whole run is fast or slow together.
type SpeedFactors struct {
	N     int         `json:"n"`
	Bands []SpeedBand `json:"bands"`
}

// SpeedBand holds the factors of the requests whose predicted P50 was below MaxP50 minutes (nil = no limit).
type SpeedBand struct {
	Label   string    `json:"label"`
	MaxP50  *float64  `json:"max_p50"`
	Factors []float64 `json:"factors"`
}

// ModelRates are the rates of one model.
type ModelRates struct {
	Turns                int                    `json:"turns"`
	MedianTurnSeconds    *float64               `json:"median_turn_seconds"`
	TurnSecondsByCtx     map[string][]float64   `json:"turn_seconds_by_ctx"`
	ByEffort             map[string]EffortRates `json:"by_effort"`
	MedianOutputTokens   *float64               `json:"median_output_tokens"`
	TokensPerSecond      *float64               `json:"tokens_per_second"`
	TokensPerWrittenLine *float64               `json:"tokens_per_written_line"`
	StartContextTokens   *float64               `json:"start_context_tokens"`
	ContextGrowthPerTurn *float64               `json:"context_growth_per_turn"`
	CallsPerTurn         float64                `json:"calls_per_turn"`
	SecondsPerCall       *float64               `json:"seconds_per_call"`
}

// EffortRates are the turn times of one reasoning effort level.
type EffortRates struct {
	Turns             int                  `json:"turns"`
	MedianTurnSeconds *float64             `json:"median_turn_seconds"`
	TurnSecondsByCtx  map[string][]float64 `json:"turn_seconds_by_ctx"`
}

// ToolRates are the run times of one non-shell tool.
type ToolRates struct {
	N       int       `json:"n"`
	Median  *float64  `json:"median"`
	Samples []float64 `json:"samples"`
}

// FixLoops summarizes the size of fix loops.
type FixLoops struct {
	N      int      `json:"n"`
	Median *float64 `json:"median"`
}

// round rounds to digits decimals correctly, on the exact binary value (ties go to even).
func round(x float64, digits int) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', digits, 64), 64)
	return v
}

// median is the middle value, or the mean of the two middle ones.
func median(values []float64) float64 {
	s := slices.Clone(values)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func medianOrNil(values []float64, minN int) *float64 {
	if len(values) < minN || len(values) == 0 {
		return nil
	}
	m := round(median(values), 3)
	return &m
}

// thin keeps at most MaxSamples values and rounds them to 2 decimals. More than that are reduced to evenly
// spaced order statistics of the sorted values, so the kept sample has the same distribution as the whole and
// the result is the same on every run.
func thin(values []float64) []float64 { return Thin(values, 2) }

// Thin is thin with a choice of decimals (the speed factors keep 3).
func Thin(values []float64, digits int) []float64 {
	out := make([]float64, 0, min(len(values), MaxSamples))
	if len(values) > MaxSamples {
		s := slices.Clone(values)
		sort.Float64s(s)
		n := len(s)
		for i := range MaxSamples {
			out = append(out, round(s[int(math.Round(float64(i)*float64(n-1)/float64(MaxSamples-1)))], digits))
		}
		return out
	}
	for _, v := range values {
		out = append(out, round(v, digits))
	}
	return out
}

// Round rounds to digits decimals (see round).
func Round(x float64, digits int) float64 { return round(x, digits) }

// Median is the middle value, or the mean of the two middle ones.
func Median(values []float64) float64 { return median(values) }

func thinMap(m map[int][]float64) map[string][]float64 {
	out := make(map[string][]float64, len(m))
	for k, v := range m {
		out[strconv.Itoa(k)] = thin(v)
	}
	return out
}

func toFloats[T ~int | ~int64](v []T) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = float64(x)
	}
	return out
}

// Finish turns the measurements into rates.
func (a *Accumulator) Finish() *Rates {
	r := &Rates{
		Format:       Format,
		BucketTokens: BucketTokens,
		Models:       map[string]*ModelRates{},
		Tools:        map[string]ToolRates{},
		Commands:     map[string]map[string][]float64{},
		CommandPools: map[string][]float64{},
	}
	for name, m := range a.Models {
		if len(m.Turns) < MinModelTurns {
			continue
		}
		buckets := map[int][]float64{}
		byEffort := map[string]map[int][]float64{}
		var all, out, fast []float64
		for _, t := range m.Turns {
			all = append(all, t.Dur)
			if !t.Big {
				out = append(out, float64(t.Out))
				// big writes are added separately by output speed (no double count)
				bucket := int(t.Ctx / BucketTokens * BucketTokens)
				buckets[bucket] = append(buckets[bucket], t.Dur)
				if t.Effort != "" {
					if byEffort[t.Effort] == nil {
						byEffort[t.Effort] = map[int][]float64{}
					}
					byEffort[t.Effort][bucket] = append(byEffort[t.Effort][bucket], t.Dur)
				}
			}
			if t.Out >= 1500 {
				fast = append(fast, float64(t.Out)/t.Dur)
			}
		}
		mr := &ModelRates{
			Turns:                len(m.Turns),
			MedianTurnSeconds:    medianOrNil(all, 1),
			TurnSecondsByCtx:     thinMap(buckets),
			ByEffort:             map[string]EffortRates{},
			MedianOutputTokens:   medianOrNil(out, 1),
			TokensPerSecond:      medianOrNil(fast, 5),
			TokensPerWrittenLine: medianOrNil(m.TokPerLine, 5),
			StartContextTokens:   medianOrNil(toFloats(m.StartCtx), 1),
			ContextGrowthPerTurn: medianOrNil(toFloats(m.Growth), 1),
			CallsPerTurn:         1.0,
		}
		// Turn time grows with reasoning effort (max is ~40% slower than xhigh): same buckets per effort.
		for effort, bk := range byEffort {
			var flat []float64
			for _, v := range bk {
				flat = append(flat, v...)
			}
			if len(flat) >= MinModelTurns {
				mr.ByEffort[effort] = EffortRates{Turns: len(flat), MedianTurnSeconds: medianOrNil(flat, 1), TurnSecondsByCtx: thinMap(bk)}
			}
		}
		if m.ToolTurns > 0 {
			mr.CallsPerTurn = round(float64(m.ToolCalls)/float64(m.ToolTurns), 3)
		}
		// Simple baseline rate: median over main sessions of (model + tool seconds) / tool calls.
		if len(m.SessionRates) > 0 {
			v := round(median(m.SessionRates), 2)
			mr.SecondsPerCall = &v
		}
		r.Models[name] = mr
	}
	for name, v := range a.Tools {
		r.Tools[name] = ToolRates{N: len(v), Median: medianOrNil(v, 1), Samples: thin(v)}
	}
	for project, cmds := range a.Commands {
		kept := map[string][]float64{}
		for k, v := range cmds {
			if len(v) >= 2 {
				kept[k] = thin(v)
			}
		}
		r.Commands[project] = kept
	}
	r.FixLoopCalls = FixLoops{N: len(a.Loops), Median: medianOrNil(toFloats(a.Loops), 5)}
	r.BackgroundLaunchSeconds = medianOrNil(a.Launches, 3)
	for k, v := range a.Pools {
		if len(v) >= MinPoolSamples {
			r.CommandPools[k] = thin(v)
		}
	}
	return r
}
