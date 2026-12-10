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
