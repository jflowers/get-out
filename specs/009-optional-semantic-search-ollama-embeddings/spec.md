# Feature Specification: Optional Semantic Search via Ollama Embeddings in SQLite

**Feature Branch**: `009-optional-semantic-search-ollama-embeddings`  
**Created**: 2026-12-06  
**Status**: Draft  
**Input**: User description: "Optional semantic search: Ollama
embeddings stored in SQLite (routed from GitHub issue
jflowers/get-out#33 — reference issue #33 in the spec artifacts
for traceability; it is part of epic #18, get-out v2, Phase 3
embeddings, optional)."  
**Issue**: jflowers/get-out#33 (epic #18 — get-out v2: Slack
archive for AI agents, Phase 3 "embeddings, optional")  
**Epic**: jflowers/get-out#18  
**Depends On**: #30 (landed — `get-out serve` read-only MCP
server, `pkg/mcpserver`, `pkg/store` around-ts context query);
#28/#29 (landed — `pkg/store` schema + `pkg/build` rebuild
pipeline); `pkg/ollama` (landed — Ollama REST client for
Granite Guardian)  
**Change Type**: Speckit — tactical slice (one capability:
embeddings during build + one MCP tool during serve)

## Context and Scope

This spec covers ONLY issue #33 — adding optional semantic
search to the lap1 archive. During `get-out build` on the
archive host, messages are embedded through Ollama on lap1
(`granite-embedding:30m` is already installed) and vectors
are stored in `slack.db`. During `get-out serve`, a new
`semantic_search` MCP tool queries those vectors under the
same allowlist and response-cap rules as the five existing
tools from #30. Embeddings are rebuildable and optional:
`serve` MUST work without them, and `build` MUST succeed
without Ollama.

