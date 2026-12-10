-- Deleting a run looks for the runs that re-ran it; without this, deleting
-- many reads the whole table for each.
CREATE INDEX runs_by_rerun_of ON runs (rerun_of) WHERE rerun_of IS NOT NULL;
