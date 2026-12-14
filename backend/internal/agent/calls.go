package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/approvals"
	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/llm"
	"github.com/owncloud/ocis-agent/backend/internal/memory"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/textcap"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// Fixed texts the model reads.
const (
	toolFailedText  = "The tool could not be run."
	actionLimitText = "Too many actions are waiting for approval in this job."
)

const (
	maxDeniedDetail = 200
	maxDiffDetail   = 2000
	loopLimit       = 3
	memoryRead      = "memory.read"
)

// processCalls resolves the unresolved calls of the last assistant message,
// one at a time and in order. Calls that need an approval are collected and
// requested together at the end, which releases the job. stop means the job
// was released or must not continue.
func (r *Runner) processCalls(ctx context.Context, claim store.Claim, env tools.Env, cp *Checkpoint) (bool, error) {
	byCall, err := r.approvalsByCall(ctx, claim)
	if err != nil {
		return true, err
	}
	var pending []approvals.Pending
	for _, c := range cp.Unresolved() {
		var stop bool
		if a, ok := byCall[c.ID]; ok {
			stop, err = r.resolveApproval(ctx, claim, env, cp, c, a)
		} else {
			stop, err = r.resolveNew(ctx, claim, env, cp, c, &pending)
		}
		if stop || err != nil {
			return true, err
		}
	}
	if len(pending) == 0 {
		return false, nil
	}
	// a skills.use after a collected call may have hidden its tool
	pending, stop, err := r.allowedPending(ctx, claim, cp, pending)
	if stop || err != nil || len(pending) == 0 {
		return stop, err
	}
	return r.request(ctx, claim, cp, pending)
}

func (r *Runner) approvalsByCall(ctx context.Context, claim store.Claim) (map[string]store.Approval, error) {
	var list []store.Approval
	if err := r.d.Store.View(ctx, func(tx store.Tx) error {
		var err error
		list, err = tx.ListApprovals(claim.Job.UserID, store.ApprovalFilter{JobID: claim.Job.ID, Limit: 500})
		return err
	}); err != nil {
		return nil, fmt.Errorf("agent: list approvals: %w", err)
	}
	out := make(map[string]store.Approval, len(list))
	for _, a := range list {
		out[a.CallID] = a
	}
	return out, nil
}

// resolveNew classifies a call that has no approval yet and runs, denies or
// collects it.
func (r *Runner) resolveNew(ctx context.Context, claim store.Claim, env tools.Env, cp *Checkpoint, c llm.ToolCall, pending *[]approvals.Pending) (bool, error) {
	if c.Name == store.SkillsUseTool {
		return r.useSkill(ctx, claim, env, cp, c)
	}
	// Prepare may already call oCIS
	if stop, err := r.toolCheck(ctx, claim, &env); stop || err != nil {
		return true, err
	}
	call := approvals.Call{ID: c.ID, Tool: c.Name, Args: json.RawMessage(c.Arguments)}
	d, err := r.d.Gate.Classify(ctx, claim, env, call)
	if err != nil {
		return r.runError(ctx, claim, c.Name, err)
	}
	if d.Kind == approvals.KindDeny {
		return r.deny(ctx, claim, cp, c, d.Reason)
	}
	if cp.NoteCall(c.ID, c.Name+"\x00"+d.ArgsHash) >= loopLimit {
		return true, r.fail(ctx, claim, ReasonLoop)
	}
	switch {
	case d.Kind == approvals.KindApprove:
		*pending = append(*pending, approvals.Pending{Call: call, Decision: d})
		return false, nil
	case d.Risk == tools.RiskRead:
		return r.runRead(ctx, claim, env, cp, c, d, call)
	}
	out, err := r.d.Executor.RunAuto(ctx, claim, env, d, call)
	return r.applyOutcome(ctx, claim, env, cp, c.Name, c.ID, out, err, true)
}

