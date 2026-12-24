<!--
  Requirement-numbering allocation
  (convention pack MP-014):
  Allocated to this change (capability `mcp-http`):
  FR-001 through FR-011.
  Reserved for future changes of this capability:
  FR-012 and above.
  Sibling capabilities: `mcp-server` and `mcp-profiles`
  deltas live beside this file.
  Requirement-id map: FR-001 HTTP Mode Is Opt-In;
  FR-002 Loopback Listener; FR-003 Stateless Serving;
  FR-004 Client File; FR-005 Bearer Authentication;
  FR-006 Client Isolation; FR-007 Request Limits;
  FR-008 Socket Activation; FR-009 Graceful Restart;
  FR-010 Replaced Database Is Reopened; FR-011 Health
  Endpoint.
-->

## ADDED Requirements

### Requirement: HTTP Mode Is Opt-In

**ID: mcp-http-FR-001**

`get-out serve --http <addr>` MUST serve MCP over
Streamable HTTP at the path `/mcp`. Without `--http`,
`serve` MUST use stdio exactly as before. `--http`
combined with `--profile` or `--allowlist` MUST fail
startup, because in HTTP mode the client's token selects
the profile.

#### Scenario: Default stays stdio

- **GIVEN** a configured server host
- **WHEN** `get-out serve` starts without `--http`
- **THEN** it MUST serve MCP over stdio and MUST NOT open
  a network listener

#### Scenario: Profile flag rejected in HTTP mode

- **GIVEN** a configured server host
- **WHEN** `get-out serve --http 127.0.0.1:8766 --profile
  agents` starts
- **THEN** startup MUST fail with an error naming both
  flags

### Requirement: Loopback Listener

**ID: mcp-http-FR-002**

The listener MUST be bound to a loopback address. Any
other address MUST fail startup with an error naming it,
including when the socket was inherited from systemd. The
server MUST reject a request whose `Host` header is not a
loopback host with status 403.

#### Scenario: LAN address rejected

- **GIVEN** a configured server host
- **WHEN** `get-out serve --http 0.0.0.0:8766` starts
- **THEN** startup MUST fail naming `0.0.0.0:8766`

#### Scenario: Inherited LAN socket rejected

- **GIVEN** systemd passes a socket bound to a LAN address
- **WHEN** `get-out serve --http systemd` starts
- **THEN** startup MUST fail naming the bound address

### Requirement: Stateless Serving

**ID: mcp-http-FR-003**

The server MUST NOT issue a session ID or require one, and
MUST NOT keep state about a client between requests. A
client that initialized against one server process MUST be
able to call tools on a later process without
initializing again.

#### Scenario: Tool call survives a restart

- **GIVEN** a client that initialized and listed tools
- **WHEN** the server process is replaced and the client
  calls a tool without initializing again
- **THEN** the call MUST succeed

### Requirement: Client File

**ID: mcp-http-FR-004**

HTTP mode MUST read its clients from the JSON file named
by `server.mcpClientsFile`. Each entry maps a client name
matching `^[A-Za-z0-9_-]{1,64}$` to exactly two keys:
`tokenSha256`, 64 lowercase hex characters, and `profile`,
a name in the profile map. The file MUST meet the path,
size and owner-only rules of mcp-profiles-FR-001. Any
violation, an empty client list or a repeated hash MUST
fail startup, naming the path and the entry but never the
hash.

#### Scenario: Unknown profile fails startup

- **GIVEN** a client whose `profile` is not in the profile
  map
- **WHEN** the server starts in HTTP mode
- **THEN** startup MUST fail naming the client and profile

#### Scenario: Group-readable file rejected

- **GIVEN** a client file with mode 0644
- **WHEN** the server starts in HTTP mode
- **THEN** startup MUST fail naming the path and mode

#### Scenario: Plain token rejected

- **GIVEN** an entry with a `token` key instead of
  `tokenSha256`
- **WHEN** the server starts in HTTP mode
- **THEN** startup MUST fail naming the client and MUST
  NOT print the value

### Requirement: Bearer Authentication

**ID: mcp-http-FR-005**

Every request to `/mcp` MUST carry
`Authorization: Bearer <token>`, and the SHA-256 of the
token MUST match a configured client. Otherwise the server
MUST answer 401 before reading the MCP message. Hashes
MUST be compared in constant time. The response MUST NOT
reveal whether any client or profile exists, and tokens
and their hashes MUST NOT appear in any log or response.

#### Scenario: Missing token

- **GIVEN** a running HTTP server
- **WHEN** a request to `/mcp` has no `Authorization`
  header
