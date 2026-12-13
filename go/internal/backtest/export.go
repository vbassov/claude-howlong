package backtest

import (
	"encoding/json"
	"io"
	"time"
)

// Record is one request as an outside tool (a notebook or script) sees it: everything known before the
// work starts, what the per-call simulation said, and the real minutes. No request text.
type Record struct {
	Fold     int      `json:"fold"`
	Set      string   `json:"set"` // "train": learned from in this fold; "test": predicted in this fold
	Start    float64  `json:"start"`
	Hour     int      `json:"hour"`
	Weekday  int      `json:"weekday"`
	Session  string   `json:"session"`
	Project  string   `json:"project"`
	Model    string   `json:"model"`
	Effort   string   `json:"effort"`
	Ctx      int64    `json:"ctx"`
	TextLen  int      `json:"text_len"`
	Reads    int      `json:"reads"`
	Searches int      `json:"searches"`
	Edits    int      `json:"edits"`
	Commands int      `json:"commands"`
	FixLoops int      `json:"fix_loops"`
	Other    int      `json:"other"`
	Book     int      `json:"bookkeeping"`
	Writes   int      `json:"write_lines"`
	Distinct int      `json:"distinct_commands"`
	Tools    int      `json:"distinct_tools"`
	BgLaunch int      `json:"background"`
	SimP10   float64  `json:"sim_p10"`
	SimP50   float64  `json:"sim_p50"`
	SimP90   float64  `json:"sim_p90"`
	SimModel float64  `json:"sim_model"`
	SimTools float64  `json:"sim_tools"`
	SimCmds  float64  `json:"sim_cmds"`
	SimWrite float64  `json:"sim_writes"`
	SimTurns float64  `json:"sim_turns"`
	Baseline *float64 `json:"baseline"`
	Actual   float64  `json:"actual"`
	Shipped  float64  `json:"shipped_p50,omitempty"` // M6 as built (test rows only)
	ShipP10  float64  `json:"shipped_p10,omitempty"`
	ShipP90  float64  `json:"shipped_p90,omitempty"`
}

// Export writes one JSON line per request per fold (training rows and tested rows), for experiments with models
// that are not built into the program.
func Export(w io.Writer, folds []*Result) error {
	enc := json.NewEncoder(w)
	for fi, f := range folds {
		put := func(set string, rows []Row, shipped []Row) error {
			for i, r := range rows {
				a := r.Act
				c := a.Counts
				t := time.Unix(int64(a.Start), 0)
				bg := 0
				for _, n := range a.Background {
					bg += n
				}
				rec := Record{Fold: fi, Set: set, Start: a.Start, Hour: t.Hour(), Weekday: int(t.Weekday()), Session: r.Session,
					Project: r.Project, Model: r.Model, Effort: r.Effort, Ctx: a.FirstCtx, TextLen: r.TextLen,
					Reads: c.Reads, Searches: c.Searches, Edits: c.Edits, Commands: c.Commands, FixLoops: c.FixLoops,
					Other: c.OtherCalls, Book: c.Bookkeeping, Writes: c.WriteLines, Distinct: len(a.Runs), Tools: len(a.Tools),
					BgLaunch: bg, SimP10: r.P10, SimP50: r.P50, SimP90: r.P90, SimModel: r.Parts[0], SimTools: r.Parts[1], SimCmds: r.Parts[2],
					SimWrite: r.Parts[3], SimTurns: r.Parts[4], Baseline: r.Baseline, Actual: r.Actual}
				if i < len(shipped) && shipped[i].Act == a {
					rec.Shipped, rec.ShipP10, rec.ShipP90 = shipped[i].P50, shipped[i].P10, shipped[i].P90
				}
				if err := enc.Encode(rec); err != nil {
					return err
				}
			}
			return nil
		}
		if err := put("train", f.Train, nil); err != nil {
			return err
		}
		if err := put("test", f.Plain, f.Final); err != nil {
			return err
		}
	}
	return nil
}