// runRead runs a read. A failure the executor did not record gives the model
// a constant text, never the error.
func (r *Runner) runRead(ctx context.Context, claim store.Claim, env tools.Env, cp *Checkpoint, c llm.ToolCall, d approvals.Decision, call approvals.Call) (bool, error) {
	out, err := r.d.Executor.RunRead(ctx, claim, env, d, call)
	if err == nil {
		return r.applyOutcome(ctx, claim, env, cp, c.Name, c.ID, out, nil, false)
	}
	// the model gets no content: drop what the read may have cached
	if ferr := r.forgetRead(ctx, env, c.Name, c.Arguments); ferr != nil {
		return true, errors.Join(err, ferr)
	}
	switch {
	case isCtxErr(ctx, err), lost(err),
		errors.Is(err, approvals.ErrBadCall), errors.Is(err, approvals.ErrTampered), errors.Is(err, approvals.ErrNotAllowed):
		return r.runError(ctx, claim, c.Name, err)
	}
	if errors.Is(err, ocisclient.ErrUnauthorized) {
		return true, r.unauthorized(ctx, claim)
	}
	text, _ := RenderResult(c.Name, "failed", tools.Result{}, toolFailedText)
	step := store.JobStep{JobID: claim.Job.ID, Kind: "tool", Tool: c.Name, CallID: c.ID, Status: "failed", Summary: toolFailedText}
	return r.record(ctx, claim, cp, c.ID, text, &step, nil)
}

// forgetRead drops the cached ETag of a memory.read whose content the model
// does not get.
func (r *Runner) forgetRead(ctx context.Context, env tools.Env, tool, arguments string) error {
	if tool != memoryRead {
		return nil
	}
	var a struct {
		Name string `json:"name"`
	}
	if json.Unmarshal([]byte(arguments), &a) != nil || a.Name == "" {
		return nil
	}
	return r.forget(ctx, env, a.Name)
}

// forget drops a cached memory ETag. It runs detached from ctx: it must also
// happen when the job's context has just ended.
func (r *Runner) forget(ctx context.Context, env tools.Env, name string) error {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	err := env.Memory.Forget(fctx, session(env), name)
	if err != nil && !errors.Is(err, memory.ErrInvalidName) { // a bad name was never cached
		return fmt.Errorf("agent: forget memory read: %w", err)
	}
	return nil
}

