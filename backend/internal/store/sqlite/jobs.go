package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

const (
	defaultJobLimit = 50
	maxJobLimit     = 500

	// insertJobColumns are the columns of the jobs table InsertJob fills.
	insertJobColumns = `id, user_id, trigger_kind, trigger_ref, goal, state, attempt, runs, not_before, checkpoint, error, created_at, updated_at, ended_at`
	jobColumns       = `jobs.id, jobs.user_id, trigger_kind, trigger_ref, goal, state, attempt, runs, not_before, checkpoint, error, jobs.created_at, updated_at, ended_at,
		s.skill, s.tools, s.origin, c.skill, ` + partialColumns

	// jobFrom joins a job's skill (job_skills, decodeSkill) and the user's
	// choice (skill_choices, store.Job.Choice), each by primary key and NULL
	// without a row. Queries over it name jobs.id, jobs.user_id and
	// jobs.created_at.
	jobFrom = ` FROM jobs LEFT JOIN job_skills s ON s.job_id = jobs.id LEFT JOIN skill_choices c ON c.job_id = jobs.id`
	// skillName is the job's skill name ('' without one) over jobFrom.
	skillName = `COALESCE(s.skill, '')`

	// partialColumns read the job's store.JobPartial from job_partials (by
	// primary key; zero values without a row) in a query over jobs
	// (partialDest scans them).
	// effectsColumn counts the changes of the job's approvals that executed
	// or have an unknown outcome, files.undo left out
	// (store.JobStatus.Effects; served by the approvals_job index): a call
	// with item records counts its done and unknown items, any other one 1
	effectsColumn = `COALESCE((SELECT SUM(CASE
			WHEN json_valid(a.result) AND json_type(a.result, '$.result.items') = 'array'
				AND json_array_length(a.result, '$.result.items') > 0
			THEN (SELECT COUNT(*) FROM json_each(a.result, '$.result.items') i
				WHERE json_extract(i.value, '$.status') IN ('done', 'unknown'))
			ELSE 1 END)
		FROM approvals a WHERE a.job_id = jobs.id AND a.user_id = jobs.user_id
		AND a.state IN ('executed', 'unknown') AND a.tool != 'files.undo'), 0)`

	partialColumns = `COALESCE((SELECT p.text FROM job_partials p WHERE p.job_id = jobs.id), ''),
		COALESCE((SELECT p.state FROM job_partials p WHERE p.job_id = jobs.id), ''),
		COALESCE((SELECT p.at FROM job_partials p WHERE p.job_id = jobs.id), 0)`
)

// dropPartial deletes the partial of a job: every state transition calls it
// in its transaction.
func (t *tx) dropPartial(jobID string) error {
	if _, err := t.q.ExecContext(t.ctx, `DELETE FROM job_partials WHERE job_id = ?`, jobID); err != nil {
		return fmt.Errorf("sqlite: drop partial: %w", err)
	}
	return nil
}

// partialDest returns the scan destinations of partialColumns; set copies
// them into p after the scan.
func partialDest(p *store.JobPartial) (dest []any, set func()) {
	var state string
	var at int64
	return []any{&p.Partial, &state, &at}, func() {
		p.PartialState = store.PartialState(state)
		p.PartialAt = endedAt(at)
	}
}

// leaseHeld is the fence condition shared by the fenced writes: the user's
// lease row names this job, carries this fence and is not blank. The single
// placeholder is the fence; the job is matched through jobs.id.
const leaseHeld = `EXISTS (SELECT 1 FROM leases l WHERE l.user_id = jobs.user_id AND l.job_id = jobs.id AND l.fence = ? AND l.holder <> '')`

var errTTL = store.Invalid("the lease ttl must be at least one millisecond")

type scanner interface{ Scan(dest ...any) error }

