package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// Errors for approvals that must not be executed.
var (
	// ErrWrongJob: the approval belongs to another job than the claim's.
	ErrWrongJob = errors.New("approvals: the approval belongs to another job")
	// ErrNotApproved: the approval is pending or rejected.
	ErrNotApproved = errors.New("approvals: the approval is not approved")
	// ErrSuspended: a long call stopped cleanly between two of its items
	// (nothing of it in flight): for a pause, a failed lease check, or its
	// context ending (a shutdown drain). Its record stays started (marked
	// suspended under the lease, with the items so far) and its approval
	// executing; the caller requeues the job like a pause (or, when its
	// context ended, returns as for a shutdown), and the next Run resumes
	// the call at once with those records (ExecInfo.Prior), without
	// waiting for RetrySettle.
	ErrSuspended = errors.New("approvals: the call was suspended between its items")
	// ErrTampered: the stored approval does not match its own hash,
	// idempotency key or risk, or names an unknown tool.
	ErrTampered = errors.New("approvals: the stored approval does not match its hash, key or risk")
)

// maxReason caps every model-visible reason, in bytes.
const maxReason = 500

const reasonStopped = "the job was stopped before every item ran; the items not run were not started"

const expiredReason = "the approval expired before the action could be executed"

// OutcomeState is how a call ended.
type OutcomeState int

// Outcome states.
const (
	OutcomeDone OutcomeState = iota
	OutcomeFailed
	OutcomeUnknown
	OutcomeExpired
)

func (s OutcomeState) String() string {
	switch s {
	case OutcomeDone:
		return "done"
	case OutcomeFailed:
		return "failed"
	case OutcomeUnknown:
		return "unknown"
	case OutcomeExpired:
		return "expired"
	}
	return "invalid"
}

// Outcome is what the runner gets back from the executor. Reason is safe to
// show to the model. Err is the underlying error for the runner only (it may
// match ocisclient.ErrUnauthorized); it is never shown to the model.
type Outcome struct {
	State      OutcomeState
	Result     tools.Result
	Reason     string
	Reconciled bool // from a stored record or a reconcile, not from a fresh call
	// Stopped: done, but stopped between its items (stored as "stopped")
	Stopped bool
	Err     error
	// resumed: a suspended attempt ran under the resume rules (a retry),
	// so its suspension records it and the resume keeps them
	resumed bool
}

// stored is the JSON kept in the idempotency record and the approval result
// (written here, read with store.DecodeOutcome).
type stored struct {
	Outcome string        `json:"outcome"`
	Result  *tools.Result `json:"result,omitempty"`
	Reason  string        `json:"reason,omitempty"`
	Stopped bool          `json:"stopped,omitempty"`
}

func encode(o Outcome) json.RawMessage {
	s := stored{Outcome: o.State.String(), Reason: o.Reason, Stopped: o.Stopped && o.State == OutcomeDone}
	if o.State == OutcomeDone || len(o.Result.Items) > 0 { // item records are kept whatever the outcome
		r := o.Result
		s.Result = &r
	}
	b, _ := json.Marshal(s)
	return b
}

func decodeOutcome(raw json.RawMessage) Outcome {
	s, err := store.DecodeOutcome(raw) // the one decoder every reader of a stored outcome uses
	if err != nil {
		return Outcome{State: OutcomeUnknown, Reason: "the stored outcome is unreadable; please verify the action", Reconciled: true}
	}
	o := Outcome{Reason: s.Reason, Reconciled: true, Stopped: s.Stopped}
	if s.Result != nil {
		o.Result = tools.Result{Summary: s.Result.Summary, Diff: s.Result.Diff}
		if s.Result.Blocks != nil {
			o.Result.Blocks = make([]tools.Block, len(s.Result.Blocks))
			for i, b := range s.Result.Blocks {
				o.Result.Blocks[i] = tools.Block(b) // fails to compile if the shapes drift apart
			}
		}
		if s.Result.Items != nil {
			o.Result.Items = make([]tools.ItemRecord, len(s.Result.Items))
			for i, it := range s.Result.Items {
				o.Result.Items[i] = tools.ItemRecord(it)
			}
		}
	}
	switch s.Outcome {
	case "done":
		o.State = OutcomeDone
	case "failed":
		o.State = OutcomeFailed
	case "expired":
		o.State = OutcomeExpired
	default:
		o.State = OutcomeUnknown
	}
	return o
}

// detail is the trusted one-line text of an outcome for audit and steps (a
// done outcome with a reason, a stopped batch, carries both).
func (o Outcome) detail() string {
	if o.State == OutcomeDone {
		if o.Reason != "" {
			return o.Result.Summary + "; " + o.Reason
		}
		return o.Result.Summary
	}
	return o.Reason
}

// Executor runs approved and auto-allowed calls under the two-transaction
// protocol.
type Executor struct {
	st   store.Store
	reg  *tools.Registry
	cfg  Config
	hook func(stage string) error // tests: an error simulates a crash at a boundary
}

// NewExecutor returns an executor over the store and the tool registry.
func NewExecutor(st store.Store, reg *tools.Registry, cfg Config) (*Executor, error) {
	if st == nil || reg == nil {
		return nil, errors.New("approvals: a store and a tool registry are required")
	}
	return &Executor{st: st, reg: reg, cfg: cfg.withDefaults()}, nil
}

func (x *Executor) at(stage string) error {
	if x.hook == nil {
		return nil
	}
	return x.hook(stage)
}

func (x *Executor) event(tx store.Tx, ev audit.Event) error {
	ev.TS = x.cfg.Now()
	_, err := tx.AppendAudit(ev)
	return err
}

