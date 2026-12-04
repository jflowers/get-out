# Research: Incremental Streaming Collector
# with Inline Threads

**Feature**: `006-collector-incremental-streaming`
| **Date**: 2026-12-04
| **Branch**: `006-collector-incremental-streaming`
| **Spec**: [spec.md](./spec.md)

All three NEEDS CLARIFICATION markers
in spec.md have been resolved via
the Clarifications section; no open
questions remain. This document
records the design decisions that
eliminated them and the supporting
research for the remaining technical
risks.

---

## Decision 1: Collector State File
Format and Path

### Context

FR-012 requires a small local state
file that replaces the v1
`export-index.json` checkpoint. The
original issue description left the
path, format, and structure open,
which the previous clarify pass
created as a marker.

### Decision: Single JSON file at
`collector-state.json` in the config
dir

**Chosen**: A single JSON object
written to `<configDir>/collector-state.json`,
where `configDir` defaults to
`~/.get-out/` and honors the global
`--config` flag. The file is keyed by
conversation ID and replaces
`export-index.json`.

```json
{
  "C012ABC34D": {
    "last_seen_ts": "1712150400.000100",
    "threads": {
      "1712140000.000200": "1712150399.000300"
    },
    "last_seen_at": "2026-12-04T12:00:00Z"
  },
  "users": {
    "U012ABCDE": 1712150400
  }
}
```

**Rationale**:

- `~/.get-out/` is the canonical root
  container for all user-specific state
  decided in `specs/003-distribution`.
  The `~/.toolname/` pattern was
  chosen over XDG deliberately and is
  documented in AGENTS.md. Placing the
  checkpoint there keeps all mutable
  state in one discoverable directory.
- The project stores JSON files with no
  database (AGENTS.md). JSON keeps the
  checkpoint human-readable, debuggable
  with `jq`, and readable by the later
  ingest receiver without a driver.
- One file versus one-per-conversation:
  a single file makes the 0600 +
  atomic-rename guarantee (FR-014)
  trivial — one `WriteFile` to a temp
  sibling plus `Rename`. Per-conversation
  files would require directory-level
  atomicity that Go's `os.Rename`
  does not guarantee across all
  filesystems.
- Honoring `--config` is required for
  tests: `go test` runs with a temp
  config dir via `--config` and must
  not touch `~/.get-out/`. Deriving the
  path from `config.DefaultConfigDir()`
  and the resolved `configDir` flag
  achieves this with no extra flag.
- Replacing `export-index.json` avoids
  a migration that would keep two
  checkpoint formats. The v1 index
  tracked exported doc IDs, not stream
  cursors, so its schema is not
  forward-compatible. A fresh file with
  a distinct name makes the break
  explicit; a startup warning can note
  an orphaned `export-index.json` if
  desired (non-blocking).

**Rejected alternatives**:

| Alternative | Rejected because |
|-------------|------------------|
| `~/.cache/get-out/state.json` (XDG) | Contradicts 003-distribution's explicit `~/.toolname/` decision; would split state across two roots |
| One file per conversation (`~/.get-out/state/<id>.json`) | Harder to make atomic across all conversations; directory listing races with concurrent readers; no benefit at this scale |
| SQLite (`state.db`) | Adds a database to a project whose AGENTS.md says "JSON files, no database"; overkill for hundreds of entries |
| Keep `export-index.json` and extend it | Couples two unrelated checkpoint eras; v1 index is Drive-era and carries folder/doc IDs that no longer exist |

**Path and temp-file safety** (spec
review iteration 1, HIGH finding):

- The temp file for the atomic rename
  MUST be created with `os.OpenFile`
  `O_CREATE|O_EXCL` — never a plain
  `WriteFile` to a predictable
  `<path>.tmp`, which a pre-planted
  symlink could redirect to an
  arbitrary target.
- The config root resolved from
  `--config` MUST be canonicalized
  (`filepath.Clean`) and the joined
  state path verified to remain inside
  it, so `..` segments cannot escape
  the intended root.
