package model

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/regress"
)

// Constants of the model.
const (
	Simulations            = 4000
	MinBucketSamples       = 15
	MinToolSamples         = 3
	ReadTokensPerLine      = 10   // approximation; only shifts which context bucket is used
	FallbackLoopCalls      = 2.0  // used until the logs hold 5+ measured fix loops
	FallbackTokensPerLine  = 12.0 // used until the logs hold 5+ large writes
	FallbackQuickSeconds   = 0.5  // Read/Grep/Edit with no measurement
	FallbackOtherSeconds   = 10.0 // any other tool with no measurement and no fallback_seconds
	FallbackCommandSeconds = 30.0
	FallbackLaunchSeconds  = 1.0 // starting background work, until the logs hold 3+ measured launches
	// SpreadOnCommands scales measured shell-command samples by the speed factor too: the backtest holds 84%
	// inside P10-P90 with it, 67% without.
	SpreadOnCommands = true
	RecentJobRuns    = 20 // the newest recorded runs of a named job are its samples
	defaultSeed      = 1
)

// Options of one simulation.
type Options struct {
	N    int                  // simulated runs (0 = Simulations)
	Jobs map[string][]float64 // recorded runs of named jobs, by lower-case name
	Seed uint64               // 0 = the default seed; the same seed always gives the same numbers
	// ModelName is the calibrated model the work runs on (a regression coefficient depends on it).
	ModelName string
	// NoRegression answers with the per-call simulation and the speed spread even when the rates hold a regression.
	NoRegression bool
}

// drawn is one draw of every count of a scenario.
type drawn struct {
	pi                                                      int
	reads, searches, edits, fixLoops, writeLines, readLines int
	runN, toolN, bgN                                        []int
	runSum, toolSum, bgSum                                  int
	toolWork                                                int // calls of tools that are not task-list bookkeeping
	bgCmds                                                  int // background calls that are shell commands
}

// Shape is how varied a request is, as the regression sees it.
type Shape struct {
	Commands, Tools, Background, Bookkeeping float64 // different shell commands, different tools, background launches, task-list calls
}

// shape of one draw: items with a zero count do not count as different.
func (d *drawn) shape(p *plan) Shape {
	var s Shape
	for _, n := range d.runN {
		if n > 0 {
			s.Commands++
		}
	}
	for i, it := range p.tools {
		if d.toolN[i] > 0 && !cclog.BookkeepingTools[it.name] {
			s.Tools++
		}
	}
	s.Background = float64(d.bgSum)
	s.Bookkeeping = float64(d.toolSum - d.toolWork)
	return s
}

// key identifies the counts, so equal draws are timed once.
func (d *drawn) key() string {
	b := make([]byte, 0, 64)
	for _, v := range []int{d.pi, d.reads, d.searches, d.edits, d.fixLoops, d.writeLines, d.readLines} {
		b = strconv.AppendInt(append(b, ','), int64(v), 10)
	}
	for _, list := range [][]int{d.runN, d.toolN, d.bgN} {
		b = append(b, ';')
		for _, v := range list {
			b = strconv.AppendInt(append(b, ','), int64(v), 10)
		}
	}
	return string(b)
}

// Sizes of the regression path: counts are drawn RegressionOuter times; each distinct draw is timed
// RegressionInner times by the per-call simulation (its median is a feature of the regression, as it was when
// the regression was fitted on 100 replays per past request); then every draw gets residuals from the fit.
const (
	RegressionOuter = 500
	RegressionInner = 100
)

// group is what the per-call simulation said about one distinct draw of counts.
type group struct {
	simMin float64 // median minutes
	spread float64 // log(P90 / P10)
	parts  sim     // medians by kind
}