// job is one execution: everything the protocol needs, from the stored
// approval or from an auto-allowed decision.
type job struct {
	tool       tools.Tool
	callID     string
	args       json.RawMessage
	argsHash   string
	idemKey    string
	targetETag string
	risk       tools.Risk
	approval   *store.Approval
	claim      store.Claim        // set by exec: a retry re-checks the job's set
	prior      []tools.ItemRecord // the records of a suspended attempt being resumed
}

func (j job) info() tools.ExecInfo {
	return tools.ExecInfo{IdemKey: j.idemKey, TargetETag: j.targetETag, Prior: j.prior}
}

// Run executes the approval with this id for the claimed job. An approved
// call whose tool is no longer in the job's set (a skill narrowed it after
// the approval was requested) is not made: the approval is settled failed
// with NotAvailableText in one fenced transaction (with policy_denied and
// the step) in transaction A's place, and that failed Outcome is returned
// with a nil error, so the job goes on. An executing one is still reconciled.
func (x *Executor) Run(ctx context.Context, claim store.Claim, env tools.Env, approvalID string) (Outcome, error) {
	var a store.Approval
	if err := x.st.View(ctx, func(tx store.Tx) error {
		var err error
		a, err = tx.GetApproval(claim.Job.UserID, approvalID)
		return err
	}); err != nil {
		return Outcome{}, err
	}
	if a.JobID != claim.Job.ID {
		return Outcome{}, ErrWrongJob
	}
	switch a.State {
	case store.ApprovalApproved, store.ApprovalExecuting:
	case store.ApprovalExecuted, store.ApprovalFailed, store.ApprovalUnknown:
		return decodeOutcome(a.Result), nil
	case store.ApprovalExpired:
		return Outcome{State: OutcomeExpired, Reason: expiredReason, Reconciled: true}, nil
	default:
		return Outcome{}, fmt.Errorf("%w: it is %s", ErrNotApproved, a.State)
	}
	tool, ok := x.reg.Get(a.Tool)
	if !ok {
		return Outcome{}, fmt.Errorf("%w: unknown tool", ErrTampered)
	}
	if h, err := tools.ArgsHash(a.Args); err != nil || h != a.ArgsHash {
		return Outcome{}, fmt.Errorf("%w: arguments hash", ErrTampered)
	}
	if tools.IdemKey(a.JobID, a.CallID, a.ArgsHash) != a.IdemKey {
		return Outcome{}, fmt.Errorf("%w: idempotency key", ErrTampered)
	}
	if tool.Risk(a.Args).String() != a.Risk {
		return Outcome{}, fmt.Errorf("%w: risk", ErrTampered)
	}
	if a.Partial() {
		// what executes is the approved subset: it must be exactly what the
		// tool builds from the original for its items, with its own hash
		// and key
		if err := tools.VerifySubset(tool, a.JobID, a.CallID, a.Args, a.ApprovedArgs, a.ApprovedArgsHash, a.ApprovedIdemKey); err != nil {
			return Outcome{}, fmt.Errorf("%w: approved subset", ErrTampered)
		}
	}
	if a.State == store.ApprovalApproved && !x.cfg.Now().Before(a.ExpiresAt) {
		return x.expire(ctx, claim, a)
	}
	// The risk is the proposal's (a.Risk, verified above) also for a partial
	// approval: approval_decided, action_executed and the orphan settlement
	// all record the risk the user was shown, even when the ticked items
	// alone would be lower.
	out, err := x.exec(ctx, claim, env, job{
		tool: tool, callID: a.CallID, args: a.ExecArgs(), argsHash: a.ExecArgsHash(), idemKey: a.ExecIdemKey(),
		targetETag: a.TargetETag, risk: tool.Risk(a.Args), approval: &a,
	})
	if errors.Is(err, ErrNotAllowed) && a.State == store.ApprovalApproved {
		// transaction A refused it and changed nothing
		return x.refuse(ctx, claim, a)
	}
	return out, err
}

// refuse settles an approved approval whose tool the job no longer allows
// as failed, in one fenced transaction that re-checks the job's set.
func (x *Executor) refuse(ctx context.Context, claim store.Claim, a store.Approval) (Outcome, error) {
	out := Outcome{State: OutcomeFailed, Reason: NotAvailableText}
	err := x.st.InTx(ctx, func(tx store.Tx) error {
		if err := tx.AssertLease(a.UserID, a.JobID, claim.Fence); err != nil {
			return err
		}
		if err := allowed(tx, claim, a.Tool); !errors.Is(err, ErrNotAllowed) {
			if err == nil {
				return fmt.Errorf("approvals: the job's tools changed while refusing a call: %w", store.ErrConflict)
			}
			return err
		}
		if _, err := tx.TransitionApproval(a.UserID, a.ID, store.ApprovalApproved, store.ApprovalFailed, store.ApprovalPatch{Result: encode(out)}); err != nil {
			return err
		}
		if err := x.event(tx, audit.Event{
			UserID: a.UserID, JobID: a.JobID, Kind: audit.KindPolicyDenied, Tool: a.Tool, Risk: a.Risk,
			ArgsHash: a.ArgsHash, Outcome: "denied", Detail: "approval=" + a.ID + " " + NotAvailableText,
		}); err != nil {
			return err
		}
		_, err := tx.AppendStep(store.JobStep{
			JobID: a.JobID, Kind: "tool", Tool: a.Tool, CallID: a.CallID, Status: out.State.String(),
			Summary: out.Reason, ApprovalID: a.ID,
		}, claim.Fence)
		return err
	})
	if err != nil {
		return Outcome{}, err
	}
	return out, nil
}

