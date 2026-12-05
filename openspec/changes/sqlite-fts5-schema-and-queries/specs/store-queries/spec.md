<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `store-queries`): FR-001 through FR-010.
  Reserved for future changes of this capability: FR-011 and above.
  Sibling capabilities: `store-schema` requirements live in specs/store-schema/spec.md;
  `store-access` requirements live in specs/store-access/spec.md.
  Requirement-id map: FR-001 Message Search; FR-002 FTS5 Query Safety; FR-003 Slack Text
  Indexing; FR-004 Thread Retrieval; FR-005 Day Context with Reply Counts; FR-006 User
  Retrieval; FR-007 Conversation Listing; FR-008 Deleted Message Exclusion;
  FR-009 Redaction State Surfacing; FR-010 Deterministic Query Results.
-->

## ADDED Requirements

### Requirement: Message Search

The view MUST provide full-text search over message text: a required query term plus optional filters by conversation, by author user ID, and by time bounds (`since` inclusive, `until` exclusive, interpreted against message `ts` in UTC). Results MUST be restricted to allowlisted conversations and MUST carry conversation ID, `ts`, `thread_ts`, author user ID, text, and redaction state. Search MUST support paging with `limit` and `offset`; a zero or negative limit MUST resolve to a default of 50, a limit above the maximum MUST be clamped to 200, a negative offset MUST resolve to 0, and an offset above the maximum of 10,000 MUST return no rows rather than scanning unbounded — a consumer needing deeper access MUST refine the query with filters instead of paging past the cap. Results MUST be ordered by descending full-text relevance with deterministic tie-breaks.

#### Scenario: Plain term search with conversation filter

- **GIVEN** messages containing "deploy failed" in conversations A and B
- **WHEN** a view with allowlist `[A, B]` searches "deploy" with the conversation filter set to A
- **THEN** only matching messages from conversation A are returned

#### Scenario: Author and time filters compose

- **GIVEN** messages matching "deploy" by authors U06U1 and U06U2, posted on different days
- **WHEN** a view searches "deploy" filtered to author U06U1 and `since` the later day
- **THEN** only U06U1's matching messages at or after the `since` bound are returned

#### Scenario: Until bound is exclusive

- **GIVEN** a matching message whose `ts` is exactly the requested `until` bound
- **WHEN** a view searches with that `until`
- **THEN** the message is not returned, while a message one microsecond earlier is

#### Scenario: Paging with limit and offset

- **GIVEN** 120 messages matching a term
- **WHEN** a view searches with limit 50 and offset 50
- **THEN** 50 results are returned, disjoint from the first page and from the final page of 20

#### Scenario: Limit is clamped

- **GIVEN** 300 messages matching a term
- **WHEN** a view searches with limit 10000
- **THEN** at most 200 results are returned

#### Scenario: Negative offset resolves to zero

- **GIVEN** messages matching a term
- **WHEN** a view searches with offset -5
- **THEN** the results are identical to the same search with offset 0

#### Scenario: Offset beyond the maximum returns no rows

- **GIVEN** messages matching a term
- **WHEN** a view searches with offset 10001
- **THEN** zero results are returned without error

### Requirement: FTS5 Query Safety

Agent-supplied search terms MUST be quoted as FTS5 phrase terms before entering the `MATCH` expression, so FTS5 operators, wildcards, and unbalanced quotes in caller input are inert and cannot raise query-syntax errors. An empty or whitespace-only query MUST be rejected with a validation error rather than matching everything.

#### Scenario: Operators are treated as literal text

- **GIVEN** a message containing the literal text `NEAR(a b) OR *`
- **WHEN** a view searches for the string `NEAR(a b) OR *`
- **THEN** the search succeeds and matches that message, without a query-syntax error

#### Scenario: Unbalanced quotes do not error

- **GIVEN** any stored messages
- **WHEN** a view searches for a term containing an unbalanced double quote
- **THEN** the search succeeds without error, treating the quote as literal text

#### Scenario: Empty query is rejected

- **GIVEN** any stored messages
- **WHEN** a view searches with an empty or whitespace-only query
- **THEN** the search fails with a validation error and matches nothing

### Requirement: Slack Text Indexing

The full-text index MUST handle Slack-formatted text sensibly: user mentions (`<@U06ABC123>`), links with labels (`<https://example.com/docs|the docs>`), and code blocks MUST tokenize so that their identifying tokens are findable, and matching MUST be case-insensitive.

#### Scenario: Mention is findable by user ID

- **GIVEN** a message containing `hey <@U06ABC123> can you review`
- **WHEN** a view searches for `U06ABC123`
- **THEN** the message matches

#### Scenario: Link is findable by label and by URL token

- **GIVEN** a message containing `<https://example.com/docs|the docs>`
- **WHEN** a view searches for "docs"
- **THEN** the message matches, as the URL and label tokens are indexed

#### Scenario: Code block content is findable

- **GIVEN** a message containing a fenced code block that includes the identifier `ReconcileState`
- **WHEN** a view searches for `ReconcileState`
- **THEN** the message matches

#### Scenario: Matching is case-insensitive

- **GIVEN** a message containing "Deploy FAILED"
- **WHEN** a view searches for "deploy failed"
- **THEN** the message matches

