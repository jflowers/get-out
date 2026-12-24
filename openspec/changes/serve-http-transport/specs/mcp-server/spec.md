<!--
  Requirement-numbering allocation (convention pack MP-014):
  This change adds no `mcp-server` requirement. FR-011
  and above stay reserved for future changes.
  Modified: FR-004 Stdio Transport; FR-005 Lifecycle and
  Shutdown; FR-009 Single-Process Profile Isolation.
  Archive order: these deltas target the mcp-server spec
  that pkg-mcpserver-get-out-serve-read-only-mc and
  per-agent-conversation-allowlists-in-the create. Both
  MUST archive first, in that order.
-->

## MODIFIED Requirements

### Requirement: Stdio Transport

**ID: mcp-server-FR-004**

The server MUST serve MCP over stdio by default:
JSON-RPC messages on stdin/stdout, with the MCP handshake
and tool registration handled by the SDK. It MUST
validate tool inputs against their JSON Schemas
before executing handlers, and a malformed
request MUST return a JSON-RPC error without
executing the tool. Streamable HTTP MUST be
available only through `--http`, as specified by
`mcp-http`. The older HTTP+SSE transport MUST NOT
be present.

#### Scenario: Malformed tool input rejected

- **GIVEN** a running server
- **WHEN** a client calls `search_messages` with
  a missing required `query`
- **THEN** the server MUST return a JSON-RPC
  error and MUST NOT execute the search

**Previously**: SSE/HTTP transport MUST NOT be
present in this slice.

### Requirement: Lifecycle and Shutdown

**ID: mcp-server-FR-005**

In stdio mode, `get-out serve` MUST block until
SIGINT/SIGTERM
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
stdio server (`get-out build`'s temp-DB swap), the
server MUST keep serving the already-open
snapshot: store-layer busy or I/O errors MUST
surface as tool errors naming the operation (per
mcp-tools FR-006), never a panic, and the new
database MUST become visible only after restart —
hot-reload is out of scope for stdio mode. HTTP
mode follows mcp-http-FR-009 for shutdown and
mcp-http-FR-010 for a replaced database.

#### Scenario: Database replaced under a running server

- **GIVEN** a running stdio server whose `slack.db` is
  atomically replaced by `get-out build`
- **WHEN** tools continue to be called
- **THEN** the server MUST keep serving the
  already-open snapshot
- **AND** any busy or I/O error MUST surface as a
  tool error naming the operation, never a panic

#### Scenario: Graceful shutdown on SIGTERM

- **GIVEN** a running stdio server with an in-flight
  `search_messages` call
- **WHEN** SIGTERM is received
- **THEN** the in-flight call MUST complete
- **AND** the server MUST exit 0 after closing
  the database

#### Scenario: Stuck handler does not block shutdown

- **GIVEN** a running stdio server with an in-flight
  handler that never returns
- **WHEN** SIGTERM arrives
- **THEN** the process MUST exit within the
  10-second drain window
- **AND** the stuck handler's caller MUST receive
  a tool error naming the operation

**Previously**: these rules applied to every
`get-out serve` process, stdio being the only mode.

### Requirement: Single-Process Profile Isolation

**ID: mcp-server-FR-009**

A stdio server process MUST be single-profile: it
holds exactly one `store.View` for one
profile's allowlist (or the ` --allowlist`
override) for its entire lifetime. The
`Server` type MUST carry the selected profile
name so the audit logger and error messages
can name it, and the type MUST NOT expose a
method to change the allowlist after
construction. An HTTP server process MAY hold
several `Server` values, one per configured
client, each with its own fixed profile and
`View`; a request MUST NOT reach a `Server`
other than its client's. Two server processes for two
profiles MAY run concurrently against the
same `slack.db` file (the store's read-only
open permits concurrent readers), each with
its own `View`.

#### Scenario: Two profiles run concurrently

- **GIVEN** a `slack.db` and a profile map
  with `herdr: [C06A]` and
  `researcher: [C06B]`
- **WHEN** two `get-out serve` processes are
  started, one ` --profile herdr` and one
  ` --profile researcher`
- **THEN** each MUST see only its own
  conversations

#### Scenario: HTTP process keeps profiles apart

- **GIVEN** one HTTP process with client `a` on
  profile `herdr` and client `b` on `researcher`
- **WHEN** each client calls the same tool
- **THEN** each call MUST run through that client's
  own `Server` and `View`

**Previously**: every server process held exactly
one profile and one `View`.
