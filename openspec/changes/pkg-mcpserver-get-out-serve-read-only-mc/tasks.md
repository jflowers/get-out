<!--
  [P] marks tasks eligible for parallel execution.
  Add [P] when a task: (a) touches different files from
  other [P] tasks in the group, (b) has no dependency
  on prior tasks in the group, (c) can safely execute
  without ordering constraints.
  Do NOT add [P] when tasks modify the same file --
  parallel workers will cause merge conflicts.
  Tasks without [P] run sequentially first, then [P]
  tasks run in parallel.
-->

## 1. Scaffolding and dependencies

- [x] 1.1 Add MCP SDK dependency to `go.mod`
  (acquired as `go get <module>@<version>`, never
  a bare unpinned `go get`, so the committed
  `go.mod`/`go.sum` fix the module and its
  transitive dependencies; `go mod tidy`, verify
  `go build ./...`, run `govulncheck ./...` over
  the resulting dependency tree — it MUST report
  no known vulnerabilities — and record the
  chosen SDK name/version and the govulncheck
  result in the task checkpoint) and create
  package layout `pkg/mcpserver/` with `doc.go`
  describing the read-only server contract
- [x] 1.2 Create `pkg/mcpserver/testdata/` fixture
  DB helper (temp-file `slack.db` with edits,
  tombstones, redactions, threads spanning days,
  Slack-ish text) shared by all tool contract
  tests -- `pkg/mcpserver/fixture_test.go`
- [x] 1.3 Implement the MCP access-config file
  loader `pkg/mcpserver/accessconfig.go` with
  tests (UTF-8 JSON object with a
  `conversations` array; per-entry
  `^[A-Z0-9]+$`; empty array valid =
  fail-closed; configured-but-missing,
  unreadable, unparseable, or invalid-entry
  fails naming the path), consumed via main's
  existing `ServerConfig.MCPAccessConfig` path —
  no `pkg/config` type changes — and document
  `server.mcpAccessConfig` in
  `config/settings.json.example`

## 2. Server core (read-only discipline, lifecycle,
config)

- [x] 2.1 Implement `pkg/mcpserver/server.go`:
  `Server` type, `New` (resolve DB path from
  `ServerConfig.DataDir` or flag; canonicalize
  with `filepath.Clean`/`Join`, reject `..`
  segments and non-regular files, validate
  `^[A-Z0-9]+$` allowlist, open via
  `store.OpenReadOnly`, construct `View`, refuse
  absent DB / version mismatch with path-naming
  errors per mcp-server FR-001 and FR-003),
  `Close`, and credential-field rejection per
  FR-002
- [x] 2.2 Implement `pkg/mcpserver/transport.go`:
  stdio transport wiring via the MCP SDK
  (handshake, tool registration, JSON Schema
  input validation before handler dispatch, no
  SSE/HTTP) per mcp-server FR-004, plus
  `Serve`/`ServeContext` that blocks on
  SIGINT/SIGTERM/stdin-close and drains
  in-flight handlers per FR-005 (10-second
  bounded drain window with context
  cancellation; second signal skips the window)
- [x] 2.3 Add server unit tests:
  `pkg/mcpserver/server_test.go` (absent DB,
  version mismatch, traversal path rejected,
  empty allowlist fail-closed, malformed
  allowlist ID, credential field rejection,
  closed-handle error surfacing,
  database-replaced snapshot continuity)

## 3. Store extension, presentation, and tool handlers

- [x] 3.1 Implement the store around-ts context
  query: extend `pkg/store` (e.g.
  `pkg/store/aroundts.go` with tests) so the
  `View` returns a centered window of
  non-deleted top-level messages for a canonical
  `ts` (deterministic centering, window, offset,
  ts-ascending, reply counts, allowlist gating,
  shared paging rule, validated inputs with
  bound parameters per store-access FR-004) per
  store-queries FR-011
