<!--
  [P] marks tasks eligible for parallel execution.
  Add [P] when a task: (a) touches different files from
  other [P] tasks in the group, (b) has no dependency
  on prior tasks in the group, (c) can safely execute
  without ordering constraints.
  Do NOT add [P] when tasks modify the same file —
  parallel workers will cause merge conflicts.
  Tasks without [P] run sequentially first, then [P]
  tasks run in parallel.
-->

## 1. Profile map loader (pkg/mcpserver/accessconfig.go)

- [x] 1.1 Extend the access-config loader to
  parse both shapes: legacy
  `{"conversations": [...]}` and new
  `{"profiles": {"<name>": {"conversations":
  [...]}}}`; validate profile names
  `^[A-Za-z0-9_-]+$` (1-64 ASCII characters)
  and
  per-profile `^[A-Z0-9]+$`; reject both
  shapes together, unknown keys, wrong
  types, missing `conversations` inside a
  profile; enforce bounded-input caps (≤1
  MiB file, ≤256 profiles, ≤4,096 IDs per
  profile, ≤65,536 total IDs) and reject
  duplicate IDs within a profile; return a
  `map[string][]string`
  plus a legacy sentinel; every error names
  path, profile key, and entry index (or the
  exceeded limit / duplicated ID) per
  mcp-profiles-FR-001
- [x] 1.2 Add loader unit tests:
  `pkg/mcpserver/accessconfig_test.go`
  (valid new-shape map, valid legacy flat,
  empty `profiles`, empty array fail-closed,
  malformed profile name, malformed
  conversation ID in a profile, both shapes
  present, unknown field, null file,
  not-found file, whitespace-only name,
  group-readable file rejected, oversized
  file rejected, duplicate ID rejected)
  and document `server.mcpAccessConfig` as
  the profile map path in
  `config/settings.json.example`
- [x] 1.3 Expand home and guard traversal in
  the loader path with the full
  mcp-server-FR-001 discipline that
  mcp-server-FR-008 requires: `expandHome`,
  `filepath.Clean`, `..` segment rejection,
  `filepath.EvalSymlinks` symlink
  resolution, and a regular-file check, so a
  profile map path — including one reached
  via a symlink — cannot escape its intended
  location; require the file to be
  owner-only (mode 0600 or stricter;
  group/world-readable fails startup naming
  the path and mode) per mcp-profiles-FR-001

## 2. Server profile resolution and lifecycle (pkg/mcpserver/server.go, audit.go)

- [x] 2.1 Add `Profile` to `mcpserver.Options`
  and `profile` to `Server`; implement
  `resolveProfileAllowlist` with the FR-002
  precedence (flag over ` --profile` over
  legacy over empty with warning; unknown
  profile fails naming available names;
  ` --allowlist` over ` --profile` emits
  the ignored-profile warning); wire the
  resolved profile name into `Server` and
  keep the existing FR-001 database path
  discipline unchanged (mcp-server-FR-007
  and FR-008)
- [x] 2.2 Create `pkg/mcpserver/audit.go`:
  `AuditLogger` type with an `io.Writer`
  sink (stderr in production, buffer in
  tests), `Log(tool, requestID, duration,
  err)` emitting one JSON line with `ts`,
  `profile`, `tool`, `request_id`,
  `duration_ms`, and `error` as a sanitized
  classification — never verbatim tool text
  or user-supplied values, bounded to 256
  bytes — with no body fields; emission is
  non-blocking by mechanism (bounded channel
  of ≤256 pending lines drained by one
  background writer goroutine, drop-on-full,
  shutdown flush under the FR-005 drain
  deadline, blocked-sink handler test); the
  logger
  is an interface so
  handlers are tested without stderr per
  mcp-profiles-FR-004
- [x] 2.3 Add server unit tests:
  `pkg/mcpserver/server_test.go`
  (profile-selected allowlist reaches
  `View`; unknown profile names available
  listing; no-profile with new-shape file
  fail-closed with warning; ` --allowlist`
  overrides ` --profile` with warning;
  empty profile array fail-closed; profile
  immutable across calls; concurrent
  per-profile servers; legacy flat still
  constructs; credential key still rejected
  per mcp-server-FR-010)
- [x] 2.4 Thread the audit logger through the
  MCP tool dispatch path so every handler
  invocation (including validation errors
  and not-found) emits exactly one line
  with the startup profile name and never
  a message body per mcp-profiles-FR-004;
  ` --allowlist` provenance logs as
  `profile: "--allowlist"`

## 3. CLI flag and wiring (internal/cli/serve.go)

- [x] 3.1 Add `--profile` flag to
  `internal/cli/serve.go` (`serveParams` and
  `Options` threading), document the
  precedence chain in `--help` and
  `Long` (flag over profile over legacy
  over empty), and verify `go vet ./...`
  with the new flag
- [x] 3.2 Add CLI tests:
  `internal/cli/serve_test.go` (flag
  parsing, precedence composed at the
  command layer, unknown profile surfaces
  as exit 1 with available names, help
  text contains the precedence)

## 4. Cross-vector indistinguishability contract tests

- [x] 4.1 Add `pkg/mcpserver/profiles_test.go`
  (or extend `tools_*_test.go`) proving a
  disallowed conversation is
  indistinguishable from missing through
  every vector per mcp-tools-FR-007:
  `search_messages` with disallowed
  `conversation` filter → zero rows;
  `search_messages` without filter omits
  disallowed hits; `get_thread` with
  disallowed `conversation`+`thread_ts`
  → not-found; `get_context` with
  disallowed `conversation` → zero items;
  `list_conversations` omits disallowed
  IDs; `thread_ts` in a disallowed
  conversation cannot be exfiltrated via
  an allowlisted conversation;
  `get_user` for a user who appears only
  in a disallowed conversation returns
  workspace-level fields only — no
  membership or existence signal
  (mcp-tools-FR-007 user-lookup vector) —
  and `get_user` still resolves through
  any profile View un-gated per
  mcp-tools-FR-008
- [x] 4.2 Add negative audit tests proving no
  tool argument can widen `Server.profile`
  and that the second call still logs the
  same profile, plus that query text and
  message bodies never appear in audit
  lines per mcp-profiles-FR-003 and FR-004

## 5. Integration and docs

- [x] 5.1 Verify `go vet ./...` and
  `go test -race -count=1 ./...` with the
  fixture `slack.db` (edits, tombstones,
  redactions, threads spanning days) now
  exercised per-profile; no Slack, Chrome,
  Ollama, or network required
- [x] 5.2 Update repo documentation: README.md
  gains `serve --profile` usage, the
  profile map file format, the precedence
  chain, and the audit log shape; AGENTS.md
  gains `pkg/mcpserver/audit.go` in Project
  Structure and `mcp-profiles` in Active
  Technologies; `config/settings.json.example`
  documents the `profiles` map format.
  Tutorial opportunity acknowledged and
  deliberately folded into this README
  coverage plus website-docs epic #34: the
  operator walkthrough (authoring the
  profiles map, choosing `--profile` vs
  `--allowlist`, one serve process per
  opencode client, persisting stderr audit
  logs) needs no separate tutorial artifact
- [x] 5.3 Constitution alignment verification
  against .specify/memory/constitution.md:
  confirm II Go-First Architecture (Go-only,
  no new dependency), V Concurrency &
  Resilience (concurrent per-profile
  readers, bounded drain with non-blocking
  audit emission), VI Security First
  (deny-by-default, owner-only 0600
  access-config, no credential surface,
  sanitized audit log), and IX Documentation
  Maintenance (task 5.2 complete) still
  pass, and record the result in the phase
  checkpoint
