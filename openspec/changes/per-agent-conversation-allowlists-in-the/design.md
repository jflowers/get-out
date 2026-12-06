## Context

get-out v2 (epic #18) is a collector-to-
archive pipeline:

```
collector (Chrome/CDP + Granite Guardian)
  -> POST over SSH tunnel -> ingest -> raw/*.jsonl
  -> build -> slack.db (SQLite + FTS5, rebuildable)
  -> serve (read-only MCP, per-agent allowlists)
```

The raw JSONL contract is on main
(`pkg/rawrecord`, #21). The store slice
(#28, `pkg/store`) defined the SQLite
schema (v1, `PRAGMA user_version`,
migrator, transactional write path) and
the allowlist-gated `View` read surface
(`view.go`, `search.go`, `thread.go`,
`daycontext.go`, `aroundts.go`,
`entities.go`) — every content query
composes its SQL through the view's
allowlist predicate (`IN (?, …)` with bound
parameters, or `1=0` for empty
fail-closed, `store-access` FR-001/FR-002).
The build slice (#29) walks `raw/` and
populates `slack.db` via that write path.
`get-out serve` landed in #30
(`pkg/mcpserver`: `server.go`,
`transport.go`, `present.go`,
`accessconfig.go`, `tools_*.go`; CLI in
`internal/cli/serve.go`): it opens
`slack.db` read-only through
`store.OpenReadOnly`, holds one `View` for
one allowlist, and serves five tools over
stdio.

The allowlist plumbing that exists today in
`pkg/mcpserver` is in
`pkg/mcpserver/accessconfig.go` (file →
allowlist) and `pkg/mcpserver/server.go`
(flag over file over empty fail-closed
precedence, `resolveAllowlist`,
`parseAllowlistFlag`, and `Server` holding
the `View`). The config plumbing is in
`pkg/config/types.go` (`ServerConfig` with
`DataDir`, `IngestBind`, `MCPAccessConfig`
plus the `..` traversal guard, `~` expansion
at the use site, and `settings.json`
toleration of unknown keys). The file that
`server.mcpAccessConfig` names is a UTF-8
JSON object `{"conversations":
["C06..."]}` with per-entry
`^[A-Z0-9]+$` and empty array valid
fail-closed (landed #30, design decision
6, loader
`LoadAccessConfig`/`parseAccessConfig`).

This change does not exist yet:
`pkg/mcpserver` has no notion of a profile,
`get-out serve` has no `--profile` flag, and
there is no audit log.

Constitution alignment is assessed in the
proposal; the decisions below note where
they lean on it.

## Goals / Non-Goals

### Goals

- Give each agent on lap1 a different view of
  the same `slack.db` by mapping a profile
  name to an allowlist, deny-by-default
- Make the chosen profile immutable for the
  life of the server process so tool
  arguments cannot widen it
- Keep every store query gated through the
  same `View` predicate that #28 introduced
  — no new query, no store write
- Log which profile ran which tool without
  logging message bodies or query text
- Preserve backward compat for the single-
  allowlist file that lap1 already has

### Non-Goals

- Changing the collector scope
  (`conversations.json` on M1) or the ingest
  or build pipeline
- Per-message or per-user ACLs — the unit
  stays the conversation, which matches the
  collector scope and the store's predicate
- Network transport (still stdio only; a later
  `ServeHTTP` reuses the same `Server` and
  `View`)
- Replacing the `View` with a new query type;
  the existing FTS5 search, thread, and
  context queries already accept the
  allowlist predicate
- Any collector, ingest, or secrets change

## Decisions

Constitution alignment is assessed in the
proposal; the decisions below note where they
lean on it.

### 1. Profile map file format and precedence
over the legacy flat file

The file that `server.mcpAccessConfig` names
grows one new top-level key:

```json
{
  "profiles": {
    "herdr":       {"conversations": ["C06SERVA", "C06SERVB"]},
    "researcher":  {"conversations": ["C06SERVA"]},
    "empty":       {"conversations": []}
  }
}
```

Contract of the new shape:

- `profiles` is required when the profile
  shape is used; it is an object whose keys
  are profile names and whose values are
  objects carrying exactly one allowed key
  `conversations`.
- A profile name MUST match
  `^[A-Za-z0-9_-]+$` (1 to 64 ASCII
  characters — the charset is single-byte
  ASCII, so byte and character limits
  coincide — chosen to be safe for both JSON
  keys and filenames/log fields, and strict
  enough that `..`, `/`, and whitespace are
  impossible). A malformed name fails startup
  naming the profile key.
- Each `conversations` entry MUST match
  `^[A-Z0-9]+$`, the same rawrecord-safe
  charset that #30 and `store.View` enforce.
  A malformed entry fails naming the profile
  and the entry index.
- An empty array is valid and means
  fail-closed for that profile (the same
  `View` empty-allowlist rule from #30:
  zero rows, no error).
- An empty `profiles` object is valid and
  means "no profile is configured" — a
  `--profile` that names any key fails with
  `unknown profile`.
- The file is bounded untrusted input: the
  loader fails startup naming the path and
  the exceeded limit when the file exceeds
  1 MiB, holds more than 256 profiles, more
  than 4,096 conversation IDs in one
  profile, or more than 65,536 IDs across
  all profiles; duplicate conversation IDs
  within one profile fail naming the profile
  and the duplicated ID.
- The file is the authorization matrix and
  gets the constitution's credential bar:
  after path resolution the loader requires
  owner-only permissions (mode 0600 or
  stricter — no group or other bits) and
  fails startup naming the path and current
  mode otherwise.

The loader (`LoadAccessConfig` →
`parseAccessConfig` in `accessconfig.go`)
accepts both shapes and rejects mixing them:

- Legacy: `{"conversations": [...]}` — still
  valid, parsed as before, loader returns a
  one-entry map under a synthetic key
  `__legacy__` and the server treats it as a
  one-profile database. A deprecation warning
  is emitted on stderr so the operator knows
  to migrate to `profiles`.
- New: `{"profiles": {...}}` — the only
  other valid shape. Any other top-level key,
  a `profiles` value that is not an object,
  a profile value that carries a key other
  than `conversations`, a missing
  `conversations` array inside a profile, or
  both `conversations` and `profiles` at the
  top level, all fail naming the path and the
  offending key — the same strictness rule
  that #30's loader applies to its flat
  file, because a silent typo in an access-
  control file is worse than a failed
  startup.

Precedence that the server (`server.go`
`resolveAllowlist` / `resolveProfile`)
implements:

1. ` --allowlist` flag non-empty — explicit
   operator override, parsed exactly as
   #30 did (comma-separated, no whitespace
   trimming, empty segment fails naming the
   index). When set, the access-config file
   is not read at all. This is intentionally
   the highest precedence because it is the
   only way to run a one-off debugging allowlist
   without editing the profile map.

2. ` --profile <name>` with a configured
   `server.mcpAccessConfig` file in the new
   `profiles` shape — the selected profile's
   conversation list is the allowlist. An
   unknown `--profile` name fails naming the
   name and the available profiles.

3. ` --profile` omitted and the file is
   legacy flat — the flat `conversations`
   array is the allowlist (backward compat,
   no flag needed). This is why the legacy
   shape still matters: an existing lap1 with
   `~/.get-out/mcp-access.json` containing
   the flat allowlist keeps working after the
   upgrade with no flag change.

4. Neither flag nor file — empty fail-closed
   allowlist (the server starts, every
   content tool returns zero rows, per
   `store-access` FR-002).

5. ` --profile` omitted and the file is the
   new `profiles` shape — empty fail-closed
   with a warning naming the file and that no
   profile was selected. The operator must
   pass `--profile`; the server does not guess
   by picking the first profile or by merging.

Alternatives considered:

- One file per profile (for example
  `~/.get-out/profiles/<name>.json`).
  Rejected — the operator would need to
  manage many files and their permissions,
  and a single JSON file is already the
  deployed shape for `server.mcpAccessConfig`.
- Map merging (`--profile` plus
  `--allowlist` union). Rejected — the
  security property is deny by default and a
  union would let a tool argument widen the
  allowlist; the precedence chain is a
  strict override, not a merge.
- Replacing `server.mcpAccessConfig` with a
  new `server.mcpProfiles` key. Rejected —
  that would orphan the existing
  `mcp-access.json` file and its `..` guard
  and `~` expansion, and the migration
  would be a breaking config change for no
  structural gain; reusing the same setting
  keeps the path validation that #30 already
  established.

This decision is structural, not advisory
(constitution IV): the loader and the
server's precedence are the whole access-
control boundary; there is no other place an
allowlist can enter.

### 2. `--profile` is a startup pin, not a
tool parameter

`get-out serve` gains one flag:

```
--profile string
  Profile name selecting the allowlist from
  the access-config profile map (overrides
  the legacy flat allowlist; --allowlist
  overrides both)
```

The flag is read once in
`internal/cli/serve.go` `serveParams` and
threaded into `mcpserver.Options.Profile`
(adding one field to `Options`). `New`
resolves the allowlist from the profile map
at construction and holds the selected name
on `Server.profile` (a plain string, not a
mutable reference). No tool handler accepts a
`profile` parameter and no tool input can
change which `View` queries run through.
Tool inputs that carry `conversation`,
`from`, or `thread_ts` are validated against
`^[A-Z0-9]+$` and the canonical `ts` shape
before any query, exactly as #30 already
does — but even a well-formed
`conversation` value that is outside the
allowlist is treated as not-found, not as an
error, so the caller cannot distinguish
"you are not allowed" from "it does not
exist" (decision 4).

The profile string is also carried into the
audit logger (decision 5) so the log line
names which profile ran which tool. A server
started with `--allowlist` (explicit
override) logs `profile: "--allowlist"`
rather than inventing a profile name — the
flag is the provenance when it is the
source of truth.

If both `--profile` and `--allowlist` are
set, `--allowlist` wins (precedence 1) and
the profile map is not read; the server
logs the `--allowlist` provenance and emits
a warning that `--profile` was ignored
because `--allowlist` overrides it.

### 3. Every query goes through the same `View`

No new `pkg/store` query is needed. The
`View` already carries the
`allowlistPredicate` that `Search`,
`GetThread`, `GetDayContext`,
`GetAroundTsContext`, and
`ListConversations` all compose (the
`store-access` FR-004 bound-parameter
discipline). The per-profile change is only
which allowlist the `View` is constructed
with: `st.View(selectedProfileAllowlist)`.
The `Server` keeps holding exactly one `View`
(the same invariant that #30 introduced —
"the server holds its read state only as a
`store.View`") and every tool handler is
still a thin adapter over a `View` method
(design decision 4 in #30). `get_user`
stays workspace-level and not
allowlist-gated; it cannot be used to learn
whether a conversation exists because it
takes only a user ID and returns only user
metadata.

The server's `New` still validates the
allowlist entries with provenance
(profile name + index) before it opens the
database, and the database path still goes
through the FR-001 canonicalize/traversal/
symlink/regular-file/boundary discipline,
including the `--db` flag's exemption from
the `DataDir` boundary that #30 documented.

Alternatives considered: constructing one
`View` per profile and switching at request
time. Rejected — the MCP session is a
single stdio stream for one agent, not a
multi-tenant HTTP server, and a server that
holds many views would be one mutable
dispatch table away from a confused-deputy
tool that picks the wrong one.

### 4. Indistinguishability: a disallowed
conversation looks like it does not exist

The `View`'s `IN (…)` predicate already
guarantees that a disallowed conversation
produces zero rows for `list_conversations`,
`search_messages`, `get_context`, and the
`Search` behind `get_thread`'s parent
lookup. What this change adds is the
explicit contract that the indistinguishability
holds through every tool vector, not just the
direct `conversation` filter:

- `search_messages` with a `conversation`
  filter outside the allowlist returns zero
  rows without error, same as a filter for a
  missing conversation.
- `search_messages` without a filter never
  returns a hit from a disallowed
  conversation, even if the FTS index
  contains it — the view's predicate joins
  the message row, it does not post-filter.
- `get_thread` with a `conversation` outside
  the allowlist returns not-found, even if
  `thread_ts` identifies a real thread. The
  same holds when `thread_ts` belongs to a
  disallowed conversation and `conversation`
  is allowlisted — there is no cross-
  conversation thread lookup to confuse.
- `get_context` with a `conversation` outside
  the allowlist returns zero items.
- `get_user` is the one deliberate exception
  to not-found semantics: it still succeeds
  for any known user — workspace-level fields
  only, un-gated through any view per
  mcp-tools-FR-005 — and its response
  carries no conversation membership or
  existence signal. The user-lookup vector
  is closed by field-level non-leakage, not
  by returning not-found.

This is not a new `WHERE` clause; it is the
same `allowlistPredicate` that #30 already
wired, now exercised from a profile-selected
view and verified with negative tests that
enumerate every vector. The added tests also
prove that a `thread_ts` cannot be used to
smuggle data: `get_thread` validates both
`conversation` (`^[A-Z0-9]+$`) and
`thread_ts` (`^[0-9]+\.[0-9]+$`) before any
SQL, and the thread query is
`WHERE conversation_id = ? AND thread_ts = ?`
inside the view's predicate, not an
unscoped `WHERE thread_ts = ?`.

### 5. Audit log: profile and tool, never
bodies

Each tool invocation emits one line on
stderr (never stdout, which is the MCP wire
— the same discipline that #30's
`internal/cli/serve.go` documents):

```json
{"ts":"2026-12-06T12:00:00Z",
 "profile":"herdr",
 "tool":"search_messages",
 "request_id":"01H…",
 "duration_ms":12,
 "error":null}
```

Fields `ts`, `profile`, `tool`, and
`request_id` are always present; `error`
is null on success and a sanitized error
classification on failure — the failing
operation and category (for example
`validation: conversation`), bounded to 256
bytes, never echoing user-supplied values;
the verbatim tool error goes only to the
MCP caller, never to the audit line;
`duration_ms` is the
handler's wall time. No field carries the
query text, filter values, message text,
user data, or any pre-redaction payload —
the redaction invariant from #30
(`mcp-presentation` FR-002: the response
never un-redacts) is not weakened by
logging. The profile name is the one
selected at startup, so the log line binds
the agent profile to the tool call even
when the tool itself cannot name the
profile (decision 2). A server started with
`--allowlist` logs `profile: "--allowlist"`
so the operator can distinguish an explicit
override from a profile selection.

The logger is a small `audit.go` type
behind an interface so tool handlers are
tested without I/O. Emission is
non-blocking by mechanism: handlers enqueue
the line on a bounded buffer (a channel
holding at most 256 pending lines) drained
by a single background writer goroutine
that owns the marshal and the `io.Writer`
Write (stderr in production, a
`bytes.Buffer` in tests); a full buffer
drops the line immediately rather than
blocking the handler, and shutdown flushes
under the 10-second drain deadline,
abandoning lines that do not make it.
`slog` is not added as
a dependency — the existing `charm/log` is
not used on the MCP wire either, and a
plain `encoding/json` line keeps the
single-binary contract and the no-new-dep
rule from the proposal.

The `Server`'s lifecycle (decision 2 in
#30 — `store.OpenReadOnly`, `View`, refusal
on absent DB or version mismatch,
credential-field rejection, drain window)
does not change except to thread the profile
name through it; `Serve`/`ServeContext`'s
10-second bounded drain and second-signal
skip keep their existing behavior.

## Risks / Trade-offs

- **Profile name charset over-strictness**:
  `^[A-Za-z0-9_-]+$` rejects spaces and dots
  that an operator might expect. Mitigation:
  the startup error names the bad key and the
  allowed charset, and the operator edits one
  JSON key — not a migration.
- **Legacy flat file kept alive**: the parser
  now has two valid shapes, which adds one
  branch to the loader. Mitigation: the
  branch is tested (`flat`, `profiles`,
  `both`, `neither`), the warning nudges
  migration, and a future change can remove
  the legacy path after a release.
- **Audit log is stderr, not a file**:
  opencode's MCP config launches `get-out
  serve` and its stderr is typically
  discarded unless the operator redirects it.
  Accepted: the wire is stdout and must stay
  clean, and lap1's process supervisor (or
  `2>> ~/.get-out/serve-audit.log`) is the
  right place to persist stderr; the server
  does not own file rotation.
- **MCP SDK churn**: same risk as #30 (the
  Go MCP SDK is relatively new). Mitigation
  unchanged: pin the released version,
  keep tool handlers SDK-agnostic (validate
  inputs before SDK framing).
- **Database replaced under a running
  server**: same behavior as #30 — the server
  keeps serving its already-open snapshot;
  store busy/I/O errors surface as tool
  errors naming the operation, new database
  visible only after restart. Hot-reload of
  the profile map is out of scope; a profile
  change requires restart.
- **Build dependency**: `slack.db` still does
  not exist until `get-out build` runs; the
  server refuses to start with the same
  "database not found at <path>: run
  `get-out build`" error from #30. Tests use
  a fixture DB and do not need a real build.
