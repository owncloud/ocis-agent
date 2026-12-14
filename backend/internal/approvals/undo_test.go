package approvals

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// claimKind inserts a job with this trigger kind (and skill) and claims it.
func (f *fixture) claimKind(kind string, sk store.JobSkill) store.Claim {
	f.t.Helper()
	var c store.Claim
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		if _, err := tx.InsertJob(store.Job{UserID: userID, TriggerKind: kind, TriggerRef: "01JAPPRVXX0000000000000000", Goal: "g", JobSkill: sk}); err != nil {
			return err
		}
		var ok bool
		var err error
		c, ok, err = tx.ClaimNextJob("w1", 2*time.Minute)
		if err == nil && !ok {
			f.t.Fatal("nothing to claim")
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return c
}

func undoCall(id string, etag string) Call {
	return call(id, tools.UndoTool, fmt.Sprintf(`{"job":"01JAPPRVXX0000000000000000","items":[`+
		`{"id":"u1","ref":"01JAPPRVXX0000000000000000/1","op":"trash","path":"/a.txt","etag":%q}]}`, etag))
}

// files.undo is refused in every job that is not an undo job, also one
// without a skill (which allows every other tool), and an undo job may call
// nothing else.
func TestTheGateRefusesFilesUndoOutsideAnUndoJob(t *testing.T) {
	f := newFixture(t)
	etag := f.fake.PutFile(drive, "/a.txt", []byte("x"))
	for _, kind := range []string{store.TriggerChat, store.TriggerSchedule, store.TriggerFileEvent, store.TriggerManual} {
		c := f.claimKind(kind, store.JobSkill{})
		if d := f.classify(c, undoCall("c1", etag)); d.Kind != KindDeny || d.Reason != NotAvailableText {
			t.Errorf("%s job: decision %+v, want the not-allowed denial", kind, d)
		}
		f.release(c)
	}
	c := f.claimKind(store.TriggerChat, store.JobSkill{Skill: "s", Tools: []string{tools.UndoTool}, Origin: store.SkillExplicit})
	if d := f.classify(c, undoCall("c1", etag)); d.Kind != KindDeny {
		t.Errorf("a skill naming files.undo: decision %+v, want a denial", d)
	}
	f.release(c)
	u := f.claimKind(store.TriggerUndo, store.JobSkill{})
	if d := f.classify(u, call("c1", "files.delete", `{"path":"/a.txt"}`)); d.Kind != KindDeny || d.Reason != NotAvailableText {
		t.Errorf("an undo job calling another tool: %+v", d)
	}
	d := f.classify(u, undoCall("c2", etag))
	if d.Kind != KindApprove || d.Risk != tools.RiskDestructive {
		t.Fatalf("the undo job's own call: %+v, want an approval", d)
	}
	if _, err := f.gate.Request(bg, u, []Pending{{Call: undoCall("c2", etag), Decision: d}}, nil); err != nil {
		t.Fatalf("request: %v", err)
	}
}

// Request and the executor re-check it: a decision made for an undo job
// cannot be requested or run for another job.
func TestRequestAndRunRefuseFilesUndoOutsideAnUndoJob(t *testing.T) {
	f := newFixture(t)
	etag := f.fake.PutFile(drive, "/a.txt", []byte("x"))
	u := f.claimKind(store.TriggerUndo, store.JobSkill{})
	d := f.classify(u, undoCall("c1", etag))
	f.release(u)
	c := f.claimKind(store.TriggerChat, store.JobSkill{})
	d.IdemKey = tools.IdemKey(c.Job.ID, "c1", d.ArgsHash)
	if _, err := f.gate.Request(bg, c, []Pending{{Call: undoCall("c1", etag), Decision: d}}, nil); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("request err = %v, want ErrNotAllowed", err)
	}
	if err := f.st.View(bg, func(tx store.Tx) error { return allowed(tx, c, tools.UndoTool) }); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("allowed = %v, want ErrNotAllowed", err)
	}
	if err := f.st.View(bg, func(tx store.Tx) error { return allowed(tx, c, "files.delete") }); err != nil {
		t.Fatalf("allowed = %v", err)
	}
}

// release ends the claimed job, so the next claim gets the next job.
func (f *fixture) release(c store.Claim) {
	f.t.Helper()
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		_, err := tx.ReleaseJob(c, store.JobSucceeded, nil, "")
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}