// expire moves an approved but overdue approval to expired in one fenced
// transaction.
func (x *Executor) expire(ctx context.Context, claim store.Claim, a store.Approval) (Outcome, error) {
	out := Outcome{State: OutcomeExpired, Reason: expiredReason}
	err := x.st.InTx(ctx, func(tx store.Tx) error {
		if err := tx.AssertLease(a.UserID, a.JobID, claim.Fence); err != nil {
			return err
		}
		if _, err := tx.TransitionApproval(a.UserID, a.ID, store.ApprovalApproved, store.ApprovalExpired, store.ApprovalPatch{Result: encode(out)}); err != nil {
			return err
		}
		if err := x.event(tx, audit.Event{
			UserID: a.UserID, JobID: a.JobID, Kind: audit.KindApprovalExpired, Tool: a.Tool, Risk: a.Risk,
			ArgsHash: a.ArgsHash, Outcome: "expired", Detail: "approval=" + a.ID + " was not executed",
		}); err != nil {
			return err
		}
		_, err := tx.AppendStep(store.JobStep{
			JobID: a.JobID, Kind: "tool", Tool: a.Tool, CallID: a.CallID, Status: out.State.String(),
			Summary: out.Reason, ApprovalID: a.ID,
		}, claim.Fence)
		return err
	})
	if err != nil {
		return Outcome{}, err
	}
	return out, nil
}

// RunAuto executes an auto-allowed write (a write-risk tool that reports
// AutoAllowed, that is a memory write) under the same protocol, without an
// approval. The decision must come from Classify for this claim and call. A
// tool outside the job's set is refused in transaction A (ErrNotAllowed, nothing
// changes) unless an earlier start left an idempotency record, which is
// reconciled.
func (x *Executor) RunAuto(ctx context.Context, claim store.Claim, env tools.Env, d Decision, call Call) (Outcome, error) {
	if d.Kind != KindAllow || d.Tool == nil || d.Risk != tools.RiskWrite || !d.Tool.AutoAllowed() {
		return Outcome{}, fmt.Errorf("%w: only auto-allowed writes run without an approval", ErrBadCall)
	}
	if d.IdemKey != tools.IdemKey(claim.Job.ID, call.ID, d.ArgsHash) {
		return Outcome{}, fmt.Errorf("%w: the decision was not made for this job and call", ErrBadCall)
	}
	if t, ok := x.reg.Get(call.Tool); !ok || t.Name() != d.Tool.Name() {
		return Outcome{}, fmt.Errorf("%w: the decision is for another tool than the call", ErrBadCall)
	}
	if h, err := tools.ArgsHash(d.Args); err != nil || h != d.ArgsHash {
		return Outcome{}, fmt.Errorf("%w: arguments hash", ErrTampered)
	}
	if d.Tool.Risk(d.Args) != tools.RiskWrite {
		return Outcome{}, fmt.Errorf("%w: the risk is not write", ErrBadCall)
	}
	return x.exec(ctx, claim, env, job{
		tool: d.Tool, callID: call.ID, args: d.Args, argsHash: d.ArgsHash, idemKey: d.IdemKey, risk: d.Risk,
	})
}

// RunRead executes a read: no protocol is needed, but the call is audited and
// recorded as a step. A refusal is a failed outcome the model reads; any
// other error is returned to the runner and nothing is recorded. A tool
// outside the job's set is refused before it runs (ErrNotAllowed).
func (x *Executor) RunRead(ctx context.Context, claim store.Claim, env tools.Env, d Decision, call Call) (Outcome, error) {
	if d.Kind != KindAllow || d.Tool == nil || d.Risk != tools.RiskRead {
		return Outcome{}, fmt.Errorf("%w: RunRead only runs reads", ErrBadCall)
	}
	if d.IdemKey != tools.IdemKey(claim.Job.ID, call.ID, d.ArgsHash) {
		return Outcome{}, fmt.Errorf("%w: the decision was not made for this job and call", ErrBadCall)
	}
	if t, ok := x.reg.Get(call.Tool); !ok || t != d.Tool {
		return Outcome{}, fmt.Errorf("%w: the decision is for another tool than the call", ErrBadCall)
	}
	if h, err := tools.ArgsHash(d.Args); err != nil || h != d.ArgsHash {
		return Outcome{}, fmt.Errorf("%w: arguments hash", ErrTampered)
	}
	if d.Tool.Risk(d.Args) != tools.RiskRead {
		return Outcome{}, fmt.Errorf("%w: the risk is not read", ErrBadCall)
	}
	if err := x.st.View(ctx, func(tx store.Tx) error { return allowed(tx, claim, d.Tool.Name()) }); err != nil {
		return Outcome{}, err
	}
	res, err := d.Tool.Execute(ctx, env, d.Args, tools.ExecInfo{IdemKey: d.IdemKey})
	var out Outcome
	switch {
	case err == nil:
		out = Outcome{State: OutcomeDone, Result: res}
	case isDefinitive(err):
		out = Outcome{State: OutcomeFailed, Reason: cutRationale(err.Error(), maxReason)}
	default:
		return Outcome{}, err
	}
	err = x.st.InTx(ctx, func(tx store.Tx) error {
		if _, err := tx.AppendStep(store.JobStep{
			JobID: claim.Job.ID, Kind: "tool", Tool: d.Tool.Name(), CallID: call.ID,
			Status: out.State.String(), Summary: out.detail(),
		}, claim.Fence); err != nil {
			return err
		}
		return x.event(tx, audit.Event{
			UserID: claim.Job.UserID, JobID: claim.Job.ID, Kind: audit.KindToolCall, Tool: d.Tool.Name(), Risk: d.Risk.String(),
			ArgsHash: d.ArgsHash, Cred: env.Creds.Kind(), Outcome: out.State.String(), Detail: out.detail(),
		})
	})
	if err != nil {
		return Outcome{}, err
	}
	return out, nil
}

