# Deploying ocis-agent

This guide covers running the ocis-agent sidecar next to an existing ownCloud Infinite Scale
(oCIS) installation: architecture, prerequisites, configuration, operations and security. The REST
API is described in [api.md](api.md).

## Architecture

```
browser ── https ──> reverse proxy (TLS) ──┬── /agent-api/  ──> ocis-agent sidecar :9300
                                           └── everything else ──> oCIS (incl. /agent/ UI routes)
ocis-agent ── https ──> oCIS public APIs (Graph, WebDAV, auth-app, notifications SSE)
ocis-agent ── https ──> model endpoint (OpenAI-compatible chat completions)
ocis-agent ── https ──> OCR endpoint (optional, off by default; scanned PDFs only)
```

- **oCIS** serves oCIS Web and the agent's web extension (`web-app-agent`), which adds the agent's
  screens under `/agent/` in oCIS Web.
- **The sidecar** (`ocis-agent`, one static Go binary) serves the REST API under `/agent-api/`,
  runs the jobs and keeps its state in one SQLite file. It talks to oCIS only through public HTTP
  APIs. To act for a user it holds an oCIS app token per user, created at enrolment with the
  user's own login, sealed with the master key and renewed in the background.
- **The reverse proxy** puts both on one origin, so the extension calls `/agent-api/` on the oCIS
  host and the sidecar's Origin check works.

## Prerequisites

### oCIS

- App tokens must be enabled: run the auth-app service and accept app tokens at the proxy:

  ```
  OCIS_ADD_RUN_SERVICES=auth-app
  PROXY_ENABLE_APP_AUTH=true
  ```

  Keep `AUTH_APP_ENABLE_IMPERSONATION=false`; the sidecar never needs it. Without app auth,
  enrolment fails or the agent's calls get `401` and the agent pauses itself with
  `credential_invalid`.
- The agent calls oCIS with its app token by Basic auth, whose user name is the user's login name
  (Graph `onPremisesSamAccountName`); accounts without one cannot enrol (`no_login_name`).

### The web extension

Build the extension (`make frontend-build`, output in `frontend/dist`) and install it into the oCIS
web assets as the app `agent`, so that `/assets/apps/agent/manifest.json` is served:

- copy or mount `frontend/dist` to `agent/` in the oCIS web apps directory (`WEB_ASSET_APPS_PATH`,
  by default `$OCIS_BASE_DATA_PATH/web/assets/apps`, which is `/var/lib/ocis/web/assets/apps` in
  the oCIS container; the dev stack mounts it read-only at `/var/lib/ocis/web/assets/apps/agent`);
- restart oCIS if the app does not show up.

### Reverse proxy

Route `/agent-api/` to the sidecar and everything else to oCIS. Requirements:

- **Never route `/agent/`** (without `-api`) to the sidecar: those are the extension's UI routes
  and must reach oCIS Web. Match the `/agent-api/` prefix exactly.
- Response buffering off and a long read timeout for `/agent-api/v1/events` (a server-sent event
  stream lasting up to about 65 minutes, with a ping every 25 s). The sidecar sends
  `X-Accel-Buffering: no` on the stream, but set it in the proxy too.
- Pass the `Host`, `Origin` and `Authorization` headers unchanged. The sidecar does not trust
  `X-Forwarded-For`: rate limit per real client at the proxy.
- Terminate TLS at the proxy; keep the sidecar's port on loopback or a private network.

nginx:

```nginx
location /agent-api/ {
    proxy_pass http://127.0.0.1:9300;
    proxy_http_version 1.1;
    proxy_buffering off;
    proxy_read_timeout 1h;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Proto https;
}

location / {
    proxy_pass http://ocis:9200;   # your oCIS upstream
    # ...
}
```

Traefik (labels on the sidecar container; the oCIS router keeps `PathPrefix(`/`)`, which has a
lower priority than the longer rule):

```yaml
labels:
  - traefik.http.routers.ocis-agent.rule=Host(`ocis.example.com`) && PathPrefix(`/agent-api/`)
  - traefik.http.routers.ocis-agent.entrypoints=websecure
  - traefik.http.routers.ocis-agent.tls=true
  - traefik.http.services.ocis-agent.loadbalancer.server.port=9300
  # Traefik streams responses without buffering by default; give the entrypoint a long
  # read/idle timeout (entryPoints.websecure.transport.respondingTimeouts) for the event stream
```

### A model endpoint

