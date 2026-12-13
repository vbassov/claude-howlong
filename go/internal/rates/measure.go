package rates

import (
	"encoding/gob"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"claude-howlong/internal/cclog"
)

// Options controls one measuring pass.
type Options struct {
	Days     float64       // use transcripts modified in the last N days (default 60)
	Now      float64       // Unix seconds the window counts back from; 0 = the clock
	Until    float64       // leave out activity after this time (the backtest tests on it); 0 = no limit
	MaxMTime float64       // skip files modified at or after this time (for comparing runs on a live machine); 0 = none
	Parser   cclog.Options // Since and Until are set from Days, Now and Until
	Workers  int           // 0 = one per CPU
	// CachePath, when set, keeps each file's contribution between runs so only changed files are parsed again.
	// Ignored when Until is set, because the contribution then depends on it.
	CachePath string
	// PerFile, when set, is called for every file that is parsed (never for one served from the cache), from
	// the worker goroutines: it must be safe for concurrent use. The backtest uses it to measure past
	// requests during the same pass instead of reading every transcript a second time.
	PerFile func(idx int, path string, f *cclog.File)
}

// Stats says how a pass went.
type Stats struct {
	Files, Parsed, FromCache int
	Bytes, BytesParsed       int64
}

// Result is the outcome of Measure.
type Result struct {
	Rates *Rates
	Acc   *Accumulator
	Stats Stats
}

// cacheVersion must change whenever the meaning of a cached contribution changes (accumulator layout, what the
// parser emits). The parser options are part of the key too.
const cacheVersion = 1

type cacheEntry struct {
	Size, ModNS  int64
	Since        float64
	MinTS, MaxTS float64
	Acc          *Accumulator
}

type cacheFile struct {
	Version string
	Entries map[string]*cacheEntry
}

func cacheKey(p cclog.Options) string {
	return fmt.Sprintf("rates-%d/format-%d/parser-%d", cacheVersion, Format, cclog.ParserVersion)
}

func loadCache(path string, key string) map[string]*cacheEntry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var c cacheFile
	if gob.NewDecoder(f).Decode(&c) != nil || c.Version != key {
		return nil
	}
	return c.Entries
}

// saveCache writes the cache next to its final name and renames it, so a reader never sees half a file.
func saveCache(path, key string, entries map[string]*cacheEntry) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	if err := gob.NewEncoder(tmp).Encode(&cacheFile{Version: key, Entries: entries}); err != nil {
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

// valid reports whether a cached contribution still stands: the file is unchanged, and moving the window
// start did not cut or add any line of it.
func (e *cacheEntry) valid(size, modNS int64, since float64) bool {
	if e == nil || e.Size != size || e.ModNS != modNS {
		return false
	}
	if e.Since == since || e.MinTS == 0 {
		return true
	}
	return e.MinTS >= e.Since && e.MinTS >= since
}

// Measure reads the transcripts of the last Days days and returns their rates.
func Measure(o Options) (*Result, error) {
	if o.Days <= 0 {
		o.Days = 60
	}
	now := o.Now
	if now == 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	since := now - o.Days*86400
	popts := o.Parser
	popts.Since = since
	popts.Until = math.Inf(1)
	if o.Until != 0 {
		popts.Until = o.Until
	}
	workers := o.Workers
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	useCache := o.CachePath != "" && o.Until == 0
	key := cacheKey(o.Parser)
	var old map[string]*cacheEntry
	if useCache {
		old = loadCache(o.CachePath, key)
	}

	files := cclog.FindTranscripts(since)
	if o.MaxMTime != 0 {
		var kept []string
		for _, p := range files {
			if info, err := os.Stat(p); err == nil && float64(info.ModTime().UnixNano())/1e9 < o.MaxMTime {
				kept = append(kept, p)
			}
		}
		files = kept
	}
	type job struct {
		idx  int
		path string
	}
	type done struct {
		acc         *Accumulator
		entry       *cacheEntry
		parsed      bool
		size, bytes int64
	}
	results := make([]done, len(files))
	jobs := make(chan job)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			ps := cclog.NewParser(popts)
			for j := range jobs {
				info, err := os.Stat(j.path)
				if err != nil {
					continue
				}
				modNS := info.ModTime().UnixNano()
				if e := old[j.path]; useCache && e.valid(info.Size(), modNS, since) {
					results[j.idx] = done{acc: e.Acc, entry: e, size: info.Size()}
					continue
				}
				data, err := os.ReadFile(j.path)
				if err != nil {
					continue
				}
				f := ps.Parse(data)
				if o.PerFile != nil {
					o.PerFile(j.idx, j.path, f)
				}
				acc := NewAccumulator()
				for _, s := range f.Streams {
					acc.AddStream(s.CWD, s.Events, s.Name == "main")
				}
				results[j.idx] = done{acc: acc, parsed: true, size: int64(len(data)), bytes: int64(len(data)),
					entry: &cacheEntry{Size: int64(len(data)), ModNS: modNS, Since: since, MinTS: f.MinTS, MaxTS: f.MaxTS, Acc: acc}}
			}
		})
	}
	for i, p := range files {
		jobs <- job{i, p}
	}
	close(jobs)
	wg.Wait()

	total := NewAccumulator()
	var st Stats
	st.Files = len(files)
	fresh := map[string]*cacheEntry{}
	for i, d := range results {
		if d.acc == nil {
			continue
		}
		total.Merge(d.acc)
		st.Bytes += d.size
		if d.parsed {
			st.Parsed++
			st.BytesParsed += d.bytes
		} else {
			st.FromCache++
		}
		if d.entry != nil {
			fresh[files[i]] = d.entry
		}
	}
	var cacheErr error
	if useCache && st.Parsed > 0 {
		cacheErr = saveCache(o.CachePath, key, fresh)
	}
	r := total.Finish()
	r.Generated = time.Now().Format("2006-01-02T15:04:05")
	r.Days = int(o.Days)
	r.Files = len(files)
	return &Result{Rates: r, Acc: total, Stats: st}, cacheErr
}
