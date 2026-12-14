// Package tools holds the agent's tools. A tool validates and previews its
// arguments (Prepare), performs one call (Execute) and, if it has side
// effects, decides after a crash whether the call already happened
// (Reconcile). Tools never decide policy: they report a Risk and the approval
// gate decides. Everything a tool needs comes from an Env built on the
// server, so no model-supplied value can name a drive or a user.
package tools

import (
	"context"
	"encoding/json"

	"github.com/owncloud/ocis-agent/backend/internal/memory"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

// Risk is how much damage a tool call can do.
type Risk int

// Risk levels.
const (
	RiskRead Risk = iota
	RiskWrite
	RiskDestructive
	RiskOutward
)

func (r Risk) String() string {
	switch r {
	case RiskRead:
		return "read"
	case RiskWrite:
		return "write"
	case RiskDestructive:
		return "destructive"
	case RiskOutward:
		return "outward"
	}
	return "unknown"
}

// Limits bound what one call may read, write and list.
type Limits struct {
	MaxReadBytes  int64
	MaxWriteBytes int64
	MaxItems      int
}

// DefaultJobReadBytes is how much a whole job may read.
const DefaultJobReadBytes int64 = 20 << 20

// DefaultLimits returns 2 MiB read and 1 MiB write per call and 500 list items.
func DefaultLimits() Limits {
	return Limits{MaxReadBytes: 2 << 20, MaxWriteBytes: 1 << 20, MaxItems: 500}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxReadBytes <= 0 {
		l.MaxReadBytes = d.MaxReadBytes
	}
	if l.MaxWriteBytes <= 0 {
		l.MaxWriteBytes = d.MaxWriteBytes
	}
	if l.MaxItems <= 0 {
		l.MaxItems = d.MaxItems
	}
	return l
}

// Env is everything a tool call may use. The runner builds it on the server:
// DriveID is the user's personal space (a plain Graph id, never model input).
type Env struct {
	UserID       string
	DriveID      string
	Creds        ocisclient.Creds
	Files        *ocisclient.Client
	Memory       *memory.Service
	Reads        *ReadBudget    // per-job read allowance; nil means no cap
	MemoryWrites *memory.Budget // per-job memory write allowance; nil means no cap
	// WatchFolders is a snapshot of the policy's watch folders, taken when
	// the Env is built (at every claim of the job, so a resumed job sees the
	// policy of its latest claim, not of its first). files.recent_changes
	// lists only these (arguments can only narrow them).
	WatchFolders []string
	Limits       Limits
	// Stopped, if not nil, is asked by a long call (files.reorganize)
	// before each of its steps: a non-nil error stops the call there
	// (ErrStopped). The runner supplies it (kill switch, pause, proactive
	// work off, the job's lease) and throttles it, so it is cheap to call.
	Stopped func(ctx context.Context) error
	// Guard, if not nil, is asked right before every changing request of a
	// long call (files.reorganize: MKCOL, MOVE, DELETE), unthrottled: a
	// non-nil error stops the call before that request (ErrStopped). The
	// runner supplies the lease check (failing closed on a read error), so
	// a worker that lost the job has at most the request it already sent in
	// flight.
	Guard func(ctx context.Context) error
}

func (e Env) limits() Limits { return e.Limits.withDefaults() }

func (e Env) session() memory.Session {
	return memory.Session{UserID: e.UserID, DriveID: e.DriveID, Creds: e.Creds}
}

// Block is untrusted data a tool returns (file content, a listing, a name).
// The agent loop fences blocks before the model sees them.
type Block struct {
	Source  string `json:"source"`
	Path    string `json:"path,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Content string `json:"content"`
}

// Result is what a tool call returns. Summary is built only from numbers and
// constants, never from file names or content; those go into Blocks.
type Result struct {
	Summary string  `json:"summary"`
	Blocks  []Block `json:"blocks,omitempty"`
	Diff    string  `json:"diff,omitempty"`
	// Items holds one record per item of a call with items
	// (files.reorganize), also when its outcome is unknown.
	Items []ItemRecord `json:"items,omitempty"`
}

// PreviewDoc is what the approval UI shows for a call, computed from the
// arguments (and, for overwrite and delete, from the current target), never
// from the model's description.
type PreviewDoc struct {
	Action string   `json:"action"`
	Paths  []string `json:"paths,omitempty"`
	Bytes  int64    `json:"bytes,omitempty"`
	SHA256 string   `json:"sha256,omitempty"`
	Detail string   `json:"detail,omitempty"`
}

// Prepared is the outcome of Prepare. TargetETag is the ETag of the existing
// target that an overwrite or delete is bound to; the approval stores it.
type Prepared struct {
	Preview    json.RawMessage
	TargetETag string
}

func (p PreviewDoc) prepared(targetETag string) (Prepared, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return Prepared{}, err
	}
	return Prepared{Preview: b, TargetETag: targetETag}, nil
}

// ExecInfo carries what the executor knows besides the arguments.
type ExecInfo struct {
	IdemKey    string
	TargetETag string // the approved target ETag; empty when the tool has none
	// Resume is set when the executor runs the call again because Reconcile
	// said Retry: an earlier attempt of the same call may have done part of
	// it, so a tool with items may take state it finds as done (recorded as
	// observed). A first attempt never claims what it did not perform.
	Resume bool
	// Prior holds the item records a suspended attempt left (a clean stop
	// between items: a pause, a failed lease read, the end of the context):
	// an item with a definite record there (done, performed or observed,
	// failed, or a skip that attempt decided) is not run again; only its
	// status, reason, ETag after and observed flag are taken over onto the
	// item's own record, also for items after a stop (they need no
	// request). A resume of a suspension runs with the Resume of the
	// attempt that was suspended (true for a suspended retry); a retry
	// after a Retry verdict gets the definite records of the attempts
	// before it as Prior too.
	Prior []ItemRecord
}

// ReconState is the verdict of Reconcile.
type ReconState int

// Reconcile verdicts.
const (
	// ReconDone: the call already happened; record it as done.
	ReconDone ReconState = iota
	// ReconRetry: it certainly did not happen and may be executed again.
	ReconRetry
	// ReconFailed: it did not happen and must not be retried (a conflict).
	ReconFailed
	// ReconUnknown: it cannot be told; the user decides.
	ReconUnknown
)

// Reconciled is the outcome of Reconcile. Reason is model- and user-safe text.
type Reconciled struct {
	State  ReconState
	Result Result
	Reason string
}

// Tool is one capability of the agent.
type Tool interface {
	Name() string
	Description() string
	// Schema is the JSON schema of the arguments, shown to the model.
	Schema() json.RawMessage
	Risk(args json.RawMessage) Risk
	// AutoAllowed reports that the gate may run the call without an approval
	// (only memory writes, within their limits).
	AutoAllowed() bool
	// Prepare validates the arguments completely and computes the preview. It
	// has no side effects (it may read from oCIS).
	Prepare(ctx context.Context, env Env, args json.RawMessage) (Prepared, error)
	// Execute performs the call with the stored arguments.
	Execute(ctx context.Context, env Env, args json.RawMessage, info ExecInfo) (Result, error)
}

// MultiRequest is implemented by a tool whose one call sends several
// changing requests (files.reorganize). The executor always holds back a
// record of such a call that an earlier claim left; a record of any other
// call only while it is younger than the reclaim window.
type MultiRequest interface {
	MultiRequest() bool
}

// IsMultiRequest reports whether one call of t may send several changing
// requests.
func IsMultiRequest(t Tool) bool {
	m, ok := t.(MultiRequest)
	return ok && m.MultiRequest()
}

// Internal is implemented by a tool the server calls itself and never
// offers to the model (files.undo): Registry.Specs leaves it out.
type Internal interface {
	Internal() bool
}

// IsInternal reports whether t is never offered to the model.
func IsInternal(t Tool) bool {
	i, ok := t.(Internal)
	return ok && i.Internal()
}

// Reconciler is implemented by every tool with side effects: after a crash
// between transaction A and B it decides whether the call already happened.
type Reconciler interface {
	Reconcile(ctx context.Context, env Env, args json.RawMessage, info ExecInfo) (Reconciled, error)
}
