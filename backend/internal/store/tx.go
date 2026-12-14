package store

import (
	"encoding/json"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/audit"
)

// Tx is the set of operations available inside a transaction. Methods return
// ErrNotFound, ErrFenceLost or ErrConflict (wrapped or bare) as documented on
// each area's types.
type Tx interface {
	// Now returns the store clock's current time in UTC.
	Now() time.Time

	// GetSystem returns the value for key, or ErrNotFound.
	GetSystem(key string) (string, error)
	// SetSystem creates or replaces the value for key.
	SetSystem(key, value string) error

	// AppendAudit adds an event to the user's chain, assigning the sequence
	// number, previous hash and hash inside the transaction. A zero TS becomes
	// Now(). UserID and Kind are required, and Kind must be one of the
	// audit.Kind* constants (audit.IsKind); anything else is ErrInvalid.
	AppendAudit(ev audit.Event) (audit.Record, error)
	// ReadAudit returns records with seq > afterSeq in ascending order.
	// limit <= 0 means 100; the maximum is 1000.
	ReadAudit(userID string, afterSeq int64, limit int) ([]audit.Record, error)
	// ReadAuditBefore returns records with seq < beforeSeq in descending
	// order; beforeSeq <= 0 starts at the newest record. Limits as ReadAudit.
	ReadAuditBefore(userID string, beforeSeq int64, limit int) ([]audit.Record, error)
	// VerifyAudit recomputes the user's whole chain and returns the number of
	// records that verified. A broken chain is an *audit.ChainError (wrapping
	// audit.ErrChainBroken) with the seq of the first failing record; the
	// count then stops before it.
	VerifyAudit(userID string) (int64, error)

	// PutDEK stores a wrapped data-encryption key. ErrConflict if the id
	// exists; a zero CreatedAt becomes Now().
	PutDEK(d DEK) error
	// GetDEK returns the key with the given id, or ErrNotFound.
	GetDEK(id string) (DEK, error)
	// ActiveDEK returns the newest non-retired key, or ErrNotFound if none.
	ActiveDEK() (DEK, error)
	// RetireDEK marks a key as no longer used for new data. Idempotent;
	// ErrNotFound if the id is unknown.
	RetireDEK(id string) error

	// PutUser upserts name and drive id and creates the default policy if the
	// user has none. An existing user keeps EnrolledAt and LastSeenAt.
	PutUser(u User) error
	// GetUser returns the user, or ErrNotFound.
	GetUser(id string) (User, error)
	// TouchUser moves last_seen_at forward (never backwards).
	TouchUser(id string, seenAt time.Time) error
	// DeleteUser removes the user and everything that cascades from it
	// (policy, token, labels, jobs). Audit records are never touched.
	DeleteUser(id string) error

	// GetPolicy returns the user's policy, or ErrNotFound.
	GetPolicy(userID string) (Policy, error)
	// PutPolicy validates and replaces the policy; UpdatedAt becomes Now().
	PutPolicy(p Policy) error

	// PutAppToken inserts or replaces the user's current app token record.
	PutAppToken(t AppToken) error
	// GetAppToken returns the user's token record, or ErrNotFound.
	GetAppToken(userID string) (AppToken, error)
	// SetAppTokenStatus changes the status of the stored token.
	SetAppTokenStatus(userID string, s TokenStatus) error

	// AddTokenLabel records a label this sidecar created. ErrConflict if it
	// already exists.
	AddTokenLabel(userID, label string) error
	// MarkTokenLabelDeleted records that the token with this label was
	// deleted. Idempotent; ErrNotFound if the label is unknown.
	MarkTokenLabelDeleted(userID, label string) error
	// ListTokenLabels returns the user's labels ordered by creation time.
	ListTokenLabels(userID string) ([]TokenLabel, error)

	// InsertJob adds a queued job (attempt 0). NotBefore defaults to Now() and
	// Checkpoint to {}. Its JobSkill must pass ValidateJobSkill (ErrInvalid)
	// and is stored with the tools sorted; a job with a Choice must be a chat job
	// with a conversation and the chosen skill as its JobSkill (origin SkillExplicit), or
	// none for "" (ErrInvalid). ErrNotFound if the user does not exist.
	InsertJob(j Job) (Job, error)
	// GetJobSkill returns the job's skill, allowed tools and origin (zero:
	// every tool), or ErrNotFound. It is a primary-key lookup that never
	// reads the job's checkpoint (the gate calls it for every tool call).
	GetJobSkill(userID, jobID string) (JobSkill, error)
	// NarrowJobSkill records the model's choice of a skill (origin
	// SkillModel) for the running job: its skill becomes skill and its tools
	// the intersection of tools and the stored tools (tools itself when the
	// job had no skill), so the set never grows, and returns the result. If
	// the job already runs the user's own (explicit) choice of the same
	// skill and nothing would change, it stays explicit. The arguments must
	// pass ValidateJobSkill (ErrInvalid). Fenced like SaveCheckpoint.
	NarrowJobSkill(userID, jobID, skill string, tools []string, fence int64) (JobSkill, error)
	// LastSkillChoice returns the user's newest explicit choice in the
	// conversation (a job's Choice; "" for a lone "/") and whether
	// there is one. The model's switches never count. Another user's
	// conversation has none.
	LastSkillChoice(userID, conversationID string) (skill string, ok bool, err error)
	// SkillChoiceAsOf is LastSkillChoice among the choices created at or
	// before at (a job's creation: the runner fixes a job's binding with it,
	// so a later choice never changes a job already queued or running).
	SkillChoiceAsOf(userID, conversationID string, at time.Time) (skill string, ok bool, err error)
	// ListUndoJobs returns the user's undo jobs (TriggerUndo) of the job
	// jobID (their TriggerRef), newest first, without their checkpoints.
	// Another user's jobs never count.
	ListUndoJobs(userID, jobID string) ([]UndoJob, error)
	// GetJob returns the user's job, or ErrNotFound.
	GetJob(userID, jobID string) (Job, error)
	// GetJobStatus returns the user's job's state and creation and update
	// times without reading the checkpoint (up to 1 MiB), or ErrNotFound.
	GetJobStatus(userID, jobID string) (JobStatus, error)
	// JobStatuses returns GetJobStatus for each of ids that is a job of the
	// user, keyed by id, in one query (no checkpoint is read). Ids of other
	// users or unknown ids are left out; repeats are fine. ErrInvalid for
	// more than MaxJobStatusIDs ids.
	JobStatuses(userID string, ids []string) (map[string]JobStatus, error)
	// ListJobs returns the user's jobs, newest first. f.Limit <= 0 means 50;
	// the maximum is 500.
	ListJobs(userID string, f JobFilter) ([]Job, error)
	// ListJobSummaries is ListJobs without the checkpoints and with each
	// job's step count and token sums (TokensIn, TokensOut over its steps,
	// 0 without steps) and its EndedAt (zero while live), in one query (same
	// order, filter and limits; no query per job).
	ListJobSummaries(userID string, f JobFilter) ([]JobSummary, error)
	// CancelJob cancels a job that is not terminal yet. ErrNotFound, or
	// ErrConflict if the job is already terminal.
	CancelJob(userID, jobID string) error
	// SaveCheckpoint stores the job's checkpoint. Fenced: ErrFenceLost unless
	// fence is the current lease generation of this running job; ErrConflict
	// if the job is terminal.
	SaveCheckpoint(userID, jobID string, checkpoint json.RawMessage, fence int64) error
	// SetJobPartial stores what the model of a running job is doing and the
	// text it has written so far (at most MaxPartialBytes of valid UTF-8;
	// PartialNone only with empty text, which clears it) and sets PartialAt.
	// It leaves the job itself (and its UpdatedAt, the jobs mark) alone; a
	// chat job's write moves the messages mark. Fenced like SaveCheckpoint.
	SetJobPartial(userID, jobID string, fence int64, state PartialState, text string) error
	// AppendStep adds a step to a running job's timeline and assigns its N.
	// Fenced like SaveCheckpoint.
	AppendStep(step JobStep, fence int64) (JobStep, error)
	// SumJobTokens returns the input and output tokens of all steps (llm and
	// tool) of all of the user's jobs, finished ones included, whose step
	// created_at is at or after since (zero means from the beginning). An
	// unknown user gives 0, 0, nil.
	SumJobTokens(userID string, since time.Time) (in, out int64, err error)
	// ListSteps returns the job's steps in order (empty for another user's job).
	ListSteps(userID, jobID string) ([]JobStep, error)

	// ClaimNextJob claims the oldest runnable job whose user has no active
	// lease and is not paused (a job already running is not touched). While
	// the kill switch (KillSwitchKey) is on it claims nothing. The bool is
	// false when nothing is runnable.
	ClaimNextJob(worker string, ttl time.Duration) (Claim, bool, error)
	// RenewLease extends the lease. ErrFenceLost if it is no longer ours.
	RenewLease(c Claim, ttl time.Duration) (Claim, error)
	// ReleaseJob frees the lease and moves the job to next (not running) if it
	// is still running. applied is false if the job was no longer running
	// (for example cancelled). An empty checkpoint keeps the stored one.
	// A release back to queued or waiting_approval refunds the attempt, so only
	// runs that crashed or ended terminally count towards the reaper's budget.
	ReleaseJob(c Claim, next JobState, checkpoint json.RawMessage, errMsg string) (applied bool, err error)
	// ReapExpired requeues or fails running jobs whose lease is gone.
	ReapExpired(maxAttempts int, backoff func(attempt int) time.Duration) (ReapResult, error)

	// AssertLease succeeds only if the job is running and the user's lease
	// names this job with this fence and a non-blank holder. Use it inside a
	// composite transaction (approval transition + idempotency + audit + step)
	// to prove the caller still owns the job. ErrNotFound if there is no such
	// job, ErrConflict if it is terminal, ErrFenceLost otherwise.
	AssertLease(userID, jobID string, fence int64) error
	// AssertLastClaim succeeds only if fence is the fence of the job's
	// latest claim: no claim of THIS job came after the one that got it,
	// whatever the job's state now (claims of the user's other jobs do not
	// count; release, cancel and reap keep it). ErrNotFound for no such job
	// of the user, ErrFenceLost otherwise (also for a job never claimed).
	// Use it in the transaction in which a stale-looking attempt settles a
	// record of a job that ended: a newer claim of the job may own it.
	AssertLastClaim(userID, jobID string, fence int64) error
	// RequeueJob releases the claim back to queued (as ReleaseJob does) and
	// delays the next claim until notBefore (zero means now). applied is false
	// if the job was no longer running.
	RequeueJob(c Claim, notBefore time.Time, checkpoint json.RawMessage) (applied bool, err error)

	// InsertApproval adds a pending approval for a running job. Fenced: the
	// caller must hold the job's lease (ErrFenceLost / ErrConflict /
	// ErrNotFound as for AssertLease). Invalid input gives ErrInvalid; a
	// duplicate id or idempotency key gives ErrConflict. It must run in the
	// SAME transaction as ReleaseJob(waiting_approval), so a job never waits
	// without its approvals, nor has approvals while still running.
	InsertApproval(a Approval, fence int64) (Approval, error)
	// GetApproval returns the user's approval, or ErrNotFound.
	GetApproval(userID, id string) (Approval, error)
	// GetApprovalKey returns the user's approval's list position
	// (RequestedAt and ID) without loading its args, or ErrNotFound.
	GetApprovalKey(userID, id string) (PageKey, error)
	// CountPendingOfLiveJobs counts the user's pending approvals whose job
	// has not ended (queued, running or waiting_approval): the ones the
	// user can still decide. It loads no approval.
	CountPendingOfLiveJobs(userID string) (int, error)
	// ListApprovals returns the user's approvals, newest first. f.Limit <= 0
	// means 50; the maximum is 500.
	ListApprovals(userID string, f ApprovalFilter) ([]Approval, error)
	// ListApprovalsToVerify is ListApprovals restricted to the approvals
	// whose NeedsVerification is true. It examines at most maxScan
	// candidates (<= 0 or more than MaxVerifyScan: MaxVerifyScan) in list
	// order, reading their state and result but not their args. If it
	// stopped because of maxScan, scannedTo is the key of the last row it
	// examined: everything up to it is covered, so a client continues after
	// it. Otherwise scannedTo is nil.
	ListApprovalsToVerify(userID string, f ApprovalFilter, maxScan int) (list []Approval, scannedTo *PageKey, err error)
	// DecideApproval records the user's decision (approved or rejected) on a
	// pending approval. ErrNotFound; ErrConflict if it is no longer pending;
	// ErrExpired if it is past ExpiresAt (state unchanged); ErrInvalid if the
	// decision is not approved/rejected, decidedBy is empty or argsHash does
	// not match the stored hash (state unchanged). Run it in the same
	// transaction as the approval_decided audit event and ResumeJobIfSettled,
	// so a decision is never recorded without the job being resumed.
	DecideApproval(userID, id string, decision ApprovalState, decidedBy, argsHash string) (Approval, error)
	// ApprovalDecidable reports, without changing anything, whether the
	// approval could be decided now: ErrNotFound, ErrConflict if it is not
	// pending, ErrExpired if it is past its expiry (the store's clock), in
	// the order DecideApproval checks them.
	ApprovalDecidable(userID, id string) error
	// DecideApprovalSubset approves a pending approval in part: like
	// DecideApproval with decision approved (same errors, same transaction
	// rules), and it stores sub as the approved arguments, hash and key
	// (Approval.ExecArgs). ErrInvalid also if sub's args are not valid
	// JSON or its hash or key is empty or equal to the original's.
	DecideApprovalSubset(userID, id, decidedBy, argsHash string, sub ApprovedSubset) (Approval, error)
	// TransitionApproval is the worker's compare-and-swap between states, for
	// the edges ApprovalTransitionAllowed permits. ErrInvalid for any other
	// edge, ErrNotFound, ErrConflict if the current state is not from.
	TransitionApproval(userID, id string, from, to ApprovalState, patch ApprovalPatch) (Approval, error)
	// AcknowledgeApproval records that the user checked the uncertain
	// outcome of a settled approval (Terminal and OutcomeUncertain): it sets
	// AcknowledgedAt and AcknowledgedBy and changes nothing else, so the
	// state machine and what may execute are untouched. Settled approvals
	// never move again, so an acknowledgement is never followed by another
	// outcome. changed is false (and nothing is written) if it was already
	// acknowledged. ErrNotFound; ErrInvalid if by is empty; ErrConflict if
	// the approval is not settled or its outcome is certain. Run it in the
	// same transaction as the approval_acknowledged audit event (when
	// changed).
	AcknowledgeApproval(userID, id, by string) (a Approval, changed bool, err error)
	// ExpireApprovals moves every pending approval past its ExpiresAt to
	// expired and returns what it changed. Run it in the same transaction as
	// ResumeJobIfSettled for every returned ref: the refs are never returned
	// again, so a split would strand the job in waiting_approval.
	ExpireApprovals() ([]ApprovalRef, error)
	// ExpireEndedJobApprovals moves the pending and approved approvals of
	// jobs that have ended (succeeded, failed, cancelled) to expired, oldest
	// first (requested_at, then id), at most limit rows (limit <= 0 means
	// 100, the maximum is 1000), and returns what it changed. An approved
	// row keeps its decided_by and decided_at. It never touches executing
	// approvals (their outcome is open and is reconciled instead), settled
	// ones, or the approvals of a job that has not ended. Run it in the same
	// transaction as the approval_expired audit event for every returned ref.
	ExpireEndedJobApprovals(limit int) ([]ApprovalRef, error)
	// ResumeJobIfSettled moves a job from waiting_approval back to queued
	// (claimable now) when none of its approvals is still pending. It returns
	// false if the job is not waiting or something is still pending. Call it
	// in the same transaction as the DecideApproval or ExpireApprovals that may
	// have settled the job (see those methods).
	ResumeJobIfSettled(userID, jobID string) (resumed bool, err error)

	// BeginIdempotent records that a call with this key has started. If the
	// key is new it returns nil. If the key exists nothing changes and the
	// existing record is returned, so a restarted worker sees started, done or
	// failed instead of running the call again. Key, UserID and Tool are
	// required (ErrInvalid); a key owned by another user is ErrConflict; an
	// unknown user is ErrNotFound. In transaction A of the execution protocol
	// an ErrConflict from the preceding approved->executing transition means
	// "already started: reconcile via GetIdempotent". Keys must be derived by
	// the server (job id, call id, arguments hash), never taken from user input.
	BeginIdempotent(rec IdemRecord) (existing *IdemRecord, err error)
	// FinishIdempotent moves a started record to done or failed and stores the
	// result (clearing Suspended and SettleUntil). ErrInvalid for other states or malformed JSON, ErrNotFound, and
	// ErrConflict if the record is not started.
	FinishIdempotent(userID, key string, state IdemState, result json.RawMessage) error
	// SuspendIdempotent marks a started record suspended and stores the
	// partial result (valid JSON, else ErrInvalid); it stays started. Call it
	// only under the job's lease and after the call returned (see
	// IdemRecord.Suspended). ErrNotFound, ErrConflict if not started.
	SuspendIdempotent(userID, key string, result json.RawMessage) error
	// NoteIdempotent stores a partial result on a started record without
	// suspending it (valid JSON, else ErrInvalid): the items an interrupted
	// call performed before a request whose outcome is unknown. Its clock
	// and marks stay. ErrNotFound, ErrConflict if not started.
	NoteIdempotent(userID, key string, result json.RawMessage) error
	// ResumeIdempotent clears the suspension of a suspended record (and its
	// SettleUntil), keeps its result and sets started_at to now (the resumed
	// attempt starts now).
	// ErrNotFound, ErrConflict if it is not a suspended started record.
	ResumeIdempotent(userID, key string) error
	// DeferIdempotent sets (or with a zero time clears) SettleUntil of a
	// started record. ErrNotFound, ErrConflict if it is not started.
	DeferIdempotent(userID, key string, until time.Time) error
	// GetIdempotent returns the user's record, or ErrNotFound.
	GetIdempotent(userID, key string) (IdemRecord, error)
	// ListStartedIdempotent returns started records with started_at <=
	// olderThan, oldest first (calls whose outcome may be unknown). limit <= 0
	// means 100; the maximum is 1000. No production code calls it (the
	// scheduler reconciles via ListStartedIdempotentOfEndedJobs); it serves
	// diagnostics and tests.
	ListStartedIdempotent(olderThan time.Time, limit int) ([]IdemRecord, error)
	// ListStartedIdempotentOfEndedJobs returns the same records as
	// ListStartedIdempotent, but only those whose job (the key's prefix before
	// the first ":", a job of the record's user) has ended (succeeded, failed,
	// cancelled) at or before endedBefore (jobs.ended_at) or no longer
	// exists, oldest first. Records of active jobs and of jobs that ended
	// only just now are left out, so they cannot hide the records of jobs
	// ended long enough behind them. limit <= 0 means 100; the maximum is
	// 1000.
	ListStartedIdempotentOfEndedJobs(olderThan, endedBefore time.Time, limit int) ([]IdemRecord, error)

	// PausePolicy pauses the agent for reason unless a pause that outranks it
	// is already in place (see PauseSupersedes). changed is false if nothing
	// was written. ErrInvalid for an empty or unknown reason, ErrNotFound.
	PausePolicy(userID, reason string) (changed bool, err error)
	// ClearPause resumes the agent only if the current pause reason is one of
	// reasons. ErrInvalid if none or an unknown reason is given; ErrNotFound.
	ClearPause(userID string, reasons ...string) (cleared bool, err error)
	// WipeAppToken empties the stored ciphertext and nonce and marks the token
	// revoked (the label and key reference stay). ErrNotFound if there is no
	// token. Sealed data is encrypted, so this is a removal of the secret from
	// the live row, not a secure erase of free pages.
	WipeAppToken(userID string) error

	// ListUsers returns users in user id order after afterID. limit <= 0 means
	// 100; the maximum is 1000.
	ListUsers(afterID string, limit int) ([]User, error)
	// ListDormantUsers returns the ids of users that are not paused, have
	// dormancy_days > 0 and were last seen at or before now minus that many
	// days, least recently seen first. limit <= 0 means 100; the maximum is
	// 1000.
	ListDormantUsers(now time.Time, limit int) ([]string, error)
	// ListTokensDueForRenewal returns valid tokens that have reached half of
	// their lifetime (including expired ones), soonest expiry first. limit <= 0
	// means 100; the maximum is 1000.
	ListTokensDueForRenewal(now time.Time, limit int) ([]TokenDue, error)

	// ListProactiveDue returns the ids of users with proactive work enabled
	// whose sweep is due at now: never swept (no cursor or no last sweep) or
	// last swept at or before now minus their sweep interval. Paused users
	// are included (the caller records why it skips them). In user id order
	// after afterID; limit <= 0 means 100, the maximum is 1000.
	ListProactiveDue(now time.Time, afterID string, limit int) ([]string, error)

	// ListWatchUsers returns the ids of enrolled users with proactive work
	// enabled, not paused, and at least one watch folder, in user id order
	// after afterID; limit <= 0 means 100, the maximum is 1000.
	ListWatchUsers(afterID string, limit int) ([]string, error)

	// GetCursor returns the user's cursor; an absent cursor is a zero cursor
	// with empty, non-nil MemoryETags and WatchETags maps.
	GetCursor(userID string) (Cursor, error)
	// PutCursor inserts or replaces the user's cursor. ErrInvalid without a
	// user id, ErrNotFound for an unknown user.
	PutCursor(c Cursor) error

	// InsertConversation adds a conversation (ID generated if empty; the
	// title may be empty) with its Context (ValidateContext; stored in order
	// and never changed afterwards). ErrInvalid for a bad title or context
	// or no user id,
	// ErrNotFound for an unknown user, ErrConflict for a duplicate id and
	// ErrLimit when the user already holds MaxConversationsPerUser (counted
	// in this transaction).
	InsertConversation(c Conversation) (Conversation, error)
	// GetConversation returns the user's conversation with its context, or
	// ErrNotFound.
	GetConversation(userID, id string) (Conversation, error)
	// GetConversationHead is GetConversation without the context (Context
	// nil): for checks that do not read it.
	GetConversationHead(userID, id string) (Conversation, error)
	// ListConversations returns the user's conversations, most recently
	// updated first (updated_at DESC, id DESC). The keyset is updated_at, so
	// a conversation that gets a message or a rename during a walk moves
	// above the cursor: a walk sees it at most once, maybe not at all (a
	// client reloads from the top to see it). Every conversation carries its
	// context; f.FileID narrows the list to the conversations whose context
	// holds that file id (ErrInvalid for a malformed one).
	ListConversations(userID string, f ConversationFilter) ([]Conversation, error)
	// RenameConversation sets the title and moves updated_at. ErrNotFound,
	// ErrInvalid for a bad title.
	RenameConversation(userID, id, title string) error
	// DeleteConversation deletes the conversation and its messages (not its
	// jobs) and returns the ids of the user's non-terminal chat jobs whose
	// trigger_ref is the conversation, so the caller can cancel them in the
	// same transaction. ErrNotFound.
	DeleteConversation(userID, id string) ([]string, error)
	// InsertMessage adds a message (ID generated) and moves the
	// conversation's updated_at. ErrInvalid for a bad role or content,
	// ErrNotFound if the conversation is not the user's or a given JobID is
	// not a job of the user, ErrConflict for a duplicate id.
	InsertMessage(m Message) (Message, error)
	// ListMessages returns the conversation's messages, newest first.
	// ErrNotFound if the conversation is not the user's.
	ListMessages(userID, conversationID string, f MessageFilter) ([]Message, error)
	// GetMessageKey returns the list position (CreatedAt and ID) of a
	// message of the user's conversation, without its content, or
	// ErrNotFound (also for a message of another conversation or user).
	GetMessageKey(userID, conversationID, id string) (PageKey, error)
	// ListRecentMessages returns the last n (1..MaxRecentMessages, larger
	// values are capped) messages of role user or assistant, oldest first,
	// leaving out the messages that belong to excludeJobID (if not empty).
	// ErrNotFound if the conversation is not the user's.
	ListRecentMessages(userID, conversationID string, n int, excludeJobID string) ([]Message, error)
	// CountJobsInStates counts the user's jobs in any of states (all states
	// if empty) with the given trigger kind (any kind if empty).
	CountJobsInStates(userID string, states []JobState, triggerKind string) (int, error)
	// CountJobsSince counts the user's jobs in any state created at or after
	// since with the given trigger kind (any kind if empty).
	CountJobsSince(userID, triggerKind string, since time.Time) (int, error)
	// CountJobsOfKinds counts, in one query, the user's jobs whose trigger
	// kind is one of kinds (none: 0), in any of states (all states if
	// empty), created at or after since (zero: any time). ErrInvalid for an
	// unknown state.
	CountJobsOfKinds(userID string, kinds []string, states []JobState, since time.Time) (int, error)
	// CountConversations counts the user's conversations.
	CountConversations(userID string) (int, error)
	// ChangeMarks returns the user's change marks (see ChangeMarks).
	ChangeMarks(userID string) (ChangeMarks, error)
}
