package api

import (
	"net/http"
	"strings"
	"unicode"

	"github.com/owncloud/ocis-agent/backend/internal/skills"
	"github.com/owncloud/ocis-agent/backend/internal/store"
)

// Skills: the premade skills (Deps.Skills) are listed without their bodies,
// and a chat message that starts with /name runs its job with that skill.

// errSkillNotApplicable refuses a known /name that does not fit the
// conversation's selection.
var errSkillNotApplicable = newAPIError(http.StatusBadRequest, "skill_not_applicable")

type skillView struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Accepts     string `json:"accepts"`
	MinItems    int    `json:"min_items"`
	MaxItems    int    `json:"max_items"`
}

type skillsView struct {
	Skills []skillView `json:"skills"`
}

// listSkills is GET /agent-api/v1/skills: every premade skill (name, title,
// description, accepts and item bounds; never the instructions), sorted by
// name. It takes no query parameters and does not need enrolment.
func (s *Server) listSkills(w http.ResponseWriter, r *http.Request) error {
	if _, err := query(r); err != nil {
		return err
	}
	v := skillsView{Skills: []skillView{}}
	for _, sk := range s.d.Skills.List() {
		v.Skills = append(v.Skills, skillView{
			Name: sk.Name, Title: sk.Title, Description: sk.Description, Accepts: sk.Accepts,
			MinItems: sk.MinItems, MaxItems: sk.MaxItems,
		})
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

type cmdKind int

const (
	cmdNone  cmdKind = iota // no skill command: the previous job's skill is inherited
	cmdClear                // a lone "/": no skill for this message
	cmdNamed                // "/name": that skill
)

type skillCommand struct {
	kind cmdKind
	name string
}

// parseSkillCommand reads the skill command at the very start of a
// message: "/" followed by whitespace or the end of the text clears the
// skill; "/name" followed by whitespace, one of , . : ; ! ? or the end,
// where name is a lower-case letter and then lower-case letters, digits and
// hyphens (of any length), may name a skill (jobSkillFor: an unknown name
// is plain text), so "/tidy, the reports folder" names tidy. Anything else
// (a path such as "/etc/passwd", "/Tidy", "/2fa", "/, hi", a leading space)
// is plain text. The message itself stays exactly as sent.
func parseSkillCommand(text string) skillCommand {
	rest, ok := strings.CutPrefix(text, "/")
	if !ok {
		return skillCommand{}
	}
	token := rest
	if i := strings.IndexFunc(rest, endsSkillName); i >= 0 {
		token = rest[:i]
	}
	if token == "" {
		if rest != "" && !unicode.IsSpace([]rune(rest)[0]) {
			return skillCommand{} // "/," and the like
		}
		return skillCommand{kind: cmdClear}
	}
	if token[0] < 'a' || token[0] > 'z' {
		return skillCommand{}
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return skillCommand{}
		}
	}
	return skillCommand{kind: cmdNamed, name: token}
}

// endsSkillName reports whether r ends the name of a /name command.
func endsSkillName(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(",.:;!?", r)
}

// jobSkillFor decides the skill of a message's job inside the send
// transaction, and the user's explicit choice it records (nil for none): a
// known named skill if it fits the conversation's selection
// (errSkillNotApplicable otherwise), none after a lone "/", else (also for
// an unknown /name) the skill of the conversation's newest explicit choice,
// by its CURRENT definition, if the registry still has it and it fits the
// selection. The model's
// switches (skills.use, which file text can steer) never count, and the
// stored tools of an earlier job are never reused.
func (s *Server) jobSkillFor(tx store.Tx, userID string, conv store.Conversation, cmd skillCommand) (store.JobSkill, *string, error) {
	switch cmd.kind {
	case cmdClear:
		none := ""
		return store.JobSkill{}, &none, nil
	case cmdNamed:
		if sk, ok := s.d.Skills.Get(cmd.name); ok {
			if !sk.Applies(conv.Selection()) {
				return store.JobSkill{}, nil, errSkillNotApplicable
			}
			name := sk.Name
			return sk.JobSkill(), &name, nil
		}
	}
	name, ok, err := tx.LastSkillChoice(userID, conv.ID)
	if err != nil || !ok || name == "" {
		return store.JobSkill{}, nil, err
	}
	if sk, ok := s.inheritSkill(name, conv); ok {
		return sk.JobSkill(), nil, nil
	}
	return store.JobSkill{}, nil, nil
}

// inheritSkill is the registry's skill of an inherited choice, if it still
// exists and fits the conversation's selection.
func (s *Server) inheritSkill(name string, conv store.Conversation) (skills.Skill, bool) {
	sk, ok := s.d.Skills.Get(name)
	if !ok || !sk.Applies(conv.Selection()) {
		return skills.Skill{}, false
	}
	return sk, true
}

// inheritable is the conversation view's skill_choice: what jobSkillFor
// would inherit now (the choice in c.SkillChoice).
func (s *Server) inheritable(c store.Conversation) *string {
	switch {
	case c.SkillChoice == nil:
		return nil
	case *c.SkillChoice == "":
		none := ""
		return &none
	}
	if sk, ok := s.inheritSkill(*c.SkillChoice, c); ok {
		name := sk.Name
		return &name
	}
	return nil
}
