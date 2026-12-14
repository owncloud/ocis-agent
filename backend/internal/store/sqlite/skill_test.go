package sqlite

import (
	"context"
	"strings"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

// The triggers refuse every write behind the store's back that would let a
// job's tools grow: adding a tool, a second row (INSERT OR REPLACE), moving
// the row and deleting it while the job exists.
func TestJobSkillTriggersRefuseWidening(t *testing.T) {
	s := openSQLite(t)
	var jobID string
	if err := s.InTx(context.Background(), func(tx store.Tx) error {
		if err := tx.PutUser(store.User{ID: "u1", Name: "n", PersonalDriveID: "d"}); err != nil {
			return err
		}
		conv, err := tx.InsertConversation(store.Conversation{UserID: "u1", Title: "c"})
		if err != nil {
			return err
		}
		j, err := tx.InsertJob(store.Job{UserID: "u1", TriggerKind: "chat", TriggerRef: conv.ID, Goal: "g", Choice: &[]string{"tidy"}[0],
			JobSkill: store.JobSkill{Skill: "tidy", Tools: []string{"files.list", "files.stat"}, Origin: store.SkillExplicit}})
		if _, err2 := tx.InsertJob(store.Job{UserID: "u1", TriggerKind: "chat", Goal: "other"}); err2 != nil {
			return err2
		}
		jobID = j.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const (
		widen  = "job_skills: an update may not add a tool or move the row"
		oneRow = "job_skills: a job has at most one skill row"
		keep   = "job_skills: the row goes only with its job"
		text   = "job_skills: every tool must be a string"
		check  = "CHECK constraint failed"
	)
	for name, c := range map[string]struct{ sql, want string }{
		"add a tool":         {`UPDATE job_skills SET tools = '["files.delete","files.list","files.stat"]' WHERE job_id = ?`, widen},
		"replace the row":    {`INSERT OR REPLACE INTO job_skills(job_id, user_id, skill, tools, origin) VALUES(?, 'u1', 'tidy', '["files.delete"]', 'explicit')`, oneRow},
		"delete the row":     {`DELETE FROM job_skills WHERE job_id = ?`, keep},
		"move the row":       {`UPDATE job_skills SET job_id = (SELECT id FROM jobs WHERE goal = 'other') WHERE job_id = ?`, widen},
		"another user":       {`UPDATE job_skills SET user_id = 'u2' WHERE job_id = ?`, widen},
		"not a list":         {`UPDATE job_skills SET tools = '{}' WHERE job_id = ?`, check},
		"an unknown origin":  {`UPDATE job_skills SET origin = 'file' WHERE job_id = ?`, check},
		"a null tool":        {`UPDATE job_skills SET tools = '["files.list",null]' WHERE job_id = ?`, text},
		"a number tool":      {`UPDATE job_skills SET tools = '["files.list",1]' WHERE job_id = ?`, text},
		"a nested list":      {`UPDATE job_skills SET tools = '[["files.list"]]' WHERE job_id = ?`, text},
		"insert a null tool": {`INSERT INTO job_skills(job_id, user_id, skill, tools, origin) VALUES((SELECT id FROM jobs WHERE goal = 'other'), 'u1', 'tidy', '[null]', 'explicit')`, text},
		"insert an object":   {`INSERT INTO job_skills(job_id, user_id, skill, tools, origin) VALUES((SELECT id FROM jobs WHERE goal = 'other'), 'u1', 'tidy', '[{"a":1}]', 'explicit')`, text},
	} {
		var err error
		if strings.Contains(c.sql, "?") {
			_, err = s.w.Exec(c.sql, jobID)
		} else {
			_, err = s.w.Exec(c.sql)
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// a NULL in the old list cannot hide a new tool (NOT IN would let it
	// through): with the text check off for a moment, a row holding a null
	// still refuses a widening update
	if _, err := s.w.Exec(`DROP TRIGGER job_skills_text_insert`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.w.Exec(`INSERT INTO job_skills(job_id, user_id, skill, tools, origin) VALUES((SELECT id FROM jobs WHERE goal = 'other'), 'u1', 'tidy', '[null,"files.list"]', 'explicit')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.w.Exec(`DROP TRIGGER job_skills_text_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.w.Exec(`UPDATE job_skills SET tools = '["files.delete","files.list"]' WHERE job_id = (SELECT id FROM jobs WHERE goal = 'other')`); err == nil || !strings.Contains(err.Error(), widen) {
		t.Errorf("a null in the old list: %v", err)
	}
	// a choice never changes
	if _, err := s.w.Exec(`UPDATE skill_choices SET skill = 'note'`); err == nil || !strings.Contains(err.Error(), "skill_choices: a choice never changes") {
		t.Errorf("changing a choice: %v", err)
	}
	// narrowing behind the store's back is allowed
	if _, err := s.w.Exec(`UPDATE job_skills SET tools = '["files.list"]' WHERE job_id = ?`, jobID); err != nil {
		t.Errorf("narrowing: %v", err)
	}
	var tools string
	if err := s.r.QueryRow(`SELECT tools FROM job_skills WHERE job_id = ?`, jobID).Scan(&tools); err != nil || tools != `["files.list"]` {
		t.Errorf("tools = %s %v", tools, err)
	}
}

// The gate's and the send's lookups never touch the jobs row beyond its
// primary key or the conversation index.
func TestJobSkillLookupsUseTheirIndexes(t *testing.T) {
	s := openSQLite(t)
	for name, q := range map[string]struct {
		sql   string
		args  []any
		index string
	}{
		"last choice":  {lastSkillChoiceQuery, []any{"u1", "c1"}, "skill_choices_conversation (conversation_id=? AND user_id=?)"},
		"choice as of": {skillChoiceAsOfQuery, []any{"c1", "u1", 5}, "skill_choices_conversation (conversation_id=? AND user_id=? AND created_at<?)"},
		// the foreign-key cascade of a conversation's delete
		"cascade": {`DELETE FROM skill_choices WHERE conversation_id = ?`, []any{"c1"}, "skill_choices_conversation (conversation_id=?)"},
		"conversation head": {`SELECT ` + conversationColumns + `, ` + conversationChoice + ` FROM conversations WHERE id = ? AND user_id = ?`, []any{"c1", "u1"},
			"SEARCH c USING INDEX skill_choices_conversation (conversation_id=? AND user_id=?)"},
		"conversation list": {`SELECT ` + conversationColumns + `, ` + conversationChoice + ` FROM conversations WHERE user_id = ? ORDER BY updated_at DESC, id DESC LIMIT ?`, []any{"u1", 10},
			"SEARCH c USING INDEX skill_choices_conversation (conversation_id=? AND user_id=?)"},
		"job skill": {getJobSkillQuery, []any{"j1", "u1"}, "SEARCH s USING INDEX sqlite_autoindex_job_skills_1 (job_id=?)"},
		"job":       {`SELECT ` + jobColumns + jobFrom + ` WHERE jobs.id = ? AND jobs.user_id = ?`, []any{"j1", "u1"}, "SEARCH c USING INDEX sqlite_autoindex_skill_choices_1 (job_id=?)"},
		"summaries": {`SELECT ` + jobSummaryColumns + summaryTail(t), nil, "SEARCH s USING INDEX sqlite_autoindex_job_skills_1 (job_id=?)"},
	} {
		if q.args == nil {
			q.args = summaryArgs
		}
		rows, err := s.r.Query(`EXPLAIN QUERY PLAN `+q.sql, q.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		joined := strings.Join(plan, "\n")
		if !strings.Contains(joined, q.index) || strings.Contains(joined, "TEMP B-TREE FOR ORDER BY") ||
			strings.Contains(joined, "SCAN s") || strings.Contains(joined, "SCAN c") || strings.Count(joined, "job_skills") > 1 {
			t.Errorf("%s plan = %q, want %s without a sort", name, plan, q.index)
		}
	}
}

var summaryArgs []any

func summaryTail(t *testing.T) string {
	tail, args, err := jobListQuery("u1", store.JobFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	summaryArgs = args
	return tail
}
