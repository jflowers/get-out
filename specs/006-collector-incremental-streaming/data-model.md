# Data Model: Incremental Streaming
# Collector with Inline Threads

**Feature**: `006-collector-incremental-streaming`
| **Date**: 2026-12-04
| **Branch**: `006-collector-incremental-streaming`
| **Spec**: [spec.md](./spec.md)
| **Research**: [research.md](./research.md)

---

## Entity Overview

```text
CollectorStateFile (collector-state.json)
├── ConversationState[conversation_id]
│   ├── LastSeenTS
│   ├── LastSeenAt (collected_at of the record that set it)
│   └── ThreadState[thread_ts] -> LatestReply
└── UserState[user_id] -> Updated

Collector (pkg/collector)
├── CollectionScope (from conversations.json)
├── SlackClient (interface)
├── RecordEmitter (interface)
├── StateStore (interface)
├── Redactor (interface, from #22 when present)
└── RateLimiter (shared via SlackClient)

MessagePage (conversations.history / conversations.replies)
CollectorRunResult (per-run summary)
UserProfileSnapshot (users.info at collection time)
```

---

## ConversationState

Per-conversation checkpoint. One entry
per conversation ID in the collector
state file. The file as a whole is
hundreds of entries, not message
history.

**Package**: `pkg/collector`
**Persisted in**: `collector-state.json`
at `<configDir>/collector-state.json`
(default `~/.get-out/`), honoring the
global `--config` override. See Decision
1 in `research.md`.

```go
// ConversationState is the persisted
// checkpoint for one conversation.
type ConversationState struct {
    // LastSeenTS is the greatest Slack
    // ts successfully emitted for this
    // conversation, as a Slack timestamp
    // string matching
    // ^[0-9]+\.[0-9]+$. Empty on first
    // run (no state for this
    // conversation yet).
    LastSeenTS string `json:"last_seen_ts"`

    // LastSeenAt is the RFC 3339 UTC
    // timestamp at which LastSeenTS was
    // recorded (the collected_at of the
    // record that advanced the
    // checkpoint). Used for diagnostics
    // and empty-run validation; not used
    // for pagination decisions.
    LastSeenAt string `json:"last_seen_at,omitempty"`

    // Threads maps open threads keyed by
    // parent thread_ts to the greatest
    // latest_reply observed for that
    // thread. Only threads that have
    // replies are present; typically
    // 0-20 entries. A thread that has
    // never had a reply is absent.
    //
    // The value is a Slack ts string.
    // Comparison is lexicographic >
    // per FR-007. Malformed values
    // (not matching ^[0-9]+\.[0-9]+$)
    // are treated as newer than stored
    // when observed on the wire — see
    // edge case in spec.
    Threads map[string]string `json:"threads,omitempty"`
}
```

**Invariants**:

- `LastSeenTS` is empty or matches
  `^[0-9]+\.[0-9]+$`.
- Each key in `Threads` matches
  `^[0-9]+\.[0-9]+$` (a `thread_ts`);
  each value matches the same or is
  treated as newer if malformed on the
  wire.
- `Threads` never contains an entry
  whose `thread_ts` equals a deleted
  parent that returned
  `thread_not_found` — such threads
  are not created or are left absent.

**Lifecycle**:

- Created on first successful emission
  for a conversation (first run or a
  newly-added scope entry).
- `LastSeenTS` advances only after the
  conversation's history pages and
  inline thread fetches have been fully
  emitted (FR-013). Staging + promote
  pattern (see research Decision 8).
- `Threads` entries are added when a
  parent with replies is first observed
  and updated when `latest_reply`
  advances. No eviction — thread count
  is bounded by actual threads.
- Never shrinks except for deleted
  threads/users (see below).

---

## ThreadState

Conceptually one entry in
`ConversationState.Threads`; not a
standalone struct in the JSON file but
documented here for the re-check
decision.

```go
// ThreadState is the per-thread entry
// inside ConversationState.Threads.
// In the JSON file it is the map value
// (thread_ts -> latest_reply); this
// struct names the fields for
// documentation and the in-memory
// representation.
type ThreadState struct {
    // ThreadTS is the parent message ts
    // (the map key on the wire).
    ThreadTS string `json:"thread_ts"`

    // LatestReplySeen is the greatest
    // latest_reply observed for this
    // thread. String comparison per
    // FR-007.
    LatestReplySeen string `json:"latest_reply_seen"`
}
```