func scanJob(row scanner) (store.Job, error) {
	var j store.Job
	var state, checkpoint string
	var notBefore, created, updated, ended int64
	var skill, tools, origin sql.NullString
	pdest, pset := partialDest(&j.JobPartial)
	err := row.Scan(append([]any{&j.ID, &j.UserID, &j.TriggerKind, &j.TriggerRef, &j.Goal, &state, &j.Attempt, &j.Runs,
		&notBefore, &checkpoint, &j.Error, &created, &updated, &ended, &skill, &tools, &origin, &j.Choice}, pdest...)...)
	if err != nil {
		return store.Job{}, err
	}
	pset()
	if j.JobSkill, err = decodeSkill(skill, tools, origin); err != nil {
		return store.Job{}, err
	}
	j.State = store.JobState(state)
	j.Checkpoint = json.RawMessage(checkpoint)
	j.NotBefore, j.CreatedAt, j.UpdatedAt, j.EndedAt = fromMS(notBefore), fromMS(created), fromMS(updated), endedAt(ended)
	return j, nil
}

// InsertJob implements store.Tx.
func (t *tx) InsertJob(j store.Job) (store.Job, error) {
	switch {
	case j.UserID == "" || j.TriggerKind == "" || j.Goal == "":
		return store.Job{}, store.Invalid("a job needs a user id, a trigger kind and a goal")
	case len(j.Checkpoint) > 0 && !json.Valid(j.Checkpoint):
		return store.Job{}, store.Invalid("the checkpoint is not valid JSON")
	}
	if err := store.ValidateJobSkill(j.JobSkill); err != nil {
		return store.Job{}, err
	}
	if j.Choice != nil && (j.TriggerKind != store.TriggerChat || j.TriggerRef == "" || *j.Choice != j.Skill || (j.Restricted() && j.Origin != store.SkillExplicit)) {
		return store.Job{}, store.Invalid("only a chat job of a conversation records the user's explicit choice")
	}
	j.JobSkill = store.NormalJobSkill(j.JobSkill)
	now := t.now()
	if j.ID == "" {
		j.ID = store.NewID()
	}
	j.State, j.Attempt, j.Runs, j.Error, j.EndedAt, j.JobPartial = store.JobQueued, 0, 0, "", time.Time{}, store.JobPartial{}
	if j.NotBefore.IsZero() {
		j.NotBefore = now
	}
	if len(j.Checkpoint) == 0 {
		j.Checkpoint = json.RawMessage("{}")
	}
	j.CreatedAt, j.UpdatedAt = now, now
	_, err := t.q.ExecContext(t.ctx,
		`INSERT INTO jobs(`+insertJobColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,0)`,
		j.ID, j.UserID, j.TriggerKind, j.TriggerRef, j.Goal, string(j.State), j.Attempt, j.Runs,
		ms(j.NotBefore), string(j.Checkpoint), j.Error, ms(j.CreatedAt), ms(j.UpdatedAt))
	switch {
	case isUnique(err):
		return store.Job{}, fmt.Errorf("%w: job %s exists", store.ErrConflict, j.ID)
	case isForeignKey(err):
		return store.Job{}, fmt.Errorf("%w: user %s", store.ErrNotFound, j.UserID)
	case err != nil:
		return store.Job{}, fmt.Errorf("sqlite: insert job: %w", err)
	}
	if err := t.insertSkill(j.UserID, j.ID, j.JobSkill); err != nil {
		return store.Job{}, err
	}
	if j.Choice != nil {
		if _, err := t.q.ExecContext(t.ctx,
			`INSERT INTO skill_choices(job_id, user_id, conversation_id, skill, created_at) VALUES(?,?,?,?,?)`,
			j.ID, j.UserID, j.TriggerRef, *j.Choice, ms(j.CreatedAt)); err != nil {
			return store.Job{}, fmt.Errorf("sqlite: insert skill choice: %w", err)
		}
	}
	return j, nil
}

// GetJob implements store.Tx.
func (t *tx) GetJob(userID, jobID string) (store.Job, error) {
	j, err := scanJob(t.q.QueryRowContext(t.ctx,
		`SELECT `+jobColumns+jobFrom+` WHERE jobs.id = ? AND jobs.user_id = ?`, jobID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return store.Job{}, store.ErrNotFound
	}
	return j, err
}

// GetJobStatus implements store.Tx.
func (t *tx) GetJobStatus(userID, jobID string) (store.JobStatus, error) {
	var js store.JobStatus
	var state string
	var created, updated int64
	pdest, pset := partialDest(&js.JobPartial)
	err := t.q.QueryRowContext(t.ctx, `SELECT state, error, jobs.created_at, updated_at, `+skillName+`, c.skill, `+effectsColumn+`, `+partialColumns+jobFrom+` WHERE jobs.id = ? AND jobs.user_id = ?`, jobID, userID).
		Scan(append([]any{&state, &js.Error, &created, &updated, &js.Skill, &js.Choice, &js.Effects}, pdest...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return store.JobStatus{}, store.ErrNotFound
	}
	if err != nil {
		return store.JobStatus{}, err
	}
	pset()
	js.State, js.CreatedAt, js.UpdatedAt = store.JobState(state), fromMS(created), fromMS(updated)
	return js, nil
}

// ListUndoJobs implements store.Tx.
func (t *tx) ListUndoJobs(userID, jobID string) ([]store.UndoJob, error) {
	rows, err := t.q.QueryContext(t.ctx, `SELECT id, state, created_at FROM jobs
		WHERE user_id = ? AND trigger_kind = ? AND trigger_ref = ? ORDER BY created_at DESC, id DESC`, userID, store.TriggerUndo, jobID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: undo jobs: %w", err)
	}
	defer rows.Close()
	var out []store.UndoJob
	for rows.Next() {
		var u store.UndoJob
		var state string
		var created int64
		if err := rows.Scan(&u.ID, &state, &created); err != nil {
			return nil, err
		}
		u.State, u.CreatedAt = store.JobState(state), fromMS(created)
		out = append(out, u)
	}
	return out, rows.Err()
}

// JobStatuses implements store.Tx.
func (t *tx) JobStatuses(userID string, ids []string) (map[string]store.JobStatus, error) {
	if len(ids) > store.MaxJobStatusIDs {
		return nil, store.Invalid("at most %d job ids", store.MaxJobStatusIDs)
	}
	out := make(map[string]store.JobStatus, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, userID)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := t.q.QueryContext(t.ctx, `SELECT jobs.id, state, error, jobs.created_at, updated_at, `+skillName+`, c.skill, `+effectsColumn+`, `+partialColumns+jobFrom+`
		WHERE jobs.user_id = ? AND jobs.id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: job statuses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var js store.JobStatus
		var id, state string
		var created, updated int64
		pdest, pset := partialDest(&js.JobPartial)
		if err := rows.Scan(append([]any{&id, &state, &js.Error, &created, &updated, &js.Skill, &js.Choice, &js.Effects}, pdest...)...); err != nil {
			return nil, err
		}
		pset()
		js.State, js.CreatedAt, js.UpdatedAt = store.JobState(state), fromMS(created), fromMS(updated)
		out[id] = js
	}
	return out, rows.Err()
}

