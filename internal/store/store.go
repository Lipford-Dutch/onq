// Package store keeps the run history in SQLite, in onq.db in the data
// folder. It is the only package that imports database/sql.
package store

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the pure-Go driver, registered as "sqlite"
)

// FileName is the database inside the data folder.
const FileName = "onq.db"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// DB is the run history.
type DB struct {
	db     *sql.DB
	path   string
	events eventHub
}

// migration is one numbered SQL file: 0001_runs.sql is version 1.
type migration struct {
	version int
	name    string
	sql     string
}

// Open opens or creates dir/onq.db, brings its schema up to date, and marks
// failed every run left running by a process that is gone.
func Open(dir string) (*DB, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, FileName)
	// Create the file private; SQLite gives its -wal and -shm files the same mode.
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	// Immediate transactions take the write lock at BEGIN, so two processes
	// never deadlock upgrading a read lock; the busy timeout makes the
	// second one wait instead of failing.
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	dsn := "file:" + (&url.URL{Path: uriPath}).EscapedPath() + "?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	d := &DB{db: db, path: path}
	if err := d.useWAL(); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if err := d.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	if err := d.reap(time.Now()); err != nil {
		db.Close()
		return nil, err
	}
	return d, nil
}

// useWAL turns on write-ahead logging, which lasts in the file. SQLite
// answers "busy" without waiting while another process makes the same
// switch, so this retries for as long as the busy timeout.
func (d *DB) useWAL() error {
	var err error
	for wait := 0; wait < 10000; wait += 20 {
		var mode string
		if err = d.db.QueryRow(`PRAGMA journal_mode = WAL`).Scan(&mode); err == nil {
			return nil
		}
		if !strings.Contains(err.Error(), "SQLITE_BUSY") {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}

// Close closes the database.
func (d *DB) Close() error { return d.db.Close() }

// Path is the database file.
func (d *DB) Path() string { return d.path }

// migrations returns the embedded migrations in version order.
func migrations() ([]migration, error) {
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	var ms []migration
	for _, n := range names {
		base := filepath.Base(n)
		num, _, _ := strings.Cut(base, "_")
		v, err := strconv.Atoi(num)
		if err != nil {
			return nil, fmt.Errorf("migration %s: the name must start with its number", base)
		}
		b, err := migrationFiles.ReadFile(n)
		if err != nil {
			return nil, err
		}
		ms = append(ms, migration{v, base, string(b)})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].version < ms[j].version })
	for i, m := range ms {
		if m.version != i+1 {
			return nil, fmt.Errorf("migration %s: want version %d", m.name, i+1)
		}
	}
	return ms, nil
}

// SchemaVersion is the newest schema this binary knows.
func SchemaVersion() int {
	ms, _ := migrations()
	return len(ms)
}

// migrate applies the migrations the database lacks, in one transaction,
// and refuses a database newer than this binary.
func (d *DB) migrate() error {
	ms, err := migrations()
	if err != nil {
		return err
	}
	tx, err := d.db.Begin()
	if err != nil {
		return fmt.Errorf("%s: %v", d.path, err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("%s: %v", d.path, err)
	}
	var have int
	if err := tx.QueryRow(`SELECT coalesce(max(version), 0) FROM migrations`).Scan(&have); err != nil {
		return err
	}
	if have > len(ms) {
		return fmt.Errorf("%s has schema version %d, newer than this onq knows (%d); use a newer onq, or move the file aside to start a new history", d.path, have, len(ms))
	}
	for _, m := range ms[have:] {
		if _, err := tx.Exec(m.sql); err != nil {
			return fmt.Errorf("migration %s: %v", m.name, err)
		}
		if _, err := tx.Exec(`INSERT INTO migrations (version, name, applied) VALUES (?, ?, ?)`,
			m.version, m.name, formatTime(time.Now())); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// reap marks failed each run still running whose process is gone. The rule:
// every run records the process id of the onq that runs it, and a run whose
// process no longer exists on this machine cannot finish.
func (d *DB) reap(now time.Time) error {
	return d.failRunning(now,
		func(pid int) bool { return pid != os.Getpid() && !processAlive(pid) },
		func(pid int) string {
			return fmt.Sprintf("onq stopped before the run finished (process %d is gone)", pid)
		},
	)
}

// ReapOwn marks failed each run still running under this process's own id.
// serve calls it before it starts any run: such a run was left by an earlier
// onq that had the same id, which is every restart in a container, where
// onq is always process 1.
func (d *DB) ReapOwn() error {
	return d.failRunning(time.Now(),
		func(pid int) bool { return pid == os.Getpid() },
		func(int) string { return "onq stopped before the run finished (earlier instance)" },
	)
}

// failRunning marks failed each running or queued run whose process id gone accepts.
func (d *DB) failRunning(now time.Time, gone func(pid int) bool, reason func(pid int) string) error {
	rows, err := d.db.Query(`SELECT id, pid FROM runs WHERE status IN ('running', 'queued')`)
	if err != nil {
		return err
	}
	var dead []int64
	var pids []int
	for rows.Next() {
		var id int64
		var pid int
		if err := rows.Scan(&id, &pid); err != nil {
			rows.Close()
			return err
		}
		if gone(pid) {
			dead = append(dead, id)
			pids = append(pids, pid)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i, id := range dead {
		msg := reason(pids[i])
		if _, err := d.db.Exec(`UPDATE runs SET status = 'failed', finished = ?, error = ? WHERE id = ? AND status IN ('running', 'queued')`,
			formatTime(now), msg, id); err != nil {
			return err
		}
		if _, err := d.db.Exec(`UPDATE step_results SET status = 'failed', error = ? WHERE run_id = ? AND status = 'running'`,
			msg, id); err != nil {
			return err
		}
	}
	return nil
}

// ErrNotFound is returned for a run id that does not exist.
var ErrNotFound = errors.New("no such run")

// formatTime is how times are stored: RFC 3339 in UTC, to the nanosecond.
func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}
