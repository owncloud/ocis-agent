// Package approvals is the deterministic gate between the model and the
// user's data. It classifies each tool call (allow, needs approval, deny),
// requests, decides and expires approvals together with the job's state, and
// executes calls exactly once under the two-transaction protocol. Nothing the
// model or a file says can change a decision: the gate reads the tool's
// declared risk and the call's arguments, never the user's policy flags and
// never any text.
package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// ErrBadCall reports a caller bug (a malformed call id or a decision that does
// not fit the operation), not something the model did.
var ErrBadCall = errors.New("approvals: invalid call")

// ErrNotAllowed means a call's tool is outside the job's allowed set (its
// skill narrowed it after the call was classified): Request, Run, RunAuto
// and RunRead refuse it and nothing is written or executed.
var ErrNotAllowed = errors.New("approvals: the tool is not available in this job")

// NotAvailableText is the fixed denial of a tool outside the job's allowed
// set, shown to the model (by the gate, the executor and the runner) and
// recorded in policy_denied and the step.
const NotAvailableText = "this tool is not available in this job"

var callIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// Config tunes the gate and the executor. Zero fields take the defaults.
type Config struct {
	// ApprovalTTL is how long a pending approval stays valid (default 168h).
	ApprovalTTL time.Duration
	// MaxArgsBytes caps the raw size of one call's arguments (default 2 MiB,
	// room for a 1 MiB write).
	MaxArgsBytes int
	// MaxActionsPerJob caps the approvals one job may accumulate (default 50).
	MaxActionsPerJob int
	// RationaleMax caps the stored model explanation, in bytes (default 1000).
	RationaleMax int
	// RetrySettle is how long after an attempt started a reconcile verdict
	// "retry" is honoured; before that the previous holder's request may
	// still be in flight and the outcome is unknown (default 2 minutes).
	RetrySettle time.Duration
	// EndedSettle is how long after its job ended a started record is left
	// alone by ReconcileOrphans (default RetrySettle + 3 minutes): a long
	// call (a reorganization of many items) of a job that was cancelled or
	// lost its lease may still be running until its worker notices: its
	// stop check sees a cancelled job within seconds, and a worker that
	// cannot renew counts its lease lost a whole LeaseTTL after the last
	// renewal. The process sets it to RetrySettle + LeaseTTL + 1 minute.
	EndedSettle time.Duration
	// ReclaimSettle is how long a later claim of a still-active job waits
	// before it reconciles a started (not suspended) record an earlier claim
	// left (default 45s = the oCIS per-request timeout 30s + 15s; the
	// process derives it from the client's RequestTimeout). The runner
	// checks the lease right before every changing request
	// (tools.Env.Guard), and the new claim moved the fence, so the previous
	// worker has at most one changing request in flight, which returns
	// within the request timeout: after the window it has stopped, unless
	// its process stalled between the check and sending (the residual
	// risk; the per-item resume rules then record what it did as
	// observed). A call of several requests (tools.MultiRequest) is always
	// held back for the whole window; a single-request call sent its
	// request right after its transaction A, so it is held only for what is
	// left of the window since the record started (an older one is
	// reconciled at once). < 0 disables the wait (tests).
	ReclaimSettle time.Duration
	// SuspendMaxAge is how long a call suspended by a pause may be resumed
	// (default 7 days); an older one is settled as stopped instead.
	SuspendMaxAge time.Duration
	// OrphanGiveUp is the age after which ReconcileOrphans settles a record
	// it still cannot check (failing environment, 401 from the tool) as
	// unknown instead of leaving it open (default 24h).
	OrphanGiveUp time.Duration
	// Now is the clock (default time.Now).
	Now func() time.Time
}

