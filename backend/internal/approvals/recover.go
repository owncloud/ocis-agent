package approvals

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/auth"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// EnvFunc builds the tool environment for a user (credentials, clients). The
// scheduler supplies it. An error matching auth.ErrCredentialInvalid or
// store.ErrNotFound settles the user's records as unknown; any other error
// leaves them for the next pass (until Config.OrphanGiveUp).
type EnvFunc func(ctx context.Context, userID string) (tools.Env, error)

// ReconcileSummary counts what ReconcileOrphans did.
type ReconcileSummary struct {
	Resolved int
	// Skipped counts listed records whose job was still active. The listing
	// leaves those out, so it is 0 in practice (a defence only).
	Skipped int
	Errors  []error
}

const (
	notRetried          = "the job ended before the action could be retried; it was not run"
	reasonNoCredentials = "the job ended before the outcome was recorded, and it could not be verified because the user's credentials were unavailable; please verify the action"
	reasonGaveUp        = "the job ended before the outcome was recorded, and it could not be verified in time; please verify the action"
	reasonPartlyRun     = "the job ended before every item could run; please verify the items"
	// reasonOrphanUnrecorded: the job ended before the outcome was recorded
	// and the check could not tell what happened
	reasonOrphanUnrecorded = "the job ended before the outcome was recorded; please verify the action"
	// reasonOrphanUnknown: the check ran and found the outcome ambiguous
	reasonOrphanUnknown = "the job ended before the outcome was recorded, and a check could not tell what happened; please verify the action"
)

// withItems is the result of an orphan's item records, with their summary
// (empty without records).
func withItems(items []tools.ItemRecord) tools.Result {
	if len(items) == 0 {
		return tools.Result{}
	}
	return tools.Result{Summary: tools.ItemsSummary(items), Items: items}
}

// noCredentials reports an environment error that will not heal by
// retrying: the user has no usable app credential or no longer exists.
func noCredentials(err error) bool {
	return errors.Is(err, auth.ErrCredentialInvalid) || errors.Is(err, store.ErrNotFound)
}

// givenUp reports whether a record is older than Config.OrphanGiveUp: then
// a check that keeps failing settles it as unknown instead of leaving it open.
func (x *Executor) givenUp(rec store.IdemRecord) bool {
	return x.cfg.Now().Sub(rec.StartedAt) >= x.cfg.OrphanGiveUp
}

// ReconcileOrphans resolves calls whose outcome was never recorded (an
// idempotency record still started) and whose job has ENDED (or no longer
// exists). While a job is still active it reconciles its own records when it
// runs again, so those are not listed at all (they cannot fill limit and
// starve the records of ended jobs behind them). An ended job is never
// resumed: a "retry" verdict is recorded as a failure, not executed. A user
// without usable credentials, or a check still failing after OrphanGiveUp,
// settles the record as unknown, so no record stays open forever.
//
// olderThan is clamped to Now()-RetrySettle: a call that started within the
// settle window may still be in flight (cancelling a job does not stop its
// worker), so a sweep never touches it. A long call (a reorganization) may
// run far longer than that, so a record is also left alone until its job
// ended EndedSettle ago: the worker stops such a call within one lease
// renewal of the job ending (a lost lease cancels it, its stop check sees
// a cancelled job), so it never races a running batch. Pass a cut-off of at least the longest
// call duration plus RetrySettle. Once ctx ends it stops (returning the
// context error with what it did so far) and a check the context cut short
// leaves its record open.
func (x *Executor) ReconcileOrphans(ctx context.Context, envFor EnvFunc, olderThan time.Time, limit int) (ReconcileSummary, error) {
	if settled := x.cfg.Now().Add(-x.cfg.RetrySettle); olderThan.After(settled) {
		olderThan = settled
	}
	var recs []store.IdemRecord
	if err := x.st.View(ctx, func(tx store.Tx) error {
		var err error
		// jobs that ended only just now are left to their worker (EndedSettle)
		recs, err = tx.ListStartedIdempotentOfEndedJobs(olderThan, x.cfg.Now().Add(-x.cfg.EndedSettle), limit)
		return err
	}); err != nil {
		return ReconcileSummary{}, fmt.Errorf("approvals: list started records: %w", err)
	}
	var sum ReconcileSummary
	for _, rec := range recs {
		if err := ctx.Err(); err != nil {
			// a deadline of the caller: the rest waits for the next pass
			return sum, fmt.Errorf("approvals: reconcile orphans: %w", err)
		}
		resolved, err := x.reconcileOne(ctx, envFor, rec)
		switch {
		case err != nil:
			sum.Errors = append(sum.Errors, err)
		case resolved:
			sum.Resolved++
		default:
			sum.Skipped++
		}
	}
	if err := ctx.Err(); err != nil {
		return sum, fmt.Errorf("approvals: reconcile orphans: %w", err)
	}
	return sum, nil
}

