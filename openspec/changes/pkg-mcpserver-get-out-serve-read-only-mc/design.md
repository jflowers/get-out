## Context

get-out v2 (epic #18) is a collector-to-archive
pipeline:

```
collector (Chrome/CDP + Granite Guardian)
  -> POST over SSH tunnel -> ingest -> raw/*.jsonl
  -> build -> slack.db (SQLite + FTS5, rebuildable)
  -> serve (read-only MCP, per-agent allowlists)
```

The raw JSONL contract is on main (`pkg/rawrecord`,
#21). The store slice (#28) defined the SQLite
schema (v1, `PRAGMA user_version`, migrator,
transactional write path) and the allowlist-gated
`View` read surface -- FTS5 search, thread
lookup, day-context windows, entity resolution
(`pkg/store`: `view.go`, `search.go`, `thread.go`,
`daycontext.go`, `entities.go`, `types.go`). The
build slice (#29) walks `raw/` and populates
`slack.db` via that write path. This change is
the first half of Phase 2: `get-out serve` opens
that database read-only and exposes MCP tools
over the `View` API so agents on lap1 (herdr,
opencode) can query the archive.

`pkg/mcpserver` does not exist today; `get-out
serve` does not exist; no MCP SDK is in `go.mod`.

## Goals / Non-Goals

### Goals

- Provide a read-only MCP server over stdio that
  agents on lap1 launch locally, with no write
  tools and no Slack credentials
- Expose five tools shaped directly from the
  store's `View` query surface:
  `list_conversations`, `search_messages`,
  `get_thread`, `get_context`, `get_user`
- Shape responses so agents stay inside context
  budgets: pagination, result caps, user-name
  resolution, clear redaction marks, permalinks
- Make the server testable against a fixture
  `slack.db` without Slack, Chrome, Ollama, or
  network
- Work from opencode on lap1 via MCP config with
  no extra daemon

### Non-Goals

- Walking `raw/`, build orchestration, temp-DB
  swap, incremental builds (owned by #29)
- Embeddings, Dewey, markdown rendering (#33
  optional)
- SSE/HTTP transport -- stdio only in this slice;
  the server is structured so a later transport
  can be added without changing tool handlers
- Deciding where conversation/user metadata comes
  from at build time -- the store already accepts
  it via its write API
- Any collector, ingest, or secrets change

## Decisions

Constitution alignment is assessed in the
proposal; the decisions below note where they lean
on it.

### 1. New package `pkg/mcpserver` with a `Server`
type; `get-out serve` is a thin cobra wrapper

`Server` owns the MCP lifecycle -- open the
database read-only, construct the `View` with the
configured allowlist, register tools, serve over
stdio, handle shutdown. `get-out serve` owns only
flag parsing, config resolution (database path and
allowlist from `ServerConfig` / flags), validation,
and signal wiring, then delegates to
`pkg/mcpserver` (separation of concerns; the CLI
adds no query behavior of its own). This keeps
tool handlers independently testable and lets
later transports (SSE/HTTP, #31) reuse them
without forking logic.

Alternatives considered: putting MCP logic
directly in `internal/cli/serve.go`. Rejected --
tool handlers would be untestable without cobra,
and the transport/tool split would be lost.

### 2. Dependency: `modelcontextprotocol/go-sdk`
(or the canonical Go MCP SDK at implementation
time)

The SDK provides stdio transport, tool
registration, JSON Schema input validation, and
the MCP handshake. It is pure Go, stdio-only in
this slice, and keeps the single-binary contract.
The choice is pinned to a released version in
`go.mod`, fixing transitive dependencies for
reproducible builds.

Alternatives considered: hand-rolling JSON-RPC
over stdio. Rejected -- the SDK's input
validation and protocol framing would be
reimplemented and drift from the spec.

If the canonical SDK name has changed by
implementation time, the implementer records the
chosen SDK and version in the tasks checkpoint
and pins it in `go.mod`; the tool contracts
below do not change.

### 3. Read-only discipline is structural, not
advisory

The server MUST open `slack.db` via
`store.OpenReadOnly` (or the read-only URI path
that refuses WAL recovery) and MUST hold only a
`*store.View` -- it never holds a `*store.Store`
writable handle. No tool performs writes, and no
tool reads or requires Slack credentials (tokens,
cookies, `localStorage`). The server's config
surface carries only the database path and the
allowlist; adding a credential field is a
validation error. This mirrors `store-access`
FR-001: there is no writable path to forget.

A database whose `PRAGMA user_version` is newer
or older than the binary's is refused -- the
server never serves a schema it does not
understand (same rule as `store.OpenReadOnly`).

### 4. Tool handlers are thin adapters over `View`
methods

Each tool maps one-to-one to a `View` query:

| Tool | View method |
|------|-------------|
| `list_conversations` | `ListConversations` |
| `search_messages` | `Search` |
| `get_thread` | `GetThread` |
| `get_context` | `GetDayContext` / around-ts query (store-queries FR-011) |
| `get_user` | `GetUser` |

Handlers validate tool inputs (required fields,
charset for IDs, canonical `ts` shape for time
bounds, paging limits), translate them to the
corresponding `SearchOptions` / `DayContextOptions`
/ direct args, call the `View`, then format the
response. No handler contains SQL.

`search_messages` delegates FTS5 quoting to the
store (already done in `View.Search`) and never
re-quotes. `get_context` accepts either a UTC
`date` (`YYYY-MM-DD`) or an `around_ts` with an
optional `window` and `offset`: day mode maps
to `GetDayContext` (unchanged from #28); around
mode maps to a new around-ts context query
added to the `View` by this change
(store-queries FR-011, specs/store-queries/
spec.md), because #28's day-context query keys
on a UTC day string and cannot center on a
timestamp. `get_thread` pages replies in the
presentation layer over the store's whole-thread
`GetThread` result (no store change): the
handler slices the ts-ordered replies at
`limit`/`offset` and emits `has_more`/
`next_offset`. `get_user` is workspace-level
and not allowlist-gated, per the store contract
(design decision 10 in #28).

### 5. Response shaping: names, redactions,
permalinks, budgets

- **User-name resolution**: every message in a
  response has its `user_id` resolved to a
  display name via `View.GetUser` (batched per
  response, not per message). Unknown users render
  as the raw ID; the resolver never fails the
  tool.
- **Redaction marking**: a redacted message's
  text is the store's post-redaction placeholder,
  plus an explicit `redacted: true` flag and the
  `redaction_categories` that triggered it. The
  response never un-redacts.
- **Permalinks**: each message carries a Slack
  permalink built from workspace URL,
  conversation ID, and `ts` (Slack's
  `https://<workspace>.slack.com/archives/<conv>/p<ts>`
  form, `ts` without the dot). The workspace URL
  comes from `Settings.SlackWorkspaceURL`,
  validated at startup with `pkg/config`'s
  `ValidateSlackURL` rules (https scheme,
  `slack.com` or `*.slack.com` host); a
  non-empty value that fails validation fails
  startup. The builder uses the parsed URL's
  scheme and host only -- never raw settings
  text -- so path, query, or fragment components
  cannot inject into the permalink.
- **Pagination and caps**: every paged tool
  respects the store's paging contract (default
  50, max 200, max offset 10k) and surfaces
  `has_more` / `next_offset` so agents page
  without guessing. A single tool response is
  capped at 256 KiB (262,144 bytes) of
  serialized JSON, assembled from whole
  messages: an oversized page is truncated to
  the last whole message that fits and carries
  `has_more: true` with a `next_offset` that
  skips exactly the returned messages
  (mcp-presentation FR-004). A page always
  contains at least one whole message — a
  single message larger than the cap is returned
  alone so paging always advances.

### 6. Configuration and allowlist

The database path resolves from
`ServerConfig.DataDir` + `slack.db` (or an
explicit `--db` flag), and the allowlist from
`ServerConfig.MCPAccessConfig` or the
`--allowlist` flag. Both `ServerConfig` fields
already exist on main (020-config-cleanup-v2:
`DataDir` defaults to `~/.get-out/data`;
`MCPAccessConfig` is a file path with the `..`
traversal guard) — this change consumes them
as-is and adds no config fields. The database
path is canonicalized, symlink-resolved, and
kept inside the resolved `DataDir` when derived
from it (per mcp-server FR-001). What this
change adds is the access-config file format
named by `server.mcpAccessConfig`:

| Key | Shape | Validation |
|-----|-------|------------|
| access-config file | UTF-8 JSON object `{"conversations": ["C06...", ...]}` | every entry `^[A-Z0-9]+$`; empty array valid (fail-closed); a configured path that is missing, unreadable, unparseable, or carries an invalid entry fails startup naming the path |

Precedence: the `--allowlist` flag
(comma-separated IDs) overrides the file;
neither set means an empty allowlist — valid and
fail-closed (per `store-access` FR-002): the
server starts and every content tool returns
zero rows. `config/settings.json.example` gains
a documented `server.mcpAccessConfig` line.

Per-agent allowlists (different agents seeing
different conversations) are a deployment concern:
the MCP config launches one `get-out serve`
per agent with that agent's allowlist. The server
itself holds one `View` for one allowlist.

### 7. Testability: fixture DB and transport
abstraction

Tool handlers accept a `View` interface (or a
`*store.View` constructed against a temp-file
`slack.db`), so contract tests run against a
fixture database with no I/O beyond the temp file.
The MCP transport (stdio) is behind an interface
so handlers are tested without JSON-RPC framing.
The fixture covers edits, tombstones,
redactions, threads spanning days, and Slack-ish
text (mentions, links, code blocks) -- the same
shape as the store's own fixture.

## Risks / Trade-offs

- **MCP SDK churn**: the Go MCP SDK is
  relatively new and its import path may change.
  Mitigation: pin to a released version, record
  the choice at implementation, and keep tool
  handlers SDK-agnostic (validate inputs before
  SDK framing).
- **Permalink stability**: Slack permalink format
  is undocumented and could change. The builder
  is isolated in one function with tests, so a
  format change is a one-line fix.
- **Context budget pressure**: even with paging,
  a thread with many replies could be large.
  Mitigation: `get_thread` and `get_context`
  paginate replies/context items, and the
  256 KiB response cap forces paging for
  oversized threads.
- **Database replaced under a running server**:
  `get-out build` (#29) swaps `slack.db`
  atomically, but the server keeps its
  already-open read-only handle. Accepted
  behavior: the server keeps serving the open
  snapshot; store-layer busy or I/O errors
  surface as tool errors naming the operation
  (never a panic), and the new database becomes
  visible only after restart. Hot-reload is out
  of scope for this slice.
- **Build dependency**: `slack.db` does not
  exist until #29's `get-out build` runs. The
  server refuses to start with a clear error
  ("database not found at <path>: run
  `get-out build`") rather than serving empty
  results. Tests use a fixture DB and do not
  need a real build.
- **SSE/HTTP deferral**: stdio only in this
  slice means remote agents cannot use the
  server yet. The `Server` type is structured so
  a later `ServeHTTP` method can reuse the same
  tool registry.
