## Why

get-out v2 (epic #18) replaces the Google Drive
export pipeline with a collector-to-archive flow:
the collector writes raw JSONL (the source of
truth, #21 on main) and a rebuildable SQLite
cache (`slack.db`, #28 on main, #29 pending) is
built from it. AI agents on the archive host
(lap1) need read-only access to that cache --
today they have none.

The store slice (#28) settled the schema (v1,
migrator, transactional write path) and the
allowlist-gated `View` read surface (FTS5 search,
thread lookup, day-context windows, entity
resolution). The build slice (#29) walks `raw/`
and populates `slack.db` via that write path.
What remains for Phase 2 is the read side: a
local MCP server that opens `slack.db` read-only,
exposes five tools over the `View` API, and is
launchable by agents on lap1 via the opencode
MCP config. That server is issue #30 and the
scope of this change.

Without it, agents cannot query the archive
except by ad-hoc SQL -- no tool contract, no
pagination or permalink discipline, no
redaction-aware presentation, and no per-agent
allowlist enforcement at the server boundary.

## What Changes

Add `pkg/mcpserver` and `get-out serve`: a
read-only MCP server over stdio (agents on lap1
launch it locally; SSE/HTTP is explicitly
deferred).

- **New package `pkg/mcpserver`** -- MCP server
  implementation. Opens `slack.db` read-only
  (no write tools, no Slack credentials), holds
  a `store.View` for the configured allowlist,
  and registers five tools:
  - `list_conversations()` -- conversations the
    allowlist authorizes
  - `search_messages(query, conversation?, from?,
    since?, until?, limit?, offset?)` -- FTS5
    search with the store's conversation/user/
    since/until filters and paging (default 50,
    max 200, max offset 10,000)
  - `get_thread(conversation, thread_ts,
    limit?, offset?)` -- parent plus replies
    ordered by `ts`, replies paged
  - `get_context(conversation, date |
    around_ts, window?, offset?)` -- day or
    timestamp-centered window with reply
    counts, paged
  - `get_user(id)` -- workspace-level user
    metadata (not allowlist-gated, per the
    store contract)
- **New command `get-out serve`** -- thin cobra
  wrapper that resolves the database path and
  allowlist from config/flags, validates them,
  and delegates the serve lifecycle to
  `pkg/mcpserver` (CLI owns arg parsing and
  signal wiring; the package owns serving).
  No Slack credentials are read or required.
- **Response shaping** -- user IDs resolved to
  display names, redactions marked clearly with
  their categories, permalinks included, and
  pagination/result caps that keep responses
  inside agent context budgets.
- **Tests** -- tool contract tests against a
  fixture `slack.db` (edits, tombstones,
  redactions, threads spanning days) exercising
  each tool, allowlist enforcement, pagination,
  and redaction marking; no Slack, Chrome,
  Ollama, or network required.
- **Opencode integration** -- `mcp.json` / MCP
  config guidance so `get-out serve` works from
  opencode on lap1 via stdio.

Explicitly out of scope: walking `raw/`, build
orchestration, temp-DB swap, incremental builds
(#29); embeddings and Dewey (#33); SSE/HTTP
transport (deferred, stdio only in this slice);
markdown rendering.

## Capabilities

### New Capabilities

- `mcp-server`: read-only MCP server over stdio
  that opens `slack.db` read-only, exposes the
  five tools over the store `View` API, and
  serves local agents via opencode MCP config
- `mcp-tools`: the five tool contracts
  (`list_conversations`, `search_messages`,
  `get_thread`, `get_context`, `get_user`) with
  pagination, permalinks, user-name resolution,
  and redaction-aware presentation
- `mcp-presentation`: response shaping -- user
  ID to name resolution, clear redaction marks
  with categories, Slack permalinks, and result
  caps/pagination that respect agent context
  budgets

### Modified Capabilities

- `store-queries`: adds FR-011 (Around-TS
  Context Window) to the capability established
  by sqlite-fts5-schema-and-queries —
  `specs/store-queries/spec.md`

### Removed Capabilities

- None

## Impact

- **pkg/mcpserver/** (new): server, tool
  handlers, response formatters, permalink
  builder, pagination helpers, and fixture-DB
  contract tests
- **internal/cli/serve.go** (new): `get-out
  serve` cobra command (flag parsing, config
  resolution, signal handling, delegation to
  `pkg/mcpserver`)
- **go.mod**: adds an MCP SDK dependency
  (pure Go, stdio transport); `modernc.org/sqlite`
  is already present via `pkg/store`
- **pkg/store** (extend): the existing `View`
  surface (`Search`, `GetThread`,
  `GetDayContext`, `GetUser`, `ListConversations`)
  is consumed as-is, plus one new around-ts
  context query (store-queries FR-011,
  specs/store-queries/spec.md) added to the
  `View` for `get_context`'s `around_ts` mode;
  no other changes to that package
- **config** (no schema change): main's
  `ServerConfig` already carries `DataDir`
  (default `~/.get-out/data`, the default DB
  path root) and `MCPAccessConfig` (path to the
  MCP access-config file); `serve` consumes both
  as-is, and this change defines the
  access-config file format (UTF-8 JSON object
  with a `conversations` array of
  `^[A-Z0-9]+$` IDs, empty valid = fail-closed)
  plus its loader, and documents
  `server.mcpAccessConfig` in
  `config/settings.json.example`
- **Documentation**: README.md gains
  `get-out serve` usage (flags, MCP config for
  opencode, how `serve` differs from `ingest`);
  AGENTS.md gains the new package in Project
  Structure plus the new command in Commands;
  `config/settings.json.example` documents the
  `server` keys. Website content for external
  audiences is tracked separately (#34)
- **No collector, ingest, or secrets changes**:
  the server holds no Slack credentials and
  performs no writes
- **Downstream**: #31-#32 compose additional
  tools or transports over the same `View`
  surface; #34 documents the `serve` command
  and MCP config

### Content Opportunities

This change seeds two candidates for the
content pipeline (#34), to be authored
separately: a blog post walking the full
collector-to-MCP path (Chrome/CDP collection,
Granite Guardian redaction, SQLite/FTS5
archive, MCP serving), and a tutorial on
wiring `get-out serve` into an agent's MCP
config with per-agent allowlists. Neither is
authored by this change.

## Constitution Alignment

Assessed against the Unbound Force org
constitution and the local hero constitution
(.specify/memory/constitution.md).

### I. Autonomous Collaboration

**Assessment**: PASS

The server is a self-describing artifact
collaborators build against: agents launch
`get-out serve` via MCP config and invoke typed
tools, not raw SQL or runtime coupling. The
`slack.db` file and the `View` allowlist are the
artifacts -- `build` populates the database
through the write API, `serve` queries it through
the read API, and neither needs the other at
runtime. Per-agent allowlists keep collaboration
scoped without shared mutable state.

### II. Composability First

**Assessment**: PASS

`pkg/mcpserver` is independently usable: open a
database read-only, construct a `View` with an
allowlist, register tools, serve over stdio --
with no dependency on the collector, classifier,
or ingest. The single added MCP dependency is
pure Go and stdio-only, honoring the local
constitution's Go-first, minimal-dependency,
single-binary mandate (II). It reuses the existing
`pkg/store` types rather than redefining Slack
shapes.

### III. Observable Quality

**Assessment**: PASS

Every tool produces machine-parseable output with
provenance: message identity, `ts`, conversation,
author, redaction state, and content hash where
applicable, plus permalinks that link every row
back to Slack. Pagination metadata and result
counts make the output self-describing for agents.
Schema state remains observable via
`PRAGMA user_version` through the store; the
server surfaces it only implicitly by refusing a
version it does not understand.

### IV. Testability

**Assessment**: PASS

Every tool handler is testable in isolation
against a temporary `slack.db` fixture -- no
Slack, Chrome, Ollama, or network. Allowlist
enforcement, redaction marking, pagination,
permalink generation, and user-name resolution
are exercised by table-driven tests runnable with
`go test -race -count=1 ./...`. The MCP transport
is behind an interface so tool logic is tested
without stdio.
