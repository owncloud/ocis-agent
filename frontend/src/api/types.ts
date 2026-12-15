// JSON shapes of the sidecar's REST API (/agent-api/v1), field for field as
// the server encodes them. Times are RFC 3339 strings in UTC, or null when
// they do not apply. Fields documented as untrusted are file data, model
// output or other clients' text: render them as plain text only. The server
// may add fields; unknown fields are ignored.

// A page of a list: follow next_cursor until it is null. A page can hold
// fewer entries than the limit, even none, and still carry a cursor.
//
// Enumerations are written `X | (string & {})`: the server may send a value
// this client does not know yet, and the type keeps X's members (a bare
// `X | string` collapses to string). A comparison with a misspelt literal is
// still not an error, so write case labels and compared literals as
// `'value' satisfies X`.
export type Page<K extends string, T> = { [P in K]: T[] } & { next_cursor: string | null }

export type PauseReason =
  | ''
  | 'user'
  | 'dormant'
  | 'token_anomaly'
  | 'credential_invalid'
  | 'credential_revoked'
  | 'credential_expired'

export type TokenStatus = 'valid' | 'invalid' | 'revoked' | 'none'

export interface StatusUser {
  id: string
  name: string // display name: untrusted
  login: string
}

export interface StatusToken {
  status: TokenStatus | (string & {})
  expires_at: string | null
}

export interface Budget {
  used_tokens: number // today (UTC)
  daily_tokens: number // never above the operator cap
  resets_at: string | null // the next UTC midnight
}

export interface KillSwitch {
  database: boolean
  environment: boolean
}

export interface Model {
  id: string
  label: string
}

export interface ModelPreferences {
  chat: string | null
  proactive: string | null
}

export interface Models {
  default: string
  available: Model[]
  preferences: ModelPreferences
}

// The codes of status.proactive.blocked: why no review could start now.
export type ProactiveBlock =
  | ''
  | 'proactive_disabled'
  | 'kill_switch'
  | 'paused'
  | 'credentials_invalid'
  | 'quiet_hours'
  | 'live_job'
  | 'daily_cap'
  | 'budget'

// The proactive state in the status (read-only).
export interface ProactiveState {
  enabled: boolean
  last_sweep_at: string | null // the last scheduled or requested review
  next_sweep_at: string | null // an estimate of the next scheduled one; null while off
  blocked: ProactiveBlock | (string & {})
  daily_jobs: number // the operator's limit of reviews per UTC day
}

// GET /status (and the body of enrol, pause and resume).
export interface Status {
  enrolled: boolean
  user: StatusUser
  paused: boolean
  pause_reason: PauseReason | (string & {})
  token: StatusToken
  budget: Budget
  kill_switch: KillSwitch
  models: Models
  pending_approvals: number // pending approvals of live jobs only
  proactive?: ProactiveState // absent from an older server
}

export interface Revoked {
  revoked: number
}

export interface Renewed {
  renewed: boolean
  old_cleaned: boolean
}

// One of the user's app tokens in the revoke-all confirmation.
export interface TokenSummary {
  label: string // untrusted
  created_at: string | null
  expires_at: string | null
  ours: boolean
}

export interface RevokeAllPreview {
  tokens: TokenSummary[]
}

// GET and PUT /settings.
export interface Settings {
  proactive_enabled: boolean
  watch: string[] // the user's own paths: untrusted text
  sweep_interval: string // a Go duration, e.g. "15m0s"
  quiet_hours: string
  daily_tokens: number
  daily_tokens_max: number // the operator cap, read-only
  dormancy_days: number // read-only
  models: ModelPreferences
}

// PUT /settings body: only the mentioned fields change (at least one).
// daily_tokens null follows the operator cap again; a model null clears
// the preference of that task.
export interface SettingsUpdate {
  proactive_enabled?: boolean
  watch?: string[]
  sweep_interval?: string
  quiet_hours?: string
  daily_tokens?: number | null
  models?: { chat?: string | null; proactive?: string | null }
}

export type JobState = 'queued' | 'running' | 'waiting_approval' | 'succeeded' | 'failed' | 'cancelled'

