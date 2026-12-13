package history

import (
	"encoding/json"
	"os"
	"runtime"
	"sync"

	"claude-howlong/internal/backtest"
	"claude-howlong/internal/cclog"
	"claude-howlong/internal/store"
)

// The request index keeps, for every transcript, the typed requests measured in it (the `files` table of the
// database). A transcript only changes by being appended to, so a file with the same size and modification time
// gives the same requests: only new or changed files are parsed again. Without the index `ate history` parses
// every transcript of the last 60 days (about 7 s on 5 GB); with it, only what changed since the last call.

// rowsOfFile measures every typed request of a transcript (subagent files have none of their own).
func rowsOfFile(ps *cclog.Parser, path string) []Row {
	f, err := ps.LoadFile(path)
	if err != nil {
		return nil
	}
	var rows []Row
	for _, p := range backtest.PastOf(path, f, "") {
		c := p.Act.Counts
		rows = append(rows, Row{Start: p.Req.Start, Minutes: p.Act.ActiveMin, Edits: c.Edits, Reads: c.Reads, Searches: c.Searches,
			Commands: c.Commands, FixLoops: c.FixLoops, Other: c.OtherCalls, WriteLines: c.WriteLines, Turns: p.Act.Turns,
			Project: cclog.NormPath(p.CWD), Text: RequestText(p.Req.Text)})
	}
	return rows
}

// Stats say where the requests of a listing came from.
type Stats struct{ Files, Parsed, FromIndex int }

// requestsSince lists the requests started at or after `since` in the transcripts modified since then, using and
// refreshing the index when useIndex is set.
func requestsSince(since float64, workers int, useIndex bool) ([]Row, Stats) {
	files := cclog.FindTranscripts(since)
	var db *store.DB
	index := map[string]store.FileEntry{}
	if useIndex {
		var err error
		if db, err = store.Open(); err == nil {
			if index, err = db.FileIndex(); err != nil {
				index = map[string]store.FileEntry{}
			}
		}
	}
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	per := make([][]Row, len(files))
	fresh := make([]*store.FileEntry, len(files)) // set for a file that was parsed now
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			ps := cclog.NewParser(cclog.DefaultOptions())
			for i := range jobs {
				info, err := os.Stat(files[i])
				if err != nil {
					continue
				}
				size, mtime := info.Size(), info.ModTime().UnixNano()
				if old, ok := index[files[i]]; ok && old.Size == size && old.MTime == mtime {
					if json.Unmarshal(old.Rows, &per[i]) == nil {
						continue
					}
					per[i] = nil // an unreadable entry is measured again
				}
				rows := rowsOfFile(ps, files[i])
				enc, _ := json.Marshal(rows)
				per[i], fresh[i] = rows, &store.FileEntry{Path: files[i], Size: size, MTime: mtime, Rows: enc}
			}
		})
	}
	for i := range files {
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	st := Stats{Files: len(files)}
	var rows []Row
	var changed []store.FileEntry
	for i, r := range per {
		if fresh[i] != nil {
			changed = append(changed, *fresh[i])
			st.Parsed++
		} else {
			st.FromIndex++
		}
		for _, row := range r {
			if row.Start >= since {
				rows = append(rows, row)
			}
		}
	}
	if db != nil && len(changed) > 0 {
		var gone []string // transcripts Claude Code has cleaned up
		for p := range index {
			if _, err := os.Stat(p); err != nil {
				gone = append(gone, p)
			}
		}
		_ = db.PutFiles(changed, gone) // the index is a cache: a failure is not an error
	}
	return rows, st
}
