<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `mcp-server`):
  FR-001 through FR-006.
  Reserved for future changes of this capability: FR-007
  and above.
  Sibling capabilities: `mcp-tools` requirements live in
  specs/mcp-tools/spec.md; `mcp-presentation`
  requirements live in specs/mcp-presentation/spec.md.
  Requirement-id map: FR-001 Read-Only Database Open;
  FR-002 No Write Tools and No Slack Credentials;
  FR-003 Allowlist-Gated View; FR-004 Stdio Transport;
  FR-005 Lifecycle and Shutdown; FR-006 Opencode MCP
  Config.
-->

## ADDED Requirements

### Requirement: Read-Only Database Open

**ID: mcp-server-FR-001**

The server MUST open `slack.db` read-only. The
resolved database path — from `--db` or from
`ServerConfig.DataDir` joined with `slack.db` —
MUST be canonicalized (`filepath.Clean`/`Join`),
MUST NOT contain a `..` segment after
canonicalization, and MUST be resolved through
symlinks (`filepath.EvalSymlinks`): the
regular-file check applies to the resolved path,
and an unresolvable symlink or a resolved
non-regular file MUST fail startup naming the
requested and resolved paths. When the path is
derived from `ServerConfig.DataDir` (not set by
`--db`), the resolved database path MUST remain
within the resolved `DataDir` directory — a
symlink escape MUST fail startup naming both
paths. The server MUST use the store's read-only
open path (the path that refuses WAL recovery
and never checkpoints), and it MUST refuse to
start when the database file is absent, when
`PRAGMA user_version` does not match the binary's
expected version, or when the file cannot be
opened read-only. The error MUST name the path
and the reason, and the server MUST NOT fall
back to a writable open or to serving empty
results.

#### Scenario: Database absent

- **GIVEN** `slack.db` does not exist at the
  resolved path
- **WHEN** `get-out serve` starts
- **THEN** it MUST exit with a non-zero status
  and an error naming the path and stating that
  the database was not found

#### Scenario: Schema version mismatch

- **GIVEN** `slack.db` exists but its
  `user_version` is newer or older than the
  binary's
- **WHEN** `get-out serve` starts
- **THEN** it MUST refuse the database with an
  error naming both versions

#### Scenario: Traversal database path rejected

- **GIVEN** `get-out serve --db ../../etc/passwd`
- **WHEN** the server starts
- **THEN** startup MUST fail with an error naming
  the rejected path before any database open is
  attempted

#### Scenario: Symlink escape rejected

- **GIVEN** a `DataDir` whose `slack.db` is a
  symlink to a file outside the resolved `DataDir`
  tree
- **WHEN** the server starts
- **THEN** startup MUST fail with an error naming
  the requested and resolved paths

### Requirement: No Write Tools and No Slack Credentials

**ID: mcp-server-FR-002**

The server MUST expose no tool that writes to the
database, to the raw JSONL tree, or to Slack. It
MUST NOT read, require, or accept Slack
credentials (tokens, cookies, `localStorage`
values) through any config key, flag, or
environment variable. Adding a credential-bearing
field to the server's config surface MUST be a
validation error.

#### Scenario: Credential field rejected

- **GIVEN** a server config that contains a
  Slack token field
- **WHEN** `get-out serve` validates the config
- **THEN** validation MUST fail with an error
  naming the field

#### Scenario: Tool list contains no writes

- **GIVEN** a running server
- **WHEN** a client lists available tools
- **THEN** every listed tool MUST be read-only

### Requirement: Allowlist-Gated View

**ID: mcp-server-FR-003**

The server MUST hold its read state only as a
`store.View` constructed with an explicit
allowlist of conversation IDs. It MUST NOT hold a
writable `*store.Store` handle for queries, and it
MUST NOT expose any query path that bypasses the
view. An empty allowlist MUST be valid and MUST
cause every content tool to return zero rows
without error (fail-closed). Allowlist entries
come from the access-config file named by
`ServerConfig.MCPAccessConfig` — a UTF-8 JSON
object whose `conversations` array carries the
IDs — or from the `--allowlist` flag
(comma-separated IDs; the flag takes precedence
over the file). Every entry MUST be validated
against `^[A-Z0-9]+$` at startup, and a malformed
entry MUST fail startup with an error naming the
entry and the file or flag it came from. A
configured access-config file that is missing,
unreadable, unparseable, or carries an invalid
entry MUST fail startup naming the path; an
absent file setting and absent flag together mean
an empty allowlist (valid, fail-closed).