- `Options.TeamID` MUST be validated
  against the rawrecord safe-ID charset
  before any `RecordPath` derivation —
  the same class of validation
  conversation and user IDs already
  receive.

### State file details (see
`data-model.md` for the Go types)

- Top-level keys are conversation IDs;
  a reserved `users` key holds the
  per-user `updated` map. Alternative
  shapes (separate `conversations` and
  `users` top-level keys) were
  considered and rejected — the
  reserved-key shape keeps the file
  flat and avoids a breaking rename if
  a future top-level namespace is added;
  the collector can reserve the key at
  the type level.
- Per-conversation entry: `last_seen_ts`
  (greatest `ts` successfully emitted),
  `threads` (open-thread map:
  `thread_ts` -> greatest
  `latest_reply` observed), and an
  optional per-conversation `last_seen_at`
  for diagnostics. The threads map is
  bounded — only threads that have
  replies — typically 0-20 entries.
- Per-user entry under `users`:
  `user_id` -> `updated` (Slack
  `User.Updated` int64). Only users in
  the full state-tracked set are
  stored; unknown users are added on
  first observation.

### Persistence contract

- Permissions: 0600 via
  `rawrecord.FilePerm` semantics
  (owner-only, constitution VI method b).
  Applied on create via `os.WriteFile`
  with `0600`.
- Atomicity: write to `<path>.tmp` in
  the same directory, `fsync` is not
  required on macOS APFS for this
  durability class, then `os.Rename`.
  On failure the original file is
  untouched. A corrupt file fails fast
  per the edge case — the collector
  reports the path and does not delete
  or overwrite it.
- First run: missing file is treated as
  empty state (all in-scope
  conversations are unseen, `oldest`
  not set). No file is created until
  the first conversation completes
  successfully, preserving the empty-run
  invariant for a run that fails before
  any conversation finishes.

---

## Decision 2: User Refresh Set

### Context

FR-015 says the collector must pick up
profile changes for the `users` table
by fetching `users.info` for
encountered users and those tracked in
state, emitting only when `updated`
advances. The original marker asked
whether that meant encountered-only,
full state-tracked, or a bounded batch.

### Decision: Full state-tracked set

**Chosen**: Each run fetches
`users.info` for every user ID in
`encountered_this_run ∪ state.users`,
deduplicated. Emission is change-gated
— a snapshot is emitted only when the
observed `updated` is strictly greater
than the stored one. User fetch
failures (including `user_not_found`)
are recorded, skipped, and do not abort
message collection.

**Rationale**:

- Encountered-only repeats the v1
  `discover` flaw: `fetchUserProfiles`
  skipped already-known users, so a
  display-name change of a user who
  had not posted since the rename was
  never caught. The whole point of
  folding `discover` into the collector
  (US-4) is to fix that.
- Bounded batch (round-robin N per run)
  adds tuning state (batch size, cursor,
  rotation policy) for little gain at
  this scale. The scope is
  `conversations.json`, typically tens
  to low hundreds of users in a personal
  workspace. `users.info` is Slack Tier
  4 (~100/min) under the existing rate
  limiter — affordable within the
  15-minute launchd cadence even for a
  burst refresh of 200 users.
- The empty-run invariant holds because
  emission is gated on `updated`
  advancing. A run with no renames
  fetches but emits nothing and pushes
  nothing, satisfying SC-002 and the
  "no external side effects on empty
  run" NFR.

**Rejected alternatives**:

| Alternative | Rejected because |
|-------------|------------------|
| Encountered-only | Misses renames of users who have not posted since the rename; reproduces the v1 bug |
| Bounded batch with cursor | Adds round-robin state and tuning for little gain at personal-workspace scale; harder to reason about staleness |
| `users.list` on every run | Over-fetches the entire workspace, including users outside `conversations.json` scope; violates the scope-as-access-control principle |

