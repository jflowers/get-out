# Feature Specification: One-Time Backfill of Full History

**Feature Branch**: `008-one-time-backfill-of-full-history-into-r`
**Created**: 2026-12-05
**Status**: Draft
**Input**: User description: "One-time backfill of full
history into raw JSONL — Run get-out collect --full
against all conversations.json entries with Granite
Guardian redaction, measure Ollama throughput on M1 for
~80K messages, choose batch size and pacing, record
per-conversation counts and compare with old export
index as sanity check. Do not import from Google Docs."
**Issue**: jflowers/get-out#27 (epic jflowers/get-out#18 —
get-out v2: Slack archive for AI agents)
**Depends On**: jflowers/get-out#25 (closed — delivered
as specs/007-get-out-collect-collect-redact-and-push)
**Change**: opsx/one-time-backfill-of-full-history-into-r

## Context and Scope

The v1 export covers 39 conversations, about 42K
messages and 37K thread replies from 2023-01 to
2026-08. That history lives in Google Docs and in a
local export-index.json on the collector machine. The
v2 archive is the raw/ JSONL tree on lap1, written only
by the append-only ingest receiver (pkg/ingest) and
read by future SQLite and MCP phases.

Issue #27 seeds raw/ by re-collecting the full Slack
history instead of importing the Docs export, which is
lossy and was collected without the v2 redaction
policy. Every message passes through the Granite
Guardian classifier (pkg/redact, pkg/ollama) at the
push boundary before it reaches lap1.

