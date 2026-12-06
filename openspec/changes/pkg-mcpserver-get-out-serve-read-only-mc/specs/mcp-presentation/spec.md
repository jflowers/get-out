<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `mcp-presentation`):
  FR-001 through FR-005.
  Reserved for future changes of this capability: FR-006
  and above.
  Sibling capabilities: `mcp-server` requirements live in
  specs/mcp-server/spec.md; `mcp-tools` requirements live
  in specs/mcp-tools/spec.md.
  Requirement-id map: FR-001 User ID Resolution; FR-002
  Redaction Marking; FR-003 Permalinks; FR-004 Pagination
  and Result Caps; FR-005 Response Shape.
-->

## ADDED Requirements

### Requirement: User ID Resolution

**ID: mcp-presentation-FR-001**

Every message returned by a content tool
(`search_messages`, `get_thread`, `get_context`)
MUST have its author `user_id` resolved to a
display name. The tool MUST call `View.GetUser`
for each distinct author in the result set
(batched, not per-message serially where
possible) and MUST include both the raw user ID
and the resolved display name in the response. An
unknown user MUST render as the raw ID with no
error. Resolution MUST NOT fail the tool -- a
`GetUser` error for one author MUST NOT prevent
other messages from being returned.

#### Scenario: Author resolved to display name

- **GIVEN** a message authored by `U06AAA1`
  whose display name is "Ada"
- **WHEN** `search_messages` returns that message
- **THEN** the response MUST include user_id
  `U06AAA1` and display_name "Ada"

#### Scenario: Unknown author renders as ID

- **GIVEN** a message authored by `U99NOPE1`
  with no user row
- **WHEN** `get_thread` returns that message
- **THEN** the response MUST include user_id
  `U99NOPE1` and MUST indicate the name was not
  resolved

### Requirement: Redaction Marking

**ID: mcp-presentation-FR-002**

Every message returned by a content tool MUST
mark redaction state clearly. A redacted message
MUST include `redacted: true`, the
`redaction_categories` that triggered the
redaction, and the post-redaction placeholder text
from the store. An unredacted message MUST
include `redacted: false` and MUST NOT carry
categories. The response MUST never un-redact:
the original pre-redaction text MUST NOT appear,
and the response MUST NOT include the raw
pre-redaction payload or any pre-redaction
field — response messages carry only the defined
post-redaction shape (identity, author, text,
redaction state, permalink), never the raw record
blob or the original pre-redaction text.

#### Scenario: Redacted message marked

- **GIVEN** a message whose text was redacted
  with categories `["confidential"]`
- **WHEN** any content tool returns that message
- **THEN** the response MUST include
  `redacted: true`, categories
  `["confidential"]`, and the placeholder text

#### Scenario: Unredacted message not marked

- **GIVEN** a message that was not redacted
- **WHEN** any content tool returns that message
- **THEN** the response MUST include
  `redacted: false` and no categories

#### Scenario: Raw blob absent from responses

- **GIVEN** a redacted message whose raw record
  still exists in the store
- **WHEN** any content tool returns that message
- **THEN** the response MUST contain no raw blob
  and no pre-redaction text field

### Requirement: Permalinks

**ID: mcp-presentation-FR-003**

Every message returned by a content tool MUST
include a Slack permalink built from the
workspace URL, conversation ID, and `ts`. The
permalink MUST follow Slack's
`https://<workspace>.slack.com/archives/<conv>/p<ts>`
form where `ts` is the canonical timestamp
without the dot. The workspace URL MUST come from
`Settings.SlackWorkspaceURL` and MUST be
validated at startup with the same rules
`pkg/config`'s `ValidateSlackURL` enforces
(https scheme, `slack.com` or `*.slack.com`
host); a non-empty value that fails validation
MUST fail startup. The permalink MUST be built
from the parsed URL's scheme and host only —
never by concatenating raw settings text — so
path, query, or fragment components in the
setting cannot inject into the permalink. A
missing or empty workspace URL MUST cause the
permalink to be omitted rather than malformed.

#### Scenario: Permalink present

- **GIVEN** a message with conversation `C06ABC1`
  and ts `1775472000.000200`
