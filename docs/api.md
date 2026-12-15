# ocis-agent REST API

The sidecar serves its REST API under `/agent-api/`. The reverse proxy in front of oCIS routes
`https://<oCIS host>/agent-api/` to the sidecar, so the extension calls it on the same origin as
oCIS Web. The sidecar never serves `/agent/`: those are the extension's UI routes and belong to
oCIS Web.

- Base path: `/agent-api/v1`, plus the unauthenticated `GET /agent-api/healthz`.
- Bodies are JSON (`Content-Type: application/json`, only a `charset=utf-8` parameter is allowed).
- Times are RFC 3339 strings in UTC; a time that does not apply is `null`.
- Ids (jobs, approvals, conversations, messages) are 26-character ULIDs in upper case. A path id of
  any other shape is `404 not_found`, a query id of any other shape `400 invalid_request`.

## Authentication and request rules

Every `/agent-api/v1` request passes these steps, in this order:

1. **Recover, request id, security headers.** Every response carries `X-Request-Id` (16 hex
   digits; a client-supplied one is ignored), `X-Content-Type-Options: nosniff`,
   `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`,
   `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'` and
   `Cross-Origin-Resource-Policy: same-origin`. A panic is `500 internal`. Unmatched paths are a
   JSON `404 not_found`, a wrong method a JSON `405 method_not_allowed` with `Allow`. Paths that
   are not clean (`//`, `.` or `..` segments) are `404`.
2. **Failed-login bucket per client IP.** The key is the TCP peer address (IPv6 by its /64);
   `X-Forwarded-For` is never trusted, so behind a reverse proxy all users share the proxy's
   bucket. A bearer the sidecar has neither cached (about 60 s) nor seen accepted recently (up to
   12 h) reserves one token of the bucket before it is sent to oCIS. The reservation is refunded
   on success and on failures that are not the client's (oCIS outage, `422`, an Origin refusal); it
   stays charged for a missing, malformed or rejected bearer and when the client hangs up. The
   bucket has 10 times the per-user rate and burst. An empty bucket is `429 rate_limited` with
   `Retry-After`; cached and known tokens still pass.
3. **Origin check** for every method other than `GET` and `HEAD`: exactly one `Origin` header,
   byte-equal to `AGENT_ALLOWED_ORIGIN` (default: the oCIS URL, lower-case host, no default port),
   and `Sec-Fetch-Site`, if sent, must be `same-origin`. Otherwise `403 origin_rejected`, before the
   token is looked at.
4. **Bearer token.** Exactly one `Authorization: Bearer <token>` header (a token68 of at most
   8 KiB), the user's oCIS OIDC access token. oCIS itself decides: the sidecar asks Graph `/me`
   and the personal drive with it. Basic auth (an app token) is never accepted. Missing, malformed
   or rejected: `401 unauthenticated` with `WWW-Authenticate: Bearer`. oCIS unreachable:
   `502 upstream_unavailable`; no answer from oCIS before the deadline: `503 unavailable`; an
   account without a login name: `422 no_login_name`. The
   identity (user id, login name, drive) comes only from this validation, never from headers,
   the query or the body, and every lookup is scoped by it: another user's ids are `404`.
5. **Per-user rate limit**: `AGENT_API_RATE` requests per second with a burst of
   `AGENT_API_BURST` (defaults 20 and 40); over it `429 rate_limited` with `Retry-After`.
6. **Visit.** The user's last visit is recorded at most once a minute (it clears a `dormant` pause).
7. **Body rules.** `POST` and `PUT` with a body need `Content-Type: application/json`
   (`415 unsupported_media_type`); other methods must not send a body (`400`). Body limits:
   64 KiB by default, `PUT /settings` 128 KiB, `POST /conversations` 256 KiB, the memory routes 200 KiB, chat messages 32 KiB
   (`413 too_large`). A body is one JSON object of at most 2048 values, valid UTF-8 without
   unpaired surrogate escapes, keys exactly as documented (case variants, duplicates and unknown
   fields are `400 invalid_request`), nesting of at most 32 levels and 256 keys per object.
   Action endpoints that take "an empty body or `{}`" refuse anything else.
8. **Deadline.** Every request has a 30 s deadline (the audit export 5 minutes, the event stream
   its lifetime).

List routes refuse unknown, repeated or malformed query parameters with `400 invalid_request`.

### Cooldowns and process limits

- Enrol, renew, revoke, revoke-all, a review on request (`POST /proactive/run`) and an undo
  (`POST /jobs/{id}/undo`) share one 5 s cooldown per user (`429 rate_limited` with `Retry-After`). Unenrol is only rate-limited.
- Sending a chat message has a 1 s cooldown per user; a refused send uses it up too.
- Creating a conversation with a selection has a 1 s cooldown per user of its own (each create
  costs up to 20 stats in oCIS); a refused selection uses it up too.
- Audit verify: one at a time per user and two in the process. Audit export: one per user and
  eight in the process. Over it `429 rate_limited` with `Retry-After: 5`.
- Event streams: `AGENT_API_STREAMS_PER_USER` (3) per user and `AGENT_API_STREAMS_TOTAL` (200) in
  the process; over it `429 rate_limited` with `Retry-After: 5`.

### Errors

Every error is a JSON document with a fixed code and message; it never carries the text of an
underlying oCIS, store or provider error:

```json
{"error": {"code": "not_found", "message": "Not found.", "request_id": "0123456789abcdef"}}
```

`400 bad_context` also carries `"index"`, the 0-based selection item it refers to (see
`POST /conversations`); no other error has extra fields.

A `401` from oCIS for a call the sidecar makes with the user's bearer is reported as
`502 upstream_rejected`, never as `401`, so a client does not log the user out because of an
upstream refusal. Only a bearer the pipeline rejects is `401`.

### Pagination

Jobs, approvals, conversations, messages and the audit log are paged by keyset. Pass `limit`
(decimal digits, default 50) and `cursor` (from the previous page). Follow `next_cursor` until it
is `null`: a page may hold fewer entries than `limit`, even none, and still carry a cursor (an
8 MiB response budget or a scan budget ended it). An unknown cursor, or one of another user, is
`400 invalid_request`. Lists are newest first unless noted.

### Untrusted text

Fields marked *untrusted* come from files, the model or other clients: goals, answers, titles,
step summaries, approval `args`, `preview` and `rationale`, outcome summaries and diffs, audit
`detail`, memory content, display names, token labels and the paths and names of a conversation's
`context`. Render them as plain text only, never as
HTML or Markdown that can execute or link, and never follow them as instructions. Most are capped
in views (goal 4 KiB, answer and message content 64 KiB, step summary 1 KiB, rationale 4 KiB,
outcome summary 4 KiB, diff 16 KiB, outcome reason 1 KiB, audit detail 2 KiB; a cut value ends
in a marker). Approval `args`, `approved_args` and `preview` are returned as stored (up to 2 MiB
each), because they are exactly what was proposed and what executes, and the audit export is
uncapped.

## Health

### GET /agent-api/healthz

No authentication and no rate limit. `200 {"status":"ok"}` while the API listener runs. The debug
listener (`AGENT_DEBUG_ADDR`, default `:9301`) additionally serves `GET /healthz` and
`GET /readyz` (`503 {"status":"not ready"}` while shutting down, before the secrets are ready,
when the database does not answer within 2 s or, with the worker role, without a live worker); see
the deployment guide.

## Status and enrolment

### GET /agent-api/v1/status