// resolveApproval follows a call that already has an approval row.
func (r *Runner) resolveApproval(ctx context.Context, claim store.Claim, env tools.Env, cp *Checkpoint, c llm.ToolCall, a store.Approval) (bool, error) {
	for range 2 {
		switch a.State {
		case store.ApprovalRejected:
			text, _ := RenderResult(a.Tool, "rejected", tools.Result{}, ReasonRejectedByUser)
			step := store.JobStep{
				JobID: claim.Job.ID, Kind: "tool", Tool: a.Tool, CallID: c.ID, Status: "rejected",
				Summary: ReasonRejectedByUser, ApprovalID: a.ID,
			}
			return r.record(ctx, claim, cp, c.ID, text, &step, nil)
		case store.ApprovalPending:
			// a job that still runs must have no pending approval: never
			// execute, try again later
			return true, r.backoff(ctx, claim)
		}
		var afterWrite func(context.Context, bool)
		refused, resumable := false, true
		if a.State == store.ApprovalApproved || a.State == store.ApprovalExecuting {
			// a tool the job no longer allows is not run (Run settles an
			// approved one failed, and a suspended one as stopped without
			// resuming it): no checks or own-write marks for a new run
			jc, err := r.jobContext(ctx, claim.Job)
			if err != nil {
				return true, err
			}
			refused = a.State == store.ApprovalApproved && !jc.skill.Allows(a.Tool)
			resumable = jc.skill.Allows(a.Tool)
		}
		if !refused && (a.State == store.ApprovalApproved || a.State == store.ApprovalExecuting) {
			// about to execute or reconcile
			if stop, err := r.toolCheck(ctx, claim, &env); stop || err != nil {
				return true, err
			}
			if r.d.OwnWrites != nil && (a.State == store.ApprovalApproved || (resumable && r.suspended(ctx, claim, a))) {
				// never executed before, or a suspension this claim resumes:
				// a Done outcome is this run's write
				args := a.ExecArgs()
				multi := false
				if t, ok := r.d.Registry.Get(a.Tool); ok {
					multi = tools.IsMultiRequest(t)
				}
				afterWrite = r.d.OwnWrites.BeforeWrite(ctx, env, tools.TargetPaths(args), tools.WaitPaths(a.Tool, args), multi)
				// its checks take a while: look at the kill switch, the
				// pause and the credentials again right before the write
				if stop, err := r.toolCheck(ctx, claim, &env); stop || err != nil {
					if afterWrite != nil {
						afterWrite(ctx, false)
					}
					return true, err
				}
			}
		}
		env.Stopped = r.stopCheck(claim)
		env.Guard = func(ctx context.Context) error { return r.leaseHeld(ctx, claim) }
		out, err := withWriteHook(ctx, afterWrite, func() (approvals.Outcome, error) {
			return r.d.Executor.Run(ctx, claim, env, a.ID)
		})
		if err == nil && a.State == store.ApprovalExpired && a.DecidedBy == "" {
			// expired while pending (ExpireAndResume writes no step); an
			// approval that expired after the decision got its step from
			// the executor
			text, _ := RenderResult(a.Tool, out.State.String(), tools.Result{}, out.Reason)
			step := store.JobStep{
				JobID: claim.Job.ID, Kind: "tool", Tool: a.Tool, CallID: c.ID, Status: out.State.String(),
				Summary: out.Reason, ApprovalID: a.ID,
			}
			return r.record(ctx, claim, cp, c.ID, text, &step, nil)
		}
		if !errors.Is(err, approvals.ErrNotApproved) {
			return r.applyOutcome(ctx, claim, env, cp, a.Tool, c.ID, out, err, false)
		}
		if err := r.d.Store.View(ctx, func(tx store.Tx) error {
			var err error
			a, err = tx.GetApproval(claim.Job.UserID, a.ID)
			return err
		}); err != nil {
			return true, fmt.Errorf("agent: reload approval: %w", err)
		}
	}
	return true, errors.New("agent: the approval did not settle")
}

// suspended reports whether an executing approval's call was suspended by a
// pause (its record is marked): the executor resumes it now. A read error
// counts as not suspended (no own-writes hook: one follow-up review at most).
func (r *Runner) suspended(ctx context.Context, claim store.Claim, a store.Approval) bool {
	if a.State != store.ApprovalExecuting {
		return false
	}
	var rec store.IdemRecord
	err := r.d.Store.View(ctx, func(tx store.Tx) error {
		var err error
		rec, err = tx.GetIdempotent(claim.Job.UserID, a.ExecIdemKey())
		return err
	})
	return err == nil && rec.State == store.IdemStarted && rec.Suspended
}

// withWriteHook runs run and then the own-writes hook (if any), from a
// defer: a panic in run still ends the hook's marks (done false).
func withWriteHook(ctx context.Context, after func(context.Context, bool), run func() (approvals.Outcome, error)) (out approvals.Outcome, err error) {
	if after != nil {
		done := false
		defer func() { after(ctx, done) }()
		out, err = run()
		done = err == nil && out.State == approvals.OutcomeDone
		return out, err
	}
	return run()
}

