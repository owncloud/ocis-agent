package store

import (
	"encoding/json"
	"time"
)

// ApprovalState is the state of an approval request.
type ApprovalState string

// Approval states.
const (
	ApprovalPending   ApprovalState = "pending"
	ApprovalApproved  ApprovalState = "approved"
	ApprovalRejected  ApprovalState = "rejected"
	ApprovalExpired   ApprovalState = "expired"
	ApprovalExecuting ApprovalState = "executing"
	ApprovalExecuted  ApprovalState = "executed"
	ApprovalFailed    ApprovalState = "failed"
	ApprovalUnknown   ApprovalState = "unknown"
)

// Risk levels an approval can carry. Reads never need an approval.
const (
	RiskWrite       = "write"
	RiskDestructive = "destructive"
	RiskOutward     = "outward"
)

// Valid reports whether s is a known state.
func (s ApprovalState) Valid() bool {
	switch s {
	case ApprovalPending, ApprovalApproved, ApprovalRejected, ApprovalExpired,
		ApprovalExecuting, ApprovalExecuted, ApprovalFailed, ApprovalUnknown:
		return true
	}
	return false
}

// Terminal reports whether no further transition is possible. An approval in
// state unknown is terminal: the user decides whether to retry, which creates
// a new approval.
func (s ApprovalState) Terminal() bool {
	switch s {
	case ApprovalRejected, ApprovalExpired, ApprovalExecuted, ApprovalFailed, ApprovalUnknown:
		return true
	}
	return false
}

// ApprovalTransitionAllowed reports whether TransitionApproval may move an
// approval from one state to another. Leaving pending is not covered here: it
// is done only by DecideApproval (a user decision) and ExpireApprovals.
func ApprovalTransitionAllowed(from, to ApprovalState) bool {
	switch from {
	case ApprovalApproved:
		return to == ApprovalExecuting || to == ApprovalExpired || to == ApprovalFailed
	case ApprovalExecuting:
		return to == ApprovalExecuted || to == ApprovalFailed || to == ApprovalUnknown
	}
	return false
}

// Approval is a request for the user's consent to one tool call. Args are the
// exact arguments to execute; ArgsHash binds the user's decision to them.
type Approval struct {
	ID          string
	UserID      string
	JobID       string
	CallID      string
	Tool        string
	Risk        string
	Args        json.RawMessage
	ArgsHash    string
	TargetETag  string
	Rationale   string
	Preview     json.RawMessage
	IdemKey     string
	State       ApprovalState
	RequestedAt time.Time
	ExpiresAt   time.Time
	DecidedBy   string
	DecidedAt   *time.Time
	ExecutedAt  *time.Time
	Result      json.RawMessage
	// AcknowledgedAt and AcknowledgedBy record that the user checked an
	// uncertain outcome (AcknowledgeApproval). They change neither the
	// state nor the result.
	AcknowledgedAt *time.Time
	AcknowledgedBy string
	// ApprovedArgs, ApprovedArgsHash and ApprovedIdemKey are set by a
	// partial approval (DecideApprovalSubset): the subset of Args the user
	// approved, which is what executes. Args, ArgsHash and IdemKey stay the
	// proposal the user was shown. All three are empty otherwise.
	ApprovedArgs     json.RawMessage
	ApprovedArgsHash string
	ApprovedIdemKey  string
}

// ApprovedSubset is what a partial approval stores: the approved subset of
// the arguments, its hash and its idempotency key (all computed by
// internal/tools).
type ApprovedSubset struct {
	Args     json.RawMessage
	ArgsHash string
	IdemKey  string
}

// Partial reports an approval the user approved in part.
func (a Approval) Partial() bool { return a.ApprovedArgsHash != "" }

// ExecArgs are the arguments that execute: the approved subset of a partial
// approval, else Args.
func (a Approval) ExecArgs() json.RawMessage {
	if a.Partial() {
		return a.ApprovedArgs
	}
	return a.Args
}

// ExecArgsHash is the hash of ExecArgs.
func (a Approval) ExecArgsHash() string {
	if a.Partial() {
		return a.ApprovedArgsHash
	}
	return a.ArgsHash
}

// ExecIdemKey is the idempotency key of the execution of ExecArgs.
func (a Approval) ExecIdemKey() string {
	if a.Partial() {
		return a.ApprovedIdemKey
	}
	return a.IdemKey
}

