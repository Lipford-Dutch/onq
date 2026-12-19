-- Store the workflow YAML snapshot and its SHA-256 hash per run so run
-- audits and "not reached" steps remain accurate even after the workflow
-- file is later edited or deleted.

ALTER TABLE runs ADD COLUMN workflow_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN workflow_yaml TEXT NOT NULL DEFAULT '';
