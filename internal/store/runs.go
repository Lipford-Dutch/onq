package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
)

// Run is one stored run.
type Run struct {
	ID           int64
	Workflow     string
	WorkflowHash string // SHA-256 hex digest of the workflow YAML at run time; "" for older runs
	WorkflowYAML string // raw workflow YAML snapshot at run time (filled by Get only); "" for older runs
	Trigger      string // schedule, webhook, poll or manual
	Status       string
	Started      time.Time
	Finished     time.Time // zero while running
	Payload      any       // redacted
	Error        string
	RerunOf      int64     // the run this one re-ran; 0 if none
	FiredBy      string    // the account that fired it by hand; "" for triggers and the CLI
	CancelledBy  string    // who cancelled it: an account or token:<name>; filled by Get only
	Steps        []Attempt // every attempt, in order; filled by Get only
	StartsAt     string    // the step a rerun still waiting will start at (StartAt); filled by Get only
}

// Attempt is one stored attempt of one step (or a skipped step).
type Attempt struct {
	Name     string
	Kind     string
	Status   string
	Attempt  int
	Attempts int
	Stopped  bool
	Started  time.Time
	Duration time.Duration
	Input    any // redacted and truncated
	Output   any
	Error    string
}

// Meta is what the store needs about a run that the engine does not know.
type Meta struct {
	FromStep     string
	Prior        []engine.StepResult
	Trigger      string // schedule, webhook, poll or manual
	RerunOf      int64  // 0 unless this run re-runs another
	FiredBy      string // the account that fired it from the web UI; "" otherwise
	WorkflowHash string // SHA-256 hex digest of the workflow YAML at run time
	WorkflowYAML string // raw workflow YAML template at run time
}

// Recorder stores a run as the engine reports it. Every value passes
// through the redactor, then is truncated, before it is written.
type Recorder struct {
	db   *DB
	red  *secrets.Redactor
	meta Meta

	mu        sync.Mutex
	id        int64 // set by Reserve or ReserveQueued
	seq       int
	activeSeq int        // non-zero while a step attempt row is in 'running' state
	start     []startRow // given by StartAt, until the run is stored
	stored    int        // how many of them were stored with the run
	err       error
}

// startRow is a step stored with a waiting rerun, encoded.
type startRow struct {
	engine.StepResult
	input, output string
}

// Recorder returns a recorder for one run.
func (d *DB) Recorder(red *secrets.Redactor, meta Meta) *Recorder {
	return &Recorder{db: d, red: red, meta: meta}
}

// SetRedactor replaces the redactor used for subsequent step and run records.
func (r *Recorder) SetRedactor(red *secrets.Redactor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.red = red
}

// Err is the first error writing the run, if any.
func (r *Recorder) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// StartAt gives the steps that say where a rerun starts (engine.ResumeSteps),
// to be stored in one transaction with the run, when Reserve, ReserveQueued or
// RunStarted stores it; later it does nothing. If onq is killed before the
// rerun reached that step, they are what is left of its plan.
// The last is the step it starts at, running with attempt 0, and while that
// row stands the run shows no steps (stepsShown). The run's own steps then
// take the places of these, in the same order.
func (r *Recorder) StartAt(steps []engine.StepResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.id != 0 {
		return
	}
	r.start = nil
	for _, s := range steps {
		row := startRow{StepResult: s, input: "null", output: "null"}
		if s.Input != nil {
			row.input = r.encode(s.Input)
		}
		if s.Output != nil {
			row.output = r.encode(s.Output)
		}
		r.start = append(r.start, row)
	}
}

// stepsShown is true for the step_results row sr unless its run still waits
// to start at a stored step (StartAt).
const stepsShown = `NOT EXISTS (SELECT 1 FROM step_results w WHERE w.run_id = sr.run_id AND w.status = 'running' AND w.attempt = 0)`

// Reserve stores a run that has fired but not started yet, as running,
// and returns its id; RunStarted then fills in that row.
func (r *Recorder) Reserve(workflow string, payload any, fired time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, err := r.reserve(workflow, out.Running, fired, payload, r.meta.WorkflowHash, r.meta.WorkflowYAML)
	r.id = id
	return id, err
}