// stopCheck returns the tools.Env.Stopped of one call: at most every
// Config.StopCheckEvery it re-reads the kill switch, the pause, proactive
// work for a proactive job (streamCheck) and whether the job still runs
// under this claim's lease. A pause (the lease still held) returns
// tools.ErrPause: the executor suspends the call and the runner requeues
// the job, and the next claim resumes it. A lost lease is
// tools.ErrLeaseLost (leaseHeld). Any other hit settles the call with what
// ran; the job is then handled by the next gateCheck (or has ended
// already). A read error of the kill switch or the pause is no
// reason to stop; the lease check fails closed (leaseHeld).
func (r *Runner) stopCheck(claim store.Claim) func(context.Context) error {
	var mu sync.Mutex
	var last time.Time // zero: the first item is checked too
	return func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if now := r.cfg.Now(); r.cfg.StopCheckEvery >= 0 && now.Sub(last) < r.cfg.StopCheckEvery {
			return nil
		}
		last = r.cfg.Now()
		switch why := r.streamCheck(ctx, claim); why {
		case stopNone:
		case stopPaused:
			// the lease is still ours (the pause leaves the job running):
			// suspend, unless the job ended meanwhile
			if err := r.leaseHeld(ctx, claim); err != nil {
				return err
			}
			return fmt.Errorf("%w: the user's agent is paused", tools.ErrPause)
		default:
			return errStopRequested
		}
		return r.leaseHeld(ctx, claim)
	}
}

// leaseHeld checks that the job still runs under the claim's lease (one
// AssertLease view). It is the per-item check of stopCheck and, unthrottled,
// tools.Env.Guard right before every changing request of a long call, so a
// worker that lost the job sends nothing more after it noticed: a moved
// fence (another claim) is tools.ErrLeaseLost (the executor tries to
// suspend, which fails, leaving the record started for the new holder), an
// ended job errStopRequested (settled with what ran), the end of ctx that
// error (suspended), and any other read error fails CLOSED as a pause
// (suspended under the lease, the job requeued like a pause).
func (r *Runner) leaseHeld(ctx context.Context, claim store.Claim) error {
	assert := func() error {
		return r.d.Store.View(ctx, func(tx store.Tx) error {
			return tx.AssertLease(claim.Job.UserID, claim.Job.ID, claim.Fence)
		})
	}
	err := assert()
	if err != nil && ctx.Err() == nil && !errors.Is(err, store.ErrFenceLost) && !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrNotFound) {
		err = assert() // a read error: once more before failing closed
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrFenceLost):
		return fmt.Errorf("agent: %w", tools.ErrLeaseLost)
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrNotFound):
		return errStopRequested
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return fmt.Errorf("%w: %w", tools.ErrPause, errLeaseUnreadable)
}

// errLeaseUnreadable: the lease check failed to read twice; the call is
// suspended and the job requeued after RequeueDelay (not a user's pause).
var errLeaseUnreadable = errors.New("agent: the lease could not be checked")

var errStopRequested = errors.New("agent: the job must stop")

// suspendBackoff is the delay of a suspension that is retried soon (a 401,
// a lease check or an oCIS check that failed): RequeueDelay doubled per run
// of the job, capped at maxRequeueDelay, since every claim counts towards
// MaxRuns and an outage must not use them up within minutes (with the
// defaults, 20 runs span about 2.5 hours).
func (r *Runner) suspendBackoff(claim store.Claim) time.Duration {
	return requeueDelay(r.cfg.RequeueDelay, claim.Job.Runs)
}