// RecordedOutcome is a stored approval result (Approval.Result), as the
// executor writes it: {"outcome","result":{"summary","blocks","diff",
// "items"},"reason"}. Every reader decodes it with DecodeOutcome, so all agree on
// what is readable.
type RecordedOutcome struct {
	Outcome string         `json:"outcome"`
	Result  *OutcomeResult `json:"result"`
	Reason  string         `json:"reason"`
	// Stopped: a done call with items that was stopped between its items
	// (kill switch, a cancelled or ended job, a lost lease, proactive work
	// off, or a pause suspended for too long); the items not run are
	// skipped in Result.Items.
	Stopped bool `json:"stopped,omitempty"`
}

// OutcomeResult is the tool result of a done outcome (tools.Result).
type OutcomeResult struct {
	Summary string         `json:"summary"`
	Blocks  []OutcomeBlock `json:"blocks"`
	Diff    string         `json:"diff"`
	Items   []OutcomeItem  `json:"items"`
}

// OutcomeItem is the record of one item of a call with items
// (tools.ItemRecord): op, paths, ETag before and after, trash key, file
// id, superseded version, the reversed item (undo),
// status (done, skipped, failed or unknown), reason and observed.
type OutcomeItem struct {
	ID         string   `json:"id"`
	Op         string   `json:"op"`
	Path       string   `json:"path,omitempty"`
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	ETagBefore string   `json:"etag_before,omitempty"`
	ETagAfter  string   `json:"etag_after,omitempty"`
	TrashKey   string   `json:"trash_key,omitempty"`
	FileID     string   `json:"file_id,omitempty"`
	Version    string   `json:"version,omitempty"`
	Ref        string   `json:"ref,omitempty"`
	Also       []string `json:"also,omitempty"`
	Status     string   `json:"status"`
	Reason     string   `json:"reason,omitempty"`
	// Observed: done because the target state was found, not performed by
	// this attempt (an earlier attempt's work or the user's).
	Observed bool `json:"observed,omitempty"`
}

// OutcomeBlock is one untrusted block of a tool result (tools.Block).
type OutcomeBlock struct {
	Source  string `json:"source"`
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Content string `json:"content"`
}

// DecodeOutcome decodes a stored result. An error means it is unreadable.
func DecodeOutcome(raw json.RawMessage) (RecordedOutcome, error) {
	var o RecordedOutcome
	if err := json.Unmarshal(raw, &o); err != nil {
		return RecordedOutcome{}, err
	}
	return o, nil
}

// Certain reports an outcome that is known: done, failed or expired.
func (o RecordedOutcome) Certain() bool {
	switch o.Outcome {
	case "done", "failed", "expired":
		return true
	}
	return false
}

// OutcomeUncertain reports whether nobody knows for sure what the approved
// action did: the state is unknown, or a stored result is unreadable or
// records an outcome that is not Certain. The user should check their
// files.
func (a Approval) OutcomeUncertain() bool {
	if a.State == ApprovalUnknown {
		return true
	}
	if len(a.Result) == 0 {
		return false
	}
	o, err := DecodeOutcome(a.Result)
	return err != nil || !o.Certain()
}

// NeedsVerification reports an uncertain outcome the user has not
// acknowledged yet.
func (a Approval) NeedsVerification() bool { return a.AcknowledgedAt == nil && a.OutcomeUncertain() }

// ApprovalFilter narrows ListApprovals.
type ApprovalFilter struct {
	States []ApprovalState
	JobID  string
	Limit  int
	// Before, if set, keeps only the approvals strictly after this key in
	// the list order (requested_at DESC, id DESC): keyset pagination with
	// the RequestedAt and ID of the previous page's last approval.
	Before *PageKey
	// MaxBytes, if > 0, ends the list once the rows' Args, ApprovedArgs,
	// Preview, Result, TargetETag and Rationale together reach this many bytes (the row that reaches it is included,
	// so at least one row is returned): a list of approvals, whose arguments
	// can be up to 2 MiB each, stays within the budget plus one row. The
	// rows past the budget are never loaded. < 0 is ErrInvalid.
	MaxBytes int64
}

// MaxVerifyScan is the most candidate rows one ListApprovalsToVerify
// examines.
const MaxVerifyScan = 2000

// ApprovalPatch carries what a worker transition may record.
type ApprovalPatch struct {
	Result json.RawMessage
}

// ApprovalRef identifies an approval and the job waiting on it.
type ApprovalRef struct {
	ID     string
	UserID string
	JobID  string
}
