-- the undo jobs (trigger_kind 'undo') of an original job (trigger_ref):
-- looked up for every undo request and plan
CREATE INDEX jobs_trigger ON jobs(user_id, trigger_kind, trigger_ref, created_at);
