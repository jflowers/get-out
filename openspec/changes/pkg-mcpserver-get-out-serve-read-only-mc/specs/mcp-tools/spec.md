<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `mcp-tools`):
  FR-001 through FR-006.
  Reserved for future changes of this capability: FR-007
  and above.
  Sibling capabilities: `mcp-server` requirements live in
  specs/mcp-server/spec.md; `mcp-presentation`
  requirements live in specs/mcp-presentation/spec.md.
  Requirement-id map: FR-001 List Conversations; FR-002
  Search Messages; FR-003 Get Thread; FR-004 Get Context;
  FR-005 Get User; FR-006 Tool Error Handling.
-->

## ADDED Requirements

### Requirement: List Conversations

**ID: mcp-tools-FR-001**

The `list_conversations` tool MUST return the
conversations the server's `View` is authorized
to read, with id, name, type, and members. It
MUST accept no required parameters and MUST
return zero conversations for an empty allowlist
without error. Results MUST be ordered
deterministically (name then id, ascending, per
the store contract).

#### Scenario: Lists allowlisted conversations

- **GIVEN** a view with allowlist `[A, B]` and
  conversations A, B, C
- **WHEN** `list_conversations` is called
- **THEN** it MUST return A and B and MUST NOT
  return C

#### Scenario: Empty allowlist lists nothing

- **GIVEN** a view with an empty allowlist
- **WHEN** `list_conversations` is called
- **THEN** it MUST return zero conversations

### Requirement: Search Messages

**ID: mcp-tools-FR-002**

The `search_messages` tool MUST provide full-text
search over message text with optional filters:
`conversation` (one conversation ID),
`from` (one author user ID), `since` (inclusive
lower bound), `until` (exclusive upper bound),
`limit` (page size), and `offset` (page
position). `query` MUST be required; an empty or
whitespace-only query MUST be a validation error,
and a query longer than 1024 bytes (UTF-8, after
whitespace trimming) MUST be a validation error
naming the limit — no FTS matching runs for an
oversized query. `conversation` and `from` MUST
be validated against `^[A-Z0-9]+$` and time
bounds against the store's canonical timestamp
shape `^[0-9]+\.[0-9]+$` (the pattern `pkg/store`
enforces before any SQL runs — the single source
of truth) before any query runs. FTS MATCH
quoting is owned by the store's `Search` (design
decision 4): the tool passes the validated query
through and never builds MATCH syntax itself.
Results MUST be
restricted to the allowlist, MUST carry
conversation ID, `ts`, `thread_ts`, author, text,
and redaction state, and MUST support paging per
the store contract (default 50, max 200, max
offset 10,000).

#### Scenario: Query with conversation filter

- **GIVEN** messages matching "deploy" in
  conversations A and B
- **WHEN** `search_messages` is called with
  query "deploy" and conversation A
- **THEN** only matching messages from A MUST be
  returned

#### Scenario: Author and time filters compose

- **GIVEN** messages matching "deploy" by authors
  U06U1 and U06U2 on different days
- **WHEN** `search_messages` is called with query
  "deploy", from U06U1, and since the later day
- **THEN** only U06U1's matching messages at or
  after since MUST be returned

#### Scenario: Until is exclusive

- **GIVEN** a matching message whose `ts` equals
  the requested until bound
- **WHEN** `search_messages` is called with that
  until
- **THEN** that message MUST NOT be returned and
  a message one microsecond earlier MUST be

#### Scenario: Empty query rejected

- **GIVEN** any stored messages
- **WHEN** `search_messages` is called with an
  empty query
- **THEN** it MUST fail with a validation error

#### Scenario: Oversized query rejected

- **GIVEN** a view
- **WHEN** `search_messages` is called with a
  query larger than 1024 bytes
- **THEN** it MUST fail with a validation error
  naming the limit and MUST NOT execute a search

#### Scenario: Malformed filter rejected

- **GIVEN** a view
- **WHEN** `search_messages` is called with
  from `x' OR '1'='1`
- **THEN** it MUST fail with a validation error
  naming the invalid ID and MUST NOT execute SQL

### Requirement: Get Thread

**ID: mcp-tools-FR-003**

The `get_thread` tool MUST return the thread
whose parent message is at `thread_ts` in
`conversation`: the parent plus the thread's
non-deleted replies whose `thread_ts` equals it,
ordered by `ts` ascending, regardless of which
UTC day the replies were posted on. Both
`conversation` and `thread_ts` MUST be required.
A tombstoned parent MUST render the thread not
found (nil parent, no error for the lookup
itself; the tool reports not found). Replies
MUST paginate under the shared paging rule
(mcp-presentation FR-004): an optional `limit`
(zero or negative resolves to 50; above 200
clamps to 200) and `offset` (negative resolves to
0; above 10,000 returns an empty replies page)
page the replies, with `has_more` and
`next_offset` on the replies. The parent is
always returned whole and is not counted against
the page. A conversation outside the allowlist
MUST behave exactly as if it did not exist: not
found, indistinguishable from a missing
conversation.

#### Scenario: Thread with replies

- **GIVEN** a thread in conversation A with two
  replies on different UTC days
- **WHEN** `get_thread` is called with that
  conversation and `thread_ts`
- **THEN** it MUST return the parent and both
  replies in `ts` ascending order