### Requirement: Thread Retrieval

The view MUST return a thread by conversation and parent `thread_ts`: the parent message plus every reply whose `thread_ts` equals it, ordered by `ts` ascending, regardless of which UTC day the replies were posted on. When the parent does not exist, or the conversation is not allowlisted, the result MUST be not found.

#### Scenario: Thread returns parent and replies in order

- **GIVEN** a parent at `ts` `1775347200.000100` with replies at `1775347300.000200` and `1775433600.000300` (a later day)
- **WHEN** a view with the conversation allowlisted reads the thread
- **THEN** the parent and both replies are returned ordered by `ts`
- **AND** the replies filed under a later day bucket are included

#### Scenario: Missing parent is not found

- **GIVEN** a conversation allowlisted in a view
- **WHEN** the view reads a thread whose parent `ts` does not exist in that conversation
- **THEN** the result is not found

### Requirement: Day Context with Reply Counts

The view MUST return a day context for an allowlisted conversation and a UTC calendar day: the conversation's top-level messages whose `ts` falls on that day, ordered by `ts` ascending, each carrying a reply count of its non-deleted replies — counted across all days. Thread replies MUST NOT appear in the top-level list. Day context MUST support the same paging contract as search.

#### Scenario: Day context lists top-level messages with counts

- **GIVEN** 2026-04-05 in conversation A with three top-level messages, one of which has two replies
- **WHEN** a view reads the day context for A on 2026-04-05
- **THEN** three messages are returned in `ts` order with reply counts 0, 0, and 2

#### Scenario: Replies posted on a later day still count

- **GIVEN** a parent on 2026-04-05 whose single reply was posted on 2026-04-07
- **WHEN** a view reads the day context for 2026-04-05
- **THEN** the parent's reply count is 1

#### Scenario: Day boundaries follow UTC

- **GIVEN** a message at 2026-04-05T23:59:59Z and another at 2026-04-06T00:00:01Z
- **WHEN** day contexts are read for both days
- **THEN** each message appears only in its own UTC day's context

### Requirement: User Retrieval

The view MUST return a user by ID with display name, real name, deleted, and is_bot. User records are workspace-level metadata already scoped by collection, so user retrieval is not further filtered by the conversation allowlist; the reasoning and its alternative are recorded in design.md. An unknown user ID MUST be not found.

#### Scenario: User round-trips

- **GIVEN** a stored user `U06ABC123` with display name "jay", real name "Jay Flowers", not deleted, not a bot
- **WHEN** a view reads the user
- **THEN** all four attributes are returned

#### Scenario: Unknown user is not found

- **GIVEN** a view over a store with no user `U06NOPE`
- **WHEN** the view reads that user
- **THEN** the result is not found

### Requirement: Conversation Listing

The view MUST list conversations restricted to the allowlist, each with id, name, type, and members, in a deterministic order (by name, then id) so identical data always yields an identical listing.

#### Scenario: Listing is scoped to the allowlist

- **GIVEN** conversations A, B, and C in the store and a view with allowlist `[A, C]`
- **WHEN** the view lists conversations
- **THEN** exactly A and C are returned with their metadata

#### Scenario: Listing order is deterministic

- **GIVEN** the same set of stored conversations
- **WHEN** the view lists conversations twice
- **THEN** both listings are in the same order, by name then id

### Requirement: Deleted Message Exclusion

All read queries MUST exclude message rows currently marked deleted: deleted messages MUST NOT appear in search results, threads, or day contexts, and deleted replies MUST NOT count toward reply counts.

#### Scenario: Tombstoned message disappears from search

- **GIVEN** a message matching "deploy" that is later tombstoned
- **WHEN** a view searches "deploy"
- **THEN** the message is not returned

#### Scenario: Deleted reply is excluded and uncounted

- **GIVEN** a parent with two replies of which one is tombstoned
- **WHEN** a view reads the thread and the day context containing the parent
- **THEN** the thread contains the parent and one reply, and the parent's reply count is 1

### Requirement: Redaction State Surfacing

Every message result MUST carry its redaction state — whether the text was redacted and the categories that triggered it — so downstream consumers can mark redactions clearly. The store MUST NOT un-redact: redacted text is returned as the placeholder the record carries.

#### Scenario: Redacted message reports its categories

- **GIVEN** a stored message whose record was redacted with categories `["legal"]`
- **WHEN** it is returned by any message query
- **THEN** the result reports redacted true with categories `["legal"]`
- **AND** the text is the redaction placeholder, not the original content

#### Scenario: Unredacted message reports no categories

- **GIVEN** a stored message that was never redacted
- **WHEN** it is returned by any message query
- **THEN** the result reports redacted false with empty categories

### Requirement: Deterministic Query Results

Every query MUST order its results by explicit columns, never by storage accident, so that identical data yields identical query results. This determinism is what allows the build command (#29) to guarantee that deleting `slack.db` and rebuilding reproduces an identical query result set.

#### Scenario: Identical data, identical results

- **GIVEN** two databases populated with the same records in the same order
- **WHEN** the same queries run against both
- **THEN** the results are identical in content and order

## MODIFIED Requirements

None

## REMOVED Requirements

None
