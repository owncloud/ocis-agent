package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/approvals"
	"github.com/owncloud/ocis-agent/backend/internal/llm/llmtest"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// tidied runs a reorganization of /D (mkdir, a move into it, a trash) to
// its end, every item approved, and returns the job id.
func tidied(t *testing.T, f *fixture) string {
	t.Helper()
	f.fake.PutFile(drive, "/D/a.txt", []byte("a"))
	f.fake.PutFile(drive, "/D/b.txt", []byte("b"))
	reorg := `{"base":"/D","items":[{"id":"1","op":"mkdir","path":"/D/New"},` +
		`{"id":"2","op":"move","from":"/D/a.txt","to":"/D/New/a.txt"},{"id":"3","op":"trash","path":"/D/b.txt"}]}`
	f.provider = llmtest.New(llmtest.Calls(1, 1, tc("r", "files.reorganize", reorg)), llmtest.Say("tidied", 1, 1))
	id := f.enqueue("tidy /D")
	f.runOnce()
	a := f.approvals()[0]
	f.decide(a, store.ApprovalApproved)
	f.runOnce()
	if j := f.job(); j.State != store.JobSucceeded {
		t.Fatalf("tidy job = %s %q", j.State, j.Error)
	}
	return id
}

func (f *fixture) enqueueUndo(of string) string {
	f.t.Helper()
	j, err := f.q.Enqueue(bg, store.Job{UserID: userID, TriggerKind: store.TriggerUndo, TriggerRef: of, Goal: store.UndoGoal})
	if err != nil {
		f.t.Fatal(err)
	}
	f.lastJob = j.ID
	return j.ID
}

func (f *fixture) approvalsOfJob(jobID string) []store.Approval {
	var out []store.Approval
	for _, a := range f.approvals() {
		if a.JobID == jobID {
			out = append(out, a)
		}
	}
	return out
}

// An undo job plans without the model, asks one files.undo approval and,
// approved, reverses the tidy and ends with a fixed answer.
func TestAnUndoJobReversesATidyWithoutTheModel(t *testing.T) {
	f := newFixture(t)
	orig := tidied(t, f)
	f.provider = llmtest.New() // any model call fails the job
	undoJob := f.enqueueUndo(orig)
	f.runOnce()
	if j := f.job(); j.State != store.JobWaitingApproval {
		t.Fatalf("undo job = %s %q", j.State, j.Error)
	}
	as := f.approvalsOfJob(undoJob)
	if len(as) != 1 || as[0].Tool != tools.UndoTool || as[0].State != store.ApprovalPending || as[0].Risk != "destructive" {
		t.Fatalf("approvals = %+v", as)
	}
	if !strings.Contains(string(as[0].Preview), `"action":"undo"`) {
		t.Fatalf("preview = %s", as[0].Preview)
	}
	f.decide(as[0], store.ApprovalApproved)
	f.runOnce()
	j := f.job()
	if j.State != store.JobSucceeded || f.checkpoint().Answer != "Undo finished: 3 of 3 changes were undone." {
		t.Fatalf("undo job = %s %q %q", j.State, j.Error, f.checkpoint().Answer)
	}
	if _, _, ok := f.fake.File(drive, "/D/a.txt"); !ok {
		t.Fatal("the move was not reversed")
	}
	if _, _, ok := f.fake.File(drive, "/D/b.txt"); !ok {
		t.Fatal("the trashed file was not restored")
	}
	if _, _, ok := f.fake.File(drive, "/D/New"); ok {
		t.Fatal("the created folder is still there")
	}
	for _, s := range f.steps() {
		if s.Kind == "llm" {
			t.Fatalf("an undo job called the model: %+v", s)
		}
	}
	// a second undo finds nothing left and fails with a fixed reason
	f.enqueueUndo(orig)
	f.runOnce()
	if j := f.job(); j.State != store.JobFailed || j.Error != ReasonNothingToUndo {
		t.Fatalf("second undo = %s %q", j.State, j.Error)
	}
}

