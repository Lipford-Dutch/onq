-- Webhook delivery deduplication keys (24-hour TTL) and persistent poll
-- cursors for paginated/oldest-first feeds.

CREATE TABLE webhook_dedupe (
	workflow   TEXT    NOT NULL,
	dedupe_key TEXT    NOT NULL,
	run_id     INTEGER NOT NULL,
	status     TEXT    NOT NULL,
	created_at TEXT    NOT NULL,
	expires_at TEXT    NOT NULL,
	PRIMARY KEY (workflow, dedupe_key)
);

CREATE INDEX webhook_dedupe_expires_idx ON webhook_dedupe (expires_at);

ALTER TABLE polls ADD COLUMN cursor_value TEXT    NOT NULL DEFAULT '';
ALTER TABLE polls ADD COLUMN cursor_set   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE polls ADD COLUMN cursor_expr  TEXT    NOT NULL DEFAULT '';
