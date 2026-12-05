## Context

get-out v2 (epic #18) is a collector-to-archive
pipeline:

```
collector (Chrome/CDP + Granite Guardian)
  -> POST over SSH tunnel -> ingest -> raw/*.jsonl
  -> build -> slack.db (SQLite + FTS5, rebuildable)
  -> serve (read-only MCP, per-agent allowlists)
```

The raw JSONL record contract is settled and on main
(`pkg/rawrecord`, #21): `MessageRecord` with identity
fields, post-redaction `text`, redaction block, Slack
metadata, provenance, `content_sha256`, and append-only
revision semantics — greatest `collected_at` per
`(conversation_id, ts)` wins, file order breaks ties.
The local collector (#23) already writes the day-bucketed
raw tree; ingest transport (#24) is pending but does not
block this change, because the store consumes the record
shape, not the transport.

This change is the first half of Phase 1: `pkg/store`
defines the SQLite schema and the query API. The second
half (#29, `get-out build`) walks `raw/` and populates
`slack.db` via this package's write path; Phase 2
(#30–#32, `get-out serve`) opens the database read-only
and exposes MCP tools over this package's query API.
Nothing exists today to inherit — no store package, no
schema, no query surface.

## Goals / Non-Goals

### Goals

- Define the SQLite + FTS5 schema as a versioned,
  migrated contract that #29 populates and #30–#32 read
- Define the query API that backs the MCP tools:
  search (conversation/user/since-until filters, paging),
  get thread, get day context with reply counts, get
  user, list conversations
- Make the per-agent conversation allowlist structural:
  no read path exists without one
- Provide the revision-resolving write path #29 needs,
  faithful to the rawrecord contract
- Keep everything testable against a temp-file database
  with a fixture dataset — no Slack, no network, no cgo

### Non-Goals

- Walking `raw/`, build orchestration, temp-DB swap,
  incremental builds (owned by #29)
- The MCP server, tool surface, and name resolution in
  responses (owned by #30–#32)
- Ingest transport and receipts (owned by #24)
- Deciding where conversation and user metadata comes
  from at build time — the store accepts it via its write
  API; the source wiring is #29's
- Markdown rendering, embeddings, Dewey (out of the epic
  for now; #33 optional)
- Any CLI command, flag, or config change

## Decisions

Constitution alignment is assessed in the proposal; the
decisions below note where they lean on it.

### 1. New package `pkg/store` with a Store/View split

`Store` owns open/migrate/close and the write path;
`View`, constructed only via `Store.View(allowlist)`,
owns every read. This is the structural enforcement of
the issue's core requirement — access control cannot be
bypassed by a caller who forgets it, because there is no
ungated read to forget. It also keeps the write surface
(build) and read surface (serve) independently
consumable (Autonomous Collaboration: each downstream
change builds against one half).

### 2. Driver: `modernc.org/sqlite` (confirmed)

The issue asked for confirmation in the spec: confirmed.
`modernc.org/sqlite` is a C-to-Go transpilation of the
SQLite amalgamation — pure Go, no cgo, FTS5 compiled in
(`SQLITE_ENABLE_FTS5`). This preserves the project's
single-binary, cross-compiling build (local constitution
II, Go-first with minimized external dependencies; one
dependency added, justified below). Alternative rejected:
`mattn/go-sqlite3` — mature and faster, but cgo breaks
`CGO_ENABLED=0` cross-compilation and demands a C
toolchain on the archive host. Trade-off accepted:
modernc is slower on heavy write workloads; this store
is build-once-then-read, rebuilt every few minutes at
most, so throughput is not the constraint. A smoke test
creating an FTS5 table pins availability so a driver
regression fails loudly, not silently.

### 3. Schema v1: flat messages, rowid-keyed FTS

```sql
CREATE TABLE conversations (
    id      TEXT PRIMARY KEY,        -- ^[A-Z0-9]+$
    name    TEXT NOT NULL,
    type    TEXT NOT NULL,           -- pkg/models.ConversationType values
    members TEXT NOT NULL            -- JSON array of user IDs
);

CREATE TABLE users (
    id           TEXT PRIMARY KEY,   -- ^[A-Z0-9]+$
    display_name TEXT NOT NULL,
    real_name    TEXT NOT NULL,
    deleted      INTEGER NOT NULL DEFAULT 0,
    is_bot       INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE messages (
    id                   INTEGER PRIMARY KEY, -- rowid alias; FTS external-content key
    team_id              TEXT NOT NULL,
    conversation_id      TEXT NOT NULL,
    ts                   TEXT NOT NULL,       -- canonical seconds.microseconds
    thread_ts            TEXT,                -- NULL for top-level messages
    user_id              TEXT,                -- NULL for bot_id-only messages
    subtype              TEXT,
    text                 TEXT,                -- post-redaction; NULL when source has none
    deleted              INTEGER NOT NULL DEFAULT 0,
    redacted             INTEGER NOT NULL DEFAULT 0,
    redaction_categories TEXT NOT NULL,       -- JSON array
    edited               TEXT,                -- JSON when present, NULL otherwise
    reactions            TEXT NOT NULL,       -- JSON array
    files                TEXT NOT NULL,       -- JSON array
    attachments          TEXT NOT NULL,       -- JSON array
    collected_at         TEXT NOT NULL,       -- RFC 3339
    collector_host       TEXT NOT NULL,
    content_sha256       TEXT NOT NULL,
    UNIQUE (conversation_id, ts)
);
CREATE INDEX idx_messages_conversation_ts ON messages (conversation_id, ts);
CREATE INDEX idx_messages_thread ON messages (thread_ts) WHERE thread_ts IS NOT NULL;

CREATE VIRTUAL TABLE messages_fts USING fts5 (
    text,
    content = 'messages',
    content_rowid = 'id',
    tokenize = 'unicode61 remove_diacritics 2'
);
-- AFTER INSERT/UPDATE/DELETE triggers keep messages_fts in sync.
```

`INTEGER PRIMARY KEY` (a rowid alias) exists because FTS5
external-content tables key on a rowid; upserts preserve
the original row's id, so a deterministic insert order
(#29 walks files deterministically) yields deterministic
ids — a prerequisite for #29's rebuild-equality
acceptance. Top-level messages and thread replies share
the table per the epic's "threads stored flat" decision,
told apart by `thread_ts`.

### 4. Build on the rawrecord shape (confirmed)

The issue asked for confirmation: the `messages` columns
mirror `rawrecord.MessageRecord` one-for-one where the
field is queryable, and `PutMessages` accepts
`[]rawrecord.MessageRecord` directly — the record
contract is not redefined. Reactions, files, attachments,
and edited metadata ride along as JSON columns typed by
the existing `slackapi` aliases the record already uses.
Deliberately **not** stored: the `raw` blob. The DB is a
rebuildable cache and the raw JSONL tree lives on the
same host; duplicating it would double storage and add
rebuild cost for no query the MCP tools need. Anything
the columns lose is recoverable by rebuilding from JSONL.

### 5. `ts` as TEXT in canonical form

`ts` and `thread_ts` are stored as Slack's canonical
`seconds.microseconds` text (six-digit fractional part,
ten-digit seconds in the current epoch), where
lexicographic order is chronological order. This follows
the project's own precedent — spec 006 FR-007 already
relies on Slack `ts` string comparison for thread
freshness — and keeps the store's identity key identical
to the record contract's. UTC day scoping for day-context
queries derives from the integer-seconds prefix; range
predicates (`ts >= dayStart`, `ts < dayEnd`) use the
`idx_messages_conversation_ts` index.

### 6. Revision-resolving upsert, transactional batches

`PutMessages` writes each record as
`INSERT ... ON CONFLICT (conversation_id, ts) DO UPDATE
... WHERE excluded.collected_at >= messages.collected_at`.
The `>=` (not `>`) is load-bearing: it reproduces the
rawrecord contract's file-order tie-break, where a later
line with equal `collected_at` supersedes. Each
`PutMessages` call is one transaction — all-or-nothing —
and callers (#29) chunk large rebuilds into repeated
calls. Tombstones (`deleted: true`) are ordinary
revisions: stored, marked, and invisible to queries.

### 7. No foreign key from messages to conversations

Build order is not guaranteed to satisfy a
messages-after-conversations ordering, and conversation
metadata may legitimately be absent for collected
records. The messages table therefore carries no enforced
FK to `conversations`; conversation scoping in queries is
by the allowlist and explicit filters, not by join
completeness. This keeps rebuilds order-insensitive
(Observable Quality: the database's content is a function
of the record set, not of write ordering).

### 8. FTS5: external content, triggers, verbatim text

`messages_fts` is an external-content table over
`messages.text` keyed by rowid, synchronized by
AFTER INSERT/UPDATE/DELETE triggers — the canonical FTS5
pattern, so the index never drifts from the rows (the
update trigger fires on the upsert's DO UPDATE path).
The `unicode61` tokenizer with diacritic folding is
case-insensitive and handles Slack-ish text sensibly:
`<@U06ABC123>` indexes the user ID, link labels and URL
tokens are searchable, and code blocks index as plain
tokens. Indexed text is the record's post-redaction
`text`, verbatim — no mention-to-name normalization, so
indexing never depends on users-table state at write
time. (Searching by display name instead of ID is
recorded as an open question.)

### 9. Allowlist: view-scoped, fail-closed, parameterized

Views are constructed with an explicit conversation-ID
allowlist validated against `^[A-Z0-9]+$` (the
rawrecord-safe charset) at construction; malformed IDs
fail loudly before any SQL runs. Empty allowlists mean
"nothing authorized" — reads succeed with zero rows.
Non-allowlisted conversations are indistinguishable from
nonexistent ones (not-found / no rows, never an error
naming the conversation), so listings and not-found
responses leak no existence information. Allowlists and
all filters reach SQL as bound parameters — `IN (?, ?, …)`
with a placeholder per ID — never interpolation. Filter
identifiers (conversation, user) are validated against
the same charset.

### 10. User retrieval is workspace-level

`GetUser` returns user metadata without filtering by the
view's allowlist. Rationale: #30 must resolve every user
ID that appears in allowed content — authors of allowed
messages and users mentioned inside their text — to
names, and the users table is already scoped by
collection (only users observed in scoped conversations
are stored). The stricter alternative — return only
users who participate in allowlisted conversations —
would break name resolution for mentioned-but-quiet
users and is recorded as an open question with this
default.

### 11. Search semantics: quoted terms, rank order, caps

Agent-supplied queries are split on whitespace and each
term is FTS5-phrase-quoted (internal quotes doubled)
before entering `MATCH`, so operators, wildcards, and
unbalanced quotes are inert and never raise syntax
errors; an empty query is a validation error. Results
order by `bm25` relevance with `ts`, `id` tie-breaks.
Paging defaults to 50 and clamps at 200 — store-level
caps that #30 composes with its own response budgets.
Since filters compose with `MATCH` on the joined
`messages` row, the allowlist, deleted-exclusion, and
filter predicates all apply to the same query.

### 12. Deleted exclusion at query time

Tombstoned rows persist (revision history is the write
path's business) but every read excludes `deleted = 1`
and reply counts exclude deleted replies. Exclusion
lives in the read queries rather than in physical
deletion so a later-arriving un-delete revision (Slack
messages can be edited after deletion events in
re-collection order) resolves naturally through the same
upsert.

### 13. WAL, checkpoint-on-close, read-only open

Writable stores run with `journal_mode = WAL` so `build`
writes while readers query. `Close` on a writable store
checkpoints (`wal_checkpoint(TRUNCATE)`), leaving a clean
file so #30's read-only open (`mode=ro`) needs no write
access and no recovery — matching #29's atomic-swap
readers-never-see-half-built contract. Read-only open
does not migrate and refuses version mismatches in both
directions (older or newer than the binary knows). The
database file is created `0600` with parent directories
`0700`, pre-created with `O_EXCL` before first open so
SQLite's umask default never applies — the same
constitution VI method (b) pattern as the raw JSONL tree.

### 14. Migrations embedded, row types store-local

Schema migrations are SQL files under
`pkg/store/migrations/` loaded via `embed.FS` (convention
pack AP-004) and applied by `PRAGMA user_version` step —
idempotent, replay-safe, and diffable in review. Query
results are store-local structs (`Message`, `Thread`,
`Conversation`, `User`) shaped for the MCP tools rather
than mirroring `MessageRecord` wholesale; they alias the
existing `slackapi` metadata types where shapes match, so
Slack wire shapes stay defined once.

## Open Questions

Recorded with recommended defaults so review can surface
them; each default stands unless overridden.

1. **Mention normalization in search** — default: index
   verbatim text; mention search works by user ID, and
   #30 renders `@name` from resolved users. Alternative:
   index a normalized text (mentions replaced by display
   names) so agents can search names directly — costs a
   users-table dependency at write time.
2. **GetUser allowlist gating** — default: workspace-level
   (decision 10). Alternative: restrict to users
   participating in allowlisted conversations.
3. **Raw blob in the database** — default: not stored
   (decision 4). Alternative: store `raw` for a
   self-contained DB; doubles storage, no current query
   needs it.
4. **`around_ts` window queries** — default: not in this
   slice; #30's `get_context(conversation, around_ts,
   window)` composes from day context and threads, or
   that change extends the store with a window query.

## Risks / Trade-offs

- **modernc performance**: slower than cgo SQLite on
  write-heavy workloads; mitigated by the build-then-read
  usage pattern and chunked transactional batches. If
  builds ever become too slow, the driver is behind
  `database/sql` and swappable with schema unchanged.
- **FTS5 availability is a driver property**: pinned by
  a smoke test at open/migrate time (fails loudly), so a
  driver regression cannot silently degrade search.
- **TEXT `ts` ordering assumption**: holds for canonical
  Slack timestamps in the ten-digit-seconds epoch; a
  non-canonical `ts` would misorder. Mitigated by
  validating the `ts` shape on write against the
  rawrecord contract's pattern.
- **View indirection adds a layer**: one extra
  construction step before any query; accepted because it
  is precisely the security property the issue requires.
- **No FK messages→conversations**: orphaned message rows
  are possible if conversation metadata never arrives;
  queries are unaffected (they scope by allowlist), and
  the listing simply omits unknown conversations.
- **Deterministic rebuilds depend on insert order**:
  rowids are deterministic only if #29 walks the raw tree
  deterministically; the store guarantees order-insensitive
  row *content*, and #29's acceptance test covers the rest.