// applyOutcome renders an executor outcome as the call's tool message.
func (r *Runner) applyOutcome(ctx context.Context, claim store.Claim, env tools.Env, cp *Checkpoint, tool, callID string, out approvals.Outcome, err error, auditDiff bool) (bool, error) {
	var deferred *approvals.DeferredError
	switch {
	case err != nil && ctx.Err() != nil && (errors.As(err, &deferred) || errors.Is(err, approvals.ErrSuspended)):
		// stopped by the end of the run (a shutdown): the worker requeues
		return true, ctx.Err()
	case errors.As(err, &deferred):
		// a record an earlier claim left (an approved call or an automatic
		// write): wait until its worker has stopped (unless its process
		// stalled between its lease check and sending), then the next
		// claim reconciles it
		return true, r.requeue(ctx, claim, deferred.Delay)
	case errors.Is(err, approvals.ErrSuspended) && errors.Is(err, ocisclient.ErrUnauthorized):
		// oCIS refused the credentials before the request did anything:
		// suspended; report the 401 and try again soon. A token our own
		// renewal just replaced is still fine, and credentials found invalid
		// pause the user, so the job is not claimed before they work again
		r.reportUnauthorized(ctx, claim)
		return true, r.requeue(ctx, claim, r.suspendBackoff(claim))
	case errors.Is(err, approvals.ErrSuspended) && (errors.Is(err, errLeaseUnreadable) || errors.Is(err, tools.ErrCheckFailed)):
		// the database failed to answer the lease check, or oCIS a check
		// before an item (nothing of it was sent): try again soon
		return true, r.requeue(ctx, claim, r.suspendBackoff(claim))
	case errors.Is(err, approvals.ErrSuspended):
		// stopped cleanly between items: the approval stays executing and
		// the next claim resumes the call; requeue like gateCheck's pause
		return true, r.requeue(ctx, claim, r.cfg.PausedDelay)
	}
	if err != nil {
		if errors.Is(out.Err, ocisclient.ErrUnauthorized) {
			// the outcome was not recorded, but the 401 is still news
			r.reportUnauthorized(ctx, claim)
		}
		return r.runError(ctx, claim, tool, err)
	}
	text, truncated := RenderResult(tool, out.State.String(), out.Result, out.Reason)
	if tool == memoryRead {
		for _, key := range truncated {
			if name, ok := strings.CutPrefix(key, "memory:"); ok {
				if err := r.forget(ctx, env, name); err != nil {
					return true, err
				}
			}
		}
	}
	var events []audit.Event
	if auditDiff && out.Result.Diff != "" {
		events = append(events, audit.Event{
			Kind: audit.KindMemoryChanged, Tool: tool, Outcome: out.State.String(), Detail: textcap.Cut(out.Result.Diff, maxDiffDetail),
		})
	}
	if stop, err := r.record(ctx, claim, cp, callID, text, nil, events); stop || err != nil {
		if tool == memoryRead && out.State == approvals.OutcomeDone {
			// the result was not saved, so the model never sees it
			for _, b := range out.Result.Blocks {
				if ferr := r.forget(ctx, env, b.Path); ferr != nil {
					err = errors.Join(err, ferr)
				}
			}
		}
		return true, err
	}
	if errors.Is(out.Err, ocisclient.ErrUnauthorized) {
		return true, r.unauthorized(ctx, claim)
	}
	return false, nil
}

// runError maps an error of the gate or the executor. Every path stops.
func (r *Runner) runError(ctx context.Context, claim store.Claim, tool string, err error) (bool, error) {
	switch {
	case isCtxErr(ctx, err):
		return true, err
	case errors.Is(err, approvals.ErrTampered):
		return true, r.end(ctx, claim, ending{
			state: store.JobFailed, reason: ReasonInternal,
			events: []audit.Event{{Kind: audit.KindTampered, Tool: tool, Outcome: "refused"}},
		})
	case errors.Is(err, approvals.ErrWrongJob), errors.Is(err, approvals.ErrBadCall), errors.Is(err, approvals.ErrNotAllowed),
		errors.Is(err, store.ErrNotFound):
		return true, r.fail(ctx, claim, ReasonInternal)
	case errors.Is(err, ocisclient.ErrUnauthorized):
		return true, r.unauthorized(ctx, claim)
	}
	return true, fmt.Errorf("agent: run tool: %w", err)
}

// deny answers a refused call and audits the refusal.
func (r *Runner) deny(ctx context.Context, claim store.Claim, cp *Checkpoint, c llm.ToolCall, reason string) (bool, error) {
	text, _ := RenderResult(c.Name, "denied", tools.Result{}, reason)
	detail := textcap.Cut(reason, maxDeniedDetail)
	step := store.JobStep{JobID: claim.Job.ID, Kind: "tool", Tool: c.Name, CallID: c.ID, Status: "denied", Summary: detail}
	ev := audit.Event{Kind: audit.KindPolicyDenied, Tool: c.Name, Outcome: "denied", Detail: detail}
	return r.record(ctx, claim, cp, c.ID, text, &step, []audit.Event{ev})
}

