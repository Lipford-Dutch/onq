package store

import (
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

// ReserveIdempotency claims scope and key for one request before it fires
// its run. It returns (nil, nil) when the key is now this request's, or the
// record that holds it: pending, while another request with the key is
// being answered, or done. The table's primary key makes the claim atomic.
func (d *DB) ReserveIdempotency(scope, key, fingerprint string, now time.Time) (*IdempotencyRecord, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, _ = d.db.Exec(`DELETE FROM idempotency_keys WHERE expires_at <= ?`, formatTime(now))
	res, err := d.db.Exec(
		`INSERT INTO idempotency_keys (scope, key, fingerprint, status, response, created_at, expires_at)
		 VALUES (?, ?, ?, ?, '', ?, ?) ON CONFLICT (scope, key) DO NOTHING`,
		scope, key, fingerprint, IdempotencyPending, formatTime(now), formatTime(now.Add(IdempotencyTTL)),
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
	if err != nil {
		return nil, err
	}
	if rec == nil {
		// It expired between the insert and the read: try once more.
		return d.ReserveIdempotency(scope, key, fingerprint, now)
	}
	return rec, nil
}

// PendingIdempotency records the run a pending key's request fired, so a
// second request with the key answers with the same run.
func (d *DB) PendingIdempotency(scope, key string, runID int64) error {
	b, _ := json.Marshal(map[string]int64{"run_id": runID})
	_, err := d.db.Exec(`UPDATE idempotency_keys SET response = ? WHERE scope = ? AND key = ? AND status = ?`,
		string(b), scope, key, IdempotencyPending)
	return err
}

// ReleaseIdempotency gives up a pending key whose request fired no run, so
// a retry with it may try again.
func (d *DB) ReleaseIdempotency(scope, key string) error {
	_, err := d.db.Exec(`DELETE FROM idempotency_keys WHERE scope = ? AND key = ? AND status = ?`, scope, key, IdempotencyPending)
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