The worker role needs an OpenAI-compatible chat-completions endpoint with tool calling (see
[Model setup](#model-setup)). An api-only process does not.

## Running the sidecar

### Container image

```
docker build -t ocis-agent:dev .
```

The image is a small Alpine base (busybox `wget` serves the health check) with the static binary;
it holds no configuration or secrets and runs as uid/gid 10001 with its database in the `/data`
volume, so the root filesystem can be read-only. Port 9300 serves `/agent-api/`, port 9301 only the
probes (`/healthz`, `/readyz`; never publish it). `deploy/docker-compose.example.yml` is a complete
example next to an existing oCIS: env_file for the master key, a docker secret for the model key,
`read_only`, `cap_drop: ALL`, `no-new-privileges`, health checks and the stop grace period.

- **File ownership on Linux.** Docker keeps the host owner of bind mounts and file-based secrets.
  A bind-mounted data directory must be owned by `10001:10001` (mode 0700), and a secret file
  read through `AGENT_LLM_API_KEY_FILE` must be readable by uid 10001 (`chown 10001` it, keep mode
  0600). A fresh named volume takes the owner of the image's `/data` automatically. Docker Desktop
  (macOS, Windows) maps ownership, so this only shows up on Linux.
- **Document worker processes.** `files.read_text` converts PDF and office documents in a short-lived
  child process: the sidecar starts its own binary again (`/proc/self/exe` on Linux, so a read-only
  root is fine) with an environment of only `GOMAXPROCS=1`, at most two at a time, each killed 11
  seconds after it got the file. Leave room for them in memory and process limits (`pids_limit`,
  `mem_limit`): a worker aims at 256 MiB of heap and may map at most 1 GiB more than at its start
  (Linux); it raises its own `oom_score_adj`, so when the container runs out of memory the kernel
  stops a worker, not the sidecar. On macOS and Windows there is no address-space cap: only the heap
  target and the kill apply (and on Windows no CPU or file limits either). The worker runs as the
  same user as the sidecar, so this isolation bounds resources, it is not a confidentiality
  boundary. On Linux the sidecar makes itself non-dumpable (`PR_SET_DUMPABLE`), so a worker cannot
  ptrace it or read its environment or memory; this also disables core dumps of the sidecar and
  same-uid debugging (`dlv attach`, `strace -p`) without `CAP_SYS_PTRACE`. A job converts at most
  50 documents and stops after 20 failed conversions; these counts are per claim (a job's budgets
  are fresh at every claim, and a job has at most `AGENT_MAX_RUNS` claims). As a conversion costs at
  least 16 KiB of read budget whatever the file's size, one claim may download up to 50 x 2 MiB =
  100 MiB of documents from oCIS; once a cap is reached a file named as a document is still
  downloaded (only its content tells a document from text) and charged its size. The two worker slots are shared by all users of the sidecar,
  fairly: while another user waits, a user already converting gets no second slot. A worker that
  cannot start or is killed by the OOM killer gives "documents cannot be read right now" (retried
  on the next read; a kill still counts as a conversion and costs at least 16 KiB, and either way the download is charged). Known limits: a PDF is refused when a
  stream dictionary holds a comment or a backslash outside strings, a `stream` keyword does not
  directly follow the object's dictionary, a `/Filter` is indirect (`/Filter 6 0 R`), an object
  stream is not plain Flate, page content uses PostScript dictionary keywords or does not parse
  cleanly inside an array or dictionary (a dictionary key without its value included), or a ToUnicode CMap is not of the standard shape (the
  text of a page ends where the reader stops reading it, such as at many inline images); a page's
  joined content may be at most 8 MiB; some lookups the PDF reader repeats
  (a font set again, `/Differences` with indirect elements) are bounded only by the deadline; and
  a stream whose
  dictionary is over 64 KiB may decode at most 2 MiB.
- **Health checks.** The image's `HEALTHCHECK` calls `http://127.0.0.1:9300/agent-api/healthz`. If
  you change `AGENT_HTTP_ADDR` or `AGENT_DEBUG_ADDR`, override the health check too. A worker-only
  container (`AGENT_ROLES=worker`) has no API listener: check `http://127.0.0.1:9301/readyz`
  instead.

### Binary

```
ocis-agent                          # run the roles named by AGENT_ROLES
ocis-agent migrate                  # apply the database migrations and exit
ocis-agent killswitch on|off|status # set or show the kill switch in the database
ocis-agent backup <dest-file>       # write a verified snapshot of the database
```

Every setting comes from the environment. Logs are JSON lines on stderr.

### Roles and the single-worker rule

`AGENT_ROLES` selects what a process runs:

- `api`: the REST API on `AGENT_HTTP_ADDR`. Needs no model; with no model configured the model
  catalog is empty.
- `worker`: the job workers (`AGENT_WORKERS`) and the scheduler, which does all maintenance: token
  renewal and the token sweep, approval expiry, the dormancy pause, the lease reaper and the
  settling of approvals of ended jobs; it also starts the scheduled proactive reviews and checks the watch folders for changes, sooner when the user's oCIS notification stream reports a file event (`AGENT_SSE_ENABLED`). It needs the `AGENT_LLM_*` settings; start-up refuses
  otherwise. The tasks that call oCIS run under deadlines (2 min each, 1 min for the watch
  folders), so an unresponsive oCIS can delay the lease reaper and approval expiry by up to 7 min.

**Run exactly one process with the worker role per database.** An api-only process runs no
maintenance (it logs that once at start-up) and its chat jobs stay queued until a worker process
runs. Several api-only processes on the same database are possible in principle, but the SQLite
database is a local file, so in practice run one process with the default `api,worker`.

## Configuration

All variables are optional unless marked required. Durations use Go syntax (`90s`, `15m`, `72h`).

| Variable | Default | Meaning |
| --- | --- | --- |
| `AGENT_OCIS_URL` | required | The public origin of oCIS, `scheme://host[:port]` without a path (for example `https://ocis.example.com`). The sidecar calls oCIS here. |
| `AGENT_ALLOWED_ORIGIN` | `AGENT_OCIS_URL` | The browser origin state-changing requests must come from (normalised: lower-case host, no default port). |
| `AGENT_MASTER_KEY` | required | Base64 of exactly 32 random bytes. Seals the app tokens in the database. Environment only (there is no file variant); see [Master key](#master-key). |
| `AGENT_HTTP_ADDR` | `:9300` | The API listener. |
| `AGENT_DEBUG_ADDR` | `:9301` | The probe listener (`GET /healthz`, `GET /readyz` only, no authentication); `off` disables it. |
| `AGENT_DATA_DIR` | `/var/lib/ocis-agent` | Directory of the database. The image sets `/data`. At start-up the directory that holds the database file (this one, or that of `AGENT_SQLITE_PATH`) is created with mode 0700 if missing. |
| `AGENT_SQLITE_PATH` | `<AGENT_DATA_DIR>/agent.db` | The database file, if it should live elsewhere. |
| `AGENT_INSECURE` | `false` | Skip TLS certificate verification towards oCIS. Development with self-signed certificates only. |
| `AGENT_ROLES` | `api,worker` | Comma-separated subset of `api` and `worker`. |
| `AGENT_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |
| `AGENT_SHUTDOWN_DRAIN` | `30s` | How long a shutdown waits for running jobs before it requeues them (0s to 10m). |
| `AGENT_KILL_SWITCH` | `false` | `true` holds the kill switch on regardless of the database flag: no job is claimed. |
| `AGENT_WORKERS` | `4` | Concurrent job workers (1 to 64). |
| `AGENT_MAX_STEPS` | `30` | Model turns per job (1 to 200). |
| `AGENT_MAX_ATTEMPTS` | `3` | Crashed runs a job may have (1 to 20). |
| `AGENT_MAX_RUNS` | `20` | Claims per job, the cap that ends requeue loops (1 to 1000). |
| `AGENT_LEASE_TTL` | `2m` | Job lease; a worker renews it every third (1s to 1h). |
| `AGENT_APPROVAL_TTL` | `168h` | How long an approval stays pending before it expires (1m to 8760h). |
| `AGENT_TOKEN_TTL` | `72h` | Lifetime of the agent's app tokens; they are renewed below half of it (1h to 720h). |
| `AGENT_TOKEN_SWEEP_INTERVAL` | `15m` | How often the token sweep checks each user's app tokens (1m to 24h). |
| `AGENT_DORMANCY_DAYS` | `30` | Days without a visit before the agent pauses itself (`dormant`) for a user; 0 disables it (0 to 3650). |
| `AGENT_API_RATE` | `20` | Requests per second per user (0.5 to 1000); the per-IP failed-login bucket gets 10 times this. |
| `AGENT_API_BURST` | `40` | Burst of the per-user rate limit (1 to 5000). |
| `AGENT_API_STREAMS_PER_USER` | `3` | Open event streams per user (1 to 10). |
| `AGENT_API_STREAMS_TOTAL` | `200` | Open event streams in the process (1 to 5000). |
| `AGENT_PROACTIVE_DAILY_JOBS` | `24` | Proactive reviews (scheduled, file change and on request) per user and UTC day (1 to 1000). |
| `AGENT_WATCH_POLL_INTERVAL` | `5m` | How often each user's watch folders are checked for changes (1m to 24h): one depth-0 PROPFIND per folder, except a watched `/`, which is listed one level deep without the agent's own folder. Only the first 5000 entries of `/` count, and a `/` whose listing is over 4 MiB (roughly ten thousand entries) cannot be checked. |
| `AGENT_WATCH_DEBOUNCE` | `1m` | How long the watch folders must stay unchanged after a change before a file-change review starts (10s to 10m; it starts at the latest 10 minutes after the first change). |
| `AGENT_WATCH_MAX_POLLS_PER_TICK` | `50` | Users whose watch folders one scheduler run (every 10 s, at most 1 min long) checks, four at a time (1 to 1000). With the default, about 1500 users fit into one 5-minute poll interval; beyond that each user's checks space out accordingly. |
| `AGENT_SSE_ENABLED` | `true` | Keep each watching user's oCIS notification stream (`/ocs/v2.php/apps/notifications/api/v1/notifications/sse`, with the user's app token) open, so that a file event checks the watch folders within about 10 s instead of at the next poll (at most every 30 s per user). Events never start a review themselves; the poll and its debounce still decide. A failed or closed stream reconnects after a wait that starts at 1 s and doubles up to 5 min (each wait is cut by a random amount of up to half; a 401 is reported like any other and waits the longest, and a stream that stayed open for a minute starts again at 1 s). A stream that only went quiet for 2 minutes (no keepalives) reopens after 5 to 10 s. Set `SSE_KEEPALIVE_INTERVAL` (for example `30s`) on the oCIS `sse` service so quiet streams stay open instead of reconnecting every 2 minutes; oCIS sends no keepalives by default (note that its keepalive goroutine of oCIS 9.0 is not stopped when a stream closes, so fewer reconnects also mean fewer leaked goroutines in oCIS). After an oCIS restart every stream reconnects within about a second, then backs off. `false` relies on polling alone. |
| `AGENT_SSE_MAX_SUBSCRIPTIONS` | `200` | Notification streams open at once, one per enrolled user with proactive work on, watch folders, a valid app token and no pause (0 to 10000; 0 opens none). Users beyond it rely on polling alone. Each stream is one long-lived connection to oCIS. |
| `AGENT_USER_DAILY_TOKENS` | `200000` | The operator's cap and default of a user's daily model-token budget (1000 to 1000000000). |
| `AGENT_LLM_BASE_URL` | none | The model endpoint, for example `https://api.openai.com/v1`. https, or http only for a loopback host. Required by the worker role and by the other `AGENT_LLM_*` variables of this table except `AGENT_LLM_MAX_TOKENS`. |
| `AGENT_LLM_PROVIDER` | `openai` | The wire protocol; only `openai` (OpenAI-compatible chat completions). |
| `AGENT_LLM_MODEL` | none | The default model id; required with `AGENT_LLM_BASE_URL`. |
| `AGENT_LLM_MODELS` | none | More models users may choose: comma-separated `id` or `id=Label`. |
| `AGENT_LLM_API_KEY` | none | The model key. Required unless the host is loopback. Printable ASCII without spaces. |
| `AGENT_LLM_API_KEY_FILE` | none | A file holding the model key (for docker or Kubernetes secrets); exclusive with `AGENT_LLM_API_KEY`. |
| `AGENT_LLM_ALLOWED_HOSTS` | the base URL's host | Comma-separated egress allow-list for the model client; must contain the base URL's host. |
| `AGENT_LLM_TIMEOUT` | `30m`, `120s` without streaming | Bound of one whole model call, reading the response included (10s to 30m). With streaming the idle timeout guards against stalls, so the default is the maximum; it must be longer than `AGENT_LLM_IDLE_TIMEOUT`. |
| `AGENT_LLM_STREAM` | `true` | Request streamed answers (`stream: true`, with `stream_options.include_usage`). An endpoint that refuses `stream_options` (400 or 422) is asked again without it, and one that refuses streaming (400, 404 or 501) once more without streaming; the client remembers this per model for an hour. An endpoint that answers with plain JSON is read as such. A call that is not streamed (streaming off or refused, or a plain JSON answer) is bounded by 120s unless `AGENT_LLM_TIMEOUT` is set explicitly, never by the 30m streaming default. An endpoint that ignores `stream: true` and sends nothing until the whole answer is ready needs `AGENT_LLM_STREAM=false` (or an `AGENT_LLM_IDLE_TIMEOUT` longer than its slowest answer), since the idle timeout also covers the wait for the response headers. Once the model has finished, the rest of the stream (usage, `[DONE]`) must arrive within 3 s. `false` waits for each whole answer. |
| `AGENT_LLM_IDLE_TIMEOUT` | `60s` | With streaming, how long a model call may receive nothing (not a single byte, the wait for the response headers included) before it fails as an outage (5s to 10m, shorter than `AGENT_LLM_TIMEOUT`). The wait for the first byte covers loading the model and reading the prompt, so raise it for a large local model with long prompts. |
| `AGENT_LLM_REASONING_EFFORT` | not sent | `none`, `low`, `medium` or `high`, sent as `reasoning_effort`. |
| `AGENT_LLM_MAX_TOKENS` | `4096` | Output token limit per model call (64 to 100000). |
| `AGENT_OCR_BASE_URL` | none (off) | The text recognition endpoint for PDFs without a text layer, with the shape of Mistral's `POST /v1/ocr`, for example `https://api.mistral.ai/v1` (the sidecar posts to `<base>/ocr`). https, or http only for a loopback host. Required by the other `AGENT_OCR_*` variables; see [Text recognition (OCR)](#text-recognition-ocr). |
| `AGENT_OCR_MODEL` | none | The OCR model id, for example `mistral-ocr-latest`; required with `AGENT_OCR_BASE_URL`. |
| `AGENT_OCR_API_KEY` | none | The OCR endpoint's key. Required unless the host is loopback. Printable ASCII without spaces. |
| `AGENT_OCR_API_KEY_FILE` | none | A file holding the OCR key; exclusive with `AGENT_OCR_API_KEY`. |
| `AGENT_OCR_ALLOWED_HOSTS` | the base URL's host | Comma-separated egress allow-list for the OCR client; must contain the base URL's host. |
| `AGENT_OCR_TIMEOUT` | `60s` | Bound of one OCR call, reading the answer included (5s to 10m). |
| `AGENT_OCR_MAX_PAGES` | `20` | Pages recognised per file: only the first ones are sent for recognition (1 to 50). Fewer are asked for when the kept text could not hold them (see [Text recognition (OCR)](#text-recognition-ocr)). |
| `AGENT_OCR_MAX_BYTES` | `2097152` | The largest file sent, in bytes (65536 to 52428800). `files.read_text` reads at most 2 MiB per file anyway. |
| `AGENT_OCR_JOB_PAGES` | `100`, at least `AGENT_OCR_MAX_PAGES` | Pages recognised per job and claim (1 to 1000, not below `AGENT_OCR_MAX_PAGES`). |

A value outside its range stops the start with an error that names the variable. Errors never
contain the master key, the model key or the OCR key; an unreadable `AGENT_LLM_API_KEY_FILE` or
`AGENT_OCR_API_KEY_FILE` is reported with the operating system's error, which includes the file's path.

## Model setup

The sidecar speaks the OpenAI chat-completions protocol with tool calling. Any compatible endpoint
works if the model handles tools reliably. The client talks only to the configured base URL (and
the allowed hosts), never follows redirects and never logs the key.

Hosted provider:

```
AGENT_LLM_BASE_URL=https://api.openai.com/v1
AGENT_LLM_MODEL=gpt-4.1-mini
AGENT_LLM_MODELS=gpt-4.1=GPT-4.1
AGENT_LLM_API_KEY_FILE=/run/secrets/llm_api_key
```

Local [Ollama](https://ollama.com) on the same host as a sidecar binary:

```
AGENT_LLM_BASE_URL=http://localhost:11434/v1
AGENT_LLM_MODEL=qwen3:14b
AGENT_LLM_TIMEOUT=30m
AGENT_LLM_IDLE_TIMEOUT=3m
```

Plain http and no key are allowed only because the host is loopback. Notes:

- **Inside a container, the Docker host is not loopback.** `http://host.docker.internal:11434` is
  refused (https required). The options:
  - `network_mode: host` (Linux only; Docker Desktop on macOS and Windows does not share the
    host's network this way): `localhost` is the host, and the sidecar's ports are the host's.
  - `network_mode: service:ollama`, with Ollama in a container: the sidecar joins Ollama's network
    namespace, so port 9300 must be published on (or reached through) the `ollama` service, not
    the sidecar's. On a Mac, Ollama in a container has no GPU (Metal) acceleration.
  - Run the sidecar binary on the host instead of in a container (`make sidecar` in development),
    next to an Ollama on the host. This is the simplest choice on macOS.
  - Development only: a loopback forwarder in the sidecar's network namespace, for example a
    `socat` container with `network_mode: service:ocis-agent` running
    `socat TCP-LISTEN:11434,bind=127.0.0.1,fork,reuseaddr TCP:host.docker.internal:11434`. The
    sidecar then uses `http://127.0.0.1:11434/v1`, which is loopback for the configuration, but the
    traffic crosses the Docker bridge in plain text. On Linux, add
    `extra_hosts: ["host.docker.internal:host-gateway"]` to the sidecar service.
  - Put Ollama behind a TLS proxy and use its https URL. A non-loopback endpoint also needs an
    `AGENT_LLM_API_KEY`, which Ollama ignores, so any placeholder value works. The model client
    trusts only the system CA bundle (`AGENT_INSECURE` does not apply to it): for a self-signed or
    private-CA certificate mount the CA and set `SSL_CERT_FILE=/path/to/ca.pem` (or `SSL_CERT_DIR`).
    Without that, every call fails at TLS, counts as an outage and the jobs end as "restarted too
    many times", exactly like a timeout.
- **Timeouts.** Local models are slow; a call that exceeds `AGENT_LLM_TIMEOUT`, or a streamed call
  that receives nothing for `AGENT_LLM_IDLE_TIMEOUT`, counts as an outage and the job is requeued
  with a delay, until `AGENT_MAX_RUNS` ends it ("restarted too many times"). With streaming on (the
  default) every token, the hidden reasoning of a thinking model and every keep-alive comment keep
  the call alive, so the total bound defaults to 30 minutes and the idle timeout catches stalls.
  Without streaming (`AGENT_LLM_STREAM=false`) the default is 120s: raise `AGENT_LLM_TIMEOUT` to
  cover the slowest whole answer. A stream that ends before the model finished is an outage too,
  never a half answer.
- **Response size.** `AGENT_LLM_MAX_TOKENS` bounds the answer; the client keeps at most 4 MiB of
  text, reasoning and tool arguments per call, and a stream may be 16 times that on the wire (every
  token comes with an envelope).
- **Token usage.** When a stream carries no usage, or only part of it, the sidecar fills in a rough
  estimate (about three bytes a token of the request and of the answer, the hidden reasoning
  included) and counts it against the daily budget.
- **Thinking in the answer.** The hidden reasoning that a server sends separately (`reasoning` or
  `reasoning_content`) is never stored or shown. Some setups instead put it into the answer itself
  as `<think>...</think>`; the sidecar does not strip that, so it is shown as part of the answer.
  Configure the server to send the reasoning separately where it can.
- **Context length.** The system prompt with the memory excerpt and the tool definitions is
  several thousand tokens, and every tool result adds to it. Ollama's default context window is
  small and it silently drops the start of a longer prompt, which shows up as the model ignoring
  its instructions or tools. Raise it on the Ollama server (`OLLAMA_CONTEXT_LENGTH=32768`, or
  `num_ctx` in a Modelfile); the sidecar has no context-length setting.
- **Reasoning effort.** `AGENT_LLM_REASONING_EFFORT` is sent only when set. Reasoning models get
  faster with `low` or `none`; leave it unset for endpoints that reject the parameter.
- **Answers cut off.** A response that hits `AGENT_LLM_MAX_TOKENS` is never acted on; the job
  fails with "cut off before it was complete". Raise the limit if that happens often.

## Text recognition (OCR)

`files.read_text` converts PDFs to Markdown in the sidecar. A scanned PDF has no text layer, so
the conversion finds little or no text and the model is told so. With `AGENT_OCR_BASE_URL` set,
such a PDF (and only such a PDF: text PDFs and office documents are never sent) is sent to that
endpoint instead, and the Markdown it returns becomes the file's content for the model.

- **The file leaves the sidecar to a second endpoint.** The whole PDF goes to the OCR endpoint
  you configure, as a base64 `data:application/pdf` URI in a `document_url` chunk, with the
  0-based `pages` to read and `include_image_base64: false`. The file name, the user and the job
  are not sent. Choose an endpoint you trust with users' documents, as you do for the model
  endpoint; it may be another provider than the model.
- **The API.** The client follows Mistral's documented OCR API
  (<https://docs.mistral.ai/api/endpoint/ocr>, `POST /v1/ocr`; base64 PDFs as in
  <https://docs.mistral.ai/capabilities/document_ai/basic_ocr/>): it reads `pages[].index`,
  `pages[].markdown` and `usage_info.pages_processed` and ignores the rest. Mistral documents at
  most 50 MB and 1,000 pages per document. Another endpoint must accept the same request and
  answer the same way. Redirects are not followed, and errors are reported without the answer's
  body.
- **Untrusted output.** The recognised Markdown is file data like extracted text: it is given to
  the model inside the same fenced block, with the same escaping, under a fixed note that it was
  recognised by OCR. It never becomes an instruction, and the approval gate is unchanged.
- **Limits and cost.** OCR services bill per page, not in model tokens, so OCR does not count
  against the users' daily token budgets. What bounds it: only PDFs without a text layer, at most
  `AGENT_OCR_MAX_PAGES` pages per file (the first ones) and `AGENT_OCR_JOB_PAGES` per job and claim
  (a job has at most `AGENT_MAX_RUNS` claims), files up to `AGENT_OCR_MAX_BYTES` (and the 2 MiB
  read limit), and at most two OCR calls in flight in the process. The model sees at most 60 KiB
  of one document, so no more pages are asked for than that text can hold at an estimated 3 KiB
  of Markdown per page (about 19 pages for a whole document, fewer when the job's read budget is
  nearly used up); pages left out are marked as not recognised, so a long scan is not billed for
  text that would be thrown away. The pages asked for count against the job even when the call
  fails, as an endpoint may bill it; after an answer, only the pages it reports as processed
  (`usage_info.pages_processed`) count. The recognised text is cut at the per-document limit and
  charged to the job's read budget like converted text (at least 16 KiB). The answer may be at most
  8 MiB (it also carries layout data). The tool result's summary, kept in the job's steps, names the
  pages that came back. For an exact bill, use the OCR provider's usage report.
- **Failures.** An unavailable endpoint (a timeout, a transport error, 408, 429, 5xx) gives "text
  recognition is not available right now", any other failure "text recognition failed"; in both
  cases, when an answer has no pages ("text recognition returned no text") and when a limit leaves
  no pages, the model gets the converted (nearly empty) text with the note that the PDF has no text
  layer. A failed call logs a warning with the user id and a fixed category (`auth`, `rejected`,
  `malformed`, `too_large`, `unavailable`, `other`), never the answer, so a wrong key shows up as
  `auth`.

## Data, backup and restore

All state is in the SQLite database (`AGENT_SQLITE_PATH`, by default `agent.db` in the data
directory) plus its `-wal` and `-shm` files: users, sealed app tokens, policies, jobs, approvals,
conversations and the hash-chained audit log. The agent's memory files live in each user's oCIS
personal space under `/.ocis-agent/` and are backed up with oCIS.

Backup, also while the sidecar runs:

```
ocis-agent backup /backups/agent-2026-10-21.db
# in the container:
docker compose exec ocis-agent ocis-agent backup /data/agent-backup.db
```

It writes one consistent snapshot (mode 0600; it refuses an existing file), checks the source and
the snapshot (integrity check and schema version) and needs only `AGENT_DATA_DIR` or
`AGENT_SQLITE_PATH`, not the master key. The snapshot holds the app tokens sealed; it is useless
without the master key, so **back up the master key separately** and keep the two apart.

Restore:

1. Stop the sidecar.
2. Copy the snapshot to `<data dir>/agent.db` and delete `agent.db-wal` and `agent.db-shm` if
   present (in the container, owned by uid 10001, mode 0600).
3. Start the sidecar with the same `AGENT_MASTER_KEY`. A different key stops the start-up with an
   error naming `AGENT_MASTER_KEY`.

The audit chain verifies after a restore. Token renewals after the snapshot are not in it: the
restored app token may have been deleted by a later renewal (the agent then pauses with a
credential reason and the user enrols again), and a token created after the snapshot has a label
the restored database does not know, so the sweep pauses the agent with `token_anomaly` until the
user checks and resumes.

## Master key

- Generate it once: `openssl rand -base64 32`. The sidecar refuses to start without it.
- Pass it only through the environment, for example an env_file of mode 0600 outside version
  control. Never bake it into an image, a compose file or a repository; never log or print it.
- A lost key cannot be recovered: every user has to enrol again with a fresh database.
- **There is no master-key rotation yet.** A changed key stops the start. If the key may have
  leaked, treat the sealed app tokens as compromised: users run the incident revoke (revoke all
  app tokens) or an oCIS admin deletes them, then start with a new key and a new database (keep a
  backup of the old one for its audit log). An internal rotation of the data-encryption keys
  exists, but no command exposes it, and it would not replace the master key anyway.

## Shutdown

On SIGINT or SIGTERM the process stops claiming jobs and the scheduler, `/readyz` turns `503`, the
event streams end with `bye`, the API listener stops gracefully (up to 10 s), running jobs get up to
`AGENT_SHUTDOWN_DRAIN` (counted from the signal) to finish and are then cancelled and requeued. A
second signal ends the process at once.

**Give the container a grace period of at least `AGENT_SHUTDOWN_DRAIN` + 15s** (45 s with the
defaults; the Kubernetes default of 30 s is too short): `stop_grace_period: 45s` in compose,
`terminationGracePeriodSeconds: 45` in Kubernetes, `docker stop -t 45`. A process killed earlier
leaves its jobs to the lease reaper, which recovers them only after the lease expires.

## Kill switch

Stops all agent work without stopping the process: no job is claimed and a running job stops at its
next step. A model call that streams is re-checked about every 5 s while it receives anything and is
cut off, so the job stops within seconds; a call that is not streamed runs to its end (at most its
timeout). A user's pause works the same way. Maintenance (token renewal, expiry, dormancy) keeps running and the API keeps answering.

```
ocis-agent killswitch on      # needs the same AGENT_DATA_DIR (or AGENT_SQLITE_PATH), a well-formed AGENT_MASTER_KEY
ocis-agent killswitch status  # and AGENT_OCIS_URL, since the configuration is loaded first
ocis-agent killswitch off
```

Running workers notice the database flag without a restart. `AGENT_KILL_SWITCH=true` holds it on
regardless of the flag. The command refuses a missing database instead of creating one. Users see
both flags in the status (`kill_switch`).

## Upgrades and migrations

The database schema is migrated at start-up; `ocis-agent migrate` applies the migrations and
exits (useful as an init step). To upgrade: take a backup, stop the old process, start the new
one. Migrations only go forward: an older binary refuses a database with a newer schema ("newer
than this binary supports"), so a downgrade means restoring the backup taken before the upgrade.
Development builds between commits 6f2face and c8b3b1d created a different schema 16: if you ran
one, delete `backend/bin/data` (development data only) before starting a newer build.

## Security checklist

- TLS everywhere: browser to proxy, sidecar to oCIS (`AGENT_OCIS_URL` with https;
  `AGENT_INSECURE` only for development) and sidecar to the model and the OCR endpoint (https
  unless loopback).
- Bind the sidecar's ports to loopback or a private network; never publish the debug port 9301.
- `AGENT_ALLOWED_ORIGIN` must be the oCIS origin users load (it defaults to `AGENT_OCIS_URL`); serve
  `/agent-api/` on that same origin, never cross-origin.
- Rate limit per client at the reverse proxy; the sidecar's per-IP bucket sees only the proxy.
- Keep `AGENT_TOKEN_TTL` short (default 72 h). oCIS lets an app token create new app tokens, so a
  stolen copy can renew itself and the TTL alone does not bound it: the sweep
  (`AGENT_TOKEN_SWEEP_INTERVAL`) pauses the agent (`token_anomaly`) on unknown tokens with the
  agent's label prefix, and the incident revoke deletes all of a user's app tokens.
- Keep dormancy on (`AGENT_DORMANCY_DAYS`): users who stop visiting get a paused agent.
- Keep `AGENT_USER_DAILY_TOKENS` at a level you are willing to pay per user and day.
- Enable OCR (`AGENT_OCR_BASE_URL`) only with an endpoint you trust with users' scanned PDFs: whole
  files go there.
- Keep the master key and the database backups apart, both readable only by the service user.
- Every destructive or outward action needs the user's approval, enforced by the sidecar from its
  database; no setting turns that off.
- The sidecar never logs tokens, keys or error texts from oCIS or the model; log lines carry ids,
  counts and fixed categories.

## Monitoring

- **Probes.** `GET /agent-api/healthz` on the API port: liveness of the API. `GET /healthz` and
  `GET /readyz` on the debug port: `/readyz` is `503` while shutting down, before the secrets are
  ready, when the database does not answer, or (worker role) without a live worker. Use `/readyz`
  for readiness and the API's healthz for liveness.
- **Logs.** JSON lines on stderr. Every API request logs one line (`request_id`, method, route
  pattern or `unmatched`, status, duration, user id, error category); the request id is in the
  `X-Request-Id` header and every error body, so a user's report can be matched. Health-check
  requests are logged too. Useful categories: `rate_limited`, `upstream_unavailable` (oCIS failures),
  `unauthenticated`, `panic`, `poll_failed`; worker and scheduler lines report job ids and fixed
  outcomes.
- **Inside the extension.** Users see pauses (`pause_reason`), the kill switch and their budget in
  the status banner, and every action in the activity (audit) log. There is no other notification
  channel.

## Troubleshooting

- **`bind: address already in use` at start-up.** Another process holds `:9300` or the debug port
  `:9301`, often a second sidecar (a development one, or another test run). Stop it, or set
  `AGENT_HTTP_ADDR` / `AGENT_DEBUG_ADDR` to free ports (`AGENT_DEBUG_ADDR=off` disables the probe
  listener; adjust the container health check).
- **Chat answers never come; jobs end with "restarted too many times".** The model calls time out
  or fail (outage, rate limit) and the job is requeued until `AGENT_MAX_RUNS`. Check the model
  endpoint. With streaming (the default) raise `AGENT_LLM_IDLE_TIMEOUT` for slow local models (the
  wait for the first byte covers loading the model and reading the prompt); `AGENT_LLM_TIMEOUT`
  already defaults to its 30m maximum and matters without streaming. Jobs that stay `queued` mean no
  worker runs: check `AGENT_ROLES`, the kill switch and the user's pause.
- **"The language model provider refused the configured credentials."** The model key is wrong or
  missing (`AGENT_LLM_API_KEY` / `AGENT_LLM_API_KEY_FILE`).
- **The extension keeps asking the user to log in, or every request is `401`.** The sidecar rejects
  bearers that oCIS does not accept for Graph `/me`. Check that the sidecar reaches oCIS at
  `AGENT_OCIS_URL` (TLS errors with a private CA appear as `upstream_unavailable`, not `401`: mount
  the CA and set `SSL_CERT_FILE` or `SSL_CERT_DIR`, or `AGENT_INSECURE=true` in development only), that
  `AGENT_OCIS_URL` is the same oCIS the browser is logged in to, and the proxy passes the
  `Authorization` header. A `403 origin_rejected` on every change means `AGENT_ALLOWED_ORIGIN` does
  not match the origin in the browser's address bar.
- **The agent pauses itself with `credential_invalid`** after enrolment. oCIS refuses the app
  token: check `PROXY_ENABLE_APP_AUTH=true` and the auth-app service, then enrol again.
- **`token_anomaly` pause.** The sweep found an app token with the agent's label that the sidecar
  did not create (for example a restored older database, or a copied token). Check the user's app
  tokens in oCIS, run the incident revoke if in doubt, then resume.
- **A memory file right after a save answers `503` with `Retry-After`.** oCIS is still processing
  the fresh upload; the client retries.
- **Start-up fails naming `AGENT_MASTER_KEY`.** The key is missing, not base64 of 32 bytes, or not
  the key the database was created with.
