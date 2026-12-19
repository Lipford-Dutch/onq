-- Indexes supporting date-range and status-filtered run queries with keyset pagination.
CREATE INDEX runs_by_started ON runs (started, id);
CREATE INDEX runs_by_status ON runs (status, id);