// regressionSims returns the final draws of the regression path. eval times counts without any speed factor.
func regressionSims(rng *rand.Rand, reg *regress.Regression, n int, drawCounts func() drawn, eval func(drawn) sim,
	features func(drawn, *group) regress.Features, bgWall func(drawn) float64) []sim {
	outer := min(n, RegressionOuter)
	per := (n + outer - 1) / outer
	groups := map[string]*group{}
	out := make([]sim, 0, outer*per)
	for range outer {
		d := drawCounts()
		key := d.key()
		g := groups[key]
		if g == nil {
			runs := make([]sim, RegressionInner)
			plain := make([]float64, RegressionInner)
			for i := range runs {
				runs[i] = eval(d)
				plain[i] = runs[i].total - runs[i].fixed
			}
			med := func(get func(sim) float64) float64 {
				v := make([]float64, len(runs))
				for i, s := range runs {
					v[i] = get(s)
				}
				return rates.Median(v)
			}
			sort.Float64s(plain)
			at := func(q int) float64 { return math.Max(plain[int(float64(q)/100*float64(len(plain)-1))], 1e-6) }
			g = &group{simMin: rates.Median(plain) / 60, spread: math.Log(at(90) / at(10)), parts: sim{
				model: med(func(s sim) float64 { return s.model }), tools: med(func(s sim) float64 { return s.tools }),
				commands: med(func(s sim) float64 { return s.commands }), writes: med(func(s sim) float64 { return s.writes }),
				turns: med(func(s sim) float64 { return s.turns }), fixed: runs[0].fixed, scenario: d.pi}}
			groups[key] = g
		}
		f := features(d, g)
		f.Sim = g.simMin
		mu := reg.Mu(f)
		for range per {
			total := math.Exp(mu+reg.Residuals[rng.IntN(len(reg.Residuals))])*60 + g.parts.fixed
			s := g.parts
			s.total, s.wall = total, math.Max(total, bgWall(d))
			out = append(out, s)
		}
	}
	return out
}

// Percentiles are minutes.
type Percentiles struct{ P10, P50, P90 float64 }

// Parts are medians over the simulated runs: seconds, except Turns.
type Parts struct{ Model, Tools, Commands, Writes, Turns float64 }

// ScenarioSummary is one line of "By scenario".
type ScenarioSummary struct {
	Name      string
	Weight    float64
	MedianMin float64
}

// Result of a simulation. Times are minutes unless noted.
type Result struct {
	P10, P50, P90  float64
	Wall           *Percentiles // until the last background result, nil without background work
	Floor          float64      // known waits: the part no speed factor scales
	MedianParts    Parts
	Notes          []string
	ByScenario     []ScenarioSummary
	Baseline       *float64 // likely calls x seconds per call (minutes)
	LikelyCalls    float64
	SecondsPerCall *float64
	Shape          Shape  // of the first draw (the shape of a request with fixed counts)
	Method         string // "regression" or "per-call" (the per-call simulation with the speed spread)
}

func measured(v *float64, fallback float64) float64 {
	if v == nil {
		return fallback
	}
	return *v
}

func newRNG(seed uint64) *rand.Rand {
	if seed == 0 {
		seed = defaultSeed
	}
	return rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
}

// triangular is random.triangular(low, high, mode).
func triangular(rng *rand.Rand, low, high, mode float64) float64 {
	u := rng.Float64()
	c := (mode - low) / (high - low)
	if u > c {
		u = 1 - u
		c = 1 - c
		low, high = high, low
	}
	return low + (high-low)*math.Sqrt(u*c)
}

// draw is estimate.draw: a count from a fixed value or a triangular range, rounded to even, never negative.
func draw(rng *rand.Rand, r Range) int {
	v := r.Likely
	if r.High > r.Low {
		v = triangular(rng, r.Low, r.High, r.Likely)
	}
	return max(0, int(math.RoundToEven(v)))
}

func choice(rng *rand.Rand, list []float64) float64 { return list[rng.IntN(len(list))] }

// effortRates picks the turn-time rates for this reasoning effort, or the model's pooled rates.
func effortRates(mr *rates.ModelRates, effort string) (map[string][]float64, string) {
	if effort != "" {
		if found, ok := mr.ByEffort[effort]; ok {
			return found.TurnSecondsByCtx, fmt.Sprintf("turn times at effort '%s' (n=%d)", effort, found.Turns)
		}
		return mr.TurnSecondsByCtx, fmt.Sprintf("effort '%s' not measured: turn times of all efforts", effort)
	}
	return mr.TurnSecondsByCtx, "turn times of all efforts"
}

