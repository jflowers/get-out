## Why

get-out v2 (epic #18) replaces the Google Drive export pipeline with a collector-to-archive flow: the collector writes raw JSONL (the source of truth, contract settled in #21 and now on main), and a rebuildable SQLite cache is built from it to back a read-only MCP server that AI agents query. Epic #18 Phase 1 is exactly two pieces: this change (`pkg/store` — schema and queries, issue #28) and #29 (`get-out build` — walk `raw/`, rebuild `slack.db`, atomic swap). Phase 2 (#30–#32, `get-out serve` + MCP tools) builds directly on the query API defined here.

Today none of that exists: there is no store package, no SQLite schema, and no query surface. Two contracts must be settled before #29 and #30 can be written: the on-disk schema (so `build` has something to populate and `serve` has something to open read-only), and the allowlist-gated query API (so the MCP server's access control — per-agent conversation allowlists on the archive host — cannot be bolted on later and forgotten). This change defines both, as one bounded slice of the epic.

## What Changes

Add a new `pkg/store` package: a SQLite + FTS5 persistence layer and query API over the `pkg/rawrecord` message contract, using a pure-Go driver.

- **Driver**: `modernc.org/sqlite` — pure Go (no cgo), which preserves single-binary cross-compilation and needs no C toolchain on the archive host. FTS5 is compiled into it. Confirmed in design.md with the trade-off against cgo drivers; a smoke test pins FTS5 availability.
- **Schema (version 1, `PRAGMA user_version`)**: four tables.
  - `messages` — flat: top-level messages and thread replies share the table, told apart by nullable `thread_ts`; `UNIQUE(conversation_id, ts)`; the record with the greatest `collected_at` for a `(conversation_id, ts)` pair wins, resolved at write time by a revision-resolving upsert (mirroring the rawrecord contract). Queryable fields are real columns; `reactions`/`files`/`attachments` metadata are JSON columns. The full `raw` blob is deliberately not duplicated — JSONL remains the source of truth on the same host.
  - `conversations` — id, name, type (`pkg/models.ConversationType`), members (JSON array of user IDs).
  - `users` — id, display name, real name, deleted, is_bot.
  - `messages_fts` — FTS5 virtual table over message text, external-content joined to `messages`, kept in sync by triggers so edits and tombstones reindex.
- **Query API shaped to back the MCP tools** (#30): search with filters (conversation, user, since/until) plus limit/offset paging; get thread (parent + replies); get day context (a conversation's top-level messages for a UTC day, each with reply count); get user; list conversations.
- **Structural allowlist**: read methods exist only on a `View` constructed with an explicit allowlist of conversation IDs — there is no ungated query path to forget. Empty allowlist yields empty results (fail-closed); allowlisted filtering is parameterized, never interpolated.
- **Write path for #29**: batch, transactional `PutMessages` / `PutConversations` / `PutUsers`; schema migration applied idempotently on open; read-only open for `serve`; WAL checkpointing on close so read-only opens stay clean.
- **FTS5 query safety**: agent-supplied search terms are quoted before entering `MATCH`, so FTS5 operators and malformed input cannot error or inject.
- **Permissions**: the database file is created `0600` (constitution VI, method b — same class of owner-only data as the raw JSONL tree).
- **Tests**: table-driven tests over a fixture dataset (edits, tombstones, redactions, threads spanning days, Slack-ish text with mentions, links, and code blocks), including allowlist enforcement and rebuild determinism prerequisites.

This change ships the store package only. It performs no file walking, no build orchestration, and serves nothing: the `get-out build` command, atomic DB swap, and incremental builds are #29; the MCP server and its tool surface are #30–#32; ingest transport is #24. CLI behavior is unchanged.

## Capabilities

### New Capabilities

- `store-schema`: the SQLite contract — tables and columns, revision resolution (latest `collected_at` wins), the FTS5 index and its synchronization, schema versioning and migration, read-only open, driver choice, and file permissions
- `store-access`: the conversation allowlist contract — reads flow only through a view constructed with an explicit allowlist, fail-closed semantics for empty and non-member allowlists, ID validation, and the absence of any ungated query path
- `store-queries`: the query contract — search (FTS + conversation/user/since-until filters, paging, ordering), get thread, get day context with reply counts, get user, and list conversations, with deleted messages excluded and redaction state surfaced

### Modified Capabilities

- None

### Removed Capabilities

- None

## Impact

- **pkg/store/** (new): `Store` (open, migrate, close, write path), `View` (allowlist-gated reads), row and query option types, embedded migrations, and tests with a fixture dataset
- **go.mod**: adds `modernc.org/sqlite` (pure Go; brings pure-Go transitive dependencies such as `modernc.org/libc` — no cgo, preserving single-binary builds)
- **pkg/rawrecord, pkg/slackapi, pkg/models** (reuse only): message shape, metadata types, and `ConversationType` are consumed as-is; no changes to those packages
- **No CLI, config, or command changes**: no commands or flags are added in this slice; `slack.db` is created by #29's build, not here
- **Downstream consumers**: #29 (`build`) populates the schema via the write API and must preserve its revision semantics and determinism; #30–#32 (`serve`, MCP) open read-only and compose tools over the query API
- **Documentation**: package-level GoDoc documents the schema and access contract; README/AGENTS.md updates for v2 land in #34 — tracked explicitly here so the deferral cannot be silently dropped: #34 MUST add the AGENTS.md Active Technologies entry (pure-Go SQLite store via `modernc.org/sqlite`, no cgo) and the `pkg/store/` tree to Project Structure, alongside the README usage docs

## Constitution Alignment

Assessed against the Unbound Force org constitution
and the local hero constitution
(.specify/memory/constitution.md).

### I. Autonomous Collaboration

**Assessment**: PASS

The store is a self-describing artifact collaborators build against, not runtime coupling: #29 populates the schema through the typed write API, and #30–#32 query through the view without touching SQL. The schema is versioned (`PRAGMA user_version`) and migrated idempotently, so writer and reader binaries can evolve independently, and every message row carries its provenance (`collected_at`, `collector_host`, `content_sha256`) for independent verification against the raw JSONL source of truth.

### II. Composability First

**Assessment**: PASS

`pkg/store` is usable alone: open a database, put records, query through a view — with no dependency on the collector, classifier, or future MCP server. The single added dependency (`modernc.org/sqlite`) is pure Go, honoring the local constitution's Go-first, minimal-dependency, single-binary mandate (II) by avoiding a cgo toolchain requirement. It consumes existing `rawrecord`/`slackapi`/`models` types rather than redefining Slack shapes.

### III. Observable Quality

**Assessment**: PASS

The store is machine-queryable by definition, and its outputs are deterministic: queries order by explicit columns, revision resolution is a documented rule rather than emergent behavior, and schema state is observable via `user_version`. Redaction state is surfaced per message (flag plus categories) so downstream consumers can mark it clearly, and the content hash links every row back to the raw record it was built from.

### IV. Testability

**Assessment**: PASS

Every function is testable in isolation against a temporary SQLite database with a fixture dataset — no Slack, no Chrome, no Ollama, no network. Revision resolution, allowlist enforcement (including empty and non-member allowlists), FTS behavior over Slack-ish text, filters, paging, and permissions are all exercised by table-driven tests runnable with `-race -count=1`.
