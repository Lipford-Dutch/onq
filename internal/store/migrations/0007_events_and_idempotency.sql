-- Append-only monotonic event log for pull/SSE consumers (GET /api/v1/events)
-- and 24-hour idempotency keys for POST /api/v1/workflows/{slug}/run and rerun.

CREATE TABLE events (
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	type       TEXT    NOT NULL,
	workflow   TEXT    NOT NULL DEFAULT '',
	run_id     INTEGER NOT NULL DEFAULT 0,
	created_at TEXT    NOT NULL,
	data       TEXT    NOT NULL DEFAULT '{}'
);

CREATE INDEX events_created_at_idx ON events (created_at);
CREATE INDEX events_workflow_seq_idx ON events (workflow, seq);

CREATE TABLE idempotency_keys (
	scope       TEXT    NOT NULL,
	key         TEXT    NOT NULL,
	fingerprint TEXT    NOT NULL,
	status      INTEGER NOT NULL,
	response    TEXT    NOT NULL,
	created_at  TEXT    NOT NULL,
	expires_at  TEXT    NOT NULL,
	PRIMARY KEY (scope, key)
);

CREATE INDEX idempotency_keys_expires_idx ON idempotency_keys (expires_at);