// statesOf maps an outcome to the idempotency state and the approval state it
// is recorded as. The idempotency store has no unknown state: an unknown
// outcome is finished as failed with {"outcome":"unknown"} in its result.
func statesOf(o Outcome) (store.IdemState, store.ApprovalState) {
	switch o.State {
	case OutcomeDone:
		return store.IdemDone, store.ApprovalExecuted
	case OutcomeUnknown:
		return store.IdemFailed, store.ApprovalUnknown
	}
	return store.IdemFailed, store.ApprovalFailed
}

// isDefinitive reports an error the tool raised on purpose (a refusal, bad
// arguments, a changed target): the call certainly did not do its work.
func isDefinitive(err error) bool {
	return errors.Is(err, tools.ErrRefused) || errors.Is(err, tools.ErrInvalidArgs) || errors.Is(err, tools.ErrTargetChanged)
}

var errUnfinished = errors.New("approvals: a previous attempt did not finish")

// exec runs transaction A, the external call and transaction B. If B fails
// for a reason other than a lost lease, the computed Outcome is returned
// together with the error so that the runner still sees Err (for example a
// 401). An interrupted call (the context ended while a request was in
// flight) returns an error and is never suspended: the items it performed
// are noted on the started record (note), which stays started for the
// next Run to reconcile.
func (x *Executor) exec(ctx context.Context, claim store.Claim, env tools.Env, j job) (Outcome, error) {
	j.claim = claim
	existing, wait, notAllowed, err := x.begin(ctx, claim, j)
	if err != nil {
		return Outcome{}, err
	}
	if wait > 0 {
		return Outcome{}, &DeferredError{Delay: wait}
	}
	if err := x.at("afterA"); err != nil {
		return Outcome{}, err
	}
	var out Outcome
	ownMerged := false // the earlier attempts' records are already merged in
	switch {
	case existing != nil && existing.State != store.IdemStarted:
		// a finished record: B already committed (the approval is final too)
		return decodeOutcome(existing.Result), nil
	case existing != nil && existing.Suspended && badSuspension(existing):
		// a suspension that cannot be read: nobody can tell what ran
		out = Outcome{State: OutcomeUnknown, Reason: reasonBadSuspension}
	case existing != nil && existing.Suspended && (x.suspensionTooOld(existing) || notAllowed):
		// paused for too long, or the job no longer allows the tool: not
		// resumed, settled as stopped with its records
		s, _ := decodeSuspension(existing)
		out = stoppedOutcome(s.Items, s.Resume)
	case existing != nil && existing.Suspended:
		// suspended cleanly under this job's lease after the call had
		// returned: nothing of it is in flight, resume at once (begin
		// cleared the mark and restarted the record's clock), continuing
		// where it stopped, under the rules the suspended attempt ran with
		// (first-attempt rules, or the resume rules of a retry) for every
		// item without a record
		j.prior = ownItems(existing)
		s, _ := decodeSuspension(existing)
		out, err = x.attempt(ctx, env, j, s.Resume)
	case existing != nil:
		// an earlier attempt's definite records (a crashed resume of a
		// suspension) are never run again, also not by the retry
		j.prior = ownItems(existing)
		retried := x.cfg.Now().Sub(existing.StartedAt) < x.cfg.RetrySettle
		out, err = x.resolve(ctx, env, j, errUnfinished, retried, tools.Result{Items: ownItems(existing)})
		ownMerged = true // resolve merged them as its partial
	default:
		out, err = x.attempt(ctx, env, j, false)
	}
	// the records of earlier attempts (a suspended or crashed resume) tell
	// what the call itself did
	own := ownItems(existing)
	if errors.Is(err, ErrSuspended) {
		items := tools.MergeItems(own, out.Result.Items)
		serr := x.suspend(ctx, claim, j, items, out.resumed)
		if serr == nil {
			return Outcome{}, err // ErrSuspended with the stop's cause
		}
		ended, newer := x.jobEnded(ctx, claim)
		if newer != nil {
			// the job ended after a newer claim, which may own the record
			return Outcome{}, newer
		}
		if !ended {
			// lost lease or a failed write: the record stays started for
			// its owner or the orphan pass
			return Outcome{}, serr
		}
		// the job ended and this claim is still the user's last one (a
		// cancel noticed only through the end of the context): no other
		// attempt touched the record, and nothing is in flight, so settle
		// what ran as stopped like the kill switch does (finish checks the
		// fence again)
		out, err = stoppedOutcome(items, out.resumed), nil
	}
	if err != nil {
		if ctx.Err() != nil && len(out.Result.Items) > 0 {
			// interrupted while a request was in flight: never a
			// suspension, but the items performed so far are kept on the
			// started record, so a later reconcile does not take them as
			// merely observed
			x.note(ctx, claim, j, tools.MergeItems(own, out.Result.Items))
		}
		return Outcome{}, err
	}
	if len(own) > 0 && len(out.Result.Items) > 0 && !ownMerged {
		// (MergeItems is idempotent, so a second merge would not lose a
		// contradiction either)
		out.Result = merged(own, out.Result)
	}
	out = leftOut(contradicted(out), j)
	if err := x.finish(ctx, claim, env, j, out); err != nil {
		return out, err
	}
	return out, nil
}

