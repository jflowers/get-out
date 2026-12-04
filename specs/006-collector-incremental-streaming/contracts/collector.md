# Contract: pkg/collector
# Interfaces

**Feature**: `006-collector-incremental-streaming`
| **Date**: 2026-12-04
| **Branch**: `006-collector-incremental-streaming`

This contract defines the interfaces
`pkg/collector` depends on and exposes.
It is the spec-phase interface
contract for Phase 1 — not the final
GoDoc, but the committed surface the
implementer must satisfy.

---

## SlackClient

Narrow interface over the Slack API
surface the collector needs. The real
`*slackapi.Client` satisfies it via
structural typing; tests supply a fake.

```go
// SlackClient is the Slack API surface
// pkg/collector requires. Methods are a
// strict subset of pkg/slackapi.Client
// so the real client satisfies it
// without adaptation.
type SlackClient interface {
    // GetConversationHistory returns one
    // page of conversations.history.
    // opts.Oldest is "" on first run
    // (FR-005: MUST NOT set oldest when
    // no state exists for the
    // conversation). The collector
    // advances pages via
    // resp.ResponseMetadata.NextCursor
    // while resp.HasMore is true.
    GetConversationHistory(
        ctx context.Context,
        channelID string,
        opts *slackapi.HistoryOptions,
    ) (*slackapi.HistoryResponse, error)

    // GetConversationReplies returns one
    // page of conversations.replies for
    // the thread rooted at threadTS in
    // channelID. The collector follows
    // NextCursor until HasMore is false
    // (FR-008).
    GetConversationReplies(
        ctx context.Context,
        channelID, threadTS string,
        opts *slackapi.RepliesOptions,
    ) (*slackapi.RepliesResponse, error)

    // GetUserInfo returns the user
    // profile for userID, including the
    // Updated field that drives the
    // change-gated emission (FR-015).
    GetUserInfo(
        ctx context.Context,
        userID string,
    ) (*slackapi.User, error)
}
```

**Error contract**: callers classify
errors via `slackapi` helpers:

- `IsRateLimitError(err)` and
  `*RateLimitError.RetryAfter` — the
  shared limiter already handles 429
  retry, but the collector must surface
  exhausted retries (FR-016) with
  endpoint + retry count.
- `IsAuthError(err)` — fail fast; the
  run cannot continue.
- `IsNotFoundError(err)` — covers
  `channel_not_found`, `user_not_found`,
  `thread_not_found`, `message_not_found`;
  `thread_not_found` is a no-op per the
  edge case.
- `*APIError` / `*NotFoundError` for
  per-conversation failure isolation
  (FR-013 edge case: record the error,
  continue to the next conversation).

**Pagination invariants** (mirrors
edge cases):

- Empty page with `has_more: true` and
  a `next_cursor` — advance via the
  cursor, do not treat as completion.
- Out-of-order `ts` within a page —
  emit in observed order; advance
  `last_seen_ts` from the greatest `ts`
  seen overall.

---

## RecordEmitter

Where `MessageRecord` values go. The
collector is transport-agnostic; the
caller wires this to ingest (#24) or a
local writer.

```go
// RecordEmitter receives one validated
// MessageRecord. The record's
// content_sha256 is already computed
// over the pre-redaction raw object and
// redaction has been applied when
// configured (FR-009 through FR-011).
type RecordEmitter interface {
    Emit(
        ctx context.Context,
        r *rawrecord.MessageRecord,
    ) error
}
```

**Contract**:

- `r` is non-nil and validates against
  `raw-record.schema.json` at version 1
  (`r.Validate()` must pass).
- `r.ContentSHA256` is the lowercase
  hex SHA-256 of the pre-redaction
  canonical JSON (`rawrecord.ContentHash`).
- `r.Raw` is the possibly-stripped raw
  Slack object (after `StripRaw` /
  redaction when applicable).
- `r.ThreadTS` is non-nil only for
  thread replies, set to the parent `ts`
  (FR-006).
- Edits: same `ts` with a new
  `content_sha256` and `edited` fields;
  the dedup key
  `conversation_id/ts/content_sha256`
  distinguishes revisions (FR-017).
- Deletes: `r.Deleted == true`
  tombstone preserving `ts` and
  `conversation_id` (FR-018).
- The emitter may append to
  `raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`
  per `RecordPath` with 0600/0700 perms,
  or POST to ingest — the collector does
  not care.

**Failure**: `Emit` errors are treated
as per-conversation failures — the
conversation's checkpoint does not
advance and the error is recorded in
`ConversationResult.Err`.

---

## UserEmitter (optional companion)

User profile snapshots have a different
shape than `MessageRecord`. If #24
defines a distinct ingest path for
them, they go through a companion
interface:

```go
type UserEmitter interface {
    EmitUser(
        ctx context.Context,
        u *slackapi.User,
    ) error
}
```

If no distinct path exists, the
collector may multiplex users through
`RecordEmitter` with a sentinel
`conversation_id` or defer user ingest
until #24 decides. The interface exists
so the choice does not force a
collector rewrite.

---

## StateStore

Persistence of `collector-state.json`.

```go
// StateStore is the read/write surface
// for the per-conversation checkpoint
// file.
type StateStore interface {
    // Load reads and validates the state
    // file. Missing file returns an
    // empty CollectorState with no error
    // (first-run case, edge case).
    // Corrupt/unreadable file returns a
    // non-nil error naming the path and
    // MUST NOT be recovered by deleting
    // the file (edge case).
    Load() (*CollectorState, error)

    // Save persists state atomically
    // with 0600 perms (write to temp
    // file + rename). Only called when
    // at least one conversation advanced
    // — empty runs do not call Save so
    // byte-equal holds (SC-002).
    Save(state *CollectorState) error
}
```

**Default implementation**:

```go
// FileStateStore persists state at Path
// with 0600 + atomic rename (FR-014).
type FileStateStore struct {
    Path string // e.g. ~/.get-out/collector-state.json
}
func (s *FileStateStore) Load() (*CollectorState, error)
func (s *FileStateStore) Save(*CollectorState) error
```

- `Path` derives from `config.DefaultConfigDir()`
  / the resolved `--config` flag —
  honoring the `--config` override per
  the FR-012 clarification. The config
  root MUST be canonicalized
  (`filepath.Clean`) and the joined
  state path verified to remain inside
  it, so `..` segments in `--config`
  cannot escape the intended root.
- `Save` creates the temp file with
  `os.OpenFile` `O_CREATE|O_EXCL|O_WRONLY`
  and `0600` — the exclusive create
  rejects a pre-planted `<path>.tmp`
  symlink — writes, closes, then
  `os.Rename`. A torn write cannot
  corrupt the original.
- Missing file → empty state, not an
  error.

**Test double**: `MemoryStateStore`
backed by `map[string]*ConversationState`
and `UserState`; `Save` snapshots to an
exported `Writes` counter for SC-002
assertions (`Writes == 0` on empty
re-run).

---

## Redactor

Redaction pipeline from #22 (if landed;
otherwise `nil` and records emit with
`redacted: false` per FR-011).