**Re-check rule** (FR-007): if the
`latest_reply` observed on a history
parent is lexicographically greater than
`LatestReplySeen` for that `thread_ts`,
the thread is re-fetched. If the
observed value is malformed, re-fetch
unconditionally. Threads whose value
has not advanced are not re-fetched.

---

## UserState

Per-user `updated` tracker. Stored
under the reserved `users` top-level
key in `collector-state.json`.

```go
// UserState maps user IDs to their
// last-observed updated timestamps.
type UserState map[string]int64
```

Wire shape inside `collector-state.json`:

```json
{
  "C012ABC34D": { "...": "..." },
  "users": {
    "U012ABCDE": 1712150400,
    "U098ZABCD": 1712140000
  }
}
```

Top-level keys matching
`^[CDGW][A-Z0-9]+$` are conversation
states; the single reserved key `users`
holds the user map. The type-level
helper `IsConversationKey` distinguishes
them; future top-level namespaces must
reserve new keys the same way.

**Fields**:

- Key: Slack user ID, matching
  `^U[A-Z0-9]+$`.
- Value: `User.Updated` int64
  (seconds since Unix epoch) as
  returned by `users.info`. Monotonically
  increasing per the spec assumption.

**Update rule**: after a successful
`users.info` fetch, if `user.Updated >
stored`, record `user.Updated` and emit
a user snapshot; otherwise skip
emission. See FR-015 and research
Decision 2.

---

## CollectorStateFile

The on-disk shape of
`collector-state.json`.

```go
// CollectorState is the full contents
// of collector-state.json. Conversation
// keys are ^[CDGW][A-Z0-9]+$; the
// reserved key "users" holds the user
// map.
type CollectorState struct {
    Conversations map[string]*ConversationState `json:"-"`
    Users         UserState                    `json:"-"`
}

// MarshalJSON implements json.Marshaler
// so the reserved "users" key and the
// conversation keys serialize into one
// flat JSON object.
func (s *CollectorState) MarshalJSON() ([]byte, error)

// UnmarshalJSON implements
// json.Unmarshaler and partitions the
// flat object back into Conversations
// and Users, validating that each key
// matches its expected pattern.
func (s *CollectorState) UnmarshalJSON(data []byte) error
```

**Validation on load**:

- Each top-level key is either a valid
  conversation ID (`^[CDGW][A-Z0-9]+$`)
  or exactly `users`.
- `last_seen_ts` values, if non-empty,
  match `^[0-9]+\.[0-9]+$`; malformed
  values fail the file as corrupt — the
  collector reports the path and does
  not delete/overwrite per the edge
  case. No silent repair.
- Missing file: treated as empty state
  (first run). No error.
- Corrupt/unreadable file: fail fast
  with an error naming the path; do not
  delete or overwrite.

**Persistence invariants** (FR-014):

- Permissions: 0600 (owner-only) on
  the temp file.
- Atomicity: create `<path>.tmp` in
  the same directory with
  `os.OpenFile` `O_CREATE|O_EXCL|O_WRONLY`
  and `0600` (the exclusive create
  rejects a pre-planted symlink),
  write, close, then `os.Rename`.
  Torn-write leaves the original intact.
- Byte-equal on empty run: if no
  conversation advances, do not touch
  the file (no mtime change, no new
  bytes).

---

## CollectionScope

Ordered, deduplicated set of
conversation IDs that the collector is
allowed to archive. This is the
on-collector access-control boundary.

**Source**: `conversations.json` at
`<configDir>/conversations.json`,
loaded via `config.LoadConversations`.

```go
// CollectionScope is the ordered,
// deduplicated set of conversation IDs
// the collector is authorized to fetch.
type CollectionScope struct {
    IDs []string
    // ByID holds the ConversationConfig
    // entries keyed by ID for callers
    // that need name/type metadata.
    ByID map[string]config.ConversationConfig
}
```

**Load rules**:

- Read `conversations.json` and filter
  to entries where `Export == true`.
- Deduplicate by ID — duplicate IDs in
  the file collapse to one entry per
  the edge case.
