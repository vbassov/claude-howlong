// Package history lists past requests with their real active time and counts, so the estimator agent can anchor its
// scenarios on similar work that really happened on this machine (reference class). Read-only; human waits are
// excluded, like everywhere else in the estimator.
package history

import (
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"
)

var tag = regexp.MustCompile(`<[^>]+>`)

// RequestText is a typed request as one readable line (slash-command tags removed).
func RequestText(text string) string {
	return strings.Join(strings.Fields(tag.ReplaceAllString(text, " ")), " ")
}

// Row is one past request.
type Row struct {
	Start                                                         float64
	Minutes                                                       float64
	Edits, Reads, Searches, Commands, FixLoops, Other, WriteLines int
	Turns                                                         int
	Project, Text                                                 string
}

// Options of a listing.
type Options struct {
	Project    string   // normalised project folder; "" means every project
	Days       float64  // history window (default 60)
	Words      []string // only requests whose text contains all of these (case-insensitive)
	MinSeconds float64  // skip shorter requests (default 10)
	Now        float64  // 0 = the clock
	Workers    int
	NoIndex    bool // parse every transcript instead of using the request index
}

// Past returns the past requests, newest first.
func Past(o Options) []Row {
	rows, _ := PastStats(o)
	return rows
}

// PastStats is Past, and says how many transcripts were parsed and how many came from the request index.
func PastStats(o Options) ([]Row, Stats) {
	if o.Days <= 0 {
		o.Days = 60
	}
	if o.MinSeconds <= 0 {
		o.MinSeconds = 10
	}
	if o.Now == 0 {
		o.Now = float64(time.Now().UnixNano()) / 1e9
	}
	words := make([]string, len(o.Words))
	for i, w := range o.Words {
		words[i] = strings.ToLower(w)
	}
	all, st := requestsSince(o.Now-o.Days*86400, o.Workers, !o.NoIndex)
	var rows []Row
	for _, r := range all {
		if (o.Project != "" && r.Project != o.Project) || r.Minutes*60 < o.MinSeconds || !containsAll(strings.ToLower(r.Text), words) {
			continue
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Start > rows[j].Start })
	return rows, st
}

func containsAll(text string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

func median(sorted []float64) float64 {
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// Print writes the listing the agent reads: a summary line, then a table of the newest `limit` requests.
func Print(w io.Writer, rows []Row, o Options, limit int) {
	scope := "all projects"
	if o.Project != "" {
		scope = o.Project
	}
	days := int(o.Days)
	if days <= 0 {
		days = 60
	}
	matching := ""
	if len(o.Words) > 0 {
		matching = " matching [" + strings.Join(o.Words, " ") + "]"
	}
	if len(rows) == 0 {
		fmt.Fprintf(w, "No past requests in %s (last %d days)%s. Try -everywhere or fewer words.\n", scope, days, matching)
		return
	}
	minutes := make([]float64, len(rows))
	for i, r := range rows {
		minutes[i] = r.Minutes
	}
	sort.Float64s(minutes)
	p90 := minutes[int(0.9*float64(len(minutes)-1))]
	fmt.Fprintf(w, "%d past requests in %s%s: median %.1f min, P90 %.1f min (real active time, human waits excluded). Newest first:\n",
		len(rows), scope, matching, median(minutes), p90)
	fmt.Fprintf(w, "  %-11s %5s %5s %5s %5s %4s %4s %5s %5s  %s\n", "when", "min", "edits", "lines", "reads", "srch", "cmds", "loops", "other", "request")
	for i, r := range rows {
		if i >= limit {
			break
		}
		where := ""
		if o.Project == "" {
			where = "[" + r.Project[strings.LastIndex(r.Project, "/")+1:] + "] "
		}
		text := []rune(r.Text)
		if len(text) > 80 {
			text = text[:80]
		}
		when := time.Unix(int64(r.Start), 0).Format("01-02 15:04")
		fmt.Fprintf(w, "  %-11s %5.1f %5d %5d %5d %4d %4d %5d %5d  %s%s\n", when, r.Minutes, r.Edits, r.WriteLines, r.Reads,
			r.Searches, r.Commands, r.FixLoops, r.Other, where, string(text))
	}
}
