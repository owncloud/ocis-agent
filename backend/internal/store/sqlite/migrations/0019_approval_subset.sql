-- a partial approval (files.reorganize with some items left out): the
-- arguments that execute, their hash and their idempotency key, stored
-- beside the original ones the user was shown (empty: the approval is not
-- partial and the original arguments execute)
ALTER TABLE approvals ADD COLUMN approved_args TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN approved_args_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN approved_idem_key TEXT NOT NULL DEFAULT '';

-- a long call (files.reorganize) stopped cleanly by a pause: its started
-- record is suspended under the job's lease, with the partial result, so
-- the next claim resumes it at once (no request of it is in flight)
ALTER TABLE idempotency ADD COLUMN suspended INTEGER NOT NULL DEFAULT 0;

-- a started record of a still-active job found by a later claim is held
-- back until this time (ms; 0: none), so the previous worker has stopped
ALTER TABLE idempotency ADD COLUMN settle_until INTEGER NOT NULL DEFAULT 0;