// What started a job: a chat question, a scheduled review, a change in a
// watched folder, a review the user asked for, or an undo of an earlier
// job.
export type TriggerKind = 'chat' | 'schedule' | 'file_event' | 'manual' | 'undo'

// What the model of a running job is doing: '' (nothing to show),
// thinking (no visible text yet) or writing.
export type PartialState = '' | 'thinking' | 'writing'

export interface Job {
  id: string
  trigger_kind: TriggerKind | (string & {})
  trigger_ref: string // the conversation id of a chat job, the undone job's id of an undo job, else ''
  goal: string // untrusted, capped
  state: JobState | (string & {})
  attempt: number
  runs: number
  created_at: string | null
  updated_at: string | null
  ended_at: string | null // null while the job is live
  error: string // a fixed reason text, safe to show
  steps_count: number
  tokens_in: number // summed over the job's steps
  tokens_out: number
  partial: string // the unfinished answer of a running job: untrusted, capped, '' otherwise
  partial_state: PartialState | (string & {})
  skill: string // the skill the job runs with now (the agent may have switched it), '' without one
  // the user's own choice in the job's message: the /name, '' for a lone '/',
  // null when the message chose nothing (plain text, inherited or not)
  skill_explicit: string | null
}

export interface Step {
  n: number
  kind: string
  tool: string
  call_id: string
  status: string
  tokens_in: number
  tokens_out: number
  summary: string // untrusted, capped
  approval_id: string
  created_at: string | null
}

// Why a job's changes cannot be undone now (JobUndo.reason): '' when they
// can; treat an unknown code like nothing_to_undo.
export type UndoReason =
  | ''
  | 'undo_job'
  | 'not_ended'
  | 'no_changes'
  | 'undo_in_progress'
  | 'made_before_undo'
  | 'nothing_to_undo'

// The undo state of a job (GET /jobs/{id}), computed by the server.
export interface JobUndo {
  effects: number // its executed changes (and those with an unknown outcome)
  can_undo: boolean // POST /jobs/{id}/undo would be accepted now (the cooldown aside)
  reason: UndoReason | (string & {})
  job: { id: string; state: JobState | (string & {}) } | null // the newest undo of this job
}

export interface JobDetail extends Job {
  steps: Step[]
  answer: string // model text: untrusted, capped
  undo?: JobUndo // absent from older servers: no undo offered
}

export type JobPage = Page<'jobs', Job>

export type ApprovalState =
  | 'pending'
  | 'approved'
  | 'rejected'
  | 'expired'
  | 'executing'
  | 'executed'
  | 'failed'
  | 'unknown'

export type Risk = 'read' | 'write' | 'destructive' | 'outward'

export type ItemStatus = 'done' | 'skipped' | 'failed' | 'unknown'

// The ops of the items of files.reorganize (mkdir, move, trash) and
// files.undo (trash, move, restore from the trash, restore_version).
export type ItemOp = 'mkdir' | 'move' | 'trash' | 'restore' | 'restore_version'

// The kinds of change an undo proposal lists as not undoable
// (preview.cannot_undo[].op): the op of a file tool (its name without
// "files.") or of an item record.
export type ChangeOp =
  | ItemOp
  | 'write_new'
  | 'create_folder'
  | 'copy'
  | 'overwrite'
  | 'delete'
  | 'reorganize'

// One item record of a call with items (files.reorganize, files.undo);
// untrusted paths and ETags, fixed reason. Empty fields are absent.
export interface ItemRecord {
  id: string
  op: ItemOp | (string & {})
  path?: string
  from?: string
  to?: string
  etag_before?: string
  etag_after?: string
  trash_key?: string
  file_id?: string
  version?: string
  ref?: string // files.undo: the reversed record (<approval id>/<record id>)
  also?: string[] // files.undo: the other records the item reverses with it (one file changed several times)
  status: ItemStatus | (string & {})
  reason?: string
  // done because the state was found, not performed by that attempt (an
  // earlier attempt's or the user's work); an undo must not reverse it
  // unchecked
  observed?: boolean
}

