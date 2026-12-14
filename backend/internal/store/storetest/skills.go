package storetest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

func init() { register("JobSkills", runJobSkills) }

func addSkillJob(t *testing.T, st store.Store, user, conv string, sk store.JobSkill) store.Job {
	t.Helper()
	return addChoiceJob(t, st, user, conv, nil, sk)
}

func addChoiceJob(t *testing.T, st store.Store, user, conv string, choice *string, sk store.JobSkill) store.Job {
	t.Helper()
	var j store.Job
	mustTx(t, st, func(tx store.Tx) error {
		var err error
		j, err = tx.InsertJob(store.Job{UserID: user, TriggerKind: store.TriggerChat, TriggerRef: conv, Goal: "g", JobSkill: sk, Choice: choice})
		return err
	})
	return j
}

func jobSkill(t *testing.T, st store.Store, user, job string) store.JobSkill {
	t.Helper()
	var sk store.JobSkill
	if err := viewErr(st, func(tx store.Tx) error {
		var err error
		sk, err = tx.GetJobSkill(user, job)
		return err
	}); err != nil {
		t.Fatalf("GetJobSkill: %v", err)
	}
	return sk
}

func narrow(st store.Store, user, job, skill string, tools []string, fence int64) (store.JobSkill, error) {
	var sk store.JobSkill
	err := txErr(st, func(tx store.Tx) error {
		var err error
		sk, err = tx.NarrowJobSkill(user, job, skill, tools, fence)
		return err
	})
	return sk, err
}

func sameSkill(a, b store.JobSkill) bool {
	return a.Skill == b.Skill && a.Origin == b.Origin && (a.Tools == nil) == (b.Tools == nil) && slices.Equal(a.Tools, b.Tools)
}

