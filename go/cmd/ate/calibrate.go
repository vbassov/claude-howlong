package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"claude-howlong/internal/backtest"
	"claude-howlong/internal/cclog"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/score"
)

// calibrate measures unit rates from the transcripts, replays past requests through the time model to measure
// the speed spread, and writes rates.json.
func calibrate(args []string) {
	fs := flag.NewFlagSet("calibrate", flag.ExitOnError)
	days := fs.Float64("days", 60, "use sessions from the last N days")
	out := fs.String("out", "", "write the rates here (default: rates.json in the data folder)")
	nocache := fs.Bool("nocache", false, "parse every transcript again instead of using the per-file cache")
	cache := fs.String("cache", "", "per-file cache (default: rates-cache.gob in the data folder)")
	workers := fs.Int("workers", 0, "parallel parsers (0 = one per CPU)")
	now := fs.Float64("now", 0, "count the window back from this Unix time (for comparisons)")
	maxMTime := fs.Float64("maxmtime", 0, "skip transcripts modified at or after this Unix time (for comparisons)")
	nospread := fs.Bool("nospread", false, "skip the replay of past requests that measures the speed spread")
	lock := fs.Bool("lock", false, "run quietly and only if no other calibration is running (the Stop hook starts it this way)")
	_ = fs.Parse(args)

	if *lock {
		release, ok := score.AcquireCalibrateLock(float64(time.Now().UnixNano()) / 1e9)
		if !ok {
			return
		}
		defer release()
		stdout := os.Stdout
		if devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
			os.Stdout = devnull
			defer func() { os.Stdout = stdout; devnull.Close() }()
		}
	}

	opts := rates.Options{Days: *days, Now: *now, MaxMTime: *maxMTime, Workers: *workers, Parser: cclog.DefaultOptions()}
	if !*nocache {
		opts.CachePath = *cache
		if opts.CachePath == "" {
			opts.CachePath = filepath.Join(cclog.DataDir, "rates-cache.gob")
		}
	}
	target := *out
	if target == "" {
		target = filepath.Join(cclog.DataDir, "rates.json")
	}
	began := time.Now()
	res, err := rates.Measure(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	r := res.Rates
	// Real requests are fast or slow as a whole (session, load, slow commands), which independent per-call draws
	// cannot show. Replay past requests through the model and keep the spread of real / predicted time.
	if !*nospread {
		clock := *now
		if clock == 0 {
			clock = float64(time.Now().UnixNano()) / 1e9
		}
		bo := backtest.Options{Days: *days, Now: clock, MaxMTime: *maxMTime, Parser: opts.Parser, Workers: *workers}
		past := backtest.Collect(bo, clock-*days*86400, math.Inf(1))
		rows := backtest.Replay(r, past, backtest.TrainSims, 10, *workers)
		r.SpeedFactors = backtest.SpeedFactors(rows)
		// The regression that shapes the answer is fitted on the same replays (their plain per-call P50 is one
		// of its inputs). With too little history it stays absent and the speed spread answers.
		if reg, err := backtest.FitTimeModel(rows); err == nil {
			r.Regression = reg
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	enc, _ := json.MarshalIndent(r, "", " ")
	if err := writeAtomic(target, enc); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	fmt.Printf("Transcripts read: %d (last %d days) -> %s\n", r.Files, r.Days, target)
	if r.Files > 0 && res.Acc.TurnsSeen == 0 {
		fmt.Println("FORMAT CHECK FAILED: transcripts exist but no model turns were recognized. " +
			"The client probably changed its log format; only the cclog package needs updating.")
	} else if res.Acc.TurnsSeen > 0 && res.Acc.TurnsWithUsage == 0 {
		fmt.Println("FORMAT CHECK FAILED: turns found but no token usage fields; context-size rates are unusable. Update the cclog package.")
	} else if len(r.Models) == 0 {
		fmt.Printf("No model has %d+ measured turns yet. Use the assistant a bit more, then rerun.\n", rates.MinModelTurns)
	}
	names := make([]string, 0, len(r.Models))
	for n := range r.Models {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		m := r.Models[name]
		fmt.Printf("  %s: %d turns | median %s s/turn | %v tool calls/turn | %s s per tool call (all-in, median session) | %s output tok/s\n",
			name, m.Turns, num(m.MedianTurnSeconds), m.CallsPerTurn, num(m.SecondsPerCall), numOr(m.TokensPerSecond, "n/a"))
		if len(m.ByEffort) > 0 {
			efforts := make([]string, 0, len(m.ByEffort))
			for e := range m.ByEffort {
				efforts = append(efforts, e)
			}
			sort.Strings(efforts)
			var parts []string
			for _, e := range efforts {
				v := m.ByEffort[e]
				parts = append(parts, fmt.Sprintf("%s %s (n=%d)", e, num(v.MedianTurnSeconds), v.Turns))
			}
			fmt.Println("    median s/turn by effort: " + strings.Join(parts, ", "))
		}
	}
	measured := 0
	for p, cmds := range r.Commands {
		if p != "*" {
			measured += len(cmds)
		}
	}
	fmt.Printf("  shell command keys measured: %d | fix loops seen: %d\n", measured, r.FixLoopCalls.N)
	if sf := r.SpeedFactors; sf != nil {
		var parts []string
		for _, b := range sf.Bands {
			parts = append(parts, fmt.Sprintf("%s median %.2f", b.Label, rates.Median(b.Factors)))
		}
		fmt.Printf("  speed spread from %d past requests (real / predicted time): %s\n", sf.N, strings.Join(parts, " | "))
	} else if !*nospread {
		fmt.Printf("  speed spread: fewer than %d past requests, so the time model is used without it\n", backtest.MinFactors)
	}
	if reg := r.Regression; reg != nil {
		fmt.Printf("  time model: regression on %d past requests (counts, the per-call simulation and the shape of the request), spread from %d forecast errors\n", reg.N, len(reg.Residuals))
	} else if !*nospread {
		fmt.Println("  time model: too little history for a regression, so the per-call simulation with the speed spread answers")
	}
	st := res.Stats
	fmt.Printf("  %d files parsed (%.0f MB), %d from the cache, %.1f s\n", st.Parsed, float64(st.BytesParsed)/1e6, st.FromCache, time.Since(began).Seconds())
}

func num(p *float64) string { return numOr(p, "None") }

func numOr(p *float64, none string) string {
	if p == nil {
		return none
	}
	return fmt.Sprintf("%v", *p)
}

// writeAtomic writes next to the target and renames, so a reader never sees half a file.
func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}
