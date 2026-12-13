package score

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/estimate"
	"claude-howlong/internal/rates"
	"claude-howlong/internal/store"
	"claude-howlong/internal/testkit"
)

type obj = testkit.Obj

// env points the data and projects folders at a temp dir, replaces the calibration spawn (a test must never start
// the real program) and returns the time an hour ago, when the synthetic session starts. `spawned` counts calls.
type env struct {
	t       *testing.T
	base    float64
	session string
	spawned int
	played  int // times the Stop hook played the end-of-work sound
}

func setup(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	oldP, oldD, oldS, oldSound := cclog.ProjectsDir, cclog.DataDir, SpawnCalibrate, PlaySound
	cclog.ProjectsDir, cclog.DataDir = filepath.Join(dir, "projects"), filepath.Join(dir, "data")
	if err := os.MkdirAll(cclog.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, base: float64(time.Now().UnixNano())/1e9 - 3600,
		session: filepath.Join(cclog.ProjectsDir, "C--Work-demo", "s1.jsonl")}
	SpawnCalibrate = func() error { e.spawned++; return nil }
	PlaySound = func() { e.played++ } // a test must never make a sound
	t.Setenv("ATE_SOUND", "")
	t.Cleanup(func() {
		store.Reset()
		cclog.ProjectsDir, cclog.DataDir, SpawnCalibrate, PlaySound = oldP, oldD, oldS, oldSound
	})
	return e
}

func (e *env) data(name string) string { return filepath.Join(cclog.DataDir, name) }

// writeRates stores a current-format rates.json (the file only has to look fresh to the hook).
func (e *env) writeRates() {
	b, _ := json.Marshal(&rates.Rates{Format: rates.Format, BucketTokens: 25000, Models: map[string]*rates.ModelRates{}})
	if err := os.WriteFile(e.data("rates.json"), b, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) writeEstimates(rs ...estimate.Record) {
	e.t.Helper()
	db, err := store.Open()
	if err != nil {
		e.t.Fatal(err)
	}
	for _, r := range rs {
		b, _ := json.Marshal(r)
		if err := db.AddEstimate(r.ID, r.TS, b); err != nil {
			e.t.Fatal(err)
		}
	}
}

// putRaw stores a scored row exactly as given (rows written by older versions have fields the structs lack).
func (e *env) putRaw(id, status string, data []byte) {
	e.t.Helper()
	db, err := store.Open()
	if err != nil {
		e.t.Fatal(err)
	}
	if err := db.UpdateActuals(func(a *store.ActualRows) error { return a.Put(id, status, data) }); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) actuals() map[string]estimate.Scored {
	out := map[string]estimate.Scored{}
	for _, r := range estimate.LoadScored() {
		out[r.EstimateID] = r
	}
	return out
}

func (e *env) write(tr *testkit.Transcript) { tr.Write(e.session, false) }

func counts(extra map[string]any, scenarios ...obj) map[string]any {
	sc := make([]any, len(scenarios))
	for i, s := range scenarios {
		sc[i] = map[string]any(s)
	}
	out := map[string]any{"scenarios": sc}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// est is an estimate of one scenario, "5 reads", of P50 p50 minutes.
func est(id string, ts float64, task string, p50 float64, extra map[string]any) estimate.Record {
	return estimate.Record{ID: id, TS: ts, Project: "c:/work/demo", Model: testkit.Model, Task: task, TaskType: "other",
		Counts: counts(extra, obj{"reads": 5}), P10: p50 / 2, P50: p50, P90: p50 * 2, MedianTurns: 6}
}

func cclogProjects() string { return cclog.ProjectsDir }

func near(t *testing.T, name string, got, want, delta float64) {
	t.Helper()
	if math.Abs(got-want) > delta {
		t.Errorf("%s: got %.3f, want %.3f (±%.3f)", name, got, want, delta)
	}
}

// ed is one quick Edit: the worker changed something, so the task has begun.
func ed(tr *testkit.Transcript) {
	edit := tr.Tool("Edit", obj{"file_path": "a.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 1}, edit)
	tr.ResultWith(edit, testkit.ResultOpts{Gap: 0.1})
}

func rd(tr *testkit.Transcript, dur, gap float64) {
	read := tr.Tool("Read", obj{"file_path": "a.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: dur}, read)
	tr.ResultWith(read, testkit.ResultOpts{Gap: gap})
}
