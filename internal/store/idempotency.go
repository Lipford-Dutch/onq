package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// IdempotencyTTL is how long stored idempotency responses are retained.
const IdempotencyTTL = 24 * time.Hour

// IdempotencyRecord is one cached idempotent API/MCP response.
type IdempotencyRecord struct {
	Scope       string
	Key         string
	Fingerprint string
	Status      int
	Response    string
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// Fingerprint computes a canonical SHA-256 hex digest over scope and a JSON-serializable value.
// Go's encoding/json sorts map keys deterministically, producing canonical JSON.
func Fingerprint(scope string, v any) string {
	b, _ := json.Marshal(v)
	h := sha256.New()
	h.Write([]byte(scope))
	h.Write([]byte{0})
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// GetIdempotency looks up a non-expired idempotency record by scope and key.
// Returns (nil, nil) if absent or expired.
func (d *DB) GetIdempotency(scope, key string, now time.Time) (*IdempotencyRecord, error) {
	var rec IdempotencyRecord
	var createdAt, expiresAt string
	err := d.db.QueryRow(
		`SELECT scope, key, fingerprint, status, response, created_at, expires_at
		 FROM idempotency_keys WHERE scope = ? AND key = ?`,
		scope, key,
	).Scan(&rec.Scope, &rec.Key, &rec.Fingerprint, &rec.Status, &rec.Response, &createdAt, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.CreatedAt = parseTime(createdAt)
	rec.ExpiresAt = parseTime(expiresAt)
	if !now.Before(rec.ExpiresAt) {
		_, _ = d.db.Exec(`DELETE FROM idempotency_keys WHERE scope = ? AND key = ?`, scope, key)
		return nil, nil
	}
	return &rec, nil
}

// PutIdempotency stores an idempotency record and prunes expired keys.
func (d *DB) PutIdempotency(rec IdempotencyRecord) error {
	now := rec.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	exp := rec.ExpiresAt
	if exp.IsZero() {
		exp = now.Add(IdempotencyTTL)
	}
	_, _ = d.db.Exec(`DELETE FROM idempotency_keys WHERE expires_at <= ?`, formatTime(now))
	_, err := d.db.Exec(
		`INSERT OR REPLACE INTO idempotency_keys (scope, key, fingerprint, status, response, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		rec.Scope, rec.Key, rec.Fingerprint, rec.Status, rec.Response, formatTime(now), formatTime(exp),
	)
	return err
}

// IdempotencyPending is the Status of a key whose request is still being
// answered: its run may be going, and Response holds {"run_id": N} once
// the run is fired, or "" before.
const IdempotencyPending = 0

// IdempotencyStartTTL is how long a key reserved by a request that has not
// fired its run yet is kept: a request that dies before firing leaves the
// key free again this soon. Once the run is fired, the key lasts
// IdempotencyTTL.
const IdempotencyStartTTL = 30 * time.Second

// Errors of ClaimIdempotency, in words a caller can show.
var (
	ErrIdempotencyConflict   = errors.New("the idempotency key was already used with a different request")
	ErrIdempotencyInProgress = errors.New("a request with this idempotency key is still starting its run; try again in a moment")
)

// idempotencyStartWait is how long a second request with a key waits for
// the first to fire its run.
const idempotencyStartWait = 5 * time.Second

// IdempotencyClaim is a key one request holds while it fires its run. The
// REST API and the MCP server both use it, so one key starts one run.
type IdempotencyClaim struct {
	d              *DB
	scope, key, fp string
	now            func() time.Time
	fired          bool
}

// ClaimIdempotency reserves scope and key for one request before it fires
// its run; the table's primary key makes the claim atomic. It returns a
// claim when the key is now this request's. Otherwise it returns the
// record that holds it: a finished request's answer, or a pending one
// whose run is fired (PendingRunID), which the caller answers with,
// waiting for a pending request to fire for a few seconds first. It
// returns ErrIdempotencyConflict for a key used with another fingerprint,
// and ErrIdempotencyInProgress when the run is not fired in time.
func (d *DB) ClaimIdempotency(ctx context.Context, scope, key, fp string, now func() time.Time) (*IdempotencyClaim, *IdempotencyRecord, error) {
	if now == nil {
		now = time.Now
	}
	deadline := time.Now().Add(idempotencyStartWait)
	for {
		rec, err := d.reserveIdempotency(scope, key, fp, now().UTC())
		switch {
		case err != nil:
			return nil, nil, err
		case rec == nil:
			return &IdempotencyClaim{d: d, scope: scope, key: key, fp: fp, now: now}, nil, nil
		case rec.Fingerprint != fp:
			return nil, nil, ErrIdempotencyConflict
		case rec.Status != IdempotencyPending || rec.PendingRunID() > 0:
			return nil, rec, nil
		case time.Now().After(deadline):
			return nil, nil, ErrIdempotencyInProgress
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// reserveIdempotency inserts a pending row for scope and key, or returns
// the row that holds them.
func (d *DB) reserveIdempotency(scope, key, fp string, now time.Time) (*IdempotencyRecord, error) {
	for {
		_, _ = d.db.Exec(`DELETE FROM idempotency_keys WHERE expires_at <= ?`, formatTime(now))
		res, err := d.db.Exec(
			`INSERT INTO idempotency_keys (scope, key, fingerprint, status, response, created_at, expires_at)
			 VALUES (?, ?, ?, ?, '', ?, ?) ON CONFLICT (scope, key) DO NOTHING`,
			scope, key, fp, IdempotencyPending, formatTime(now), formatTime(now.Add(IdempotencyStartTTL)),
		)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if n == 1 {
			return nil, nil
		}
		rec, err := d.GetIdempotency(scope, key, now)
		if err != nil || rec != nil {
			return rec, err
		}
		// It expired between the insert and the read: try again.
	}
}

// Started records the run the claim's request fired, so a second request
// with the key answers with that run, and keeps the key IdempotencyTTL.
func (c *IdempotencyClaim) Started(runID int64) {
	if c == nil {
		return
	}
	c.fired = true
	b, _ := json.Marshal(map[string]int64{"run_id": runID})
	_, _ = c.d.db.Exec(`UPDATE idempotency_keys SET response = ?, expires_at = ? WHERE scope = ? AND key = ? AND status = ?`,
		string(b), formatTime(c.now().UTC().Add(IdempotencyTTL)), c.scope, c.key, IdempotencyPending)
}

// Finish stores the request's answer, for a retry with the key to replay.
func (c *IdempotencyClaim) Finish(status int, response []byte) {
	if c == nil {
		return
	}
	_ = c.d.PutIdempotency(IdempotencyRecord{
		Scope: c.scope, Key: c.key, Fingerprint: c.fp,
		Status: status, Response: string(response), CreatedAt: c.now().UTC(),
	})
}

// Release frees the key when the request fired no run, so a retry may.
// After Started it does nothing.
func (c *IdempotencyClaim) Release() {
	if c == nil || c.fired {
		return
	}
	_, _ = c.d.db.Exec(`DELETE FROM idempotency_keys WHERE scope = ? AND key = ? AND status = ?`, c.scope, c.key, IdempotencyPending)
}

// DropUnstartedIdempotency removes keys whose request never fired its run:
// serve calls it at start, when no request of its own can hold one.
func (d *DB) DropUnstartedIdempotency() error {
	_, err := d.db.Exec(`DELETE FROM idempotency_keys WHERE status = ? AND response = ''`, IdempotencyPending)
	return err
}

// PendingRunID is the run a pending record's request fired, or 0 if none yet.
func (rec *IdempotencyRecord) PendingRunID() int64 {
	var v struct {
		RunID int64 `json:"run_id"`
	}
	if rec == nil || rec.Status != IdempotencyPending || json.Unmarshal([]byte(rec.Response), &v) != nil {
		return 0
	}
	return v.RunID
}

// WebhookDedupeTTL is how long webhook deduplication keys are retained.
const WebhookDedupeTTL = 24 * time.Hour

// WebhookDedupeRecord maps a workflow's deduplication key to its original run.
type WebhookDedupeRecord struct {
	Workflow  string
	Key       string
	RunID     int64
	Status    string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// GetWebhookDedupe looks up a non-expired webhook deduplication record.
// Returns (nil, nil) if absent or expired.
func (d *DB) GetWebhookDedupe(workflow, key string, now time.Time) (*WebhookDedupeRecord, error) {
	var rec WebhookDedupeRecord
	var createdAt, expiresAt string
	err := d.db.QueryRow(
		`SELECT workflow, dedupe_key, run_id, status, created_at, expires_at
		 FROM webhook_dedupe WHERE workflow = ? AND dedupe_key = ?`,
		workflow, key,
	).Scan(&rec.Workflow, &rec.Key, &rec.RunID, &rec.Status, &createdAt, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.CreatedAt = parseTime(createdAt)
	rec.ExpiresAt = parseTime(expiresAt)
	if !now.Before(rec.ExpiresAt) {
		_, _ = d.db.Exec(`DELETE FROM webhook_dedupe WHERE workflow = ? AND dedupe_key = ?`, workflow, key)
		return nil, nil
	}
	return &rec, nil
}

// PutWebhookDedupe stores a webhook deduplication record and prunes expired keys.
func (d *DB) PutWebhookDedupe(rec WebhookDedupeRecord) error {
	now := rec.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	exp := rec.ExpiresAt
	if exp.IsZero() {
		exp = now.Add(WebhookDedupeTTL)
	}
	_, _ = d.db.Exec(`DELETE FROM webhook_dedupe WHERE expires_at <= ?`, formatTime(now))
	_, err := d.db.Exec(
		`INSERT OR REPLACE INTO webhook_dedupe (workflow, dedupe_key, run_id, status, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		rec.Workflow, rec.Key, rec.RunID, rec.Status, formatTime(now), formatTime(exp),
	)
	return err
}
