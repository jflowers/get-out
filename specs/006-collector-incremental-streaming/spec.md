# Feature Specification: Incremental Streaming
# Collector with Inline Threads

**Feature Branch**: `006-collector-incremental-streaming`  
**Created**: 2026-12-04  
**Status**: Draft  
**Input**: User description:
"pkg/collector: incremental streaming collection
with inline threads"  
**Originating Issue**: jflowers/get-out#23  
**Epic**: jflowers/get-out#18 — get-out v2: Slack archive
for AI agents  
**Depends On**: jflowers/get-out#21 (landed as a306e77) —
raw JSONL record schema and on-disk layout

## Context

Today `GetAllMessages` loads an entire Slack
conversation into memory and tracks progress in a
large JSON export index. That model cannot support
the v2 collector on M1: a small, repeatable run
every 15 minutes via launchd that stays bounded in
memory and resumes from a tiny per-conversation
state file.

This change introduces `pkg/collector`, the
incremental streaming collector that replaces the
v1 export path. It reuses the existing
`pkg/chrome` CDP credential extraction and the
`pkg/slackapi` browser client, streams pages from
`conversations.history`, fetches thread replies
inline via `conversations.replies`, re-checks
threads with recent activity, picks up user
profile changes, and emits `pkg/rawrecord`
`MessageRecord` records defined in #21. Scope is
governed by `conversations.json`. The collector
runs on M1 and pushes to the archive host ingest
(tracked in #24); transport and ingest are out of
scope for this change.

## User Scenarios & Testing *(mandatory)*

### User Story 1 — Bounded-Memory Streaming
### Collection (Priority: P1)

A collector run processes a conversation that
contains years of history. Pages are streamed
from `conversations.history` and handed to the
record writer one page at a time rather than
accumulated in memory. The run completes without
growth proportional to conversation size.

**Why this priority**: This is the core value.
Without streaming, large conversations exhaust
memory on the M1 collector and break the 15-minute
repeatable-run model. Every other scenario depends
on this invariant.

**Independent Test**: Can be fully tested by
running the collector against a fake Slack client
that returns 50 pages of 200 messages each and
asserting peak heap stays under a fixed budget
and all pages are emitted in order.

**Acceptance Scenarios**:

1. **Given** a conversation with 10,000 messages
   across 50 pages, **When** the collector runs,
   **Then** it requests pages using cursor
   pagination and emits records page by page
   without holding more than one page of messages
   in memory at a time.
2. **Given** the collector is mid-pagination,
   **When** Slack returns `has_more: true` with a
   `next_cursor`, **Then** the collector requests
   the next page with that cursor and continues
   streaming.
3. **Given** a conversation of any size,
   **When** pagination completes, **Then** the
   collector reports the number of pages and
   messages streamed.

---

### User Story 2 — Idempotent Re-Run With No New
### Messages (Priority: P1)

The collector has completed a successful run. It
is invoked again immediately with no new Slack
activity. It loads its per-conversation state,
determines there is nothing new, and emits no
records.

**Why this priority**: Idempotency is the
acceptance gate for the 15-minute schedule. A
re-run that re-pushes unchanged content wastes
bandwidth, creates duplicate ingest work, and
breaks the promise of small repeatable runs.

**Independent Test**: Can be fully tested by
running the collector twice against a fake Slack
client with identical state: seed a conversation,
run once, capture the emitted record count, run
again with no new messages, and verify zero new
records.

**Acceptance Scenarios**:

1. **Given** a previous run stored last-seen `ts`
   per conversation and the Slack state is
   unchanged, **When** the collector re-runs,
   **Then** it emits zero records and updates no
   state.
2. **Given** the collector emitted 12 records in
   the prior run, **When** a re-run finds no new
   messages, **Then** the push/append path is not
   invoked for any conversation.
3. **Given** two consecutive runs with no new
   messages, **When** the second run completes,
   **Then** per-conversation state is byte-equal
   to the state before the second run.

---

### User Story 3 — Thread Replies Inline With
### Late-Reply Catch-Up (Priority: P1)

A conversation contains threaded replies. When the
collector encounters a parent message that has
replies, it fetches that thread inline via
`conversations.replies`. Threads whose
`latest_reply` is newer than the last-seen value
for that thread are re-checked even when the
parent is old, so late replies to old threads are
not missed.

**Why this priority**: Threads carry the most
valuable context in DMs. A page-only collector
that never re-checks old threads silently drops
late replies, producing an incomplete archive.

**Independent Test**: Can be fully tested with a
fake Slack client: seed a conversation with two
threads, advance only one thread's
`latest_reply`, run the collector, and verify it
fetches exactly the updated thread.

**Acceptance Scenarios**:

1. **Given** a parent message with `reply_count: 3`
   encountered during history pagination,
   **When** the collector streams that page,
   **Then** it calls `conversations.replies` for
   that parent and emits every reply as a
   `MessageRecord` with `thread_ts` set to the
   parent `ts`.
2. **Given** a thread whose parent `ts` is older
   than the conversation's last-seen `ts` but whose
   `latest_reply` is newer than the stored
   `latest_reply` for that thread, **When** the
   collector runs, **Then** it re-fetches that
   thread and emits only the new replies.
3. **Given** a thread whose `latest_reply` has
   not changed since the last run, **When** the
   collector runs, **Then** it does not call
   `conversations.replies` for that thread.
4. **Given** a thread reply is paginated across
   two `conversations.replies` cursors,
   **When** the collector fetches the thread,
   **Then** it follows cursors until `has_more` is
   false and emits all replies.

---

### User Story 4 — User Profile Changes Folded
### Into Collection (Priority: P2)

Slack user display names and real names change
over time. During each collection run the
collector refreshes the user profiles it has
observed, folding in what the v1 `discover`
command used to do, so the `users` table can be
kept current without a separate command.

**Why this priority**: Names are the human-readable
axis of the archive. Without profile refresh the
SQLite build on lap1 would show stale names; this
story restores the `discover` capability inside the
collector.

**Independent Test**: Can be fully tested with a
fake Slack client that returns users with an
`updated` timestamp: change one user's
`display_name`, run the collector, and verify a
user snapshot with the new name is emitted.

**Acceptance Scenarios**:

1. **Given** a conversation contains messages from
   users U1 and U2, **When** the collector runs,
   **Then** it fetches current profiles for U1 and
   U2 and emits user snapshots for those whose
   `updated` is newer than last recorded.
2. **Given** a user whose profile has not changed
   since the last run, **When** the collector
   runs, **Then** it does not emit a new snapshot
   for that user.
3. **Given** the collector is configured with a
   known set of user IDs from prior state,
   **When** it runs, **Then** it checks only
   encountered and state-tracked users, not the
   entire workspace.

---

### User Story 5 — Collection-Scope Access Control
### via conversations.json (Priority: P2)

A user curates `conversations.json` to list exactly
which DMs, group DMs, and channels the collector
is allowed to archive. The collector reads that
file as its scope: it collects only listed
conversations and never enumerates the workspace.

**Why this priority**: Scope is the on-collector
access control boundary. Without it the collector
could over-collect channels the user did not
intend to archive.

**Independent Test**: Can be fully tested by
writing a `conversations.json` with two listed IDs,
seeding the fake Slack client with three
conversations, running the collector, and verifying
only the two listed IDs are collected.

**Acceptance Scenarios**:

1. **Given** `conversations.json` lists C1 and C2,
   **When** the collector starts, **Then** it
   loads that list and does not call
   `conversations.list` to discover others.
2. **Given** Slack returns a message from an
   unlisted conversation via some future API
   surface, **When** the collector observes it,
   **Then** it does not emit a record for that
   conversation.
3. **Given** `conversations.json` is missing or
   contains no entries, **When** the collector
   starts, **Then** it fails fast with an error
   that names the missing scope.

---

### User Story 6 — Respect Slack Rate Limits
### (Priority: P3)

Slack rate-limits `conversations.history` and
`conversations.replies`. The collector respects
those limits using the existing rate-limit pacing
and backoff in `pkg/slackapi/ratelimit.go` so it
never overwhelms the API during a burst of
threads.

**Why this priority**: Correctness under rate
limiting is a reliability floor. A collector that
ignores 429s would be throttled and fail the
15-minute window.

**Independent Test**: Can be fully tested with a
fake Slack client that returns 429 with a
`Retry-After` on the second page: verify the
collector backs off and then resumes and completes.

**Acceptance Scenarios**:

1. **Given** Slack returns 429 with
   `Retry-After: 2` on a history page,
   **When** the collector handles that response,
   **Then** it backs off for the indicated
   duration and retries the same page.
2. **Given** burst thread fetches would exceed the
   pacing interval, **When** the collector issues
   `conversations.replies` calls, **Then** it
   paces them through the shared limiter.
3. **Given** a rate-limit retry is exhausted,
   **When** the collector cannot recover,
   **Then** it fails the run with an error that
   identifies the endpoint and retry count.

---

### Edge Cases

- What happens when `conversations.history` returns
  an empty page with `has_more: true`? The
  collector MUST advance via the cursor and not
  treat the empty page as completion.
- What happens when a thread parent is deleted
  between history pagination and the inline
  `conversations.replies` call? The collector MUST
  treat a `thread_not_found` or message-deleted
  response as a no-op and continue without error.
- What happens when credential extraction fails
  (`pkg/chrome` cannot reach Chrome or finds no
  Slack session), or Slack returns an auth error
  (401/`IsAuthError`) for any conversation at any
  point in the run — first or subsequent, even
  after earlier conversations succeeded? This is
  a global failure: the collector MUST abort the
  run immediately. No further conversations are
  processed, the in-flight conversation's staged
  state is discarded, and no state file is
  written — the atomic end-of-run write never
  happens, so every checkpoint remains at its
  pre-run value. Per-conversation failure
  isolation does not apply to authentication
  failures. Records already emitted for
  conversations that completed earlier in the
  same run remain valid (they were fetched while
  authenticated); the next run re-fetches those
  conversations from their un-advanced
  checkpoints, so re-emission is at-least-once —
  duplicate suppression is the ingest receiver's
  responsibility (issue #24, out of scope here).
  *(Amended by
  `openspec/changes/resumable-first-walks`
  FR-005: the run still aborts, but state is saved as
  each conversation completes and the abort does not
  revert it.)*
- What happens when `conversations.history`
  returns messages out of `ts` order within a page?
  The collector MUST emit records in the order
  observed and MUST derive last-seen advancement
  from the greatest `ts` seen, not page order.
  *(Amended by
  `openspec/changes/checkpoint-excludes-replies`
  FR-007: the greatest `ts` seen in history; thread
  replies do not count.)*
- What happens when Slack returns a message with a
  `latest_reply` that is malformed (not matching
  `^[0-9]+\.[0-9]+$`)? The collector MUST treat it
  as newer than stored and re-check the thread;
  malformed IDs MUST NOT crash the run.
- What happens when the state file is missing on
  first run? The collector MUST treat every
  in-scope conversation as unseen and collect from
  its oldest history.
- What happens when the state file is corrupt or
  unreadable? The collector MUST fail fast with an
  error naming the path and MUST NOT delete or
  overwrite the corrupt file.
- What happens when a message is edited between
  runs (same `ts`, different text, `edited`
  present)? The collector MUST emit a new
  `MessageRecord` revision with updated
  `content_sha256` so deduplication appends rather
  than drops it.
- What happens when Slack returns a message with
  `subtype: message_deleted`? The collector MUST
  emit a tombstone `MessageRecord` with
  `deleted: true` per the rawrecord contract.
- What happens when `users.info` fails for one
  user? The collector MUST record the error, skip
  that user, and continue collecting messages;
  profile refresh MUST NOT abort message
  collection.
- What happens when `conversations.history` fails
  for one conversation? The collector MUST record
  the error for that conversation, continue to the
  next in-scope conversation, and report a
  per-conversation summary at run end.
- What happens when the collector is interrupted
  mid-run (signal, power loss)? State MUST only be
  durably written after a conversation's pages and
  inline threads are fully emitted; a partial
  conversation MUST resume from its prior
  checkpoint on the next run. *(Amended by
  `openspec/changes/resumable-first-walks`:
  a first walk resumes after its last fully emitted
  page.)*
- What happens when `conversations.json` contains
  duplicate conversation IDs? The collector MUST
  deduplicate the scope to one entry per ID and
  collect it once.
- What happens when a thread has more replies than
  fit in one `conversations.replies` page? The
  collector MUST follow cursors to exhaustion for
  that thread before returning to history
  pagination.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: The collector MUST obtain Slack
  credentials via the existing `pkg/chrome` CDP
  credential extraction path and MUST NOT require
  manual OAuth tokens or API keys when a valid
  browser session exists.

- **FR-002**: The collector MUST construct its
  `pkg/slackapi` browser client from those
  credentials and MUST use it for all Slack API
  calls in this change.

- **FR-003**: The collector MUST read collection
  scope from `conversations.json` and MUST collect
  only the conversation IDs listed there. It MUST
  NOT call `conversations.list` to discover
  additional conversations.

- **FR-004**: For each in-scope conversation, the
  collector MUST stream messages from
  `conversations.history` using cursor pagination.
  It MUST NOT accumulate an entire conversation's
  history in memory; it MUST be able to emit and
  release one page before requesting the next.

- **FR-005**: The collector MUST request history
  pages with `oldest` set to just after the
  per-conversation last-seen `ts` stored in the
  local state file. On a first run with no state
  for a conversation, it MUST NOT set `oldest`.
  *(Amended by `openspec/changes/collect-since`:
  a conversation's `collectSince` date bounds every
  walk, and is still not sent as `oldest`.)*

- **FR-006**: When a streamed message indicates it
  has thread replies — `reply_count > 0`,
  `reply_users` present, or `thread_ts` equal to
  its own `ts` — the collector MUST fetch that
  thread inline by calling `conversations.replies`
  with the parent `ts` and MUST emit each reply as
  a record with `thread_ts` set to the parent `ts`.

- **FR-007**: The collector MUST re-check threads
  with recent activity even when the parent is old.
  For each thread, if `latest_reply` from Slack is
  newer (as Slack `ts` string comparison) than the
  stored latest-seen reply `ts` for that
  `thread_ts`, the collector MUST call
  `conversations.replies` and emit new replies.
  Threads whose `latest_reply` has not advanced MUST
  NOT be re-fetched.

- **FR-008**: For paginated `conversations.replies`
  responses, the collector MUST follow `next_cursor`
  until `has_more` is false before returning to
  history pagination. Each thread fetch MUST be
  independently cursor-driven.

- **FR-009**: Every emitted message MUST be a
  `pkg/rawrecord.MessageRecord` that validates
  against the embedded `raw-record.schema.json`
  (draft 2020-12) at schema version 1. Required
  keys, identity patterns, and null-vs-array
  invariants MUST conform to that schema.

- **FR-010**: The collector MUST derive each
  record's on-disk identity from
  `pkg/rawrecord.RecordPath` semantics
  (`raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`,
  UTC day bucket of the record's own `ts`) and MUST
  compute `content_sha256` over the pre-redaction
  Slack message object as canonical JSON before any
  redaction is applied.

- **FR-011**: The collector MUST perform redaction
  as defined in #22 before emitting records when
  redaction is enabled. Edits, deletes, and file
  metadata handling MUST follow #22 semantics;
  records with unredacted content MUST NOT leave the
  collector when redaction is configured.
  *Superseded on the CLI push path by
  `openspec/changes/collect-refuses-without-ingest-endpoint`
  (collect-push-required FR-005): `get-out collect`
  refuses to run when redaction is not configured, so
  no record leaves the collector unclassified.*

- **FR-012**: The collector MUST maintain
  per-conversation state in a single JSON file at
  `~/.get-out/collector-state.json` (honoring the
  `--config` directory override), replacing the v1
  `export-index.json`. For each conversation the
  state MUST record at minimum the greatest `ts`
  successfully emitted from history (thread replies
  excluded, per
  `openspec/changes/checkpoint-excludes-replies`
  FR-007) and, for each open thread,
  the `thread_ts` and the greatest `latest_reply`
  observed. Per-user `updated` timestamps for
  profile change detection are recorded under a
  reserved `users` key. The state file is
  checkpoint-class state, not raw data — raw
  records stay in the `raw/` tree per the #21
  layout. *(Amended by 007 — FR-019: for `get-out
  collect` runs with a configured
  `collector.ingestEndpoint`, the M1 path writes no
  local `raw/` tree at all; `collector-state.json`
  is the only durable artifact and records live on
  the archive host after the ingest ack. The
  `rawTreeEmitter` remains solely as a test/pre-v2
  seam for endpoint-less runs.)* The state MAY additionally record a
  per-conversation `last_seen_at` diagnostic
  timestamp (RFC3339), advanced only when that
  conversation's checkpoint advances; it is
  diagnostics-only and MUST NOT drive pagination
  or re-check decisions. (Format and path
  resolved in Clarifications; see research.md
  Decision 1.)

- **FR-013**: The collector MUST only durably
  advance per-conversation state after that
  conversation's history pages and inline thread
  fetches have been fully emitted. A partial failure
  within a conversation MUST NOT advance its
  checkpoint. *(Amended by
  `openspec/changes/resumable-first-walks`:
  a first walk also saves the range of its fully
  emitted pages under `backfill`; `last_seen_ts`
  still waits for the whole walk.)*

- **FR-014**: The collector MUST persist the state
  file with owner-only permissions (0600) on
  user-owned local storage, consistent with the
  constitution Security First principle VI method
  (b). State writes MUST be atomic (write to temp
  file and rename) so a torn write does not corrupt
  the checkpoint.

- **FR-015**: The collector MUST pick up user
  profile changes for the `users` table, folding in
  what the v1 `discover` command used to do. On
  each run it MUST fetch `users.info` for
  encountered user IDs plus every user tracked in
  state (the full state-tracked set), emitting a
  snapshot only when that user's `updated` is
  newer than last recorded. User fetch failures
  MUST NOT abort message collection. (Refresh-set
  scope resolved in Clarifications.)

- **FR-016**: The collector MUST respect Slack rate
  limits through the existing
  `pkg/slackapi/ratelimit.go` limiter and MUST
  handle 429 responses with `Retry-After` backoff
  and retry. It MUST NOT issue concurrent Slack API
  calls that bypass the limiter.

- **FR-017**: Message edits MUST be collected as
  new revisions: when a re-observed message has the
  same `ts` but a different `content_sha256`, the
  collector MUST emit a new `MessageRecord` with
  updated text and `edited` fields and a newer
  `collected_at`. Edits MUST NOT be deduplicated
  away.

- **FR-018**: Message deletions MUST be collected
  as tombstones: when Slack reports
  `subtype: message_deleted` or `conversations.replies`
  indicates a deleted parent, the collector MUST emit
  a `MessageRecord` with `deleted: true` per the
  rawrecord contract, preserving `ts` and
  `conversation_id`.

- **FR-019**: A re-run with no new messages, edits,
  thread replies, or profile changes MUST emit zero
  new `MessageRecord` records and MUST make no
  pushes/appends to the raw store. State MUST remain
  byte-equal before and after such a re-run.

- **FR-020**: The collector MUST bound memory
  regardless of conversation size. Peak heap for a
  streaming run over a conversation with N messages
  MUST NOT grow proportionally to N; only one history
  page and one thread page at a time MAY be resident,
  plus the small per-conversation state map.

- **FR-021**: The collector MUST be testable with a
  fake Slack client. Tests MUST cover at minimum
  history pagination across multiple cursors, thread
  inline fetch and late-reply re-check, edits
  producing new revisions, and the idempotent
  re-run case.

### Key Entities *(include if feature involves data)*

- **Collector**: The `pkg/collector` package that
  orchestrates credential extraction, scope loading,
  history streaming, inline thread fetching, user
  refresh, redaction, and state persistence. It
  depends on `pkg/chrome` and `pkg/slackapi` and
  emits `pkg/rawrecord.MessageRecord` values. It
  performs no file I/O beyond the state file and
  record emission path.

- **Collection Scope**: The ordered, deduplicated
  set of conversation IDs read from
  `conversations.json`. This is the on-collector
  access-control boundary: only these IDs are ever
  requested from Slack. A missing or empty scope
  fails the run fast.

- **Conversation State**: Per-conversation
  checkpoint stored in the local state file. For
  each `conversation_id` it records the greatest
  history `ts` successfully emitted
  (`last_seen_ts`, thread replies excluded) and a
  map of open threads keyed by `thread_ts` to the
  greatest `latest_reply` observed for that thread.
  The file as a whole is small (hundreds of
  entries, not message history).

- **Thread State**: The per-thread entry inside
  Conversation State. It tracks `thread_ts` and
  `latest_reply_seen`. Its `latest_reply_seen`
  advancement drives the re-check decision in
  FR-007: only threads whose `latest_reply` has
  advanced are re-fetched.

- **Message Page**: One cursor-delimited response
  from `conversations.history` or
  `conversations.replies`, containing zero or more
  Slack messages, a `has_more` flag, and a
  `next_cursor`. Pages are streamed: one page is
  emitted and released before the next is fetched.

- **User Profile Snapshot**: The `users.info`
  response for a single user at collection time
  (`id`, `name`, `real_name`, `display_name`,
  `updated`, profile images). The collector emits a
  new snapshot only when `updated` is newer than the
  last emitted value for that user. This folds in
  the v1 `discover` flow without a separate command.

- **Rate Limiter**: The existing
  `pkg/slackapi/ratelimit.go` pacing and backoff
  state shared by all Slack API calls in the run. It
  enforces per-endpoint pacing and honors
  `Retry-After` from 429 responses.

## Non-Functional Requirements

- **Memory Bound**: The collector MUST complete a
  run over a conversation of arbitrary size within
  a fixed memory budget (see SC-001).
- **Repeatable Cadence**: A run MUST be suitable
  for 15-minute launchd scheduling: it MUST start
  from state, do bounded work, and exit cleanly
  with a per-conversation summary.
- **Failure Isolation**: A failure in one
  conversation MUST NOT prevent collection of
  remaining in-scope conversations.
- **No External Side Effects on Empty Run**: A run
  that finds no new data MUST NOT modify the state
  file's bytes, push to ingest, or append to raw
  day files.
- **Credential Hygiene**: Slack credentials
  (the `xoxc` token, the `d` cookie, and any
  `Authorization` header material obtained via
  `pkg/chrome` CDP extraction) MUST exist only in
  memory inside the Slack client. They MUST NOT
  be written to `collector-state.json` or any
  other file, MUST NOT appear in
  `MessageRecord.Raw`, per-conversation errors,
  `RunSummary`, or launchd logs, and typed errors
  (`IsAuthError`, exhausted-retry errors) MUST
  scrub auth material before surfacing.

## Dependencies & Assumptions

### Dependencies

- **#21 (a306e77)** — `pkg/rawrecord` contract:
  `MessageRecord` shape, `RedactionInfo`, JSON
  Schema, `RecordPath`/`DayBucket`/`DedupKey`,
  `StripRaw`, and permission constants. This
  collector MUST conform to that contract verbatim.
- **#22** — Redaction pipeline: the redaction
  policy, `StripRaw` application, and classifier
  integration that this collector invokes before
  emitting records. If #22 is not yet landed, the
  collector MUST still emit valid records with
  `redaction.redacted: false` when redaction is
  unconfigured.
- **#24** — Ingest receiver on lap1: the SSH-tunnel
  POST target that appends raw records to
  `raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`
  with 0600/0700 perms and torn-write handling.
  This change does not implement ingest, but its
  emitted records MUST be valid input to ingest.
- **`pkg/chrome` / `pkg/slackapi`**: Existing
  credential extraction and browser-mode Slack
  client, including `ratelimit.go`.

### Assumptions

- The M1 collector host has a valid Chrome profile
  with a logged-in Slack session; credential
  extraction via CDP succeeds.
- `conversations.json` is maintained by the user
  and lists Slack conversation IDs in the Slack
  `^[A-Z0-9]+$` charset.
- The raw store (`raw/` tree) and SQLite build are
  append-only downstream consumers; this collector
  never rewrites or deletes existing raw records.
- Edits are infrequent relative to message volume;
  collecting edits as new revisions (same `ts`,
  newer `collected_at`) is sufficient.
- User profile `updated` timestamps from Slack are
  monotonically increasing for a given user.

### Out of Scope

- SSH tunnel transport and fleet keys
  (tracked in jflowers/dotfiles#135/#136).
- Ingest receiver atomic append and torn-write
  reader (issue #24).
- History backfill from `.txt` dumps (issue #27).
- SQLite + FTS5 build from raw JSONL (issues
  #28/#29).
- MCP server and per-agent allowlists (issues
  #30–#32).
- Embeddings (issue #33).
- Markdown or Dewey indexing (removed in #20;
  not reintroduced here).
- Google Drive integration (removed in #19).
- Content coverage: this milestone (the v2
  incremental collection architecture replacing
  the Drive export) is a candidate for a blog
  post, and the collect workflow (state-file
  inspection, launchd cadence, late-reply
  verification) a candidate for a tutorial;
  track both post-implementation in the
  `unbound-force/website` repo rather than here.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: A single collector run over a
  conversation containing at least 50,000 messages
  completes with peak heap bounded to a fixed
  budget — no more than one history page and one
  thread page resident (each page at most 200
  messages per the Slack API maximum) — and peak
  heap growth above the pre-run baseline of at
  most 32 MiB, regardless of total message
  count. With realistic test payloads of ~1 KiB
  per message, an O(N) accumulation at 50,000
  messages would be roughly 50 MiB and MUST NOT
  occur.

- **SC-002**: A re-run invoked immediately after a
  successful run, with no new Slack activity,
  emits zero new records, makes zero pushes to
  ingest, and leaves the per-conversation state
  file byte-equal to its pre-run content.

- **SC-003**: A late reply posted to a thread
  whose parent is 30 days older than the
  conversation's last-seen checkpoint is collected
  in the next incremental run and emitted as a
  `MessageRecord` with the correct `thread_ts`.

- **SC-004**: Thread pagination is fully covered:
  a thread with 300 replies spread across 3 pages
  of `conversations.replies` is collected in full
  with every reply emitted exactly once.

- **SC-005**: Message edits are collected as new
  revisions: an edited message (same `ts`,
  changed text, `edited` metadata) emitted in the
  next run has a different `content_sha256` and a
  newer `collected_at` than the prior record for
  that `ts`, and the dedup key distinguishes the
  two.

- **SC-006**: Automated tests using a fake Slack
  client (no live Slack) cover at minimum
  history pagination, inline thread fetch and
  late-reply re-check, edits producing new
  revisions, and the idempotent re-run case, and
  all tests pass.

- **SC-007**: User profile refresh is folded into
  collection: a change to a user's display name
  between runs is observed in the next run as an
  updated user snapshot, without invoking a
  separate `discover` command.

- **SC-008**: Under rate limiting, when the fake
  Slack client returns 429 with `Retry-After` on
  a history or replies call, the collector backs
  off for the indicated duration, retries, and
  completes the run.

## References

- Slack API: `conversations.history`,
  `conversations.replies`, `users.info`
- Existing limiter: `pkg/slackapi/ratelimit.go`
- Credential path: `pkg/chrome` CDP extraction
- Record contract: `pkg/rawrecord` (issue #21,
  commit a306e77)
- Access control: `conversations.json` scope
  (collection-scope layer for collector)
- Architecture: epic jflowers/get-out#18

## Clarifications

- Q: state file format and path on M1 not specified in #23 — JSON file location and naming convention need confirmation -> A: Single JSON file at `~/.get-out/collector-state.json`, honoring the `--config` directory override, replacing the v1 `export-index.json`. Structure: a JSON object keyed by conversation ID, each entry recording the greatest successfully-emitted `ts`, the open-thread map (`thread_ts` → greatest `latest_reply` observed), and per-user `updated` timestamps for profile change detection. Rationale from project conventions: `~/.get-out/` is the canonical root container for all user-specific state (decided in specs/003-distribution — `~/.toolname/` pattern, no XDG), the project stores JSON files with no database (AGENTS.md), and the v1 checkpoint precedent `export-index.json` was created on first run in the config dir — this spec's FR-014 already tightens permissions to 0600 with atomic rename writes. Raw records stay in the separate `raw/{team}/{conversation}/...` tree per the #21 layout; the state file is checkpoint-class state, not raw data. (Dewey-resolved from specs/003-distribution/research)
- Q: exact set of users to refresh on each run — encountered users only, full state-tracked set, or bounded batch — not specified -> A: Full state-tracked set: each run fetches `users.info` for encountered user IDs plus every user tracked in state (the spec's working default — "encountered user IDs (and those tracked in state)"), emitting a snapshot only when that user's `updated` advances. Decision basis: (1) FR-015's goal is catching renames for the `users` table; an encountered-only set repeats v1 `discover`'s skip-known flaw (v1 `fetchUserProfiles` skipped already-known users, so profile changes were never caught) and never catches renames of users who have not posted since the rename; (2) a bounded batch adds round-robin cursor state and batch-size tuning for little gain at this tool's personal-workspace scale, where the state-tracked set is bounded by `conversations.json` scope (typically tens to low hundreds of users) and `users.info` is Tier 4 (~100/min) under the existing rate limiter — affordable within the 15-minute launchd cadence; (3) the empty-run invariant (SC on no external side effects) holds because emission is change-gated: a run in which no user's `updated` advanced emits nothing and pushes nothing. The interactive clarify ask gate deferred this question (automated engine confidence below threshold); the orchestrator decided from the gathered evidence — v1 discover behavior, the epic's 15-minute collection cadence, and the rate-limiter contract. (Dewey-resolved from README)