### Failure handling

- `users.info` is called sequentially
  through the shared limiter (Tier 4,
  600ms baseline). Sequential avoids
  burst 429s; concurrency is not needed
  — user count is low and messages are
  the priority.
- A per-user error is typed via
  `IsNotFoundError` — a deleted user
  is removed from the tracked set on
  next successful state write; other
  errors leave the stored `updated`
  unchanged.

---

## Decision 3: Bounded-Memory
Streaming Model

### Context

US-1 and FR-004/FR-020 require that
peak heap not grow with N: only one
history page and one thread page may be
resident at a time. The existing
`GetAllMessages` callback pattern
accumulates pages via a caller-supplied
callback but is not itself bounded
unless callers stream.

### Decision: Callback-per-page with
explicit pagination loop

**Chosen**: The collector does not call
`GetAllMessages`. It owns the
pagination loop directly: call
`GetConversationHistory` with `oldest`
set from `last_seen_ts`, handle the
page, emit its records, release the
page, then follow `next_cursor` while
`has_more` is true. Thread pages follow
the same pattern via
`GetConversationReplies` with its own
cursor chain, exhausted before returning
to history pagination.

```go
// Sketch — not the final signature
for hasMore {
    page, err := c.GetConversationHistory(ctx, id,
        &slackapi.HistoryOptions{
            Oldest: state.LastSeenTS, // empty on first run
            Cursor: cursor,
            Limit:  200,
        })
    // emit page.Messages one by one
    // fetch inline threads for messages
    //   with reply_count > 0 etc.
    cursor = page.ResponseMetadata.NextCursor
    hasMore = page.HasMore && cursor != ""
}
```

**Rationale**:

- Direct ownership of the loop lets the
  collector enforce the one-page
  invariant: after `emit(page)` returns,
  the slice is no longer referenced.
  `GetAllMessages` also streams via a
  callback, but its signature hides the
  `Oldest`/`Cursor` plumbing and ties
  the collector to a helper that was
  written for batch export, not
  incremental streaming.
- `oldest` set to "just after last_seen_ts"
  per FR-005: the Slack `oldest` param
  is inclusive, so the collector passes
  `last_seen_ts` and skips any message
  whose `ts` is `<=` stored
  `last_seen_ts` within the returned
  page, rather than trying to synthesize
  a `ts+epsilon` string. This handles
  the case where Slack returns the
  boundary message again.
- Empty page with `has_more: true` is
  handled per the edge case: advance
  via cursor, do not treat as
  completion.
- Out-of-order `ts` within a page:
  records are emitted in observed order;
  `last_seen_ts` advancement is derived
  from the greatest `ts` seen across
  all pages and threads in the run, not
  page order.

**Rejected alternatives**:

| Alternative | Rejected because |
|-------------|------------------|
| Reuse `GetAllMessages` with `oldest: last_seen_ts` | Hides cursor state; forces the collector to buffer through a callback that was designed for full-history loads; harder to interleave thread fetches |
| Accumulate then emit | Violates SC-001/Memory Bound NFR; exhausts M1 heap on large conversations |
| Concurrent page fetch | Slack cursor pagination is strictly sequential — cursor N+1 is only known after page N |

### Memory bounding argument

- One history page: `limit=200` messages,
  each ~1-2KB JSON, ~400KB max.
- One thread page: `limit=200` replies,
  same size class.
- State file: a few KB (hundreds of
  conversation entries, each a handful
  of thread timestamps, plus the user
  map).
- No message is retained after its page
  is emitted; Go GC can reclaim the
  slice. Peak heap is O(page size), not
  O(N).

---

## Decision 4: Thread Re-Check
via `latest_reply`

### Context

FR-006/FR-007 require inline thread
fetch when a message indicates replies
and re-check of old threads when
`latest_reply` advances. FR-007 says
comparison is Slack `ts` string
comparison.

### Decision: String `>` on
`latest_reply` gated by stored map