The prior milestone (specs/007, issue #25) delivered
get-out collect with --full and --conversation, an SSH
tunnel push path, and redaction at the push boundary.
Its pushingEmitter classifies and POSTs one record at a
time (batch-of-1). That design is correct for the
15-minute incremental cadence but infeasible for ~80K
messages: pkg/redact.Redactor already supports
multi-record batches (chunkSize 100 per Classify call,
30s classify timeout per batch) and
pkg/ollama.Guardian.Classify classifies a whole batch
in one Ollama generate call — the batch-of-1 emission
wastes that capability.

The backfill run itself is operator-executed on the M1
(Chrome/Slack via CDP, Ollama, SSH tunnel to lap1).
This change does not execute the 80K-message run. It
delivers the tooling, batching and pacing
controls, throughput calibration, verification, and
runbook that make the run possible and verifiable.

Scope boundary: issue #27 only. This change does not
pull in issue #26 (init/doctor/status role UX), fleet
SSH key provisioning (assumed present; this change adds
only probe-or-spawn tunnel use of existing keys), or
Phase 1+ work (SQLite build, MCP server, embeddings,
per-agent allowlists). The old export-index.json is the
sanity-check baseline; the removed pkg/exporter file
lives on the collector machine and is not part of this
repo.

## User Scenarios & Testing

### User Story 1 — Batch the Full-History Backfill (Priority: P1)

An operator on the M1 runs get-out collect --full to
seed raw/ with the full Slack history. The command
iterates every conversation listed in
conversations.json, streams history pages and inline
thread replies from Slack (including late-reply
re-check and user profiles), classifies every message
through Granite Guardian, redacts sensitive text, and
POSTs batches through the SSH tunnel to the lap1 ingest
receiver. State advances only after the ingest acks, so
an interrupted run resumes without loss or duplicates.

**Why this priority**: Without a batched push path the
80K-message backfill cannot complete in reasonable time
or cost. The batch-of-1 path would issue ~80K Ollama
generate calls instead of ~800 at chunkSize 100. This
story is the core value — raw/ cannot be seeded
without it, and downstream SQLite and MCP phases have
no data.

**Independent Test**: Can be tested by running
get-out collect --full against a small scope
(2–3 conversations) with a fake Ollama classifier that
counts Classify calls and asserts that one Classify call
covers many records, and that the ingest receives the
same records.

**Acceptance Scenarios**:

1. **Given** a configured M1 with conversations.json
   listing 3 conversations and a running Ollama and
   lap1 ingest, **When** the operator runs
   get-out collect --full, **Then** every message and
   thread reply in those conversations is collected
   from Slack, classified, redacted where flagged, and
   durably stored in raw/ on lap1 with no Google Docs
   import.

2. **Given** the batch path is active, **When** 200
   messages are collected in one push cycle, **Then**
   the classifier is invoked at most 2 times for that
   cycle (chunkSize 100) instead of 200 times, and the
   ingest receives batched POSTs whose records carry
   redaction provenance.

3. **Given** the backfill is interrupted mid-run
   (process killed or network lost), **When** the
   operator re-runs get-out collect --full, **Then**
   no duplicate records appear in raw/ and collection
   resumes from the last ack-gated checkpoint.

---

### User Story 2 — Calibrate Ollama Throughput on M1 (Priority: P1)

The operator needs to know how fast Granite Guardian
classifies on the M1 before committing to an 80K run.
The system provides a calibration harness that measures
Ollama throughput at several batch sizes, reports
messages per second and per-batch latency, and records
the chosen batch size and pacing that the backfill
will use.

**Why this priority**: Batch size and pacing chosen
without measurement risk timeout, OOM, or multi-hour
runs. Calibration turns the 80K estimate into a
grounded duration and informs the defaults the
backfill ships with.

**Independent Test**: Can be tested by running the
calibration command against a live or stub Ollama with
synthetic messages and asserting it outputs a
throughput table and a recommended batch size without
touching raw/ or Slack.

**Acceptance Scenarios**:

1. **Given** Ollama is running on the M1 with the
   granite-guardian:8b model, **When** the operator
   runs the throughput calibration, **Then** the system
   reports for each tested batch size the messages per
   second, p50/p95 latency, and classification error
   rate, and recommends one batch size and pacing.

2. **Given** the calibration produced a recommendation,
   **When** the operator runs the backfill without
   explicit batch flags, **Then** the chosen defaults
   are used and logged at run start.

---

### User Story 3 — Verify Counts Against Old Export Index (Priority: P2)

After the backfill, the operator needs confidence that
raw/ holds the expected history. The system records
per-conversation counts (messages, thread replies, user
snapshots, redacted vs clean) and compares them with
the old export-index.json baseline (per-conversation
message_count and last_message_ts, plus per-thread and
daily-doc counts where present) as a sanity check.

**Why this priority**: The backfill is one-time and
irreversible in effect — raw/ is append-only with
content-hash dedup, but missing history would not be
obvious. A per-conversation count comparison surfaces
gaps early without requiring manual spot checks.

**Independent Test**: Can be tested by feeding a
synthetic raw/ census and a synthetic export-index.json
into the verification command and asserting it emits a
per-conversation diff report with pass or flag per
conversation.

**Acceptance Scenarios**:

1. **Given** a completed backfill and the collector
   machine's export-index.json, **When** the operator
   runs the verification, **Then** the system reports
   for each conversation the backfill count, the old
   index count, the delta, and whether the delta is
   within the expected tolerance (new messages since
   2026-08 are expected to increase counts).

2. **Given** a conversation was archived or deleted in
   Slack since the old export, **When** verification
   runs, **Then** the report flags the shortfall with
   its reason instead of failing the whole verification.

---

### User Story 4 — Resume and Observe a Long Run (Priority: P2)

The 80K-message backfill is a long-running operation
(hours, not minutes). The operator needs progress
visibility and safe resumption: per-conversation
progress, per-batch ack accounting, and a checkpoint
that survives interruption.

**Why this priority**: A long run that fails silently
or cannot resume forces a full restart, wasting hours
and risking Slack rate-limit bans. Resumability and
observability make the one-time run operable.

**Independent Test**: Can be tested by interrupting a
backfill mid-conversation (SIGINT or killed tunnel)
and asserting the next run resumes from the last ack,
prints progress since start, and exits with the
correct exit code for partial success.

**Acceptance Scenarios**:

1. **Given** a backfill is in progress over 39
   conversations, **When** the operator watches stdout,
   **Then** each conversation and each batch logs its
   progress (messages collected, classified, accepted,
   duplicate) without leaking message text.

2. **Given** the ingest or tunnel is unreachable
   mid-run, **When** the push fails, **Then** the
   system surfaces a transport error with exit code 5,
   does not advance the checkpoint, and the next run
   re-collects the failed batch.

3. **Given** Ollama is down mid-run, **When**
   classification fails, **Then** the system surfaces a
   classifier-down error with exit code 6, does not
   POST unredacted records, and the next run retries
   the failed batch.

---

### Edge Cases

- Ollama returns an unknown category label — the batch
  fails closed, surface the permanent error, and
  not POST any record from that batch.
- Slack rate limiting (429) during history or replies —
  the shared rate limiter retries with backoff; on
  exhaustion the conversation fails isolated and the
  run continues with remaining conversations except for
  auth failures which abort the run.
- Deleted parent between history and thread fetch —
  the thread is skipped as a no-op per existing
  collector semantics; no error and no state advance
  for that thread.
- Very large threads (thousands of replies) —
  pagination remain bounded-memory (one history
  page plus one thread page resident).
- export-index.json missing or corrupt — verification
  report that the baseline is unavailable and
  still emit the raw/ census; it NOT fail the
  backfill.
- Batch size larger than Ollama context window —
  calibration detect elevated error rate or timeout
  and recommend a smaller batch size.
- Operator interrupts with SIGINT/SIGTERM — the run
  stops at the next batch boundary (the emitter
  checks ctx.Err() between RedactBatch and PostBatch,
  never mid-batch, per research §7) and leaves the
  checkpoint at its last ack-gated value; the
  un-acked in-flight batch is re-collected on the
  next run.
- Ingest returns HTTP 413 (request body too large)
  for a batch — the batch fails as a transport error
  (exit 5), staging is not promoted, and the operator
  re-runs with a smaller `--ingest-batch-size`
  (within the 1–500 bound of FR-003); re-collected
  records are deduplicated by the ingest's
  content-hash, so no duplicates result.
- A single record exceeds the ingest 1 MiB request
  limit (413 persists even at `--ingest-batch-size 1`
  — rare: raw payload with large objects/reactions)
  — the collector MUST NOT retry indefinitely or
  silently skip: the batch fails as a transport error
  (exit 5) whose message names the conversation and
  the record's DedupKey; other conversations are
  unaffected (per-conversation checkpoint), and the
  operator investigates or excludes that conversation
  before re-running.
- Disk full (ENOSPC) on lap1 during an ingest append —
  the ingest receiver fails the batch and the
  collector surfaces it as a transport error (exit 5)
  with no state advance; raw/ stays append-only
  consistent (per-file lock, atomic append), the
  operator frees space and re-runs, and the failed
  batch is re-collected and retried.
- Per-batch checkpoint Save fails after an acked batch
  (ENOSPC, permission denied, I/O error on the
  collector machine) — the batch is treated as failed
  despite the ingest ack: staging is discarded, the
  checkpoint is not advanced, and the run aborts with
  exit 1 and a `checkpoint save failed` error naming
  the cause; on re-run the batch is re-collected and
  re-POSTed, and ingest content-hash dedup absorbs
  the duplicate POST.

## Requirements

### Functional Requirements

- **FR-001**: System MUST provide a batched push path
  for get-out collect --full that classifies and POSTs
  multiple MessageRecord values per ingest batch
  instead of one record per POST. The batch-of-1 path
  MAY remain for incremental cadence but MUST NOT be
  the backfill path.

- **FR-002**: System MUST classify every collected
  message through the Granite Guardian pipeline at the
  push boundary before POSTing. The classifier MUST be
  invoked once per Redactor chunk (chunkSize texts per
  Classify call), not once per message. Unredacted
  POST on classification failure MUST NOT occur.

- **FR-003**: System MUST expose a configurable
  redaction batch size (number of texts per Classify
  call) and a configurable ingest POST batch size
  (number of records per POST /ingest call). Both
  MUST have final defaults derived from M1
  calibration (interim shipped constants permitted
  until the first calibration, per FR-005). Values
  MUST be positive and bounded to the inclusive
  range 1–500: the ingest handler reads at most
  1 MiB per request and records carrying raw
  objects and reactions can be large, so 500 caps
  the bare-array POST body below the handler limit
  (larger bodies risk HTTP 413) and keeps a
  rejected batch debuggable. Zero, negative, or
  greater-than-500 values MUST be rejected with a
  clear error.

- **FR-004**: System MUST provide a throughput
  calibration harness that measures Ollama
  classification throughput on the M1 at multiple
  batch sizes and reports messages per second, per
  batch latency (p50/p95), and error rate per size.
  The harness MUST NOT write to raw/ or advance
  checkpoint state.

- **FR-005**: System MUST record the chosen batch size
  and pacing defaults produced by calibration in a
  durable, auditable place (config file, runbook, or
  calibration output) and the backfill MUST use those
  defaults when no explicit flags are given. The
  defaults MUST be logged at run start. Until the
  first M1 calibration has run, the shipped defaults
  are interim constants and the run-start log MUST
  label them `interim (uncalibrated)`; the operator
  MUST run the calibration harness (FR-004) before
  the 80K backfill, and the runbook MUST record the
  calibrated values as the durable defaults
  thereafter.

- **FR-006**: System MUST record per-conversation
  counts for every collect run: pages streamed,
  messages emitted, thread replies emitted, user
  snapshots emitted, redacted vs clean counts, and
  ingest accepted/duplicate/rejected per batch. The
  counts MUST be printed to stdout in the existing
  collect summary format plus any new batch fields,
  and MUST be machine-readable for verification.

- **FR-007**: System MUST provide a verification
  command or mode that reads raw/ (or the ingest
  census) and the collector machine's
  export-index.json, and emits a per-conversation
  comparison report with backfill count, old index
  count, delta, and a pass or flag per conversation.
  The report MUST tolerate new messages since 2026-08
  (higher counts are expected) and MUST explain
  shortfalls where Slack no longer serves the history.

- **FR-008**: System MUST advance
  collector-state.json only after the ingest receiver
  acks a batch as durable (accepted or duplicate,
  zero rejected, accounting matches batch length). A
  failed or rejected batch MUST NOT advance the
  checkpoint. An empty re-run MUST leave the state
  file byte-equal.

- **FR-009**: System MUST support resumption after
  interruption at batch granularity: a batch that was
  not acked MUST be re-collected and re-POSTed on the
  next run. A batch that was acked MUST NOT be
  re-collected on incremental runs (oldest from
  checkpoint) and, on --full re-runs, MUST be
  deduplicated by the ingest's content-hash dedup
  without creating duplicates.

- **FR-010**: System MUST NOT import from Google Docs
  or any other lossy export. The only Slack history
  source for the backfill MUST be the Slack API via
  the authenticated CDP/browser session. Docs-related
  code paths, if any remain, MUST NOT be invoked by
  the backfill.

- **FR-011**: System MUST surface distinct exit codes
  per the existing collect contract: 0 success, 2 bad
  args, 3 config/scope error, 4 auth failure, 5
  transport/tunnel failure, 6 classifier down, 7
  partial success, 1 unexpected. A backfill that hits
  classifier-down or transport mid-run MUST exit with
  the corresponding code and preserve the checkpoint
  for resume.

- **FR-012**: System MUST reuse or probe the SSH local
  forward to lap1 before POSTing, per the existing
  tunnel manager (probe-or-spawn ssh -N -L). The
  backfill MUST NOT open a new tunnel per batch and
  MUST NOT POST directly to the remote HTTPS endpoint
  outside the tunnel.

- **FR-013**: System MUST log progress during the
  backfill at conversation and batch granularity
  without leaking message text or raw JSON. Each
  batch log line MUST include conversation ID, batch
  index, batch size, classification latency, and
  ingest result (accepted/duplicate/rejected).

- **FR-014**: System MUST document the backfill
  procedure in a runbook (quickstart.md or equivalent)
  covering prerequisites (Chrome session, Ollama
  model, SSH keys, lap1 ingest running), calibration
  steps, the exact collect --full invocation, expected
  duration from calibration, resume procedure, and
  verification steps. The runbook MUST be runnable by
  the operator without code changes.

- **FR-015**: System MUST preserve the existing
  incremental collect contract: a non---full run MUST
  continue to honor last_seen_ts, emit only new
  messages, leave state byte-equal when empty, and
  remain usable on the 15-minute launchd cadence. The
  batched path MUST NOT regress incremental throughput
  or memory bounds (one history page plus one thread
  page resident).

### Key Entities

- **Backfill Run**: One operator-invoked execution of
  get-out collect --full over the full
  conversations.json scope. Attributes: start time,
  end time, scope IDs, total messages, total thread
  replies, redacted vs clean counts, per-conversation
  results, exit code. Its checkpoint is
  collector-state.json keyed by conversation ID with
  last_seen_ts and per-thread latest_reply.

- **Conversation Scope**: The set of conversation IDs
  listed in conversations.json with export enabled.
  The backfill scope is exactly this set; discovery
  via conversations.list is out of scope and the
  collector does not enumerate beyond it.

- **Message Batch**: A contiguous group of
  MessageRecord values collected from Slack, classified
  together in Redactor chunks of chunkSize texts per
  Ollama generate call, and POSTed together as a bare
  JSON array to POST /ingest. Attributes: batch size,
  chunkSize, classification latency, ingest result.

- **Throughput Sample**: One measurement point from
  calibration at a given batch size. Attributes: batch
  size, messages per second, p50 latency, p95 latency,
  error rate, Ollama endpoint and model.

- **Verification Report**: Per-conversation comparison
  between the raw/ census and the old
  export-index.json baseline. Attributes: conversation
  ID, backfill count, old index message_count and
  last_message_ts, delta, pass or flag with reason.

- **Export Index Baseline**: The collector machine's
  export-index.json file with per-conversation
  message_count, last_message_ts, and per-thread or
  daily-doc counts. It is the sanity-check baseline
  named in the issue and is not part of this repo;
  the verification handles its absence gracefully.

## Success Criteria

### Measurable Outcomes

- **SC-001**: Operator can run get-out collect --full
  over the full 39-conversation scope and have every
  message and thread reply durably stored in raw/ on
  lap1, with every record carrying redaction
  provenance, without any Google Docs import.

- **SC-002**: Batched classification issues at most
  one classification batch per chunkSize messages
  (default chunkSize 100). For 80K messages the total
  batches are at most 800 plus retries, not 80K, and
  the ingest receives at most one POST per configured
  POST batch size.

- **SC-003**: Calibration harness reports
  classification throughput on the M1 at three or more
  batch sizes
  with messages per second and p50/p95 latency per
  size, and records a recommended batch size and
  pacing that the backfill uses by default.

- **SC-004**: Backfill run completes within the
  duration predicted by calibration plus 20 percent
  tolerance, excluding Slack rate-limit backoff time.
  The operator can estimate duration before starting
  from calibration output alone.

- **SC-005**: Verification report covers all 39
  conversations with backfill count, old index count,
  delta, and pass or flag per conversation. No
  conversation is missing from the report when both
  raw/ and the baseline are present.

- **SC-006**: Interrupted backfill resumes from the
  last ack-gated checkpoint with no duplicates in raw/
  and no lost messages on re-run. An empty re-run
  after a successful backfill leaves
  collector-state.json byte-equal and emits zero
  records.

- **SC-007**: Long-run progress is observable: the
  operator can determine from stdout which
  conversation and batch the run is on, how many
  messages have been accepted, and whether the run is
  making forward progress without inspecting raw/.

## Assumptions & Dependencies

- Ollama is installed on the M1 with the
  granite-guardian:8b model available; the calibration
  and backfill will fail with exit code 6 if it is
  not. Model download is not part of this change.
- SSH keys for the lap1 tunnel are already
  provisioned on the M1; this change adds only the
  probe-or-spawn use of existing keys, not key
  creation or distribution.
- Chrome is running with a dedicated profile at
  ~/.get-out/chrome-data/ and the Slack session is
  authenticated; Slack credentials are extracted via
  CDP before any collection, per specs/007.
- The old export-index.json lives on the collector
  machine at a path outside this repo; verification
  reads it from a configurable path and degrades
  gracefully if absent.
- The lap1 ingest receiver (pkg/ingest, #24) is
  running on 127.0.0.1:8765 and is reachable through
  the SSH tunnel; its append-only, per-file-locked,
  O_APPEND+fsync, dedup, and redaction-guard contracts
  are owned by #24 and not redefined here.
- The 80K message count (42K messages plus 37K thread
  replies from 2023-01 to 2026-08) is an estimate from
  the old export; actual Slack counts may be higher
  due to messages since 2026-08 or lower due to
  deletions and archivals.

## Out of Scope

- Executing the 80K-message backfill run itself; this
  change delivers the tooling and runbook that make
  the operator-executed run possible and verifiable.
- Google Docs import — explicitly excluded by the
  issue as lossy and unredacted relative to v2 policy.
- Issue #26 (init/doctor/status role UX for M1 vs
  lap1) and any status display changes beyond the
  collect progress already specified.
- Phase 1+ work: SQLite build, MCP server, embeddings,
  per-agent allowlists, fleet SSH key provisioning
  automation, or get-out serve.
- Re-collecting from Slack history that is no longer
  served (deleted workspaces, expired retention) —
  verification flags these; recovery is out of scope.

## Documentation Impact

- **README.md** — new `calibrate` and `verify`
  commands, `collect` batch flags
  (`--redact-batch-size`, `--ingest-batch-size`),
  and the unchanged exit-code table with batch
  error mapping (task T058).
- **AGENTS.md** — Active Technologies delta entry,
  Project Structure additions (`pkg/batch`,
  `internal/cli/calibrate.go`, `internal/cli/verify.go`),
  and a single consolidated Recent Changes entry
  (task T059).
- **config/settings.json.example** — note on
  calibration-derived batch defaults and where they
  are recorded (task T060).
- **quickstart.md** — the FR-014 runbook (this
  feature's own artifact; no separate docs tree).
- **unbound-force/website** — new CLI commands and
  flags are user-facing: a tracking issue MUST be
  filed per the Website Documentation Gate before
  the implementing PR merges (task T065).
- No other documentation surfaces change; spec
  artifacts are internal planning documents and are
  exempt from the website gate.

## References

- Issue: jflowers/get-out#27 (this spec)
- Epic: jflowers/get-out#18 — get-out v2: Slack archive
  for AI agents
- Depends on: jflowers/get-out#25 — specs/
  007-get-out-collect-collect-redact-and-push
  (pushingEmitter batch-of-1, SSH tunnel, ack-gated
  state, exit codes)
- Redaction: message-redaction plan (pkg/redact,
  pkg/ollama, pkg/rawrecord — chunkSize 100, 30s
  classify timeout per batch, ValidCategories,
  ErrInvalidCategory, StripRaw, ContentHash)
- Raw record: rawrecord contract at version 1
  (MessageRecord, Validate, RecordPath, DayBucket,
  DedupKey via content_sha256, FilePerm 0600, DirPerm
  0700)
- Ingest: pkg/ingest — POST /ingest bare JSON array,
  accepted/duplicate/rejected accounting, dedup,
  O_APPEND+fsync, per-file lock, redaction guard
- Old baseline: export-index.json on collector machine
  (per-conversation message_count, last_message_ts,
  per-thread and daily-doc counts; pkg/exporter removed
  in #19)
