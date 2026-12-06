<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `store-queries`):
  FR-011.
  Reserved for future changes of this capability: FR-012
  and above.
  Sibling capabilities: this change extends the
  capability established by
  openspec/changes/sqlite-fts5-schema-and-queries
  (FR-001 through FR-010, already implemented in
  pkg/store).
  Requirement-id map: FR-011 Around-TS Context
  Window.
-->

## ADDED Requirements

### Requirement: Around-TS Context Window

**ID: store-queries-FR-011**

The view MUST provide an around-ts context
query: given a conversation ID, a canonical
timestamp (`^[0-9]+\.[0-9]+$`, the same shape
`pkg/store` enforces), a window size, and an
offset, it MUST return the conversation's
non-deleted top-level messages centered on the
timestamp, ordered by `ts` ascending. Centering
is deterministic: order the conversation's
non-deleted top-level messages by `ts` ascending;
let B be the messages with `ts` strictly below
the requested timestamp and A the messages
at-or-after it; the window of size N takes at
most floor(N/2) messages from the end of B and
fills the remainder from the start of A — when
B is shorter than floor(N/2) the window fills
forward with more of A, and when A is exhausted
the window extends backward into earlier B
messages. The query MUST follow the store's
shared paging rule (window zero or negative
resolves to 50, above 200 clamps to 200; offset
negative resolves to 0, above 10,000 returns
zero rows without error). The offset MUST
advance forward in `ts` order from the centered
window's starting position. Each returned
message MUST carry its non-deleted reply count
across all UTC days. The query MUST be
allowlist-gated: a conversation outside the
view's allowlist MUST return zero rows without
error. The query MUST uphold the store's
injection-safety invariant (store-access
FR-004): the conversation ID is validated
against `^[A-Z0-9]+$` and the timestamp against
the canonical shape before any SQL runs, and
SQL is built only from validated constants with
bound parameters — never string interpolation of
caller input. Results MUST be deterministic for
identical inputs.

#### Scenario: Around-ts returns centered window

- **GIVEN** top-level messages in conversation A
  at ts 1000, 2000, 3000, 4000, 5000 with
  allowlist `[A]`
- **WHEN** the query runs with ts 3000 and
  window 3
- **THEN** it MUST return the messages at 2000,
  3000, and 4000 in ts ascending order

#### Scenario: Timestamp between messages

- **GIVEN** top-level messages in conversation A
  at ts 2000 and 3000
- **WHEN** the query runs with ts 2500 and
  window 2
- **THEN** it MUST return the messages at 2000
  and 3000

#### Scenario: Edge of data fills forward

- **GIVEN** the requested ts is at or before the
  conversation's earliest message
- **WHEN** the query runs with window 3
- **THEN** it MUST return the first three
  messages in ts ascending order

#### Scenario: Around-ts offset advances forward

- **GIVEN** top-level messages in conversation A
  spanning a day
- **WHEN** the query runs with a mid-span ts,
  window 50, and offset 50
- **THEN** it MUST return the 50 messages
  following the initial centered window, in ts
  ascending order

#### Scenario: Non-allowlisted conversation returns zero rows

- **GIVEN** a view with allowlist `[A]` and
  messages in conversation B
- **WHEN** the query runs for conversation B
- **THEN** it MUST return zero rows without
  error

#### Scenario: Deleted top-level messages excluded

- **GIVEN** a tombstoned top-level message
  within the requested window
- **WHEN** the query runs
- **THEN** the tombstoned message MUST NOT
  appear in the result

#### Scenario: Injection payload rejected

- **GIVEN** a view
- **WHEN** the query runs with conversation
  `x' OR '1'='1`
- **THEN** it MUST fail validation before any
  SQL executes

## MODIFIED Requirements

None.

## REMOVED Requirements

None.