// notRunNotAllowed settles a call that did not happen and that the job's
// set no longer allows.
const notRunNotAllowed = "this tool is no longer available in this job; the action was not run"

// allowed is ErrNotAllowed for a tool outside the job's set (read from the
// database) or one its trigger kind excludes (jobAllows).
func allowed(tx store.Tx, claim store.Claim, tool string) error {
	sk, err := tx.GetJobSkill(claim.Job.UserID, claim.Job.ID)
	if err != nil {
		return fmt.Errorf("approvals: read the job's tools: %w", err)
	}
	if !jobAllows(claim.Job, sk, tool) {
		return fmt.Errorf("%w: %s", ErrNotAllowed, tool)
	}
	return nil
}

// priorOf returns, per item, the first definite record of the given
// record lists (tools.DefiniteRecord), else the item's record from the
// first list; nil without records.
func priorOf(lists ...[]tools.ItemRecord) []tools.ItemRecord {
	var out []tools.ItemRecord
	for _, l := range lists {
		if len(l) > len(out) {
			out = append(out, l[len(out):]...)
		}
	}
	for i := range out {
		for _, l := range lists {
			if i < len(l) && l[i].ID == out[i].ID && tools.DefiniteRecord(l[i]) {
				out[i] = l[i]
				break
			}
		}
	}
	return out
}

// merged returns r with the item records of an earlier attempt merged in
// (tools.MergeItems) and the summary recomputed from the merged records.
func merged(earlier []tools.ItemRecord, r tools.Result) tools.Result {
	if len(r.Items) == 0 && len(earlier) == 0 {
		return r
	}
	r.Items = tools.MergeItems(earlier, r.Items)
	r.Summary = tools.ItemsSummary(r.Items)
	return r
}

// reasonContradicted is the reason of an outcome with an item the call did
// that a later check did not find so.
const reasonContradicted = "an item this call did was not found so by a later check; please verify the items"

// contradicted settles an outcome as unknown (keeping its records) when an
// item record says the call did it but a later check did not find it so:
// the user must verify it.
func contradicted(out Outcome) Outcome {
	if out.State == OutcomeUnknown {
		return out
	}
	for _, it := range out.Result.Items {
		if it.Reason == tools.ReasonItemContradicted {
			return Outcome{State: OutcomeUnknown, Reason: reasonContradicted, Result: itemsOnly(out.Result),
				Reconciled: out.Reconciled, Err: out.Err}
		}
	}
	return out
}

// leftOut tells the model which items of a partial approval the user left
// out (ids only, a fixed text), in the summary of a result with one, else
// in the reason.
func leftOut(out Outcome, j job) Outcome { return leftOutOf(out, j.tool, j.approval) }

func leftOutOf(out Outcome, tool tools.Tool, a *store.Approval) Outcome {
	if a == nil || tool == nil || !a.Partial() {
		return out
	}
	note := tools.LeftOut(tool, a.Args, a.ApprovedArgs)
	if note == "" {
		return out
	}
	if out.State == OutcomeDone || len(out.Result.Items) > 0 {
		out.Result.Summary += "; " + note
	}
	if out.State != OutcomeDone {
		// detail() of an outcome that is not done is its reason: the audit
		// event and the step carry the note too
		out.Reason = cutRationale(out.Reason+" ("+note+")", maxReason)
	}
	return out
}

// suspension is what a suspended record holds: when it was suspended and
// the item records so far. A resumed record keeps it until it finishes.
type suspension struct {
	SuspendedAt time.Time          `json:"suspended_at"`
	Items       []tools.ItemRecord `json:"items"`
	// Resume: the suspended attempt ran under the resume rules (a retry
	// after Reconcile said Retry); its resume does too
	Resume bool `json:"resume,omitempty"`
}

func decodeSuspension(rec *store.IdemRecord) (suspension, bool) {
	var s suspension
	if rec == nil || rec.State != store.IdemStarted || len(rec.Result) == 0 || json.Unmarshal(rec.Result, &s) != nil {
		return suspension{}, false
	}
	return s, true
}

// ownItems returns the item records an earlier attempt left on a started
// record (a suspension, or the note of an interrupted call), or nil.
func ownItems(rec *store.IdemRecord) []tools.ItemRecord {
	s, _ := decodeSuspension(rec)
	return s.Items
}

// suspendedAt is when a suspended record was suspended (zero: unknown,
// which counts as too old).
func suspendedAt(rec *store.IdemRecord) time.Time {
	s, _ := decodeSuspension(rec)
	return s.SuspendedAt
}

// reasonBadSuspension: a suspended record whose payload cannot be read.
const reasonBadSuspension = "the record of the suspended action cannot be read; please verify the action"

// badSuspension reports a suspended record whose payload is unreadable or
// has no suspension time: it is settled unknown, never resumed.
func badSuspension(rec *store.IdemRecord) bool {
	s, ok := decodeSuspension(rec)
	return !ok || s.SuspendedAt.IsZero()
}

// jobEnded reports whether the claim's job has ended (a read error counts
// as not ended: the record then stays open for the orphan pass). For an
// ended job it also checks that this claim is still the user's last one
// (AssertLastClaim): after a takeover the newer claim may own the record (a
// suspension of its own), so a stale attempt must not settle it; newer is
// then the wrapped ErrFenceLost.
func (x *Executor) jobEnded(ctx context.Context, claim store.Claim) (ended bool, newer error) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	err := x.st.View(cctx, func(tx store.Tx) error {
		j, err := tx.GetJob(claim.Job.UserID, claim.Job.ID)
		if err != nil || !j.State.Terminal() {
			return err
		}
		ended = true
		if err := tx.AssertLastClaim(claim.Job.UserID, claim.Job.ID, claim.Fence); errors.Is(err, store.ErrFenceLost) {
			newer = fmt.Errorf("approvals: a newer claim owns the record: %w", err)
		} else if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return false, nil
	}
	return ended, newer
}

