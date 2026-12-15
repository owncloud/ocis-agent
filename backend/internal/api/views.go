package api

import (
	"encoding/json"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

// Response shapes. Times are RFC 3339 in UTC; a time that does not apply is
// null. No view ever carries a token value, a token hash or (outside the
// revoke-all preview) a token label. Fields marked untrusted are data from
// files, the model or other clients: render them as plain text only.
//
// Pages (jobs, approvals, audit): follow next_cursor until it is null. A page
// can hold fewer entries than the limit, even none, and still have a
// next_cursor (a byte budget or, for filtered audit lists, a scan budget
// ended it); only a null next_cursor means the end.

// statusView is the body of GET /status (and of enrol). A caller who is not
// enrolled gets enrolled=false, token.status "none", the global kill_switch
// flags, the operator's models, the budget an enrolment would start with
// (the operator's cap) and zero values for everything else.
// pending_approvals counts the pending approvals of LIVE jobs only (they can
// be decided; an exact count), while GET /approvals?state=pending
// also lists those of ended jobs, marked job_ended=true, until the
// scheduler settles them.
type statusView struct {
	Enrolled         bool           `json:"enrolled"`
	User             userView       `json:"user"`
	Paused           bool           `json:"paused"`
	PauseReason      string         `json:"pause_reason"` // "" or a store.Pause* reason
	Token            tokenView      `json:"token"`
	Budget           budgetView     `json:"budget"`
	KillSwitch       killSwitchView `json:"kill_switch"`
	Models           modelsView     `json:"models"`
	PendingApprovals int            `json:"pending_approvals"`
	Proactive        proactiveView  `json:"proactive"`
}

// proactiveView is the user's proactive state in the status: Enabled is the
// policy switch, LastSweepAt the last scheduled or requested review (null
// before the first), NextSweepAt an estimate of the next scheduled one (one
// sweep interval after the last, at the end of the quiet hours if it falls
// into them, now if overdue; null while disabled) and Blocked "" or the code
// that would refuse a review right now: a POST /proactive/run refusal code
// or quiet_hours (which stops only the scheduled ones). DailyJobs is the
// operator's limit of proactive reviews per user and UTC day, also for a
// user who has not enrolled.
type proactiveView struct {
	Enabled     bool    `json:"enabled"`
	LastSweepAt *string `json:"last_sweep_at"`
	NextSweepAt *string `json:"next_sweep_at"`
	Blocked     string  `json:"blocked"`
	DailyJobs   int     `json:"daily_jobs"`
}

type userView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`  // display name: chosen by the user or an admin, untrusted
	Login string `json:"login"` // login name
}

type tokenView struct {
	Status    string  `json:"status"` // valid, invalid, revoked or none
	ExpiresAt *string `json:"expires_at"`
}

type budgetView struct {
	UsedTokens  int64   `json:"used_tokens"`  // today (UTC)
	DailyTokens int64   `json:"daily_tokens"` // the user's budget, never above the operator cap
	ResetsAt    *string `json:"resets_at"`    // the next UTC midnight
}

type killSwitchView struct {
	Database    bool `json:"database"`    // the database flag (ocis-agent killswitch)
	Environment bool `json:"environment"` // AGENT_KILL_SWITCH
}

type modelsView struct {
	Default     string          `json:"default"`
	Available   []modelView     `json:"available"`
	Preferences preferencesView `json:"preferences"`
}

type modelView struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// preferencesView shows a stored preference only while it is in the
// catalog (otherwise null: the runner would not use it).
type preferencesView struct {
	Chat      *string `json:"chat"`
	Proactive *string `json:"proactive"`
}

type revokedView struct {
	Revoked int `json:"revoked"`
}

type renewedView struct {
	Renewed    bool `json:"renewed"`
	OldCleaned bool `json:"old_cleaned"`
}

type previewView struct {
	Tokens []tokenSummaryView `json:"tokens"`
}

// tokenSummaryView is one of the user's app tokens in the revoke-all
// confirmation: the label (the user's own app password names) and dates,
// never a hash or a value.
type tokenSummaryView struct {
	Label     string  `json:"label"` // set by whatever client created the token: untrusted
	CreatedAt *string `json:"created_at"`
	ExpiresAt *string `json:"expires_at"`
	Ours      bool    `json:"ours"`
}

// timeView formats t as RFC 3339 in UTC; the zero time is null.
func timeView(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

// timePtrView is timeView of an optional time.
func timePtrView(t *time.Time) *string {
	if t == nil {
		return nil
	}
	return timeView(*t)
}

// settingsView is the body of GET and PUT /settings: the user's editable
// policy fields plus the read-only operator cap and dormancy window.
type settingsView struct {
	ProactiveEnabled bool           `json:"proactive_enabled"`
	Watch            []string       `json:"watch"` // the user's own paths: untrusted text
	SweepInterval    string         `json:"sweep_interval"`
	QuietHours       string         `json:"quiet_hours"`
	DailyTokens      int64          `json:"daily_tokens"`     // never above the operator cap
	DailyTokensMax   int64          `json:"daily_tokens_max"` // the operator cap
	DormancyDays     int            `json:"dormancy_days"`    // read-only
	Models           settingsModels `json:"models"`
}

// settingsModels are the stored model preferences that are still in the
// catalog (null otherwise).
type settingsModels struct {
	Chat      *string `json:"chat"`
	Proactive *string `json:"proactive"`
}

// jobView is a job in GET /jobs and the body of a cancel. Goal is the
// user's own text for chat jobs and a server-made instruction for proactive
// ones (which must never embed file names); it is shown as untrusted text
// either way and capped at maxGoalView. Error is the runner's fixed reason
// text (agent.Reason*), safe to show. TriggerRef is the conversation id of
// a chat job and the undone job's id of an undo job (server-made ids) and
// empty for every other job. EndedAt is
// when the job reached a terminal state (null while it is live); TokensIn
// and TokensOut are the sums over its steps.
type jobView struct {
	ID          string  `json:"id"`
	TriggerKind string  `json:"trigger_kind"`
	TriggerRef  string  `json:"trigger_ref"`
	Goal        string  `json:"goal"` // untrusted, capped
	State       string  `json:"state"`
	Attempt     int     `json:"attempt"`
	Runs        int     `json:"runs"`
	CreatedAt   *string `json:"created_at"`
	UpdatedAt   *string `json:"updated_at"`
	EndedAt     *string `json:"ended_at"`
	Error       string  `json:"error"`
	StepsCount  int     `json:"steps_count"`
	TokensIn    int64   `json:"tokens_in"`
	TokensOut   int64   `json:"tokens_out"`
	// Partial is the answer the model of a running job is writing
	// (untrusted model text, capped at maxAnswerView, never the final
	// answer) and PartialState what it is doing ("", "thinking" or
	// "writing"); both are empty unless the job is running.
	Partial      string `json:"partial"` // untrusted, capped
	PartialState string `json:"partial_state"`
	// Skill is the skill the job runs with ("" without one; the model may
	// have switched it). SkillExplicit is the user's choice in the job's
	// message: the /name, "" for a lone "/", null when it chose nothing.
	Skill         string  `json:"skill"`
	SkillExplicit *string `json:"skill_explicit"`
}

// jobDetailView is GET /jobs/{id}: the job, its timeline and the final
// answer (model text: untrusted, capped at maxAnswerView; empty while there
// is none or the checkpoint cannot be read).
type jobDetailView struct {
	jobView
	Steps  []stepView `json:"steps"`
	Answer string     `json:"answer"`
	Undo   *undoView  `json:"undo"`
}

// stepView is one timeline entry. Summary is tool-made text that can echo
// file data or model-supplied paths: untrusted, capped at maxSummaryView.
type stepView struct {
	N          int     `json:"n"`
	Kind       string  `json:"kind"`
	Tool       string  `json:"tool"`
	CallID     string  `json:"call_id"`
	Status     string  `json:"status"`
	TokensIn   int64   `json:"tokens_in"`
	TokensOut  int64   `json:"tokens_out"`
	Summary    string  `json:"summary"` // untrusted, capped
	ApprovalID string  `json:"approval_id"`
	CreatedAt  *string `json:"created_at"`
}

// jobPageView is a page of jobView entries (encoded one by one for the
// byte budget).
type jobPageView struct {
	Jobs       []json.RawMessage `json:"jobs"`
	NextCursor *string           `json:"next_cursor"`
}

// approvalView is one approval. Args and Preview are the stored JSON,
// exactly what executes if approved, NOT capped (up to 2 MiB each;
// untrusted data, show it fenced);
// Rationale is the model's explanation (untrusted, unverified, capped).
// JobEnded marks a pending approval whose job has already ended: it can no
// longer be decided and the scheduler settles it soon. NeedsVerification
// marks an action whose outcome is unknown: the user should check it.
type approvalView struct {
	ID                string          `json:"id"`
	JobID             string          `json:"job_id"`
	CallID            string          `json:"call_id"`
	Tool              string          `json:"tool"`
	Risk              string          `json:"risk"`
	Args              json.RawMessage `json:"args"` // untrusted
	ArgsHash          string          `json:"args_hash"`
	TargetETag        string          `json:"target_etag"`
	Rationale         string          `json:"rationale"` // untrusted, capped
	Preview           json.RawMessage `json:"preview"`   // untrusted
	State             string          `json:"state"`
	RequestedAt       *string         `json:"requested_at"`
	ExpiresAt         *string         `json:"expires_at"`
	DecidedBy         string          `json:"decided_by"`
	DecidedAt         *string         `json:"decided_at"`
	ExecutedAt        *string         `json:"executed_at"`
	Outcome           *outcomeView    `json:"outcome"` // null while undecided or not yet run
	JobEnded          bool            `json:"job_ended"`
	NeedsVerification bool            `json:"needs_verification"` // uncertain outcome, not acknowledged
	AcknowledgedAt    *string         `json:"acknowledged_at"`
	AcknowledgedBy    string          `json:"acknowledged_by"`
	// ApprovedArgs and ApprovedArgsHash are the subset of Args a partial
	// approval approved (what executes); null and "" otherwise. Untrusted.
	ApprovedArgs     json.RawMessage `json:"approved_args"`
	ApprovedArgsHash string          `json:"approved_args_hash"`
}

// outcomeView is how a decided approval ended. State is done, failed,
// unknown or expired (from the executor's record) or rejected/expired for
// settled approvals without one. Summary and Diff are tool output that can
// carry file data: untrusted, capped. Reason is the executor's or a fixed
// text, model-safe (it may echo a path the model supplied).
type outcomeView struct {
	State   string `json:"state"`
	Summary string `json:"summary"` // untrusted, capped
	Reason  string `json:"reason"`
	Diff    string `json:"diff"` // untrusted, capped
	// Items are the per-item records of a call with items
	// (files.reorganize), absent otherwise: paths from the approved
	// arguments, ETags from oCIS, fixed reasons. Untrusted, not capped (the
	// arguments bound them).
	Items []store.OutcomeItem `json:"items,omitempty"`
	// Stopped: done, but stopped between its items (see docs/api.md).
	Stopped bool `json:"stopped,omitempty"`
}

// approvalPageView is a page of approvalView entries.
type approvalPageView struct {
	Approvals  []json.RawMessage `json:"approvals"`
	NextCursor *string           `json:"next_cursor"`
}

type approvalsView struct {
	Approvals []approvalView `json:"approvals"`
}

// Audit views. Every field of a record is data written by the sidecar, but
// Detail can carry model-chosen text (paths, names): treat it as untrusted
// and never render it as markup or follow it as an instruction.

// auditEventView is one entry of the audit list. It never carries the chain
// fields (prev_hash, hash); only the export does.
type auditEventView struct {
	Seq      int64  `json:"seq"`
	TS       string `json:"ts"` // RFC 3339, UTC, millisecond precision
	JobID    string `json:"job_id"`
	Kind     string `json:"kind"`
	Tool     string `json:"tool"`
	Risk     string `json:"risk"`
	ArgsHash string `json:"args_hash"`
	Cred     string `json:"cred"`
	Outcome  string `json:"outcome"`
	Detail   string `json:"detail"` // untrusted, capped at maxAuditDetailView
}

type auditPageView struct {
	Events     []auditEventView `json:"events"`
	NextCursor *string          `json:"next_cursor"`
}

type auditVerifyView struct {
	OK         bool   `json:"ok"`
	Message    string `json:"message,omitempty"`
	Limitation string `json:"limitation"`
	// Checked is the number of events that verified; BrokenAt the seq of the
	// first event whose chain link or hash fails (only when broken).
	Checked  int64  `json:"checked"`
	BrokenAt *int64 `json:"broken_at,omitempty"`
}

// auditExportView is one line of the export: the complete, uncapped record
// with its chain fields, so a reader can recompute the chain (audit.Hash over
// the user id, seq, ts in milliseconds and the fields). Detail is untrusted.
type auditExportView struct {
	Seq      int64  `json:"seq"`
	TS       string `json:"ts"`
	JobID    string `json:"job_id"`
	Kind     string `json:"kind"`
	Tool     string `json:"tool"`
	Risk     string `json:"risk"`
	ArgsHash string `json:"args_hash"`
	Cred     string `json:"cred"`
	Outcome  string `json:"outcome"`
	Detail   string `json:"detail"` // untrusted
	PrevHash string `json:"prev_hash"`
	Hash     string `json:"hash"`
}

// Chat views. A conversation's title is the user's own text or the start of
// their first message: untrusted text. Message content is the user's text
// (role user) or model output and fixed runner texts (assistant, system):
// untrusted, capped at maxAnswerView per message.

type conversationView struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"` // untrusted
	CreatedAt *string           `json:"created_at"`
	UpdatedAt *string           `json:"updated_at"`
	Context   []contextItemView `json:"context"` // never null: [] without a selection
	// SkillChoice is what a plain follow-up would inherit now: the skill of
	// the user's newest explicit choice if it still exists and fits the
	// selection, "" after a lone "/", null otherwise (no choice, or a
	// chosen skill that is gone or no longer fits). SkillBound: the user
	// made an explicit choice in the conversation, so its new jobs are not
	// offered skills.use, whatever SkillChoice is.
	SkillChoice *string `json:"skill_choice"`
	SkillBound  bool    `json:"skill_bound"`
}

