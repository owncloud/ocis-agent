package api

import (
	"errors"
	"net/http"

	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/undo"
)

// Refusals of an undo request.
var (
	errUndoInProgress = newAPIError(http.StatusConflict, "undo_in_progress")
	errNothingToUndo  = newAPIError(http.StatusConflict, "nothing_to_undo")
	errJobNotEnded    = newAPIError(http.StatusConflict, "job_not_ended")
	errNotUndoable    = newAPIError(http.StatusConflict, "not_undoable")
)

// Why a job's detail offers no undo (undoView.Reason, fixed codes).
const (
	undoBlockedUndoJob    = "undo_job"         // the job is an undo itself
	undoBlockedNotEnded   = "not_ended"        // the job is still live
	undoBlockedNoChanges  = "no_changes"       // nothing executed
	undoBlockedInProgress = "undo_in_progress" // an undo of it is live
	undoBlockedLegacy     = "made_before_undo" // its changes have no records
	undoBlockedNothing    = "nothing_to_undo"  // every change undone or not undoable
)

// undoView is the undo state of a job in its detail. Effects counts its
// executed changes (and those with an unknown outcome); CanUndo says
// whether POST /jobs/{id}/undo would be accepted now (cooldown aside), and
// Reason is a fixed code when it would not. Job is the newest undo of the
// job (null without one).
type undoView struct {
	Effects int          `json:"effects"`
	CanUndo bool         `json:"can_undo"`
	Reason  string       `json:"reason"`
	Job     *undoJobView `json:"job"`
}

type undoJobView struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// undoViewOf computes the undo state of job j in tx (database only).
func undoViewOf(tx store.Tx, userID string, j store.Job) (*undoView, error) {
	v := &undoView{}
	if j.TriggerKind == store.TriggerUndo {
		v.Reason = undoBlockedUndoJob
		return v, nil
	}
	st, err := tx.GetJobStatus(userID, j.ID)
	if err != nil {
		return nil, err
	}
	v.Effects = st.Effects
	undos, err := tx.ListUndoJobs(userID, j.ID)
	if err != nil {
		return nil, err
	}
	if len(undos) > 0 {
		v.Job = &undoJobView{ID: undos[0].ID, State: string(undos[0].State)}
	}
	switch {
	case !j.State.Terminal():
		v.Reason = undoBlockedNotEnded
	case v.Effects == 0:
		v.Reason = undoBlockedNoChanges
	case liveUndo(undos):
		v.Reason = undoBlockedInProgress
	default:
		src, err := undo.Load(tx, userID, j.ID, "")
		if err != nil {
			return nil, err
		}
		switch {
		case src.Candidates() > 0:
			v.CanUndo = true
		case src.Legacy() > 0:
			v.Reason = undoBlockedLegacy
		default:
			v.Reason = undoBlockedNothing
		}
	}
	return v, nil
}

func liveUndo(undos []store.UndoJob) bool {
	for _, u := range undos {
		if !u.State.Terminal() {
			return true
		}
	}
	return false
}

// undoJob is POST /agent-api/v1/jobs/{id}/undo (empty body or {}): queue an
// undo of the user's own ended job (trigger kind undo, trigger_ref the
// job, the fixed goal). The runner plans it without the model and asks one
// approval. 404 for an unknown or foreign job, 409 not_enrolled,
// job_not_ended, not_undoable (an undo job), undo_in_progress (an undo of
// the job is live) or nothing_to_undo (no change left that an undo could
// reverse), all checked in the inserting transaction, which also audits
// job_undo_requested. It shares the cooldown of the oCIS-bound actions and
// counts against no chat or proactive cap. 202 with the job; the queue is
// woken.
func (s *Server) undoJob(w http.ResponseWriter, r *http.Request) error {
	var body struct{}
	if err := decodeOptionalBody(w, r, &body); err != nil {
		return err
	}
	p, ok := principal(r.Context())
	if !ok {
		return errNoPrincipal
	}
	id := r.PathValue("id")
	if !validID(id) {
		return errNotFound
	}
	if !s.actionAllowed(w, r, p.UserID) {
		return nil
	}
	var job store.Job
	err := s.d.Store.InTx(r.Context(), func(tx store.Tx) error {
		if err := enrolled(tx, p.UserID); err != nil {
			return err
		}
		src, err := undo.Load(tx, p.UserID, id, "")
		switch {
		case errors.Is(err, undo.ErrNotEnded):
			return errJobNotEnded
		case errors.Is(err, undo.ErrNotUndoable):
			return errNotUndoable
		case err != nil:
			return err
		}
		undos, err := tx.ListUndoJobs(p.UserID, id)
		if err != nil {
			return err
		}
		if liveUndo(undos) {
			return errUndoInProgress
		}
		if src.Candidates() == 0 {
			return errNothingToUndo
		}
		job, err = tx.InsertJob(store.Job{UserID: p.UserID, TriggerKind: store.TriggerUndo, TriggerRef: id, Goal: store.UndoGoal})
		if err != nil {
			return err
		}
		_, err = tx.AppendAudit(audit.Event{
			UserID: p.UserID, TS: s.d.Now(), JobID: job.ID, Kind: audit.KindJobUndoRequested, Cred: "oidc",
			Outcome: "queued", Detail: "job=" + id,
		})
		return err
	})
	if err != nil {
		return err
	}
	s.d.Queue.Wake()
	writeJSON(w, http.StatusAccepted, jobViewOf(summaryOf(job, nil)))
	return nil
}