```go
// Redactor applies the redaction policy
// to a Slack message and returns the
// redaction metadata, the
// possibly-stripped raw object, and the
// post-redaction text. It is the
// collector's single call site for #22.
type Redactor interface {
    Redact(msg slackapi.Message) (
        info rawrecord.RedactionInfo,
        strippedRaw json.RawMessage,
        text *string,
    )
}
```

When `nil`, the collector constructs
`RedactionInfo{Redacted: false,
Categories: []}` and passes the raw
object unchanged.

---

## Collector

Public surface (see `data-model.md`
for the full Go types).

```go
func New(opts Options) (*Collector, error)
func (c *Collector) Run(ctx context.Context) (*RunSummary, error)
```

`Options` carries `ConfigDir`, `Client`,
`Scope`, `Emitter`, `Redactor`,
`TeamID`. `Run` is the single entry
point suitable for launchd — starts
from state, does bounded work, exits
with `RunSummary` + `error`.

---

## CLI Contract

New `collect` command (exact flag
naming subject to implementer, but the
behaviors below are required):

```text
get-out collect [--config <dir>]

Reads collection scope from
  <configDir>/conversations.json
Loads checkpoint from
  <configDir>/collector-state.json
Streams history + threads + users via
  the existing browser session
Emits via RecordEmitter
Writes checkpoint atomically
Prints a per-conversation summary to
  stdout/stderr
Exit code: 0 on success or partial
  success (at least one conversation
  succeeded), non-zero only if scope
  is missing, state is corrupt, or
  every conversation failed
```

Existing commands (`init`, `doctor`,
`setup-browser`, `status`) are
unchanged except `doctor` may add a
state-file health note (orphaned
`export-index.json` warning, corrupt
`collector-state.json` detection) and
`status` may eventually report the
collector checkpoint — both non-blocking
for this change.

---

## Behavioral Scenarios
(acceptance-linked)

These scenarios are the contract tests;
they mirror the spec's acceptance
criteria and must pass with a fake
`SlackClient` + `MemoryStateStore` +
`MemoryEmitter`.

### SC-002: Idempotent re-run

```text
Given a prior run stored last_seen_ts
  for C1 and the Slack API is unchanged
When the collector re-runs
Then it emits zero records, makes zero
  emitter calls, and the state file is
  byte-equal before and after
```

### SC-003: Late thread reply

```text
Given a thread whose parent ts is 30
  days older than last_seen_ts but
  whose latest_reply is newer than
  stored
When the collector runs
Then it re-fetches the thread and emits
  only the new replies with correct
  thread_ts
```

### SC-004: Thread pagination

```text
Given a thread with 300 replies across
  3 pages of conversations.replies
When the collector fetches it
Then it follows next_cursor to
  exhaustion and emits every reply once
```

### SC-005: Edit as new revision

```text
Given a message re-observed with the
  same ts but changed text (edited)
When the collector runs
Then it emits a new MessageRecord with
  a different content_sha256 and a newer
  collected_at; the dedup key
  distinguishes the two
```

### SC-008: Rate-limit backoff

```text
Given the fake Slack client returns
  429 with Retry-After on a history or
  replies call
When the collector runs
Then it backs off for the indicated
  duration, retries, and completes
```

