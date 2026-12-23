# Feature Specification: get-out collect — Collect, Redact, and Push over SSH Tunnel

**Feature Branch**: `007-get-out-collect-collect-redact-and-push`  
**Created**: 2026-12-05  
**Status**: Implemented — all 16 tasks complete; the reopened items (T002/T005/T007/T008/T010/T013/T015) are closed with the redaction wiring seam, E2E redaction coverage, the full exit-code matrix (SC-006), and coverage floors verified (pkg/push 97.1%, pkg/tunnel 98.1%, internal/cli/collect.go 89.9% per-file); full suite green at the 007 code-review gate  
**Input**: User description: "get-out collect: collect,
redact, and push over SSH tunnel. Part of epic
jflowers/get-out#18. New collect command on M1 wiring
#23, then #22, then a push to #24 via SSH tunnel, POST
batches, advance state only after ack, --full and
--conversation flags, clear exit codes, resume on
failure"  
**Issue**: jflowers/get-out#25 (epic #18 — get-out v2:
Slack archive for AI agents)  
**Depends On**: #21 (landed a306e77 — rawrecord contract),
#22 (pkg/redact — landed without a `specs/` artifact; this
spec's data-model §9 restates the consumed contract values
as the traceable stand-in), #23 (pkg/collector), #24
(pkg/ingest + get-out ingest)

## Context and Scope