- Validate that at least one entry
  remains; missing or empty scope fails
  fast with an error naming the missing
  scope (FR-003, US-5).
- Never call `conversations.list` to
  discover additional conversations;
  never emit for an unlisted ID even if
  observed via a future API surface.
- The `<configDir>` used to resolve
  `conversations.json` MUST pass the
  same canonicalization as the state
  path: `filepath.Clean` is applied and
  the resolved path is verified to
  remain under the canonical config
  root; a `--config` value containing
  traversal segments (`..`) is rejected
  at load time (see the state-file path
  safety rules above).

---

## MessagePage

One cursor-delimited response from
`conversations.history` or
`conversations.replies`.

**Package**: `pkg/slackapi`
(already exists) — `HistoryResponse`
and `RepliesResponse` with
`Messages []Message`, `HasMore bool`,
`ResponseMetadata.NextCursor string`.

**Collector handling**:

- Pages are streamed: one page is
  emitted and released before the next
  is fetched (FR-004, FR-020).
- Empty page with `has_more: true`:
  advance via cursor; do not treat as
  completion.
- Out-of-order `ts` within a page:
  emit in observed order; advance
  `last_seen_ts` from the greatest `ts`
  seen across all history pages (thread
  replies excluded, per
  `openspec/changes/checkpoint-excludes-replies`
  FR-007).
- Cursor exhaustion: `has_more` false
  or `next_cursor` empty terminates
  pagination for that conversation/
  thread independently (FR-008).

---

## UserProfileSnapshot

The `users.info` response for one user
at collection time.

**Package**: `pkg/slackapi` — `User`
with `ID`, `Name`, `RealName`,
`Profile.DisplayName`, `Updated`, and
image fields.

**Collector handling**:

- Fetch set: `encountered ∪
  state.users` per research Decision 2,
  deduplicated, sequentially through the
  shared limiter (Tier 4, 600ms).
- Emission gated on `updated` advancing:
  only when `fetched.Updated >
  stored[uid]` is a snapshot emitted.
- The snapshot's on-disk destination is
  TBD pending #24's ingest target; the
  collector emits it through the same
  `RecordEmitter` seam as messages or a
  companion `UserEmitter` if the shape
  differs. The data-model contract is
  the Slack `User` object itself.

---

## Collector

The orchestrating package. Single
responsibility: stream history, fetch
threads, refresh users, apply redaction,
emit records, and advance state.

**Package**: `pkg/collector`
**Depends on**: `pkg/chrome`,
`pkg/slackapi`, `pkg/rawrecord`,
`pkg/config`

```go
// Collector orchestrates incremental
// streaming collection.
type Collector struct {
    client   SlackClient
    scope    CollectionScope
    state    *CollectorState
    emitter  RecordEmitter
    store    StateStore
    redactor Redactor // nil when unconfigured
    teamID   string   // from auth.test
}

// Options configures a Collector.
type Options struct {
    ConfigDir string        // for state file path
    Client    SlackClient   // required; usually *slackapi.Client
    Scope     CollectionScope
    Emitter   RecordEmitter // required
    Redactor  Redactor      // nil when redaction unconfigured
    TeamID    string
}

// New creates a Collector from Options.
// It validates scope is non-empty,
// TeamID against the rawrecord safe-ID
// charset (RecordPath's team segment
// must never carry traversal bytes),
// and returns an error otherwise.
func New(opts Options) (*Collector, error)

// Run executes one incremental
// collection pass over all in-scope
// conversations. It is suitable for
// 15-minute launchd scheduling: it
// starts from state, does bounded work,
// and exits with a per-conversation
// summary.
func (c *Collector) Run(ctx context.Context) (*RunSummary, error)
```

**Dependencies are interfaces** (see
`contracts/collector.md`) so tests can
inject fakes without a live Slack
session.

---

## CollectorRunResult
and RunSummary

Per-conversation outcome and the
aggregate for the whole run.

