CREATE TABLE step_results_new (
  run_id      INTEGER NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
  seq         INTEGER NOT NULL,
  step        TEXT NOT NULL,
  kind        TEXT NOT NULL,
  status      TEXT NOT NULL CHECK (status IN ('running', 'ok', 'failed', 'skipped', 'reused')),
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
ALTER TABLE step_results_new RENAME TO step_results;