func runJobSkills(t *testing.T, f Factory) {
	t.Run("a job without a skill allows every tool", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		j := addJob(t, st, "u1", "g")
		if j.Skill != "" || j.Tools != nil {
			t.Fatalf("inserted skill = %+v", j.JobSkill)
		}
		sk := jobSkill(t, st, "u1", j.ID)
		if sk.Skill != "" || sk.Tools != nil || !sk.Allows("files.delete") {
			t.Fatalf("skill = %+v", sk)
		}
	})

	t.Run("the skill and its sorted tools are stored and returned everywhere", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		in := store.JobSkill{Skill: "tidy", Tools: []string{"files.stat", "files.list"}, Origin: store.SkillExplicit}
		j := addSkillJob(t, st, "u1", "", in)
		want := store.JobSkill{Skill: "tidy", Tools: []string{"files.list", "files.stat"}, Origin: store.SkillExplicit}
		if !sameSkill(j.JobSkill, want) {
			t.Errorf("inserted = %+v", j.JobSkill)
		}
		if got := getJob(t, st, "u1", j.ID).JobSkill; !sameSkill(got, want) {
			t.Errorf("GetJob = %+v", got)
		}
		if got := jobSkill(t, st, "u1", j.ID); !sameSkill(got, want) || !got.Allows("files.list") || got.Allows("files.delete") {
			t.Errorf("GetJobSkill = %+v", got)
		}
		if err := viewErr(st, func(tx store.Tx) error {
			l, err := tx.ListJobSummaries("u1", store.JobFilter{})
			if err != nil || len(l) != 1 || l[0].Skill != "tidy" {
				t.Errorf("summaries = %+v %v", l, err)
			}
			js, err := tx.JobStatuses("u1", []string{j.ID})
			if err != nil || js[j.ID].Skill != "tidy" {
				t.Errorf("statuses = %+v %v", js, err)
			}
			s, err := tx.GetJobStatus("u1", j.ID)
			if err != nil || s.Skill != "tidy" {
				t.Errorf("status = %+v %v", s, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := viewErr(st, func(tx store.Tx) error { _, err := tx.GetJobSkill("u2", j.ID); return err }); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another user's job: %v", err)
		}
	})

	t.Run("an empty tool list is kept apart from no list", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		j := addSkillJob(t, st, "u1", "", store.JobSkill{Skill: "chat-only", Tools: []string{}, Origin: store.SkillExplicit})
		sk := jobSkill(t, st, "u1", j.ID)
		if sk.Skill != "chat-only" || sk.Tools == nil || len(sk.Tools) != 0 || sk.Allows("files.list") {
			t.Errorf("skill = %+v", sk)
		}
	})

	t.Run("invalid skills are refused", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		for name, sk := range map[string]store.JobSkill{
			"tools without a skill":  {Tools: []string{"files.list"}, Origin: store.SkillExplicit},
			"a skill without tools":  {Skill: "tidy", Origin: store.SkillExplicit},
			"no origin":              {Skill: "tidy", Tools: []string{}},
			"an unknown origin":      {Skill: "tidy", Tools: []string{}, Origin: "file"},
			"an origin alone":        {Origin: store.SkillModel},
			"a bad name":             {Skill: "Tidy", Tools: []string{}, Origin: store.SkillExplicit},
			"a long name":            {Skill: "a23456789012345678901234567890123", Tools: []string{}, Origin: store.SkillExplicit},
			"a bad tool name":        {Skill: "tidy", Tools: []string{"files list"}, Origin: store.SkillExplicit},
			"a repeated tool":        {Skill: "tidy", Tools: []string{"files.list", "files.list"}, Origin: store.SkillExplicit},
			"too many tools":         {Skill: "tidy", Tools: manyTools(store.MaxSkillTools + 1), Origin: store.SkillExplicit},
			"the skills tool itself": {Skill: "tidy", Tools: []string{store.SkillsUseTool}, Origin: store.SkillExplicit},
		} {
			err := txErr(st, func(tx store.Tx) error {
				_, err := tx.InsertJob(store.Job{UserID: "u1", TriggerKind: "chat", Goal: "g", JobSkill: sk})
				return err
			})
			if !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: err = %v, want ErrInvalid", name, err)
			}
		}
	})

	t.Run("narrowing intersects and never widens", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		j := addJob(t, st, "u1", "g")
		c := mustClaim(t, st, "w1")
		sk, err := narrow(st, "u1", j.ID, "tidy", []string{"files.stat", "files.list", "memory.read"}, c.Fence)
		want := store.JobSkill{Skill: "tidy", Tools: []string{"files.list", "files.stat", "memory.read"}, Origin: store.SkillModel}
		if err != nil || !sameSkill(sk, want) {
			t.Fatalf("first narrow = %+v %v", sk, err)
		}
		sk, err = narrow(st, "u1", j.ID, "summarize", []string{"files.read_text", "files.list", "files.delete"}, c.Fence)
		want = store.JobSkill{Skill: "summarize", Tools: []string{"files.list"}, Origin: store.SkillModel}
		if err != nil || !sameSkill(sk, want) {
			t.Fatalf("second narrow = %+v %v", sk, err)
		}
		if got := jobSkill(t, st, "u1", j.ID); !sameSkill(got, want) {
			t.Errorf("stored = %+v", got)
		}
		sk, err = narrow(st, "u1", j.ID, "other", []string{"files.delete"}, c.Fence)
		if err != nil || sk.Skill != "other" || sk.Tools == nil || len(sk.Tools) != 0 {
			t.Errorf("disjoint narrow = %+v %v", sk, err)
		}
	})

	t.Run("the model's choice is recorded as such, the user's own skill again changes nothing", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		j := addSkillJob(t, st, "u1", "", store.JobSkill{Skill: "tidy", Tools: []string{"files.list", "files.stat"}, Origin: store.SkillExplicit})
		c := mustClaim(t, st, "w1")
		sk, err := narrow(st, "u1", j.ID, "tidy", []string{"files.stat", "files.list", "files.delete"}, c.Fence)
		if want := (store.JobSkill{Skill: "tidy", Tools: []string{"files.list", "files.stat"}, Origin: store.SkillExplicit}); err != nil || !sameSkill(sk, want) {
			t.Errorf("same skill = %+v %v", sk, err)
		}
		sk, err = narrow(st, "u1", j.ID, "summarize", []string{"files.stat"}, c.Fence)
		if want := (store.JobSkill{Skill: "summarize", Tools: []string{"files.stat"}, Origin: store.SkillModel}); err != nil || !sameSkill(sk, want) || !sameSkill(jobSkill(t, st, "u1", j.ID), want) {
			t.Errorf("switch = %+v %v", sk, err)
		}
		// back to the user's skill: still the model's choice, and narrower
		sk, err = narrow(st, "u1", j.ID, "tidy", []string{"files.list", "files.stat"}, c.Fence)
		if want := (store.JobSkill{Skill: "tidy", Tools: []string{"files.stat"}, Origin: store.SkillModel}); err != nil || !sameSkill(sk, want) {
			t.Errorf("back = %+v %v", sk, err)
		}
	})

	t.Run("a user's deletion takes the skills and choices with the jobs", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		mustUser(t, st, "u2")
		conv := addConv(t, st, "u1", "c")
		j := addChoiceJob(t, st, "u1", conv.ID, ptr("tidy"), store.JobSkill{Skill: "tidy", Tools: []string{"files.list", "files.move"}, Origin: store.SkillExplicit})
		addChoiceJob(t, st, "u1", conv.ID, ptr(""), store.JobSkill{})
		keep := addChoiceJob(t, st, "u2", addConv(t, st, "u2", "c").ID, ptr("tidy"), store.JobSkill{Skill: "tidy", Tools: []string{"files.list"}, Origin: store.SkillExplicit})
		c := mustClaim(t, st, "w1")
		if c.Job.ID != j.ID {
			t.Fatalf("claimed %s", c.Job.ID)
		}
		if _, err := narrow(st, "u1", j.ID, "note", []string{"files.list"}, c.Fence); err != nil {
			t.Fatal(err)
		}
		mustTx(t, st, func(tx store.Tx) error { return tx.DeleteUser("u1") })
		if err := viewErr(st, func(tx store.Tx) error {
			if _, err := tx.GetJob("u1", j.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("job after delete: %v", err)
			}
			if _, ok, err := tx.LastSkillChoice("u1", conv.ID); ok || err != nil {
				t.Errorf("choice after delete: %v %v", ok, err)
			}
			got, err := tx.GetJob("u2", keep.ID)
			if err != nil || got.Choice == nil || *got.Choice != "tidy" {
				t.Errorf("another user's job: %+v %v", got.Choice, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("narrowing is fenced", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		j := addJob(t, st, "u1", "g")
		c := mustClaim(t, st, "w1")
		if _, err := narrow(st, "u1", j.ID, "tidy", []string{"files.list"}, c.Fence+1); !errors.Is(err, store.ErrFenceLost) {
			t.Errorf("wrong fence: %v", err)
		}
		if _, err := narrow(st, "u1", j.ID, "Bad", []string{"files.list"}, c.Fence); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("bad name: %v", err)
		}
		release(t, st, c, store.JobSucceeded)
		if _, err := narrow(st, "u1", j.ID, "tidy", []string{"files.list"}, c.Fence); !errors.Is(err, store.ErrConflict) {
			t.Errorf("ended job: %v", err)
		}
		if got := jobSkill(t, st, "u1", j.ID); got.Skill != "" || got.Tools != nil {
			t.Errorf("a refused narrow changed the job: %+v", got)
		}
	})

	t.Run("the user's explicit choice is kept apart from the job's skill", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		conv := addConv(t, st, "u1", "c")
		chose := addChoiceJob(t, st, "u1", conv.ID, ptr("tidy"), store.JobSkill{Skill: "tidy", Tools: []string{"files.list", "files.move"}, Origin: store.SkillExplicit})
		clear := addChoiceJob(t, st, "u1", conv.ID, ptr(""), store.JobSkill{})
		plain := addSkillJob(t, st, "u1", conv.ID, store.JobSkill{Skill: "tidy", Tools: []string{"files.list"}, Origin: store.SkillExplicit})
		c := mustClaim(t, st, "w1")
		if _, err := narrow(st, "u1", chose.ID, "note", []string{"files.list"}, c.Fence); err != nil {
			t.Fatal(err)
		}
		want := map[string]*string{chose.ID: ptr("tidy"), clear.ID: ptr(""), plain.ID: nil}
		same := func(what string, got, want *string) {
			t.Helper()
			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Errorf("%s: choice %v, want %v", what, show(got), show(want))
			}
		}
		if err := viewErr(st, func(tx store.Tx) error {
			ids := make([]string, 0, len(want))
			for id, w := range want {
				ids = append(ids, id)
				j, err := tx.GetJob("u1", id)
				if err != nil {
					return err
				}
				same("job", j.Choice, w)
				js, err := tx.GetJobStatus("u1", id)
				if err != nil {
					return err
				}
				same("status", js.Choice, w)
			}
			sts, err := tx.JobStatuses("u1", ids)
			if err != nil {
				return err
			}
			for id, w := range want {
				same("statuses", sts[id].Choice, w)
			}
			sums, err := tx.ListJobSummaries("u1", store.JobFilter{Limit: 10})
			if err != nil {
				return err
			}
			for _, j := range sums {
				same("summary", j.Choice, want[j.ID])
			}
			if j, _ := tx.GetJob("u1", chose.ID); j.Skill != "note" {
				t.Errorf("the model's switch is the job's skill: %q", j.Skill)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a choice belongs to a chat job and names its skill", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		conv := addConv(t, st, "u1", "c")
		tidy := store.JobSkill{Skill: "tidy", Tools: []string{"files.list"}, Origin: store.SkillExplicit}
		for name, j := range map[string]store.Job{
			"not chat":         {UserID: "u1", TriggerKind: store.TriggerManual, Goal: "g", Choice: ptr("")},
			"no conversation":  {UserID: "u1", TriggerKind: store.TriggerChat, Goal: "g", Choice: ptr("")},
			"other skill":      {UserID: "u1", TriggerKind: store.TriggerChat, TriggerRef: conv.ID, Goal: "g", Choice: ptr("note"), JobSkill: tidy},
			"clear with skill": {UserID: "u1", TriggerKind: store.TriggerChat, TriggerRef: conv.ID, Goal: "g", Choice: ptr(""), JobSkill: tidy},
			"model origin": {UserID: "u1", TriggerKind: store.TriggerChat, TriggerRef: conv.ID, Goal: "g", Choice: ptr("tidy"),
				JobSkill: store.JobSkill{Skill: "tidy", Tools: []string{"files.list"}, Origin: store.SkillModel}},
		} {
			if err := st.InTx(context.Background(), func(tx store.Tx) error { _, err := tx.InsertJob(j); return err }); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})

	t.Run("the newest explicit choice of a conversation is found", func(t *testing.T) {
		st, clk := open(t, f)
		mustUser(t, st, "u1")
		conv := addConv(t, st, "u1", "c")
		other := addConv(t, st, "u1", "o")
		last := func(user, conv string) (string, bool) {
			t.Helper()
			var skill string
			var ok bool
			if err := viewErr(st, func(tx store.Tx) error {
				var err error
				skill, ok, err = tx.LastSkillChoice(user, conv)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return skill, ok
		}
		if s, ok := last("u1", conv.ID); ok || s != "" {
			t.Errorf("no choice: %q %v", s, ok)
		}
		addChoiceJob(t, st, "u1", conv.ID, ptr("tidy"), store.JobSkill{Skill: "tidy", Tools: []string{"files.list"}, Origin: store.SkillExplicit})
		clk.Advance(1)
		// the same millisecond: the later job still wins
		addChoiceJob(t, st, "u1", conv.ID, ptr("summarize"), store.JobSkill{Skill: "summarize", Tools: []string{"files.read_text"}, Origin: store.SkillExplicit})
		// plain jobs (inherited skill or none) never count
		addSkillJob(t, st, "u1", conv.ID, store.JobSkill{Skill: "summarize", Tools: []string{"files.read_text"}, Origin: store.SkillExplicit})
		addSkillJob(t, st, "u1", conv.ID, store.JobSkill{})
		addChoiceJob(t, st, "u1", other.ID, ptr(""), store.JobSkill{})
		if s, ok := last("u1", conv.ID); !ok || s != "summarize" {
			t.Errorf("last = %q %v", s, ok)
		}
		if s, ok := last("u1", other.ID); !ok || s != "" {
			t.Errorf("a lone slash = %q %v", s, ok)
		}
		if s, ok := last("u2", conv.ID); ok || s != "" {
			t.Errorf("another user = %q %v", s, ok)
		}
		clk.Advance(1)
		addChoiceJob(t, st, "u1", conv.ID, ptr(""), store.JobSkill{})
		if s, ok := last("u1", conv.ID); !ok || s != "" {
			t.Errorf("after a lone slash = %q %v", s, ok)
		}
	})

	t.Run("same-millisecond choices are ordered by insertion, not by job id", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		conv := addConv(t, st, "u1", "c")
		for _, c := range []struct{ id, skill string }{{"zz-first", "tidy"}, {"aa-second", "summarize"}} {
			mustTx(t, st, func(tx store.Tx) error {
				_, err := tx.InsertJob(store.Job{ID: c.id, UserID: "u1", TriggerKind: store.TriggerChat, TriggerRef: conv.ID, Goal: "g",
					JobSkill: store.JobSkill{Skill: c.skill, Tools: []string{"files.list"}, Origin: store.SkillExplicit}, Choice: ptr(c.skill)})
				return err
			})
		}
		if err := viewErr(st, func(tx store.Tx) error {
			s, ok, err := tx.LastSkillChoice("u1", conv.ID)
			if err != nil || !ok || s != "summarize" {
				t.Errorf("last = %q %v %v", s, ok, err)
			}
			c, err := tx.GetConversation("u1", conv.ID)
			if err != nil || c.SkillChoice == nil || *c.SkillChoice != "summarize" {
				t.Errorf("conversation choice = %v %v", show(c.SkillChoice), err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a conversation carries its newest choice", func(t *testing.T) {
		st, clk := open(t, f)
		mustUser(t, st, "u1")
		conv := addConv(t, st, "u1", "c")
		plain := addConv(t, st, "u1", "p")
		addSkillJob(t, st, "u1", plain.ID, store.JobSkill{})
		check := func(want map[string]*string) {
			t.Helper()
			if err := viewErr(st, func(tx store.Tx) error {
				for id, w := range want {
					c, err := tx.GetConversation("u1", id)
					if err != nil {
						return err
					}
					h, err := tx.GetConversationHead("u1", id)
					if err != nil {
						return err
					}
					if show(c.SkillChoice) != show(w) || show(h.SkillChoice) != show(w) {
						t.Errorf("%s: choice %s / head %s, want %s", id, show(c.SkillChoice), show(h.SkillChoice), show(w))
					}
				}
				cs, err := tx.ListConversations("u1", store.ConversationFilter{Limit: 10})
				if err != nil {
					return err
				}
				for _, c := range cs {
					if show(c.SkillChoice) != show(want[c.ID]) {
						t.Errorf("list %s: %s, want %s", c.ID, show(c.SkillChoice), show(want[c.ID]))
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		check(map[string]*string{conv.ID: nil, plain.ID: nil})
		addChoiceJob(t, st, "u1", conv.ID, ptr("tidy"), store.JobSkill{Skill: "tidy", Tools: []string{"files.list"}, Origin: store.SkillExplicit})
		check(map[string]*string{conv.ID: ptr("tidy"), plain.ID: nil})
		clk.Advance(1)
		addChoiceJob(t, st, "u1", conv.ID, ptr(""), store.JobSkill{})
		check(map[string]*string{conv.ID: ptr(""), plain.ID: nil})
	})

	t.Run("deleting a conversation deletes its choices", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		conv := addConv(t, st, "u1", "c")
		j := addChoiceJob(t, st, "u1", conv.ID, ptr("tidy"), store.JobSkill{Skill: "tidy", Tools: []string{"files.list"}, Origin: store.SkillExplicit})
		mustTx(t, st, func(tx store.Tx) error { _, err := tx.DeleteConversation("u1", conv.ID); return err })
		if err := viewErr(st, func(tx store.Tx) error {
			if _, ok, err := tx.LastSkillChoice("u1", conv.ID); ok || err != nil {
				t.Errorf("choice after delete: %v %v", ok, err)
			}
			got, err := tx.GetJob("u1", j.ID)
			if err != nil || got.Choice != nil || got.Skill != "tidy" {
				t.Errorf("the job stays without its choice: %+v %v %v", got.JobSkill, show(got.Choice), err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("the choice as of a time ignores later ones", func(t *testing.T) {
		st, clk := open(t, f)
		mustUser(t, st, "u1")
		conv := addConv(t, st, "u1", "c")
		asOf := func(at time.Time) string {
			t.Helper()
			var out string
			if err := viewErr(st, func(tx store.Tx) error {
				s, ok, err := tx.SkillChoiceAsOf("u1", conv.ID, at)
				out = show(nil)
				if ok {
					out = show(&s)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return out
		}
		plain := addSkillJob(t, st, "u1", conv.ID, store.JobSkill{})
		clk.Advance(time.Second)
		tidy := addChoiceJob(t, st, "u1", conv.ID, ptr("tidy"), store.JobSkill{Skill: "tidy", Tools: []string{"files.list"}, Origin: store.SkillExplicit})
		clk.Advance(time.Second)
		clear := addChoiceJob(t, st, "u1", conv.ID, ptr(""), store.JobSkill{})
		for name, c := range map[string]struct {
			at   time.Time
			want string
		}{
			"before any":   {plain.CreatedAt, "nil"},
			"its own":      {tidy.CreatedAt, `"tidy"`},
			"between":      {tidy.CreatedAt.Add(500 * time.Millisecond), `"tidy"`},
			"the newest":   {clear.CreatedAt, `""`},
			"another user": {clear.CreatedAt, "nil"},
		} {
			got := asOf(c.at)
			if name == "another user" {
				if err := viewErr(st, func(tx store.Tx) error {
					_, ok, err := tx.SkillChoiceAsOf("u2", conv.ID, c.at)
					if ok {
						got = "found"
					} else {
						got = "nil"
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if got != c.want {
				t.Errorf("%s: %s, want %s", name, got, c.want)
			}
		}
	})
}

func ptr[T any](v T) *T { return &v }

func show(p *string) string {
	if p == nil {
		return "nil"
	}
	return "\"" + *p + "\""
}

func manyTools(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "t.x" + string(rune('a'+i/26)) + string(rune('a'+i%26))
	}
	return out
}