export interface Outcome {
  state: string // done, failed, unknown, rejected or expired
  summary: string // untrusted, capped
  reason: string
  diff: string // untrusted, capped
  items?: ItemRecord[] // only for calls with items
  // done, but stopped between its items (the items not run are skipped)
  stopped?: boolean
}

export interface Approval {
  id: string
  job_id: string
  call_id: string
  tool: string
  risk: Risk | (string & {})
  args: unknown // the stored JSON, exactly what executes: untrusted
  args_hash: string
  target_etag: string
  rationale: string // the model's explanation: untrusted, unverified
  preview: unknown // untrusted
  state: ApprovalState | (string & {})
  requested_at: string | null
  expires_at: string | null
  decided_by: string
  decided_at: string | null
  executed_at: string | null
  outcome: Outcome | null
  job_ended: boolean
  needs_verification: boolean // the outcome is uncertain and not acknowledged
  acknowledged_at: string | null // when the user said they checked the outcome
  acknowledged_by: string
  approved_args: unknown // the approved subset of a partial approval (what executes), else null; untrusted
  approved_args_hash: string // its hash, else ""
}

export type ApprovalPage = Page<'approvals', Approval>

export interface Approvals {
  approvals: Approval[]
}

export type Decision = 'approve' | 'reject'

export interface DecisionItem {
  id: string
  args_hash: string
  items?: string[] // approve only these items (files.reorganize, files.undo)
}

export interface Conversation {
  id: string
  title: string // untrusted
  created_at: string | null
  updated_at: string | null
  // what a plain follow-up would inherit now: the skill of the user's newest
  // /name (still known and fitting), '' after a lone '/', null for none
  // (also when the chosen skill is gone or no longer fits)
  skill_choice: string | null
  // the user made an explicit choice here: new jobs are never offered a
  // switch by the agent, whatever skill_choice is
  skill_bound: boolean
}

export type ConversationPage = Page<'conversations', Conversation>

export interface MessageJob {
  id: string
  state: JobState | (string & {})
  error: string
  partial: string // as in Job: untrusted, '' unless the job is running
  partial_state: PartialState | (string & {})
  skill: string // as in Job
  skill_explicit: string | null // as in Job: the user's choice in this message (what is inherited is Conversation.skill_choice)
  effects?: number // the job's executed changes (absent from older servers)
}

export interface Message {
  id: string
  role: 'user' | 'assistant' | 'system' | (string & {})
  content: string // untrusted, capped
  job_id: string
  created_at: string | null
  job: MessageJob | null
}

export type MessagePage = Page<'messages', Message>

export interface Sent {
  message: Message
  job: { id: string; state: JobState | (string & {}); skill: string; skill_explicit: string | null }
  agent: { paused: boolean; pause_reason: PauseReason | (string & {}); kill_switch: boolean }
}

// What a skill accepts, checked against the conversation's context.
export type SkillAccepts = 'folder' | 'file' | 'files' | 'any' | 'none'

// A premade skill (GET /skills); the instructions are never sent.
export interface Skill {
  name: string
  title: string
  description: string
  accepts: SkillAccepts | (string & {})
  min_items: number
  max_items: number
}

export interface SkillList {
  skills: Skill[]
}

export interface MemoryFileInfo {
  name: string
  size: number
  etag: string
  modified: string
}

export interface MemoryList {
  files: MemoryFileInfo[]
}

export interface MemoryFile {
  name: string
  content: string // untrusted
  etag: string
  truncated: boolean
  editable: boolean
}

export interface MemoryEdit {
  name: string
  etag: string
  diff: string // untrusted, capped
}

export interface AuditEvent {
  seq: number
  ts: string
  job_id: string
  kind: string
  tool: string
  risk: string
  args_hash: string
  cred: string
  outcome: string
  detail: string // untrusted, capped
}

export type AuditPage = Page<'events', AuditEvent>

export interface AuditVerify {
  ok: boolean
  message?: string
  limitation: string
  checked: number // the events verified (on a break: those before it)
  broken_at?: number // the seq of the first event that does not verify
}

export interface ApiErrorBody {
  error: { code: string; message: string; request_id?: string }
}
