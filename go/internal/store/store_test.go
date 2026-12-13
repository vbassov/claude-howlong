package store

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"claude-howlong/internal/cclog"
)

func isolate(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	old := cclog.DataDir
	cclog.DataDir = dir
	t.Cleanup(func() { Reset(); cclog.DataDir = old })
	return dir
}

func mustOpen(t *testing.T) *DB {
	t.Helper()
	db, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func put(t *testing.T, db *DB, id, status, data string) {
	t.Helper()
	if err := db.UpdateActuals(func(a *ActualRows) error { return a.Put(id, status, []byte(data)) }); err != nil {
		t.Fatal(err)
	}
}

func ids(blobs [][]byte) string {
	var out []string
	for _, b := range blobs {
		out = append(out, string(b))
	}
	return strings.Join(out, ",")
}

func TestFreshDatabaseIsEmptyAndKeptForTheProcess(t *testing.T) {
	isolate(t)
	db := mustOpen(t)
	if again := mustOpen(t); again != db {
		t.Error("a second Open made a second handle")
	}
	for name, got := range map[string]func() ([][]byte, error){"estimates": db.Estimates, "actuals": db.Actuals} {
		if rows, err := got(); err != nil || len(rows) != 0 {
			t.Errorf("%s: %v %v", name, rows, err)
		}
	}
	if jobs, err := db.Jobs(); err != nil || len(jobs) != 0 {
		t.Errorf("jobs: %v %v", jobs, err)
	}
	if _, err := os.Stat(Path()); err != nil {
		t.Error(err)
	}
}

func TestPutMovesARowToTheEndAndSetKeepsItsPlace(t *testing.T) {
	isolate(t)
	db := mustOpen(t)
	put(t, db, "a", "final", "A1")
	put(t, db, "b", "final", "B1")
	put(t, db, "a", "final", "A2") // replaced: now the newest
	if rows, _ := db.Actuals(); ids(rows) != "B1,A2" {
		t.Errorf("after put: %s", ids(rows))
	}
	err := db.UpdateActuals(func(a *ActualRows) error { return a.Set("b", "invalid", []byte("B2")) })
	if rows, _ := db.Actuals(); err != nil || ids(rows) != "B2,A2" {
		t.Errorf("after set: %s %v", ids(rows), err)
	}
	if st, _ := db.ActualStatuses(); st["a"] != "final" || st["b"] != "invalid" {
		t.Errorf("statuses %v", st)
	}
}

func TestAFailedTransactionChangesNothing(t *testing.T) {
	isolate(t)
	db := mustOpen(t)
	put(t, db, "a", "final", "A1")
	boom := errors.New("boom")
	err := db.UpdateActuals(func(a *ActualRows) error {
		if err := a.Put("b", "final", []byte("B1")); err != nil {
			return err
		}
		if err := a.Set("a", "invalid", []byte("A2")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
	if rows, _ := db.Actuals(); ids(rows) != "A1" {
		t.Errorf("a rolled-back transaction left %s", ids(rows))
	}
}

func TestReadThenWriteSeesTheRowItReplaces(t *testing.T) {
	isolate(t)
	db := mustOpen(t)
	put(t, db, "a", "invalid", "old")
	var seen string
	err := db.UpdateActuals(func(a *ActualRows) error {
		status, data, ok, err := a.Get("a")
		seen = fmt.Sprintf("%s %s %v", status, data, ok)
		if err != nil {
			return err
		}
		_, _, ok2, _ := a.Get("missing")
		if ok2 {
			t.Error("a missing row was found")
		}
		return nil
	})
	if err != nil || seen != "invalid old true" {
		t.Errorf("%q %v", seen, err)
	}
}

func TestEstimatesJobsAndTheFileIndex(t *testing.T) {
	isolate(t)
	db := mustOpen(t)
	for i, id := range []string{"E1", "E2", "E3"} {
		if err := db.AddEstimate(id, float64(i), []byte(id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddEstimate("E2", 9, []byte("E2b")); err != nil { // the same id again: replaced
		t.Fatal(err)
	}
	if rows, _ := db.Estimates(); ids(rows) != "E1,E3,E2b" {
		t.Errorf("estimates %s", ids(rows))
	}
	_ = db.AddJob("suite", 10, 1)
	_ = db.AddJob("Suite", 20, 2)
	if jobs, _ := db.Jobs(); len(jobs) != 2 || jobs[1] != (Job{"Suite", 20}) {
		t.Errorf("jobs %v", jobs)
	}
	if err := db.PutFiles([]FileEntry{{"p1", 1, 2, []byte("[1]")}, {"p2", 3, 4, []byte("[2]")}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.PutFiles([]FileEntry{{"p1", 5, 6, []byte("[3]")}}, []string{"p2"}); err != nil {
		t.Fatal(err)
	}
	idx, err := db.FileIndex()
	if err != nil || len(idx) != 1 || idx["p1"].Size != 5 || string(idx["p1"].Rows) != "[3]" {
		t.Errorf("index %v %v", idx, err)
	}
}

func TestOpeningTheDatabaseLeavesOtherFilesAlone(t *testing.T) {
	dir := isolate(t)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "rates.json"), []byte("{}"), 0o644)
	mustOpen(t)
	if _, err := os.Stat(filepath.Join(dir, "rates.json")); err != nil {
		t.Error("other files were touched")
	}
}

// ---- several processes ----

// TestHelperWriter is not a test: the tests below start it as a separate process, which is what a Claude session
// stopping is to the database.
func TestHelperWriter(t *testing.T) {
	dir, id := os.Getenv("STORE_TEST_DIR"), os.Getenv("STORE_TEST_ID")
	if dir == "" {
		t.Skip("helper process")
	}
	cclog.DataDir = dir
	db, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		row := fmt.Sprintf("%s-%d", id, i)
		if err := db.UpdateActuals(func(a *ActualRows) error {
			_, _, _, err := a.Get(row) // read, then write: the case a deferred transaction can fail halfway
			if err != nil {
				return err
			}
			return a.Put(row, "final", []byte(row))
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddEstimate("E-"+id, 1, []byte(id)); err != nil {
		t.Fatal(err)
	}
	if err := db.AddJob("job", 1, 1); err != nil {
		t.Fatal(err)
	}
}

func runHelpers(t *testing.T, dir string, n int) {
	t.Helper()
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperWriter$")
			cmd.Env = append(os.Environ(), "STORE_TEST_DIR="+dir, fmt.Sprintf("STORE_TEST_ID=p%02d", i))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("process %d: %v\n%s", i, err, out)
			}
		})
	}
	wg.Wait()
}

func TestProcessesWritingAtOnceLoseNothing(t *testing.T) {
	dir := isolate(t)
	mustOpen(t) // the database exists before the processes start
	runHelpers(t, dir, 12)
	db := mustOpen(t)
	act, _ := db.Actuals()
	est, _ := db.Estimates()
	jobs, _ := db.Jobs()
	if len(act) != 60 || len(est) != 12 || len(jobs) != 12 {
		t.Errorf("%d scored rows (want 60), %d estimates (want 12), %d jobs (want 12)", len(act), len(est), len(jobs))
	}
}

func TestProcessesCreatingTheDatabaseTogetherLoseNothing(t *testing.T) {
	dir := isolate(t)
	runHelpers(t, dir, 8) // nobody has created the database yet: all of them try
	db := mustOpen(t)
	est, _ := db.Estimates()
	act, _ := db.Actuals()
	jobs, _ := db.Jobs()
	if len(est) != 8 || len(act) != 40 || len(jobs) != 8 {
		t.Errorf("%d estimates (want 8), %d scored rows (want 40), %d jobs (want 8)", len(est), len(act), len(jobs))
	}
}