#### Scenario: Empty allowlist is fail-closed

- **GIVEN** a server started with an empty
  allowlist
- **WHEN** any content tool is called
- **THEN** it MUST succeed and return zero
  results

#### Scenario: Malformed allowlist ID rejected

- **GIVEN** an allowlist containing
  `../raw` or `C06'; DROP TABLE messages; --`
- **WHEN** `get-out serve` starts
- **THEN** startup MUST fail with an error naming
  the invalid ID before any query runs

### Requirement: Stdio Transport

**ID: mcp-server-FR-004**

The server MUST serve MCP over stdio: JSON-RPC
messages on stdin/stdout, with the MCP handshake
and tool registration handled by the SDK. It MUST
validate tool inputs against their JSON Schemas
before executing handlers, and a malformed
request MUST return a JSON-RPC error without
executing the tool. SSE/HTTP transport MUST NOT
be present in this slice.

#### Scenario: Malformed tool input rejected

- **GIVEN** a running server
- **WHEN** a client calls `search_messages` with
  a missing required `query`
- **THEN** the server MUST return a JSON-RPC
  error and MUST NOT execute the search

### Requirement: Lifecycle and Shutdown

**ID: mcp-server-FR-005**

`get-out serve` MUST block until SIGINT/SIGTERM
(or stdin close), then shut down within a bounded
drain window: new requests are refused
immediately, in-flight tool handlers get a
10-second window to finish, and handlers still
running when the window expires are cancelled —
their callers receive a tool error naming the
operation — after which the database handle is
closed. A second signal skips the drain window
(immediate cancellation and close) and MUST NOT
leave the database in an unclean WAL state. The
command MUST return exit 0 on shutdown completed
within the window or after orderly cancellation,
and non-zero on startup validation failure. When
the database file is replaced under a running
server (`get-out build`'s temp-DB swap), the
server MUST keep serving the already-open
snapshot: store-layer busy or I/O errors MUST
surface as tool errors naming the operation (per
mcp-tools FR-006), never a panic, and the new
database MUST become visible only after restart —
hot-reload is out of scope for this slice.

#### Scenario: Database replaced under a running server

- **GIVEN** a running server whose `slack.db` is
  atomically replaced by `get-out build`
- **WHEN** tools continue to be called
- **THEN** the server MUST keep serving the
  already-open snapshot
- **AND** any busy or I/O error MUST surface as a
  tool error naming the operation, never a panic

#### Scenario: Graceful shutdown on SIGTERM

- **GIVEN** a running server with an in-flight
  `search_messages` call
- **WHEN** SIGTERM is received
- **THEN** the in-flight call MUST complete
- **AND** the server MUST exit 0 after closing
  the database

#### Scenario: Stuck handler does not block shutdown

- **GIVEN** a running server with an in-flight
  handler that never returns
- **WHEN** SIGTERM arrives
- **THEN** the process MUST exit within the
  10-second drain window
- **AND** the stuck handler's caller MUST receive
  a tool error naming the operation

### Requirement: Opencode MCP Config

**ID: mcp-server-FR-006**

The change MUST document the opencode MCP config
that launches `get-out serve` on lap1 via stdio,
including the command, required args (database
path and allowlist), and an example config
snippet. The documented config MUST work when
copied into the opencode MCP config file on lap1.

#### Scenario: Documented config launches server

- **GIVEN** the documented MCP config snippet
- **WHEN** opencode on lap1 launches the server
  via that config
- **THEN** the server MUST start and respond to
  `list_conversations`

## MODIFIED Requirements

None.

## REMOVED Requirements

None.