// suspensionTooOld reports a suspension past SuspendMaxAge: it is not
// resumed but settled as stopped.
func (x *Executor) suspensionTooOld(rec *store.IdemRecord) bool {
	return x.cfg.Now().Sub(suspendedAt(rec)) > x.cfg.SuspendMaxAge
}

// stoppedOutcome settles the records of a suspended call that is not
// resumed: done and stopped, every item without an own outcome not run.
//
// When the stopped attempt was a retry (resumed: it ran under the resume
// rules after a Retry verdict, so an earlier attempt's request for an item
// may still have landed), an item without a definite record is not "not
// run" but unknown, and so is the outcome: the user verifies it.
func stoppedOutcome(items []tools.ItemRecord, resumed bool) Outcome {
	out := make([]tools.ItemRecord, len(items))
	uncertain := false
	for i, it := range items {
		switch {
		case resumed && !tools.DefiniteRecord(it):
			it.Status, it.Reason = tools.ItemUnknown, tools.ReasonItemRetryStopped
			uncertain = true
		case it.Status != tools.ItemDone && it.Status != tools.ItemFailed && it.Status != tools.ItemSkipped:
			it.Status, it.Reason = tools.ItemSkipped, tools.ReasonItemStopped
		}
		out[i] = it
	}
	res := tools.Result{Summary: tools.ItemsSummary(out), Items: out}
	if uncertain {
		return Outcome{State: OutcomeUnknown, Reason: reasonRetryStopped, Result: res}
	}
	return Outcome{State: OutcomeDone, Stopped: true, Reason: reasonStopped, Result: res}
}

// reasonRetryStopped: a retry stopped before items an earlier attempt may
// have done.
const reasonRetryStopped = "the job was stopped during a retry; items an earlier attempt may have done are unknown; please verify them"

// DeferredError: a started record an earlier claim of this still-active
// job left is held back (Config.ReclaimSettle) until the previous worker
// has stopped (unless its process stalled between its lease check and
// sending a request); the caller requeues the job with Delay (a
// voluntary release, which refunds the attempt) and the next claim
// reconciles it. It matches ErrDeferred.
type DeferredError struct{ Delay time.Duration }

func (e *DeferredError) Error() string {
	return "approvals: the call is held back until its previous worker stopped"
}
func (e *DeferredError) Is(target error) bool { return target == ErrDeferred }

// ErrDeferred is matched by every DeferredError.
var ErrDeferred = errors.New("approvals: the call is held back")