```go
// ConversationResult is the outcome for
// one conversation in a Run.
type ConversationResult struct {
    ConversationID string
    // Counts of records emitted in this
    // run for this conversation.
    MessagesEmitted int
    ThreadsFetched  int
    PagesStreamed   int
    // Edits/deletes observed.
    EditsEmitted   int
    DeletesEmitted int
    // New checkpoint after this run
    // (nil if no advancement).
    NewLastSeenTS string
    // Error, if any, for this
    // conversation. Non-nil does not
    // abort other conversations.
    Err error
}

// RunSummary is the aggregate result of
// Collector.Run.
type RunSummary struct {
    StartedAt     time.Time
    FinishedAt    time.Time
    Conversations []ConversationResult
    // User refresh summary
    UsersChecked  int
    UsersEmitted  int
    // Whether any state advanced (if
    // false, the state file was not
    // touched and the run is SC-002
    // empty).
    StateAdvanced bool
    // Overall error: nil on full success,
    // non-nil if any conversation failed
    // (callers can inspect
    // Conversations[].Err for per-item
    // detail). A fully empty run is not
    // an error.
    Err error
}
```

Both are returned even on partial
failure (failure isolation). The CLI
formats `RunSummary` for the launchd log
and exits non-zero only if every
conversation failed or the scope/state
pre-check failed.

---

## Supporting Types

### SlackClient (interface)

Narrow interface of the Slack API
surface the collector needs. See
`contracts/collector.md` for the
full method set. The real
`*slackapi.Client` satisfies it.

### RecordEmitter (interface)

```go
type RecordEmitter interface {
    Emit(ctx context.Context, r *rawrecord.MessageRecord) error
}
```

Until #24 lands, a local `raw/` tree
writer satisfies this by appending to
`raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`
with 0600/0700 perms per the rawrecord
layout contract. The emitter MUST
validate the team segment (from
`Options.TeamID`, validated at `New`)
against the rawrecord safe-ID charset
before path derivation.

### StateStore (interface)

```go
type StateStore interface {
    Load() (*CollectorState, error)
    Save(state *CollectorState) error
}
```

Default implementation is
`FileStateStore{Path:
<configDir>/collector-state.json}` with
0600 + atomic rename. In-memory fake
for tests.

### Redactor (interface)

```go
type Redactor interface {
    Redact(msg slackapi.Message) (rawrecord.RedactionInfo, json.RawMessage, *string)
}
```

Implemented by the redaction pipeline
(#22). Returns the redaction info, the
possibly-stripped raw object, and the
post-redaction text. When redaction is
unconfigured, the collector uses `nil`
and emits with
`Redacted: false, Categories: []`.

---

## State Transitions

```text
First run (no state file)
  scope=[C1,C2]  ──> Load: empty
                     For each ID: oldest=""
                     Emit all history + threads
                     Save: {C1:{...}, C2:{...}}

Empty re-run (no new Slack activity)
  scope=[C1,C2]  ──> Load: {C1,C2}
                     For each ID: oldest=last_seen_ts
                     Slack returns 0 messages
                     Threads: latest_reply unchanged => no fetch
                     Users: updated unchanged => no emit
                     Save: NOT WRITTEN (byte-equal, SC-002)

Incremental (new messages + late thread reply)
  scope=[C1]     ──> Load: {C1}
                     History: oldest=C1.last_seen_ts => new messages
                     Thread D: latest_reply advanced => re-fetch thread
                     Thread E: latest_reply same => skip
                     Users: U1.updated advanced => emit snapshot
                     Save: C1.last_seen_ts advanced, D updated, users updated

Failure isolation
  scope=[C1,C2,C3] ─> C1 succeeds => staged state promoted
                     C2 fails (API error) => staged state discarded, Err recorded
                     C3 succeeds => staged state promoted
                     Save: C1 + C3 promoted; C2 checkpoint unchanged
```

---

## Validation Rules

- All Slack `ts` values used for
  checkpointing must match
  `^[0-9]+\.[0-9]+$`; malformed
  `latest_reply` values on the wire are
  treated as newer than stored but are
  not persisted verbatim unless they
  also match the pattern — prevents
  persistence of garbage.
- Conversation IDs in state must match
  `^[CDGW][A-Z0-9]+$` (config package
  pattern). IDs failing this are
  rejected on state load; the file is
  considered corrupt.
- User IDs in `users` must match
  `^U[A-Z0-9]+$`.
- `ConversationState.LastSeenTS` must
  not move backward — staging compares
  and only promotes the greatest seen in
  the run.