- **WHEN** any content tool returns that message
- **THEN** the response MUST include a permalink
  containing `C06ABC1` and `1775472000000200`

#### Scenario: Empty workspace URL omits permalink

- **GIVEN** settings with an empty
  `SlackWorkspaceURL`
- **WHEN** any content tool returns a message
- **THEN** the response MUST omit the permalink
  without error

#### Scenario: Malformed workspace URL fails startup

- **GIVEN** settings with SlackWorkspaceURL
  `http://evil.example.com`
- **WHEN** `get-out serve` starts
- **THEN** startup MUST fail with an error naming
  the setting and the validation rule

### Requirement: Pagination and Result Caps

**ID: mcp-presentation-FR-004**

Every paged tool (`search_messages`,
`get_context`, and paginated `get_thread` replies)
MUST respect the store's paging contract: a zero
or negative limit MUST resolve to 50, a limit
above 200 MUST be clamped to 200, a negative
offset MUST resolve to 0, and an offset above
10,000 MUST return zero rows without error. Each
response MUST include pagination metadata
(`has_more` and `next_offset` or equivalent) so
the agent can page without guessing. A single
tool response MUST be capped at 256 KiB
(262,144 bytes) of serialized JSON: the response
MUST be assembled from whole messages (a message
is never split), and when the cap would be
exceeded the response MUST be truncated to the
last whole message that fits, carry
`has_more: true`, and carry a `next_offset` that
advances only past the messages actually
returned. A page MUST always contain at least one
whole message so paging always advances: when the
first message of a page alone exceeds the cap,
the response MUST contain that single message
(the cap is exceeded rather than returning an
empty page), with `has_more` and a `next_offset`
that advances past it.

#### Scenario: Limit clamped to maximum

- **GIVEN** 300 messages matching a query
- **WHEN** `search_messages` is called with
  limit 10000
- **THEN** at most 200 results MUST be returned
- **AND** `has_more` MUST be true

#### Scenario: Offset beyond maximum returns empty

- **GIVEN** messages matching a query
- **WHEN** `search_messages` is called with
  offset 10001
- **THEN** zero results MUST be returned
- **AND** no error MUST be returned

#### Scenario: Response carries paging metadata

- **GIVEN** 120 messages matching a query
- **WHEN** `search_messages` is called with
  limit 50 and offset 0
- **THEN** the response MUST include
  `has_more: true` and a `next_offset` of 50

#### Scenario: Oversized response truncated at the cap

- **GIVEN** messages whose serialized JSON for a
  50-result page exceeds 256 KiB
- **WHEN** `search_messages` is called with
  limit 50
- **THEN** the response MUST contain only the
  whole messages that fit within 256 KiB
- **AND** MUST carry has_more true and a
  next_offset that skips exactly the returned
  messages

#### Scenario: Single oversized message still advances

- **GIVEN** a result page whose first message
  alone exceeds 256 KiB
- **WHEN** the page is assembled
- **THEN** the response MUST contain exactly that
  one whole message
- **AND** MUST carry a next_offset that advances
  past it

### Requirement: Response Shape

**ID: mcp-presentation-FR-005**

Tool responses MUST be structured JSON with a
stable shape: a top-level result array (or
parent+replies for threads), pagination metadata
where applicable, and per-message fields for
identity, author (id + display name), text,
redaction state, and permalink. The shape MUST be
documented and MUST be the same shape the tool
contract tests assert against. Additional fields
MUST NOT break existing consumers: new fields
MUST be additive.

#### Scenario: Search response shape

- **GIVEN** a successful `search_messages` call
- **WHEN** the response is inspected
- **THEN** it MUST contain a messages array where
  each element has conversation_id, ts,
  thread_ts, author (id + display_name), text,
  redacted, redaction_categories, and permalink
- **AND** top-level pagination metadata

#### Scenario: Thread response shape

- **GIVEN** a successful `get_thread` call
- **WHEN** the response is inspected
- **THEN** it MUST contain a parent message and
  a replies array, each element shaped as above

## MODIFIED Requirements

None.

## REMOVED Requirements

None.
