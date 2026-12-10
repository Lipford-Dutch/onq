-- The key expression the seen hashes of a poll were made with; empty when
-- each is of a whole item.
ALTER TABLE polls ADD COLUMN key_expr TEXT NOT NULL DEFAULT '';
