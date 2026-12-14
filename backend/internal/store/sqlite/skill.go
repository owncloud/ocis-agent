package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

// decodeSkill reads a job_skills row (all NULL: none). A stored list that
// does not decode is an error, never "no restriction".
func decodeSkill(skill, tools, origin sql.NullString) (store.JobSkill, error) {
	if !skill.Valid && !tools.Valid && !origin.Valid {
		return store.JobSkill{}, nil
	}
	list := []string{}
	if !tools.Valid || json.Unmarshal([]byte(tools.String), &list) != nil || list == nil {
		return store.JobSkill{}, errors.New("sqlite: a job's skill tools do not decode")
	}
	sk := store.JobSkill{Skill: skill.String, Tools: list, Origin: origin.String}
	if err := store.ValidateJobSkill(sk); err != nil {
		return store.JobSkill{}, fmt.Errorf("sqlite: a stored job skill is invalid: %w", err)
	}
	return sk, nil
}

func encodeTools(tools []string) (string, error) {
	b, err := json.Marshal(tools)
	if err != nil {
		return "", fmt.Errorf("sqlite: encode skill tools: %w", err)
	}
	return string(b), nil
}

// insertSkill stores the skill of a new job (nothing without one).
func (t *tx) insertSkill(userID, jobID string, s store.JobSkill) error {
	if !s.Restricted() {
		return nil
	}
	tools, err := encodeTools(s.Tools)
	if err != nil {
		return err
	}
	if _, err := t.q.ExecContext(t.ctx, `INSERT INTO job_skills(job_id, user_id, skill, tools, origin) VALUES(?,?,?,?,?)`,
		jobID, userID, s.Skill, tools, s.Origin); err != nil {
		return fmt.Errorf("sqlite: insert job skill: %w", err)
	}
	return nil
}

// GetJobSkill implements store.Tx: the job is checked by its primary key and
// the skill read from job_skills, so the jobs row's checkpoint is never read.
func (t *tx) GetJobSkill(userID, jobID string) (store.JobSkill, error) {
	var skill, tools, origin sql.NullString
	err := t.q.QueryRowContext(t.ctx, getJobSkillQuery, jobID, userID).Scan(&skill, &tools, &origin)
	if errors.Is(err, sql.ErrNoRows) {
		return store.JobSkill{}, store.ErrNotFound
	}
	if err != nil {
		return store.JobSkill{}, fmt.Errorf("sqlite: get job skill: %w", err)
	}
	return decodeSkill(skill, tools, origin)
}

const getJobSkillQuery = `SELECT s.skill, s.tools, s.origin FROM jobs LEFT JOIN job_skills s ON s.job_id = jobs.id
	WHERE jobs.id = ? AND jobs.user_id = ?`

// NarrowJobSkill implements store.Tx.
func (t *tx) NarrowJobSkill(userID, jobID, skill string, tools []string, fence int64) (store.JobSkill, error) {
	if skill == "" || tools == nil {
		return store.JobSkill{}, store.Invalid("narrowing needs a skill and a tool list")
	}
	next := store.NormalJobSkill(store.JobSkill{Skill: skill, Tools: tools, Origin: store.SkillModel})
	if err := store.ValidateJobSkill(next); err != nil {
		return store.JobSkill{}, err
	}
	var held int
	err := t.q.QueryRowContext(t.ctx,
		`SELECT COUNT(*) FROM jobs WHERE id = ? AND user_id = ? AND state = 'running' AND `+leaseHeld,
		jobID, userID, fence).Scan(&held)
	if err != nil {
		return store.JobSkill{}, fmt.Errorf("sqlite: narrow job skill: %w", err)
	}
	if held == 0 {
		return store.JobSkill{}, t.diagnoseJobWrite(userID, jobID, true)
	}
	cur, err := t.GetJobSkill(userID, jobID)
	if err != nil {
		return store.JobSkill{}, err
	}
	if !cur.Restricted() {
		return next, t.insertSkill(userID, jobID, next)
	}
	next.Tools = store.Intersect(next.Tools, cur.Tools)
	if cur.Origin == store.SkillExplicit && cur.Skill == next.Skill && slices.Equal(cur.Tools, next.Tools) {
		// the model chose the user's own skill again: nothing changed
		return cur, nil
	}
	enc, err := encodeTools(next.Tools)
	if err != nil {
		return store.JobSkill{}, err
	}
	if _, err := t.q.ExecContext(t.ctx, `UPDATE job_skills SET skill = ?, tools = ?, origin = ? WHERE job_id = ?`,
		next.Skill, enc, next.Origin, jobID); err != nil {
		return store.JobSkill{}, fmt.Errorf("sqlite: narrow job skill: %w", err)
	}
	return next, nil
}

// LastSkillChoice implements store.Tx (skill_choices_conversation).
func (t *tx) LastSkillChoice(userID, conversationID string) (string, bool, error) {
	var skill string
	err := t.q.QueryRowContext(t.ctx, lastSkillChoiceQuery, userID, conversationID).Scan(&skill)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("sqlite: last skill choice: %w", err)
	}
	return skill, true, nil
}

// SkillChoiceAsOf implements store.Tx (skill_choices_conversation).
func (t *tx) SkillChoiceAsOf(userID, conversationID string, at time.Time) (string, bool, error) {
	var skill string
	err := t.q.QueryRowContext(t.ctx, skillChoiceAsOfQuery, conversationID, userID, ms(at)).Scan(&skill)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("sqlite: skill choice as of: %w", err)
	}
	return skill, true, nil
}

const skillChoiceAsOfQuery = `SELECT skill FROM skill_choices WHERE conversation_id = ? AND user_id = ? AND created_at <= ?
	ORDER BY created_at DESC, rowid DESC LIMIT 1`

const lastSkillChoiceQuery = `SELECT skill FROM skill_choices WHERE user_id = ? AND conversation_id = ?
	ORDER BY created_at DESC, rowid DESC LIMIT 1`

// conversationChoice is lastSkillChoiceQuery as a column of a query over
// conversations (store.Conversation.SkillChoice).
const conversationChoice = `(SELECT c.skill FROM skill_choices c WHERE c.user_id = conversations.user_id AND c.conversation_id = conversations.id
	ORDER BY c.created_at DESC, c.rowid DESC LIMIT 1)`
