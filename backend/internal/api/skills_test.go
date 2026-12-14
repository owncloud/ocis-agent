package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/skills"
	"github.com/owncloud/ocis-agent/backend/internal/store"
)

const skillsPath = "/agent-api/v1/skills"

func apiSkills(t *testing.T) *skills.Registry {
	t.Helper()
	r, err := skills.New(
		skills.Skill{Name: "tidy", Title: "Tidy this folder", Description: "Proposes a cleaner structure.", Accepts: skills.AcceptsFolder,
			MinItems: 1, MaxItems: 1, Tools: []string{"files.list", "files.move"}, Body: "SECRET-BODY tidy"},
		skills.Skill{Name: "compare", Title: "Compare", Description: "Compares two files.", Accepts: skills.AcceptsFiles,
			MinItems: 2, MaxItems: 2, Tools: []string{"files.read_text"}, Body: "SECRET-BODY compare"},
		skills.Skill{Name: "chat", Title: "Chat", Description: "Talks.", Accepts: skills.AcceptsNone, Tools: []string{}, Body: "SECRET-BODY chat"},
	)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newSkillStack(t *testing.T) *stack {
	t.Helper()
	s := newStack(t, func(d *Deps) { d.Skills = apiSkills(t) })
	s.enroll(t, "einstein")
	s.enroll(t, "marie")
	return s
}

func TestListSkills(t *testing.T) {
	s := newSkillStack(t)
	rec := s.as("einstein", http.MethodGet, skillsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /skills = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "SECRET-BODY") {
		t.Fatal("a skill body was returned")
	}
	var v skillsView
	strictDecode(t, rec.Body.String(), &v)
	want := []skillView{
		{Name: "chat", Title: "Chat", Description: "Talks.", Accepts: "none", MinItems: 0, MaxItems: 0},
		{Name: "compare", Title: "Compare", Description: "Compares two files.", Accepts: "files", MinItems: 2, MaxItems: 2},
		{Name: "tidy", Title: "Tidy this folder", Description: "Proposes a cleaner structure.", Accepts: "folder", MinItems: 1, MaxItems: 1},
	}
	if !slices.Equal(v.Skills, want) {
		t.Errorf("skills = %+v", v.Skills)
	}
	wantError(t, s.as("einstein", http.MethodGet, skillsPath+"?limit=1", ""), http.StatusBadRequest, "invalid_request")

	// without a registry the list is empty, not null
	e := newStack(t)
	rec = e.as("einstein", http.MethodGet, skillsPath, "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"skills":[]}` {
		t.Errorf("no registry: %d %s", rec.Code, rec.Body.String())
	}
}

func TestParseSkillCommand(t *testing.T) {
	for text, want := range map[string]skillCommand{
		"/tidy":                       {kind: cmdNamed, name: "tidy"},
		"/tidy keep pdfs together":    {kind: cmdNamed, name: "tidy"},
		"/tidy\nkeep":                 {kind: cmdNamed, name: "tidy"},
		"/tidy\tkeep":                 {kind: cmdNamed, name: "tidy"},
		"/x-2":                        {kind: cmdNamed, name: "x-2"},
		"/" + strings.Repeat("a", 40): {kind: cmdNamed, name: strings.Repeat("a", 40)},
		"/":                           {kind: cmdClear},
		"/ keep going":                {kind: cmdClear},
		"/\nkeep":                     {kind: cmdClear},
		"tidy":                        {kind: cmdNone},
		" /tidy":                      {kind: cmdNone},
		"/etc/passwd is odd":          {kind: cmdNone},
		"/Tidy":                       {kind: cmdNone},
		"/tidy, the reports folder":   {kind: cmdNamed, name: "tidy"},
		"/tidy,":                      {kind: cmdNamed, name: "tidy"},
		"/tidy.":                      {kind: cmdNamed, name: "tidy"},
		"/tidy: now":                  {kind: cmdNamed, name: "tidy"},
		"/tidy; then":                 {kind: cmdNamed, name: "tidy"},
		"/tidy!":                      {kind: cmdNamed, name: "tidy"},
		"/tidy?":                      {kind: cmdNamed, name: "tidy"},
		"/tidy-up":                    {kind: cmdNamed, name: "tidy-up"},
		"/tidy/x":                     {kind: cmdNone},
		"/tidy's folder":              {kind: cmdNone},
		"/, hi":                       {kind: cmdNone},
		"/.":                          {kind: cmdNone},
		"/2fa":                        {kind: cmdNone},
		"//":                          {kind: cmdNone},
		"please /tidy":                {kind: cmdNone},
	} {
		if got := parseSkillCommand(text); got != want {
			t.Errorf("%q: %+v, want %+v", text, got, want)
		}
	}
}

func (s *stack) folderConv(t *testing.T) string {
	t.Helper()
	s.fake.PutFile(einsteinDrive, "/Downloads/x.bin", []byte("x"))
	return s.newConv(t, "einstein", contextBody("/Downloads")).ID
}

func TestSendWithASkillStoresItOnTheJobAndKeepsTheGoal(t *testing.T) {
	s := newSkillStack(t)
	conv := s.folderConv(t)
	const text = "/tidy keep pdfs together"
	v := s.send(t, "einstein", conv, text)
	j := s.getStoredJob(t, einsteinID, v.Job.ID)
	if j.Goal != text || j.Skill != "tidy" || !slices.Equal(j.Tools, []string{"files.list", "files.move"}) {
		t.Errorf("job = goal %q skill %+v", j.Goal, j.JobSkill)
	}
	if v.Message.Content != text || v.Job.Skill != "tidy" || v.Message.Job.Skill != "tidy" {
		t.Errorf("view = %+v", v)
	}
	msgs := s.auditKind(t, einsteinID, audit.KindChatMessage)
	if len(msgs) != 1 || msgs[0].Detail != "job="+j.ID+" skill=tidy" {
		t.Errorf("chat_message = %+v", msgs)
	}
	used := s.auditKind(t, einsteinID, audit.KindSkillUsed)
	if len(used) != 1 || used[0].Outcome != "explicit" || used[0].Detail != "skill=tidy" || used[0].JobID != j.ID {
		t.Errorf("skill_used = %+v", used)
	}
	// the job lists show it
	rec := s.as("einstein", http.MethodGet, "/agent-api/v1/jobs/"+j.ID, "")
	if !strings.Contains(rec.Body.String(), `"skill":"tidy"`) {
		t.Errorf("job view = %s", rec.Body.String())
	}
}

func TestSendRefusesSkillsThatDoNotFit(t *testing.T) {
	s := newSkillStack(t)
	folder := s.folderConv(t)
	plain := s.newConv(t, "einstein", "{}").ID
	for _, c := range []struct{ conv, text, code string }{
		{folder, "/compare", "skill_not_applicable"},
		{folder, "/chat", "skill_not_applicable"},
		{plain, "/tidy", "skill_not_applicable"},
	} {
		rec := s.as("einstein", http.MethodPost, convPath+"/"+c.conv+"/messages", msgBody(c.text))
		wantError(t, rec, http.StatusBadRequest, c.code)
	}
	if n := s.liveChatJobs(t, einsteinID); n != 0 {
		t.Errorf("%d jobs were inserted", n)
	}
	if n := len(s.auditKind(t, einsteinID, audit.KindChatMessage)); n != 0 {
		t.Errorf("%d chat_message events", n)
	}
	// a plain conversation takes a skill that accepts none
	v := s.send(t, "einstein", plain, "/chat hi")
	if j := s.getStoredJob(t, einsteinID, v.Job.ID); j.Skill != "chat" || j.Tools == nil || len(j.Tools) != 0 || j.Origin != store.SkillExplicit {
		t.Errorf("job skill = %+v", j.JobSkill)
	}
}

// An unknown /name is plain text: "/tmp is full, why?" can be sent, as it
// is, and it inherits like any plain message.
func TestAnUnknownSlashNameIsAPlainMessage(t *testing.T) {
	s := newSkillStack(t)
	folder := s.folderConv(t)
	for _, text := range []string{"/tmp is full, why?", "/wipe everything", "/" + strings.Repeat("a", 40)} {
		v := s.send(t, "einstein", folder, text)
		if j := s.getStoredJob(t, einsteinID, v.Job.ID); j.Goal != text || j.Skill != "" || j.Tools != nil {
			t.Errorf("%q: job = %q %+v", text, j.Goal, j.JobSkill)
		}
		s.endJob(t, v.Job.ID)
	}
	first := s.send(t, "einstein", folder, "/tidy")
	s.endJob(t, first.Job.ID)
	v := s.send(t, "einstein", folder, "/tmp is full, why?")
	if j := s.getStoredJob(t, einsteinID, v.Job.ID); j.Skill != "tidy" || j.Origin != store.SkillExplicit {
		t.Errorf("after /tidy: %+v", j.JobSkill)
	}
	if n := len(s.auditKind(t, einsteinID, audit.KindSkillUsed)); n != 1 {
		t.Errorf("%d skill_used events", n)
	}
}

// A refused send uses the 1 s cooldown like every send.
func TestARefusedSkillUsesTheCooldown(t *testing.T) {
	s := newSkillStack(t)
	s.srv.messages.every = messageCooldown
	plain := s.newConv(t, "einstein", "{}").ID
	wantError(t, s.as("einstein", http.MethodPost, convPath+"/"+plain+"/messages", msgBody("/tidy")), http.StatusBadRequest, "skill_not_applicable")
	wantError(t, s.as("einstein", http.MethodPost, convPath+"/"+plain+"/messages", msgBody("hi")), http.StatusTooManyRequests, "rate_limited")
	s.fake.Advance(time.Second)
	s.send(t, "einstein", plain, "hi")
}

// A follow-up without /name inherits the skill (and the narrowed tools) of
// the conversation's previous job; a leading "/" clears it for that
// message; a later message inherits nothing then.
func TestFollowUpsInheritTheUsersNewestChoice(t *testing.T) {
	s := newSkillStack(t)
	conv := s.folderConv(t)
	first := s.send(t, "einstein", conv, "/tidy")
	if c := first.Job.SkillExplicit; c == nil || *c != "tidy" {
		t.Errorf("sent choice = %v", c)
	}
	if c := first.Message.Job.SkillExplicit; c == nil || *c != "tidy" {
		t.Errorf("message choice = %v", c)
	}
	// the model switched to another skill: the user's choice still counts
	s.narrowJob(t, first.Job.ID, "chat", []string{})

	second := s.send(t, "einstein", conv, "keep the pdfs together")
	j := s.getStoredJob(t, einsteinID, second.Job.ID)
	if j.Goal != "keep the pdfs together" || j.Skill != "tidy" || !slices.Equal(j.Tools, []string{"files.list", "files.move"}) || j.Origin != store.SkillExplicit || j.Choice != nil {
		t.Errorf("inherited = %q %+v %v", j.Goal, j.JobSkill, j.Choice)
	}
	if second.Job.Skill != "tidy" || second.Job.SkillExplicit != nil || second.Message.Job.SkillExplicit != nil {
		t.Errorf("view = %+v", second.Job)
	}
	msgs := s.auditKind(t, einsteinID, audit.KindChatMessage)
	if d := msgs[len(msgs)-1].Detail; d != "job="+j.ID+" skill=tidy" {
		t.Errorf("chat_message detail = %q", d)
	}
	if n := len(s.auditKind(t, einsteinID, audit.KindSkillUsed)); n != 1 {
		t.Errorf("%d skill_used events, want only the explicit one", n)
	}
	// the views: skill is the job's (switched) skill, skill_explicit the
	// user's choice (null for a plain message)
	for _, c := range []struct {
		id, skill, choice string
	}{{first.Job.ID, `"skill":"chat"`, `"skill_explicit":"tidy"`}, {second.Job.ID, `"skill":"tidy"`, `"skill_explicit":null`}} {
		body := s.as("einstein", http.MethodGet, "/agent-api/v1/jobs/"+c.id, "").Body.String()
		if !strings.Contains(body, c.skill) || !strings.Contains(body, c.choice) {
			t.Errorf("job view = %s", body)
		}
	}
	list := s.as("einstein", http.MethodGet, "/agent-api/v1/jobs", "").Body.String()
	if !strings.Contains(list, `"skill":"chat","skill_explicit":"tidy"`) || !strings.Contains(list, `"skill":"tidy","skill_explicit":null`) {
		t.Errorf("job list = %s", list)
	}
	msgList := s.as("einstein", http.MethodGet, convPath+"/"+conv+"/messages", "").Body.String()
	if !strings.Contains(msgList, `"skill":"chat","skill_explicit":"tidy"`) || !strings.Contains(msgList, `"skill":"tidy","skill_explicit":null`) {
		t.Errorf("messages = %s", msgList)
	}
	s.endJob(t, second.Job.ID)

	// the skill's current definition, not the stored tools
	s.srv.d.Skills = mustRegistry(t, skills.Skill{Name: "tidy", Title: "Tidy", Description: "d", Accepts: skills.AcceptsFolder,
		MinItems: 1, MaxItems: 1, Tools: []string{"files.list", "files.stat"}, Body: "b"})
	third := s.send(t, "einstein", conv, "go on")
	if j := s.getStoredJob(t, einsteinID, third.Job.ID); j.Skill != "tidy" || !slices.Equal(j.Tools, []string{"files.list", "files.stat"}) || j.Origin != store.SkillExplicit {
		t.Errorf("after a registry change = %+v", j.JobSkill)
	}
	s.endJob(t, third.Job.ID)
	// a chosen skill the registry no longer has gives nothing
	s.srv.d.Skills = mustRegistry(t)
	if j := s.getStoredJob(t, einsteinID, s.send(t, "einstein", conv, "go on").Job.ID); j.Skill != "" || j.Tools != nil {
		t.Errorf("inherited a removed skill: %+v", j.JobSkill)
	}
}

func TestALoneSlashIsAChoiceOfNoSkill(t *testing.T) {
	s := newSkillStack(t)
	conv := s.folderConv(t)
	s.endJob(t, s.send(t, "einstein", conv, "/tidy").Job.ID)
	cleared := s.send(t, "einstein", conv, "/ just answer")
	if j := s.getStoredJob(t, einsteinID, cleared.Job.ID); j.Goal != "/ just answer" || j.Skill != "" || j.Tools != nil {
		t.Errorf("cleared = %q %+v", j.Goal, j.JobSkill)
	}
	if c := cleared.Job.SkillExplicit; c == nil || *c != "" {
		t.Errorf("a lone slash = %v", c)
	}
	body := s.as("einstein", http.MethodGet, "/agent-api/v1/jobs/"+cleared.Job.ID, "").Body.String()
	if !strings.Contains(body, `"skill":"","skill_explicit":""`) {
		t.Errorf("job view = %s", body)
	}
	s.endJob(t, cleared.Job.ID)
	if j := s.getStoredJob(t, einsteinID, s.send(t, "einstein", conv, "and now?").Job.ID); j.Skill != "" || j.Tools != nil {
		t.Errorf("after the clear = %+v", j.JobSkill)
	}
	// another conversation inherits nothing
	s.fake.Advance(time.Second) // the selection cooldown
	other := s.newConv(t, "einstein", contextBody("/Downloads")).ID
	if j := s.getStoredJob(t, einsteinID, s.send(t, "einstein", other, "hi").Job.ID); j.Skill != "" {
		t.Errorf("other conversation = %+v", j.JobSkill)
	}
}

func TestTheModelsChoiceIsNeverInherited(t *testing.T) {
	s := newSkillStack(t)
	conv := s.folderConv(t)
	first := s.send(t, "einstein", conv, "what is this?")
	s.narrowJob(t, first.Job.ID, "tidy", []string{"files.list"})
	if j := s.getStoredJob(t, einsteinID, first.Job.ID); j.Skill != "tidy" || j.Origin != store.SkillModel {
		t.Fatalf("first = %+v", j.JobSkill)
	}
	second := s.send(t, "einstein", conv, "go on")
	if j := s.getStoredJob(t, einsteinID, second.Job.ID); j.Skill != "" || j.Tools != nil {
		t.Errorf("inherited the model's choice: %+v", j.JobSkill)
	}
	// nor is a skill row written behind the API's back without a choice
	s.endJob(t, second.Job.ID)
	var direct string
	if err := s.st.InTx(bg, func(tx store.Tx) error {
		j, err := tx.InsertJob(store.Job{UserID: einsteinID, TriggerKind: store.TriggerChat, TriggerRef: conv, Goal: "x",
			JobSkill: store.JobSkill{Skill: "tidy", Tools: []string{"files.list"}, Origin: store.SkillExplicit}})
		direct = j.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.fake.Advance(time.Second)
	s.endJob(t, direct)
	if j := s.getStoredJob(t, einsteinID, s.send(t, "einstein", conv, "go on").Job.ID); j.Skill != "" {
		t.Errorf("inherited a job without a choice: %+v", j.JobSkill)
	}
}

func mustRegistry(t *testing.T, sk ...skills.Skill) *skills.Registry {
	t.Helper()
	r, err := skills.New(sk...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// endJob claims the job and ends it, so the live chat cap never fills.
func (s *stack) endJob(t *testing.T, id string) {
	t.Helper()
	if err := s.st.InTx(bg, func(tx store.Tx) error {
		c, ok, err := tx.ClaimNextJob("w1", time.Minute)
		if err != nil || !ok || c.Job.ID != id {
			t.Fatalf("claim = %+v %v %v", c.Job.ID, ok, err)
		}
		_, err = tx.ReleaseJob(c, store.JobSucceeded, nil, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// narrowJob claims the job and narrows it with skills.use like the runner
// does, then ends it.
func (s *stack) narrowJob(t *testing.T, id, skill string, tools []string) {
	t.Helper()
	if err := s.st.InTx(bg, func(tx store.Tx) error {
		c, ok, err := tx.ClaimNextJob("w1", time.Minute)
		if err != nil || !ok || c.Job.ID != id {
			t.Fatalf("claim = %+v %v %v", c.Job.ID, ok, err)
		}
		if _, err := tx.NarrowJobSkill(einsteinID, id, skill, tools, c.Fence); err != nil {
			return err
		}
		_, err = tx.ReleaseJob(c, store.JobSucceeded, nil, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Unenrolling deletes the user's jobs together with their skill rows and
// choices (the triggers that keep a skill row only refuse it while its job
// exists).
func TestUnenrollWithSkilledJobs(t *testing.T) {
	s := newSkillStack(t)
	conv := s.folderConv(t)
	first := s.send(t, "einstein", conv, "/tidy")
	s.narrowJob(t, first.Job.ID, "chat", []string{})
	s.send(t, "einstein", conv, "go on")
	s.fake.Advance(time.Second)
	if rec := s.as("einstein", http.MethodPost, "/agent-api/v1/unenroll", "{}"); rec.Code != http.StatusNoContent {
		t.Fatalf("unenroll = %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := s.user(t, einsteinID); ok {
		t.Fatal("the user is still enrolled")
	}
	if err := s.st.View(bg, func(tx store.Tx) error {
		if _, err := tx.GetJob(einsteinID, first.Job.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("job after unenroll: %v", err)
		}
		if _, ok, err := tx.LastSkillChoice(einsteinID, conv); ok || err != nil {
			t.Errorf("choice after unenroll: %v %v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A chosen skill is inherited only while it fits the conversation's
// selection (the registry may have changed what it accepts).
func TestAnInheritedSkillMustStillFit(t *testing.T) {
	s := newSkillStack(t)
	conv := s.folderConv(t)
	s.endJob(t, s.send(t, "einstein", conv, "/tidy").Job.ID)
	s.srv.d.Skills = mustRegistry(t, skills.Skill{Name: "tidy", Title: "Tidy", Description: "d", Accepts: skills.AcceptsFiles,
		MinItems: 2, MaxItems: 2, Tools: []string{"files.list"}, Body: "b"})
	if j := s.getStoredJob(t, einsteinID, s.send(t, "einstein", conv, "go on").Job.ID); j.Skill != "" || j.Tools != nil {
		t.Errorf("inherited a skill that no longer fits: %+v", j.JobSkill)
	}
	if c := s.conversationChoice(t, conv); c != "null" {
		t.Errorf("skill_choice = %s", c)
	}
}

// The conversation view names the choice a plain follow-up would inherit
// now.
func TestTheConversationViewCarriesTheInheritableChoice(t *testing.T) {
	s := newSkillStack(t)
	conv := s.folderConv(t)
	if c := s.conversationChoice(t, conv); c != "null" || s.conversationField(t, conv, "skill_bound") != "false" {
		t.Errorf("new conversation: %s", c)
	}
	first := s.send(t, "einstein", conv, "/tidy")
	if c := s.conversationChoice(t, conv); c != `"tidy"` || s.conversationField(t, conv, "skill_bound") != "true" {
		t.Errorf("after /tidy: %s", c)
	}
	// the model's switch does not change it
	s.narrowJob(t, first.Job.ID, "chat", []string{})
	if c := s.conversationChoice(t, conv); c != `"tidy"` {
		t.Errorf("after a switch: %s", c)
	}
	// the list and the rename carry it too
	if body := s.as("einstein", http.MethodGet, convPath, "").Body.String(); !strings.Contains(body, `"skill_choice":"tidy"`) {
		t.Errorf("list = %s", body)
	}
	if rec := s.as("einstein", http.MethodPut, convPath+"/"+conv, `{"title":"t"}`); !strings.Contains(rec.Body.String(), `"skill_choice":"tidy"`) {
		t.Errorf("rename = %d %s", rec.Code, rec.Body.String())
	}
	s.fake.Advance(time.Second)
	s.endJob(t, s.send(t, "einstein", conv, "/").Job.ID)
	if c := s.conversationChoice(t, conv); c != `""` {
		t.Errorf("after a lone slash: %s", c)
	}
	s.fake.Advance(time.Second)
	s.send(t, "einstein", conv, "/tidy again")
	s.srv.d.Skills = mustRegistry(t)
	// nothing to inherit, but the user's choice still binds the jobs
	if c := s.conversationChoice(t, conv); c != "null" || s.conversationField(t, conv, "skill_bound") != "true" {
		t.Errorf("removed skill: %s", c)
	}
}

// conversationChoice is the raw skill_choice of GET /conversations/{id}.
func (s *stack) conversationChoice(t *testing.T, conv string) string {
	t.Helper()
	return s.conversationField(t, conv, "skill_choice")
}

// conversationField is a raw field of GET /conversations/{id}.
func (s *stack) conversationField(t *testing.T, conv, field string) string {
	t.Helper()
	rec := s.as("einstein", http.MethodGet, convPath+"/"+conv, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d %s", rec.Code, rec.Body.String())
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	v, ok := m[field]
	if !ok {
		t.Fatalf("no %s in %s", field, rec.Body.String())
	}
	return string(v)
}