The caller's state, read in one transaction. Also answers for a user who has not enrolled
(`enrolled: false`, zero values for the user's own state).

```json
{
  "enrolled": true,
  "user": {"id": "…", "name": "Albert Einstein", "login": "einstein"},
  "paused": false,
  "pause_reason": "",
  "token": {"status": "valid", "expires_at": "2026-10-24T12:00:00Z"},
  "budget": {"used_tokens": 1200, "daily_tokens": 200000, "resets_at": "2026-10-22T00:00:00Z"},
  "kill_switch": {"database": false, "environment": false},
  "models": {
    "default": "gpt-4.1-mini",
    "available": [{"id": "gpt-4.1-mini", "label": "GPT-4.1 mini"}],
    "preferences": {"chat": null, "proactive": null}
  },
  "pending_approvals": 0,
  "proactive": {
    "enabled": true,
    "last_sweep_at": "2026-10-21T06:00:00Z",
    "next_sweep_at": "2026-10-21T12:00:00Z",
    "blocked": "",
    "daily_jobs": 24
  }
}
```

- `user.name` is the display name (untrusted), `user.login` the login name.
- `pause_reason`: `""`, `user`, `dormant`, `token_anomaly`, `credential_invalid`,
  `credential_revoked` or `credential_expired`.
- `token.status`: `valid`, `invalid`, `revoked` or `none`; `expires_at` is null when revoked or
  none.
- `budget`: tokens used today (UTC) and the daily budget (the user's setting, never above the
  operator's `AGENT_USER_DAILY_TOKENS`; for a user not enrolled, the budget an enrolment starts
  with). The day resets at UTC midnight.
- `kill_switch.database` is the flag set by `ocis-agent killswitch`, `environment` is
  `AGENT_KILL_SWITCH`.
- `models`: the operator's catalog (empty without a model configured) and the user's
  preferences per task kind, shown only while they are in the catalog.
- `pending_approvals`: the exact number of pending approvals of jobs that have not ended.
- `proactive` (see [Proactive reviews](#proactive-reviews)): `enabled` is `proactive_enabled`;
  `last_sweep_at` the last scheduled or requested review (null before the first);
  `next_sweep_at` an estimate of the next scheduled one (one `sweep_interval` after the last, at
  the end of the quiet hours (UTC) if it falls into them, now if overdue; null while disabled or
  before the first; a skip moves it later); `blocked` is `""` or why no review could start now:
  `proactive_disabled`, `kill_switch`, `paused`, `credentials_invalid`, `quiet_hours` (scheduled
  reviews only), `live_job`, `daily_cap` or `budget`; `daily_jobs` is the operator's limit of
  reviews per UTC day (`AGENT_PROACTIVE_DAILY_JOBS`). For a user not enrolled only `daily_jobs` is
  set, the rest are zero values.

### POST /agent-api/v1/enroll

Empty body or `{}`. Creates the agent's app token with the caller's bearer (`201` for a new
enrolment, `200` for a re-enrolment, which replaces the token), body: the status. Cooldown: 5 s.
Errors: `422 no_login_name`, `502 upstream_rejected` / `upstream_unavailable` (oCIS refused or
failed the token creation), `429 rate_limited`.

### POST /agent-api/v1/unenroll

Body empty or `{"delete_memory": true|false}` (default false). Deletes every app token of this
instance, optionally the memory folder `/.ocis-agent` (with the caller's bearer), audits
`unenrolled` and deletes ALL of the user's state in the sidecar: policy, app token and token
labels, jobs and their steps, approvals, idempotency records, cursors, and every conversation with
its messages (the whole chat history). Only the audit log is kept. Memory files in oCIS stay
unless `delete_memory` is true. `204`. `404 not_found` when not enrolled. A failure before the last step leaves the user in
place, so the call can be repeated.

### DELETE /agent-api/v1/token

Deletes the agent's own app tokens and pauses the agent with `credential_revoked`. No body.
`200 {"revoked": <number of deleted tokens>}`. Cooldown: 5 s. `502 upstream_unavailable` if oCIS
still lists a token after the delete (nothing changed locally; retry).

### GET /agent-api/v1/token/revoke-all/preview

All of the caller's app tokens, for the confirmation of the incident revoke. Never a hash or a
value.

```json
{"tokens": [{"label": "ocis-agent-…", "created_at": "…", "expires_at": "…", "ours": true}]}
```

`label` is set by whatever client created the token (untrusted); `ours` marks this instance's
tokens.

### POST /agent-api/v1/token/revoke-all

Body exactly `{"confirm": true}` (anything else is `400` and nothing is sent to oCIS). The incident
revoke: deletes ALL of the caller's app tokens, including those of other clients, and pauses the
agent with `credential_revoked`. `200 {"revoked": n}`. Cooldown: 5 s.

### POST /agent-api/v1/token/renew

Empty body or `{}`. Replaces the agent's app token now (the sidecar does this in the background
anyway). `200 {"renewed": true, "old_cleaned": true|false}`; `old_cleaned` is false when the old
token could not be deleted yet (the sweep deletes it later). `409 credentials_invalid`: the stored
token no longer works, enrol again. Cooldown: 5 s.

## Pause and resume

### POST /agent-api/v1/pause

Empty body or `{}`. The user's own pause: no job of the user is claimed until it is resumed.
A `credential_*` or `token_anomaly` pause already in place is kept (the request is audited as
`kept_pause`). `200` with the status. `404 not_found` when not enrolled.

### POST /agent-api/v1/resume

Empty body, `{}` or `{"reason": "user" | "token_anomaly"}` (default `user`). Clears only that
reason; a pause with another reason stays (no-op). Credential pauses are cleared by enrolling
again, `dormant` by any authenticated request. `200` with the status. Wakes the workers.

## Settings

### GET /agent-api/v1/settings

```json
{
  "proactive_enabled": false,
  "watch": ["/Projects"],
  "sweep_interval": "1h0m0s",
  "quiet_hours": "22:00-07:00",
  "daily_tokens": 200000,
  "daily_tokens_max": 200000,
  "dormancy_days": 30,
  "models": {"chat": null, "proactive": null}
}
```

`watch` holds the user's own paths (untrusted). `daily_tokens_max` (the operator's cap) and
`dormancy_days` are read-only. `404 not_found` when not enrolled.

### PUT /agent-api/v1/settings

A partial update: the fields present replace the stored ones, at least one must be present.

| Field | Rule |
| --- | --- |
| `proactive_enabled` | `true` or `false` |
| `watch` | array of at most 20 absolute paths of at most 1024 bytes, no `.`/`..` segments, no control or bidi characters, not inside `/.ocis-agent`; duplicates are dropped |
| `sweep_interval` | Go duration from `5m` to `168h`, whole seconds |
| `quiet_hours` | `""` or `HH:MM-HH:MM` in UTC (24 h, two different times; the start is quiet, the end is not; may wrap midnight) |
| `daily_tokens` | integer from 1000 to the operator's cap, or `null` to follow the operator's cap |
| `models` | `{"chat": id or null, "proactive": id or null}`; an id must be in the catalog, `null` clears the preference |

Anything else (unknown fields such as `auto_approve_write`, wrong types, out of range) is
`400 invalid_request`. A change is audited as `policy_changed` with the field names only.
`200` with the settings.

## Jobs

### GET /agent-api/v1/jobs

Query: `state` (`queued`, `running`, `waiting_approval`, `succeeded`, `failed`, `cancelled`),
`limit` (1-200), `cursor` (a job id). Newest first.

```json
{"jobs": [{
  "id": "…", "trigger_kind": "chat", "trigger_ref": "<conversation id>", "goal": "…",
  "state": "succeeded", "attempt": 0, "runs": 1,
  "created_at": "…", "updated_at": "…", "ended_at": "…",
  "error": "", "steps_count": 3, "tokens_in": 1500, "tokens_out": 200,
  "partial": "", "partial_state": "", "skill": "", "skill_explicit": null
}], "next_cursor": null}
```

- `trigger_kind` is `chat` for chat jobs, `schedule` for a scheduled review, `file_event` for a
  change in a watch folder, `manual` for a review on request and `undo` for an undo of an earlier
  job; `trigger_ref` is the conversation id of a chat job, the undone job's id of an undo job and
  empty for every other job.
- `goal` (untrusted, capped) is the user's text of a chat job or a server-made instruction.
- `attempt` counts crashed runs, `runs` every claim.
- `ended_at` is when the job reached a terminal state (null while live).
- `error` is a fixed reason text of the runner, safe to show.
- `tokens_in` / `tokens_out` are the sums over the job's steps.
- `skill` is the name of the skill the job runs with now (see [Skills](#skills)), `""` without
  one; the agent may have switched it during the job.
- `skill_explicit` is the user's own choice in the job's message: the skill named with `/name`,
  `""` for a lone `/` (no skill), `null` when the message chose nothing (a plain message, whether
  it inherited a skill or not, and every job that is not a chat job). It never changes.
- `partial` (untrusted, capped at 64 KiB) is the answer the model of a running job is writing, and
  `partial_state` what it is doing: `thinking` (no visible text yet), `writing` or `""`. Both are
  empty unless `state` is `running`. The text is unfinished and never the final answer (that is
  `answer` or the chat's `assistant` message); it is cleared when the job leaves `running`. Writing
  it moves the `messages` change of a chat job (no change for other jobs: refetch a running job
  yourself or wait for the full refresh), at most about twice a second, so the events stream
  delivers it at the poll's 2 s granularity.

### GET /agent-api/v1/jobs/{id}

The job (fields as above) plus its timeline and final answer:

```json
{
  "id": "…", "state": "succeeded", "…": "…",
  "steps": [{"n": 2, "kind": "tool", "tool": "files.list", "call_id": "c1", "status": "done",
             "tokens_in": 0, "tokens_out": 0, "summary": "…", "approval_id": "", "created_at": "…"}],
  "answer": "…",
  "undo": {"effects": 2, "can_undo": true, "reason": "", "job": null}
}
```

`kind` is `llm` (a model turn, with its token usage; `status` is `ok`, `cut_off` for an answer cut
off by the length limit, or `failed` for a call that failed but still reported usage, which is
charged like any other) or `tool` (a tool call, with `status` such as
`done`, `failed`, `unknown`, `rejected` or `denied`). `summary` (untrusted, capped) is tool-made text; `answer` (untrusted, capped) is the model's final
answer, empty while there is none.

`undo` is the job's undo state, computed from the database: `effects` counts the changes of its
approvals whose call executed or has an unknown outcome (the done and unknown item records of a
call with records, else 1 per call; an undo's own call never counts), `can_undo` says whether
`POST /jobs/{id}/undo` would be accepted now (the cooldown aside), `reason` is a fixed code when it
would not (`undo_job`: the job is an undo itself; `not_ended`; `no_changes`; `undo_in_progress`;
`made_before_undo`: its changes were made before undo existed and have no records;
`nothing_to_undo`: every change was undone already or cannot be undone; `""` otherwise; treat
unknown codes like `nothing_to_undo`) and `job` is the newest undo job of this job
(`{"id", "state"}`, null without one).

### POST /agent-api/v1/jobs/{id}/cancel

Empty body or `{}`. Cancels a job that has not ended and audits `job_cancelled`. `200` with the job.
`409 conflict` if it has already ended. Its open approvals are settled to `expired` by the
scheduler; a running worker stops at its next write.

### POST /agent-api/v1/jobs/{id}/undo

Empty body or `{}`. Queues an undo of the user's own ended job: a job with `trigger_kind` `undo`,
`trigger_ref` the job's id and the fixed goal "Undo the file changes of an earlier task", audited
as `job_undo_requested` (detail `job=<id>`). `202` with the new job; the queue is woken. The checks
run in the inserting transaction: `404 not_found` for an unknown or another user's job, `409
not_enrolled`, `409 job_not_ended`, `409 not_undoable` (the job is an undo itself), `409
undo_in_progress` (an undo of the job is queued, running or waiting for approval) and `409
nothing_to_undo` (no change is left that an undo could reverse). It shares the 5 s cooldown of the
oCIS-bound actions and counts against no chat or proactive cap. It is accepted while the agent is
paused or stopped (the job then waits).

The undo job never calls the model and spends no tokens. At its first run it plans the undo from
the item records of the job's changes (and of the job's earlier undo jobs) and the current files,
newest change first, and asks for one `files.undo` approval (see [Undo proposals](#undo-proposals));
nothing changes until it is approved. Once the approval is settled the job ends: `succeeded` with
"Undo finished: N of M changes were undone." once anything was undone; `cancelled` when the undo was
rejected or not approved in time (nothing changed); `failed` when it failed, its outcome is unknown or
none of its items could be done (each with a fixed `error`, also the `answer`). With nothing left to
undo it fails with "Nothing could be undone: …", when the changes could not be checked at all (an
outage) with "The changes of the task could not be checked; try the undo again later.", and for a
job that cannot be undone with "This task cannot be undone.". A rejected, partly approved, failed or
cancelled undo blocks nothing: request it again and the plan is computed afresh, listing the
changes already reversed as "already undone".

## Approvals

Every action other than a read or a memory write needs the user's approval. An approval shows
exactly what will execute; a decision is bound to the arguments hash the user saw.

Approval object:

```json
{
  "id": "…", "job_id": "…", "call_id": "c3", "tool": "files.write", "risk": "write",
  "args": {"path": "/Notes/todo.md", "content": "…"},
  "args_hash": "sha256:…", "target_etag": "",
  "rationale": "…", "preview": {"…": "…"},
  "state": "pending",
  "requested_at": "…", "expires_at": "…",
  "decided_by": "", "decided_at": null, "executed_at": null,
  "outcome": null,
  "job_ended": false,
  "needs_verification": false,
  "acknowledged_at": null, "acknowledged_by": "",
  "approved_args": null, "approved_args_hash": ""
}
```

- `risk`: `read`, `write`, `destructive` or `outward`.
- `args` and `preview` (untrusted, uncapped) are the stored JSON of the proposal: exactly what
  executes, except after a partial approval, when `approved_args` executes; `rationale` (untrusted, capped) is the model's unverified explanation.
- `target_etag`: the ETag of an existing target the action was prepared against; for
  `files.reorganize` a JSON object (as a string) of item id to the ETag of that item's source.
- `state`: `pending`, `approved`, `rejected`, `expired`, `executing`, `executed`, `failed` or
  `unknown`.
- `decided_by`: the Graph user id of the deciding user.
- `outcome` (null while undecided or not yet run): `{"state", "summary", "reason", "diff"}` with
  `state` `done`, `failed`, `unknown`, `expired` or `rejected`; `summary` and `diff` are untrusted
  tool output (capped), `reason` is the executor's or a fixed text. A call with items
  (`files.reorganize`) also has `items`, one record per item that was approved (skipped and not
  run items included; see below), also when `state` is `unknown`.
- `outcome.stopped` (only when true, only with `state` `done`): the call was stopped between its
  items (see Reorganize proposals); its `items` say which ran.
- `approved_args`, `approved_args_hash`: set by a partial approval (decision with `items`): the
  subset of `args` that executes (untrusted, exactly what runs) and its hash; `null` and `""`
  otherwise. `args` and `args_hash` stay the whole proposal, and so does `risk`: the audit events
  of the decision, the execution and a crash settlement all record the proposal's risk, even when
  the approved items alone would be lower.
- `job_ended`: a pending approval whose job has already ended; it cannot be decided any more and
  is settled to `expired` soon.
- `needs_verification`: the outcome is uncertain (for example a crash during the call) and the
  user has not acknowledged it: check the target in oCIS, then acknowledge.

### Reorganize proposals

`files.reorganize` proposes a whole folder reorganization as one approval (one action against the
per-job limit). Its `args` are `{"base": "/Downloads", "items": [{"id": "1", "op": "mkdir", "path":
"…"}, {"id": "2", "op": "move", "from": "…", "to": "…"}, {"id": "3", "op": "trash", "path": "…"}]}`:
1 to 500 items with unique ids (1-16 letters, digits, `-`, `_`) that run in order, every path
strictly inside `base`, no path used twice, no item inside a source of another item, and a target
below a new folder only directly in a folder created by an earlier `mkdir`. Its `risk` is the
highest of the items (`destructive` with a `trash` item, else `write`). Moves never overwrite;
a trash item goes to the oCIS trash. The arguments may be at most 512 KiB, and a proposal whose
preview would exceed 2 MiB, or whose check needs more than 1600 requests to oCIS or 2 minutes, is
refused with a fixed text (propose fewer items or shorter paths).

Its `preview` holds everything a client needs to draw the proposal without calling oCIS:

```json
{
  "action": "reorganize", "base": "/Downloads", "paths": ["…"], "detail": "…",
  "counts": {"mkdir": 1, "move": 1, "trash": 1},
  "items": [
    {"id": "1", "op": "mkdir", "path": "/Downloads/Invoices", "kind": "folder"},
    {"id": "2", "op": "move", "from": "/Downloads/inv.pdf", "to": "/Downloads/Invoices/inv.pdf",
     "kind": "file", "size": 1234, "etag": "\"…\""},
    {"id": "3", "op": "trash", "path": "/Downloads/setup.exe", "kind": "file", "size": 99, "etag": "\"…\""}
  ],
  "before": [
    {"path": "/Downloads", "kind": "folder"},
    {"path": "/Downloads/inv.pdf", "kind": "file", "item": "2", "op": "move"},
    {"path": "/Downloads/setup.exe", "kind": "file", "item": "3", "op": "trash"}
  ],
  "after": [
    {"path": "/Downloads", "kind": "folder"},
    {"path": "/Downloads/Invoices", "kind": "folder", "item": "1", "op": "mkdir"},
    {"path": "/Downloads/Invoices/inv.pdf", "kind": "file", "item": "2", "op": "move"}
  ]
}
```

- `items` is the flat list in order, with what the server found when it prepared the proposal
  (`kind` `file` or `folder`, `size` of a file, `etag` of a source).
- `before` and `after` are the affected part of `base` as it is and as it would be with every
  item: nodes sorted by `path`, `base` first, and the parent of every node listed too, so the
  trees are built by path. `item` and `op` mark the node an item changes (in `before` the source
  of a `move` or `trash`; in `after` a `mkdir` folder or a `move` destination); nodes without
  them are unchanged folders on the way. `paths` lists every path of every item, in order.
- Everything in the preview is untrusted text (names chosen by the model or read from oCIS).

**Partial approval.** A decision may carry `"items": ["1", "2"]` to approve only those items.
The server builds the subset from the stored arguments, keeps the items in their original order,
and stores the subset, its hash and its idempotency key beside the proposal (`approved_args`,
`approved_args_hash`); `args_hash` in the request still binds the decision to the proposal the
user saw, and only the stored subset executes. A selection that keeps an item whose target lies
in a new folder whose `mkdir` it leaves out is refused (`409 inconsistent_selection`, nothing is
decided); select the folder too or leave its items out. Selecting every item is a plain approval;
`"items": []` rejects the proposal and `"items": null` is a decision of the whole proposal. A
decision with `items` on an approval that is no longer pending or has expired gets the errors of
a plain decision (`409 already_decided`, `410 expired`) before the selection is checked. The
`approval_decided` audit event records `approved_items=<n> unticked_items=<m>` (and
`approved_hash=` for a subset). The result the model gets says how many items the user approved
and lists the ids of those left out ("the user approved 2 of 3 items; item 3 was left out and not
run"); for an outcome that is not done the note is also part of `reason`.

**Execution and item records.** The items run in order. An item whose source changed after the
approval (another ETag) is skipped, never forced; the items in a new folder that was not created
by the call are skipped; a request without a definite answer, or the end of the job, stops the
batch (that item is `unknown`, the rest are skipped as not run). A big batch may run for minutes;
before every item (at most every 2 seconds) it checks the kill switch, the pause, proactive work
for a proactive job and that the job still runs. A pause suspends it: the approval stays
`executing` and the batch continues where it stopped once the agent runs again (items already
settled are not run again); a call paused for more than 7 days is not resumed but settled as
stopped. Anything else stops it there. A stopped call's outcome is `done` with `"stopped": true`,
the records (the items not run are `skipped`, "not run: the job was stopped before this item") and
the reason "the job was stopped before every item ran; the items not run were not started"; show
it as stopped after its done items, not as a plain success. A move whose request answers 404 on the first attempt is
`skipped` ("the source no longer exists") when its source is gone, else `failed`; an item whose
source could not be checked (also a check after oCIS refused the change) is `skipped` ("not run: its
source could not be checked") and pauses the batch: nothing of that item was sent, so the approval stays `executing` and the batch continues
where it stopped shortly after: the wait starts at 30 seconds and doubles with the number of times the
job has run, up to 10 minutes. The outcome's `items`
holds one record per approved item, in order, skipped and not run items included:

```json
{"id": "2", "op": "move", "from": "…", "to": "…", "etag_before": "\"…\"", "etag_after": "\"…\"",
 "status": "done"}
```

`path` (mkdir, trash) or `from`/`to` (move), `etag_before` (the approved source ETag),
`etag_after` (the folder created or the moved item, read after the change; oCIS keeps a moved
item's ETag), `file_id` and `trash_key` of a trash item (its oCIS file id and the key of its
trash entry, read before the DELETE), `status`
`done`, `skipped`, `failed` or `unknown`, a fixed `reason`, and `observed` (below). Empty fields
are left out.

A record claims only what the call did. On the first attempt, a state found already in place is
not the call's work: a trash item whose source is already gone, a move whose item is already at
its destination and a folder that already exists are `skipped` (and the items for an existing
folder are skipped too). Only when the call runs again after an interruption (the earlier attempt
may have done the work), or when it is checked after a crash, is a state that matches the call
taken as `done` with `"observed": true`: found, not performed by that attempt (a trash item gone,
a moved item at its destination with the approved ETag, a new folder that holds nothing but the
call's own items, also when it is empty; a folder with anything else in it is not the call's).
The records of the call's own work are kept when a later check replaces them; one the later check
did not find done gets the reason "this call did it, but a later check did not find it so; please
verify it" when a later check found it undone, including a check that found it not yet run (not
when the item was merely not run again or not looked at), and the whole action is then `unknown` (with the records, listed by
`needs_verification=true` and acknowledgeable). A check after a crash makes at most 1600 requests in 75
seconds; items it could not check are `unknown` ("it could not be checked in time"), and so is an item whose
path it may not read. When the call runs again or is checked after a crash, a source path that holds a
different item may be a new item created after the call's request landed: a move whose destination holds
the approved item is `done` (`observed`), one whose destination holds something else is `unknown` ("a
different item is at the source, and the destination does not hold the approved item; please verify it"),
and a trash item is `unknown` ("a different item is at its path; an earlier attempt may have trashed it
before; please verify it"), since a trash cannot be verified by path. A folder that cannot be listed, or whose path changed while it was checked
("the path changed while it was checked"), leaves its item `unknown`. An undo must not reverse an observed record without checking it. An outcome nobody can
tell (for example a new folder that also holds other items) makes the item, and the call,
`unknown`. A retry that is stopped before items an earlier attempt may have done leaves those items
`unknown` ("not run by the retry, but an earlier attempt may have done it; please verify it") and the action
`unknown`. After a crash that left every item unrun the action is `failed` ("not run", its items not run are `skipped`, "not run: the job ended before this item"); once any
item ran it is `unknown` with the records.

### Undo proposals

`files.undo` is an internal tool: only an undo job (trigger kind `undo`) may call it, the model
never sees it, and the gate refuses it in every other job (and every other tool in an undo job).
It always needs an approval. Its `args` are computed by the server:

```json
{"job": "<undone job id>", "items": [
  {"id": "u1", "ref": "<approval id>/<record id>", "op": "restore", "path": "/D/b.txt", "key": "…"},
  {"id": "u2", "ref": "…", "op": "move", "from": "/D/New/a.txt", "to": "/D/a.txt", "etag": "\"…\""},
  {"id": "u3", "ref": "…", "op": "trash", "path": "/D/New", "etag": "\"…\"", "if_empty": true},
  {"id": "u4", "ref": "…", "also": ["…"], "op": "restore_version", "path": "/D/c.md", "file_id": "…", "version": "…", "etag": "\"…\""}
]}
```

The inverse of each change: a file written new, a folder created and a copy's destination go to
the trash if unchanged (`etag`; a created folder only while it is empty, checked by listing it when
the item runs, else `skipped`, "kept: the folder is not empty"); a move is moved back if the item
is unchanged and its old path is free; an overwrite is reversed by restoring the version it
superseded while the file still has the agent's ETag; a delete or a reorganize trash item is
restored from the trash to its old path if that path is free. Moves out of a folder run before the
folder's trash item. For a change whose outcome is uncertain only the safe inverses are planned
(move back, restore from the trash). A change still executing (its outcome being checked) is listed
as uncertain.

The changes of one item in a job are undone together, by the net inverse bound to the item's
current state (the job's calls in call order; a later change of the same item would otherwise make
the inverse of an earlier one look changed): written and then overwritten goes to the trash once;
overwritten twice gets the version from before the first overwrite back; moved a to b to c is moved
from c to a; overwritten, moved and deleted is restored from the trash straight to its old path and
then gets its earlier version back (a trash restore keeps the ETag); written and deleted again by
the task needs nothing ("the task removed it again itself"). A folder moved back goes first when
the job changed things below it after moving it, and those items then run at their paths in the
old place; such a folder is checked by identity, since the job's own changes moved its ETag. `ref`
names the newest change an item reverses and `also` (1 to 500 refs, only when there are more) the
others; every ref appears once in a plan. At most 500 items and three quarters of the 512 KiB
argument limit; the changes that do not fit are listed as "not in this undo (too many changes)".
An item whose target lies in a folder an earlier item restores runs only after it. A delete whose
trash key was not recorded (found gone by a reconcile) is matched by its original path and the
newest entry deleted after the approval was decided.

The preview is the reorganize preview (`items`, `before`, `after`, `paths`) with `"action":
"undo"`, `job`, `counts` `{"trash", "move", "restore", "restore_version"}`, `trees_omitted` (true
when the trees would make the preview too large: `before` and `after` are then empty and only the
list is shown, so a plan always gets a preview) and the changes the plan leaves out:

```json
"cannot_undo": [{"id": "<approval id>", "op": "write_new", "path": "/D/x.md", "reason": "it was changed since"}],
"cannot_undo_total": 1
```

`reason` is one of the fixed texts "made before undo existed", "the outcome of the change is
uncertain", "it was changed since", "it no longer exists", "something else is at its old path",
"it is no longer in the trash", "the earlier version was not found", "already undone", "it could
not be checked", "not in this undo (too many changes); undo the task again for it", "this kind
of change cannot be undone", "the task removed it again itself" and "the folder's contents changed
since" (a copied or moved folder whose ETag moved). The list is capped at 1000 entries and at what
fits in the 2 MiB preview (`cannot_undo_total` counts all; an entry with `op` `more` and no path
stands for approvals beyond the 5000 that are read).
Paths are untrusted. Partial approval (`items` in the decision), execution, item records,
reconciliation and the stopped state work as for `files.reorganize`; the records of a `files.undo`
call carry `ref` and `also`, and `op` `restore` (`path`, `trash_key`) and `restore_version` (`path`,
`file_id`, `version`).

### GET /agent-api/v1/approvals

Query: `state` (default `pending`; `all` or one of the states above), `job_id`,
`needs_verification=true` (the only value; it keeps only approvals that need verification and
makes `state` default to `all`; one request examines at most 2000 candidates), `limit` (1-100),
`cursor` (an approval id). Newest first.
`{"approvals": [ … ], "next_cursor": null}`. `?state=pending` also lists pending approvals of ended
jobs (`job_ended: true`); `pending_approvals` in the status counts only those of live jobs.

### GET /agent-api/v1/approvals/{id}

One approval object.

### POST /agent-api/v1/approvals/{id}/decision

Body `{"decision": "approve" | "reject", "args_hash": "<the args_hash shown>", "items": ["…"]}`;
`items` (optional, at most 500 ids, only with `approve` and only for `files.reorganize` and `files.undo`) approves
those items of the proposal (see Reorganize proposals). `200` with the updated approval; the job
resumes once none of its approvals is pending, and the workers are woken.
Errors: `409 stale_arguments` (the hash is not the stored one: reload and show the approval again),
`409 already_decided`, `410 expired`, `409 job_ended`, `404 not_found`, `409 inconsistent_selection`,
`409 tampered` (an `items` decision on a proposal whose stored arguments fail verification; nothing is
decided and a `tampered` audit event is written), `400 invalid_request` (also `items` for another tool, with `reject`, or naming an unknown or
duplicate id).

### POST /agent-api/v1/approvals/bulk-decision

Body `{"decision": "approve" | "reject", "items": [{"id": "…", "args_hash": "…", "items": ["…"]}]}`
(the inner `items` optional, as for a single decision): 1 to 100
distinct pending approvals of ONE job, decided together (all or nothing). `200 {"approvals": [ … ]}`.
The body limits of every request apply (64 KiB and 2048 JSON values), so a bulk decision with
large selections may be refused (`413 too_large` or `400 invalid_request`): decide those one at a
time with the single decision route.
Items of different jobs or duplicate ids are `400 invalid_request`; the other errors are those of
a single decision (any stale hash is reported first).

### POST /agent-api/v1/approvals/{id}/acknowledge

Empty body or `{}`. The user has checked the uncertain outcome of the action; `needs_verification`
becomes false (the state stays, audited as `approval_acknowledged`). `200` with the approval, also
when it was acknowledged before. `409 not_acknowledgeable` when the outcome is not uncertain.

## Memory

The agent's memory files live in the user's personal space under `/.ocis-agent/memory/`:
`profile.md`, `projects.md` and `notes/<slug>.md` (`slug`: lower-case letters, digits and `-`,
1-64 characters, starting with a letter or digit). Any other name is `400 invalid_request`. These
routes use the caller's own bearer (never the agent's app token), work without enrolment, and
answer `503 unavailable` when the sidecar has no memory service. Content is untrusted. Editing
here never unlocks the model's right to replace a file: the model must read it again itself.

### GET /agent-api/v1/memory

`{"files": [{"name": "profile.md", "size": 120, "etag": "\"…\"", "modified": "…"}]}`, sorted by name;
empty when the folder does not exist.

### GET /agent-api/v1/memory/{name}

`profile.md`, `projects.md` (or an escaped `notes%2F<slug>.md`). Body
`{"name", "content", "etag", "truncated", "editable"}`, also the `ETag` header. A file larger than
64 KiB is returned cut with `truncated: true` and `editable: false` (saving it would destroy the
rest); a file larger than 2 MiB is `422 file_too_large`, a file that is not UTF-8 text
`422 not_text`, a missing one `404 not_found`. A file oCIS is still processing after an upload is
`503 unavailable` with `Retry-After`.

### GET /agent-api/v1/memory/notes/{slug}

The same for `notes/<slug>`, where `{slug}` is the file name `<slug>.md`.

### PUT /agent-api/v1/memory/{name}

Body `{"content": "…"}` (at most 64 KiB, else `413 too_large`) and the header
`If-Match: <etag as loaded>` (exactly one ETag, no `*` and no list). `200 {"name", "etag", "diff"}`
(`diff` untrusted, capped at 16 KiB). Errors: `428 precondition_required` without `If-Match`,
`400 invalid_request` for an `If-Match` that is `*`, a list, repeated or longer than 256 bytes,
`400 invalid_request` for content that is not text (control characters other than tab, newline
and carriage return), `412 precondition_failed` when the file changed since it was loaded,
`404 not_found` when it does not exist, `422 file_too_large` when the existing file is larger
than 2 MiB. The edit is audited as `memory_edited` with the name and the first 1500 bytes of the
diff; a write whose outcome is uncertain is not audited.

### PUT /agent-api/v1/memory/notes/{slug}

The same for `notes/<slug>`.

### POST /agent-api/v1/memory

Body `{"name": "notes/ideas.md", "content": "…"}`. Creates the file: `201 {"name", "etag", "diff"}`,
`409 already_exists` when it exists. Audited as `memory_edited`.

## Conversations and chat

A message the user sends becomes a chat job; the answer arrives as an `assistant` message (or a
`system` message with a fixed reason when the job fails). Chat jobs need a process with the worker
role; in an api-only deployment they stay queued.

Conversation object:

```json
{"id": "…", "title": "…", "created_at": "…", "updated_at": "…",
 "context": [{"path": "/Downloads", "file_id": "…", "type": "folder", "name": "Downloads",
              "size": null, "modified": "…"},
             {"path": "/Downloads/a.pdf", "file_id": "…", "type": "file", "name": "a.pdf",
              "size": 1234, "modified": "…"}],
 "skill_choice": "tidy", "skill_bound": true}
```

`skill_choice` is the [skill](#skills) a plain follow-up message would run with now: the skill of
the user's newest `/name` in the conversation if it still exists and fits the selection, `""`
when the newest choice was a lone `/`, `null` without a choice or when the chosen skill is gone
or no longer fits. `skill_bound` is `true` once the user made any explicit choice (`/name` or a
lone `/`) in the conversation: its new jobs are then never offered a switch by the agent, also
when `skill_choice` is `null` because the chosen skill is gone. A switch by the agent changes
neither.

`title`, and `path` and `name` of the context items, are untrusted. `context` is the selection
the conversation was started about, in the order given, as oCIS reported it at creation (`type`
`file` or `folder`, `file_id` the oCIS file id, `size` a file's size in bytes and `null` for a
folder (oCIS reports no folder size), `modified` the modification time or `null`); it is `[]` for a conversation without one and never changes. An item may have moved or
changed since: nothing follows it, and the agent's tools report a moved item as missing. A chat
job of the conversation shows the selection to the model as untrusted data in its system message
(never in the goal).

Message object:

```json
{"id": "…", "role": "user", "content": "…", "job_id": "…", "created_at": "…",
 "job": {"id": "…", "state": "succeeded", "error": "", "partial": "", "partial_state": "", "skill": "",
         "skill_explicit": null, "effects": 0}}
```

`role` is `user`, `assistant` or `system`; `content` is untrusted (capped at 64 KiB). `job` is the
current state of the job answering a user message (null for other roles): a job can end without
any answer (cancelled, or failed by the reaper), so show its state and error instead of waiting.
While the job is `running`, `partial` and `partial_state` are its unfinished answer as in the job
object (untrusted, empty in every other state); refetch on a `messages` change. `skill` and
`skill_explicit` are as in the job object: the job's current skill and the user's choice in
this message. The newest non-null `skill_explicit` of a conversation is the user's newest choice;
what a plain follow-up inherits from it is the conversation's `skill_choice`.

### POST /agent-api/v1/conversations

Empty body, `{}` or `{"title": "…", "context": [{"path": "/Downloads"}, …]}`, both fields
optional (`title` at most 100 characters, no control characters). `201` with the conversation.
`409 not_enrolled`, `409 limit_reached` at 200 conversations. Body limit 256 KiB: 20 paths of
4 KiB fit even with every character escaped as JSON requires (`\"`, `\\`); a body that escapes
more (for example `\u0041` for `A`) can exceed it and get `413 too_large`.

`context` (absent or `null`: none) starts the conversation about 1 to 20 files or folders of the
caller's personal drive. Each `path` is absolute and clean (no trailing slash, no `.`, `..` or empty
segments, no control, line-separator or bidi characters, at most 4096 bytes). The sidecar stats
every item with the caller's bearer, in order, and stores path, file id, type, name, size and
modification time. `400 bad_context` with `"index"` (0-based, in the `error` object) names the
refused item: the drive root, a path under the agent's own folder `/.ocis-agent` (any case), a
path that is not clean, an item that does not exist, or an item listed twice. `400 bad_context`
without an index: an empty list or more than 20 items. An item object with another key than
`path`, or a `path` that is missing or not a string, is `400 invalid_request`. An item oCIS
describes without a file id is `502 upstream_unavailable`; other oCIS failures map as usual. The
title and the selection are checked before oCIS is asked; then come a 1 s cooldown per user for
creates with a selection (`429 rate_limited` with `Retry-After`; a refused selection uses it up
too, a create without one does not), the enrolment (`409 not_enrolled`) and the stats. The
conversation is stored only after every item was stat-ed, so a create that fails or runs out of
its 30 s deadline while oCIS answers stores nothing; retry it. A selection cannot be changed:
start a new conversation.

```json
{"error": {"code": "bad_context", "message": "…", "request_id": "…", "index": 1}}
```

### GET /agent-api/v1/conversations

Query `limit` (1-100), `cursor` (a conversation id), `file_id` (an oCIS file id: 1 to 512 printable
ASCII characters without spaces). Most recently updated first (a conversation that gets a message
moves to the top: reload from the top on a change). With `file_id` only the caller's
conversations whose `context` holds that item are listed (a file id of another user's item lists
nothing), and a `cursor` must be one of them (else `400 invalid_request`).
`{"conversations": [ … ], "next_cursor": null}`.

### GET /agent-api/v1/conversations/{id}

One conversation.

### PUT /agent-api/v1/conversations/{id}

Body `{"title": "…"}` (required; `""` clears it). `200` with the conversation.

### DELETE /agent-api/v1/conversations/{id}

Deletes the conversation and its messages, cancels its chat jobs that have not ended and audits
`conversation_deleted`, in one transaction. `204`. The jobs stay visible in `GET /jobs`.

### GET /agent-api/v1/conversations/{id}/messages

Query `limit` (1-100), `cursor` (a message id of this conversation). Newest first.
`{"messages": [ … ], "next_cursor": null}`.

### POST /agent-api/v1/conversations/{id}/messages

Body `{"content": "…"}`: 1 to 8192 bytes of UTF-8 without control characters other than tab,
newline and carriage return.

A text that starts with `/name` followed by whitespace, one of `,` `.` `:` `;` `!` `?` or the end
of the text, where `name` is the name of a [skill](#skills) (`GET /skills`), runs the job with
that skill (`/tidy, the reports folder` chooses tidy). A text that starts
with `/` followed by whitespace or the end runs without a skill. Any other text, also an unknown
`/name` (`/tmp is full, why?`), `/etc/passwd …`, `/Tidy` or a leading space, is a plain message:
it inherits the user's newest explicit choice in the conversation (the conversation's
`skill_choice`): the skill of the newest message that started with `/name` (by its current
definition, if the skill still exists and fits the selection), or no skill if that message was a
lone `/`. A skill the agent switched to never counts, and the tools of an
earlier job are never reused. The
content and the job's goal stay exactly the text as sent (`/tidy keep pdfs together` verbatim).

Checked in one transaction, in this order:

1. enrolled, else `409 not_enrolled`;
2. the conversation is the caller's, else `404 not_found`;
3. a named skill fits the conversation's selection (`accepts` and item bounds), else
   `400 skill_not_applicable` (the cooldown below is used up like for every refused send);
4. fewer than 5 live chat jobs, else `429 too_many_pending` (`Retry-After: 5`);
5. fewer than 1000 chat jobs today (UTC), else `429 limit_reached` (`Retry-After` until UTC midnight);
6. today's token budget not used up, else `429 budget_exhausted` (`Retry-After` until UTC midnight).

Then the job and the message are stored, an untitled conversation is named after the first 60
characters, `chat_message` is audited (its detail names the job and, if any, its skill:
`job=<id> skill=<name>`), a `/name` is also audited as `skill_used` with outcome `explicit`, and
the workers are woken.

```json
{"message": { … },
 "job": {"id": "…", "state": "queued", "skill": "tidy", "skill_explicit": "tidy"},
 "agent": {"paused": false, "pause_reason": "", "kill_switch": false}}
```

`202`. The message is accepted while the agent is paused or the kill switch is on; `agent` tells
why nothing runs yet. Cooldown: 1 s per user (`429 rate_limited`).

## Skills

Skills are premade playbooks of the sidecar: instructions for the agent plus the tools it may use.
The user names one with `/name` at the start of a chat message, or, in a conversation where the
user never chose one, the agent switches to one that fits the user's request. The user's choice
binds: once a conversation has a `/name` or a lone `/`, its jobs (the one of that message and every
plain follow-up) are not offered a switch, and a switch the agent tries anyway is refused, so
file content can never replace the playbook the user picked. A skill only ever narrows the tools
of a job: the job may call only the skill's tools, every action still needs the usual approval,
and a second skill in the same job intersects the tool set, so it never grows; the agent is told
which tools it has after a switch. The server enforces this from the database; nothing a file or
the model says changes it. A skill the agent switched to is never carried over to the next
message; only the user's own `/name` or lone `/` is. Proactive reviews never use skills. A
`/name` is audited as `skill_used` with outcome `explicit`, a switch by the agent with `model`
(detail `skill=<name>`); a follow-up that inherits a skill gets no `skill_used` event (its
`chat_message` names the skill). A call to a tool outside the job's set is refused and audited as
`policy_denied`; an action approved before the job's tools were narrowed is not run and settles as
`failed`.

### GET /agent-api/v1/skills

No query parameters; enrolment is not needed. Sorted by name; never the instructions.

```json
{"skills": [{"name": "tidy", "title": "Tidy this folder",
             "description": "Proposes a cleaner folder structure as one reviewable change.",
             "accepts": "folder", "min_items": 1, "max_items": 1}]}
```

`accepts` refers to the conversation's `context`: `folder` (exactly one folder), `file` (exactly
one file), `files` (only files, `min_items` to `max_items` of them), `any` (files and folders,
`min_items` to `max_items` items; with `min_items` 0 also a conversation without a selection) or
`none` (only a conversation without a selection). A conversation without a selection therefore
takes only skills with `none` or `any` (and `min_items` 0).

## Proactive reviews

With `proactive_enabled`, the agent reviews the user's recent file changes and open tasks on its
own, every `sweep_interval`, outside the quiet hours (UTC). The first scheduled review comes one
interval after proactive work is switched on. Switching it off cancels every review that is still
queued, running or waiting for approval (each audited as `job_cancelled` with detail
`proactive_disabled`; a running one stops at its next step). A review only reads and proposes: every action
other than a read or a memory write becomes an approval. Its goal is a fixed text, never a file
name or other data. A review is not started while the kill switch is on or the agent is paused
(any reason), while another review (of any kind) is queued, running or waiting for approval,
after `AGENT_PROACTIVE_DAILY_JOBS` (24) reviews of the UTC day, or once 80% of the day's token
budget is used; a running review also stops at 80% (chat jobs may use the whole budget). A
skipped scheduled review is checked again a few minutes later (at the end of the quiet hours, or
at midnight UTC for the daily cap). A skip because of a live review, the daily cap or the budget
is recorded as `proactive_skipped` with the reason when the reason changes, and at most once a day
while it stays the same; pauses (already audited) and quiet hours are not recorded. A started
review is recorded as `proactive_started`.

The agent also checks the `watch` folders for changes (every `AGENT_WATCH_POLL_INTERVAL`, 5 min)
and starts a review (`trigger_kind` `file_event`) once they stayed unchanged for
`AGENT_WATCH_DEBOUNCE` (1 min) after a change, or at the latest 10 minutes after the first change
while they keep changing, under the same conditions as a scheduled one (a change that cannot
start a review stays pending, is checked again at the next poll and is recorded like a skipped
scheduled review). The first
check of a folder only records its state, switching proactive work on starts afresh, and
changing `watch` drops a pending change, so earlier changes never start a review. Changes inside `/.ocis-agent` (the agent's memory) do not
count, and neither do the agent's own approved writes: right before such a write the agent
checks the watch folders that contain its paths and right after it records their new state,
but only if the recorded state is still the one from before the write, so a change the user
made earlier still starts a review (a change landing during the write itself, or in the up to 10 seconds the agent waits afterwards
for oCIS to finish processing an upload and for the folder to settle, is taken for the agent's). If a check fails, the write counts as a change. When the user's oCIS notification stream reports a file event, the next check comes sooner (it never starts a review itself). A folder that is missing or unreadable is skipped. Paused users are not checked: changes
made while paused start one review after the resume.

### POST /agent-api/v1/proactive/run

Empty body or `{}`. Starts a review now (`trigger_kind` `manual`), regardless of quiet hours and
the interval; it counts as the last scheduled one. `202` with the job (fields as in `GET /jobs`)
and the workers are woken. `409` when it cannot start: `not_enrolled`, `proactive_disabled`,
`kill_switch`, `paused` (`credentials_invalid` for a `credential_*` pause: enrol again),
`live_job`, `daily_cap` or `budget`. Cooldown: 5 s, also used up by a
refused run.

## Audit log

The audit log is append-only and hash-chained per user.

Event object: `{"seq", "ts", "job_id", "kind", "tool", "risk", "args_hash", "cred", "outcome",
"detail"}`. `ts` has millisecond precision; `cred` is the credential the action used (`oidc` for
the user's own requests); `detail` is untrusted (capped at 2 KiB in the list). Kinds:
`action_executed`, `agent_dormant`, `agent_paused`, `agent_resumed`, `approval_acknowledged`,
`approval_decided`, `approval_expired`, `approval_requested`, `chat_message`,
`conversation_deleted`, `job_cancelled`, `job_finished`, `job_undo_requested`, `memory_changed`, `memory_edited`,
`policy_changed`, `policy_denied`, `proactive_skipped`, `proactive_started`, `skill_used`, `tampered`,
`token_anomaly`, `token_created`, `token_deleted`, `token_expired`, `token_invalid`,
`token_label_closed`, `token_renewed`, `token_revoked_all`, `tool_call`, `unenrolled`. No event holds a token value, hash or label.

### GET /agent-api/v1/audit

Query: `order` (`asc`, the default, by `seq`; or `desc`, newest first), `cursor`, `limit` (1-200),
and the filters `job_id`, `tool`, `risk` (`read`, `write`, `destructive`, `outward`) and `kind` (one
of the kinds above). `{"events": [ … ], "next_cursor": null}`.

The cursor is the `seq` of the last record the previous page covered; a `desc` cursor is prefixed
with `d` and works only in that order. A cursor must name a record of the caller's own log. With
filters, one request scans at most 5000 records: a page may then be short or empty and still carry
a cursor.

### GET /agent-api/v1/audit/verify

Recomputes the caller's chain. No query parameters; `HEAD` is `405`.

```json
{"ok": true, "limitation": "removal of the newest records cannot be detected", "checked": 42}
```

A broken chain is `200` with `"ok": false`, `"message": "the audit chain is broken"` and
`broken_at` (the `seq` of the first failing event); `checked` counts the events that verified.
Removing the newest records cannot be detected. One per user, two in the process.

### GET /agent-api/v1/audit/export

Query `from` (a `seq`, default 1). The whole chain as `application/x-ndjson`
(`Content-Disposition: attachment`), one complete, uncapped record per line with `prev_hash` and
`hash`, so a reader can recompute the chain. `HEAD` is `405`. A failure after the first byte
aborts the connection (the client sees a broken transfer, never a short file that looks complete).
Deadline 5 minutes, each page must be written within 30 s. One per user, eight in the process.

## Events

### GET /agent-api/v1/events

A server-sent event stream (`text/event-stream`, `X-Accel-Buffering: no`) that tells the client
WHAT to refetch, never what changed. No query parameters; `HEAD` is `405`. Frames:

```
event: ready
data: {"v":1}

event: changed
data: {"kinds":["jobs","messages","activity","settings"]}

: ping

event: bye
data: {"reason":"lifetime"}
```

- `ready` first; refetch everything on every `ready`.
- `changed` lists the kinds whose data changed since the last poll (the database is polled every
  2 s, so it works across processes): `jobs`, `messages`, `activity` (approvals, the audit log and
  the status) and `settings`.
- `: ping` every 25 s keeps proxies from closing the connection.
- `bye` ends the stream: `lifetime` (after a random 55 to 65 minutes; reconnect), `shutdown` (the
  sidecar is stopping) or `unavailable` (three failed polls in a row).

There are no `id:` fields and `Last-Event-ID` is ignored. Some changes move no mark (an older
message deleted, the kill switch) and a change in the same millisecond as the previous one can be
missed, so clients also refresh fully about every 60 s, and poll the REST resources after a `429`
or `503` from this route. The bearer is checked only when the stream opens: an open stream outlives
a revoke or an unenrolment by up to 65 minutes (kinds only, for the same user). Streams are capped
per user and per process (`429 rate_limited`, `Retry-After: 5`); while shutting down new streams
get `503 unavailable`.

## Error codes

| Code | Status | Message |
| --- | --- | --- |
| `invalid_request` | 400 | The request is invalid. |
| `unauthenticated` | 401 | Authentication is required. |
| `origin_rejected` | 403 | Cross-origin requests are not allowed. |
| `not_found` | 404 | Not found. |
| `method_not_allowed` | 405 | Method not allowed. |
| `conflict` | 409 | The request conflicts with the current state. |
| `already_exists` | 409 | That file already exists. |
| `precondition_required` | 428 | The If-Match header with the file's ETag is required. |
| `precondition_failed` | 412 | The file changed since you loaded it; reload it. |
| `file_too_large` | 422 | The file is too large to open. |
| `not_text` | 422 | The file is not UTF-8 text. |
| `job_ended` | 409 | The job has already ended. |
| `job_not_ended` | 409 | The task has not ended yet. |
| `not_undoable` | 409 | An undo cannot be undone. |
| `undo_in_progress` | 409 | An undo of this task is already queued, running or waiting for your approval. |
| `nothing_to_undo` | 409 | Nothing of this task is left to undo. |
| `stale_arguments` | 409 | The action is not the one you were shown; reload it. |
| `already_decided` | 409 | This approval has already been decided. |
| `inconsistent_selection` | 409 | Some selected items go into a new folder that is not selected; select that folder too or leave those items out. |
| `tampered` | 409 | This action no longer matches what was proposed and cannot be decided; it has been recorded in the activity log. |
| `not_acknowledgeable` | 409 | There is no uncertain outcome to acknowledge for this action. |
| `limit_reached` | 409, 429 | A limit has been reached. |
| `not_enrolled` | 409 | You are not enrolled; enrol first. |
| `budget_exhausted` | 429 | Today's token budget is used up; it resets at midnight UTC. |
| `too_many_pending` | 429 | Too many messages are still waiting for an answer; try again later. |
| `skill_not_applicable` | 400 | This skill does not fit the selection of this conversation. |
| `bad_context` | 400 | The selection must be 1 to 20 existing files or folders of your personal drive, not its root or the agent's own folder. |
| `credentials_invalid` | 409 | The agent has no valid credentials for you; enrol again. |
| `proactive_disabled` | 409 | Proactive reviews are turned off in your settings. |
| `kill_switch` | 409 | The operator has stopped the agent. |
| `paused` | 409 | The agent is paused. |
| `live_job` | 409 | A review is already queued, running or waiting for your approval. |
| `daily_cap` | 409 | Today's limit of reviews is reached; it resets at midnight UTC. |
| `budget` | 409 | Most of today's token budget is used; reviews resume at midnight UTC. |
| `expired` | 410 | This has expired. |
| `too_large` | 413 | The request body is too large. |
| `unsupported_media_type` | 415 | The request body must be application/json. |
| `no_login_name` | 422 | Your account has no login name, which the agent needs. |
| `rate_limited` | 429 | Too many requests; try again later. |
| `upstream_rejected` | 502 | ownCloud refused the request. |
| `upstream_unavailable` | 502 | ownCloud could not be reached. |
| `unavailable` | 503 | The service is temporarily unavailable. |
| `internal` | 500 | Internal error. |

`limit_reached` is `409` for a stored limit (200 conversations) and `429`
with `Retry-After` for the daily chat cap. Every `429` carries `Retry-After` in whole seconds.

## Security notes

- Only the user's oCIS bearer authenticates; the sidecar validates it with oCIS on every new token
  and never stores it. Approvals, policy changes, enrolment, revoke and unenrolment always run
  under the user's bearer, never the agent's app token.
- State-changing requests must come from `AGENT_ALLOWED_ORIGIN`; the API sets no CORS headers, so
  serve it on the oCIS origin through the reverse proxy.
- No response carries an app token, a token hash, the master key or an upstream error text.
- Render every untrusted field as plain text.
- Rate limiting by real client must also exist at the reverse proxy: the sidecar sees only the
  proxy's address.
