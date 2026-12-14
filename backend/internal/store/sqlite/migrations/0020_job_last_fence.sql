-- the lease fence of the job's latest claim (0: never claimed), so a stale
-- attempt can tell whether a newer claim of THIS job exists (the user's
-- lease fence also moves for claims of the user's other jobs)
-- no backfill: only files.reorganize (new with this column) reads it, and
-- every claim sets it, so a job claimed before the upgrade is claimed anew
ALTER TABLE jobs ADD COLUMN last_fence INTEGER NOT NULL DEFAULT 0;
