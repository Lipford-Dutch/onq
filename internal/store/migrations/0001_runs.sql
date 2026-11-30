-- Runs and the result of every attempt of every step. Times are RFC 3339
-- in UTC; input, output and payload are redacted JSON.
CREATE TABLE runs (
  id        INTEGER PRIMARY KEY,
  workflow  TEXT NOT NULL,
  trigger   TEXT NOT NULL,
  status    TEXT NOT NULL CHECK (status IN ('running', 'ok', 'failed', 'skipped')),
  started   TEXT NOT NULL,
  finished  TEXT,
  payload   TEXT NOT NULL,
  error     TEXT NOT NULL DEFAULT '',
  rerun_of  INTEGER REFERENCES runs (id) ON DELETE SET NULL,
  pid       INTEGER NOT NULL
);
CREATE INDEX runs_by_workflow ON runs (workflow, id);
CREATE INDEX runs_running ON runs (status) WHERE status = 'running';

CREATE TABLE step_results (
  run_id      INTEGER NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
  seq         INTEGER NOT NULL,
  step        TEXT NOT NULL,
  kind        TEXT NOT NULL,
  status      TEXT NOT NULL CHECK (status IN ('ok', 'failed', 'skipped')),
  attempt     INTEGER NOT NULL,
  attempts    INTEGER NOT NULL,
  stopped     INTEGER NOT NULL DEFAULT 0,
  started     TEXT NOT NULL,
  duration_ns INTEGER NOT NULL,
  input       TEXT NOT NULL,
  output      TEXT NOT NULL,
  error       TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (run_id, seq)
);