// suspend records, under the lease, that the call stopped cleanly for a
// pause, with its item records so far. The record stays started and the
// approval executing. It returns nil once recorded; a lost lease leaves an
// ordinary started record (reconciled as after a crash).
func (x *Executor) suspend(ctx context.Context, claim store.Claim, j job, items []tools.ItemRecord, resume bool) error {
	payload, err := json.Marshal(suspension{SuspendedAt: x.cfg.Now().UTC(), Items: items, Resume: resume})
	if err != nil {
		return fmt.Errorf("approvals: suspend: %w", err)
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := x.st.InTx(cctx, func(tx store.Tx) error {
		if err := tx.AssertLease(claim.Job.UserID, claim.Job.ID, claim.Fence); err != nil {
			return err
		}
		return tx.SuspendIdempotent(claim.Job.UserID, j.idemKey, payload)
	}); err != nil {
		return fmt.Errorf("approvals: suspend: %w", err)
	}
	return nil
}

// note keeps the item records of an interrupted call on its started
// record (not suspended: a request was in flight), under the lease; a
// failure only loses the provenance of those records.
func (x *Executor) note(ctx context.Context, claim store.Claim, j job, items []tools.ItemRecord) {
	payload, err := json.Marshal(suspension{SuspendedAt: x.cfg.Now().UTC(), Items: items})
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_ = x.st.InTx(cctx, func(tx store.Tx) error {
		if err := tx.AssertLease(claim.Job.UserID, claim.Job.ID, claim.Fence); err != nil {
			return err
		}
		return tx.NoteIdempotent(claim.Job.UserID, j.idemKey, payload)
	})
}

// begin is transaction A. notAllowed reports a suspended record that is not
// resumed because the job's set no longer allows its tool.
func (x *Executor) begin(ctx context.Context, claim store.Claim, j job) (*store.IdemRecord, time.Duration, bool, error) {
	user, jobID := claim.Job.UserID, claim.Job.ID
	var existing *store.IdemRecord
	var wait time.Duration
	notAllowed := false
	err := x.st.InTx(ctx, func(tx store.Tx) error {
		existing, wait, notAllowed = nil, 0, false
		if err := tx.AssertLease(user, jobID, claim.Fence); err != nil {
			return err
		}
		// mustExist: the approval was already executing, so a previous attempt
		// wrote the idempotency record in its transaction A.
		mustExist := false
		if j.approval != nil {
			if j.approval.State == store.ApprovalApproved {
				_, err := tx.TransitionApproval(user, j.approval.ID, store.ApprovalApproved, store.ApprovalExecuting, store.ApprovalPatch{})
				// ErrConflict: a previous attempt already moved it; recover below
				if err != nil {
					if !errors.Is(err, store.ErrConflict) {
						return err
					}
					mustExist = true
				}
			} else {
				mustExist = true
			}
			cur, err := tx.GetApproval(user, j.approval.ID)
			if err != nil {
				return err
			}
			if cur.State != store.ApprovalExecuting {
				return fmt.Errorf("%w: it is %s", ErrNotApproved, cur.State)
			}
		}
		rec, err := tx.BeginIdempotent(store.IdemRecord{Key: j.idemKey, UserID: user, Tool: j.tool.Name()})
		if err != nil {
			return err
		}
		if mustExist && rec == nil {
			return fmt.Errorf("%w: an executing approval has no idempotency record", ErrTampered)
		}
		if rec != nil && (rec.Tool != j.tool.Name() || (j.approval != nil && !mustExist)) {
			return fmt.Errorf("%w: the idempotency record does not belong to this call", ErrTampered)
		}
		// a fresh start needs the tool in the job's set; a call already
		// under way (an idempotency record exists: an executing approval
		// or an auto write that started before) is reconciled whatever the
		// set says now, since its outcome must still be found out
		if rec == nil {
			if err := allowed(tx, claim, j.tool.Name()); err != nil {
				return err
			}
		}
		switch {
		case rec != nil && rec.State == store.IdemStarted && rec.Suspended && (badSuspension(rec) || x.suspensionTooOld(rec)):
			// not resumed: the mark stays until finish settles it as
			// stopped, so a crash before that still finds it suspended
		case rec != nil && rec.State == store.IdemStarted && rec.Suspended:
			// a resume runs more of the call: only with the tool in the
			// job's set (a read error leaves it suspended)
			if err := allowed(tx, claim, j.tool.Name()); errors.Is(err, ErrNotAllowed) {
				// a skill narrowed the set: not resumed either, nothing
				// more of it runs (exec settles it as stopped)
				notAllowed = true
				break
			} else if err != nil {
				return err
			}
			// this attempt resumes it: a crash from here on is an ordinary
			// unfinished record again
			if err := tx.ResumeIdempotent(user, j.idemKey); err != nil {
				return err
			}
		case rec != nil && rec.State == store.IdemStarted && x.cfg.ReclaimSettle > 0:
			// left by an earlier claim whose worker lost the job: it checks
			// the lease before every changing request, so at most one is in
			// flight, returning within the request timeout. Hold the record
			// back for ReclaimSettle (committed with this transaction),
			// then reconcile; the next attempt clears the hold. A call of
			// one request sent it right after its transaction A: it is held
			// only for what is left of the window since the record started
			now := x.cfg.Now()
			switch {
			case rec.SettleUntil.IsZero() && !tools.IsMultiRequest(j.tool) && !now.Before(rec.StartedAt.Add(x.cfg.ReclaimSettle)):
				// old enough: its request has returned, reconcile at once
			case rec.SettleUntil.IsZero():
				until := now.Add(x.cfg.ReclaimSettle)
				if !tools.IsMultiRequest(j.tool) {
					until = rec.StartedAt.Add(x.cfg.ReclaimSettle)
				}
				wait = until.Sub(now)
				if err := tx.DeferIdempotent(user, j.idemKey, until); err != nil {
					return err
				}
			case now.Before(rec.SettleUntil):
				wait = rec.SettleUntil.Sub(now)
			default:
				if err := tx.DeferIdempotent(user, j.idemKey, time.Time{}); err != nil {
					return err
				}
			}
		}
		existing = rec
		return nil
	})
	if err != nil {
		return nil, 0, false, err
	}
	return existing, wait, notAllowed, nil
}

// attempt performs the external call and maps its error.
func (x *Executor) attempt(ctx context.Context, env tools.Env, j job, retried bool) (Outcome, error) {
	info := j.info()
	info.Resume = retried // a retry after Reconcile said Retry: earlier work may be found
	res, err := j.tool.Execute(ctx, env, j.args, info)
	if herr := x.at("afterExecute"); herr != nil {
		return Outcome{}, herr
	}
	switch {
	case err == nil:
		return Outcome{State: OutcomeDone, Result: res}, nil
	case errors.Is(err, tools.ErrPause) && len(res.Items) > 0,
		errors.Is(err, tools.ErrStopped) && len(res.Items) > 0 && (errors.Is(err, tools.ErrLeaseLost) || ctx.Err() != nil):
		// stopped cleanly between items for a pause, a lost lease or the
		// end of the context (a shutdown): nothing is in flight, so the
		// call is suspended under the lease and resumed at the next claim
		// (with a lost lease the suspension fails and the record stays
		// started for the new holder)
		return Outcome{Result: res, resumed: retried}, errors.Join(ErrSuspended, err)
	case errors.Is(err, tools.ErrStopped) && len(res.Items) > 0:
		// stopped between items (kill switch, the job ended): what ran is
		// recorded and the rest did not run, so the outcome is known (for a
		// retry, an item an earlier attempt may have done is unknown)
		return stoppedOutcome(res.Items, retried), nil
	case isDefinitive(err):
		return Outcome{State: OutcomeFailed, Reason: cutRationale(err.Error(), maxReason)}, nil
	}
	if ctx.Err() != nil {
		return Outcome{Result: res}, fmt.Errorf("approvals: interrupted: %w", ctx.Err())
	}
	return x.resolve(ctx, env, j, err, retried, res)
}

// resolve settles an outcome nobody can be sure about by asking the tool
// what happened. At most one retry is made, and only when the tool says the
// call certainly did not happen. An unknown outcome keeps the item records
// of the reconcile, else those the failed call returned (partial).
func (x *Executor) resolve(ctx context.Context, env tools.Env, j job, cause error, retried bool, partial tools.Result) (Outcome, error) {
	if ctx.Err() != nil {
		return Outcome{Result: partial}, fmt.Errorf("approvals: interrupted: %w", ctx.Err())
	}
	unknown := Outcome{State: OutcomeUnknown, Reason: "the outcome of the action is unknown; please verify it", Err: cause}
	if len(partial.Items) > 0 {
		unknown.Result = tools.Result{Summary: partial.Summary, Items: partial.Items}
	}
	rc, ok := j.tool.(tools.Reconciler)
	if !ok {
		return unknown, nil
	}
	r, err := rc.Reconcile(ctx, env, j.args, j.info())
	if err != nil {
		if ctx.Err() != nil {
			return Outcome{Result: partial}, fmt.Errorf("approvals: interrupted: %w", ctx.Err())
		}
		unknown.Err = errors.Join(cause, err)
		return unknown, nil
	}
	// the attempt's own done records survive where the check agrees
	r.Result = merged(partial.Items, r.Result)
	switch r.State {
	case tools.ReconDone:
		return Outcome{State: OutcomeDone, Result: r.Result, Reconciled: true}, nil
	case tools.ReconFailed:
		return Outcome{State: OutcomeFailed, Reason: cutRationale(r.Reason, maxReason), Result: itemsOnly(r.Result), Reconciled: true}, nil
	}
	if len(r.Result.Items) > 0 {
		unknown.Result = tools.Result{Summary: r.Result.Summary, Items: r.Result.Items}
	}
	if r.State == tools.ReconRetry && !retried {
		// RetrySettle counts from the record's start: for a long batch it
		// may be over although the last request went out just now. A late
		// request of the earlier attempt is covered per item by the resume
		// rules (tools.ExecInfo.Resume: a refused MOVE re-stats, found
		// state is observed).
		// the call did not happen (or not every item of it): run it again
		// only if the job still allows the tool (a skill may have narrowed
		// it since)
		if err := x.st.View(ctx, func(tx store.Tx) error { return allowed(tx, j.claim, j.tool.Name()) }); err != nil {
			if !errors.Is(err, ErrNotAllowed) {
				return Outcome{}, err
			}
			if partlyRan(r.Result.Items) {
				// some items ran: not "not run", the records tell what did
				return unknown, nil
			}
			return Outcome{State: OutcomeFailed, Reason: notRunNotAllowed, Reconciled: true}, nil
		}
		// the retry never re-decides what an earlier attempt settled: the
		// definite records of the failed attempt (and of a suspension
		// before it) are its Prior
		j.prior = priorOf(partial.Items, j.prior)
		out, err := x.attempt(ctx, env, j, true)
		if (err == nil || errors.Is(err, ErrSuspended)) && len(out.Result.Items) > 0 {
			// a suspended retry keeps the failed attempt's own records too,
			// and a contradiction the reconcile found is not lost
			out.Result = merged(r.Result.Items, out.Result)
		}
		return out, err
	}
	return unknown, nil
}

// finish is transaction B, with an unfenced fallback when the lease is gone.
func (x *Executor) finish(ctx context.Context, claim store.Claim, env tools.Env, j job, out Outcome) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	payload := encode(out)
	idemState, apState := statesOf(out)
	user, jobID := claim.Job.UserID, claim.Job.ID
	record := func(tx store.Tx, fenced bool) error {
		if fenced {
			if err := tx.AssertLease(user, jobID, claim.Fence); err != nil {
				return err
			}
		} else if tools.IsMultiRequest(j.tool) {
			// a call of several requests whose job ended or was taken
			// over: a newer claim of the job may have resumed it (records
			// and a suspension of its own), so settle only if none came since
			if err := tx.AssertLastClaim(user, jobID, claim.Fence); err != nil {
				return fmt.Errorf("approvals: a newer claim owns the record: %w", err)
			}
		}
		if err := tx.FinishIdempotent(user, j.idemKey, idemState, payload); err != nil {
			return err
		}
		approvalID := ""
		if j.approval != nil {
			approvalID = j.approval.ID
			if _, err := tx.TransitionApproval(user, approvalID, store.ApprovalExecuting, apState, store.ApprovalPatch{Result: payload}); err != nil {
				return err
			}
		}
		if err := x.event(tx, audit.Event{
			UserID: user, JobID: jobID, Kind: audit.KindActionExecuted, Tool: j.tool.Name(), Risk: j.risk.String(),
			ArgsHash: j.argsHash, Cred: env.Creds.Kind(), Outcome: out.State.String(), Detail: out.detail(),
		}); err != nil {
			return err
		}
		if !fenced {
			return nil
		}
		_, err := tx.AppendStep(store.JobStep{
			JobID: jobID, Kind: "tool", Tool: j.tool.Name(), CallID: j.callID, Status: out.State.String(),
			Summary: out.detail(), ApprovalID: approvalID,
		}, claim.Fence)
		return err
	}
	err := x.st.InTx(cctx, func(tx store.Tx) error { return record(tx, true) })
	if errors.Is(err, store.ErrFenceLost) || errors.Is(err, store.ErrConflict) {
		// The job was cancelled or another worker took over while the call
		// ran. The outcome is known, so record it, but leave the job's
		// timeline to its owner; the outcome of a call of several requests
		// is recorded only while no newer claim of the job exists (ErrFenceLost otherwise, the
		// record stays for that claim or the orphan pass).
		return x.st.InTx(cctx, func(tx store.Tx) error { return record(tx, false) })
	}
	return err
}