Out of scope for this change (epic siblings): any change to
collection (#23/#25), ingest (#24), the existing five MCP
tools' semantics, FTS5 keyword search, Dewey integration, SSE
or HTTP transports for MCP, and any fleet SSH work. Fleet
Ollama is assumed reachable on lap1 when embeddings are
enabled; provisioning Ollama itself is out of scope.

The display slug `optional-semantic-search-ollama-embeddin`
is a 40-char truncation of the routing decision; this spec
and its branch use the full slug
`optional-semantic-search-ollama-embeddings`.

Prior art consumed as-is:

- `pkg/build` — SQLite `slack.db` rebuild pipeline: full
  temp-DB + atomic-swap, fingerprint sidecar
  (`slack.db.build.json`) for `--incremental`, `slack.db.lock`
  build lock, `--watch` timer, and the post-ingest debounced
  trigger (`get-out ingest --build`). Embedding work MUST
  integrate with both full and incremental paths.
- `pkg/store` — `modernc.org/sqlite` (pure Go, no cgo),
  embedded SQL migrations via `pkg/store/migrations/` +
  `PRAGMA user_version`, allowlist-gated `View` query API,
  row types shaped for MCP.
- `pkg/mcpserver` — read-only MCP server over stdio
  (`get-out serve`), five tools, per-agent allowlists via
  `server.mcpAccessConfig`, pagination + 256 KiB cap, and the
  untrusted-content hardening from #32.
- `pkg/ollama` — Ollama REST client (`NewClient`, `Ping`,
  `ModelAvailable`). The `/api/embed` or `/api/embeddings`
  endpoint is new surface for this package.

Constitution alignment: Go-only, single static binary
(II. Composability First) — pure-Go deps only. No cgo.

### Design Decisions Deferred to This Spec

The issue explicitly defers four decisions to the spec.
This spec decides them; the plan MUST NOT re-open them
without a spec amendment:

1. **Embedding granularity** — per-message (one vector per
   Slack message). Rationale: ~100 K rows is the stated
   scale; per-message gives the best recall for semantic
   search, maps 1:1 to the existing `messages` table, and
   reuses the incremental fingerprinting already in
   `pkg/build`. Thread/day chunks would lose precision and
   add a chunking policy with no measured need.
2. **Vector storage** — plain `BLOB` column with
   brute-force cosine similarity in Go, not `sqlite-vec`.
   Rationale: `sqlite-vec` is a C extension requiring cgo
   and is not available under `modernc.org/sqlite`; at
   ~100 K rows x ~768 dims brute-force is well under a
   second in pure Go and keeps the single static binary
   intact. The storage interface MUST be abstracted so a
   future vector index can replace the scan without
   changing the tool contract.
3. **Ollama unavailable during build** — build MUST NOT
   fail. It MUST skip embedding for the affected messages,
   log a warning naming the cause, and record that
   embeddings are stale/incomplete in the build-state
   sidecar. A later build with Ollama reachable backfills
   the gaps.
4. **Serve without embeddings** — `serve` MUST start and
   serve the five existing tools normally. The new
   `semantic_search` tool MUST return a structured
   unavailable error (see FR-011) when no embedding table
   or no rows exist.

## User Scenarios & Testing *(mandatory)*

### User Story 1 — Build Embeds Every Message and Stores Vectors (Priority: P1)

An operator on lap1 has enabled embeddings in config and
has Ollama running with `granite-embedding:30m`. The
operator runs `get-out build` (or triggers it via
`get-out ingest --build`). The build walks `raw/`, writes
the SQLite tables through `pkg/store` as it already does,
and additionally embeds each message's redacted text
through Ollama and stores the vector in `slack.db`. A full
rebuild and an incremental rebuild over the same `raw/`
tree produce identical embedding sets.

**Why this priority**: Without build-time embedding there
are no vectors to search. This is the data-production
half of the feature and the only writer of embeddings.

**Independent Test**: Can be fully tested with a temp
`raw/` tree containing two day files (four messages) and
a fake Ollama server that returns deterministic vectors
for each text: run `get-out build` against a temp DB,
verify the messages table has four rows and the embeddings
table has four vectors matching the fake, then run
`--incremental` with no `raw/` change and verify zero
new Ollama calls and an unchanged DB.

**Acceptance Scenarios**:

1. **Given** embeddings enabled, Ollama reachable, and a
   `raw/` tree with N messages, **When** `get-out build`
   completes, **Then** `slack.db` contains N message rows
   and N embedding vectors retrievable through the store.
2. **Given** a previous successful build with embeddings
   for N messages and no `raw/` change, **When**
   `get-out build --incremental` runs, **Then** it makes
   zero Ollama calls, writes zero new vectors, and the DB
   is byte-equivalent in query results to a full rebuild.
3. **Given** a previous build with N messages and one new
   day file with M new messages added, **When**
   `get-out build --incremental` runs, **Then** it embeds
   exactly M messages, stores M new vectors, and the total
   embedding count is N+M.

---

### User Story 2 — Agent Finds Relevant Messages by Meaning (Priority: P1)

A local AI agent connected to `get-out serve` over stdio
wants to find past Slack discussion about a topic without
knowing exact keywords. The agent calls the new
`semantic_search` tool with a natural-language query. The
server embeds the query through the same Ollama model,
computes cosine similarity against stored vectors
restricted to the agent's allowlist, and returns the most
similar messages ranked by score, with the same
presentation, pagination, and safety hardening as the
existing tools.

**Why this priority**: This is the user-visible value.
Keyword search misses paraphrases; semantic search closes
that gap for agents.

**Independent Test**: Can be fully tested with a temp DB
seeded with three messages ("deploy failed due to OOM",
"lunch at noon", "pod evicted for memory pressure") and
a fake embedder that returns orthogonal vectors for
unrelated texts and close vectors for related ones: call
`semantic_search` with "memory pressure crash" and verify
the two memory-related messages rank above "lunch at noon"
and every result is within the caller's allowlist.

**Acceptance Scenarios**:

1. **Given** a DB with embeddings for conversations C1 and
   C2 and an agent allowlisted for C1 only, **When** the
   agent calls `semantic_search(query="deployment failure")`,
   **Then** it receives only messages from C1, ranked by
   cosine similarity, each with the same per-message
   presentation as `search_messages` (sanitized text,
   `<<< untrusted Slack content >>>` delimiters, 8 KiB cap,
   permalink when workspace URL is set).
2. **Given** a query that matches messages across three
   conversations and a limit of 2, **When** the agent
   calls `semantic_search` with `limit=2`, **Then** it
   receives the two highest-scoring messages and a
   pagination cursor or total hint consistent with the
   existing tools' pagination contract.
3. **Given** an allowlist that excludes every conversation
   with embeddings, **When** the agent calls
   `semantic_search`, **Then** it receives zero results
   and no error (fail-closed allowlist).

---

### User Story 3 — System Degrades Gracefully Without Ollama or Without Embeddings (Priority: P2)

Operators do not want `build` or `serve` to break when
Ollama is down or when embeddings have never been built.
If Ollama is unreachable during `build`, the build still
produces a correct `slack.db` with all messages and
keyword search intact, but embeddings are incomplete and a
later build can backfill. If `serve` starts against a DB
with no embeddings, the five existing tools work unchanged
and `semantic_search` reports that embeddings are not
available with a remediation hint.

**Why this priority**: Embeddings are explicitly optional
and rebuildable. Hard-failing would make an optional
feature a reliability gate for the whole archive.

**Independent Test**: Can be fully tested with two temp
DBs: one built with Ollama down (verify messages present,
embeddings absent, build exits 0 with a warning), and one
served with no embeddings (verify `list_conversations`
still works and `semantic_search` returns the unavailable
error).

**Acceptance Scenarios**:

1. **Given** embeddings enabled but Ollama unreachable at
   build time, **When** `get-out build` runs, **Then** it
   completes with exit 0, writes all message tables, logs
   a warning naming the Ollama failure, and records in
   the build-state sidecar that embeddings are incomplete.
2. **Given** a DB built without embeddings (or with a
   pre-#33 DB), **When** `get-out serve` starts, **Then**
   it starts successfully, serves the five existing tools,
   and `semantic_search` returns a structured error that
   names the missing embeddings and suggests running
   `get-out build` with embeddings enabled.
3. **Given** a DB with partial embeddings (some messages
   embedded, some not due to a prior Ollama outage),
   **When** `semantic_search` is called, **Then** it
   searches over the available vectors only and does not
   return messages that have no embedding.
4. **Given** embeddings enabled and Ollama reachable
   again, **When** the next `get-out build --incremental`
   runs after a prior partial build, **Then** it backfills
   the missing vectors and a subsequent
   `semantic_search` query finds the newly embedded
   messages.

---

### User Story 4 — Incremental Builds Stay Fast and Deterministic (Priority: P2)

The archive grows daily. Re-embedding every message on
every `get-out ingest --build` cycle would be wasteful.
Incremental builds MUST embed only new or changed messages
(determined by the same per-file fingerprinting that
already drives incremental message writes) and MUST delete
vectors for messages that no longer exist in `raw/` (e.g.,
after a day-file rewrite). A full rebuild and an
incremental sequence over the same `raw/` history MUST
yield identical search results for any query.

**Why this priority**: Without incremental embedding the
debounced post-ingest trigger would be too expensive to
run every 30 s, defeating the automation story.

**Independent Test**: Can be fully tested by building
from A (N messages), appending M messages to `raw/`,
running `--incremental`, and comparing the DB and
`semantic_search` rankings to a fresh full rebuild from
A+M.

**Acceptance Scenarios**:

1. **Given** a DB with N embedded messages and a `raw/`
   tree where only one day file changed (one new message),
   **When** `get-out build --incremental` runs, **Then**
   it embeds exactly one new message and does not re-embed
   the N existing ones.
2. **Given** a day file that was rewritten to remove a
   message (e.g., a record that was invalid), **When**
   `get-out build --incremental` runs, **Then** the
   embedding for that message is removed from the DB.
3. **Given** the same `raw/` tree, **When** a full
   rebuild and an incremental chain from empty are
   compared via `semantic_search` for a fixed query,
   **Then** result IDs and ordering are identical.

---

### Edge Cases

- What happens when Ollama returns an embedding of
  unexpected dimensions? The build MUST reject the
  response, treat it as an Ollama failure for that batch,
  log a warning naming the model and dimension mismatch,
  and not store a truncated or padded vector.
- What happens when a message text is empty after
  redaction (e.g., fully redacted or empty Slack
  message)? The build MUST skip embedding for that message
  and store no vector; `semantic_search` MUST never
  return that message as a semantic hit.
- What happens when the query text is empty or
  whitespace-only? `semantic_search` MUST return a
  validation error naming the field, not an Ollama call.
- What happens when Ollama is reachable but
  `granite-embedding:30m` is not installed? The build
  MUST treat it as Ollama-unavailable (same as US3
  scenario 1) and the `doctor` check MUST surface it.
- What happens when the DB is from before this change
  (no embeddings table)? `serve` MUST start without
  migration on the read-only path; `semantic_search` MUST
  return the unavailable error, not a schema error.
- What happens when the response would exceed the 256 KiB
  cap? `semantic_search` MUST apply the same capping and
  truncation as the existing search tools, preferring an
  additional page over oversized payloads.
- What happens when `get-out build --watch` is running and
  an incremental embedding backfill is in progress?
  The existing `slack.db.lock` serialization MUST cover
  embedding writes; concurrent builds MUST NOT corrupt the
  embeddings table. The lock MUST be held across the whole
  build+embedding sequence, heartbeat-renewed (a) on every
  completed embedding batch and (b) at least every 30
  seconds while a batch is in flight (a worst-case batch —
  60 s timeout x 4 attempts + backoff — is ~4.5 min, so
  time-based renewal is what keeps the lock alive through
  it). Renewal is an atomic lock-freshness update. If
  renewal fails (lock lost or stolen), the build MUST stop
  issuing embedding batches, MUST NOT write further
  vectors, still completes the non-embedding tables, and
  marks `embeddingsIncomplete` with the cause (fail-soft
  per FR-006 — never corrupt, never half-write a batch). A
  contending build waits up to `build.lockTimeout`, then
  exits non-zero naming the lock path — it never steals
  the lock. With heartbeat renewal, `build.lockTimeout`
  MUST exceed twice the heartbeat interval (>= 60 s when
  embeddings are enabled) (spec-review iteration-2 finding
  4, MEDIUM: heartbeat interval, renewal-failure, and
  contention behavior were previously undefined).
- What happens when Slack content contains bidi,
  zero-width, or control characters? The build MUST embed
  the sanitized form that `serve` renders — the low-level
  normalization extracted into the shared `pkg/sanitize`
  package (spec-review iteration-2 findings 5/10: the pure
  #32 rules — invalid UTF-8 to U+FFFD, blocked ASCII
  controls, bidi/zero-width handling, CR/CRLF to LF — are
  the single normalization authority for BOTH embedding
  input and display input, so `pkg/build` never imports
  `pkg/mcpserver`). Display-only framing (untrusted
  content delimiters, inner-delimiter breaking, 8 KiB
  truncation with `[truncated]`) stays in `pkg/mcpserver`
  presentation and is NOT part of embedding input. So
  query and document vectors are comparable, and a future
  presentation change can never silently change embedding
  input: the sidecar records a normalization marker, and a
  build whose marker differs from the compiled-in
  `pkg/sanitize` version triggers a full re-embed (same
  detection path as a model change — FR-013).
- What happens when the operator disables embeddings
  after they were enabled? Existing vectors MUST remain
  in the DB and `semantic_search` MUST continue to serve
  them; an incremental build with embeddings disabled
  MUST leave vectors of still-present messages in
  UNCHANGED day files untouched (no implicit deletion or
  rewrite) — but when a day file CHANGES while embeddings
  are disabled (the change may have edited message text),
  the build MUST delete the vectors for that file's
  message IDs and mark `embeddingsIncomplete` in the
  sidecar, so no stale vector of edited text remains
  searchable and the next enabled build backfills the
  file via the missing-vector scan (spec-review
  iteration-2 finding 11, MEDIUM), while vector
  pruning follows message presence regardless of the
  embeddings setting — an incremental build MUST delete
  vectors for message IDs no longer present in the
  rebuilt messages table even when embeddings are
  disabled (spec-review finding 5, MEDIUM security:
  stale vectors of deleted messages must not remain
  searchable). A full rebuild rebuilds `slack.db`
  from `raw/` in a fresh temp DB and, with embeddings
  disabled, produces a database with no vectors — the
  natural purge. No separate purge flag is introduced.
  (Spec-review finding 10, HIGH scope-discipline: the
  prior draft promised a `--full` purge flag that no
  task, CLI surface, or contract implemented.)

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: The system MUST provide a configuration
  surface that enables optional embeddings. The surface
  MUST be absent-or-present (absent means disabled), MUST
  carry at minimum an enabled flag, a model name, and an
  Ollama endpoint, and MUST use the same validation style
  as `CollectorConfig`/`ServerConfig`/`BuildConfig`
  (traversal guard where paths appear, URL/host shape
  where endpoints appear). The Ollama endpoint MUST be
  loopback-only — host `localhost`, `127.0.0.0/8`, or
  `::1`, mirroring the `ServerConfig.IngestBind`
  loopback rule — and configuration validation MUST
  reject any non-loopback endpoint with an error naming
  the offending host. (Spec-review finding 1, HIGH
  injection-safety: without this, sanitized Slack text
  is POSTed to whatever host the operator configures.)
- **FR-002**: When embeddings are enabled, `get-out build`
  MUST embed each eligible message's sanitized redacted
  text through Ollama and store the resulting vector in
  `slack.db` alongside the message. One vector per
  message; empty-after-redaction messages MUST be skipped.
- **FR-003**: The embeddings table and its migrations MUST
  be owned by `pkg/store` and applied through the existing
  `PRAGMA user_version` migration mechanism. The build
  MUST be the sole writer of embeddings; `serve` MUST open
  them   read-only. When embeddings are enabled, the build
  lock MUST be held across the entire build+embedding
  sequence and MUST be renewed (heartbeat) both on every
  completed embedding batch and at least every 30 seconds
  while a batch is in flight; renewal is atomic, and on
  renewal failure the build stops issuing embedding
  batches (writing no further vectors), completes the
  non-embedding tables, and marks `embeddingsIncomplete`
  with the cause. `build.lockTimeout` MUST exceed twice
  the heartbeat interval (>= 60 s when embeddings are
  enabled), and a contending build waits up to
  `build.lockTimeout` then exits non-zero naming the lock
  path — never steals — so a slow Ollama never lets a
  concurrent build take the lock mid-write. (Spec-review
  finding 2, HIGH error-handling; heartbeat interval,
  renewal-failure, and contention semantics added by
  spec-review iteration-2 finding 4, MEDIUM.)
- **FR-004**: Vector storage MUST be a plain `BLOB` column
  (e.g., `message_embeddings(message_id, embedding,
  model, dimensions, updated_at)`) with no cgo
  dependency. Brute-force cosine similarity in Go MUST be
  the query mechanism at ~100 K rows; the storage
  interface MUST be abstracted behind a Go interface so a
  future index can replace the scan.
- **FR-005**: The incremental build path MUST reuse the
  existing per-file fingerprint sidecar to decide which
  messages to embed, backfill, or delete. It MUST NOT
  re-embed messages whose `raw/` day file is unchanged.
  Full and incremental builds over the same `raw/` tree
  MUST yield identical embedding sets. Vector pruning
  follows message presence independent of the embeddings
  setting: an incremental build MUST delete vectors for
  message IDs no longer present in the rebuilt messages
  table even when embeddings are disabled (spec-review
  finding 5 — stale vectors of deleted messages must not
  remain searchable).
- **FR-006**: When Ollama is unreachable, returns an error,
  or returns a vector of unexpected dimensions during
  `get-out build`, the build MUST complete with exit 0,
  MUST write all non-embedding tables correctly, MUST log
  a warning naming the Ollama failure, and MUST record in
  the build-state sidecar that embeddings are incomplete.
  Warnings and errors on the embedding path and in
  `semantic_search` MUST NOT include query text, message
  text, or any Slack content — only the model name,
  dimensions, error condition, and counts (spec-review
  finding 6, MEDIUM secrets: sensitive search intent must
  not land in logs; mirrors #32's secrets-never-logged
  discipline).
- **FR-007**: The system MUST provide a `semantic_search`
  MCP tool on `get-out serve` that accepts at minimum a
  query string and pagination parameters (`limit`, cursor)
  and returns messages ranked by cosine similarity between
  the query embedding and stored message embeddings.
- **FR-008**: `semantic_search` MUST enforce the same
  per-agent conversation allowlist as the five existing
  tools (`server.mcpAccessConfig` and `--allowlist` flag
  precedence, fail-closed on empty). It MUST NOT return
  messages from conversations outside the caller's
  allowlist. The store-level Scan query MUST use
  parameterized placeholders for the allowlist IN clause
  (one `?` per entry, never string concatenation). The
  allowlist MUST be chunked into groups of at most 500
  placeholders per statement — well under
  modernc.org/sqlite's SQLITE_MAX_VARIABLE_NUMBER (999) —
  executed per chunk, and the results merged before
  scoring, so no valid allowlist of any supported size
  can fail at the driver layer; the allowlist regex and
  a bounded max length remain outer validation
  (spec-review finding 7 — SC-004 defense-in-depth;
  chunking added by spec-review iteration-2 finding 3,
  MEDIUM).
- **FR-009**: `semantic_search` MUST apply the same
  untrusted-content hardening as the existing content
  tools from #32: sanitization (invalid UTF-8 to U+FFFD,
  blocked ASCII controls, bidi/zero-width handling,
  CR/CRLF to LF), wrapping message text in
  `<<< untrusted Slack content >>>` /
  `<<< end untrusted Slack content >>>` delimiters, inner
  delimiter breaking with U+FFFD, 8 KiB per-message cap
  on rune boundaries with `[truncated]` marker, and the
  same agent guidance in its tool description.
- **FR-010**: `semantic_search` MUST respect the same
  response-size discipline as the existing tools: no
  single tool response SHALL exceed 256 KiB; pagination
  or item caps MUST be applied to stay within the limit.
- **FR-011**: When embeddings are absent (no table, no
  rows, or no rows within the caller's allowlist),
  `semantic_search` MUST return a structured error that
  names the condition, states that embeddings are optional
  and rebuildable, and suggests running `get-out build`
  with embeddings enabled. It MUST NOT fail the server or
  affect the other five tools.
- **FR-012**: `pkg/ollama` MUST gain an embeddings
  endpoint (e.g., `Embed` or `Embeddings`) that calls the
  Ollama `/api/embed` or `/api/embeddings` API, returns
  the float vector, and is testable with a fake HTTP
  server. The existing `Generate`/`Ping`/`ModelAvailable`
  surface MUST remain unbroken. Embedding calls MUST
  enforce a 60-second per-batch HTTP timeout and retry
  transient failures (5xx, 429, network errors) with
  bounded exponential backoff — at most 3 retries, 500 ms
  base delay, 8 s max delay, full jitter, honoring a
  server-provided `Retry-After` (capped at 60 s) in place
  of the computed backoff (contracts/ollama-embed.md
  retry policy; spec-review iteration-2 finding 2,
  MEDIUM) — before the FR-006 Ollama-unavailable path
  applies. A batch that fails after retries leaves its
  messages unembedded, so the next incremental build
  re-attempts only those messages (never a forced full
  backfill for a transient failure). The serve-path
  query embedding is a different budget: `semantic_search`
  MUST embed the query under a bounded 30-second
  deadline, MUST honor MCP request context cancellation,
  and MUST NOT retry automatically — a failed or timed-
  out query embed returns the structured tool error
  (suggesting retry) per contracts/semantic-search.md,
  so a hung Ollama can never stall the stdio server
  (spec-review iteration-2 finding 1, HIGH). Embedding
  HTTP calls MUST NOT follow redirects: the embed
  client enforces a no-follow `CheckRedirect` policy
  and treats any 3xx as a typed transport error naming
  the status and the `Location` host, never retried,
  so the loopback-only endpoint guard (FR-001) cannot
  be bypassed via a `Location` header that would
  forward the sanitized Slack text POST body to an
  external host (spec-review iteration-3 finding 1,
  HIGH security). (Spec-review
  finding 3, HIGH error-handling.)
- **FR-013**: The build MUST embed the sanitized redacted
  text, not the raw Slack text, so that query and document
  vectors are compared in the same normalized space and
  sensitive content is not reintroduced into the embedding
  request. The normalization is the shared `pkg/sanitize`
  package (extracted from `pkg/mcpserver` — spec-review
  iteration-2 findings 5/10), the single normalization
  authority for embedding input AND display input;
  display-only framing (untrusted-content delimiters,
  8 KiB truncation markers) stays in `pkg/mcpserver`
  presentation and is not part of embedding input. The
  build-state sidecar records a normalization marker
  (e.g., `embeddings_normalization: "sanitize-v1"`); a
  build whose sidecar marker differs from the compiled-in
  `pkg/sanitize` version triggers a full re-embed (same
  detection path as a model change), so a future
  sanitization hardening can never silently invalidate
  stored vectors. The serve path MUST apply the same
  `pkg/sanitize` normalization to the `semantic_search`
  query after input validation and before embedding, so
  query and document vectors always compare in one
  normalized space; a query that is empty after
  sanitization is a validation error with no Ollama
  call (spec-review iteration-3 finding 2, MEDIUM).
- **FR-014**: The post-ingest debounced trigger
  (`get-out ingest --build` with `build.debounceInterval`)
  and the `--watch` timer MUST invoke the same
  incremental embedding path as `get-out build
  --incremental`; no separate embedding-only trigger is
  introduced.
- **FR-015**: The `get-out doctor` command MUST include an
  embeddings check when the embeddings config section is
  present and enabled: Ollama reachable and the configured
  model available. When embeddings are not enabled, no
  embeddings check SHALL run.
- **FR-016**: Embeddings MUST be rebuildable: deleting
  `slack.db` and its build-state sidecar and running
  `get-out build` MUST reproduce an identical embedding
  set; deleting only the embeddings (or running a build
  that re-embeds) MUST NOT require re-collecting `raw/`.

### Key Entities

- **Embedding**: A dense float vector (e.g., 384 dims for
  `granite-embedding:30m`) representing one Slack
  message's sanitized redacted text, stored as a `BLOB`
  in `slack.db`, keyed by message ID, with model and
  dimensions recorded for drift detection.
- **Embeddings Table**: The `message_embeddings` table in
  `slack.db`, migrated via `pkg/store`, writable only by
  `pkg/build`, readable by `pkg/mcpserver`'s
  `semantic_search` scan.
- **Embeddings Config**: The optional settings.json
  section that enables embeddings (enabled flag, model,
  Ollama endpoint, and any batch/rate limits). Absent
  means the feature is inert.
- **Semantic Search Query**: A natural-language string
  from an MCP caller, embedded on the fly through Ollama
  into a query vector, then cosine-compared against
  stored message vectors within the caller's allowlist.
- **Build-State Sidecar**: The existing
  `slack.db.build.json` fingerprint file, extended to
  record embeddings completeness (e.g., model, dimensions,
  last embedding attempt, incomplete flag) so that
  incremental backfills and `doctor` can observe staleness.
- **Allowlist**: The per-agent conversation allowlist from
  `server.mcpAccessConfig` or `--allowlist`, enforced by
  `store.View` and `pkg/mcpserver` for every content
  tool including `semantic_search`.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: With embeddings enabled and Ollama
  reachable, `get-out build` over a `raw/` tree with N
  messages produces a `slack.db` with N embeddings that
  `semantic_search` can query, verifiable by a test that
  builds from a temp `raw/` tree and counts the vectors
  via the store.
- **SC-002**: A natural-language query via
  `semantic_search` returns the most relevant messages
  above irrelevant ones, verifiable by a fixture test
  with three messages where the two related to "memory
  pressure" rank above "lunch at noon" for the query
  "memory pressure crash".
- **SC-003**: An agent allowlisted for conversation C1
  only never receives messages from C2 via
  `semantic_search`, verifiable by a test that seeds two
  conversations and queries with an allowlist of one.
- **SC-004**: When Ollama is down during `get-out build`,
  the build exits 0, all message and FTS tables are
  correct, and `doctor` reports the embeddings check as
  fail/warn only when embeddings are enabled, verifiable
  by a test that builds against a dead Ollama endpoint.
- **SC-005**: When `serve` starts against a DB with no
  embeddings, the five existing tools work unchanged and
  `semantic_search` returns a structured unavailable
  error with a remediation hint, verifiable by starting a
  server from a pre-#33 DB and calling both tool types.
- **SC-006**: Incremental builds embed only changed
  messages, verifiable by a test that builds N, appends
  one day file with M new messages, runs `--incremental`,
  and asserts exactly M Ollama calls and N+M total
  vectors.
- **SC-007**: Full and incremental builds over the same
  `raw/` history yield identical `semantic_search`
  results for any fixed query, verifiable by a test that
  builds both ways and compares ranked result IDs.
- **SC-008**: `semantic_search` responses never exceed
  256 KiB and message text is always sanitized and
  delimiter-wrapped per #32, verifiable by a test with a
  large result set and with bidi/zero-width fixtures.

## Dependencies & Assumptions

### Dependencies

- **#30 (landed)** — `get-out serve` read-only MCP
  server, five tools, `pkg/store` `View` and around-ts
  query, `pkg/mcpserver` presentation and allowlist
  enforcement. This change adds one tool alongside them.
- **#28/#29 (landed)** — `pkg/store` SQLite + FTS5 schema
  and `pkg/build` rebuild pipeline (full + incremental,
  fingerprint sidecar, build lock, watch timer, post-ingest
  debounced trigger). This change hooks embeddings into
  both build modes and the trigger.
- **`pkg/ollama` (landed)** — Ollama REST client for
  Granite Guardian. This change adds the embeddings
  endpoint; `granite-embedding:30m` is already installed
  on lap1 per the issue.
- **`pkg/rawrecord` (a306e77)** — `MessageRecord` contract
  and `raw/` layout, the source of truth for the build
  walker.

### Assumptions

- `granite-embedding:30m` is present on lap1 and its
  dimensions are stable (e.g., 384). A model change that
  alters dimensions is a full re-embed (new model name
  in config triggers a rebuild; the plan defines the
  detection).
- ~100 K messages is the target scale; brute-force cosine
  scan is acceptable and no ANN index is required for
  this slice.
- Sensitive content has already been redacted before
  embedding (M1's `pkg/redact` → lap1 `raw/` already
  holds redacted text); the build embeds that redacted
  form.
- Ollama runs on loopback on lap1 (same host as `build`
  and `serve`); no TLS or auth is needed for the
  embedding call.
- Embeddings are per-message; very short messages (e.g.,
  emoji-only) are still embedded unless empty after
  sanitization.

## Out of Scope

- Changes to collection, ingest, or the existing five MCP
  tools' behavior (keyword search, thread fetch, context,
  list_conversations, get_user).
- A new ANN/vector index (e.g., HNSW) or `sqlite-vec`
  — the BLOB + brute-force approach is the shipped
  solution; a future change may add an index behind the
  same interface.
- Per-thread or per-day chunk embeddings (a future
  change may layer chunking on top of per-message vectors
  if recall measurements justify it).
- Dewey or other external knowledge-graph integration.
- Fleet-wide Ollama provisioning or model distribution.
- Multi-model or model-per-conversation embeddings.
- Embedding of non-message entities (users, conversations,
  files, reactions).
- HTTP/SSE transport for MCP (the server remains stdio).

## Decision Record

### Embedding granularity: per-message

Decision: one vector per Slack message in `slack.db`.

Rationale: 1:1 with the existing `messages` table,
simplest incremental story (fingerprint sidecar already
tracks per-file changes), best recall for the stated scale,
and no chunking policy to invent or tune.

Alternative considered: thread or day chunks (fewer
vectors, cheaper). Rejected — chunks lose precision, need
a chunking policy (window, overlap, delimiter), and the
cost saving is unmeasured at ~100 K rows.

### Vector storage: plain BLOB + brute-force cosine

Decision: `BLOB` column in SQLite, cosine similarity in
Go, behind an interface (`EmbeddingsStore` or similar)
that a future index can implement.

Rationale: `modernc.org/sqlite` is pure Go with no cgo;
`sqlite-vec` is a C extension and would break the single
static binary (constitution II). At ~100 K x 768 floats
the scan is well under a second and has no deployment
cost.

### Ollama unavailable during build: skip, warn, backfill

Decision: build succeeds without embeddings, records
incompleteness, backfills on the next incremental build
when Ollama is reachable.

Alternative considered: fail the build. Rejected — the
issue explicitly says embeddings are optional and
rebuildable; failing would make an optional feature a
hard gate.

### Serve without embeddings: degrade, do not fail

Decision: `serve` starts normally; `semantic_search`
returns a structured unavailable error.

Rationale: the requirement says `serve` works without
embeddings. Surfacing the condition as a tool-level error
lets agents fall back to keyword search without operator
intervention.

## Documentation Impact

- `README.md` — document the new `semantic_search` tool
  alongside the five existing tools (purpose, parameters,
  allowlist behavior, degradation note).
- `AGENTS.md` — add `pkg/ollama` embeddings surface and
  `message_embeddings` table to Active Technologies and
  Project Structure; note the optional `embeddings`
  settings section.
- `config/settings.json.example` — add a commented
  `embeddings` example with enabled, model, endpoint, and
  the build-trigger relationship.
- No `unbound-force/website` issue is required: `get-out`
  is a standalone CLI, not UF hero tooling — README.md
  and AGENTS.md are the documentation of record (same
  determination as `get-out-build-rebuild-slack-db-from-raw`
  and `pkg-mcpserver-get-out-serve-read-only-mc`).
- Blog coverage (spec-review finding 8): semantic search
  over a personal Slack archive is a significant,
  story-worthy capability. A blog post is a post-merge
  editorial decision owned outside this change — not a
  delivery blocker.
- Tutorial opportunity (spec-review finding 9): the
  quickstart's enable → build → serve → verify workflow
  is tutorial-shaped. Converting it into a tutorial is a
  deferred, post-merge editorial decision.

## References

- Issue: jflowers/get-out#33 (epic #18, Phase 3)
- `pkg/build` — rebuild pipeline (full + incremental,
  fingerprint sidecar, build lock, watch, post-ingest
  debounced trigger)
- `pkg/store` — `modernc.org/sqlite`, migrations,
  `PRAGMA user_version`, `View` allowlist API
- `pkg/mcpserver` — read-only MCP server, five tools,
  allowlist, 256 KiB cap, #32 untrusted-content hardening
- `pkg/ollama` — Ollama REST client (`NewClient`, `Ping`,
  `ModelAvailable`; embeddings endpoint is new)
- `pkg/rawrecord` — `MessageRecord` contract (a306e77)
- `internal/cli` — cobra commands (`build`, `serve`,
  `ingest`, `collect`, `status`, `doctor`, `init`)
- `config/settings.json.example` — `collector`, `server`,
  `build` sections (add `embeddings`)
- GitHub slug note: `optional-semantic-search-ollama-embeddin`
  was a 40-char display truncation; the full slug
  `optional-semantic-search-ollama-embeddings` is the
  branch and directory name.

## Clarifications

- Q: When embeddings are enabled, should `get-out build`
  embed messages concurrently or sequentially? -> A:
  Decided in the plan, not the spec. The spec requires
  only that incremental builds embed exactly the changed
  messages and that the build hold the existing
  `slack.db.lock` — concurrency is an implementation
  choice constrained by that lock and the Ollama client's
  thread safety.
