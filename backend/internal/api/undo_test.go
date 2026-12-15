package api

import (
	"net/http"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/store"
)

func undoPath(id string) string { return "/agent-api/v1/jobs/" + id + "/undo" }

// doneMove is the stored outcome of a files.move that ran.
const doneMove = `{"outcome":"done","result":{"summary":"moved","items":[` +
	`{"id":"1","op":"move","from":"/a.txt","to":"/b.txt","etag_after":"\"e1\"","status":"done"}]}}`

// effectJob is an ended job of user with one executed change (result is its
// stored outcome) and returns its id.
func (s *stack) effectJob(t *testing.T, user, result string) string {
	t.Helper()
	c := s.startJob(t, user, store.TriggerChat, "tidy")
	a := s.requestApprovals(t, c, `{"path":"/a.txt"}`)[0]
	s.decideInStore(t, a, store.ApprovalApproved)
	s.settle(t, a, store.ApprovalExecuted, result)
	s.cancelInStore(t, user, c.Job.ID)
	return c.Job.ID
}

func TestUndoEnqueuesAnUndoJob(t *testing.T) {
	s := newWorkStack(t)
	orig := s.effectJob(t, einsteinID, doneMove)
	w0 := s.wakes()
	rec := s.as("einstein", http.MethodPost, undoPath(orig), "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("undo = %d %s", rec.Code, rec.Body.String())
	}
	var v jobView
	strictDecode(t, rec.Body.String(), &v)
	if v.TriggerKind != store.TriggerUndo || v.TriggerRef != orig || v.Goal != store.UndoGoal || v.State != string(store.JobQueued) {
		t.Fatalf("job = %+v", v)
	}
	if s.wakes() != w0+1 {
		t.Errorf("wakes = %d", s.wakes())
	}
	evs := s.auditKind(t, einsteinID, audit.KindJobUndoRequested)
	if len(evs) != 1 || evs[0].JobID != v.ID || evs[0].Detail != "job="+orig || evs[0].Cred != "oidc" {
		t.Fatalf("audit = %+v", evs)
	}
	// the detail of the original shows the live undo; another request is refused
	d := s.as("einstein", http.MethodGet, "/agent-api/v1/jobs/"+orig, "")
	var dv jobDetailView
	strictDecode(t, d.Body.String(), &dv)
	if dv.Undo == nil || dv.Undo.Effects != 1 || dv.Undo.CanUndo || dv.Undo.Reason != undoBlockedInProgress || dv.Undo.Job == nil || dv.Undo.Job.ID != v.ID || dv.Undo.Job.State != "queued" {
		t.Fatalf("undo view = %+v", dv.Undo)
	}
	s.fake.Advance(actionCooldown)
	wantError(t, s.as("einstein", http.MethodPost, undoPath(orig), ""), http.StatusConflict, "undo_in_progress")
	// an undo job cannot be undone
	s.cancelInStore(t, einsteinID, v.ID)
	s.fake.Advance(actionCooldown)
	wantError(t, s.as("einstein", http.MethodPost, undoPath(v.ID), ""), http.StatusConflict, "not_undoable")
	// the cancelled undo blocks nothing
	s.fake.Advance(actionCooldown)
	if rec := s.as("einstein", http.MethodPost, undoPath(orig), "{}"); rec.Code != http.StatusAccepted {
		t.Fatalf("undo again = %d %s", rec.Code, rec.Body.String())
	}
}

func TestUndoRefusals(t *testing.T) {
	s := newWorkStack(t)
	s.srv.actions.every = actionCooldown
	// another user's job is not found
	marie := s.effectJob(t, marieID, doneMove)
	wantError(t, s.as("einstein", http.MethodPost, undoPath(marie), ""), http.StatusNotFound, "not_found")
	s.fake.Advance(actionCooldown)
	wantError(t, s.as("einstein", http.MethodPost, undoPath("nope"), ""), http.StatusNotFound, "not_found")
	// a job with a change made before undo existed has nothing to undo
	s.fake.Advance(actionCooldown)
	legacy := s.effectJob(t, einsteinID, `{"outcome":"done","result":{"summary":"moved"}}`)
	wantError(t, s.as("einstein", http.MethodPost, undoPath(legacy), ""), http.StatusConflict, "nothing_to_undo")
	// a live job is refused
	s.fake.Advance(actionCooldown)
	live := s.queuedJob(t, einsteinID, store.TriggerChat, "later")
	wantError(t, s.as("einstein", http.MethodPost, undoPath(live.ID), ""), http.StatusConflict, "job_not_ended")
	// the shared cooldown
	wantError(t, s.as("einstein", http.MethodPost, undoPath(legacy), ""), http.StatusTooManyRequests, "rate_limited")
	// a body other than {} is refused
	s.fake.Advance(actionCooldown)
	wantError(t, s.as("einstein", http.MethodPost, undoPath(legacy), `{"x":1}`), http.StatusBadRequest, "invalid_request")
	if n := len(s.auditKind(t, einsteinID, audit.KindJobUndoRequested)); n != 0 {
		t.Fatalf("%d undo events", n)
	}
	// the detail of a job without changes offers no undo
	d := s.as("einstein", http.MethodGet, "/agent-api/v1/jobs/"+live.ID, "")
	var dv jobDetailView
	strictDecode(t, d.Body.String(), &dv)
	if dv.Undo == nil || dv.Undo.Effects != 0 || dv.Undo.CanUndo || dv.Undo.Reason != undoBlockedNotEnded || dv.Undo.Job != nil {
		t.Fatalf("undo view = %+v", dv.Undo)
	}
}

// The job of a chat message counts its executed changes, so the chat can
// offer to undo them under the reply.
func TestMessageJobsCountTheirChanges(t *testing.T) {
	s := newWorkStack(t)
	c := s.newConv(t, "einstein", "{}")
	id := s.send(t, "einstein", c.ID, "tidy").Job.ID
	if got := s.messageJobOf(t, "einstein", c.ID, id)["effects"]; got != float64(0) {
		t.Fatalf("effects = %v", got)
	}
	claim := s.claimRunning(t, einsteinID, id)
	a := s.requestApprovals(t, claim, `{"path":"/a.txt"}`)[0]
	s.decideInStore(t, a, store.ApprovalApproved)
	s.settle(t, a, store.ApprovalExecuted, doneMove)
	if got := s.messageJobOf(t, "einstein", c.ID, id)["effects"]; got != float64(1) {
		t.Fatalf("effects = %v", got)
	}
}