// orphanMeta is what the audit event of a reconciled orphan records.
type orphanMeta struct{ tool, argsHash, risk, cred string }

func (x *Executor) reconcileOne(ctx context.Context, envFor EnvFunc, rec store.IdemRecord) (bool, error) {
	jobID, _, _ := strings.Cut(rec.Key, ":")
	var (
		job      store.Job
		jobFound bool
		approval *store.Approval
	)
	if err := x.st.View(ctx, func(tx store.Tx) error {
		j, err := tx.GetJob(rec.UserID, jobID)
		switch {
		case err == nil:
			job, jobFound = j, true
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		as, err := tx.ListApprovals(rec.UserID, store.ApprovalFilter{JobID: jobID, States: []store.ApprovalState{store.ApprovalExecuting}, Limit: 500})
		if err != nil {
			return err
		}
		for i := range as {
			if as[i].ExecIdemKey() == rec.Key {
				approval = &as[i]
			}
		}
		return nil
	}); err != nil {
		return false, err
	}
	if jobFound && !job.State.Terminal() {
		return false, nil // the active job reconciles its own record
	}
	if jobFound && !job.EndedAt.IsZero() && x.cfg.Now().Sub(job.EndedAt) < x.cfg.EndedSettle {
		// the job ended only just now: its worker may still be inside a long
		// call until it notices (a lease renewal, the call's stop check)
		return false, nil
	}

	meta := orphanMeta{tool: rec.Tool}
	if approval != nil {
		meta = orphanMeta{tool: approval.Tool, argsHash: approval.ExecArgsHash(), risk: approval.Risk}
	}
	if rec.Suspended {
		// suspended under the lease with nothing in flight, and never
		// resumed: what ran is recorded and the rest did not run
		s, _ := decodeSuspension(&rec)
		out := stoppedOutcome(s.Items, s.Resume)
		if badSuspension(&rec) {
			out = Outcome{State: OutcomeUnknown, Reason: reasonBadSuspension}
		}
		out.Reconciled = true
		// a contradiction the suspended attempt recorded makes it unknown
		if err := x.finishOrphan(ctx, rec, approval, jobID, meta, x.orphanLeftOut(contradicted(out), approval)); err != nil {
			return false, err
		}
		return true, nil
	}
	out := Outcome{State: OutcomeUnknown, Reason: reasonOrphanUnrecorded, Result: withItems(ownItems(&rec)), Reconciled: true}
	if approval != nil {
		if tool, ok := x.reg.Get(approval.Tool); ok {
			if rc, ok := tool.(tools.Reconciler); ok {
				checked, cred, err := x.checkOrphan(ctx, envFor, rc, rec, approval)
				if err != nil {
					return false, err
				}
				meta.cred = cred
				if checked != nil {
					out = *checked
				}
			}
		}
	}
	if err := x.finishOrphan(ctx, rec, approval, jobID, meta, x.orphanLeftOut(contradicted(out), approval)); err != nil {
		return false, err
	}
	return true, nil
}

// orphanLeftOut adds the note on the items a partial approval left out,
// as the executor does for a live job.
func (x *Executor) orphanLeftOut(out Outcome, a *store.Approval) Outcome {
	if a == nil {
		return out
	}
	tool, _ := x.reg.Get(a.Tool)
	return leftOutOf(out, tool, a)
}

// checkOrphan asks the tool what became of the call. It returns the outcome
// to record (nil: the default unknown) and the credential kind used, or an
// error to leave the record open for the next pass. A user without usable
// credentials, or a check that still fails once the record is older than
// OrphanGiveUp, yields unknown with a fixed reason; nothing is executed.
func (x *Executor) checkOrphan(ctx context.Context, envFor EnvFunc, rc tools.Reconciler, rec store.IdemRecord, a *store.Approval) (*Outcome, string, error) {
	// the records a suspended attempt left are kept whatever is settled
	own := withItems(ownItems(&rec))
	unknown := func(reason string) *Outcome {
		return &Outcome{State: OutcomeUnknown, Reason: reason, Result: own, Reconciled: true}
	}
	env, err := envFor(ctx, rec.UserID)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, "", fmt.Errorf("approvals: environment for user: %w", err)
	case err != nil && noCredentials(err):
		return unknown(reasonNoCredentials), "", nil
	case err != nil && x.givenUp(rec):
		return unknown(reasonGaveUp), "", nil
	case err != nil:
		return nil, "", fmt.Errorf("approvals: environment for user: %w", err)
	}
	cred := env.Creds.Kind()
	r, err := rc.Reconcile(ctx, env, a.ExecArgs(), tools.ExecInfo{IdemKey: a.ExecIdemKey(), TargetETag: a.TargetETag})
	switch {
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && x.givenUp(rec):
		// a check that never fits the caller's deadline (a large call) must
		// not hold the task forever: past the give-up age it is unknown
		return unknown(reasonGaveUp), cred, nil
	case err != nil && ctx.Err() != nil:
		// cut short by the caller's deadline or a shutdown: the tool could not tell
		return nil, cred, fmt.Errorf("approvals: reconcile: %w", err)
	case err != nil && errors.Is(err, ocisclient.ErrUnauthorized) && x.givenUp(rec):
		return unknown(reasonGaveUp), cred, nil
	case err != nil && errors.Is(err, ocisclient.ErrUnauthorized):
		return nil, cred, fmt.Errorf("approvals: reconcile: %w", err)
	case err != nil:
		return nil, cred, nil
	}
	// records a suspended attempt left tell what the call itself did
	r.Result = merged(ownItems(&rec), r.Result)
	switch r.State {
	case tools.ReconDone:
		return &Outcome{State: OutcomeDone, Result: r.Result, Reconciled: true}, cred, nil
	case tools.ReconFailed:
		return &Outcome{State: OutcomeFailed, Reason: cutRationale(r.Reason, maxReason), Result: itemsOnly(r.Result), Reconciled: true}, cred, nil
	case tools.ReconRetry:
		if partlyRan(r.Result.Items) {
			// some items ran: the call is not "not run"
			return &Outcome{State: OutcomeUnknown, Reason: reasonPartlyRun, Result: itemsOnly(r.Result), Reconciled: true}, cred, nil
		}
		// certainly never ran: the items found not yet run say so
		res := itemsOnly(r.Result)
		if len(res.Items) > 0 {
			res = withItems(tools.NotRun(res.Items))
		}
		return &Outcome{State: OutcomeFailed, Reason: notRetried, Result: res, Reconciled: true}, cred, nil
	}
	// the check ran and could not tell (ReconUnknown): say so, with the
	// records it found (merged keeps their summary)
	return &Outcome{State: OutcomeUnknown, Reason: reasonOrphanUnknown, Result: itemsOnly(r.Result), Reconciled: true}, cred, nil
}

