<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `store-access`): FR-001 through FR-004.
  Reserved for future changes of this capability: FR-005 and above.
  Sibling capabilities: `store-schema` requirements live in specs/store-schema/spec.md;
  `store-queries` requirements live in specs/store-queries/spec.md.
  Requirement-id map: FR-001 Allowlist-Gated Read Surface; FR-002 Fail-Closed Allowlist
  Semantics; FR-003 Conversation ID Validation; FR-004 Validated, Parameterized Query Inputs.
-->

## ADDED Requirements

### Requirement: Allowlist-Gated Read Surface

Every read operation MUST be a method of a read view constructed with an explicit, non-optional allowlist of conversation IDs. The store itself MUST NOT expose any read method that queries message or conversation content, so access control cannot be bypassed by a caller who forgets it: there is no ungated query path to forget. Constructing a view MUST require the allowlist as a parameter.

#### Scenario: Reads require a view

- **GIVEN** an opened store
- **WHEN** a caller wants to search, read a thread, read day context, or list conversations
- **THEN** the operation is available only on a view obtained by constructing one with an allowlist
- **AND** no read method on the store itself returns message or conversation content

#### Scenario: Two views over one store

- **GIVEN** a store holding conversations A and B
- **WHEN** one view is constructed with allowlist `[A]` and another with `[A, B]`
- **THEN** each view's results are scoped to its own allowlist, and the two views do not interfere

### Requirement: Fail-Closed Allowlist Semantics

Views MUST fail closed. A view constructed with an empty allowlist MUST return empty results for every read — not an error — expressing "nothing is authorized". A query that names a conversation outside the allowlist MUST behave exactly as if that conversation did not exist: no rows, no error, and no response that distinguishes an unauthorized conversation from a nonexistent one.

#### Scenario: Empty allowlist yields empty results

- **GIVEN** a store holding messages in conversations A and B
- **WHEN** any read runs on a view constructed with an empty allowlist
- **THEN** the read succeeds and returns zero results

#### Scenario: Search never leaks non-allowlisted conversations

- **GIVEN** a view with allowlist `[A]` and messages matching the term "deploy" in conversations A and B
- **WHEN** the view searches for "deploy"
- **THEN** only messages from conversation A are returned

#### Scenario: Non-allowlisted thread is indistinguishable from missing

- **GIVEN** a view with allowlist `[A]` and an existing thread in conversation B
- **WHEN** the view reads that thread by conversation B and its `thread_ts`
- **THEN** the result is not found, identical to the result for a conversation that does not exist

### Requirement: Conversation ID Validation

Every conversation ID in an allowlist MUST be validated against the rawrecord-safe charset `^[A-Z0-9]+$` when the view is constructed. A malformed ID MUST fail view construction with an error naming the invalid ID, before any query runs, so unsafe values never reach SQL.

#### Scenario: Malformed allowlist ID is rejected at construction

- **GIVEN** an allowlist containing `../raw` or `C06'; DROP TABLE messages; --`
- **WHEN** a view is constructed with it
- **THEN** construction fails with an error naming the invalid ID
- **AND** no query executes

#### Scenario: Well-formed IDs pass

- **GIVEN** an allowlist `[C06ABC123, D06XYZ789]`
- **WHEN** a view is constructed with it
- **THEN** construction succeeds

### Requirement: Validated, Parameterized Query Inputs

All conversation and user identifiers supplied as query filters MUST be validated against the same `^[A-Z0-9]+$` charset, and every value a query carries — allowlist members, filters, time bounds, paging offsets — MUST reach SQL as a bound parameter. Query text MUST NOT be assembled by string interpolation of caller-supplied values.

#### Scenario: Malformed filter is rejected, not injected

- **GIVEN** a view and a search whose user filter is `x' OR '1'='1`
- **WHEN** the search executes
- **THEN** it fails with a validation error naming the invalid user ID
- **AND** no SQL is executed with the value

#### Scenario: Allowlist reaches SQL as parameters

- **GIVEN** a view with allowlist `[A, B]`
- **WHEN** any read query runs
- **THEN** the conversation restriction is expressed with bound parameters for each allowlisted ID

## MODIFIED Requirements

None

## REMOVED Requirements

None