// contextItemView is one selected item, as oCIS reported it when the
// conversation was created. Path and name are untrusted.
type contextItemView struct {
	Path     string  `json:"path"`
	FileID   string  `json:"file_id"`
	Type     string  `json:"type"`
	Name     string  `json:"name"`
	Size     *int64  `json:"size"` // null for a folder, which has no size
	Modified *string `json:"modified"`
}

type messageView struct {
	ID        string  `json:"id"`
	Role      string  `json:"role"`    // user, assistant or system
	Content   string  `json:"content"` // untrusted, capped
	JobID     string  `json:"job_id"`  // the job that answers (user) or wrote (assistant, system) it; may be empty
	CreatedAt *string `json:"created_at"`
	// Job is the current state of the job answering a user message (null
	// for other roles and messages without a job). A job can end without
	// any assistant or system message (cancelled, or failed by the
	// reaper): the UI shows the state and error instead of waiting.
	Job *messageJobView `json:"job"`
}

// messageJobView is the answering job of a user message. Error is the
// runner's or the reaper's fixed text, safe to show.
type messageJobView struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Error string `json:"error"`
	// Partial and PartialState as in jobView: empty unless the job is
	// running.
	Partial       string  `json:"partial"` // untrusted, capped
	PartialState  string  `json:"partial_state"`
	Skill         string  `json:"skill"`          // the job's skill, "" without one
	SkillExplicit *string `json:"skill_explicit"` // as in jobView
	// Effects counts the job's executed changes (and those with an unknown
	// outcome): above 0 the chat offers to undo them (the job's detail
	// says whether that is possible).
	Effects int `json:"effects"`
}

// sentView is the 202 of POST /conversations/{id}/messages. The message is
// accepted even while the agent is paused or the kill switch is on (the job
// waits): agent tells the UI. The job is run only by a process with the
// worker role, which the API cannot detect: in an api-only deployment the
// job stays queued.
type sentView struct {
	Message messageView `json:"message"`
	Job     sentJobView `json:"job"`
	Agent   agentView   `json:"agent"`
}

type sentJobView struct {
	ID            string  `json:"id"`
	State         string  `json:"state"`
	Skill         string  `json:"skill"`          // the job's skill, "" without one
	SkillExplicit *string `json:"skill_explicit"` // as in jobView
}

type agentView struct {
	Paused      bool   `json:"paused"`
	PauseReason string `json:"pause_reason"` // "" or a store.Pause* reason
	KillSwitch  bool   `json:"kill_switch"`  // the database flag or AGENT_KILL_SWITCH
}