// keysetBefore returns the condition and arguments of a PageKey over the
// given time column (rows strictly after the key in "col DESC, id DESC").
// It is written as "col <= ? AND (col < ? OR id < ?)" so that SQLite uses a
// range on the (user_id, col) index; the equivalent "col < ? OR (col = ? AND
// id < ?)" makes it scan the user's whole index from the start, which turns
// walking all pages quadratic.
func keysetBefore(col string, k *store.PageKey) (string, []any, error) {
	if k == nil {
		return "", nil, nil
	}
	if k.ID == "" || k.At.IsZero() {
		return "", nil, store.Invalid("a page key needs a time and an id")
	}
	at := ms(k.At)
	return ` AND ` + col + ` <= ? AND (` + col + ` < ? OR id < ?)`, []any{at, at, k.ID}, nil
}

// jobListQuery builds the WHERE ... ORDER BY ... LIMIT tail shared by
// ListJobs and ListJobSummaries.
func jobListQuery(userID string, f store.JobFilter) (string, []any, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = defaultJobLimit
	}
	if limit > maxJobLimit {
		limit = maxJobLimit
	}
	query := jobFrom + ` WHERE jobs.user_id = ?`
	args := []any{userID}
	if len(f.States) > 0 {
		marks := make([]string, len(f.States))
		for i, s := range f.States {
			marks[i] = "?"
			args = append(args, string(s))
		}
		query += ` AND state IN (` + strings.Join(marks, ",") + `)`
	}
	cond, cargs, err := keysetBefore("jobs.created_at", f.Before)
	if err != nil {
		return "", nil, err
	}
	query += cond + ` ORDER BY jobs.created_at DESC, jobs.id DESC LIMIT ?`
	args = append(append(args, cargs...), limit)
	return query, args, nil
}

