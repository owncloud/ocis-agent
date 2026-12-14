package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/owncloud/ocis-agent/backend/internal/approvals"
	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/llm"
	"github.com/owncloud/ocis-agent/backend/internal/skills"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// Fixed texts of skills.use.
const (
	skillsNotHereText  = "Skills are not available in this job."
	unknownSkillText   = "There is no skill with this name."
	skillNotFitText    = "This skill does not fit the items of this conversation."
	skillsHeader       = "\n\nSkills you can switch to with skills.use when the user's request matches one. After the switch, only the skill's tools are available:"
	activeSkillHeader  = "\n\nThe skill %q (%s) is active. Follow its instructions:\n"
	skillActivatedText = "The skill %q is active. From now on only these tools are available: %s."
	skillNoToolsText   = "The skill %q is active, but none of its tools are available in this job, so from now on there are no tools."
	skillRemovedText   = " These tools of the skill are not available in this job: %s."
	skillBodyText      = " Its instructions:\n"
	skillAlreadyText   = "The skill %q is already active; nothing changed. Its instructions:\n"
	skillBoundText     = "The user chose the skill for this conversation, so it cannot be switched."
	// skillSwitchRemovedText answers (and is the policy_denied detail of) a
	// call collected in a turn whose skills.use then removed its tool.
	skillSwitchRemovedText = "The skill chosen in this turn does not include this tool, so the call was not made."
	maxSkillListEntries    = 50
)

// jobContext is what a turn reads about its job from the database: the
// allowed tools (a skills.use earlier in this run may have narrowed them),
// for a chat job its conversation (nil without one), and whether the
// user's choice binds the job.
type jobContext struct {
	skill store.JobSkill
	conv  *store.Conversation
	// bound: the skill comes from the user (the job's own /name or lone
	// "/", a skill inherited from their choice, or any explicit choice in
	// the conversation up to the job's creation, so it is fixed per job),
	// so skills.use is neither offered nor honoured and file text can never
	// replace the playbook the user picked
	bound bool
}

func (jc jobContext) items() []store.ContextItem {
	if jc.conv == nil {
		return nil
	}
	return jc.conv.Context
}

// jobContext reads the job's skill and, for a chat job, its conversation
// (a deleted one is tolerated) in one read transaction.
func (r *Runner) jobContext(ctx context.Context, j store.Job) (jobContext, error) {
	var jc jobContext
	err := r.d.Store.View(ctx, func(tx store.Tx) error {
		var err error
		if jc.skill, err = tx.GetJobSkill(j.UserID, j.ID); err != nil {
			return err
		}
		if !isChat(j) {
			return nil
		}
		c, err := tx.GetConversation(j.UserID, j.TriggerRef)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return err
		}
		jc.conv = &c
		// the binding as of the job's creation: a choice sent later binds
		// only later jobs
		_, chosen, err := tx.SkillChoiceAsOf(j.UserID, j.TriggerRef, j.CreatedAt)
		jc.bound = chosen
		return err
	})
	jc.bound = jc.bound || j.Choice != nil || jc.skill.Origin == store.SkillExplicit
	if err != nil {
		return jobContext{}, fmt.Errorf("agent: read the job's context: %w", err)
	}
	return jc, nil
}

// applicable lists the skills the job may switch to, exactly the ones the
// system message lists (at most maxSkillListEntries): only chat jobs with a
// conversation and no choice of the user have any.
func (r *Runner) applicable(jc jobContext) []skills.Skill {
	if jc.conv == nil || jc.bound {
		return nil
	}
	list := r.d.Skills.Applicable(jc.conv.Selection())
	if len(list) > maxSkillListEntries {
		list = list[:maxSkillListEntries]
	}
	return list
}

// specs are the tool specs of the turn: the registry's tools the job's
// skill allows, plus skills.use when a skill fits the conversation. A job
// whose set became empty keeps the specs of the tools its transcript
// already used (a call whose result was not a denial, so a tool the job
// never had is not offered), so a provider gets a request consistent with
// the transcript; the gate still denies every call to them.
func (r *Runner) jobSpecs(jc jobContext, transcript []llm.Message) []llm.ToolSpec {
	called := map[string]bool{}
	if jc.skill.Restricted() && len(jc.skill.Tools) == 0 {
		names := map[string]string{}
		for _, m := range transcript {
			for _, c := range m.ToolCalls {
				names[c.ID] = c.Name
			}
			if name, ok := names[m.ToolCallID]; ok && m.Role == llm.RoleTool &&
				!strings.HasPrefix(m.Content, "Tool result ("+name+"): denied") {
				called[name] = true
			}
		}
	}
	var out []llm.ToolSpec
	for _, s := range r.specs {
		if jc.skill.Allows(s.Name) || called[s.Name] {
			out = append(out, s)
		}
	}
	if len(r.applicable(jc)) > 0 {
		name, desc, schema := skills.UseSpec()
		out = append(out, llm.ToolSpec{Name: name, Description: desc, Schema: schema})
	}
	return out
}

// skillText is the trusted part of the system message about skills: the
// skills that fit (name and description, ours) and the active skill's
// instructions. A stored skill that no longer exists has no instructions
// (its stored tools still apply).
func (r *Runner) skillText(jc jobContext) string {
	var sb strings.Builder
	if list := r.applicable(jc); len(list) > 0 {
		sb.WriteString(skillsHeader)
		for _, s := range list {
			sb.WriteString("\n- " + s.Name + ": " + s.Description)
		}
	}
	if s, ok := r.d.Skills.Get(jc.skill.Skill); ok && jc.skill.Skill != "" {
		sb.WriteString(fmt.Sprintf(activeSkillHeader, s.Name, s.Title) + s.Body)
	}
	return sb.String()
}

