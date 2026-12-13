package main

import (
	"fmt"
	"strings"
	"time"

	"claude-howlong/internal/backtest"
	"claude-howlong/internal/regress"
)

const controlName = "M0 per-call simulation x speed spread (control)"

// printBakeoff scores every model on the same requests, overall and on the requests that are worth estimating
// (5 or more tool calls), and applies the acceptance rule.
func printBakeoff(folds []*backtest.Result, began time.Time) {
	table, skipped := backtest.Bakeoff(folds)
	fmt.Println("== All requests the simple baseline can also answer")
	printTable(table, func(backtest.Row) bool { return true }, true)
	fmt.Println("\n== Requests with 5 or more tool calls (the ones an estimate is asked for)")
	printTable(table, func(r backtest.Row) bool { return backtest.Calls(r.Act) >= 5 }, true)

	fmt.Println("\n== By size of each model's own P50 (all requests with a baseline): inside / P50 error / interval score")
	for _, name := range table.Names {
		var parts []string
		for b, label := range []string{"< 5 min", "5-20 min", "> 20 min"} {
			sub := backtest.Keep(backtest.OnBaseline(table.Preds[name]), func(backtest.Row) bool { return true })
			var in []backtest.Pred
			for _, p := range sub {
				if regress.Band(p.P50) == b {
					in = append(in, p)
				}
			}
			if s := backtest.ScoreOf(in); s.N > 0 {
				parts = append(parts, fmt.Sprintf("%s n=%d %.0f%% / %.0f%% / %.2f", label, s.N, s.Inside*100, s.P50Error*100, s.Interval))
			}
		}
		fmt.Printf("  %-52s %s\n", name, strings.Join(parts, " | "))
	}
	for _, s := range skipped {
		fmt.Println("  note:", s)
	}
	fmt.Printf("(%.0f s)\n", time.Since(began).Seconds())
}

func printTable(table *backtest.Table, keep func(backtest.Row) bool, rule bool) {
	scored := map[string][]backtest.Pred{}
	scores := map[string]backtest.Score{}
	for _, name := range table.Names {
		scored[name] = backtest.Keep(backtest.OnBaseline(table.Preds[name]), keep)
		scores[name] = backtest.ScoreOf(scored[name])
	}
	control := scores[controlName]
	controlScores := backtest.IntervalScores(scored[controlName])
	fmt.Printf("%-52s %5s %7s %8s %7s %9s %14s %8s  %s\n", "model", "n", "inside", "P50 err", "logerr", "interval", "gain vs M0", "closer", "rule")
	for _, name := range table.Names {
		s := scores[name]
		gain, verdict := "", ""
		if name != controlName {
			g, half, _ := backtest.PairedGain(backtest.IntervalScores(scored[name]), controlScores)
			gain = fmt.Sprintf("%+.2f +-%.2f", g, half)
		}
		if rule && name != controlName && !strings.HasPrefix(name, "M0a") {
			v := backtest.Judge(s, control)
			verdict = fmt.Sprintf("beats M0 %s | inside 78-88%% %s | P50 <= baseline %s => %s", yn(v.BeatsControl), yn(v.InsideOK), yn(v.BeatsBaseline), map[bool]string{true: "ACCEPT", false: "reject"}[v.Accepted()])
		}
		fmt.Printf("%-52s %5d %6.0f%% %7.0f%% %7.2f %9.2f %14s %7.0f%%  %s\n", name, s.N, s.Inside*100, s.P50Error*100, s.LogError, s.Interval, gain, s.Closer*100, verdict)
	}
	fmt.Printf("simple baseline on the same requests: median error %.0f%%\n", control.BaselineError*100)
}

func yn(b bool) string {
	if b {
		return "yes"
	}
	return "NO"
}