// ReserveQueued stores a run that is waiting in a queue, as queued,
// and returns its id; RunStarted later transitions it to running.
func (r *Recorder) ReserveQueued(workflow string, payload any, fired time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, err := r.reserve(workflow, out.Queued, fired, payload, r.meta.WorkflowHash, r.meta.WorkflowYAML)
	r.id = id
	if err == nil {
		_, _ = r.db.AppendEvent("run.queued", workflow, id, map[string]any{
			"trigger":  r.meta.Trigger,
			"fired_by": r.meta.FiredBy,
		}, r.red)
	}
	return id, err
}

// Skipped stores a firing that did not run, as a skipped run with the reason.
func (r *Recorder) Skipped(workflow string, payload any, fired time.Time, reason string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.insert(workflow, out.Skipped, fired, fired, payload, reason)
}

// Abandon marks a reserved run that never started as failed, with the reason.
func (r *Recorder) Abandon(at time.Time, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err := r.db.db.Exec(`UPDATE runs SET status = 'failed', finished = ?, error = ? WHERE id = ?`,
		formatTime(at), r.text(reason), r.id)
	if err == nil && r.id != 0 {
		var wf string
		_ = r.db.db.QueryRow(`SELECT workflow FROM runs WHERE id = ?`, r.id).Scan(&wf)
		_, _ = r.db.AppendEvent("run.finished", wf, r.id, map[string]any{
			"status":   out.Failed,
			"error":    r.text(reason),
			"trigger":  r.meta.Trigger,
			"fired_by": r.meta.FiredBy,
		}, r.red)
	}
	return err
}

// Cancel marks a reserved or queued run that never started as cancelled by who.
func (r *Recorder) Cancel(at time.Time, by string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	reason := engine.Cancelled{By: by}.Error()
	_, err := r.db.db.Exec(`UPDATE runs SET status = 'cancelled', finished = ?, error = ?, cancelled_by = ? WHERE id = ?`,
		formatTime(at), r.text(reason), nullText(by), r.id)
	if err == nil && r.id != 0 {
		var wf string
		_ = r.db.db.QueryRow(`SELECT workflow FROM runs WHERE id = ?`, r.id).Scan(&wf)
		_, _ = r.db.AppendEvent("run.finished", wf, r.id, map[string]any{
			"status":       out.Cancelled,
			"error":        r.text(reason),
			"cancelled_by": nullText(by),
			"trigger":      r.meta.Trigger,
			"fired_by":     r.meta.FiredBy,
		}, r.red)
	}
	return err
}

// nullText is s, or SQL null for "".
func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// snapshotYAML redacts and bounds a workflow YAML snapshot so no secret
// value can ever leak into run history.
func (r *Recorder) snapshotYAML(raw string) string {
	if raw == "" {
		return ""
	}
	return cut(r.red.String(raw), MaxValue)
}

// reserve adds one run row that has not finished, with the steps of StartAt.
func (r *Recorder) reserve(workflow, status string, fired time.Time, payload any, hash, yaml string) (int64, error) {
	tx, err := r.db.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("history: %v", err)
	}
	defer tx.Rollback()
	id, err := r.insertRun(tx, workflow, status, fired, time.Time{}, payload, "", hash, yaml)
	if err != nil {
		return 0, err
	}
	for i, s := range r.start {
		if err := r.putStep(tx, "INSERT", id, i+1, s.StepResult, s.input, s.output); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("history: %v", err)
	}
	r.stored, r.start = len(r.start), nil
	return id, nil
}