// useSkill resolves a skills.use call: in a chat job with a conversation,
// for a skill that fits its selection, the job's skill and tools are
// narrowed (intersected, never widened) in the fenced transaction that
// records the result, with a skill_used audit event; the result is the
// skill's instructions. Choosing the skill that is already active with
// nothing to narrow changes nothing and records no event (the result says
// so). The expected result is computed from the skill read just before:
// only this runner, holding the lease and running one call at a time,
// narrows the job. Everything else is a denial.
func (r *Runner) useSkill(ctx context.Context, claim store.Claim, env tools.Env, cp *Checkpoint, c llm.ToolCall) (bool, error) {
	if stop, err := r.toolCheck(ctx, claim, &env); stop || err != nil {
		return true, err
	}
	name, err := skills.ParseUse(c.Arguments)
	// every call counts towards the loop limit, refused ones too (the key
	// of a malformed one is its raw arguments)
	key := c.Name + "\x00" + name
	if err != nil {
		key = c.Name + "\x00\x00" + c.Arguments
	}
	if cp.NoteCall(c.ID, key) >= loopLimit {
		return true, r.fail(ctx, claim, ReasonLoop)
	}
	if err != nil {
		return r.deny(ctx, claim, cp, c, err.Error())
	}
	jc, err := r.jobContext(ctx, claim.Job)
	if err != nil {
		return true, err
	}
	if jc.conv == nil {
		return r.deny(ctx, claim, cp, c, skillsNotHereText)
	}
	if jc.bound {
		return r.deny(ctx, claim, cp, c, skillBoundText)
	}
	s, ok := r.d.Skills.Get(name)
	if !ok {
		return r.deny(ctx, claim, cp, c, unknownSkillText)
	}
	// only a skill the model was shown (applicable: fitting the selection,
	// within the listed cap)
	if !slices.ContainsFunc(r.applicable(jc), func(a skills.Skill) bool { return a.Name == s.Name }) {
		return r.deny(ctx, claim, cp, c, skillNotFitText)
	}
	js := s.JobSkill()
	if cur := jc.skill; cur.Restricted() && cur.Skill == js.Skill && slices.Equal(cur.Tools, store.Intersect(cur.Tools, js.Tools)) {
		text := "Tool result (" + store.SkillsUseTool + "): done\n" + fmt.Sprintf(skillAlreadyText, s.Name) + s.Body
		step := store.JobStep{JobID: claim.Job.ID, Kind: "tool", Tool: c.Name, CallID: c.ID, Status: "done", Summary: "skill=" + s.Name + " unchanged"}
		return r.record(ctx, claim, cp, c.ID, text, &step, nil)
	}
	step := store.JobStep{JobID: claim.Job.ID, Kind: "tool", Tool: c.Name, CallID: c.ID, Status: "done", Summary: "skill=" + s.Name}
	ev := audit.Event{Kind: audit.KindSkillUsed, Outcome: "model", Detail: "skill=" + s.Name}
	return r.recordWith(ctx, claim, cp, c.ID, "", &step, []audit.Event{ev}, func(tx store.Tx) (string, error) {
		got, err := tx.NarrowJobSkill(claim.Job.UserID, claim.Job.ID, js.Skill, js.Tools, claim.Fence)
		if err != nil {
			return "", err
		}
		return activatedText(s, got.Tools), nil
	})
}

// activatedText is the result of a switch, from the tools the job has
// after it (what NarrowJobSkill stored): it names them and the skill's
// tools the job no longer has.
func activatedText(s skills.Skill, have []string) string {
	text := "Tool result (" + store.SkillsUseTool + "): done\n"
	if len(have) == 0 {
		text += fmt.Sprintf(skillNoToolsText, s.Name)
	} else {
		text += fmt.Sprintf(skillActivatedText, s.Name, strings.Join(have, ", "))
	}
	var gone []string
	for _, t := range s.Tools {
		if !slices.Contains(have, t) {
			gone = append(gone, t)
		}
	}
	if len(gone) > 0 && len(have) > 0 {
		slices.Sort(gone)
		text += fmt.Sprintf(skillRemovedText, strings.Join(gone, ", "))
	}
	return text + skillBodyText + s.Body
}

// allowedPending denies the collected calls whose tools the job's skill no
// longer allows (a skills.use later in the same turn narrowed it), telling
// the model the switch removed the tool, and returns the rest.
func (r *Runner) allowedPending(ctx context.Context, claim store.Claim, cp *Checkpoint, pending []approvals.Pending) ([]approvals.Pending, bool, error) {
	jc, err := r.jobContext(ctx, claim.Job)
	if err != nil {
		return nil, true, err
	}
	var out []approvals.Pending
	for _, p := range pending {
		if jc.skill.Allows(p.Call.Tool) {
			out = append(out, p)
			continue
		}
		if stop, err := r.deny(ctx, claim, cp, llm.ToolCall{ID: p.Call.ID, Name: p.Call.Tool}, skillSwitchRemovedText); stop || err != nil {
			return nil, true, err
		}
	}
	return out, false, nil
}
