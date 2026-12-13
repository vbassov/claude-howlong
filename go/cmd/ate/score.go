package main

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/history"
	"claude-howlong/internal/score"
)

// compareCmd compares an estimate with what happened (the whole session after it), prints a report of every past
// comparison, or fixes the stored scores by hand.
func compareCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	id := fs.String("id", "", "estimate id (default: the latest)")
	session := fs.String("session", "", "transcript .jsonl (default: the one containing the estimate id)")
	until := fs.String("until", "", "ignore activity after this local time, e.g. 2026-11-13T14:05:00")
	report := fs.Bool("report", false, "summarize all past comparisons")
	invalidate := fs.Bool("invalidate", false, "mark the scored estimates given as arguments as measured wrongly: kept, but never learned from or reported")
	reason := fs.String("reason", "marked invalid by hand", "why (with -invalidate)")
	rescore := fs.Bool("rescore", false, "score the estimates given as arguments again (default: every scored one) with the Stop hook's window rules")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(stderr, err); return 1 }
	switch {
	case *report:
		if err := score.Report(stdout); err != nil {
			return fail(err)
		}
	case *invalidate:
		if fs.NArg() == 0 {
			fmt.Fprintln(stderr, "ate compare: -invalidate takes estimate ids")
			return 2
		}
		known, err := score.Invalidate(fs.Args(), *reason)
		if err != nil {
			return fail(err)
		}
		for _, id := range fs.Args() {
			msg := "no scored row with this id"
			if known[id] {
				msg = "marked invalid"
			}
			fmt.Fprintf(stdout, "%s: %s\n", id, msg)
		}
	case *rescore:
		if err := score.Rescore(stdout, fs.Args(), 0); err != nil {
			return fail(err)
		}
	default:
		o := score.CompareOptions{ID: *id, Session: *session, Until: math.Inf(1), Now: float64(time.Now().UnixNano()) / 1e9}
		if *until != "" {
			t, err := parseLocal(*until)
			if err != nil {
				fmt.Fprintln(stderr, "ate compare: -until must look like 2026-11-13T14:05:00:", err)
				return 2
			}
			o.Until = float64(t.UnixNano()) / 1e9
		}
		if err := score.Compare(stdout, o); err != nil {
			return fail(err)
		}
	}
	return 0
}

func parseLocal(s string) (time.Time, error) {
	var last error
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		t, err := time.ParseInLocation(layout, s, time.Local)
		if err == nil {
			return t, nil
		}
		last = err
	}
	return time.Time{}, last
}

// autoscoreCmd is the Stop hook: it reads the hook JSON on stdin, scores the session's estimates and says nothing.
func autoscoreCmd(stdin io.Reader) int {
	score.Hook(stdin, 0)
	return 0
}

// historyCmd lists past requests with their real time and counts.
func historyCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd, _ := os.Getwd()
	project := fs.String("project", cwd, "project folder (default: the current folder)")
	everywhere := fs.Bool("everywhere", false, "search all projects, not only this one")
	limit := fs.Int("limit", 15, "rows to show")
	days := fs.Float64("days", 60, "history window")
	noIndex := fs.Bool("noindex", false, "parse every transcript instead of using the request index")
	stats := fs.Bool("stats", false, "say on stderr how many transcripts were parsed and how many came from the index")
	var words multi
	fs.Var(&words, "grep", "only requests whose text contains this word (repeat it, or give more words after the flags)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	words = append(words, fs.Args()...)
	o := history.Options{Days: *days, Words: words, NoIndex: *noIndex}
	if !*everywhere {
		o.Project = cclog.NormPath(*project)
	}
	rows, st := history.PastStats(o)
	history.Print(stdout, rows, o, *limit)
	if *stats {
		fmt.Fprintf(stderr, "%d transcripts: %d parsed, %d from the request index\n", st.Files, st.Parsed, st.FromIndex)
	}
	return 0
}

// multi is a flag that can be given several times.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, " ") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }
