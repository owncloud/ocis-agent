package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/owncloud/ocis-agent/backend/internal/approvals"
	"github.com/owncloud/ocis-agent/backend/internal/auth"
	"github.com/owncloud/ocis-agent/backend/internal/llm"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
	"github.com/owncloud/ocis-agent/backend/internal/undo"
)

// Fixed texts of undo jobs.
const (
	ReasonNothingToUndo   = "Nothing could be undone: every change of the task was changed since, is gone, was undone already or has an uncertain outcome."
	ReasonUndoUnavailable = "This task cannot be undone."
	ReasonUndoUnchecked   = "The changes of the task could not be checked; try the undo again later."
	ReasonUndoRejected    = "The undo was rejected; nothing was changed."
	ReasonUndoExpired     = "The undo was not approved in time; nothing was changed."
	ReasonUndoFailed      = "The undo could not be completed; check the outcome of each change in its approval."
	ReasonUndoUncertain   = "The outcome of the undo is uncertain; check each change in its approval."
	ReasonUndoNothingDone = "None of the changes could be undone: each one changed since the undo was planned (see its approval)."
)

// runUndo runs an undo job (store.TriggerUndo) without the model. At its
// first claim it plans the undo of the job in TriggerRef from that job's
// item records and the current files (internal/undo), makes the plan the
// one files.undo call of an assistant message the server wrote, classifies
// it like any call and requests its one approval (the preview carries the
// changes the plan leaves out). Once the approval is settled, the call is
// executed, reconciled or resumed through the usual processCalls path, and
// the job ends with a fixed answer. Only gateCheck applies (kill switch,
// pause, credentials): no model is called, so no token budget is spent.
func (r *Runner) runUndo(ctx context.Context, claim store.Claim) error {
	if _, _, stop, err := r.gateCheck(ctx, claim, atClaim); stop || err != nil {
		return err
	}
	cp, err := ParseCheckpoint(claim.Job.Checkpoint)
	if err != nil {
		return r.fail(ctx, claim, ReasonInternal)
	}
	env, err := r.d.Env.Env(ctx, claim.Job.UserID)
	if errors.Is(err, auth.ErrCredentialInvalid) {
		return r.fail(ctx, claim, ReasonCredentials)
	}
	if err != nil {
		return err
	}
	if len(cp.Messages) == 0 {
		return r.planUndo(ctx, claim, env, &cp)
	}
	if len(cp.Unresolved()) > 0 {
		if stop, err := r.processCalls(ctx, claim, env, &cp); stop || err != nil {
			return err
		}
		if len(cp.Unresolved()) > 0 {
			return r.fail(ctx, claim, ReasonInternal) // a new call was collected: never for an undo
		}
	}
	e, err := r.undoEnding(ctx, claim, cp)
	if err != nil {
		return err
	}
	cp.Answer = e.answer
	if e.checkpoint, err = cp.Marshal(); err != nil {
		return r.fail(ctx, claim, ReasonTooLarge)
	}
	return r.end(ctx, claim, e)
}

// planUndo plans the undo and requests its approval, which releases the
// job. Nothing is stored before the request: a crash before it plans again.
func (r *Runner) planUndo(ctx context.Context, claim store.Claim, env tools.Env, cp *Checkpoint) error {
	var src undo.Source
	err := r.d.Store.View(ctx, func(tx store.Tx) error {
		var err error
		src, err = undo.Load(tx, claim.Job.UserID, claim.Job.TriggerRef, claim.Job.ID)
		return err
	})
	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, undo.ErrNotEnded), errors.Is(err, undo.ErrNotUndoable):
		return r.fail(ctx, claim, ReasonUndoUnavailable)
	case err != nil:
		return fmt.Errorf("agent: load the undo: %w", err)
	}
	if stop, err := r.toolCheck(ctx, claim, &env); stop || err != nil {
		return err
	}
	plan, err := undo.Make(ctx, env, src)
	switch {
	case errors.Is(err, ocisclient.ErrUnauthorized):
		return r.unauthorized(ctx, claim)
	case isCtxErr(ctx, err):
		return err
	case err != nil:
		return r.backoff(ctx, claim)
	}
	if plan.Args == nil && plan.Unchecked {
		return r.fail(ctx, claim, ReasonUndoUnchecked)
	}
	if plan.Args == nil {
		return r.fail(ctx, claim, ReasonNothingToUndo)
	}
	id := cp.NewCallID()
	cp.Messages = []llm.Message{
		{Role: llm.RoleUser, Content: claim.Job.Goal},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: id, Name: tools.UndoTool, Arguments: string(plan.Args)}}},
	}
	call := approvals.Call{ID: id, Tool: tools.UndoTool, Args: plan.Args}
	d, err := r.d.Gate.Classify(ctx, claim, env, call)
	if err != nil {
		_, err = r.runError(ctx, claim, tools.UndoTool, err)
		return err
	}
	if d.Kind != approvals.KindApprove {
		return r.fail(ctx, claim, ReasonInternal) // the server's own plan must need an approval
	}
	if d.Prepared.Preview, err = tools.WithCannotUndo(d.Prepared.Preview, plan.Cannot, plan.CannotTotal); err != nil {
		return r.fail(ctx, claim, ReasonTooLarge)
	}
	stop, err := r.request(ctx, claim, cp, []approvals.Pending{{Call: call, Decision: d}})
	if err != nil || stop {
		return err
	}
	return r.fail(ctx, claim, ReasonInternal) // denied over the action limit: impossible for one call
}

// undoEnding is how an undo job ends, from its approval: succeeded once
// anything was undone; cancelled when the user rejected it or let it
// expire (nothing changed); failed when it failed, its outcome is unknown
// or none of its items was done. The answer is the fixed text of the end.
func (r *Runner) undoEnding(ctx context.Context, claim store.Claim, cp Checkpoint) (ending, error) {
	byCall, err := r.approvalsByCall(ctx, claim)
	if err != nil {
		return ending{}, err
	}
	var a store.Approval
	found := false
	for _, m := range cp.Messages {
		for _, c := range m.ToolCalls {
			if x, ok := byCall[c.ID]; ok && c.Name == tools.UndoTool {
				a, found = x, true
			}
		}
	}
	end := func(state store.JobState, reason string) (ending, error) {
		return ending{state: state, reason: reason, answer: reason}, nil
	}
	switch {
	case !found:
		return end(store.JobFailed, ReasonInternal)
	case a.State == store.ApprovalRejected:
		return end(store.JobCancelled, ReasonUndoRejected)
	case a.State == store.ApprovalExpired:
		return end(store.JobCancelled, ReasonUndoExpired)
	case a.State == store.ApprovalUnknown:
		return end(store.JobFailed, ReasonUndoUncertain)
	case a.State != store.ApprovalExecuted:
		return end(store.JobFailed, ReasonUndoFailed)
	}
	o, err := store.DecodeOutcome(a.Result)
	if err != nil || o.Result == nil {
		return end(store.JobFailed, ReasonUndoUncertain)
	}
	// changes, not items: an item may reverse several changes of one file
	done, total := 0, 0
	for _, it := range o.Result.Items {
		n := 1 + len(it.Also)
		total += n
		if it.Status == tools.ItemDone {
			done += n
		}
	}
	if done == 0 {
		return end(store.JobFailed, ReasonUndoNothingDone)
	}
	answer := fmt.Sprintf("Undo finished: %d of %d changes were undone.", done, total)
	if done < total {
		answer = fmt.Sprintf("Undo finished: %d of %d changes were undone; the others were left as they are (see the approval for each).", done, total)
	}
	return ending{state: store.JobSucceeded, answer: answer}, nil
}
