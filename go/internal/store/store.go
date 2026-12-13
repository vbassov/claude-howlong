// Package store keeps what the estimator remembers between runs in one SQLite database (ate.db in the data
// folder): the estimates it gave, how they scored, the recorded long jobs and the index of past requests.
//
// SQLite (modernc.org/sqlite, pure Go) is used so that every write is a transaction: two Claude sessions stopping
// at once cannot lose a row or leave half a file, and a write costs 0.1 ms whatever the size of the history. The
// first time a data folder is opened the database is created empty.
//
// The package stores rows as JSON text next to the few columns it queries, so the row types stay in the packages
// that own them (estimate, score, history) and this package imports none of them.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"claude-howlong/internal/cclog"
)

// FileName is the database inside the data folder.
const FileName = "ate.db"

const schemaVersion = 1

const schema = `
CREATE TABLE estimates(seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, ts REAL NOT NULL, data TEXT NOT NULL);
CREATE TABLE actuals(seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, status TEXT NOT NULL, data TEXT NOT NULL);
CREATE TABLE jobs(seq INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, seconds REAL NOT NULL, ts REAL NOT NULL);
CREATE TABLE files(path TEXT PRIMARY KEY, size INTEGER NOT NULL, mtime INTEGER NOT NULL, rows TEXT NOT NULL);
`

// DB is an open database. It is safe for concurrent use inside one process and, through SQLite's own locking, across
// processes.
type DB struct {
	sql *sql.DB
	dir string
}

var (
	mu   sync.Mutex
	open = map[string]*DB{}
)

// Open returns the database of the current data folder (cclog.DataDir), creating and migrating it the first time.
// The handle is kept for the life of the process.
func Open() (*DB, error) {
	dir := cclog.DataDir
	mu.Lock()
	defer mu.Unlock()
	if d := open[dir]; d != nil {
		return d, nil
	}
	d, err := openDir(dir)
	if err != nil {
		return nil, err
	}
	open[dir] = d
	return d, nil
}

// Reset closes every open database (tests call it before they delete their folder).
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	for dir, d := range open {
		d.sql.Close()
		delete(open, dir)
	}
}

// Path is the database file of the current data folder.
func Path() string { return filepath.Join(cclog.DataDir, FileName) }

// openDir opens a database without keeping the handle (tests use it to stand for other processes).
func openDir(dir string) (*DB, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	// busy_timeout first: a second process waits for the lock instead of failing. WAL lets readers work while one
	// process writes. NORMAL syncs at checkpoints: a power cut can lose the last commits but never corrupts the file.
	dsn := filepath.Join(dir, FileName) + "?_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sdb.SetMaxOpenConns(1)
	d := &DB{sql: sdb, dir: dir}
	// Switching a brand-new file to WAL can fail with SQLITE_BUSY while other processes create it at the same
	// moment (the busy timeout does not cover that step), so the first connection is tried again.
	err = d.init()
	for i := 0; i < 50 && err != nil && strings.Contains(err.Error(), "SQLITE_BUSY"); i++ {
		time.Sleep(100 * time.Millisecond)
		err = d.init()
	}
	if err != nil {
		sdb.Close()
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, FileName), err)
	}
	return d, nil
}

// write runs fn in a transaction that takes the write lock at once (BEGIN IMMEDIATE), so a read followed by a write
// cannot fail halfway because another process wrote in between. fn must use c, the only connection.
func (d *DB) write(fn func(ctx context.Context, c *sql.Conn) error) error {
	ctx := context.Background()
	c, err := d.sql.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	if err := fn(ctx, c); err != nil {
		_, _ = c.ExecContext(ctx, "ROLLBACK")
		return err
	}
	if _, err := c.ExecContext(ctx, "COMMIT"); err != nil {
		_, _ = c.ExecContext(ctx, "ROLLBACK")
		return err
	}
	return nil
}

func (d *DB) init() error {
	var version int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version >= schemaVersion {
		return nil
	}
	return d.write(func(ctx context.Context, c *sql.Conn) error {
		if err := c.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version >= schemaVersion { // another process created it while we waited
			return nil
		}
		if _, err := c.ExecContext(ctx, schema); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion))
		return err
	})
}

// ---------- estimates ----------

// AddEstimate stores an estimate that was just given (a row with the same id is replaced).
func (d *DB) AddEstimate(id string, ts float64, data []byte) error {
	_, err := d.sql.Exec("INSERT OR REPLACE INTO estimates(id, ts, data) VALUES(?,?,?)", id, ts, string(data))
	return err
}