- [x] 3.2 Implement `pkg/mcpserver/present.go`:
  user-ID-to-display-name resolver (batched per
  response via `View.GetUser`, unknown renders
  as raw ID, never fails the tool) per
  mcp-presentation FR-001; redaction marking
  (`redacted` flag + `redaction_categories` +
  placeholder text, never un-redact, no raw
  pre-redaction fields) and permalink builder
  (`ValidateSlackURL` startup validation, parsed
  scheme+host only, omitted when empty) per
  FR-002 and FR-003; pagination metadata and
  result caps (default 50, max 200, max offset
  10k, `has_more`/`next_offset`, 256 KiB
  single-response cap with whole-message
  truncation and the minimum-progress rule) and
  the stable JSON response shape per FR-004 and
  FR-005
- [x] 3.3 [P] Implement `pkg/mcpserver/tools_list.go`:
  `list_conversations` handler (no required
  params, deterministic ordering, empty-allowlist
  path) per mcp-tools FR-001 with
  `pkg/mcpserver/tools_list_test.go`
- [x] 3.4 [P] Implement `pkg/mcpserver/tools_search.go`:
  `search_messages` handler (required query with
  1024-byte cap, conversation/from/since/until/
  limit/offset filters, charset and `ts`
  validation, FTS quoting delegated to store,
  paging per store contract) per mcp-tools FR-002
  with `pkg/mcpserver/tools_search_test.go`
- [x] 3.5 [P] Implement `pkg/mcpserver/tools_thread.go`:
  `get_thread` handler (required conversation +
  thread_ts, parent whole + replies ordered by
  ts, deleted exclusion, non-allowlisted
  indistinguishability, reply paging via
  presentation-layer slicing with limit/offset
  and has_more/next_offset) per mcp-tools FR-003
  with `pkg/mcpserver/tools_thread_test.go`
- [x] 3.6 [P] Implement `pkg/mcpserver/tools_context.go`:
  `get_context` handler (required conversation +
  date|around_ts + optional window/offset, day
  mode via `GetDayContext` and around mode via
  the 3.1 store query, reply counts, paging,
  deleted exclusion) per mcp-tools FR-004 with
  `pkg/mcpserver/tools_context_test.go`
- [x] 3.7 [P] Implement `pkg/mcpserver/tools_user.go`:
  `get_user` handler (required id, charset
  validation, workspace-level not allowlist-gated,
  unknown returns not-found) per mcp-tools FR-005
  with `pkg/mcpserver/tools_user_test.go`

## 4. Tests (presentation and cross-tool)

- [x] 4.1 Add presentation tests:
  `pkg/mcpserver/present_test.go` (name
  resolution, redaction marks, permalinks with and
  without workspace URL, malformed URL startup
  rejection, paging metadata, 256 KiB cap
  truncation, response shape assertions)
- [x] 4.2 Add cross-tool error-handling tests:
  `pkg/mcpserver/tools_errors_test.go` (missing
  required fields, malformed ts/date, oversized
  query, limit/window clamping, store-closed
  surfacing) per mcp-tools FR-006

## 5. CLI command

- [x] 5.1 Create `internal/cli/serve.go`:
  `get-out serve` cobra command (flags for --db
  and --allowlist, config resolution from
  `ServerConfig`, validation, signal wiring via
  `signal.NotifyContext`, delegation to
  `pkg/mcpserver.Server.Serve`) per mcp-server
  FR-001/FR-003/FR-005, with `internal/cli/serve_test.go`
  for flag parsing and validation
- [x] 5.2 Register `serve` in `internal/cli/root.go`
  and verify `go vet ./...` and
  `go test -race -count=1 ./...`

## 6. Integration and docs

- [x] 6.1 Add opencode MCP config documentation
  (example `mcp.json` snippet, command + required
  args, copy-paste verification on lap1) per
  mcp-server FR-006 and verify the documented
  config launches the server and responds to
  `list_conversations` against the fixture DB
- [x] 6.2 Constitution alignment verification:
  confirm the implementation satisfies all four
  principles (autonomous collaboration via
  artifact-based View, composability as a
  standalone stdio server with one pure-Go dep,
  observable quality via machine-parseable
  paginated outputs with permalinks/provenance,
  testability via fixture-DB contract tests with
  no external services) and `go vet`/`go test
  `-race -count=1 ./...` pass
- [x] 6.3 Update repo documentation per the
  proposal's documentation impact: README.md
  (serve usage and flags, opencode MCP config
  example, how serve differs from ingest) and
  AGENTS.md (Project Structure: `pkg/mcpserver`;
  Commands: serve)