func (c Config) withDefaults() Config {
	if c.ApprovalTTL <= 0 {
		c.ApprovalTTL = 168 * time.Hour
	}
	if c.MaxArgsBytes <= 0 {
		c.MaxArgsBytes = 2 << 20
	}
	if c.MaxActionsPerJob <= 0 {
		c.MaxActionsPerJob = 50
	}
	if c.RationaleMax <= 0 {
		c.RationaleMax = 1000
	}
	if c.RetrySettle <= 0 {
		c.RetrySettle = 2 * time.Minute
	}
	if c.EndedSettle <= 0 {
		c.EndedSettle = c.RetrySettle + 3*time.Minute
	}
	if c.ReclaimSettle == 0 {
		c.ReclaimSettle = 45 * time.Second
	}
	if c.SuspendMaxAge <= 0 {
		c.SuspendMaxAge = 7 * 24 * time.Hour
	}
	if c.OrphanGiveUp <= 0 {
		c.OrphanGiveUp = 24 * time.Hour
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return c
}

// Call is one tool call proposed by the model. ID is the runner's own
// step-derived id (not the provider's): it becomes part of the idempotency
// key, so it must be unique within the job and contain no ':'.
type Call struct {
	ID        string
	Tool      string
	Args      json.RawMessage
	Rationale string // the model's explanation: untrusted, shown as such
}

// Kind is the gate's verdict.
type Kind int

// Verdicts.
const (
	// KindAllow: run it now (a read, or a memory write within its limits).
	KindAllow Kind = iota
	// KindApprove: the user must approve it first.
	KindApprove
	// KindDeny: refuse it; Reason goes back to the model.
	KindDeny
)

func (k Kind) String() string {
	switch k {
	case KindAllow:
		return "allow"
	case KindApprove:
		return "approve"
	case KindDeny:
		return "deny"
	}
	return "unknown"
}

// Decision is the result of classifying a call. For KindAllow and
// KindApprove the other fields are set; for KindDeny only Reason is.
type Decision struct {
	Kind   Kind
	Reason string // model-safe
	Tool   tools.Tool
	Risk   tools.Risk
	// Args are the canonical argument bytes: exactly what is hashed, stored,
	// previewed and later executed.
	Args     json.RawMessage
	ArgsHash string
	IdemKey  string
	Prepared tools.Prepared
}

func deny(reason string) Decision { return Decision{Kind: KindDeny, Reason: reason} }

// Gate classifies calls and drives the approval life cycle.
type Gate struct {
	st  store.Store
	reg *tools.Registry
	cfg Config
}

// NewGate returns a gate over the store and the tool registry.
func NewGate(st store.Store, reg *tools.Registry, cfg Config) (*Gate, error) {
	if st == nil || reg == nil {
		return nil, errors.New("approvals: a store and a tool registry are required")
	}
	cfg = cfg.withDefaults()
	if cfg.MaxActionsPerJob > maxActionsLimit {
		return nil, fmt.Errorf("approvals: MaxActionsPerJob must be at most %d", maxActionsLimit)
	}
	return &Gate{st: st, reg: reg, cfg: cfg}, nil
}

// Classify decides what to do with a call. A tool outside the job's
// allowed set (store.JobSkill, read from the database on every call) is
// denied before anything else. It validates, canonicalises and
// hashes the arguments, asks the tool to Prepare (which has no side effects),
// and applies the rules: reads are allowed, memory writes (a write-risk tool
// that reports AutoAllowed) are allowed, everything else needs approval. An
// error is returned only for caller bugs (ErrBadCall) and for failures that
// are not the model's fault (a 401 or a network error from Prepare, a store
// error); the runner handles those.
func (g *Gate) Classify(ctx context.Context, claim store.Claim, env tools.Env, call Call) (Decision, error) {
	if !callIDRE.MatchString(call.ID) {
		return Decision{}, fmt.Errorf("%w: the call id must match %s", ErrBadCall, callIDRE)
	}
	if len(call.Args) > g.cfg.MaxArgsBytes {
		return deny("the arguments are too large"), nil
	}
	// the job's allowed tools, from the database (a skill may have narrowed
	// them since the claim)
	var sk store.JobSkill
	if err := g.st.View(ctx, func(tx store.Tx) error {
		var err error
		sk, err = tx.GetJobSkill(claim.Job.UserID, claim.Job.ID)
		return err
	}); err != nil {
		return Decision{}, fmt.Errorf("approvals: read the job's tools: %w", err)
	}
	if !jobAllows(claim.Job, sk, call.Tool) {
		return deny(NotAvailableText), nil
	}
	tool, ok := g.reg.Get(call.Tool)
	if !ok {
		return deny("unknown tool"), nil
	}
	canon, err := tools.Canonicalize(call.Args)
	if err != nil {
		return deny(err.Error()), nil
	}
	hash, err := tools.ArgsHash(canon)
	if err != nil {
		return deny(err.Error()), nil
	}
	prepared, err := tool.Prepare(ctx, env, canon)
	if err != nil {
		if errors.Is(err, tools.ErrInvalidArgs) || errors.Is(err, tools.ErrRefused) {
			return deny(err.Error()), nil
		}
		return Decision{}, err
	}
	risk := tool.Risk(canon)
	d := Decision{
		Tool: tool, Risk: risk, Args: canon, ArgsHash: hash,
		IdemKey: tools.IdemKey(claim.Job.ID, call.ID, hash), Prepared: prepared,
	}
	switch {
	case risk == tools.RiskRead:
		d.Kind = KindAllow
	case risk == tools.RiskWrite && tool.AutoAllowed():
		d.Kind = KindAllow
	default:
		n, err := g.countActions(ctx, claim)
		if err != nil {
			return Decision{}, err
		}
		if n >= g.cfg.MaxActionsPerJob {
			return deny(fmt.Sprintf("this job has reached its limit of %d actions that need approval", g.cfg.MaxActionsPerJob)), nil
		}
		d.Kind = KindApprove
	}
	return d, nil
}

// jobAllows reports whether the job may call tool: files.undo only in an
// undo job (whatever its skill says, also without one), an undo job
// nothing else, and any other tool as the job's skill allows.
func jobAllows(job store.Job, sk store.JobSkill, tool string) bool {
	undoJob := job.TriggerKind == store.TriggerUndo
	if tool == tools.UndoTool || undoJob {
		return undoJob && tool == tools.UndoTool
	}
	return sk.Allows(tool)
}

// maxActionsLimit is the store's list maximum, so the largest cap the count
// can honour.
const maxActionsLimit = 500

// liveActions counts the job's approvals that still matter: every state except
// rejected and expired, which the query excludes so they cannot push live rows
// out of the list window. Run it inside the transaction that decides.
func liveActions(tx store.Tx, userID, jobID string) (int, error) {
	list, err := tx.ListApprovals(userID, store.ApprovalFilter{
		JobID: jobID,
		States: []store.ApprovalState{
			store.ApprovalPending, store.ApprovalApproved, store.ApprovalExecuting,
			store.ApprovalExecuted, store.ApprovalFailed, store.ApprovalUnknown,
		},
		Limit: maxActionsLimit,
	})
	if err != nil {
		return 0, err
	}
	return len(list), nil
}

// countActions counts the job's live approvals.
func (g *Gate) countActions(ctx context.Context, claim store.Claim) (int, error) {
	var n int
	err := g.st.View(ctx, func(tx store.Tx) error {
		var err error
		n, err = liveActions(tx, claim.Job.UserID, claim.Job.ID)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("approvals: count actions: %w", err)
	}
	return n, nil
}