// Estimates are the stored estimates, oldest first.
func (d *DB) Estimates() ([][]byte, error) { return d.blobs("SELECT data FROM estimates ORDER BY seq") }

func (d *DB) blobs(query string) ([][]byte, error) {
	rs, err := d.sql.Query(query)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out [][]byte
	for rs.Next() {
		var s string
		if err := rs.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, []byte(s))
	}
	return out, rs.Err()
}

// ---------- scored estimates ----------

// Actuals are the scored rows, in the order they were last written (the newest last).
func (d *DB) Actuals() ([][]byte, error) { return d.blobs("SELECT data FROM actuals ORDER BY seq") }

// ActualStatuses maps every scored estimate id to its row status.
func (d *DB) ActualStatuses() (map[string]string, error) {
	rs, err := d.sql.Query("SELECT id, status FROM actuals")
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string]string{}
	for rs.Next() {
		var id, status string
		if err := rs.Scan(&id, &status); err != nil {
			return nil, err
		}
		out[id] = status
	}
	return out, rs.Err()
}

// Actuals is the scored rows inside one UpdateActuals transaction.
type ActualRows struct {
	ctx context.Context
	c   *sql.Conn
}

// UpdateActuals runs fn as one transaction on the scored rows: what fn reads cannot change before it writes.
func (d *DB) UpdateActuals(fn func(*ActualRows) error) error {
	return d.write(func(ctx context.Context, c *sql.Conn) error { return fn(&ActualRows{ctx, c}) })
}

// Get is the stored row of an estimate.
func (a *ActualRows) Get(id string) (status string, data []byte, ok bool, err error) {
	var s string
	err = a.c.QueryRowContext(a.ctx, "SELECT status, data FROM actuals WHERE id = ?", id).Scan(&status, &s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, false, nil
	}
	return status, []byte(s), err == nil, err
}

// Put stores a row, replacing an earlier row of the same estimate; the row moves to the end of the order.
func (a *ActualRows) Put(id, status string, data []byte) error {
	_, err := a.c.ExecContext(a.ctx, "INSERT OR REPLACE INTO actuals(id, status, data) VALUES(?,?,?)", id, status, string(data))
	return err
}

// Set changes a stored row where it is, keeping its place in the order.
func (a *ActualRows) Set(id, status string, data []byte) error {
	_, err := a.c.ExecContext(a.ctx, "UPDATE actuals SET status = ?, data = ? WHERE id = ?", status, string(data), id)
	return err
}

// ---------- jobs ----------

// Job is one recorded run of a named long job.
type Job struct {
	Name    string
	Seconds float64
}

// AddJob stores one measured run.
func (d *DB) AddJob(name string, seconds, ts float64) error {
	_, err := d.sql.Exec("INSERT INTO jobs(name, seconds, ts) VALUES(?,?,?)", name, seconds, ts)
	return err
}

// Jobs are every recorded run, oldest first.
func (d *DB) Jobs() ([]Job, error) {
	rs, err := d.sql.Query("SELECT name, seconds FROM jobs ORDER BY seq")
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Job
	for rs.Next() {
		var j Job
		if err := rs.Scan(&j.Name, &j.Seconds); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rs.Err()
}

// ---------- the index of past requests ----------

// FileEntry is what the request index keeps about one transcript: the file as it was measured, and its requests.
type FileEntry struct {
	Path  string
	Size  int64
	MTime int64
	Rows  []byte // JSON
}

// FileIndex is every indexed transcript by path.
func (d *DB) FileIndex() (map[string]FileEntry, error) {
	rs, err := d.sql.Query("SELECT path, size, mtime, rows FROM files")
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string]FileEntry{}
	for rs.Next() {
		var e FileEntry
		var rows string
		if err := rs.Scan(&e.Path, &e.Size, &e.MTime, &rows); err != nil {
			return nil, err
		}
		e.Rows = []byte(rows)
		out[e.Path] = e
	}
	return out, rs.Err()
}

// PutFiles stores the entries (replacing earlier ones of the same path) and forgets the paths in drop.
func (d *DB) PutFiles(entries []FileEntry, drop []string) error {
	return d.write(func(ctx context.Context, c *sql.Conn) error {
		for _, e := range entries {
			if _, err := c.ExecContext(ctx, "INSERT OR REPLACE INTO files(path, size, mtime, rows) VALUES(?,?,?,?)",
				e.Path, e.Size, e.MTime, string(e.Rows)); err != nil {
				return err
			}
		}
		for _, p := range drop {
			if _, err := c.ExecContext(ctx, "DELETE FROM files WHERE path = ?", p); err != nil {
				return err
			}
		}
		return nil
	})
}