type turnSampler struct {
	buckets map[int][]float64
	usable  []int // buckets with enough samples, ascending
	pooled  []float64
	size    int
}

func newTurnSampler(byCtx map[string][]float64, bucketTokens int) *turnSampler {
	t := &turnSampler{buckets: map[int][]float64{}, size: bucketTokens}
	var keys []int
	for k, v := range byCtx {
		var n int
		if _, err := fmt.Sscanf(k, "%d", &n); err != nil {
			continue
		}
		t.buckets[n] = v
		keys = append(keys, n)
	}
	sort.Ints(keys)
	for _, k := range keys {
		if len(t.buckets[k]) >= MinBucketSamples {
			t.usable = append(t.usable, k)
		}
		t.pooled = append(t.pooled, t.buckets[k]...)
	}
	return t
}

func (t *turnSampler) sample(rng *rand.Rand, ctx float64) float64 {
	if len(t.usable) == 0 {
		return choice(rng, t.pooled)
	}
	target := int(ctx) / t.size * t.size
	best, bestDist := t.usable[0], math.MaxInt
	for _, k := range t.usable { // ascending, so a tie keeps the lower bucket
		d := k - target
		if d < 0 {
			d = -d
		}
		if d < bestDist {
			best, bestDist = k, d
		}
	}
	return choice(rng, t.buckets[best])
}

// commandSamples are the measured run times of a command. Never measured: the caller's fallback, else the
// measured runs of all read-only (or all other) commands, else FallbackCommandSeconds.
func commandSamples(r *rates.Rates, project, command string, fallback *float64) ([]float64, string) {
	for _, key := range cclog.CommandKeys(command) {
		for _, scope := range []string{project, "*"} {
			if found := r.Commands[scope][key]; len(found) > 0 {
				where := "other projects"
				if scope == project {
					where = "this project"
				}
				return found, fmt.Sprintf("%s: '%s' n=%d", where, key, len(found))
			}
		}
	}
	if fallback != nil {
		return []float64{*fallback}, "UNMEASURED (fallback_seconds)"
	}
	kind, label := "other", "other"
	if cclog.IsQuickCommand(command) {
		kind, label = "quick", "read-only"
	}
	if pool := r.CommandPools[kind]; len(pool) > 0 {
		return pool, fmt.Sprintf("UNMEASURED: drawn from %d measured %s commands", len(pool), label)
	}
	return []float64{FallbackCommandSeconds}, fmt.Sprintf("UNMEASURED (default %.0f s)", FallbackCommandSeconds)
}

func toolSamples(r *rates.Rates, name string, fallback float64) ([]float64, string) {
	for _, candidate := range []string{name, cclog.ToolAliases[name]} {
		if candidate == "" {
			continue
		}
		if t, ok := r.Tools[candidate]; ok && len(t.Samples) >= MinToolSamples {
			return t.Samples, fmt.Sprintf("measured '%s' n=%d", candidate, t.N)
		}
	}
	return []float64{fallback}, "UNMEASURED (fallback_seconds)"
}

func quickSeconds(r *rates.Rates, names map[string]bool) float64 {
	var vals []float64
	keys := make([]string, 0, len(names))
	for n := range names {
		keys = append(keys, n)
	}
	sort.Strings(keys)
	for _, n := range keys {
		if t, ok := r.Tools[n]; ok && t.Median != nil {
			vals = append(vals, *t.Median)
		}
	}
	if len(vals) == 0 {
		return FallbackQuickSeconds
	}
	return rates.Median(vals)
}

func jobOf(c Command, jobs map[string][]float64) string {
	for _, name := range []string{c.Job, c.Cmd} {
		n := strings.ToLower(strings.TrimSpace(name))
		if n == "" {
			continue
		}
		if _, ok := jobs[n]; ok {
			return n
		}
	}
	return ""
}

func speedFactor(rng *rand.Rand, s *rates.SpeedFactors, minutes float64) float64 {
	for _, b := range s.Bands {
		if b.MaxP50 == nil || minutes < *b.MaxP50 {
			if len(b.Factors) == 0 {
				return 1
			}
			return choice(rng, b.Factors)
		}
	}
	return 1
}

type item struct {
	name string
	n    Range
}

