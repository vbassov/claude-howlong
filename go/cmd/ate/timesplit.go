package main

import (
	"bufio"
	"encoding/json"
	"flag"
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
)

type row struct {
	Session      string             `json:"session"`
	Start        float64            `json:"start"`
	Actual       float64            `json:"actual"` // active minutes
	Wall         float64            `json:"wall"`
	Human        float64            `json:"human"`
	Turns        int                `json:"turns"`
	Reads        int                `json:"reads"`
	Searches     int                `json:"searches"`
	Edits        int                `json:"edits"`
	Commands     int                `json:"commands"`
	Other        int                `json:"other_calls"`
	Book         int                `json:"bookkeeping"`
	Loops        int                `json:"fix_loops"`
	Lines        int                `json:"write_lines"`
	RunsN        int                `json:"runs_n"`
	FirstCtx     int64              `json:"first_ctx"`
	Model        string             `json:"model"`
	Effort       string             `json:"effort"`
	ModelS       float64            `json:"model_s"`
	ToolS        float64            `json:"tool_s"`
	OtherS       float64            `json:"other_s"`
	SlowS        float64            `json:"slow_tool_s"`
	OtherTurnS   float64            `json:"other_turn_s"`
	OtherSystemS float64            `json:"other_system_s"`
	ByTool       map[string]float64 `json:"-"`
}

func (r *row) calls() int { return r.Reads + r.Searches + r.Edits + r.Commands + r.Other }

var noFilter bool // -nofilter: read every line fully (same result, slower)

func collect(sinceTS float64, workers int) []row {
	files := cclog.FindTranscripts(sinceTS)
	var mu sync.Mutex
	var rows []row
	var wg sync.WaitGroup
	next := make(chan string)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opts := cclog.DefaultOptions()
			opts.Since = sinceTS
			opts.NoPrefilter = noFilter
			ps := cclog.NewParser(opts)
			for path := range next {
				if strings.Contains(filepath.ToSlash(path), "/subagents/") {
					continue
				}
				f, err := ps.LoadFile(path)
				if err != nil || f.Main() == nil {
					continue
				}
				session := strings.TrimSuffix(filepath.Base(path), ".jsonl")
				if len(session) > 8 {
					session = session[:8]
				}
				var local []row
				for _, req := range measure.Requests(f.Main().Events) {
					a := measure.Measure(f.Main().Events, nil, req.Start, req.Until)
					if a.Turns == 0 {
						continue
					}
					c := a.Counts
					runsN := 0
					for _, n := range a.Runs {
						runsN += n
					}
					local = append(local, row{Session: session, Start: req.Start, Actual: a.ActiveMin, Wall: a.WallMin, Human: a.HumanMin,
						Turns: a.Turns, Reads: c.Reads, Searches: c.Searches, Edits: c.Edits, Commands: c.Commands, Other: c.OtherCalls,
						Book: c.Bookkeeping, Loops: c.FixLoops, Lines: c.WriteLines, RunsN: runsN, FirstCtx: a.FirstCtx,
						Model: a.Model, Effort: a.Effort, ModelS: a.Split.ModelS, ToolS: a.Split.ToolS, OtherS: a.Split.OtherS,
						SlowS: a.Split.SlowToolS, OtherTurnS: a.Split.OtherTurnS, OtherSystemS: a.Split.OtherSystemS,
						ByTool: a.Split.ByTool})
				}
				mu.Lock()
				rows = append(rows, local...)
				mu.Unlock()
			}
		}()
	}
	for _, p := range files {
		next <- p
	}
	close(next)
	wg.Wait()
	sort.Slice(rows, func(i, j int) bool { return rows[i].Start < rows[j].Start })
	return rows
}

func pct(a, b float64) string {
	if b == 0 {
		return "   -"
	}
	return fmt.Sprintf("%3.0f%%", 100*a/b)
}

