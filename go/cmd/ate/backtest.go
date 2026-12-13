package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"claude-howlong/internal/backtest"
	"claude-howlong/internal/cclog"
)

// rolling prints one block per fold and the pooled result.
func rolling(o backtest.Options, folds int, share float64, worst int, bake bool, features string, began time.Time) {
	results, err := backtest.RunRolling(o, folds, share)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	w := func(f string, a ...any) { fmt.Printf(f, a...) }
	if features != "" {
		f, err := os.Create(features)
		if err == nil {
			err = backtest.Export(f, results)
			f.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("wrote %s\n", features)
		return
	}
	if bake {
		printBakeoff(results, began)
		return
	}
	var plain, spread []backtest.Row
	for i, res := range results {
		fmt.Printf("Fold %d of %d: requests since %s, rates and spread from everything before (%d earlier requests)\n",
			i+1, folds, time.Unix(int64(res.Split), 0).Format("2006-01-02 15:04"), res.TrainRequests)
		fmt.Printf("  per-call model only: %s\n", backtest.Summary(res.Plain))
		if res.Spread != nil {
			fmt.Printf("  with the speed spread: %s\n", backtest.Summary(res.WithSpread))
		}
		plain = append(plain, res.Plain...)
		spread = append(spread, res.WithSpread...)
	}
	fmt.Printf("All %d folds pooled. Per-call model only:\n", folds)
	backtest.Report(w, plain, 0)
	fmt.Println("With the speed spread:")
	backtest.Report(w, spread, worst)
	fmt.Printf("Target: ~80%% inside P10-P90. (%.0f s)\n", time.Since(began).Seconds())
}

// backtestCmd replays past requests through the time model, with rates and speed spread measured on the older
// requests only, and prints how often the real time fell inside P10-P90.
func backtestCmd(args []string) {
	fs := flag.NewFlagSet("backtest", flag.ExitOnError)
	days := fs.Float64("days", 60, "history window")
	holdout := fs.Float64("holdout", 0.2, "test on this newest share of requests, measure on the older ones (0 = in-sample)")
	split := fs.Float64("split", 0, "start the test window at this Unix time (overrides -holdout)")
	project := fs.String("project", "", "only test requests made in this folder")
	sims := fs.Int("sims", backtest.TestSims, "simulated runs per request")
	trainSims := fs.Int("trainsims", backtest.TrainSims, "simulated runs per training request")
	minSeconds := fs.Float64("min-seconds", 10, "skip shorter requests")
	worst := fs.Int("worst", 0, "also list the N worst misses")
	workers := fs.Int("workers", 0, "parallel workers (0 = one per CPU)")
	now := fs.Float64("now", 0, "count the window back from this Unix time (for comparisons)")
	maxMTime := fs.Float64("maxmtime", 0, "skip transcripts modified at or after this Unix time (for comparisons)")
	folds := fs.Int("folds", 0, "rolling-origin backtest: cut the newest -share of requests into this many windows")
	share := fs.Float64("share", 0.5, "with -folds: the newest share of requests that is tested")
	bake := fs.Bool("bakeoff", false, "with -folds: compare the time models (control M0, M1, M2, M3) instead of printing the folds")
	features := fs.String("features", "", "with -folds: write every training and tested request with its features as JSON lines here, for outside experiments")
	dump := fs.String("dump", "", "write the replayed rows (no request text) as JSON here")
	_ = fs.Parse(args)

	o := backtest.Options{Days: *days, Now: *now, Holdout: *holdout, Split: *split, Sims: *sims, TrainSims: *trainSims, MinSeconds: *minSeconds,
		MaxMTime: *maxMTime, Workers: *workers, Parser: cclog.DefaultOptions()}
	if *project != "" {
		o.Project = cclog.NormPath(*project)
	}
	began := time.Now()
	if *folds > 0 {
		rolling(o, *folds, *share, *worst, *bake, *features, began)
		return
	}
	res, err := backtest.Run(o)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	window := fmt.Sprintf("the last %.0f days, in-sample", *days)
	if *holdout > 0 || *split > 0 {
		window = fmt.Sprintf("the requests since %s, with rates and spread measured on the older ones",
			time.Unix(int64(res.Split), 0).Format("2006-01-02 15:04"))
	}
	fmt.Printf("Backtest on past requests of %s (%d transcripts). Real counts in, so this tests the time model, not the counting.\n", window, res.Files)
	w := func(f string, a ...any) { fmt.Printf(f, a...) }
	fmt.Println("Per-call model only:")
	backtest.Report(w, res.Plain, 0)
	if res.Spread != nil {
		fmt.Printf("With the speed spread of %d earlier requests:\n", res.Spread.N)
		backtest.Report(w, res.WithSpread, *worst)
	}
	fmt.Printf("Target: ~80%% inside P10-P90. (%.0f s)\n", time.Since(began).Seconds())

	if *dump != "" {
		strip := func(rows []backtest.Row) []backtest.Row {
			out := make([]backtest.Row, len(rows))
			for i, r := range rows {
				r.Text = ""
				out[i] = r
			}
			return out
		}
		b, _ := json.Marshal(map[string]any{"split": res.Split, "files": res.Files, "train_requests": res.TrainRequests, "train": strip(res.Train),
			"spread": res.Spread, "plain": strip(res.Plain), "spread_rows": strip(res.WithSpread)})
		if err := os.WriteFile(*dump, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
}