**Chosen**:

1. When a streamed message has
   `reply_count > 0`, `reply_users`
   present, or `thread_ts == ts`, the
   collector fetches the thread inline
   via `conversations.replies` and emits
   each reply as a `MessageRecord` with
   `thread_ts` set to the parent `ts`.
2. For re-check: maintain `threads:
   thread_ts -> latest_reply_seen`. On
   each run, if the `latest_reply` field
   observed on the parent message in
   history is lexicographically greater
   than the stored value for that
   `thread_ts`, fetch the thread. If
   `latest_reply` is malformed (does not
   match `^[0-9]+\.[0-9]+$`), treat it as
   newer than stored and re-check — per
   the edge case, malformed IDs must not
   crash the run.
3. Within a re-checked thread, emit only
   replies whose `ts` is greater than
   the stored `latest_reply` for that
   thread. This keeps edits (same `ts`,
   different `content_sha256`) out of
   the thread path — they are handled
   by the edit path (FR-017) on history
   re-observation, not thread re-check.

**Rationale**:

- Slack `ts` strings are
  `seconds.microseconds` with fixed
  6-digit subsecond; lexicographic `>`
  matches numeric `>` without parsing.
  String comparison avoids
  float-precision pitfalls and is what
  FR-007 prescribes.
- `latest_reply` is the cheapest signal
  of thread activity Slack provides;
  it avoids enumerating all threads via
  a hypothetical `conversations.list`
  plus per-thread poll.
- Malformed-tolerant behavior follows
  the edge case — treat-as-newer is
  safe (one extra fetch) versus crash
  or silent drop.

**Rejected alternatives**:

| Alternative | Rejected because |
|-------------|------------------|
| Re-fetch every thread with `thread_ts` present | O(threads) fetches on every run, even when nothing changed; violates the 15-minute bounded-work goal |
| Compare `reply_count` only | `reply_count` can stay the same when a reply is edited or a late reply arrives concurrently; `latest_reply` is the precise signal |
| Store all seen `ts` per thread | Unbounded state growth; the single greatest `latest_reply` suffices for the incremental invariant |

---

## Decision 5: Rate-Limit
Integration

### Context

FR-016 requires reuse of the existing
`pkg/slackapi/ratelimit.go` limiter and
handling of 429 with `Retry-After`
backoff. The collector issues
`conversations.history`,
`conversations.replies`, and
`users.info` calls in a burstier
pattern than v1's mostly-sequential
export.

### Decision: Share one
`RateLimiter` instance

**Chosen**: The collector creates one
`slackapi.NewBrowserClient` via
`pkg/chrome` credential extraction and
reuses its embedded `RateLimiter`
(default tier intervals, with
`conversations.history` and
`conversations.replies` at Tier 3 /
1200ms, `users.info` at Tier 4 / 600ms).
All calls go through `client.request`
which already implements `Wait` +
`RecordSuccess`/`RecordRateLimit` with
up to 3 retries on 429. No concurrent
API calls are issued — the collector is
sequential: one history page, then its
threads sequentially, then next page.

**Rationale**:

- The limiter is already tested and
  handles per-endpoint pacing plus
  exponential backoff with
  `Retry-After`. Reusing it satisfies
  FR-016 without new code.
- Sequential calls through a single
  limiter prevent the burst-thread
  scenario from exceeding pacing: each
  `conversations.replies` call waits
  its 1200ms interval, matching SC-008.
- No concurrent calls means no Bypass:
  the "MUST NOT issue concurrent calls
  that bypass the limiter" clause is
  satisfied trivially.

**Rejected alternatives**:

| Alternative | Rejected because |
|-------------|------------------|
| Own limiter/own retry loop | Duplicates `ratelimit.go`; risks drift from the canonical intervals |
| Concurrent thread fetches with limiter | Would require `errgroup` + semaphore and careful token-level concurrency; not needed for the 15-minute window and adds complexity for little throughput gain |
| Custom sleep on 429 | Ignores the shared `RateLimiter.RecordRateLimit` path; would leave the interval unadjusted for subsequent calls |