// execer is a database or a transaction in it.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// putStep stores one row of step_results.
func (r *Recorder) putStep(db execer, insert string, id int64, seq int, s engine.StepResult, input, output string) error {
	_, err := db.Exec(insert+` INTO step_results
		(run_id, seq, step, kind, status, attempt, attempts, stopped, started, duration_ns, input, output, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, seq, s.Name, s.Kind, s.Status, s.Attempt, s.Attempts, s.Stopped,
		formatTime(s.Started), int64(s.Duration), input, output, r.text(s.Error))
	if err != nil {
		return fmt.Errorf("history: %v", err)
	}
	return nil
}

// nextStep stores the run's next step, in the place of the one StartAt gave
// for it if there is one. Any other row is never replaced.
func (r *Recorder) nextStep(id int64, s engine.StepResult, input, output string) error {
	r.seq++
	insert := "INSERT"
	if r.seq <= r.stored {
		insert = "INSERT OR REPLACE"
	}
	return r.putStep(r.db.db, insert, id, r.seq, s, input, output)
}

// insert adds one run row; a zero finished leaves it null.
func (r *Recorder) insert(workflow, status string, started, finished time.Time, payload any, reason string) (int64, error) {
	return r.insertRun(r.db.db, workflow, status, started, finished, payload, reason, r.meta.WorkflowHash, r.meta.WorkflowYAML)
}

func (r *Recorder) insertRun(db execer, workflow, status string, started, finished time.Time, payload any, reason, hash, yaml string) (int64, error) {
	var end any
	if !finished.IsZero() {
		end = formatTime(finished)
	}
	var rerun any
	if r.meta.RerunOf != 0 {
		rerun = r.meta.RerunOf
	}
	res, err := db.Exec(`INSERT INTO runs (workflow, trigger, status, started, finished, payload, error, rerun_of, pid, pid_start, fired_by, workflow_hash, workflow_yaml)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		workflow, r.meta.Trigger, status, formatTime(started), end, r.encode(payload), r.text(reason), rerun, os.Getpid(), ownStart(), r.meta.FiredBy,
		hash, r.snapshotYAML(yaml))
	if err != nil {
		return 0, fmt.Errorf("history: %v", err)
	}
	return res.LastInsertId()
}

// RunStarted inserts the run, or fills in the one Reserve stored, and sets
// the result's ID.
func (r *Recorder) RunStarted(res *engine.Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	wfHash := r.meta.WorkflowHash
	if wfHash == "" {
		wfHash = res.WorkflowHash
	}
	wfYAML := r.meta.WorkflowYAML
	if wfYAML == "" {
		wfYAML = res.WorkflowYAML
	}
	if r.id != 0 {
		res.ID = r.id
		if r.stored > 0 {
			// The run's time moves to now, and no step may be before it.
			if _, err := r.db.db.Exec(`UPDATE step_results SET started = ? WHERE run_id = ?`, formatTime(res.Started), r.id); err != nil {
				r.err = fmt.Errorf("history: %v", err)
				return
			}
		}
		if wfHash != "" || wfYAML != "" {
			if _, err := r.db.db.Exec(`UPDATE runs SET status = ?, started = ?, workflow_hash = CASE WHEN workflow_hash = '' THEN ? ELSE workflow_hash END, workflow_yaml = CASE WHEN workflow_yaml = '' THEN ? ELSE workflow_yaml END WHERE id = ?`,
				out.Running, formatTime(res.Started), wfHash, r.snapshotYAML(wfYAML), r.id); err != nil {
				r.err = fmt.Errorf("history: %v", err)
				return
			}
		} else {
			if _, err := r.db.db.Exec(`UPDATE runs SET status = ?, started = ? WHERE id = ?`, out.Running, formatTime(res.Started), r.id); err != nil {
				r.err = fmt.Errorf("history: %v", err)
				return
			}
		}
	} else {
		id, err := r.reserve(res.Workflow, out.Running, res.Started, res.Payload, wfHash, wfYAML)
		if err != nil {
			r.err = err
			return
		}
		res.ID = id
	}
	_, _ = r.db.AppendEvent("run.started", res.Workflow, res.ID, map[string]any{
		"trigger":  r.meta.Trigger,
		"fired_by": r.meta.FiredBy,
	}, r.red)
}

// StepStarted records that a step attempt has begun, so live views can
// show the active step as running.
func (r *Recorder) StepStarted(res *engine.Result, s engine.StepResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil || res.ID == 0 {
		return
	}
	input, output := "null", "null"
	if s.Input != nil {
		input = r.encode(s.Input)
	}
	if s.Output != nil {
		output = r.encode(s.Output)
	}
	row := engine.StepResult{Name: s.Name, Kind: s.Kind, Status: out.Running, Attempt: s.Attempt, Attempts: s.Attempts, Started: s.Started}
	if err := r.nextStep(res.ID, row, input, output); err != nil {
		r.err = err
		return
	}
	r.activeSeq = r.seq
}