// ListJobs implements store.Tx.
func (t *tx) ListJobs(userID string, f store.JobFilter) ([]store.Job, error) {
	tail, args, err := jobListQuery(userID, f)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.QueryContext(t.ctx, `SELECT `+jobColumns+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// jobSummaryColumns are jobColumns without the checkpoint, plus the step
// count and the token sums (correlated subqueries over the job_steps
// primary key, part of the one list query: no query per row). Not
// selecting the checkpoint keeps it out of Go memory, but SQLite still
// reads its overflow pages from disk for the columns stored after it in the
// row.
const jobSummaryColumns = `jobs.id, jobs.user_id, trigger_kind, trigger_ref, goal, state, attempt, runs, not_before, error, jobs.created_at, updated_at, ended_at, ` + skillName + `, c.skill, ` + partialColumns + `,
	(SELECT COUNT(*) FROM job_steps s WHERE s.job_id = jobs.id),
	(SELECT COALESCE(SUM(s.tokens_in), 0) FROM job_steps s WHERE s.job_id = jobs.id),
	(SELECT COALESCE(SUM(s.tokens_out), 0) FROM job_steps s WHERE s.job_id = jobs.id)`

// endedAt maps the stored end time (0 while the job is live) to a time.
func endedAt(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return fromMS(v)
}

// endedAtSet is the SET clause of a transition: ended_at becomes the
// transition's time (the second placeholder) if the new state is terminal
// (the first: its JobState.Terminal). The callers only move live jobs, so
// an end time is never replaced.
const endedAtSet = `ended_at = CASE WHEN ? THEN ? ELSE ended_at END`

// terminalJobStates is the SQL list of the states that end a job, built
// from JobState.Terminal (the migrations keep their own literals).
var terminalJobStates = func() string {
	var l []string
	for _, s := range store.JobStates {
		if s.Terminal() {
			l = append(l, "'"+string(s)+"'")
		}
	}
	return "(" + strings.Join(l, ", ") + ")"
}()

// ListJobSummaries implements store.Tx.
func (t *tx) ListJobSummaries(userID string, f store.JobFilter) ([]store.JobSummary, error) {
	tail, args, err := jobListQuery(userID, f)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.QueryContext(t.ctx, `SELECT `+jobSummaryColumns+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.JobSummary
	for rows.Next() {
		var j store.JobSummary
		var state string
		var notBefore, created, updated, ended int64
		pdest, pset := partialDest(&j.JobPartial)
		dest := append([]any{&j.ID, &j.UserID, &j.TriggerKind, &j.TriggerRef, &j.Goal, &state, &j.Attempt, &j.Runs,
			&notBefore, &j.Error, &created, &updated, &ended, &j.Skill, &j.Choice}, pdest...)
		if err := rows.Scan(append(dest, &j.StepCount, &j.TokensIn, &j.TokensOut)...); err != nil {
			return nil, err
		}
		pset()
		j.State = store.JobState(state)
		j.NotBefore, j.CreatedAt, j.UpdatedAt, j.EndedAt = fromMS(notBefore), fromMS(created), fromMS(updated), endedAt(ended)
		out = append(out, j)
	}
	return out, rows.Err()
}

// CancelJob implements store.Tx.
func (t *tx) CancelJob(userID, jobID string) error {
	res, err := t.q.ExecContext(t.ctx,
		`UPDATE jobs SET state = 'cancelled', updated_at = ?1, ended_at = ?1
		 WHERE id = ?2 AND user_id = ?3 AND state NOT IN `+terminalJobStates,
		ms(t.now()), jobID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return t.diagnoseJobWrite(userID, jobID, false)
	}
	return t.dropPartial(jobID)
}

// diagnoseJobWrite explains why a conditional job update changed nothing:
// the job does not exist, it is terminal, or (for fenced writes) the lease is
// no longer ours.
func (t *tx) diagnoseJobWrite(userID, jobID string, fenced bool) error {
	j, err := t.GetJob(userID, jobID)
	if err != nil {
		return err
	}
	if j.State.Terminal() {
		return fmt.Errorf("%w: job is %s", store.ErrConflict, j.State)
	}
	if fenced {
		return store.ErrFenceLost
	}
	return store.ErrConflict
}

// SaveCheckpoint implements store.Tx.
func (t *tx) SaveCheckpoint(userID, jobID string, checkpoint json.RawMessage, fence int64) error {
	if len(checkpoint) == 0 || !json.Valid(checkpoint) {
		return store.Invalid("the checkpoint must be valid JSON")
	}
	res, err := t.q.ExecContext(t.ctx,
		`UPDATE jobs SET checkpoint = ?, updated_at = ?
		 WHERE id = ? AND user_id = ? AND state = 'running' AND `+leaseHeld,
		string(checkpoint), ms(t.now()), jobID, userID, fence)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return t.diagnoseJobWrite(userID, jobID, true)
	}
	return nil
}

// AppendStep implements store.Tx.
func (t *tx) AppendStep(step store.JobStep, fence int64) (store.JobStep, error) {
	if step.Kind != "llm" && step.Kind != "tool" {
		return store.JobStep{}, store.Invalid("unknown step kind %q", step.Kind)
	}
	if step.JobID == "" || step.Status == "" {
		return store.JobStep{}, store.Invalid("a step needs a job id and a status")
	}
	var userID string
	err := t.q.QueryRowContext(t.ctx, `SELECT user_id FROM jobs WHERE id = ?`, step.JobID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return store.JobStep{}, store.ErrNotFound
	}
	if err != nil {
		return store.JobStep{}, err
	}

	now := t.now()
	res, err := t.q.ExecContext(t.ctx,
		`INSERT INTO job_steps(job_id, n, kind, tool, call_id, status, tokens_in, tokens_out, summary, approval_id, created_at)
		 SELECT jobs.id, COALESCE((SELECT MAX(n) FROM job_steps WHERE job_id = jobs.id), 0) + 1, ?, ?, ?, ?, ?, ?, ?, ?, ?
		 FROM jobs WHERE jobs.id = ? AND jobs.state = 'running' AND `+leaseHeld,
		step.Kind, step.Tool, step.CallID, step.Status, step.TokensIn, step.TokensOut, step.Summary, step.ApprovalID,
		ms(now), step.JobID, fence)
	if err != nil {
		return store.JobStep{}, fmt.Errorf("sqlite: append step: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.JobStep{}, t.diagnoseJobWrite(userID, step.JobID, true)
	}
	if err := t.q.QueryRowContext(t.ctx, `SELECT MAX(n) FROM job_steps WHERE job_id = ?`, step.JobID).Scan(&step.N); err != nil {
		return store.JobStep{}, err
	}
	step.CreatedAt = now
	return step, nil
}

// ListSteps implements store.Tx.
func (t *tx) ListSteps(userID, jobID string) ([]store.JobStep, error) {
	rows, err := t.q.QueryContext(t.ctx,
		`SELECT s.job_id, s.n, s.kind, s.tool, s.call_id, s.status, s.tokens_in, s.tokens_out, s.summary, s.approval_id, s.created_at
		 FROM job_steps s JOIN jobs j ON j.id = s.job_id
		 WHERE s.job_id = ? AND j.user_id = ? ORDER BY s.n`, jobID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.JobStep
	for rows.Next() {
		var s store.JobStep
		var created int64
		if err := rows.Scan(&s.JobID, &s.N, &s.Kind, &s.Tool, &s.CallID, &s.Status, &s.TokensIn, &s.TokensOut,
			&s.Summary, &s.ApprovalID, &created); err != nil {
			return nil, err
		}
		s.CreatedAt = fromMS(created)
		out = append(out, s)
	}
	return out, rows.Err()
}

// ClaimNextJob implements store.Tx.
func (t *tx) ClaimNextJob(worker string, ttl time.Duration) (store.Claim, bool, error) {
	if worker == "" {
		return store.Claim{}, false, store.Invalid("claiming needs a worker id")
	}
	if ttl < time.Millisecond {
		return store.Claim{}, false, errTTL
	}
	now := t.now()
	var id, userID string
	err := t.q.QueryRowContext(t.ctx,
		`SELECT j.id, j.user_id FROM jobs j LEFT JOIN leases l ON l.user_id = j.user_id
		 WHERE j.state = 'queued' AND j.not_before <= ?
		   AND (l.user_id IS NULL OR l.holder = '' OR l.expires_at <= ?)
		   AND NOT EXISTS (SELECT 1 FROM policies p WHERE p.user_id = j.user_id AND p.paused = 1)
		   AND NOT EXISTS (SELECT 1 FROM system s WHERE s.key = ? AND s.value = ?)
		 ORDER BY j.created_at, j.id LIMIT 1`, ms(now), ms(now), store.KillSwitchKey, store.KillSwitchOnValue).Scan(&id, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Claim{}, false, nil
	}
	if err != nil {
		return store.Claim{}, false, fmt.Errorf("sqlite: find a runnable job: %w", err)
	}

	expires := now.Add(ttl)
	if _, err := t.q.ExecContext(t.ctx,
		`INSERT INTO leases(user_id, holder, job_id, fence, expires_at) VALUES(?,?,?,1,?)
		 ON CONFLICT(user_id) DO UPDATE SET
		     holder = excluded.holder, job_id = excluded.job_id,
		     fence = leases.fence + 1, expires_at = excluded.expires_at`,
		userID, worker, id, ms(expires)); err != nil {
		return store.Claim{}, false, fmt.Errorf("sqlite: take the lease: %w", err)
	}
	var fence int64
	if err := t.q.QueryRowContext(t.ctx, `SELECT fence FROM leases WHERE user_id = ?`, userID).Scan(&fence); err != nil {
		return store.Claim{}, false, err
	}
	if _, err := t.q.ExecContext(t.ctx,
		`UPDATE jobs SET state = 'running', attempt = attempt + 1, runs = runs + 1, last_fence = ?, updated_at = ? WHERE id = ?`, fence, ms(now), id); err != nil {
		return store.Claim{}, false, err
	}
	if err := t.dropPartial(id); err != nil {
		return store.Claim{}, false, err
	}
	job, err := t.GetJob(userID, id)
	if err != nil {
		return store.Claim{}, false, err
	}
	return store.Claim{Job: job, Worker: worker, Fence: fence, ExpiresAt: expires}, true, nil
}

// RenewLease implements store.Tx.
func (t *tx) RenewLease(c store.Claim, ttl time.Duration) (store.Claim, error) {
	if ttl < time.Millisecond {
		return store.Claim{}, errTTL
	}
	expires := t.now().Add(ttl)
	res, err := t.q.ExecContext(t.ctx,
		`UPDATE leases SET expires_at = ? WHERE user_id = ? AND holder = ? AND job_id = ? AND fence = ? AND holder <> ''
		 AND EXISTS (SELECT 1 FROM jobs WHERE jobs.id = leases.job_id AND jobs.state = 'running')`,
		ms(expires), c.Job.UserID, c.Worker, c.Job.ID, c.Fence)
	if err != nil {
		return store.Claim{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.Claim{}, t.diagnoseJobWrite(c.Job.UserID, c.Job.ID, true)
	}
	c.ExpiresAt = expires
	return c, nil
}

// ReleaseJob implements store.Tx.
func (t *tx) ReleaseJob(c store.Claim, next store.JobState, checkpoint json.RawMessage, errMsg string) (bool, error) {
	if !next.Valid() || next == store.JobRunning {
		return false, store.Invalid("cannot release a job into state %q", next)
	}
	if len(checkpoint) > 0 && !json.Valid(checkpoint) {
		return false, store.Invalid("the checkpoint must be valid JSON")
	}
	res, err := t.q.ExecContext(t.ctx,
		`UPDATE leases SET holder = '', job_id = '', expires_at = 0
		 WHERE user_id = ? AND holder = ? AND job_id = ? AND fence = ? AND holder <> ''`,
		c.Job.UserID, c.Worker, c.Job.ID, c.Fence)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, t.diagnoseJobWrite(c.Job.UserID, c.Job.ID, true)
	}
	now := ms(t.now())
	res, err = t.q.ExecContext(t.ctx,
		`UPDATE jobs SET state = ?, checkpoint = CASE WHEN ? = '' THEN checkpoint ELSE ? END, error = ?,
		     attempt = CASE WHEN ? IN ('queued','waiting_approval') AND attempt > 0 THEN attempt - 1 ELSE attempt END,
		     updated_at = ?, `+endedAtSet+`
		 WHERE id = ? AND user_id = ? AND state = 'running'`,
		string(next), string(checkpoint), string(checkpoint), errMsg, string(next), now, next.Terminal(), now,
		c.Job.ID, c.Job.UserID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	return true, t.dropPartial(c.Job.ID)
}

// ReapExpired implements store.Tx.
func (t *tx) ReapExpired(maxAttempts int, backoff func(attempt int) time.Duration) (store.ReapResult, error) {
	if maxAttempts < 1 || backoff == nil {
		return store.ReapResult{}, store.Invalid("reaping needs maxAttempts >= 1 and a backoff function")
	}
	now := t.now()

	type stale struct {
		id, userID string
		attempt    int
	}
	rows, err := t.q.QueryContext(t.ctx,
		`SELECT j.id, j.user_id, j.attempt FROM jobs j LEFT JOIN leases l ON l.user_id = j.user_id
		 WHERE j.state = 'running' AND (l.user_id IS NULL OR l.job_id <> j.id OR l.expires_at <= ?)`, ms(now))
	if err != nil {
		return store.ReapResult{}, err
	}
	var jobs []stale
	for rows.Next() {
		var s stale
		if err := rows.Scan(&s.id, &s.userID, &s.attempt); err != nil {
			_ = rows.Close()
			return store.ReapResult{}, err
		}
		jobs = append(jobs, s)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return store.ReapResult{}, err
	}
	_ = rows.Close()

	var res store.ReapResult
	for _, s := range jobs {
		if s.attempt >= maxAttempts {
			_, err = t.q.ExecContext(t.ctx,
				`UPDATE jobs SET state = 'failed', error = 'max attempts exceeded', updated_at = ?1, ended_at = ?1 WHERE id = ?2`,
				ms(now), s.id)
			res.Failed++
		} else {
			_, err = t.q.ExecContext(t.ctx,
				`UPDATE jobs SET state = 'queued', not_before = ?, updated_at = ? WHERE id = ?`,
				ms(now.Add(backoff(s.attempt))), ms(now), s.id)
			res.Requeued++
		}
		if err != nil {
			return store.ReapResult{}, err
		}
		if err := t.dropPartial(s.id); err != nil {
			return store.ReapResult{}, err
		}
		// blank the lease only if it still belongs to this job; keep the fence
		if _, err = t.q.ExecContext(t.ctx,
			`UPDATE leases SET holder = '', job_id = '', expires_at = 0 WHERE user_id = ? AND job_id = ?`,
			s.userID, s.id); err != nil {
			return store.ReapResult{}, err
		}
	}
	return res, nil
}

// SetJobPartial implements store.Tx. It writes the job's job_partials row
// only (never the jobs row), so the jobs mark does not move.
func (t *tx) SetJobPartial(userID, jobID string, fence int64, state store.PartialState, text string) error {
	switch {
	case !state.Valid():
		return store.Invalid("unknown partial state")
	case state == store.PartialNone && text != "":
		return store.Invalid("a partial text needs a state")
	case len(text) > store.MaxPartialBytes:
		return store.Invalid("the partial text is longer than %d bytes", store.MaxPartialBytes)
	case !utf8.ValidString(text):
		return store.Invalid("the partial text is not valid UTF-8")
	}
	res, err := t.q.ExecContext(t.ctx,
		`INSERT INTO job_partials(job_id, user_id, chat, state, text, at)
		 SELECT jobs.id, jobs.user_id, jobs.trigger_kind = ?, ?, ?, ? FROM jobs
		 WHERE jobs.id = ? AND jobs.user_id = ? AND jobs.state = 'running' AND `+leaseHeld+`
		 ON CONFLICT(job_id) DO UPDATE SET state = excluded.state, text = excluded.text, at = excluded.at`,
		store.TriggerChat, string(state), text, ms(t.now()), jobID, userID, fence)
	if err != nil {
		return fmt.Errorf("sqlite: set partial: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return t.diagnoseJobWrite(userID, jobID, true)
	}
	return nil
}
