-- When the process in pid started, so a run left by a process that is gone is
-- told from one of a live process that was given the same id. The text is
-- the system's own (see processStart); '' when unknown, as in every run stored before this.
ALTER TABLE runs ADD COLUMN pid_start TEXT NOT NULL DEFAULT '';
