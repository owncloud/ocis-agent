-- Skills (issue #28).
--
-- job_skills: the skill a job runs with. A row only for a job with a skill
-- (no row: every tool): its name, the JSON array of the sorted tool names it
-- may call and who chose it ('explicit': the user's /name or a follow-up of
-- it, 'model': skills.use). A table of its own so that the gate and every
-- turn read it by primary key, never the jobs row with its checkpoint.
CREATE TABLE job_skills (
    job_id  TEXT PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL,
    skill   TEXT NOT NULL,
    tools   TEXT NOT NULL CHECK (json_valid(tools) AND json_type(tools) = 'array'),
    origin  TEXT NOT NULL CHECK (origin IN ('explicit', 'model'))
);

-- Defence in depth (the store's intersection is the rule): a job's tools
-- never grow. Every tool is a JSON string (the text triggers; the widening
-- check compares strings only, with a correlated NOT EXISTS, so a NULL in
-- the old list cannot let a new tool through); an update may not add a tool or
-- move the row; a second row for a job is refused (INSERT OR REPLACE would
-- otherwise reset it); the row goes only with its job.
CREATE TRIGGER job_skills_text_insert BEFORE INSERT ON job_skills
WHEN EXISTS (SELECT 1 FROM json_each(NEW.tools) WHERE type <> 'text')
BEGIN
    SELECT RAISE(ABORT, 'job_skills: every tool must be a string');
END;

CREATE TRIGGER job_skills_text_update BEFORE UPDATE ON job_skills
WHEN EXISTS (SELECT 1 FROM json_each(NEW.tools) WHERE type <> 'text')
BEGIN
    SELECT RAISE(ABORT, 'job_skills: every tool must be a string');
END;

CREATE TRIGGER job_skills_never_widen BEFORE UPDATE ON job_skills
WHEN NEW.job_id IS NOT OLD.job_id OR NEW.user_id IS NOT OLD.user_id
  OR EXISTS (SELECT 1 FROM json_each(NEW.tools) n WHERE n.type = 'text' AND NOT EXISTS (
       SELECT 1 FROM json_each(OLD.tools) o WHERE o.type = 'text' AND o.value = n.value))
BEGIN
    SELECT RAISE(ABORT, 'job_skills: an update may not add a tool or move the row');
END;

CREATE TRIGGER job_skills_one_row BEFORE INSERT ON job_skills
WHEN EXISTS (SELECT 1 FROM job_skills WHERE job_id = NEW.job_id)
BEGIN
    SELECT RAISE(ABORT, 'job_skills: a job has at most one skill row');
END;

CREATE TRIGGER job_skills_keep BEFORE DELETE ON job_skills
WHEN EXISTS (SELECT 1 FROM jobs WHERE id = OLD.job_id)
BEGIN
    SELECT RAISE(ABORT, 'job_skills: the row goes only with its job');
END;

-- skill_choices: the user's explicit choice of a chat job's message, a
-- '/name' (skill: that name) or a lone '/' (skill: ''), written with the job
-- and never changed; it goes with its job or its conversation. A plain
-- follow-up inherits the newest choice of its conversation (by the skill's
-- current definition; ties of a millisecond by rowid, the insertion order);
-- the model's switches (job_skills) never count.
CREATE TABLE skill_choices (
    job_id          TEXT PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
    user_id         TEXT    NOT NULL,
    conversation_id TEXT    NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    skill           TEXT    NOT NULL,
    created_at      INTEGER NOT NULL
);
-- conversation_id first: it also serves the FK cascade of a conversation delete
CREATE INDEX skill_choices_conversation ON skill_choices(conversation_id, user_id, created_at);

CREATE TRIGGER skill_choices_fixed BEFORE UPDATE ON skill_choices
BEGIN
    SELECT RAISE(ABORT, 'skill_choices: a choice never changes');
END;