// A rejected undo ends the job with a fixed answer and blocks nothing: the
// next undo plans every change again.
func TestARejectedUndoEndsAndCanBeRequestedAgain(t *testing.T) {
	f := newFixture(t)
	orig := tidied(t, f)
	f.provider = llmtest.New()
	u := f.enqueueUndo(orig)
	f.runOnce()
	a := f.approvalsOfJob(u)[0]
	if _, err := f.gate.Decide(bg, userID, "oidc-sub", []approvals.DecisionItem{{
		ApprovalID: a.ID, Decision: store.ApprovalRejected, ArgsHash: a.ArgsHash}}); err != nil {
		t.Fatal(err)
	}
	f.runOnce()
	if j := f.job(); j.State != store.JobCancelled || j.Error != ReasonUndoRejected || f.checkpoint().Answer != ReasonUndoRejected {
		t.Fatalf("rejected undo = %s %q %q", j.State, j.Error, f.checkpoint().Answer)
	}
	u2 := f.enqueueUndo(orig)
	f.runOnce()
	if as := f.approvalsOfJob(u2); len(as) != 1 || as[0].ArgsHash != a.ArgsHash {
		t.Fatalf("re-planned approvals = %+v", as)
	}
}

// An undo of an unknown job or of an undo job fails with a fixed reason and
// requests nothing (a job not yet ended is covered in internal/undo).
func TestAnUndoOfAnUnusableJobFails(t *testing.T) {
	f := newFixture(t)
	f.provider = llmtest.New()
	first := f.enqueueUndo("01JAAAAAAAAAAAAAAAAAAAAAAA")
	f.runOnce()
	if j := f.job(); j.State != store.JobFailed || j.Error != ReasonUndoUnavailable {
		t.Fatalf("undo of an unknown job = %s %q", j.State, j.Error)
	}
	f.enqueueUndo(first)
	f.runOnce()
	if j := f.job(); j.State != store.JobFailed || j.Error != ReasonUndoUnavailable {
		t.Fatalf("undo of an undo = %s %q", j.State, j.Error)
	}
	if len(f.approvals()) != 0 {
		t.Fatalf("approvals = %+v", f.approvals())
	}
}

// A shutdown in the middle of an undo suspends its call; the next claim
// resumes it and every item runs exactly once.
func TestAShutdownMidUndoResumesWithoutRepeatingItems(t *testing.T) {
	f := newFixture(t)
	orig := tidied(t, f)
	f.provider = llmtest.New()
	u := f.enqueueUndo(orig)
	f.runOnce()
	a := f.approvalsOfJob(u)[0]
	f.decide(a, store.ApprovalApproved)
	f.cfg.StopCheckEvery = -1
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	f.fake.After("PROPFIND", "/remote.php/dav/spaces/"+drive+"/D/New/a.txt", 1, cancel)
	if err := f.runner().Run(ctx, f.claim()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the context's end", err)
	}
	if err := f.runner().Run(bg, f.takeover()); err != nil {
		t.Fatal(err)
	}
	if j := f.job(); j.State != store.JobSucceeded || f.checkpoint().Answer != "Undo finished: 3 of 3 changes were undone." {
		t.Fatalf("undo job = %s %q %q", j.State, j.Error, f.checkpoint().Answer)
	}
	if m := f.modifying("/D/New/a.txt"); m != 1 {
		t.Fatalf("the move back ran %d times", m)
	}
	if _, _, ok := f.fake.File(drive, "/D/b.txt"); !ok {
		t.Fatal("the trashed file was not restored")
	}
}

// An approved undo that could do nothing (everything changed since the
// plan) fails with a fixed reason; one whose checks all failed for an
// outage says so instead of "nothing to undo".
func TestAnUndoThatDidNothingOrCouldNotCheckFails(t *testing.T) {
	f := newFixture(t)
	orig := tidied(t, f)
	f.provider = llmtest.New()
	u := f.enqueueUndo(orig)
	f.runOnce()
	a := f.approvalsOfJob(u)[0]
	f.decide(a, store.ApprovalApproved)
	// the user changes everything before the undo runs
	f.fake.PutFile(drive, "/D/New/a.txt", []byte("edited"))
	f.fake.PutFile(drive, "/D/b.txt", []byte("a new b"))
	f.fake.PutFile(drive, "/D/New/c.txt", []byte("keeps the folder"))
	f.runOnce()
	if j := f.job(); j.State != store.JobFailed || j.Error != ReasonUndoNothingDone {
		t.Fatalf("undo = %s %q", j.State, j.Error)
	}

	g := newFixture(t)
	orig = tidied(t, g)
	g.provider = llmtest.New()
	g.fake.Fail("PROPFIND", "/remote.php/dav/spaces/", 503, 1000)
	g.enqueueUndo(orig)
	g.runOnce()
	if j := g.job(); j.State != store.JobFailed || j.Error != ReasonUndoUnchecked {
		t.Fatalf("undo during an outage = %s %q", j.State, j.Error)
	}
}
