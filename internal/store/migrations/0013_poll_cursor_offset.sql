-- Track how many items on the current response-only cursor page have fired
-- when the workflow does not set a key expression.
ALTER TABLE polls ADD COLUMN cursor_offset     INTEGER NOT NULL DEFAULT 0;
ALTER TABLE polls ADD COLUMN cursor_offset_for TEXT    NOT NULL DEFAULT '';
