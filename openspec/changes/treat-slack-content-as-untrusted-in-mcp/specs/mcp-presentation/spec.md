<!--
  Requirement-numbering allocation
  (convention pack MP-014):
  Allocated to this change
  (capability `mcp-presentation`):
  no new FR numbers -- this change
  modifies existing requirements only.
  New requirements for the untrusted-
  content hardening live in
  `mcp-untrusted-content` (FR-001
  through FR-006). Reserved for future
  changes of this capability: FR-006
  and above (mcp-presentation FR-001
  through FR-005 remain allocated to
  pkg-mcpserver-get-out-serve-read-only-mc).
  Sibling capabilities:
  `mcp-untrusted-content` requirements
  live in specs/mcp-untrusted-content/
  spec.md; `mcp-tools` requirements live
  in specs/mcp-tools/spec.md.
  Requirement-id map: no new ids in
  this delta; modifications reference
  FR-002, FR-004, and FR-005.
-->

## ADDED Requirements

None.

## MODIFIED Requirements

### Requirement: Redaction Marking

**ID: mcp-presentation-FR-002**

Every message returned by a content tool
MUST mark redaction state clearly. A
redacted message MUST include
`redacted: true`, the
`redaction_categories` that triggered the
redaction, and the post-redaction
placeholder text from the store. An
unredacted message MUST include
`redacted: false` and MUST NOT carry
categories. The response MUST never
un-redact: the original pre-redaction
text MUST NOT appear, and the response
MUST NOT include the raw pre-redaction
payload or any pre-redaction field --
response messages carry only the defined
post-redaction shape (identity, author,
text, redaction state, permalink), never
the raw record blob or the original
pre-redaction text. Message text,
including redaction placeholders, MUST
be sanitized and delimited per
`mcp-untrusted-content` FR-001 through
FR-004 before it is marked, so
redaction markers themselves cannot be
forged by message content. Author
`display_name`/`real_name` and
conversation `name`/`title` fields
rendered in MCP output MUST receive the
same sanitization per FR-002/FR-003 and
compose with existing identity fields
(display name resolution and
permalinks); they are treated as
untrusted presentation data.

Previously: the requirement as stated
above without the final sentence. The
change adds the invariant that text
sanitization and delimiter wrapping
apply uniformly, including to
redaction-placeholder text, per
`mcp-untrusted-content` FR-001
through FR-004, and that author and
conversation name fields receive the
same sanitization.

#### Scenario: Sanitization applies to
redaction placeholders

- **GIVEN** a redacted message whose
  placeholder contains a bidi override
- **WHEN** any content tool returns
  that message
- **THEN** the placeholder MUST be
  sanitized per
  `mcp-untrusted-content` FR-003 and
  MUST still be wrapped in delimiters

### Requirement: Pagination and Result
Caps

**ID: mcp-presentation-FR-004**

Every paged tool (`search_messages`,
`get_context`, and paginated `get_thread`
replies) MUST respect the store's paging
contract: a zero or negative limit MUST
resolve to 50, a limit above 200 MUST be
clamped to 200, a negative offset MUST
resolve to 0, and an offset above 10,000
MUST return zero rows without error. Each
response MUST include pagination metadata
(`has_more` and `next_offset` or
equivalent) so the agent can page without
guessing. A single tool response MUST be
capped at 256 KiB (262,144 bytes) of
serialized JSON: the response MUST be
assembled from whole messages (a message
is never split), and when the cap would
be exceeded the response MUST be
truncated to the last whole message that
fits, carry `has_more: true`, and carry
a `next_offset` that advances only past
the messages actually returned. A page
MUST always contain at least one whole
message so paging always advances: when
the first message of a page alone exceeds
the cap, the response MUST contain that
single message (the cap is exceeded rather
than returning an empty page), with
`has_more` and a `next_offset` that
advances past it. Per-message truncation
per `mcp-untrusted-content` FR-004 MUST
run before the per-response cap is
measured, and delimiter overhead per
FR-001 MUST count toward the cap
(`mcp-untrusted-content` FR-005).

Previously: the requirement as stated
above without the final sentence. The
change adds the ordering invariant that
per-message size limiting and delimiter
overhead are inputs to the per-response
cap measurement.

#### Scenario: Per-message limit applied
before per-response cap

- **GIVEN** a message with 20,000
  characters and a 50-message page
- **WHEN** the response is assembled
- **THEN** the message MUST first be
  truncated to the per-message cap per
  `mcp-untrusted-content` FR-004, then
  the page MUST be measured against the
  256 KiB cap with delimiters included

### Requirement: Response Shape

**ID: mcp-presentation-FR-005**

Tool responses MUST be structured JSON
with a stable shape: a top-level result
array (or parent+replies for threads),
pagination metadata where applicable, and
per-message fields for identity, author
(id + display name), text, redaction
state, and permalink. The shape MUST be
documented and MUST be the same shape
the tool contract tests assert against.
Additional fields MUST NOT break existing
consumers: new fields MUST be additive.
Message text fields MUST contain the
sanitized, delimited form per
`mcp-untrusted-content` FR-001 through
FR-004, and tool descriptions MUST note
that message text is untrusted.

Previously: the requirement as stated
above without the final sentence. The
change adds that the `text` field's
content is the sanitized-and-delimited
form, consistent with the new
capability's hardening.

#### Scenario: Response text is delimited

- **GIVEN** a successful
  `search_messages` call
- **WHEN** the response is inspected
- **THEN** each message's `text` MUST
  be sanitized and wrapped in
  untrusted-data delimiters per
  `mcp-untrusted-content` FR-001
  through FR-003

## REMOVED Requirements

None.
