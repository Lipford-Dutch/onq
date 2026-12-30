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
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"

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
// every run records the id and the start time of the onq process that runs
// it, and a run whose process no longer exists on this machine cannot finish.
func (d *DB) reap(now time.Time) error {
	return d.failRunning(now,
		func(pid int, start string) bool { return pid != os.Getpid() && processGone(pid, start) },
		func(pid int) string { return fmt.Sprintf("process %d is gone", pid) },
	)
}

// processGone reports whether the process that had this id and start time
// has ended. The id may be another program's by now, which the start time
// tells. The id alone decides when either start time is unknown (a run stored
// by an older onq, or a system that does not say) or when the run belongs to
// another pid namespace of this boot: its container may still be going, and
// here its id means another process.
func processGone(pid int, start string) bool {
	if !processAlive(pid) {
		return true
	}
	if start == "" || ownStart() == "" {
		return false
	}
	boot, ns := startScope(start)
	ownBoot, ownNS := startScope(ownStart())
	if boot != ownBoot {
		return true
	}
	if ns != ownNS {
		return false
	}
	now := processStart(pid)
	return now != "" && now != start
}

// startScope gives the boot and the pid namespace a start time from
// processStart counts in; both are "" on systems whose start times have none.
func startScope(start string) (boot, ns string) {
	if p := strings.Split(start, "/"); len(p) == 3 {
		return p[0], p[1]
	}
	return "", ""
}

// ownStart is this process's start time, stored with each run it owns.
var ownStart = sync.OnceValue(func() string { return processStart(os.Getpid()) })

// ReapOwn marks failed each run still running under this process's own id.
// serve calls it before it starts any run: such a run was left by an earlier
// onq that had the same id, which is every restart in a container, where
// onq is always process 1.
func (d *DB) ReapOwn() error {
	return d.failRunning(time.Now(),
		func(pid int, _ string) bool { return pid == os.Getpid() },
		func(int) string { return "earlier instance" },
	)
}

// failRunning marks failed each running or queued run whose process gone
// accepts. The error says how far the run got, with detail in parentheses.
func (d *DB) failRunning(now time.Time, gone func(pid int, start string) bool, detail func(pid int) string) error {
	rows, err := d.db.Query(`SELECT id, status, pid, pid_start FROM runs WHERE status IN ('running', 'queued')`)
	if err != nil {
		return err
	}
	type deadRun struct {
		id          int64
		msg, detail string
	}
	var dead []deadRun
	for rows.Next() {
		var id int64
		var status, start string
		var pid int
		if err := rows.Scan(&id, &status, &pid, &start); err != nil {
			rows.Close()
			return err
		}
		if gone(pid, start) {
			got := "finished"
			if status == out.Queued {
				got = "started"
			}
			why := detail(pid)
			dead = append(dead, deadRun{id, fmt.Sprintf("onq stopped before the run %s (%s)", got, why), why})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range dead {
		// The steps first: a run still running is looked at again next time.
		// A step with attempt 0 is where a waiting rerun was going to start.
		if _, err := d.db.Exec(`UPDATE step_results SET status = 'failed', error = CASE WHEN attempt = 0 THEN ? ELSE ? END WHERE run_id = ? AND status = 'running'`,
			"onq stopped before this step started ("+r.detail+")", r.msg, r.id); err != nil {
			return err
		}
		if _, err := d.db.Exec(`UPDATE runs SET status = 'failed', finished = ?, error = ? WHERE id = ? AND status IN ('running', 'queued')`,
			formatTime(now), r.msg, r.id); err != nil {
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