This spec covers ONLY issue #25 — the end-to-end
`get-out collect` command on M1 that wires the three
prior milestones into one unattended run and pushes to
lap1. It is the first time the collector leaves the
laptop: it gathers Slack messages (issue #23's streaming
collection and state), classifies and redacts sensitive
content (issue #22's Granite Guardian pipeline), and
POSTs batches through an SSH local forward to the lap1
ingest receiver (issue #24). State advances only after
the server acks, so an interrupted push resumes without
loss or duplicates.

Out of scope for this change (epic siblings #20, #26,
#27, #28–#33, fleet #135/#136): SQLite build, MCP
server, history backfill from dumps, per-agent
allowlists, embeddings, fleet SSH key provisioning
itself, and any `get-out serve` work. Fleet keys are
assumed present on M1; this change adds only the tunnel
open-or-reuse logic that uses them. The PR for this spec
targets `main` and threads `Closes #25`. Per the
pipeline plan, do NOT edit epic #18's body to record
progress — gh-hud owns its progress comment; a body note
must live between the HTML comments gh-hud:status and
/gh-hud:status.

The record contract is owned by `pkg/rawrecord` (issue
#21): `MessageRecord`, `Validate`/`ValidateBytes`,
`RecordPath`/`DayBucket`, `DedupKey`, `FilePerm` 0600 /
`DirPerm` 0700, and the torn-write rules. This spec
consumes that contract and MUST NOT redefine it. The
ingest contract is owned by `pkg/ingest` (issue #24):
`POST /ingest` with a bare JSON array body, per-record
accepted/duplicate/rejected accounting, O_APPEND+fsync
durability, per-file locking, and the redaction guard.
This spec is the collector side of that contract.

## User Scenarios & Testing *(mandatory)*

### User Story 1 — One Command That Collects, Redacts, and Pushes (Priority: P1)

A user with a configured M1 runs `get-out collect` as
a 15-minute launchd job. In one invocation the command
loads scope from `conversations.json`, extracts Slack
credentials from the browser session, streams every
in-scope conversation (history pages + inline thread
replies + late-reply re-check + user profiles) per the
#23 collector semantics, classifies every message
through Granite Guardian and redacts sensitive text per
the #22 policy, opens an SSH local forward to lap1 (or
reuses an existing one), POSTs batches to the ingest
receiver bound on 127.0.0.1, and advances the local
checkpoint only after the server reports the batch
durable. A successful run prints per-conversation counts
and exits 0.

**Why this priority**: This is the whole feature. Without
the end-to-end wiring M1 collects nothing durable on
lap1, the SQLite and MCP phases have no data, and the
15-minute automation goal is unmet.

**Independent Test**: Can be fully tested by starting a
local ingest server on a temp archive root, running the
collector against a fake Slack client that returns two
conversations with one thread each, classifying through a
fake classifier (one message sensitive, one clean),
posting through a local tunnel stub, and verifying that
the ingest day files contain the expected records with
redacted text for the sensitive message and that the
local state file advanced.

**Acceptance Scenarios**:

1. **Given** two in-scope conversations each with one
   history page and one threaded reply, a fake
   classifier that marks one message sensitive, and a
   local ingest server listening, **When** `get-out
   collect` runs, **Then** it streams every page and
   thread, classifies every message, redacts the
   sensitive message's text, POSTs all records, and
   the ingest files hold the expected redacted and
   clean records.
2. **Given** a prior run stored last-seen state for
   every conversation, **When** the next run finds no
   new messages, **Then** it loads state, streams no
   pages (or short-circuits via oldest), classifies
   nothing, POSTs nothing, emits zero new ingest lines,
   and reports zero new records.
3. **Given** a collector run is in progress, **When**
   Slack returns a history page, **Then** the run does
   not hold more than one history page plus one thread
   page in memory at a time before handing records to
   the redaction stage.

---

### User Story 2 — Transport Is an SSH Local Forward with Ack-Gated State (Priority: P1)

Transport is not a direct LAN POST. The collector
opens an SSH local forward to lap1 using fleet SSH keys
(or detects and reuses an already-forwarded port),
POSTs batches to `127.0.0.1:<forwarded-port>/ingest`,
and only advances `collector-state.json` after the
ingest response reports accepted for that batch. If the
tunnel cannot be opened or the ingest is unreachable,
the run fails with a distinct exit code, writes no state
advance for the unacked conversations, and the next run
resumes from the prior checkpoint. Existing tunnels are
reused — the collector never kills a user-managed
forward.

**Why this priority**: Durability and resume safety are
the acceptance gate. Advancing state before the ack
would lose data on network failure; ignoring tunnel
re-use would break manual debugging and fleet-managed
forwards.

**Independent Test**: Can be fully tested by running the
collector against a fake Slack client and a fake ingest
that counts POSTs: kill the ingest mid-batch, verify the
state file is byte-equal to its pre-run content for
unacked conversations, restart the ingest, re-run the
collector, and verify the second run re-POSTs and then
advances state with no duplicates on disk.

**Acceptance Scenarios**:

1. **Given** an SSH forward already listening on the
   configured local port, **When** the collector
   starts, **Then** it probes the port, detects it is
   already forwarded, reuses it, and does not start a
   second ssh process.
2. **Given** no forward is listening and fleet keys are
   present, **When** the collector starts, **Then** it
   spawns `ssh -N -L <local>:127.0.0.1:<remote>` to
   lap1 via the configured `collector.sshTarget`, waits
   until the local port accepts, POSTs, and tears down
   only the forward it created when the run ends.
3. **Given** the ingest is unreachable (forward fails
   or server down), **When** the collector attempts to
   POST, **Then** it reports a transport error, exits
   with the lap1-unreachable exit code, and writes no
   checkpoint advance for any conversation whose batch
   was not acked.
4. **Given** a batch of 10 records is POSTed and the
   ingest replies with accepted 10, **When** the
   collector receives the 200 response, **Then** it
   advances the per-conversation checkpoint for every
   conversation represented in that batch and persists
   the state file atomically (0600, temp+rename).
5. **Given** a collector is killed (SIGTERM) after
   POSTing a batch but before the state write
   completes, **When** the collector restarts, **Then**
   the interrupted batch's records are re-POSTed, the
   ingest counts them as duplicates, and the archive
   holds no partial or torn record beyond the torn-
   write contract.

---

### User Story 3 — Operators Choose Scope: Full Backfill and Single Conversation (Priority: P2)

Operators need targeted runs without editing scope
files. `--full` ignores the stored oldest and re-streams
from the beginning (still deduplicated by the ingest),
useful for backfill after scope changes. `--conversation
<id>` restricts the run to exactly one conversation ID
that must already be in `conversations.json`; it
composes with `--full` and with the normal incremental
checkpoint. Both flags log the effective scope they
applied.

**Why this priority**: Without targeted runs, debugging
one conversation or re-collecting after a config change
requires risky manual state edits. These flags are the
explicit acceptance criteria for the issue.

**Independent Test**: Can be fully tested by seeding two
conversations, storing a checkpoint that marks one as
already collected, running with `--conversation C2`, and
verifying only C2 is fetched; then running the same
seed with `--full` and verifying both conversations are
re-fetched from oldest.

**Acceptance Scenarios**:

1. **Given** a stored checkpoint with last-seen ts for
   C1 and C2, **When** the operator runs `get-out
   collect --conversation C1`, **Then** only C1 is
   streamed and only C1's checkpoint is considered for
   advance; C2's checkpoint is untouched.
2. **Given** a stored checkpoint with last-seen ts for
   C1, **When** the operator runs `get-out collect
   --full`, **Then** C1 is streamed without an oldest
   bound (full history pagination), new records are
   POSTed, and the ingest de-dup drops already-stored
   records so the archive holds no duplicates.
3. **Given** `--conversation <id>` names an ID not
   listed in `conversations.json`, **When** the
   collector starts, **Then** it fails fast with a
   usage error that names the unknown ID and exits
   with a distinct invalid-args exit code without
   contacting Slack or the ingest.
4. **Given** both `--full` and `--conversation C1` are
   passed, **When** the run executes, **Then** it re-
   streams C1 from oldest and still respects all other
   semantics (redaction, push, ack-gated advance).

---

### User Story 4 — Clear Exit Codes for launchd and Alerting (Priority: P2)

launchd and monitoring must distinguish "Slack session
expired, needs human login" from "lap1 unreachable" from
"Ollama down" from "bad flags" without parsing log
lines. The collector exits with a documented, stable set
of codes: success, auth failure, transport/lap1 failure,
classifier failure, config/scope failure, partial success
(at least one conversation failed but at least one batch
was acked). stderr carries a one-line human message for
each failure class.

**Why this priority**: Silent misclassification of
failures causes alert fatigue or missed pages. Exit
codes are the contracted observable for the 15-minute
automation and are named in the issue's acceptance.

**Independent Test**: Can be fully tested by exercising
each failure path against fakes: an auth-error fake
client must exit with the auth code, a down ingest must
exit with the transport code, a failing classifier must
exit with the classifier code, and a bad flag must exit
with the args code; each assertion checks the process
exit status, not log content.

**Acceptance Scenarios**:

1. **Given** credential extraction fails or Slack
   returns an auth error at any point in the run,
   **When** the run aborts, **Then** the process exits
   with the auth-failure code and stderr names the
   auth failure.
2. **Given** the SSH forward cannot be established or
   the ingest POST fails (connection refused, 5xx),
   **When** the run aborts, **Then** the process exits
   with the lap1-unreachable code and unacked state
   does not advance.
3. **Given** the classifier is unreachable or returns an
   error for a batch, **When** the redaction stage
   fails, **Then** the process exits with the Ollama-
   down code, no records from that batch are POSTed,
   and state for the affected conversations does not
   advance.
4. **Given** at least one conversation succeeded and at
   least one per-conversation error occurred that was
   not auth/transport/classifier (for example, a Slack
   API error isolated to one conversation after other
   conversations were acked), **When** the run ends,
   **Then** the process exits with the partial-success
   code and the successful conversations' checkpoints
   advanced. A per-conversation ingest 5xx is NOT
   partial success — FR-011/FR-015 classify any 5xx as
   transport (exit 5).

---

### Edge Cases

- What happens when `conversations.history` returns an
  empty page with `has_more: true`? The collector MUST
  advance via the cursor and not treat the empty page as
  completion, per the #23 streaming contract.
- What happens when a thread parent is deleted between
  history pagination and the inline `conversations.replies`
  call? The collector MUST treat `thread_not_found` as a
  no-op and continue without error.
- What happens when credential extraction fails at any
  point in the run — first conversation or subsequent,
  even after earlier conversations succeeded? This is a
  global failure: the collector MUST abort the run
  immediately, discard the in-flight conversation's
  staged state, and not advance any checkpoint for an
  unacked batch. Per-conversation isolation does not
  apply to authentication failures.
- What happens when `conversations.json` is missing or
  empty? The collector MUST fail fast before any Slack
  or ingest interaction, naming the scope file.
- What happens when `conversations.json` lists a
  duplicate ID? The collector MUST deduplicate the scope
  to one entry per ID and collect it once.
- What happens when a message edit arrives (same `ts`,
  different `content_sha256`)? The collector MUST emit a
  new `MessageRecord` revision with newer
  `collected_at`; the ingest dedup treats it as accepted.
- What happens when the state file is corrupt? The
  collector MUST fail fast, naming the path, and MUST
  NOT delete or overwrite the corrupt file.
- What happens when the state-file Save fails mid-run
  (ENOSPC, EACCES, EPERM)? The temp file is written in
  the target's own directory (EXDEV-safe) with mode
  0600 and renamed over the target; any Save failure
  is a state error — the run MUST exit with the
  config/scope code (3), staged checkpoints MUST NOT
  be promoted, and the run MUST NOT report success
  from in-memory advances that are not durable.
- What happens when the collector is interrupted mid-run
  (SIGTERM, power loss)? State MUST only durably advance
  after a batch's ingest ack; a partial conversation's
  checkpoint MUST remain at its pre-run value so the next
  run resumes from there. *(Amended by
  `openspec/changes/resumable-first-walks`: a first walk
  also saves the range of its acked pages and resumes
  after them.)*
- What happens when the redaction stage errors for one
  batch (Ollama down, timeout, parse failure)? The
  collector MUST fail closed for that batch: no records
  from the batch are POSTed, no state for the affected
  conversations advances, and the run exits with the
  classifier exit code. Already-acked batches from earlier
  in the same run stay advanced.
- What happens when the SSH forward port is already
  bound by a non-SSH process? Target behavior: the
  probe MUST treat it as unavailable and fail with the
  transport exit code rather than blindly POSTing to
  whatever is listening. M1 posture (accepted
  limitation, recorded review decision): the landed
  probe is dial-only and cannot discriminate a foreign
  listener; discrimination (protocol handshake or
  owner check) is deferred hardening under the
  single-user workstation threat model, and the
  negative acceptance scenario for this edge case
  lands together with that hardening.
- What happens when the ingest reports a per-record
  rejection (schema, id, redaction guard)? Under the M1
  batch-of-1 contract there is no mixed state within a
  batch: the record's POST is a transport failure — the
  collector MUST log the rejected index and reason, MUST
  NOT advance state for that record's conversation, and
  the run's exit code reflects the rejection as a
  retriable error (exit 5, same as transport for this
  milestone; FR-009).
- What happens when a single record exceeds the ingest
  body bound (one oversized `MessageRecord` → 413 on its
  batch-of-1 POST)? Known M1 limitation: the record
  stalls its conversation (exit 5, no advance, re-attempt
  each cycle) and the stall is indistinguishable from a
  lap1 outage in alerting — but it IS surfaced every
  cycle by the exit-5 alerting contract, so an operator
  can intervene. Log-and-skip vs record-level quarantine
  is a deferred design decision for a follow-up task.
- What happens when `collector.ingestEndpoint` is
  unconfigured? Two conditions are distinguished: (a) the
  `collector` section is present but `ingestEndpoint` is
  empty — the collector MUST fail fast with a config
  error naming the missing field and MUST NOT attempt to
  open a tunnel or contact Slack (exit 3); (b) the
  `collector` section is absent entirely — the pre-v2
  local-raw mode via `rawTreeEmitter` applies, exercised
  only below the CLI layer (pkg/collector tests), never
  on the M1 CLI path (see FR-019). Tightening (b) to
  also fail fast at the CLI layer is a code-review
  candidate, not an M1 requirement.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: The system MUST provide the `get-out
  collect` command that, in one invocation, loads scope,
  extracts Slack credentials, streams history and threads
  per the #23 semantics, classifies and redacts per the
  #22 policy, opens or reuses an SSH local forward, POSTs
  batches to the lap1 ingest, and advances local state
  only after the ingest acks.

- **FR-002**: The `collect` command MUST load its scope
  from `conversations.json` and collect only the IDs
  listed there. It MUST NOT call any Slack discovery
  endpoint to enumerate additional conversations. A
  missing or empty scope MUST fail fast.

- **FR-003**: For each in-scope conversation the command
  MUST stream messages from `conversations.history` with
  cursor pagination, fetch thread replies inline via
  `conversations.replies` when a parent indicates replies,
  and re-check threads whose `latest_reply` advanced past
  the stored value, all per the #23 streaming contract.
  On incremental runs it MUST set `oldest` from the stored
  last-seen ts; on a first run with no state it MUST NOT
  set `oldest`.

- **FR-004**: Every collected message MUST be classified
  through the `pkg/redact` seam before it is POSTed. When
  classification marks a message sensitive the command
  MUST replace its text with the redaction placeholder
  and strip its raw fields per the #22 semantics, setting
  the `redaction` metadata. On M1 each record is
  classified immediately before its own batch-of-1 POST
  (one classifier round-trip per record; the plan's
  <100ms loopback POST budget keeps the 15-minute cycle
  cheap). `pkg/redact`'s batch interface remains the
  classifier adapter's internal shape.

- **FR-005**: The classification stage MUST fail closed:
  if `Classify` errors for a record — transport failure,
  timeout, or response parse failure — that record MUST
  NOT be POSTed and the checkpoint for its conversation
  MUST NOT advance past it; already-acked records earlier
  in the same run stay advanced, and the collector MUST
  surface the failure with the classifier exit code (6).

- **FR-006**: The command MUST transport records by
  POSTing a bare JSON array of `MessageRecord` objects to
  `POST /ingest` on the lap1 receiver. The body is exactly
  one JSON array value; trailing data MUST be rejected by
  the receiver and treated as a transport failure here.

- **FR-007**: Transport MUST go through an SSH local
  forward to lap1. The target comes from
  `collector.sshTarget` (default `lap1`) and the local
  forward port is derived from the
  `collector.ingestEndpoint` URL's port (default 8765
  when absent); the collector MUST open
  the forward with fleet SSH keys when no forward is
  already listening and MUST probe for an existing
  forward before spawning a new ssh process.

- **FR-008**: When an SSH forward is already listening on
  the configured local port, the command MUST reuse it
  and MUST NOT start a second ssh process or kill the
  existing listener.

- **FR-009**: The collector MUST NOT advance the per-
  conversation checkpoint in `collector-state.json` until
  the ingest response for that conversation's batch
  reports the records durable. Advance is per-batch and
  per-conversation, not per-run: already-acked
  conversations stay advanced even when later batches in
  the same run fail. On M1 each record is its own POST
  batch (batch-of-1; see data-model §4): a 200 response
  advances the checkpoint for exactly that record's
  conversation to its `ts`, server-counted duplicates
  are acks, and any rejection or non-200 makes the
  batch a transport failure (FR-011) with no advance —
  there is no mixed accepted/rejected state within a
  batch.

- **FR-010**: The state file at
  `~/.get-out/collector-state.json` (honoring `--config`)
  MUST be written atomically (write to temp file and
  rename) with mode 0600, and MUST be the single file
  keyed by conversation ID that records at minimum the
  greatest `ts` successfully emitted and, for each open
  thread, the `thread_ts` and greatest `latest_reply`
  observed. A run that found no new data MUST leave the
  file byte-equal.

- **FR-011**: If the tunnel cannot be opened or the
  ingest is unreachable (connection refused, timeout,
  HTTP 5xx), the command MUST NOT advance state for any
  unacked conversation, MUST report the transport
  failure, and MUST exit with the lap1-unreachable exit
  code so the next run resumes from the prior checkpoint.

- **FR-012**: The `collect` command MUST support `--full`
  which ignores the stored last-seen `ts` for every in-
  scope conversation and re-streams from oldest. Records
  already on lap1 are deduplicated by the ingest's dedup
  key; the archive MUST NOT hold duplicates after a full
  re-run. *(Amended by `openspec/changes/collect-since`
  FR-003: a conversation with a `collectSince` date is
  re-streamed from that date. This applies to FR-014
  too.)*

- **FR-013**: The `collect` command MUST support
  `--conversation <id>` which restricts the run to
  exactly one conversation ID. The ID MUST already be
  listed in `conversations.json`; an unknown ID MUST fail
  fast with a usage error without contacting Slack or the
  ingest, exiting with the invalid-args code.

- **FR-014**: `--full` and `--conversation` MUST compose:
  `get-out collect --full --conversation C1` re-streams
  C1 from oldest while leaving every other conversation's
  checkpoint untouched.

- **FR-015**: The command MUST expose a stable, documented
  set of exit codes that distinguish at minimum: success
  (0), bad flags or unknown conversation (2), missing
  scope or config (3), Slack auth/session expired (4),
  lap1/transport unreachable (5), and Ollama/classifier
  down (6). A run where at least one conversation
  succeeded but at least one other per-conversation error
  occurred MUST exit with partial-success (7). Exit code
  1 is reserved for unexpected errors. When failure
  classes coincide in one run the precedence is
  deterministic — auth (4) > transport (5) > classifier
  (6) > partial (7) > all-failed config/scope (3) —
  with the run-level error classified before per-
  conversation aggregation; a state-save failure maps
  to config/scope (3).

- **FR-016**: Authentication failures (credential
  extraction failure or Slack auth error at any point in
  the run) MUST abort the run globally: no further
  conversations are processed, the in-flight
  conversation's staged state is discarded, and no state
  file is written for an unacked batch. Already-acked
  batches from earlier in the same run stay durable, and
  so do the checkpoints saved for them
  (`openspec/changes/resumable-first-walks` FR-005).

- **FR-017**: The command MUST load `collector.stateDir`,
  `collector.ingestEndpoint`, and `collector.sshTarget`
  from `pkg/config` with the same validation already
  landed (https ingestEndpoint — http permitted for
  loopback hosts only — plus the sshTarget allow-list
  and stateDir traversal guard). On M1 the push
  endpoint is the SSH-forward loopback endpoint
  `http://127.0.0.1:<port>/ingest`: the local forward
  terminates as plain HTTP on loopback, and the
  endpoint URL's port (default 8765) drives both ends
  of the forward. An `https` endpoint value names the
  lap1-facing URL owned by the server-side #20
  `ServerConfig` validation and is accepted by the
  collector-side validation for forward compatibility.
  The `pkg/config` `validateIngestEndpoint` /
  `validateSSHTarget` functions are the single
  authoritative gate for these predicates — no other
  layer re-derives them (the CLI's port derivation reads
  the already-validated URL only).
  The loopback predicate is exact: an `http` endpoint
  is accepted only when the URL host is `127.0.0.1`,
  `::1`, or `localhost` (case-insensitive) — any other
  `http` host (including `0.0.0.0` and private ranges)
  fails config load. Negative acceptance criterion: a
  settings file whose `collector.ingestEndpoint` is
  `http://lap1.example.com/ingest` MUST fail fast with
  the config exit code (3) before any Slack or tunnel
  work. An unconfigured `ingestEndpoint` MUST fail fast
  with a config error naming the field before any Slack
  or tunnel work.

- **FR-018**: The command MUST be testable with a fake
  Slack client and a fake classifier (the `pkg/collector`
  and `pkg/redact` seams) and against a real local ingest
  server (httptest or temp archive root). Tests MUST cover
  at minimum: pagination across multiple cursors, thread
  inline fetch and late-reply re-check, redact and pass
  outcomes, fail-closed classifier error, transport
  failure with no state advance, and interrupted-push
  resume without duplicates.

- **FR-019**: When `collector.ingestEndpoint` is
  configured (the M1 path), the implementation MUST NOT
  write any local `raw/` tree — the prior
  `rawTreeEmitter` local-append path is retired on that
  path. M1's only durable artifact is
  `collector-state.json`; durable records live on lap1
  after the ingest ack. The   `rawTreeEmitter` remains
  solely as a test/pre-v2 seam for runs with no
  configured endpoint (T012, plan Testing Strategy) and
  MUST never execute on the configured-ingest path;
  it is exercised only below the CLI layer
  (pkg/collector tests). Retention is justified tech
  debt with an explicit removal criterion: delete
  `rawTreeEmitter` when the v2 archive reader lands
  (the local-raw reading path it exists to serve).
  *Superseded in part by
  `openspec/changes/collect-refuses-without-ingest-endpoint`
  (collect-push-required FR-001/FR-003): an absent
  `collector` section is refused like an empty endpoint,
  and `rawTreeEmitter` now lives only in `_test.go`
  files — no production path writes a local `raw/`
  tree.*

- **FR-020**: The system MUST treat all record content as
  untrusted data on every boundary — Slack JSON, raw
  fields, and ingest responses — and MUST NOT execute or
  shell-expand any field when building SSH commands;
  sshTarget allow-list validation is the injection guard.
  The allow-list accepts exactly the `[user@]host[:port]`
  shape — user and host segments non-empty and limited
  to `a-zA-Z0-9.-_`, port within 1-65535 (the landed
  `pkg/config` `validateSSHTarget` is the reference
  implementation). SSH commands MUST be constructed as
  `exec.Command` argument arrays — never a shell
  string — so no field can shell-expand. T001's test
  deliverable includes negative cases for injection
  strings in `collector.sshTarget`.

- **FR-021**: Errors, progress output, and logs MUST carry
  only conversation/record identifiers, counts, and file
  paths — never Slack tokens, Authorization headers, or
  raw record text. A failure that would otherwise
  include record content MUST name the record by
  identifier (conversation ID, `ts`, or dedup key)
  instead.

### Key Entities

- **Collector Run**: One invocation of `get-out collect`
  that loads scope, streams conversations, redacts, and
  pushes. It is bounded in memory (one page at a time)
  and suitable for 15-minute launchd scheduling.
- **Collection Scope**: The ordered, deduplicated set of
  conversation IDs read from `conversations.json`. The
  on-collector access-control boundary; only these IDs
  are ever requested from Slack.
- **Conversation State**: Per-conversation checkpoint in
  `collector-state.json`: greatest `ts` emitted and a
  map of open threads keyed by `thread_ts` to the
  greatest `latest_reply` observed, plus per-user
  `updated` timestamps for profile refresh.
- **Redacted MessageRecord**: A `pkg/rawrecord`
  `MessageRecord` that has passed through `pkg/redact`:
  sensitive messages carry a placeholder text and stripped
  raw; clean messages carry classifier provenance in the
  `redaction` block.
- **Ingest Batch**: The POST body for one `POST /ingest`:
  a bare JSON array of `MessageRecord` objects. The
  receiver reports accepted/duplicate/rejected and the
  collector advances state only for accepted records.
- **SSH Local Forward**: An `ssh -N -L
  <local>:127.0.0.1:<remote>` tunnel to lap1 built from
  `collector.sshTarget` and fleet keys. The collector
  opens it when absent and reuses it when present.
- **Exit Code**: The process exit status that launchd and
  alerting inspect: 0 success, 2 bad args, 3 config/
  scope, 4 auth, 5 transport, 6 classifier, 7 partial
  success, 1 unexpected.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: An end-to-end test against a local ingest
  server (temp archive root), using a fake Slack client
  that returns paginated history and threads and a fake
  classifier that marks one message per conversation as
  sensitive, completes a `collect` run and the ingest day
  files hold the expected number of records with the
  sensitive messages carrying the redaction placeholder
  and the clean messages carrying classifier provenance.
- **SC-002**: Replaying the identical run immediately
  with no new Slack activity emits zero new ingest lines,
  POSTs zero batches (or POSTs batches that the ingest
  reports as all duplicate), and leaves every affected
  day file byte-equal and the local state file byte-equal.
- **SC-003**: An interrupted push resumes without loss or
  duplicates: kill the ingest mid-batch or drop the
  tunnel before the ack, verify the state file did not
  advance for the interrupted conversations, restore the
  ingest, re-run the collector, and verify the archive
  holds every expected record exactly once.
- **SC-004**: `get-out collect --full` re-streams every
  in-scope conversation from oldest and the archive after
  the run holds no duplicate lines (ingest dedup counted
  the already-stored records as duplicate).
- **SC-005**: `get-out collect --conversation C1` with
  two conversations in scope contacts Slack only for C1
  and only C1's checkpoint is considered for advance; C2
  is never fetched.
- **SC-006**: Each of FR-015's eight exit-code classes is
  exercised by a dedicated test that asserts the process
  exit status: a successful run exits 0, unexpected errors
  exit 1, bad args / unknown conversation exits 2,
  config/scope failures — including non-loopback or
  unconfigured `ingestEndpoint` — exit 3, auth failure
  exits 4, lap1 unreachable exits 5, classifier down exits
  6, and partial success exits 7. A precedence test also
  asserts FR-015's deterministic ordering — auth 4 >
  transport 5 > classifier 6 > partial 7 > all-failed
  config/scope 3 — when multiple failure classes co-occur
  in one run.
- **SC-007**: The existing `pkg/collector`, `pkg/redact`,
  and `pkg/ingest` contracts are not broken: their unit
  tests still pass and the collector still bounds memory
  to one page plus one thread page at a time.

## Dependencies & Assumptions

### Dependencies

- **#21 (a306e77)** — `pkg/rawrecord` contract:
  `MessageRecord` shape, `RedactionInfo`, JSON Schema,
  `RecordPath`/`DayBucket`/`DedupKey`, `StripRaw`, and
  permission constants. This collector MUST conform to it.
- **#22** — Redaction pipeline: `pkg/redact` policy,
  `StripRaw` application, and classifier integration that
  this change invokes before emitting records.
- **#23** — Incremental streaming collector:
  `pkg/collector` streaming, thread inline fetch, late-
  reply re-check, user refresh, and state file layout.
- **#24** — Ingest receiver on lap1: the SSH-tunnel
  `POST` target that appends raw records with O_APPEND,
  fsync, per-file lock, and idempotent dedup.

### Assumptions

- The M1 collector host has a valid Chrome profile with a
  logged-in Slack session; credential extraction via CDP
  succeeds when the session is fresh.
- `conversations.json` is maintained by the user and
  lists Slack conversation IDs in the `^[A-Z0-9]+$`
  charset.
- Fleet SSH keys for lap1 are already provisioned on M1;
  provisioning itself is out of scope (fleet repo).
- The ingest receiver on lap1 is already deployed and
  listening on 127.0.0.1 behind the tunnel.
- The raw store is append-only on lap1; M1 never writes
  a local raw/ tree.
- Edits are infrequent; collecting edits as new
  revisions (same `ts`, newer `collected_at`) is
  sufficient.

### Out of Scope

- SQLite + FTS5 build from raw JSONL (issues #28/#29).
- MCP server and per-agent allowlists (issues #30–#32).
- Embeddings (issue #33).
- History backfill from dumps (issue #27 — separate
  from --full which re-streams current scope).
- Fleet key provisioning (jflowers/dotfiles fleet
  #135/#136 — keys are assumed present).
- Additional `doctor` wiring beyond what `collect` needs
  for exit codes (issue #26).

## References

- Slack API: `conversations.history`,
  `conversations.replies`, `users.info`
- Existing limiter: `pkg/slackapi/ratelimit.go`
- Credential path: `pkg/chrome` CDP extraction
- Record contract: `pkg/rawrecord` (issue #21, commit
  a306e77)
- Redaction seam: `pkg/redact` (`Classifier` interface,
  fail-closed, batch chunking)
- Ingest contract: `pkg/ingest` (POST /ingest bare
  array, O_APPEND+fsync, dedup, redaction guard)
- Collector contract: `pkg/collector` (streaming, state
  file, scope, Run semantics)
- Access control: `conversations.json` scope
- Architecture: epic jflowers/get-out#18
