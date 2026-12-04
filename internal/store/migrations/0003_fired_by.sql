-- Who fired a run by hand from the web UI: the account's name. Empty for
-- triggers and for runs fired from the CLI.
ALTER TABLE runs ADD COLUMN fired_by TEXT NOT NULL DEFAULT '';