- **THEN** the response MUST be 401 and no tool MUST run

#### Scenario: Unknown token is not logged

- **GIVEN** a running HTTP server
- **WHEN** a request carries a token that matches no client
- **THEN** the response MUST be 401
- **AND** neither the token nor its hash MUST appear in
  the server's output

### Requirement: Client Isolation

**ID: mcp-http-FR-006**

Each authenticated request MUST run only through the
`View` of its client's profile. Nothing in the request
other than the token MUST affect which profile applies.
Concurrent requests from different clients MUST NOT see
each other's results.

#### Scenario: Two clients with different profiles

- **GIVEN** client `a` allowed `[C06A]` and client `b`
  allowed `[C06B]`
- **WHEN** both call `list_conversations` concurrently
- **THEN** each MUST receive only its own conversation

#### Scenario: Token replaced within one connection

- **GIVEN** a connection that made a request as client `a`
- **WHEN** the next request on it carries client `b`'s
  token
- **THEN** that request MUST use client `b`'s profile

### Requirement: Request Limits

**ID: mcp-http-FR-007**

The server MUST limit request bodies to 1 MiB, answering
413 above that. It MUST set timeouts for reading headers,
reading a request, writing a response and idle
connections. The write timeout MUST be longer than the
longest time a tool call is allowed to take.

#### Scenario: Oversized body

- **GIVEN** an authenticated client
- **WHEN** it sends a body larger than 1 MiB
- **THEN** the response MUST be 413 and no tool MUST run

### Requirement: Socket Activation

**ID: mcp-http-FR-008**

`--http systemd` MUST serve on the listening socket passed
by systemd. Startup MUST fail with an error naming the
problem when `LISTEN_PID` is not this process, or when the
number of passed sockets is not exactly one. It MUST NOT
fall back to binding an address itself.

#### Scenario: Started without a socket

- **GIVEN** no `LISTEN_FDS` in the environment
- **WHEN** `get-out serve --http systemd` starts
- **THEN** startup MUST fail stating that no socket was
  passed

### Requirement: Graceful Restart

**ID: mcp-http-FR-009**

On SIGTERM or SIGINT, HTTP mode MUST stop accepting
connections and MUST complete requests it has already
accepted, for up to 10 seconds. Tool calls still running
then MUST be cancelled, and the process MUST exit 0. A
second signal MUST skip the wait. The server MUST NOT shut
down an inherited socket for other holders, so connections
made during a restart wait for the next process.

#### Scenario: Running call finishes

- **GIVEN** a tool call that needs 2 more seconds
- **WHEN** SIGTERM arrives
- **THEN** its client MUST receive the normal result

#### Scenario: Call made during the restart

- **GIVEN** a server on an inherited socket has exited
- **WHEN** a client connects and calls a tool before the
  next process starts
- **THEN** the call MUST succeed once that process is
  serving

#### Scenario: Stuck call does not block the restart

- **GIVEN** a tool call that never returns
- **WHEN** SIGTERM arrives
- **THEN** the process MUST exit once the 10-second wait
  ends

### Requirement: Replaced Database Is Reopened

**ID: mcp-http-FR-010**

When the file at the database path has been replaced, HTTP
mode MUST serve later requests from the new file without a
restart. Requests already running MUST finish on the old
one, which MUST be closed after the last of them. If the
new file cannot be opened, the server MUST keep serving
the old one, MUST log a warning naming the path and
reason, and MUST try again on later requests, at most once
per second. The new file MUST pass every check in
mcp-server-FR-001.

#### Scenario: Rebuild becomes visible

- **GIVEN** a running HTTP server
- **WHEN** `get-out build` replaces `slack.db` with one
  holding a new message
- **THEN** a later search MUST find it without a restart

#### Scenario: Query running during the swap

- **GIVEN** a query in progress
- **WHEN** the database is replaced and another request
  reopens it
- **THEN** the first query MUST complete without error

#### Scenario: New file is unusable

- **GIVEN** a running HTTP server
- **WHEN** `slack.db` is replaced by a file that cannot be
  opened
- **THEN** tools MUST keep answering from the old database
  and a warning MUST be logged

### Requirement: Health Endpoint

**ID: mcp-http-FR-011**

`GET /healthz` MUST NOT require a token. It MUST answer
200 with `status` and the binary's `version` when the
database can be read, and 503 otherwise. It MUST NOT
reveal clients, profiles, paths or archive content.

#### Scenario: Version after an update

- **GIVEN** the server was restarted on a new binary
- **WHEN** `GET /healthz` is requested
- **THEN** the response MUST be 200 and carry the new
  binary's version
