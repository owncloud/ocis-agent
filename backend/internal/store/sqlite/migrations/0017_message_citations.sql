-- the files an assistant answer cites ([[file:<ref>]] markers), resolved by
-- the runner from the job's own tool results: a JSON array of
-- {ref, file_id, name, link}, or '' for none (every older message)
ALTER TABLE messages ADD COLUMN citations TEXT NOT NULL DEFAULT '';
