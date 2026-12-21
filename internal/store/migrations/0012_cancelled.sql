-- Allow 'cancelled' on runs and steps: a run a person or a token stops is
-- cancelled, not failed. cancelled_by is who: an account, token:<name>, or
-- null for every other run.
CREATE TABLE runs_new (
  id            INTEGER PRIMARY KEY,
  workflow      TEXT NOT NULL,
  trigger       TEXT NOT NULL,
  status        TEXT NOT NULL CHECK (status IN ('queued', 'running', 'ok', 'failed', 'skipped', 'cancelled')),
  started       TEXT NOT NULL,
  finished      TEXT,
  payload       TEXT NOT NULL,
  error         TEXT NOT NULL DEFAULT '',
  rerun_of      INTEGER REFERENCES runs_new (id) ON DELETE SET NULL,
  pid           INTEGER NOT NULL,
  fired_by      TEXT NOT NULL DEFAULT '',
  workflow_hash TEXT NOT NULL DEFAULT '',
  workflow_yaml TEXT NOT NULL DEFAULT '',
  cancelled_by  TEXT
);
INSERT INTO runs_new (id, workflow, trigger, status, started, finished, payload, error, rerun_of, pid, fired_by, workflow_hash, workflow_yaml)
  SELECT id, workflow, trigger, status, started, finished, payload, error, rerun_of, pid, fired_by, workflow_hash, workflow_yaml FROM runs;

CREATE TABLE step_results_new (
  run_id      INTEGER NOT NULL REFERENCES runs_new (id) ON DELETE CASCADE,
  seq         INTEGER NOT NULL,
  step        TEXT NOT NULL,
  kind        TEXT NOT NULL,
  status      TEXT NOT NULL CHECK (status IN ('running', 'ok', 'failed', 'skipped', 'reused', 'cancelled')),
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
INSERT INTO step_results_new (run_id, seq, step, kind, status, attempt, attempts, stopped, started, duration_ns, input, output, error)
  SELECT run_id, seq, step, kind, status, attempt, attempts, stopped, started, duration_ns, input, output, error FROM step_results;

DROP TABLE step_results;
DROP TABLE runs;
ALTER TABLE runs_new RENAME TO runs;
ALTER TABLE step_results_new RENAME TO step_results;

CREATE INDEX runs_by_workflow ON runs (workflow, id);
CREATE INDEX runs_running ON runs (status) WHERE status IN ('queued', 'running');
CREATE INDEX runs_by_rerun_of ON runs (rerun_of) WHERE rerun_of IS NOT NULL;
CREATE INDEX runs_by_started ON runs (started, id);
CREATE INDEX runs_by_status ON runs (status, id);