// partlyRan reports whether a Retry verdict's records show work: an item
// done. Items that had not run are recorded as unknown (tools.Reorganize),
// and a skipped (its source changed) or failed item (its destination was
// taken) was not acted on, so records of only those mean nothing ran.
func partlyRan(items []tools.ItemRecord) bool {
	for _, it := range items {
		if it.Status == tools.ItemDone {
			return true
		}
	}
	return false
}

// itemsOnly keeps the summary and the item records of a reconcile result.
func itemsOnly(r tools.Result) tools.Result { return tools.Result{Summary: r.Summary, Items: r.Items} }

// finishOrphan records the outcome without a lease and without a step: the
// job is over.
func (x *Executor) finishOrphan(ctx context.Context, rec store.IdemRecord, a *store.Approval, jobID string, meta orphanMeta, out Outcome) error {
	// detached: an outcome settled at the caller's deadline is still recorded
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	payload := encode(out)
	idemState, apState := statesOf(out)
	return x.st.InTx(ctx, func(tx store.Tx) error {
		if err := tx.FinishIdempotent(rec.UserID, rec.Key, idemState, payload); err != nil {
			return err
		}
		if a != nil {
			if _, err := tx.TransitionApproval(rec.UserID, a.ID, store.ApprovalExecuting, apState, store.ApprovalPatch{Result: payload}); err != nil {
				return err
			}
		}
		return x.event(tx, audit.Event{
			UserID: rec.UserID, JobID: jobID, Kind: audit.KindActionExecuted, Tool: meta.tool, Risk: meta.risk,
			ArgsHash: meta.argsHash, Cred: meta.cred, Outcome: out.State.String(), Detail: "reconciled: " + out.detail(),
		})
	})
}