// record appends the tool message for callID and saves the checkpoint, with
// an optional step and audit events, in one transaction that starts with
// AssertLease.
func (r *Runner) record(ctx context.Context, claim store.Claim, cp *Checkpoint, callID, text string, step *store.JobStep, events []audit.Event) (bool, error) {
	return r.recordWith(ctx, claim, cp, callID, text, step, events, nil)
}

// errTooLargeInTx is a checkpoint that became too large inside recordWith's
// transaction.
var errTooLargeInTx = errors.New("agent: checkpoint too large")

// recordWith is record with also, if set, run in the same transaction after
// AssertLease: it makes the tool message's text there (from what it wrote,
// replacing text), and the checkpoint is encoded after it.
func (r *Runner) recordWith(ctx context.Context, claim store.Claim, cp *Checkpoint, callID, text string, step *store.JobStep, events []audit.Event, also func(store.Tx) (string, error)) (bool, error) {
	base := len(cp.Messages)
	var raw []byte
	if also == nil {
		cp.Messages = append(cp.Messages, llm.Message{Role: llm.RoleTool, ToolCallID: callID, Content: text})
		var err error
		if raw, err = cp.Marshal(); err != nil {
			return true, r.fail(ctx, claim, ReasonTooLarge)
		}
	}
	j := claim.Job
	if err := r.d.Store.InTx(ctx, func(tx store.Tx) error {
		if err := tx.AssertLease(j.UserID, j.ID, claim.Fence); err != nil {
			return err
		}
		if also != nil {
			text, err := also(tx)
			if err != nil {
				return err
			}
			cp.Messages = append(cp.Messages[:base], llm.Message{Role: llm.RoleTool, ToolCallID: callID, Content: text})
			if raw, err = cp.Marshal(); err != nil {
				return errTooLargeInTx
			}
		}
		for _, ev := range events {
			ev.UserID, ev.JobID, ev.TS = j.UserID, j.ID, r.cfg.Now()
			if _, err := tx.AppendAudit(ev); err != nil {
				return err
			}
		}
		if step != nil {
			if _, err := tx.AppendStep(*step, claim.Fence); err != nil {
				return err
			}
		}
		return tx.SaveCheckpoint(j.UserID, j.ID, raw, claim.Fence)
	}); err != nil {
		if errors.Is(err, errTooLargeInTx) {
			return true, r.fail(ctx, claim, ReasonTooLarge)
		}
		return true, fmt.Errorf("agent: record tool result: %w", err)
	}
	return false, nil
}

// request asks for the collected approvals, which releases the job. Over the
// job's action limit, every collected call is denied instead.
func (r *Runner) request(ctx context.Context, claim store.Claim, cp *Checkpoint, pending []approvals.Pending) (bool, error) {
	raw, err := cp.Marshal()
	if err != nil {
		return true, r.fail(ctx, claim, ReasonTooLarge)
	}
	_, err = r.d.Gate.Request(ctx, claim, pending, raw)
	switch {
	case err == nil:
		r.d.Queue.Wake()
		return true, nil
	case errors.Is(err, approvals.ErrActionLimit):
		for _, p := range pending {
			c := llm.ToolCall{ID: p.Call.ID, Name: p.Call.Tool}
			if stop, err := r.deny(ctx, claim, cp, c, actionLimitText); stop || err != nil {
				return true, err
			}
		}
		return false, nil
	case errors.Is(err, approvals.ErrBadCall), errors.Is(err, approvals.ErrNotAllowed):
		return true, r.fail(ctx, claim, ReasonInternal)
	case isCtxErr(ctx, err):
		return true, err
	}
	return true, fmt.Errorf("agent: request approvals: %w", err)
}
