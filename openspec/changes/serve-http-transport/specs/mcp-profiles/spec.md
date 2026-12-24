<!--
  Requirement-numbering allocation (convention pack MP-014):
  This change adds no `mcp-profiles` requirement. FR-005
  and above stay reserved for future changes.
  Modified: FR-003 Profile Immutability; FR-004 Audit Log.
  Archive order: these deltas target the mcp-profiles spec
  that per-agent-conversation-allowlists-in-the creates.
  That change MUST archive first.
-->

## MODIFIED Requirements

### Requirement: Profile Immutability

**ID: mcp-profiles-FR-003**

The profile selected at startup (or the
`--allowlist` explicit allowlist when it
wins) MUST be immutable for the life of the
server process. In HTTP mode the same rule
applies per client: the profile named by its
client-file entry MUST be immutable for the life
of the process. No tool argument,
`conversation`, `from`, `thread_ts`, or
other field, and no MCP notification, MUST
change which `View` queries run through.
The `Server` MUST hold the profile name as a
plain string captured at construction, not as
a mutable reference or callback, and every
tool invocation MUST read that same string
for its audit log line. Tool input
validation MUST run before any query, and a
`conversation` filter outside the allowlist
MUST be handled by the `View` predicate
returning zero rows, not by an error that
distinguishes "not allowed" from "not
found".

#### Scenario: Tool argument cannot widen allowlist

- **GIVEN** a server started as
  ` --profile researcher` whose allowlist is
  `[C06A]`
- **WHEN** any tool is called with
  `conversation: "C06B"` (disallowed)
- **THEN** the call MUST return zero results
  or not-found, indistinguishable from a
  missing conversation, and MUST NOT widen
  the allowlist

#### Scenario: Profile stable across calls

- **GIVEN** a server started with
  ` --profile herdr`
- **WHEN** two successive tool calls are
  made
- **THEN** both MUST run through the same
  `View` allowlist and MUST log the same
  `profile` value

**Previously**: a process had one profile, so
immutability was stated for the process alone.

### Requirement: Audit Log

**ID: mcp-profiles-FR-004**

Every tool invocation MUST emit exactly one
structured log line on stderr (never stdout,
which is the MCP wire). The line MUST be a
single JSON object terminated by a newline,
carrying the fields `ts` (RFC 3339 UTC),
`profile` (the startup-selected profile name,
or `"--allowlist"` when ` --allowlist` won
per FR-002), `client` (the authenticated client's
name in HTTP mode, null in stdio mode), `tool`
(the MCP tool name),
`request_id` (stable per invocation, safe to
correlate with the MCP request), and
`duration_ms` (handler wall time, integer
milliseconds). On error the line MUST carry
`error` as a sanitized error classification:
the failing operation and error category (for
example `validation: conversation` or
`store: busy`), bounded to 256 bytes, that
MUST NOT echo user-supplied values — no query
text, filter values, conversation IDs,
timestamps, or other tool arguments — even
though the tool error returned to the caller
may name the offending field per
mcp-tools-FR-006; on success `error` MUST be
null. No field MUST carry
message bodies, query text, filter values,
user display names, redaction placeholders,
or any pre-redaction payload. The logger MUST
be behind an `io.Writer` interface so tests
can sink to a buffer without stderr. Audit
writes are best-effort and non-blocking by
mechanism: handlers enqueue the line on a
bounded buffer (a channel holding at most
256 pending lines) drained by a single
background writer goroutine that owns the
marshal and the Write; when the buffer is
full the line is dropped immediately (a
dropped-line count may be surfaced at
shutdown) and the handler never blocks. A
failed Write (closed stderr, full pipe), a
failed `json.Marshal`, or a panic in the
sink is contained by the writer goroutine
and MUST NOT propagate to the tool caller.
Shutdown flushes the buffer with the
mcp-server-FR-005 drain deadline as its
bound and abandons any line not written
when the deadline expires — audit output
MUST NOT delay the drain.

#### Scenario: Audit line on success

- **GIVEN** a server started with
  ` --profile herdr`
- **WHEN** `list_conversations` succeeds
- **THEN** one JSON line MUST be written to
  stderr with `profile: "herdr"`,
  `tool: "list_conversations"`,
  `error: null`, and no message body field

#### Scenario: Audit line omits bodies on search

- **GIVEN** any server
- **WHEN** `search_messages` is called with
  any `query`
- **THEN** the audit line MUST NOT contain
  `query`, message text, or conversation
  content in any field

#### Scenario: --allowlist provenance logged

- **GIVEN** a server started with
  ` --allowlist C06A,C06B`
- **WHEN** any tool is called
- **THEN** the audit line MUST carry
  `profile: "--allowlist"`

#### Scenario: Blocked audit sink does not block the handler

- **GIVEN** a server whose audit sink blocks
  forever (a full pipe)
- **WHEN** a tool is called and the buffer
  fills
- **THEN** the handler MUST return normally
  (lines are dropped, not awaited) and
  shutdown MUST still complete within the
  mcp-server-FR-005 drain bound

#### Scenario: HTTP audit line names the client

- **GIVEN** an HTTP server with client `workstation` on
  profile `agents`
- **WHEN** that client calls a tool
- **THEN** the audit line MUST carry
  `client: "workstation"` and `profile: "agents"`, and
  MUST NOT carry the token or its hash

**Previously**: the line had no `client` field.