#### Scenario: Large thread pages replies

- **GIVEN** a thread in conversation A with 120
  replies
- **WHEN** `get_thread` is called with limit 50
  and offset 0
- **THEN** it MUST return the parent and the
  first 50 replies in `ts` ascending order
- **AND** the replies MUST carry has_more true
  and next_offset 50

#### Scenario: Non-allowlisted thread is not found

- **GIVEN** a view with allowlist `[A]` and a
  thread in conversation B
- **WHEN** `get_thread` is called for that B
  thread
- **THEN** it MUST return not found

### Requirement: Get Context

**ID: mcp-tools-FR-004**

The `get_context` tool MUST return a window of
top-level messages for a conversation around a
UTC day or a timestamp. It MUST accept
`conversation` (required) plus either `date`
(`YYYY-MM-DD` in UTC) or `around_ts` (canonical
`ts` text), with an optional `window` (message
count) and an optional `offset`. `window` is
this tool's page size and follows the shared
paging rule (zero or negative resolves to 50;
above 200 clamps to 200); `offset` (negative
resolves to 0; above 10,000 returns zero items)
advances through the mode's `ts`-ordered result
set — in day mode the day's top-level messages
ordered by `ts` ascending; in around mode the
centered window establishes the starting position
and `offset` advances forward in `ts` order from
there. Each item MUST carry its reply count
(non-deleted replies across all UTC days).
Deleted top-level messages MUST NOT appear. Each
response MUST carry `has_more` and `next_offset`
per the shared paging rule (mcp-presentation
FR-004). A conversation outside the allowlist
MUST return zero items.

#### Scenario: Day-context lists day's messages

- **GIVEN** top-level messages in conversation A
  on 2026-12-01 and 2026-12-02
- **WHEN** `get_context` is called with
  conversation A and date 2026-12-01
- **THEN** it MUST return only the 2026-12-01
  messages in `ts` ascending order

#### Scenario: Around-ts centers the window

- **GIVEN** top-level messages in conversation A
  spanning several hours
- **WHEN** `get_context` is called with
  conversation A, around_ts mid-span, and
  window 10
- **THEN** it MUST return messages centered on
  that timestamp within the requested window

#### Scenario: Context pages by window and offset

- **GIVEN** 120 top-level messages in
  conversation A on 2026-12-01
- **WHEN** `get_context` is called with date
  2026-12-01, window 50, and offset 50
- **THEN** it MUST return messages 51 through 100
  of that day in `ts` ascending order
- **AND** the response MUST carry has_more true
  and next_offset 100

#### Scenario: Reply counts are included

- **GIVEN** a top-level message with two
  non-deleted replies and one tombstoned reply
- **WHEN** `get_context` returns that message
- **THEN** its reply count MUST be 2

### Requirement: Get User

**ID: mcp-tools-FR-005**

The `get_user` tool MUST return workspace-level
metadata for a user id: display name, real name,
deleted, and is_bot. The `id` parameter MUST be
required and MUST be validated against
`^[A-Z0-9]+$`. The tool MUST NOT be allowlist-
gated -- a user MUST resolve through any view,
including an empty-allowlist view, because users
are workspace-level metadata (per the store
contract, design decision 10). An unknown user
MUST return not found, not an error.

#### Scenario: User resolves through empty view

- **GIVEN** a view with an empty allowlist
- **WHEN** `get_user` is called with a known
  user id
- **THEN** it MUST return that user's metadata

#### Scenario: Unknown user is not found

- **GIVEN** any view
- **WHEN** `get_user` is called with an unknown
  id `U99NOPE1`
- **THEN** it MUST return not found

#### Scenario: Malformed user id rejected

- **GIVEN** any view
- **WHEN** `get_user` is called with id
  `../etc/passwd`
- **THEN** it MUST fail with a validation error
  naming the invalid id

### Requirement: Tool Error Handling

**ID: mcp-tools-FR-006**

Every tool MUST validate its inputs before any
query runs and MUST return a structured error for
invalid inputs (missing required field, malformed
ID, malformed `ts` or date, limit/window out of
range). A malformed `ts` is one that does not
match the store's canonical timestamp shape
`^[0-9]+\.[0-9]+$` (the pattern `pkg/store`
enforces — the single source of truth); a
malformed `date` is one that does not match
`^\d{4}-\d{2}-\d{2}$` interpreted as a UTC
calendar date. A query that would return zero
rows (empty result, not found) MUST NOT be an
error. Store-layer errors (closed database, I/O)
MUST be surfaced as tool errors with a message
naming the operation, not a panic.

#### Scenario: Missing required field

- **GIVEN** a running server
- **WHEN** `get_thread` is called without
  `thread_ts`
- **THEN** it MUST return a validation error

#### Scenario: Malformed timestamp rejected

- **GIVEN** a view
- **WHEN** `get_thread` is called with thread_ts
  `not-a-timestamp`
- **THEN** it MUST fail with a validation error
  and MUST NOT execute SQL

#### Scenario: Store error surfaced

- **GIVEN** a server whose database handle was
  closed
- **WHEN** any tool is called
- **THEN** it MUST return a tool error naming the
  operation, not a panic

## MODIFIED Requirements

None.

## REMOVED Requirements

None.
