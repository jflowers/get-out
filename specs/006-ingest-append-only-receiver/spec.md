# Feature Specification: Ingest Append-Only Receiver

**Feature Branch**: `006-ingest-append-only-receiver`  
**Created**: 2026-12-04  
**Status**: Draft  
**Input**: User description: "pkg/ingest + get-out ingest:
  append-only receiver on lap1 — HTTP server bound to
  127.0.0.1, batch ingestion with validation, per-file
  locking, idempotent dedup, redaction guard, and
  append-only integrity. Closes #24, epic #18 (get-out
  v2: Slack archive for AI agents)."
**Issue**: jflowers/get-out#24
  (epic #18 — get-out v2: Slack archive for AI agents)  
**Change Type**: Speckit — strategic slice (first writer to the archive)

## Context and Scope

This spec covers ONLY issue #24 — the ingest receiver on
lap1, the archive host. The receiver is the sole writer to
`raw/` and accepts batches from a collector that reaches it
through an SSH tunnel. No port is exposed on the LAN.

Out of scope for this change (epic siblings #20–#23,
#25–#27): collector, pusher, SQLite build, history
backfill, and any additional `doctor` wiring beyond the
health endpoint this change provides (FR-017 mandates
`GET /healthz`; `GET /metrics` remains optional). The PR
for this spec targets `main` and threads `Closes #24`.

The record contract is owned by `pkg/rawrecord` (issue
#21, closed): `MessageRecord`, `Validate` /
`ValidateBytes`, `RecordPath` / `DayBucket`, `DedupKey`,
`FilePerm` (0600) / `DirPerm` (0700), and the torn-write
rules. This spec consumes that contract and MUST NOT
redefine it. The batch envelope shape — how records are
wrapped in the POST body — is decided here as the
contract with the future collector.

## User Scenarios & Testing *(mandatory)*

### User Story 1 — Collector Delivers Batch to Archive (Priority: P1)

A collector running on a separate host has gathered and
classified a batch of Slack message records. It opens an
SSH tunnel to lap1 and POSTs the batch to the ingest
receiver. The receiver validates every record, appends
valid new records to the correct daily files under
`raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`, and
returns counts of accepted, duplicate, and rejected
records so the collector can confirm delivery.

**Why this priority**: This is the only write path to the
archive. Without it no records land on lap1, and the
entire v2 pipeline (SQLite, MCP, backfill) has nothing to
read.

**Independent Test**: Can be fully tested by starting the
receiver with a temp archive root, POSTing a batch of two
valid records for the same UTC day, and verifying that
the day file contains exactly two newline-terminated
lines, each validating against the rawrecord schema, at
the path derived by `RecordPath`.

**Acceptance Scenarios**:

1. **Given** the receiver is listening on `127.0.0.1`
   with an empty archive root, **When** a client POSTs
   a JSON array of two valid `MessageRecord` objects
   whose `ts` values fall on `2026-12-04 UTC`, **Then**
   the receiver responds with HTTP 200 and a body
   reporting `accepted: 2, duplicate: 0, rejected: 0`,
   and the file
   `raw/{team}/{conversation}/2026/12/04.jsonl` exists
   with exactly two lines, each passing
   `rawrecord.ValidateBytes`.

2. **Given** a batch contains records spanning two UTC
   days (one with `ts` on `2026-12-04`, one on
   `2026-12-05`), **When** the batch is POSTed, **Then**
   the receiver appends each record to its correct day
   file derived from `DayBucket(ts)` and reports
   `accepted: 2` with no cross-day misplacement.

3. **Given** the receiver is running, **When** a client
   requests `GET /healthz` (if implemented), **Then** the
   response is HTTP 200 with a JSON body indicating
   liveness; the health endpoint MUST NOT require
   authentication and MUST NOT expose record contents.

4. **Given** the receiver is configured with archive
   root `/data/archive`, **When** a record with
   `team_id: "T123"` and `ts` on `2026-12-04` is
   accepted, **Then** the file is created as
   `raw/T123/C456/2026/12/04.jsonl` with mode 0600 and
   every directory on the path with mode 0700.

---

### User Story 2 — Idempotent Replay Protects Archive (Priority: P1)

A network retry or an operator re-runs the collector for
the same time window. The collector POSTs a batch that
was already accepted. The receiver recognizes every
record by its dedup key and writes nothing new, reporting
the batch as duplicates. Existing lines are never
rewritten, reordered, or truncated — the file only grows.

**Why this priority**: Idempotency makes retries safe and
is an explicit acceptance criterion: replaying the same
batch twice MUST write nothing the second time, and the
archive MUST be provably append-only.

**Independent Test**: Can be fully tested by POSTing the
same batch of three valid records twice and verifying
that the second response reports `accepted: 0,
duplicate: 3, rejected: 0`, that the day file length is
unchanged after the second POST, and that the byte
prefix of the file is identical before and after the
replay.

**Acceptance Scenarios**:

1. **Given** a day file already contains records A and
   B, **When** a batch containing A, B, and new record
   C is POSTed, **Then** the receiver reports
   `accepted: 1, duplicate: 2, rejected: 0` and appends
   only C, preserving the prior lines byte-for-byte.

2. **Given** a batch of two identical records is POSTed
   (same `conversation_id`, `ts`, `content_sha256`), and
   then the same batch is POSTed again, **When** the
   second POST completes, **Then** the day file size in
   bytes is unchanged and the response reports
   `accepted: 0, duplicate: 2`.

3. **Given** a batch contains two records with the same
   dedup key within the batch itself, **When** the batch
   is processed, **Then** the receiver accepts the first
   occurrence and counts the second as `duplicate` in
   the same response, writing only one line for that key.

4. **Given** a day file holds N bytes before a POST,
   **When** any batch that is fully duplicate or fully
   rejected is processed, **Then** the file still holds
   exactly N bytes and its existing content is
   byte-identical to its pre-request content.

---

### User Story 3 — Guard Against Unfiltered Collector (Priority: P2)

A collector bug or misconfiguration skips the redaction
pipeline and sends records that never passed a classifier.
The receiver rejects every such record — even if the
record otherwise validates — and never writes it to
`raw/`. Records that did pass classification (including
unredacted ones that carry classifier proof) are accepted
normally. Malformed, oversized, or path-traversal
attempts are rejected and counted as `rejected` with
per-record reasons.

**Why this priority**: This is the safety net that keeps
unfiltered content out of the archive. Without it a
broken collector could silently archive sensitive text.

**Independent Test**: Can be fully tested by POSTing a
batch that mixes (a) a valid classified unredacted record
(`redaction.redacted: false` with classifier metadata),
(b) an unclassified record (`redacted: false` with empty
classifier), (c) a record with invalid schema version,
and (d) a record with illegal `team_id`; verification
checks that only (a) is accepted and the response lists
specific rejection reasons for (b)–(d).

**Acceptance Scenarios**:

1. **Given** a record carries `redaction.redacted:
   false`, `redaction.categories: []`,
   `redaction.classifier: "granite-guardian:8b"`, and
   `redaction.classified_at: "2026-12-04T10:00:00Z"`,
   **When** it is POSTed, **Then** the receiver accepts
   it (`accepted` increments) and appends it.

2. **Given** a record carries `redaction.redacted:
   false` but `redaction.classifier` is the empty string
   or `redaction.classified_at` is missing or not an
   RFC 3339 timestamp, **When** it is POSTed, **Then**
   the receiver rejects it, increments `rejected`, does
   not write it, and the per-record error identifies
   `missing classifier metadata`.

3. **Given** a record carries `schema_version: 2` or any
   value other than `1`, **When** it is POSTed, **Then**
   the receiver rejects it via `rawrecord.Validate`
   failure and does not write it.

4. **Given** a batch body exceeds the configured max
   request size, **When** it is POSTed, **Then** the
   receiver responds with HTTP 413, writes nothing, and
   the response body explains the size limit.

5. **Given** a record carries `team_id: "../../etc"`
   or any value failing `^[A-Z0-9]+$`, **When** it is
   POSTed, **Then** the receiver rejects it (path
   derivation would fail `ErrInvalidID`) and no file is
   created outside `raw/`.

---

### User Story 4 — Concurrent Writers (Priority: P2)

Two collector instances (or parallel upload workers) POST
batches that both contain records for the same UTC day at
the same time. The receiver serializes access to that day
file so lines never interleave mid-record, and every line
remains a valid, newline-terminated JSON object.

**Why this priority**: Concurrent appends are expected in
normal operation. Interleaved lines would break the
JSONL invariant and force manual archive repair — this
story carries the spec's concurrency acceptance criterion.

**Independent Test**: Can be fully tested by launching N
parallel clients (for example, 20) that each POST a
distinct valid record for the same day file and
verifying that the resulting day file contains exactly N
lines, each line parses as JSON and passes
`rawrecord.ValidateBytes`, and no line contains bytes
from two records interleaved.

**Acceptance Scenarios**:

1. **Given** the receiver is running and 10 clients
   concurrently POST batches targeting the same day file,
   **When** all requests complete, **Then** the day file
   contains exactly the sum of unique accepted records
   with no torn or interleaved lines.

2. **Given** a concurrent POST is in progress holding
   the per-file lock, **When** a second POST for the
   same file arrives, **Then** it waits for the lock
   rather than interleaving bytes or failing spuriously;
   both requests eventually succeed with correct counts.

3. **Given** two concurrent POSTs target different day
   files (different `team_id`, `conversation_id`, or
   UTC day), **When** they run in parallel, **Then** they
   do not block each other — per-file granularity, not
   global.

---

### Edge Cases

- What happens when the POST body is not a JSON array
  (`{}`, `42`, `null`, or invalid JSON)? The receiver
  MUST respond with HTTP 400, write nothing, and report
  the parse error.
- What happens when the array contains a non-object
  element (number, string, `null`)? That element is a
  per-record rejection, not an envelope error: the
  response is HTTP 200 with the element counted in
  `rejected` and a per-record error at its index,
  consistent with any other record failing validation.

- What happens when a batch contains a mix of valid,
  duplicate, and rejected records? The receiver MUST
  process the batch record by record in request order:
  valid new records are appended, duplicates are
  skipped and counted as `duplicate`, rejected records
  are skipped and counted as `rejected` with a
  per-record error; the response reports all three
  counts and the overall HTTP status is 200 (partial
  success is not an HTTP error).

- What happens when a record's JSON is valid but fails
  `rawrecord.ValidateBytes` (wrong `schema_version`,
  `team_id` pattern violation, `content_sha256` shape
  mismatch, missing required keys, `redacted: false`
  with non-empty `categories`)? The receiver MUST reject
  that record, not write it, and include the validation
  error in the per-record errors.

- What happens when a record has `redaction.redacted:
  true` but `categories` is empty or `classifier`
  metadata is absent? The receiver MUST accept it —
  the redaction guard applies only to `redacted:
  false` records; `redacted: true` records are already
  filtered content. The schema's `minLength` and
  `format` checks still apply and are enforced by
  `ValidateBytes`.

- What happens when the request body is empty (zero
  bytes) or `[]`? An empty array MUST be treated as a
  valid batch of zero records with `accepted: 0,
  duplicate: 0, rejected: 0` and HTTP 200. An empty
  body (no JSON) MUST be rejected with HTTP 400.

- What happens when `Content-Type` is missing or not
  `application/json`? The receiver MUST still attempt
  to parse the body as JSON and succeed if it is valid;
  it MUST NOT reject solely on `Content-Type`. No
  warning behavior is contracted for this case — the
  API contract documents `Content-Type` as advisory
  only.

- What happens when `collector_host` or `collected_at`
  are missing or malformed? `ValidateBytes` already
  checks `collected_at` is RFC 3339 date-time and the
  full key set is present; the receiver MUST reject
  such records as `rejected`.

- What happens when the archive disk is full or the
  file cannot be fsync'd? The receiver MUST return HTTP
  500 for that batch, not report `accepted` for records
  that failed to durably persist. A batch spanning
  multiple day files may partially persist: files whose
  write+fsync completed before the failure keep their
  durable records (append-only — no rollback), and the
  500 response body MUST report per-file durable
  progress — `durable` counts this request's records
  fsync'd in that file, not total file lines — and MUST
  NOT carry `accepted` counts (a 500 never claims
  acceptance). The batch is safe to retry: dedup keys
  make already-durable records `duplicate` on replay,
  so the collector can blindly re-POST the batch. Any
  partially written line MUST be detectable as a final
  invalid line per the rawrecord torn-write contract.

- What happens when the day file already contains a torn
  final line from a prior crash? The receiver MUST
  treat that line as not present for dedup purposes —
  readers skip a final line that fails `ValidateBytes`,
  so a torn line cannot mask a duplicate — and MUST
  append new records after it without truncating the
  file (readers will continue to skip the torn line
  until the next successful read compacts or ignores
  it per rawrecord's reader contract).

- What happens when a record's `ts` falls exactly on a
  UTC midnight boundary (for example `1701388800.0001`)?
  The receiver MUST bucket via `DayBucket(ts)` in UTC,
  never local time, so the UTC day is deterministic
  across collector and archive hosts.

- What happens when the POST body contains duplicate
  dedup keys within itself and also duplicates of
  already-stored records? The receiver MUST deduplicate
  within the batch first, writing each distinct key at
  most once per request, then deduplicate against
  on-disk state before appending.

- What happens when the client disconnects mid-body or
  the request is truncated? The receiver MUST treat the
  body as invalid JSON, respond with HTTP 400 (or close
  the connection if the client is gone), and write
  nothing for that request.

- What happens when the ingest process receives SIGTERM
  while holding a per-file lock and mid-fsync? The
  receiver MUST drain: in-flight appends complete their
  write+fsync within the bounded grace period before
  exit (FR-016). The torn-write invariant is the
  crash-safety net — not an alternative to draining —
  and covers the case where the process dies mid-fsync
  despite the grace period: a partially written final
  line is detectable because it fails
  `ValidateBytes`, so no corruption is silently
  committed.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: The system MUST provide an HTTP server
  launched as `get-out ingest` that listens ONLY on the
  loopback interface (`127.0.0.1`). It MUST NOT bind
  `0.0.0.0`, `::`, or any LAN-reachable address, and a
  configured address that is not loopback MUST be
  rejected at startup with an error.

- **FR-002**: The HTTP server MUST expose `POST /ingest`
  as the ingest endpoint that accepts a batch of records
  whose body is a JSON array of record objects. The
  body MUST be parsed as exactly one JSON value of
  array type; trailing data after the array MUST be
  rejected with HTTP 400. An empty array `[]` MUST be
  accepted as a zero-record batch.

- **FR-003**: For every element of the batch array, the
  system MUST validate the element's serialized form with
  `rawrecord.ValidateBytes`. The system MUST accept only
  `schema_version: 1` records; any other value MUST be
  rejected as `rejected` with a validation error.

- **FR-004**: For every record where
  `redaction.redacted == false`, the system MUST perform
  the classifier guard beyond `rawrecord.ValidateBytes`:
  it MUST reject the record when any of
  (a) `redaction.classifier` is the empty string or
  whitespace-only,
  (b) `redaction.classified_at` is not a valid RFC 3339
  timestamp, or
  (c) `redaction.categories` is not empty.
  Conditions (a) and (b) duplicate the schema's
  `minLength: 1` and `format: date-time` rules, and (c)
  duplicates the schema's conditional `maxItems: 0` for
  `redacted: false`; ingest MUST enforce them explicitly
  so that an unfiltered collector (no classifier run) is
  rejected with a distinct `missing classifier metadata`
  reason even when the schema would also reject it.

- **FR-005**: The system MUST derive the destination
  path of each accepted record via
  `rawrecord.RecordPath` and the day bucket via
  `rawrecord.DayBucket(ts)`. It MUST NOT construct paths
  by string concatenation outside those helpers, and any
  record whose identifiers fail `^[A-Z0-9]+$` MUST be
  rejected as `rejected` (never written outside `raw/`).

- **FR-006**: The system MUST create parent directories
  with mode `0700` and day files with mode `0600` using
  `rawrecord.DirPerm` and `rawrecord.FilePerm`. Existing
  directories and files MUST NOT have their modes lowered
  on subsequent appends.

- **FR-007**: The system MUST append records to day
  files using a single `write(2)` with `O_APPEND`
  (via `os.OpenFile` with `O_APPEND|O_CREATE|O_WRONLY`)
  and a single trailing `\n` per line. Write-to-temp-
  and-rename MUST NOT be used for day files. Every
  appended line, including the final one of the file,
  MUST be terminated by `\n`.

- **FR-008**: The system MUST call `fsync` (or
  `file.Sync`) once per day file per request — after
  that request's last append to the file and before
  releasing the per-file lock — so data is durable on
  disk before the response reports `accepted`. A
  request appending to N distinct day files performs
  exactly N fsync calls (one per file); a request whose
  records are all duplicates or rejected performs zero.

- **FR-009**: The system MUST hold a per-day-file lock
  for the duration of the dedup scan, append, and
  fsync sequence for that file. The lock MUST be at
  per-file granularity — concurrent POSTs to disjoint
  day files MUST be able to proceed in parallel. A
  global (process-wide) lock does not satisfy this
  requirement.

- **FR-010**: The system MUST enforce idempotency via
  the dedup key `rawrecord.DedupKey(*MessageRecord)` —
  `(conversation_id, ts, content_sha256)`. Before
  appending, it MUST scan the target day file's existing
  lines (skipping any final line that fails
  `ValidateBytes` as a torn write) and treat any record
  whose dedup key already appears in that file as
  `duplicate` without appending it.

- **FR-011**: The system MUST process a batch in
  request-array order, handling each record exactly once
  per the following classification in a single response:
  `accepted` — valid new record appended;
  `duplicate` — valid record whose dedup key already
  exists (on disk or earlier in this batch);
  `rejected` — record failing `ValidateBytes` or the
  classifier guard (FR-004) or path derivation. The
  triple `(accepted + duplicate + rejected)` MUST equal
  the array length, and the response MUST include a
  per-record errors array identifying each rejected or
  duplicate record's index and reason.

- **FR-012**: Existing lines in a day file MUST never
  be modified, reordered, or removed by an ingest
  request. The file MUST only grow (or stay equal when
  all records are duplicates or rejected). The receiver
  MUST achieve this invariant by pure append — no read-
  modify-write of prior lines, no truncation, no
  compaction.

- **FR-013**: The system MUST enforce a bounded request
  body size on `POST /ingest`. The default limit MUST be
  `10 MiB` and MUST be configurable via a CLI flag (for
  example `--max-request-bytes`). A body exceeding the
  limit MUST be rejected with HTTP 413 and MUST write
  nothing.

- **FR-014**: The system MUST treat all record content
  (text, files, attachments, raw) as untrusted data.
  It MUST NOT execute, interpret, or shell-expand any
  field, MUST NOT use any field to construct shell
  commands, SQL, or template directives. Path
  derivation MUST be symlink-safe: the archive root is
  resolved to an absolute, symlink-free path once at
  startup, and before any directory creation or file
  open every component of the derived path MUST be
  checked with `lstat` and rejected if it is a symlink.
  A symlink planted at `raw/<team>/`,
  `raw/<team>/<conversation>/`, a date directory, or the
  day file itself MUST NOT redirect a write outside the
  archive root — the record is rejected instead. See
  data-model §6 for the enforcement procedure. Logging
  and error strings MUST NOT embed record content
  (text, raw, attachments): they carry only counts,
  array indices, schema JSON Pointers, per-record
  error codes, and dedup-key components
  (`conversation_id`, `ts`, `content_sha256`), which
  are non-sensitive identifiers — log files do not
  carry the 0600 permission guarantee of the archive.

- **FR-015**: The `get-out ingest` command MUST accept
  `--archive-root` designating the archive root under
  which `raw/` lives (default `~/.get-out`, the root
  `get-out init` creates; the raw tree is at
  `<archive-root>/raw/`), and `--addr` (default
  `127.0.0.1:8765`) for the listen address whose host
  component MUST be `127.0.0.1`. The resolved root MUST
  be an absolute, symlink-clean path: the receiver
  resolves the flag value via `filepath.Abs` +
  `filepath.EvalSymlinks` at startup and MUST fail fast
  on an empty or relative value, on a resolution
  failure, when the listen host is not loopback, or
  when the archive root is not writable.

  > **Superseded by:** `openspec/changes/ingest-ignores-server-datadir-and-server` — the unconditional `--archive-root` (`~/.get-out`) and `--addr` (`127.0.0.1:8765`) defaults documented above are superseded by that change's unified chains (FR-001 archive-root chain: flag > `server.dataDir` > `GET_OUT_ARCHIVE_ROOT` > default; FR-003 bind chain: flag > `server.ingestBind` > `ingest.DefaultAddr`). The path guards this FR defines (absolute, symlink-clean, loopback, writable) are unchanged.

- **FR-016**: On startup the system MUST log the
  listening address and archive root at info level, and
  MUST handle `SIGINT`/`SIGTERM` with graceful shutdown:
  stop accepting new connections, allow in-flight
  `POST /ingest` handlers to complete their
  write+fsync+unlock sequence, then exit. Connections
  drained beyond a short grace period MAY be closed.

- **FR-017**: The system MUST expose `GET /healthz`
  returning HTTP 200 with `{"status":"ok"}` when the
  receiver is ready to accept POSTs. This endpoint
  exists to support `get-out doctor` and external
  health checks; it MUST NOT require authentication.

- **FR-018**: The system MAY expose `GET /metrics` in
  Prometheus text exposition format with at least ingest
  counters for total batches, accepted, duplicate, and
  rejected records. Metrics are node_exporter-style and
  are not required for acceptance — an implementation
  without `GET /metrics` still satisfies this spec.

- **FR-019**: The `get-out` CLI root MUST register the
  `ingest` subcommand following the existing cobra
  pattern (`internal/cli/` with thin command layer and
  business logic under `pkg/ingest` or `internal/` per
  the Go convention pack). The business logic MUST be
  testable without opening a real network listener.

- **FR-020**: The HTTP server MUST bound every
  connection with timeouts so a slow or hanging client
  cannot hold handler goroutines or file descriptors
  indefinitely: `ReadHeaderTimeout` 10s,
  `ReadTimeout` 30s, `WriteTimeout` 30s, and
  `IdleTimeout` 120s. These defaults MAY be overridden
  programmatically via a timeouts field on the server
  options, but zero-value (no-timeout) defaults MUST
  NOT ship.

### Assumptions

- lap1 is a single-host archive; no distributed ingest
  quorum is required. Per-file locking within one
  process satisfies the concurrency criterion.

- The collector connects via an externally managed SSH
  tunnel that forwards a remote port to lap1's
  `127.0.0.1:<ingest-port>`. Tunnel setup, SSH keys,
  and firewall rules are out of scope for this change.

- The 10 MiB default body limit is sized for typical
  batches (each record is a few KiB; 500 records fit
  comfortably). Operators who push larger batches MAY
  raise the flag; operators handling very small hosts
  MAY lower it.

- The ingest response MAY use HTTP 200 for batches that
  contain some rejected records — partial success is not
  an HTTP-level error — with the `rejected` count and
  per-record errors making the outcome unambiguous to
  the collector.

- `GET /metrics` is OPTIONAL per the issue text; an
  implementation MAY omit it without failing
  acceptance. `GET /healthz` is mandatory (FR-017 MUST)
  — `get-out doctor` integration depends on it.

- The per-file lock does not need to be persistent
  across process restarts: crash recovery relies on the
  torn-write invariant (a final invalid line is skipped)
  and O_APPEND durability, not on a lock file on disk.

- The loopback-only binding plus the absence of
  authentication assume a single-user host: any local
  process on lap1 can POST to the receiver. The
  classifier guard (FR-004) is a bug-catch against a
  buggy collector, not a defense against a malicious
  local writer — a hostile process with local access
  could synthesize valid classifier metadata. Multi-
  tenant hosts are out of scope; the SSH tunnel and the
  0600/0700 file permissions are the trust boundary.

### Key Entities

- **Ingest Receiver**: The HTTP service launched by
  `get-out ingest` on lap1, bound to `127.0.0.1` only,
  that is the sole writer to `raw/`. It owns request
  size limiting, per-record validation, dedup, file
  locking, O_APPEND+fsync appends, and the
  accepted/duplicate/rejected accounting.

- **Batch Envelope**: The POST body contract with the
  future collector: a single JSON value that MUST be an
  array whose elements are record objects (`MessageRecord`
  wire form). The array's order defines processing order
  and per-record error indexing. This is a decision of
  this change — a JSON array (not a wrapper object) is
  the v1 contract and is frozen: a bare JSON array
  cannot carry additive envelope fields, so any
  envelope evolution (e.g. a wrapper object or metadata
  header) is a breaking change that requires a new
  `schema_version` and receiver-side negotiation —
  never a silent extension of the array form.

- **MessageRecord**: The `pkg/rawrecord.MessageRecord`
  type — the eighteen-key, schema_version 1 record with
  canonical line encoding guarantees. Every record
  carries `team_id`, `conversation_id`, `ts`,
  `content_sha256`, `redaction`, and the remaining
  fields per the embedded JSON Schema.

- **Day File**: The append-only JSONL file at
  `raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl`
  (derived via `RecordPath`). One UTF-8 line per record,
  each terminated by `\n`, mode 0600, directories 0700.
  The file is the source of truth; SQLite and all
  downstream consumers are rebuildable from it.

- **Dedup Key**: The `(conversation_id, ts,
  content_sha256)` triple exposed as
  `rawrecord.DedupKey`. Two records with the same dedup
  key represent the same observed content for the same
  message and MUST NOT produce two lines in the same day
  file.

- **Redaction Guard Result**: The ingest-layer check on
  records with `redaction.redacted == false` that
  `classifier` is non-empty, `classified_at` is RFC 3339,
  and `categories` is empty — proving the classifier ran,
  distinguishing a classified unredacted record from an
  unfiltered-collector record that fabricates defaults.

- **Ingest Response**: The HTTP 200 JSON response to a
  well-formed batch: at minimum `{ accepted, duplicate,
  rejected, errors }` where `errors` lists per-record
  outcomes for duplicates and rejections with index and
  reason; HTTP 400 for malformed envelope, 413 for body
  too large, 500 for durable-write failures.

- **Health / Metrics Endpoints**: Optional
  `GET /healthz` (liveness probe for `doctor`) and
  `GET /metrics` (Prometheus counters for accepted,
  duplicate, rejected). Not part of the write path but
  part of the receiver's operational surface.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: A collector can POST a batch of 100 valid
  records and receive an `accepted: 100` response with
  all 100 lines durable on disk within 2 seconds of the
  request completing on a local loopback connection.
  (Performance target measured on development hardware;
  CI verifies it as a shorter-timeout smoke check under
  `testing.Short()` — see plan.md Testing Strategy.)

- **SC-002**: Replaying the identical batch a second
  time results in `accepted: 0, duplicate: 100` and the
  on-disk byte size of every affected day file is
  unchanged after the second POST, verifiable by
  comparing file sizes before and after.

- **SC-003**: Concurrent POSTs of 20 distinct valid
  records to the same UTC day file produce exactly 20
  lines in the file, each line parses as JSON and
  passes `rawrecord.ValidateBytes`, and no line contains
  bytes interleaved from two records.

- **SC-004**: Existing day files only grow: after any
  sequence of successful, duplicate, or partially
  rejected batches, the byte prefix that existed before
  the sequence is still present unchanged in the file.

- **SC-005**: A batch where every record with
  `redaction.redacted == false` lacks `classifier` or
  carries an invalid `classified_at` is fully rejected
  (`rejected` equals the batch size, zero lines written)
  and the per-record errors name the classifier guard.

- **SC-006**: A request whose body exceeds the
  configured limit (default 10 MiB) receives HTTP 413
  within 1 second and no bytes are written to any day
  file. (Performance target measured on development
  hardware; CI verifies it as a shorter-timeout smoke
  check under `testing.Short()` — see plan.md Testing
  Strategy.)

- **SC-007**: A record whose `team_id` or
  `conversation_id` contains path-traversal characters
  (`/`, `..`, lowercase, punctuation) is rejected with
  `rejected` incremented and no file is created outside
  the `raw/` tree, verifiable by asserting the archive
  root contains no new entry outside `raw/`. A symlink
  planted on the derived write path (a day file or any
  parent directory replaced by a symlink pointing
  outside the archive root) is likewise rejected with
  no bytes written through it.

- **SC-008**: The ingest process accepts `SIGTERM` while
  draining in-flight `POST /ingest` handlers: new
  connections are refused within 1 second while handlers
  that already started their write+fsync complete and
  report `accepted` correctly.

## References

- **Epic**: #18 — get-out v2: Slack archive for AI
  agents (lap1 is the archive host; ingest is the only
  writer to `raw/`).
- **Issue**: #24 — pkg/ingest + `get-out ingest`:
  append-only receiver on lap1. PR for this spec threads
  `Closes #24`.
- **Record contract**: `pkg/rawrecord` — `MessageRecord`,
  `Validate`/`ValidateBytes` (JSON Schema, schema_version
  1 only), `RecordPath`/`DayBucket` (`^[A-Z0-9]+$` guards,
  UTC bucketing), `DedupKey` (`conversation_id`, `ts`,
  `content_sha256`), `FilePerm` 0600 / `DirPerm` 0700,
  torn-write (single write `O_APPEND`, no temp-and-rename;
  readers skip a final line failing `ValidateBytes`,
  every line including the final one is `\n`-terminated).
- **Redaction pipeline**: `pkg/rawrecord` documents that
  when `redaction.redacted == false`, `categories` MUST be
  empty; this spec's ingest guard requires
  `redaction.classifier` non-empty and
  `redaction.classified_at` valid RFC 3339 even on
  unredacted records as proof the classifier ran
  (beyond what `ValidateBytes` alone would surface as a
  generic schema error).
- **CLI conventions**: cobra-based commands in
  `internal/cli/` (`root.go`, `selfservice.go`, etc.),
  entry point `cmd/get-out/main.go`; Go convention pack
  `.opencode/uf/packs/go.md` governs implementation
  layering (Options/Result + Run pattern, business logic
  under `pkg/` or `internal/`).

