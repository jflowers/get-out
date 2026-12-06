## Why

get-out v2 (epic #18) splits where data goes
from who may see it. Collection scope lives
on M1 as `conversations.json` — the allowlist
that decides which Slack conversations are
archived into `raw/*.jsonl` and then built
into `slack.db` on lap1. Serving scope must
be independent: the archive on lap1 may hold
every conversation the collector pulled, but
each AI agent on lap1 should see only the
conversations the operator authorized for that
agent.

Today `get-out serve` (landed in #30) has a
single allowlist for the whole server. It
loads a flat file `{"conversations":
["C06..."]}` named by
`server.mcpAccessConfig` or a comma-separated
`--allowlist` flag, with flag over file over
empty fail-closed. Every tool call is gated
through one `store.View` built from that one
list. There is no way to give two agents
different views of the same database without
running two differently-configured servers
manually and remembering which allowlist
belongs to which agent — an error-prone
deployment that also leaves no audit trace of
which agent ran which tool.

Without per-agent scoping, an agent with a
broad task can enumerate or search into
conversations the operator intended to keep
private, and the operator has no record to
detect it. The fix is issue #31: a config file
on lap1 that maps agent profiles to allowed
conversation IDs (deny by default), a
`--profile` flag that pins the running server
to one profile, store-level gating that makes
a disallowed conversation look like it does not
exist through every tool vector, and
structured logging of which profile ran which
tool without logging message bodies.

## What Changes

- **Profile map file on lap1** — a JSON file
  (pointed to by the existing
  `server.mcpAccessConfig` setting, same
  traversal guard and `~` expansion) whose
  top-level shape is
  `{"profiles": {"<name>": {"conversations":
  [...]}, ...}}`. Each profile name and each
  conversation ID is validated at startup
  against `^[A-Za-z0-9_-]+$` (1 to 64
  ASCII characters) and
  `^[A-Z0-9]+$` respectively. An unknown
  profile or a missing file when configured is
  a startup error; an empty `profiles` map is
  valid and means no profile is configured
  (empty fail-closed per the precedence
  chain). Deny by
  default: a profile sees only its listed
  conversations.

- **`serve --profile <name>`** — the profile
  is selected once at startup and is
  immutable for the life of the process. Tool
  arguments cannot change it. The new
  precedence chain is the normative five-step
  mcp-profiles-FR-002 chain: `--allowlist`
  flag (explicit override, still supported
  for single-profile debugging); `--profile`
  selection from the profile map; the legacy
  flat `{"conversations": [...]}` file
  (still accepted as a one-profile database,
  with a deprecation warning); neither flag
  nor file — empty fail-closed; and a
  new-shape file selected without
  `--profile` — also empty fail-closed, with
  a warning naming the file. See design.md
  decision 1 for the full rationale and
  backward-compat story.

- **Allowlist reaches every query** —
  unchanged from #30/#28: the server holds
  one `store.View` for the selected profile's
  allowlist and every content tool
  (`list_conversations`, `search_messages`,
  `get_thread`, `get_context`) composes its
  SQL through that view. `get_user` stays
  workspace-level and not allowlist-gated,
  per the store contract, but it MUST NOT
  leak conversation existence. A disallowed
  conversation is indistinguishable from a
  missing conversation through every vector:
  direct ID, `thread_ts` dereference, FTS
  search hit, or conversation filter.

- **Audit log** — each tool invocation emits
  one structured log line (stderr, JSON, never
  stdout which is the MCP wire) with
  timestamp, profile name, tool name, and
  request ID. Message bodies, query text, and
  user data are never logged.

Explicitly out of scope: changing the
collector or ingest scope, adding network
transport, re-introducing Drive, or
per-message ACLs (the unit is the
conversation, which matches the collector
scope and the store's `View` predicate).

## Capabilities

### New Capabilities

- `mcp-profiles`: per-agent profile selection
  and validation for `get-out serve` —
  profile map file format, `--profile` flag,
  startup validation, immutability, precedence
  over the legacy flat format, and audit
  logging of profile and tool without message
  bodies

### Modified Capabilities

- `mcp-server`: the read-only server's
  allowlist now comes from the selected
  profile's conversation list rather than a
  flat file alone; startup validates the
  profile map, enforces the new precedence
  chain, and emits the audit log
- `mcp-tools`: every tool's allowlist-gating
  contract is strengthened to require
  indistinguishability for disallowed
  conversations through every vector
  (`conversation` filter, `thread_ts`,
  search, and context window), not just the
  direct ID path — and the user-lookup
  vector is closed by `get_user` still
  succeeding with workspace-level fields
  only (never not-found, never gated, per
  mcp-tools-FR-005)
- `store-queries`: no new query type, but the
  `View` allowlist predicate that #28
  introduced is now exercised per-profile;
  this change adds no store package change
  except the test fixture helpers needed for
  profile coverage

### Removed Capabilities

- None — the legacy flat
  `{"conversations": [...]}` file keeps
  working (one-profile mode) so existing
  `mcp-access.json` files on lap1 do not
  break.

## Impact

- **pkg/mcpserver/accessconfig.go** (modify):
  extend the loader to parse both the legacy
  flat shape and the new
  `{"profiles": {...}}` shape, validate
  profile names (`^[A-Za-z0-9_-]+$`) and
  per-profile conversation IDs
  (`^[A-Z0-9]+$`), return a profile map, and
  emit a deterministic error naming the
  profile and entry index on failure.
- **pkg/mcpserver/server.go** (modify): add
  profile resolution (flag over file with the
  legacy fallback), hold the selected profile
  name on `Server`, reject unknown profiles
  and credential-bearing config keys at
  startup, and thread the profile name into
  the audit logger.
- **internal/cli/serve.go** (modify): add
  `--profile` flag, wire it through
  `serveParams`/`mcpserver.Options`, document
  the precedence chain in `--help`.
- **pkg/mcpserver/audit.go** (new): structured
  audit logger — one JSON line per tool call
  with `ts`, `profile`, `tool`, `request_id`,
  `duration_ms`, and `error` (no bodies);
  stderr only.
- **go.mod**: no new dependency (pure Go,
  stdlib `encoding/json` and `log/slog`).
- **config/settings.json.example** (modify):
  document that `server.mcpAccessConfig` now
  points to the profile map file.
- **Documentation**: README.md gains
  `serve --profile` usage and the profile
  map file format; AGENTS.md gains the new
  `mcp-profiles` capability in Active
  Technologies.
- **No collector, ingest, build, or store
  schema change**: `pkg/store` is consumed
  as-is; the `View` allowlist predicate from
  #28 is exercised per-profile without a new
  query.
- **Downstream**: #32 (additional tools or
  transports) composes over the same
  `View`; #34 (website docs) tracks the
  `serve --profile` docs separately. Blog
  opportunity noted and deferred: the
  operator trust story — per-agent
  least-privilege views of the Slack
  archive — is deliberately deferred to #34
  rather than left unconsidered.

## Constitution Alignment

Assessed against the repository's governing
constitution (.specify/memory/constitution.md,
v1.3.0) — the highest-authority document for
this project. Collector-side principles (I
Session-Driven Extraction, III Stealth &
Reliability, IV Two-Tier Extraction) and the
retired Drive principles (VII, VIII) are
untouched by this serving-side change; the
principles this change must uphold:

### II. Go-First Architecture

**Assessment**: PASS

The profile loader, precedence resolution, and
audit logger are pure Go over stdlib
`encoding/json` and `io.Writer` inside the
existing single static binary. No new external
dependency enters go.mod, preserving
single-binary deployment.

### V. Concurrency & Resilience

**Assessment**: PASS

Two `get-out serve` processes (one per
profile) MAY run concurrently against the same
read-only `slack.db`, matching the store's
concurrent-reader design. The audit logger is
best-effort and MUST NOT block or wedge the
bounded mcp-server-FR-005 drain on
SIGINT/SIGTERM, so serving resilience is
preserved under signal shutdown.

### VI. Security First

**Assessment**: PASS

No credentials are added: the profile map
carries only conversation IDs, and the #30
credential rejection is restated as
mcp-server-FR-010 for explicit re-review. The
access-config file follows the constitution's
approved local persistence pattern (plain
text, mode 0600, owner-only — enforced at
startup per mcp-profiles-FR-001). Deny by
default: an unknown profile, malformed entry,
or unselected new-shape file resolves to empty
fail-closed. The audit log carries no message
bodies, query text, filter values, or
user-supplied error content.

### IX. Documentation Maintenance

**Assessment**: PASS

Task 5.2 updates README.md (`serve --profile`
usage, profile map format, precedence chain,
audit log shape), AGENTS.md, and
`config/settings.json.example` before this
change is considered complete, per the
constitution's documentation review checklist.