func timesplit(args []string) {
	fs := flag.NewFlagSet("timesplit", flag.ExitOnError)
	days := fs.Float64("days", 60, "requests of the last N days")
	out := fs.String("rows", "", "also write one JSON row per request to this file")
	workers := fs.Int("workers", runtime.NumCPU(), "parallel parsers")
	fs.BoolVar(&noFilter, "nofilter", false, "turn off the line prefilter (same result, slower)")
	_ = fs.Parse(args)
	began := time.Now()
	rows := collect(float64(time.Now().Unix())-*days*86400, *workers)
	fmt.Printf("%d requests read in %.1f s\n", len(rows), time.Since(began).Seconds())
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		w := bufio.NewWriter(f)
		for i := range rows {
			b, _ := json.Marshal(&rows[i])
			w.Write(b)
			w.WriteByte('\n')
		}
		w.Flush()
		f.Close()
	}

	var kept []row
	for _, r := range rows {
		if r.Actual*60 >= 10 { // same floor as the backtest
			kept = append(kept, r)
		}
	}
	fmt.Printf("%d requests with 10 s or more of active time\n\n", len(kept))

	type bucket struct {
		name                             string
		lo, hi                           float64
		n                                int
		active, model, tool, other, slow float64
	}
	bands := []*bucket{{name: "under 1 min", lo: 0, hi: 1}, {name: "1-5 min", lo: 1, hi: 5}, {name: "5-20 min", lo: 5, hi: 20}, {name: "over 20 min", lo: 20, hi: math.Inf(1)}}
	total := &bucket{name: "all"}
	byTool := map[string]float64{}
	for _, r := range kept {
		for _, b := range append([]*bucket{total}, bands...) {
			if b != total && !(r.Actual >= b.lo && r.Actual < b.hi) {
				continue
			}
			b.n++
			b.active += r.Actual * 60
			b.model += r.ModelS
			b.tool += r.ToolS
			b.other += r.OtherS
			b.slow += r.SlowS
		}
		for k, v := range r.ByTool {
			byTool[k] += v
		}
	}
	fmt.Println("Where the active time went (seconds in model turns / waiting for tools / other):")
	fmt.Printf("%-13s %5s %9s  %6s %6s %6s   %s\n", "request size", "n", "hours", "model", "tools", "other", "of tool time, in single calls of 60 s or more")
	for _, b := range append(bands, total) {
		fmt.Printf("%-13s %5d %9.1f  %6s %6s %6s   %s\n", b.name, b.n, b.active/3600, pct(b.model, b.active), pct(b.tool, b.active), pct(b.other, b.active), pct(b.slow, b.tool))
	}

	type kv struct {
		k string
		v float64
	}
	var tools []kv
	for k, v := range byTool {
		tools = append(tools, kv{k, v})
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].v > tools[j].v })
	fmt.Println("\nTool time by tool (top 12):")
	for i, t := range tools {
		if i == 12 {
			break
		}
		fmt.Printf("  %-34s %7.1f h  %s of all tool time\n", t.k, t.v/3600, pct(t.v, total.tool))
	}

	// Same number of calls, very different times: what separates the slow quarter from the fast one?
	var same []row
	for _, r := range kept {
		if c := r.calls(); c >= 8 && c <= 12 {
			same = append(same, r)
		}
	}
	sort.Slice(same, func(i, j int) bool { return same[i].Actual < same[j].Actual })
	fmt.Printf("\nRequests with 8-12 tool calls (n=%d), by quarter of active time:\n", len(same))
	fmt.Printf("%-8s %8s %8s  %7s %7s %7s %8s %7s\n", "quarter", "median", "turns", "model s", "tool s", "other s", "slow s", "s/turn")
	for q := 0; q < 4 && len(same) >= 4; q++ {
		part := same[q*len(same)/4 : (q+1)*len(same)/4]
		var turns, m, t, o, sl float64
		for _, r := range part {
			turns += float64(r.Turns)
			m += r.ModelS
			t += r.ToolS
			o += r.OtherS
			sl += r.SlowS
		}
		n := float64(len(part))
		fmt.Printf("Q%-7d %6.1f m %8.1f  %7.0f %7.0f %7.0f %8.0f %7.1f\n", q+1, part[len(part)/2].Actual, turns/n, m/n, t/n, o/n, sl/n, m/turns)
	}
}