// StepFinished stores one attempt (updating the running row if StepStarted was called).
func (r *Recorder) StepFinished(res *engine.Result, s engine.StepResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil || res.ID == 0 {
		return
	}
	input, output := "null", "null"
	if s.Input != nil {
		input = r.encode(s.Input)
	}
	if s.Output != nil {
		output = r.encode(s.Output)
	}
	if r.activeSeq > 0 {
		seq := r.activeSeq
		r.activeSeq = 0
		_, err := r.db.db.Exec(`UPDATE step_results
			SET status = ?, stopped = ?, duration_ns = ?, input = ?, output = ?, error = ?
			WHERE run_id = ? AND seq = ?`,
			s.Status, s.Stopped, int64(s.Duration), input, output, r.text(s.Error), res.ID, seq)
		if err != nil {
			r.err = fmt.Errorf("history: %v", err)
		}
		return
	}
	r.err = r.nextStep(res.ID, s, input, output)
}

// RunFinished stores the run's status and end.
func (r *Recorder) RunFinished(res *engine.Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil || res.ID == 0 {
		return
	}
	var by any
	if res.Status == out.Cancelled {
		by = nullText(res.CancelledBy)
	}
	_, err := r.db.db.Exec(`UPDATE runs SET status = ?, finished = ?, error = ?, cancelled_by = ? WHERE id = ?`,
		res.Status, formatTime(res.Finished), r.text(res.Error), by, res.ID)
	if err != nil {
		r.err = fmt.Errorf("history: %v", err)
		return
	}
	data := map[string]any{
		"status":      res.Status,
		"error":       r.text(res.Error),
		"duration_ms": res.Finished.Sub(res.Started).Milliseconds(),
		"trigger":     r.meta.Trigger,
		"fired_by":    r.meta.FiredBy,
	}
	if res.Status == out.Cancelled {
		data["cancelled_by"] = nullText(res.CancelledBy)
	}
	_, _ = r.db.AppendEvent("run.finished", res.Workflow, res.ID, data, r.red)
}

// encode redacts v, truncates it and returns it as JSON.
func (r *Recorder) encode(v any) string {
	v = shrink(r.red.Value(v))
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(r.red.String(fmt.Sprint(v)))
	}
	if len(b) > MaxValue {
		b, _ = json.Marshal(cut(string(b), MaxValue))
	}
	return string(b)
}

// text redacts and truncates one string.
func (r *Recorder) text(s string) string { return cut(r.red.String(s), MaxText) }

// Sizes past which history keeps only the start of a value (after
// redaction), with a note of the original size: each text in a step's
// input, output or a payload, and the whole value as JSON.
const (
	MaxText  = 64 << 10
	MaxValue = 1 << 20
)

// shrink cuts every long text in a tree of maps and lists.
func shrink(v any) any {
	switch t := v.(type) {
	case string:
		return cut(t, MaxText)
	case map[string]any:
		for k, e := range t {
			t[k] = shrink(e)
		}
	case []any:
		for i, e := range t {
			t[i] = shrink(e)
		}
	}
	return v
}

// cut keeps the first max bytes of s, on a character boundary, and notes
// the original size.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := max
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n] + fmt.Sprintf("\n[cut at %s of %s]", size(int64(max)), size(int64(len(s))))
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// size prints a byte count short: 812 B, 64 KiB, 1.5 MiB.
func size(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/(1<<10)), ".0") + " KiB"
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/(1<<20)), ".0") + " MiB"
}

// Filter picks runs for List. Zero fields do not filter.
type Filter struct {
	Workflow    string
	Status      string
	FiredBy     string
	Query       string    // matches workflow, error, payload, or step name/kind/error
	From        time.Time // inclusive lower bound on started
	To          time.Time // upper bound on started (inclusive unless ToExclusive)
	ToExclusive bool      // true when To was parsed from a YYYY-MM-DD date (next midnight UTC)
	Before      int64     // only runs with a smaller id: the next page
	After       int64     // only runs with a larger id
	Limit       int       // at most this many; 0 means 100
	Workflows   []string  // only runs of these workflows, when not nil: a token's allow-list
}

