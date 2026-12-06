<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `mcp-profiles`):
  FR-001 through FR-004.
  Reserved for future changes of this capability: FR-005
  and above.
  Sibling capabilities: `mcp-server` requirements live in
  specs/mcp-server/spec.md; `mcp-tools` requirements live
  in specs/mcp-tools/spec.md; `store-queries`
  requirements live in the landed
  sqlite-fts5-schema-and-queries change.
  Requirement-id map: FR-001 Profile Map File Format;
  FR-002 Profile Selection via --profile; FR-003
  Profile Immutability; FR-004 Audit Log.
-->

## ADDED Requirements

### Requirement: Profile Map File Format

**ID: mcp-profiles-FR-001**

The access-config file named by
`ServerConfig.MCPAccessConfig` MUST accept two
shapes and MUST reject any mix of them. The
legacy shape is `{"conversations":
["C06...", ...]}` with per-entry
`^[A-Z0-9]+$`, empty array valid fail-closed
(landed #30). The new shape is
`{"profiles": {"<name>": {"conversations":
[...]}, ...}}` where each profile name MUST
match `^[A-Za-z0-9_-]+$` (1 to 64 ASCII
characters — the charset is single-byte
ASCII, so byte and character limits
coincide; the reserved name `__legacy__` is
excluded — see design decision 1 — and
MUST fail naming the reservation, not the
charset) and each conversation ID in each
profile's `conversations` array MUST match
`^[A-Z0-9]+$`. An empty array MUST be valid
and MUST mean fail-closed for that profile;
an empty `profiles` object MUST be valid and
MUST mean no profile is configured. Every
profile object MUST carry exactly one allowed
key `conversations`. A file that carries both
`conversations` and `profiles` at the top
level, an unknown top-level key, a `profiles`
value that is not an object, a profile value
carrying a key other than `conversations`, or
a malformed profile name or conversation ID
MUST fail startup with an error naming the
path, the profile key, and the entry index
where applicable. The file is bounded
untrusted input: a file larger than 1 MiB,
more than 256 profiles, more than 4,096
conversation IDs in one profile, or more
than 65,536 IDs across all profiles MUST
fail startup naming the path and the
exceeded limit, and a duplicate conversation
ID within one profile MUST fail startup
naming the profile and the duplicated ID.
After path resolution the loader MUST
require the file to be owner-only — no
group or other read, write, or execute
permission bits (mode 0600 or stricter, the
constitution's approved persistence pattern
for authorization-bearing plain text) — and
MUST fail startup naming the path and the
current mode otherwise. A configured-but-missing,
unreadable, or not-valid-UTF-8 file MUST fail
startup naming the path.

#### Scenario: New profile map parses

- **GIVEN** a file
  `{"profiles": {"herdr": {"conversations":
  ["C06A", "C06B"]}}}`
- **WHEN** the server loads it
- **THEN** it MUST accept the file and MUST
  expose profiles `herdr` with allowlist
  `[C06A, C06B]`

#### Scenario: Malformed profile name rejected

- **GIVEN** a file with a profile key `".."`
  or `"a/b"` or `""`
- **WHEN** the server loads it
- **THEN** startup MUST fail with an error
  naming the bad key and stating the allowed
  charset `^[A-Za-z0-9_-]+$`

#### Scenario: Both shapes rejected

- **GIVEN** a file
  `{"conversations": ["C06A"], "profiles":
  {"herdr": {"conversations": ["C06A"]}}}`
- **WHEN** the server loads it
- **THEN** startup MUST fail naming the path
  and that both shapes are present

#### Scenario: Legacy flat file still parses

- **GIVEN** a file
  `{"conversations": ["C06A"]}`
- **WHEN** the server loads it
- **THEN** it MUST accept it as a one-profile
  database and MUST emit a deprecation
  warning on stderr advising migration to
  `profiles`

#### Scenario: Empty profiles object is valid
fail-closed

- **GIVEN** a file `{"profiles": {}}`
- **WHEN** the server loads it
- **THEN** it MUST accept the file as valid
  with no profile configured, and a server
  started with no ` --profile` and no
  ` --allowlist` MUST resolve an empty
  fail-closed allowlist per FR-002 step 5 —
  this scenario tests the loader contract in
  isolation from FR-002's integrated
  no-profile scenario

#### Scenario: Group-readable profile map
rejected

- **GIVEN** a profile map file with mode
  0644
- **WHEN** the server loads it
- **THEN** startup MUST fail naming the path
  and the mode 0644

#### Scenario: Oversized or duplicated
profile map rejected

- **GIVEN** a profile map exceeding the ID
  caps or carrying a duplicate conversation
  ID in one profile
- **WHEN** the server loads it
- **THEN** startup MUST fail naming the path
  and the exceeded limit, or the profile and
  the duplicated ID

### Requirement: Profile Selection via --profile

**ID: mcp-profiles-FR-002**

`get-out serve` MUST accept a `--profile`
flag whose value is a profile name. The
server MUST resolve the effective allowlist
by the following precedence, evaluated once
at startup in the order stated, and MUST
fail startup on any invalid input at its
step before proceeding to the next:

1. ` --allowlist` flag non-empty — its
   comma-separated IDs, validated against
   `^[A-Z0-9]+$` per #30, are the allowlist;
   the access-config file is not read.

2. ` --profile <name>` with a new-shape file
   — the named profile's `conversations`
   array is the allowlist; an unknown name
   MUST fail naming the name and the
   available profile names sorted
   lexicographically.

3. No ` --profile` or ` --allowlist` and a
   legacy flat file — the flat
   `conversations` array is the allowlist
   (backward compat).

4. Neither flag nor file — empty fail-closed
   allowlist (valid, every content tool
   returns zero rows).

5. No ` --profile` and a new-shape file —
   empty fail-closed allowlist with a
   warning naming the file and that no
   profile was selected; the server MUST NOT
   pick a profile automatically or merge
   profiles.

When both ` --allowlist` and ` --profile`
are set, ` --allowlist` MUST win per step 1
and the server MUST emit a warning on stderr
that ` --profile` was ignored because
` --allowlist` overrides it. An explicitly
empty `conversations` array for the selected
profile MUST be valid and MUST mean
fail-closed for that server process.

#### Scenario: --profile selects its allowlist

- **GIVEN** a profile map with `herdr:
  [C06A]` and `researcher: [C06B]`
- **WHEN** `get-out serve --profile herdr`
  starts
- **THEN** it MUST construct its `View` with
  `[C06A]` and MUST NOT see `C06B`

#### Scenario: Unknown profile fails naming
alternatives

- **GIVEN** a profile map with profiles
  `herdr` and `researcher`
- **WHEN** `get-out serve --profile unknown`
  starts
- **THEN** it MUST fail with an error naming
  `unknown` and listing `herdr, researcher`

#### Scenario: No profile with new-shape file
is fail-closed

- **GIVEN** a new-shape profile map
- **WHEN** `get-out serve` starts with no
  ` --profile` and no ` --allowlist`
- **THEN** it MUST start with an empty
  allowlist, every content tool MUST return
  zero rows, and a warning MUST be emitted
  on stderr naming the file

#### Scenario: Legacy flat file still works
without --profile

- **GIVEN** a legacy flat file
  `{"conversations": ["C06A"]}`
- **WHEN** `get-out serve` starts with no
  ` --profile` and no ` --allowlist`
- **THEN** it MUST construct its `View` with
  `[C06A]`

### Requirement: Profile Immutability

**ID: mcp-profiles-FR-003**

The profile selected at startup (or the
`--allowlist` explicit allowlist when it
wins) MUST be immutable for the life of the
server process. No tool argument,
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

#### Scenario: Tool argument cannot widen
allowlist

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

### Requirement: Audit Log

**ID: mcp-profiles-FR-004**

Every tool invocation MUST emit exactly one
structured log line on stderr (never stdout,
which is the MCP wire). The line MUST be a
single JSON object terminated by a newline,
carrying the fields `ts` (RFC 3339 UTC),
`profile` (the startup-selected profile name,
or `"--allowlist"` when ` --allowlist` won
per FR-002), `tool` (the MCP tool name),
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

#### Scenario: Audit line omits bodies on
search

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

#### Scenario: Blocked audit sink does not
block the handler

- **GIVEN** a server whose audit sink blocks
  forever (a full pipe)
- **WHEN** a tool is called and the buffer
  fills
- **THEN** the handler MUST return normally
  (lines are dropped, not awaited) and
  shutdown MUST still complete within the
  mcp-server-FR-005 drain bound

## MODIFIED Requirements

None.

## REMOVED Requirements

No removals in this change.