---

## Decision 6: Record Emission
Contract

### Context

FR-009/FR-010 require every emitted
message to be a `pkg/rawrecord.MessageRecord`
validating against the embedded
`raw-record.schema.json` (draft 2020-12,
version 1) and filed at the
`RecordPath` location with
`content_sha256` over the pre-redaction
canonical JSON.

### Decision: Use `pkg/rawrecord`
verbatim

**Chosen**:

- Construct `MessageRecord` per the
  `pkg/rawrecord/record.go` struct tags
  — every field enumerated in
  `data-model.md`. Required identity
  patterns (`^[A-Z0-9]+$` for team and
  conversation IDs, `^[0-9]+\.[0-9]+$`
  for `ts`) and null-vs-array
  invariants are enforced by
  `Validate`/`ValidateBytes`.
- Derive `content_sha256` via
  `rawrecord.ContentHash(raw)` over the
  pre-redaction `json.RawMessage` of
  the Slack message object. This is
  before any redaction is applied per
  FR-010/#22 semantics.
- Apply redaction via `StripRaw` and
  the redaction pipeline (#22) when
  configured before emission; when
  unconfigured emit with
  `redaction.redacted: false`. Records
  with unredacted content must not leave
  the collector when redaction is on
  (FR-011).
- Derive on-disk identity via
  `rawrecord.RecordPath` — UTC day
  bucket of the record's own `ts`.
- The collector performs no file I/O
  itself beyond the state file; it calls
  an injected `RecordEmitter` (see
  `contracts/collector.md`) that the
  caller wires to the ingest transport
  or local `raw/` tree writer. This
  keeps the collector transport-agnostic.

**Rationale**:

- The `pkg/rawrecord` contract is
  upstream of this change (commit
  a306e77). Reusing it verbatim ensures
  emitted records are ingest-valid
  (FR-009/FR-010) and avoids a second
  schema.

---

## Decision 7: Edit, Delete,
and Tombstone Handling

### Context

FR-017/FR-018 and several edge cases
cover edits, deletes, and malformed
messages. Edits must be new revisions
(same `ts`, new `content_sha256`),
deletes must be tombstones
(`deleted: true`), and deletes must use
the `rawrecord` contract's `deleted`
flag, not Slack subtype interpretation.

### Decision: Content-hash-driven
edit detection; tombstone on
`subtype: message_deleted`

**Chosen**:

- Edit: when a re-observed message has
  `ts` already seen (i.e., `ts <=`
  stored `last_seen_ts`) but its
  `ContentHash` differs from any prior
  record for that `(conversation_id,
  ts)` pair, emit a new `MessageRecord`
  with the same `ts`, updated `text`,
  `edited` field, and a newer
  `collected_at`. The dedup key
  (`conversation_id/ts/content_sha256`)
  distinguishes the two; the collector
  does not try to deduplicate edits
  away. This satisfies FR-017 and the
  edge case about `edited` presence.
- Delete: when Slack returns
  `subtype: message_deleted` or
  `conversations.replies` indicates a
  deleted parent (`thread_not_found`
  variant per the edge case), emit a
  tombstone `MessageRecord` with
  `deleted: true`, preserving `ts` and
  `conversation_id` per the rawrecord
  contract. Deleted-thread re-fetch is a
  no-op per the edge case.
- Edited-message `content_sha256` is the
  dedup-friendly signal: two records
  with the same `ts` but different
  `content_sha256` are intentionally
  distinct; downstream dedup keeps both.

**Rationale**:

- Content hashing is the same
  mechanism the layout uses for dedup,
  so edit-as-new-revision composes with
  it: the new revision simply has a
  different dedup key.

---

## Decision 8: Failure
Isolation and Atomic State
Writes

### Context

FR-013 and the edge cases require that
state advance only after a
conversation's pages and threads are
fully emitted, that one conversation's
failure does not abort others, and that
state writes are atomic with 0600
permissions.

### Decision: Per-conversation
commit; shared state buffer

**Chosen**:

1. Maintain an in-memory copy of the
   full collector state at run start
   (read once, validate, fail fast if
   corrupt per the edge case — report
   path, do not delete/overwrite).
2. For each conversation in scope
   (deduplicated, sorted for
   determinism):
   - Stream history pages and inline
     threads, accumulating candidate
     state mutations (`next_last_seen_ts`,
     `next_threads`, user `updated`
     advances) in a per-conversation
     staging area.
   - Emit records through the emitter;
     if any page/thread fetch fails
     (typed via `classifyError`), record
     the error in a per-conversation
     `RunResult` and skip advancing that
     conversation's checkpoint — continue
     to the next conversation (failure
     isolation).
   - On success (all pages and threads
     fully emitted), promote staged
     mutations into the in-memory state.
3. After all conversations, if at least
   one conversation advanced, write the
   state file atomically: `WriteFile` to
   `<path>.tmp` with `0600`, then
   `Rename`. If nothing advanced (empty
   run), do not touch the file at all —
   byte-equal is trivially true.
4. Interrupt handling: SIGINT/SIGTERM
   cancels the context; the in-flight
   conversation's staging is discarded
   and no state is written for it,
   satisfying the edge case about torn
   writes and resume-from-prior
   checkpoint.

**Rationale**:

- Staging + promote-after-success is
  the minimal mechanism that satisfies
  "only durably advance after fully
  emitted" without per-page fsync
  overhead. Per-page fsync would be
  more durable but slower and is not
  required — the spec allows re-fetch
  of the last page on resume.
- Shared limiter is not isolated per
  conversation — it is global to the
  run, which is correct: rate limits
  are per workspace, not per
  conversation.

---

## Decision 9: Test Double
and Coverage Strategy

### Context

FR-021/SC-006 require fake-client tests
covering pagination, thread re-check,
edits, and idempotent re-run. SC-001
requires a bounded-memory proof.

### Decision: Interface-segregated
fake `SlackClient` + `RecordEmitter`

**Chosen**:

- Define a narrow `SlackClient`
  interface in `pkg/collector` (see
  `contracts/collector.md`) with
  only the methods the collector calls:
  `GetConversationHistory`,
  `GetConversationReplies`, `GetUserInfo`.
  The real `*slackapi.Client` satisfies
  it; tests use a hand-written fake
  that returns canned pages, drives
  cursor chains, and can inject 429s
  with `Retry-After`.
- Define `RecordEmitter` as
  `Emit(ctx, *rawrecord.MessageRecord)
  error` and `StateStore` as the
  read/write surface for the collector
  state file. Both are injected, so
  tests run with in-memory stores and
  never touch disk or Slack.
- Memory bound: SC-001 is validated by
  a benchmark with 50,000 synthetic
  messages across many cursors that
  asserts peak heap via
  `runtime.ReadMemStats` stays under a
  fixed budget and does not grow with N
  when the page size is held constant.
  This is an integration-style test,
  not a unit test of a single function.

**Rationale**:

- Interface segregation keeps the fake
  small and focused; the collector
  does not depend on the full
  `slackapi.Client` surface
  (`ListConversations`, `DownloadFile`,
  etc.).

---

## Open Risks

No open research questions remain.
The following are implementation risks
to watch during the build:

- **Launchd integration** (out of scope
  for this change but adjacent): the
  collector must exit cleanly and report
  a per-conversation summary for the
  launchd log. The `RunResult` type in
  `data-model.md` is the structured
  summary; formatting is a thin CLI
  responsibility.
- **Ingest transport** (issue #24): the
  collector's `RecordEmitter` is the
  seam. Until #24 lands, a local
  `raw/` tree writer can satisfy the
  emitter contract without changing the
  collector.