// ParseFrom parses a from date/timestamp filter (YYYY-MM-DD or RFC3339).
func ParseFrom(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	if len(s) == len("2006-01-02") {
		if t, err := time.Parse("2006-01-02", s); err == nil {
			return t.UTC(), nil
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid from date %q; use YYYY-MM-DD or RFC3339 (e.g. 2026-12-01 or 2026-12-01T15:04:05Z)", raw)
}

// ParseTo parses a to date/timestamp filter (YYYY-MM-DD or RFC3339).
// When given as a YYYY-MM-DD date, it returns the following midnight UTC with
// exclusive=true so the entire day is included.
func ParseTo(raw string) (t time.Time, exclusive bool, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, nil
	}
	if len(s) == len("2006-01-02") {
		if d, err := time.Parse("2006-01-02", s); err == nil {
			return d.UTC().AddDate(0, 0, 1), true, nil
		}
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts.UTC(), false, nil
	}
	return time.Time{}, false, fmt.Errorf("invalid to date %q; use YYYY-MM-DD or RFC3339 (e.g. 2026-12-01 or 2026-12-01T15:04:05Z)", raw)
}

// escapeLike escapes SQLite LIKE wildcards (%, _, \) and wraps s for substring matching.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return "%" + s + "%"
}

// startedNormSQL normalizes RFC3339Nano UTC timestamps stored in runs.started
// to fixed-width 9-digit nanosecond precision so sub-second comparisons are exact.
const startedNormSQL = `substr(started, 1, 19) || '.' || substr(CASE WHEN substr(started, 20, 1) = '.' THEN rtrim(substr(started, 21), 'Z') ELSE '' END || '000000000', 1, 9) || 'Z'`

// Runs lists runs newest first, of one workflow or ("") of all, at most limit.
func (d *DB) Runs(workflow string, limit int) ([]Run, error) {
	return d.List(Filter{Workflow: workflow, Limit: limit})
}