func sortedItems(m map[string]Range) []item {
	out := make([]item, 0, len(m))
	for k, v := range m {
		out = append(out, item{k, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

type plan struct {
	weight          float64
	sc              *Scenario
	runs, tools, bg []item
}

type sim struct {
	total, wall, model, tools, commands, writes, turns, fixed float64
	scenario                                                  int
}

// Simulate runs the Monte Carlo. mr are the rates of the worker's model; project is the normalized folder the
// task runs in (commands measured there are preferred).
func Simulate(in *Input, r *rates.Rates, mr *rates.ModelRates, project string, opt Options) (*Result, error) {
	n := opt.N
	if n <= 0 {
		n = Simulations
	}
	rng := newRNG(opt.Seed)
	turnRates, effortNote := effortRates(mr, in.WorkerEffort)
	sampler := newTurnSampler(turnRates, r.BucketTokens)
	if len(sampler.pooled) == 0 {
		return nil, fmt.Errorf("the rates hold no turn times for this model")
	}
	scenarios, err := ScenariosOf(in)
	if err != nil {
		return nil, err
	}
	notes := []string{effortNote}

	declared := map[string]Command{}
	var declaredOrder []string
	for _, c := range in.Commands {
		if _, seen := declared[c.Cmd]; !seen {
			declaredOrder = append(declaredOrder, c.Cmd)
		}
		declared[c.Cmd] = c
	}
	plans := make([]plan, len(scenarios))
	bgNames := map[string]bool{}
	cmdNameSet := map[string]bool{}
	toolNameSet := map[string]bool{}
	for k := range declared {
		cmdNameSet[k] = true
	}
	for i := range scenarios {
		s := &scenarios[i]
		plans[i] = plan{weight: s.normWeight, sc: s, runs: sortedItems(s.Runs), tools: sortedItems(s.Tools), bg: sortedItems(s.Background)}
		for _, it := range plans[i].runs {
			cmdNameSet[it.name] = true
		}
		for _, it := range plans[i].tools {
			toolNameSet[it.name] = true
		}
		for _, it := range plans[i].bg {
			bgNames[it.name] = true
		}
	}
	// A known wait (a timed sleep, the time left on a job already running) is a constant: never sampled, never
	// scaled by the speed spread, so P10 cannot fall below it.
	fixed := map[string]float64{}
	for name, c := range declared {
		if v, ok := c.fixed(); ok {
			fixed[name] = v
		}
	}
	cmdSamples := map[string][]float64{}
	for _, cmd := range sortedKeys(cmdNameSet) {
		if v, ok := fixed[cmd]; ok {
			cmdSamples[cmd] = []float64{v}
			notes = append(notes, fmt.Sprintf("command '%s': KNOWN WAIT %.0f s per run (a floor, not scaled)", cmd, v))
			continue
		}
		c, isDeclared := declared[cmd]
		if !isDeclared {
			c = Command{Cmd: cmd}
		}
		if job := jobOf(c, opt.Jobs); job != "" {
			runs := opt.Jobs[job]
			cmdSamples[cmd] = runs
			notes = append(notes, fmt.Sprintf("command '%s': MEASURED job '%s' n=%d (median %.0f s, from the recorded jobs)", cmd, job, len(runs), rates.Median(runs)))
			continue
		}
		samples, source := commandSamples(r, project, cmd, c.FallbackSeconds)
		cmdSamples[cmd] = samples
		notes = append(notes, fmt.Sprintf("command '%s': %s", cmd, source))
	}
	verify := ""
	for _, name := range declaredOrder {
		if declared[name].Verify {
			verify = name
			break
		}
	}

	declaredTools := map[string]float64{}
	for _, t := range in.Tools {
		declaredTools[t.Tool] = measured(t.FallbackSeconds, FallbackOtherSeconds)
	}
	otherNames := map[string]bool{}
	for k := range toolNameSet {
		otherNames[k] = true
	}
	for k := range bgNames {
		if _, isCmd := declared[k]; !isCmd {
			otherNames[k] = true
		}
	}
	otherSamples := map[string][]float64{}
	for _, name := range sortedKeys(otherNames) {
		fb, ok := declaredTools[name]
		if !ok {
			fb = FallbackOtherSeconds
		}
		samples, source := toolSamples(r, name, fb)
		otherSamples[name] = samples
		kind := "background tool"
		if toolNameSet[name] {
			kind = "tool"
		}
		notes = append(notes, fmt.Sprintf("%s '%s': %s", kind, name, source))
	}
	// Background work (a background command, an agent launched in the background...): the session only spends
	// the launch on it; its run time goes to a separate wall-clock figure, not into the AI time.
	bgSamples := map[string][]float64{}
	for k := range bgNames {
		if _, isCmd := declared[k]; isCmd {
			bgSamples[k] = cmdSamples[k]
		} else {
			bgSamples[k] = otherSamples[k]
		}
	}
	launchS := measured(r.BackgroundLaunchSeconds, FallbackLaunchSeconds)

	tRead := quickSeconds(r, cclog.ReadTools)
	tSearch := quickSeconds(r, cclog.SearchTools)
	tEdit := quickSeconds(r, cclog.EditTools)
	loopCalls := measured(r.FixLoopCalls.Median, FallbackLoopCalls)
	tpl := measured(mr.TokensPerWrittenLine, FallbackTokensPerLine)
	tps := 0.0
	if mr.TokensPerSecond != nil {
		tps = *mr.TokensPerSecond
	}
	startCtx := measured(in.StartContextTokens, measured(mr.StartContextTokens, 20000))
	growth := measured(mr.ContextGrowthPerTurn, 1500)
	typicalOut := measured(mr.MedianOutputTokens, 0)
	var spread *rates.SpeedFactors
	if in.SpeedSpread == nil || *in.SpeedSpread {
		spread = r.SpeedFactors
	}
	if spread != nil && (r.Regression == nil || len(r.Regression.Residuals) == 0 || opt.NoRegression) {
		notes = append(notes, fmt.Sprintf("range includes the speed spread of %d past requests (real / predicted time)", spread.N))
	}
	cum := make([]float64, len(plans))
	total := 0.0
	for i, p := range plans {
		total += p.weight
		cum[i] = total
	}
	_, verifyFixed := fixed[verify]
	callsPerTurn := mr.CallsPerTurn
	if callsPerTurn <= 0 {
		callsPerTurn = 1
	}

	// drawCounts picks a scenario by weight and draws every count of it; eval then times one run of those counts.
	// Splitting the two lets the regression path time the same counts many times.
	drawCounts := func() drawn {
		x := rng.Float64() * total
		pi := sort.Search(len(cum)-1, func(i int) bool { return cum[i] > x })
		p := &plans[pi]
		s := p.sc
		d := drawn{pi: pi}
		d.reads, d.searches, d.edits = draw(rng, s.Reads), draw(rng, s.Searches), draw(rng, s.Edits)
		d.fixLoops, d.writeLines, d.readLines = draw(rng, s.FixLoops), draw(rng, s.WriteLines), draw(rng, s.ReadLines)
		d.runN = make([]int, len(p.runs))
		for i, it := range p.runs {
			d.runN[i] = draw(rng, it.n)
			d.runSum += d.runN[i]
		}
		d.toolN = make([]int, len(p.tools))
		for i, it := range p.tools {
			d.toolN[i] = draw(rng, it.n)
			d.toolSum += d.toolN[i]
			if !cclog.BookkeepingTools[it.name] {
				d.toolWork += d.toolN[i]
			}
		}
		d.bgN = make([]int, len(p.bg))
		for i, it := range p.bg {
			d.bgN[i] = draw(rng, it.n)
			d.bgSum += d.bgN[i]
			if _, isCmd := declared[it.name]; isCmd {
				d.bgCmds += d.bgN[i]
			}
		}
		return d
	}
	eval := func(d drawn, useSpread bool) sim {
		p := &plans[d.pi]
		reads, searches, edits, fixLoops, writeLines, readLines := d.reads, d.searches, d.edits, d.fixLoops, d.writeLines, d.readLines
		runN, toolN, bgN, runSum, toolSum, bgSum := d.runN, d.toolN, d.bgN, d.runSum, d.toolSum, d.bgSum
		calls := float64(reads+searches+edits+runSum+toolSum+bgSum) + float64(fixLoops)*(loopCalls+1)
		turns := int(math.Ceil(calls/callsPerTurn)) + 1
		writeTokens := float64(writeLines) * tpl
		step := math.Max(growth, (float64(readLines*ReadTokensPerLine)+writeTokens)/float64(turns))
		modelS := 0.0
		for i := range turns {
			modelS += sampler.sample(rng, startCtx+float64(i)*step)
		}
		toolS := float64(reads)*tRead + float64(searches)*tSearch + float64(edits)*tEdit + float64(fixLoops)*loopCalls*tEdit
		for i, it := range p.tools {
			for range toolN[i] {
				toolS += choice(rng, otherSamples[it.name])
			}
		}
		toolS += float64(bgSum) * launchS
		cmdS, fixedS := 0.0, 0.0
		for i, it := range p.runs {
			if v, ok := fixed[it.name]; ok {
				fixedS += v * float64(runN[i])
				continue
			}
			for range runN[i] {
				cmdS += choice(rng, cmdSamples[it.name])
			}
		}
		if verify != "" {
			if verifyFixed {
				fixedS += fixed[verify] * float64(fixLoops)
			} else {
				for range fixLoops {
					cmdS += choice(rng, cmdSamples[verify])
				}
			}
		}
		writeS := 0.0
		if tps > 0 {
			writeS = math.Max(0, writeTokens-float64(edits)*typicalOut) / tps
		}
		raw := modelS + toolS + cmdS + writeS
		// One measured speed factor per run: real requests are fast or slow as a whole. Known waits come after it.
		factor := 1.0
		if useSpread && spread != nil {
			factor = speedFactor(rng, spread, raw/60)
		}
		scaled := raw
		if !SpreadOnCommands {
			scaled = raw - cmdS
		}
		totalS := scaled*factor + (raw - scaled) + fixedS
		// Background jobs run side by side: the last result comes when the longest one ends.
		bgS := 0.0
		for i, it := range p.bg {
			for range bgN[i] {
				bgS = math.Max(bgS, choice(rng, bgSamples[it.name]))
			}
		}
		return sim{total: totalS, wall: math.Max(totalS, bgS), model: modelS, tools: toolS, commands: cmdS + fixedS,
			writes: writeS, turns: float64(turns), fixed: fixedS, scenario: d.pi}
	}

	var sims []sim
	method := "per-call"
	var shape Shape // of the first draw: the whole shape of a request with fixed counts (a past request)
	if reg := r.Regression; reg != nil && len(reg.Residuals) > 0 && !opt.NoRegression && (in.SpeedSpread == nil || *in.SpeedSpread) {
		method = "regression"
		sims = regressionSims(rng, reg, n, drawCounts, func(d drawn) sim { return eval(d, false) }, func(d drawn, g *group) regress.Features {
			sh := d.shape(&plans[d.pi])
			return regress.Features{Reads: float64(d.reads), Searches: float64(d.searches),
				Edits:      float64(d.edits) + float64(d.fixLoops)*loopCalls,
				Commands:   float64(d.runSum+d.bgCmds) + float64(d.fixLoops),
				FixLoops:   float64(d.fixLoops),
				Other:      float64(d.toolWork + d.bgSum - d.bgCmds),
				WriteLines: float64(d.writeLines), Ctx: startCtx, Effort: in.WorkerEffort, Model: opt.ModelName,
				PModel: g.parts.model, PTools: g.parts.tools, PCmds: g.parts.commands, PWrite: g.parts.writes, PTurns: g.parts.turns,
				Spread: g.spread, Distinct: sh.Commands, ToolKinds: sh.Tools, Background: sh.Background, Bookkeeping: sh.Bookkeeping}
		}, func(d drawn) float64 {
			t := 0.0
			for i, it := range plans[d.pi].bg {
				for range d.bgN[i] {
					t = math.Max(t, choice(rng, bgSamples[it.name]))
				}
			}
			return t
		})
		notes = append(notes, fmt.Sprintf("range from a regression on %d past requests (call counts, the per-call simulation and the shape of the request), "+
			"its spread measured on forecast errors", reg.N))
	} else {
		sims = make([]sim, n)
		for si := range sims {
			d := drawCounts()
			if si == 0 {
				shape = d.shape(&plans[d.pi])
			}
			sims[si] = eval(d, true)
		}
	}

	pct := func(get func(sim) float64) Percentiles {
		v := make([]float64, len(sims))
		for i, s := range sims {
			v[i] = get(s)
		}
		sort.Float64s(v)
		at := func(q int) float64 { return v[int(float64(q)/100*float64(len(v)-1))] / 60 }
		return Percentiles{at(10), at(50), at(90)}
	}
	totalP := pct(func(s sim) float64 { return s.total })
	res := &Result{P10: totalP.P10, P50: totalP.P50, P90: totalP.P90}
	if len(bgNames) > 0 {
		w := pct(func(s sim) float64 { return s.wall })
		res.Wall = &w
	}
	floor := sims[0].fixed
	for _, s := range sims {
		floor = math.Min(floor, s.fixed)
	}
	res.Floor = floor / 60
	med := func(get func(sim) float64) float64 {
		v := make([]float64, len(sims))
		for i, s := range sims {
			v[i] = get(s)
		}
		return rates.Median(v)
	}
	res.MedianParts = Parts{Model: med(func(s sim) float64 { return s.model }), Tools: med(func(s sim) float64 { return s.tools }),
		Commands: med(func(s sim) float64 { return s.commands }), Writes: med(func(s sim) float64 { return s.writes }),
		Turns: med(func(s sim) float64 { return s.turns })}
	for i, p := range plans {
		var own []float64
		for _, s := range sims {
			if s.scenario == i {
				own = append(own, s.total)
			}
		}
		m := 0.0
		if len(own) > 0 {
			m = rates.Median(own) / 60
		}
		res.ByScenario = append(res.ByScenario, ScenarioSummary{Name: p.sc.displayName, Weight: p.weight, MedianMin: m})
	}

	if tps == 0 {
		notes = append(notes, "long-write time skipped: no measured tokens/second yet")
	}
	if mr.TokensPerWrittenLine == nil {
		notes = append(notes, fmt.Sprintf("tokens per written line not measured yet: used %.0f", FallbackTokensPerLine))
	}
	if r.FixLoopCalls.Median == nil {
		notes = append(notes, fmt.Sprintf("fix-loop size not measured yet: used %.0f calls per loop", FallbackLoopCalls))
	}
	if len(sampler.usable) == 0 {
		notes = append(notes, "too few turns per context size: turn time sampled without context adjustment")
	}
	res.Notes = notes
	res.Method, res.Shape = method, shape

	// Simple baseline: likely tool calls of the main scenario x measured all-in seconds per call. The backtest
	// shows whether the full model beats it; if not, the simulation is not worth keeping.
	exp := ExpectedScenario(scenarios).Likely(CommandNames(in), func(k string) bool { return cclog.BookkeepingTools[k] })
	res.LikelyCalls = exp.Reads + exp.Searches + exp.Edits + exp.OtherCalls + exp.Bookkeeping + exp.Commands + exp.FixLoops*loopCalls
	res.SecondsPerCall = mr.SecondsPerCall
	if spc := mr.SecondsPerCall; spc != nil && *spc != 0 {
		b := res.LikelyCalls * *spc / 60
		res.Baseline = &b
	}
	return res, nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// PickModel returns the calibrated model whose name contains `wanted` (case-insensitive); the one with the most
// measured turns wins.
func PickModel(r *rates.Rates, wanted string) (string, *rates.ModelRates, error) {
	var best string
	var bestRates *rates.ModelRates
	names := make([]string, 0, len(r.Models))
	for n := range r.Models {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if strings.Contains(strings.ToLower(n), strings.ToLower(wanted)) && (bestRates == nil || r.Models[n].Turns > bestRates.Turns) {
			best, bestRates = n, r.Models[n]
		}
	}
	if bestRates == nil {
		avail := strings.Join(names, ", ")
		if avail == "" {
			avail = "none"
		}
		return "", nil, fmt.Errorf("no calibrated model matches '%s'. Available: %s", wanted, avail)
	}
	return best, bestRates, nil
}
