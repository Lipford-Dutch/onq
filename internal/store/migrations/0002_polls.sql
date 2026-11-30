-- Poll cursors (M3): which workflows have had their first poll, and a
-- bounded set of hashes of the items each has seen. Items themselves are
-- never stored.
CREATE TABLE polls (
  workflow   TEXT PRIMARY KEY,
  first_poll TEXT NOT NULL
);

CREATE TABLE poll_seen (
  workflow TEXT NOT NULL,
  item     TEXT NOT NULL,
  seen     TEXT NOT NULL,
  PRIMARY KEY (workflow, item)
);
CREATE INDEX poll_seen_by_time ON poll_seen (workflow, seen);