// List lists the runs f picks, newest first.
func (d *DB) List(f Filter) ([]Run, error) {
	if f.Status == "" || f.Status == out.Running || f.Status == out.Queued || f.Status == out.Failed {
		if err := d.reap(time.Now()); err != nil {
			return nil, err
		}
	}
	q := `SELECT id, workflow, trigger, status, started, finished, payload, error, rerun_of, fired_by, workflow_hash FROM runs WHERE 1 = 1`
	var args []any
	if f.Workflow != "" {
		q += ` AND workflow = ?`
		args = append(args, f.Workflow)
	}
	if f.Workflows != nil {
		q += ` AND workflow IN (` + placeholders(len(f.Workflows)) + `)`
		for _, w := range f.Workflows {
			args = append(args, w)
		}
	}
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	if f.FiredBy != "" {
		q += ` AND fired_by = ?`
		args = append(args, f.FiredBy)
	}
	if query := strings.TrimSpace(f.Query); query != "" {
		pat := escapeLike(query)
		q += ` AND (workflow LIKE ? ESCAPE '\' OR error LIKE ? ESCAPE '\' OR payload LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM step_results sr WHERE sr.run_id = runs.id AND (sr.step LIKE ? ESCAPE '\' OR sr.kind LIKE ? ESCAPE '\' OR sr.error LIKE ? ESCAPE '\') AND ` + stepsShown + `))`
		args = append(args, pat, pat, pat, pat, pat, pat)
	}
	if !f.From.IsZero() {
		fromUTC := f.From.UTC()
		q += ` AND started >= ?`
		args = append(args, fromUTC.Format("2006-01-02T15:04:05"))
		if fromUTC.Nanosecond() > 0 {
			q += ` AND (` + startedNormSQL + `) >= ?`
			args = append(args, fromUTC.Format("2006-01-02T15:04:05.000000000Z"))
		}
	}
	if !f.To.IsZero() {
		toUTC := f.To.UTC()
		if f.ToExclusive {
			if toUTC.Nanosecond() == 0 {
				q += ` AND started < ?`
				args = append(args, toUTC.Format("2006-01-02T15:04:05"))
			} else {
				q += ` AND started < ? AND (` + startedNormSQL + `) < ?`
				args = append(args, toUTC.Truncate(time.Second).Add(time.Second).Format("2006-01-02T15:04:05"), toUTC.Format("2006-01-02T15:04:05.000000000Z"))
			}
		} else {
			q += ` AND started < ? AND (` + startedNormSQL + `) <= ?`
			args = append(args, toUTC.Truncate(time.Second).Add(time.Second).Format("2006-01-02T15:04:05"), toUTC.Format("2006-01-02T15:04:05.000000000Z"))
		}
	}
	if f.Before > 0 {
		q += ` AND id < ?`
		args = append(args, f.Before)
	}
	if f.After > 0 {
		q += ` AND id > ?`
		args = append(args, f.After)
	}
	if f.Limit <= 0 {
		f.Limit = 100
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, f.Limit)
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []Run{}
	for rows.Next() {
		r, err := scanRun(rows, false)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// placeholders is n question marks for an IN list; with n 0 the list
// matches nothing.
func placeholders(n int) string {
	if n == 0 {
		return "NULL"
	}
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// Get returns one run with every attempt of its steps, or ErrNotFound.
func (d *DB) Get(id int64) (*Run, error) {
	row := d.db.QueryRow(`SELECT id, workflow, trigger, status, started, finished, payload, error, rerun_of, fired_by, workflow_hash, workflow_yaml, cancelled_by FROM runs WHERE id = ?`, id)
	r, err := scanRun(row, true)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if r.Status == out.Running || r.Status == out.Queued {
		if err := d.reap(time.Now()); err != nil {
			return nil, err
		}
		row = d.db.QueryRow(`SELECT id, workflow, trigger, status, started, finished, payload, error, rerun_of, fired_by, workflow_hash, workflow_yaml, cancelled_by FROM runs WHERE id = ?`, id)
		if r, err = scanRun(row, true); err != nil {
			return nil, err
		}
	}
	rows, err := d.db.Query(`SELECT step, kind, status, attempt, attempts, stopped, started, duration_ns, input, output, error
		FROM step_results WHERE run_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	r.Steps = []Attempt{}
	for rows.Next() {
		var a Attempt
		var started, input, output string
		var dur int64
		if err := rows.Scan(&a.Name, &a.Kind, &a.Status, &a.Attempt, &a.Attempts, &a.Stopped, &started, &dur, &input, &output, &a.Error); err != nil {
			return nil, err
		}
		if a.Status == out.Running && a.Attempt == 0 {
			r.StartsAt = a.Name
		}
		a.Started, a.Duration = parseTime(started), time.Duration(dur)
		a.Input, a.Output = decode(input), decode(output)
		r.Steps = append(r.Steps, a)
	}
	if r.StartsAt != "" {
		r.Steps = []Attempt{} // as stepsShown says
	}
	return &r, rows.Err()
}

// StepStatus is how one step of a run ended: its last attempt.
type StepStatus struct {
	Name, Kind, Status string
}

// Chain returns the steps a run reached, in order, each with the status of
// its last attempt. It reads no input or output, so a list of runs can show
// every run's steps without loading megabytes it does not show.
func (d *DB) Chain(id int64) ([]StepStatus, error) {
	rows, err := d.db.Query(`SELECT step, kind, status, attempt FROM step_results sr WHERE run_id = ? AND `+stepsShown+` ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chain []StepStatus
	for rows.Next() {
		var st StepStatus
		var attempt int
		if err := rows.Scan(&st.Name, &st.Kind, &st.Status, &attempt); err != nil {
			return nil, err
		}
		if n := len(chain); n > 0 && chain[n-1].Name == st.Name && attempt > 1 {
			chain[n-1] = st
		} else {
			chain = append(chain, st)
		}
	}
	return chain, rows.Err()
}

type scanner interface{ Scan(...any) error }

func scanRun(s scanner, withYAML bool) (Run, error) {
	var r Run
	var started, payload string
	var finished sql.NullString
	var rerun sql.NullInt64
	var by sql.NullString
	fields := []any{&r.ID, &r.Workflow, &r.Trigger, &r.Status, &started, &finished, &payload, &r.Error, &rerun, &r.FiredBy, &r.WorkflowHash}
	if withYAML {
		fields = append(fields, &r.WorkflowYAML, &by)
	}
	if err := s.Scan(fields...); err != nil {
		return r, err
	}
	r.Started, r.RerunOf, r.Payload, r.CancelledBy = parseTime(started), rerun.Int64, decode(payload), by.String
	if finished.Valid {
		r.Finished = parseTime(finished.String)
	}
	return r, nil
}

// decode reads stored JSON the way a payload file is read, so a rerun
// sees the same types.
func decode(s string) any {
	v, err := steps.DecodeJSON(strings.NewReader(s))
	if err != nil {
		return s
	}
	return v
}
