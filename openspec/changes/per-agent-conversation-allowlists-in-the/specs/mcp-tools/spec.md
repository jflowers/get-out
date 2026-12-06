<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `mcp-tools`):
  FR-007 through FR-008.
  Reserved for future changes of this capability: FR-009
  and above.
  Sibling capabilities: `mcp-profiles` requirements live
  in specs/mcp-profiles/spec.md; `mcp-server` requirements
  live in specs/mcp-server/spec.md; inherited FR-001
  through FR-006 from
  openspec/changes/pkg-mcpserver-get-out-serve-read-only-mc
  (List Conversations, Search Messages, Get Thread,
  Get Context, Get User, Tool Error Handling).
  Requirement-id map additions: FR-007 Cross-Vector
  Indistinguishability; FR-008 Allowlist Predicates
  Unchanged.
-->

## ADDED Requirements

### Requirement: Cross-Vector Indistinguishability

**ID: mcp-tools-FR-007**

Every content tool — `list_conversations`,
`search_messages`, `get_thread`,
`get_context` — and every
vector that can identify or reveal a
conversation (`conversation` argument
filter, `thread_ts` dereference, FTS search
hit, context window centering, user lookup,
enumeration)
MUST treat a disallowed conversation exactly
as if it did not exist.
A disallowed conversation MUST NOT leak
through any of:

- a search `conversation` filter that names
  it (zero rows, no error);
- a search hit whose `conversation_id` is
  disallowed (the hit MUST NOT appear even
  without a filter);
- a `get_thread` call whose `conversation`
  is disallowed (not-found, even if
  `thread_ts` identifies a real thread);
- a `get_context` call whose
  `conversation` is disallowed (zero items);
- a `get_thread` call whose `thread_ts`'s
  parent is disallowed (no data returned
  through cross-conversation lookup);
- a `get_user` lookup of a user who appears
  only in disallowed conversations
  (workspace-level fields only — no
  conversation membership, count, or
  existence signal);
- a `list_conversations` enumeration that
  would include a disallowed conversation
  (the listing MUST omit it).

In each case the response MUST be
indistinguishable from the response for a
missing conversation or timestamp: same
empty/not-found shape, same absence of an
error distinguishing authorization from
absence, same pagination metadata. The
implementation MUST remain the
`allowlistPredicate` that the `View` already
composes — no new SQL path — and tests MUST
prove the property for every vector.

#### Scenario: Search filter for disallowed
conversation returns zero rows

- **GIVEN** a `View` with allowlist `[C06A]`
  and a message matching "deploy" in `C06B`
- **WHEN** `search_messages` is called with
  `query: "deploy"` and `conversation:
  "C06B"`
- **THEN** it MUST succeed with zero results
  and MUST NOT leak that `C06B` exists

#### Scenario: Search without filter omits
disallowed hits

- **GIVEN** a `View` with allowlist `[C06A]`
  and messages matching "deploy" in `C06A`
  and `C06B`
- **WHEN** `search_messages` is called with
  `query: "deploy"` and no `conversation`
- **THEN** it MUST return only the `C06A`
  hit and MUST NOT include any `C06B` hit

#### Scenario: thread_ts cannot exfiltrate a
disallowed thread

- **GIVEN** a `View` with allowlist `[C06A]`
  and a thread at `thread_ts: T` in `C06B`
- **WHEN** `get_thread` is called with
  `conversation: "C06B"` and
  `thread_ts: T`
- **THEN** it MUST return not-found,
  indistinguishable from a missing thread

#### Scenario: get_context for disallowed
conversation returns zero items

- **GIVEN** a `View` with allowlist `[C06A]`
  and top-level messages in `C06B`
- **WHEN** `get_context` is called with
  `conversation: "C06B"` and any `date` or
  `around_ts`
- **THEN** it MUST succeed with zero items

#### Scenario: list_conversations omits
disallowed conversations

- **GIVEN** a `View` with allowlist `[C06A]`
  and conversations `C06A`, `C06B`
- **WHEN** `list_conversations` is called
- **THEN** it MUST return only `C06A`

#### Scenario: get_user leaks no conversation
membership

- **GIVEN** a `View` with allowlist `[C06A]`
  and a user `U07` who appears only in `C06B`
- **WHEN** `get_user` is called with
  `user_id: "U07"`
- **THEN** it MUST succeed returning only
  workspace-level fields (mcp-tools-FR-005)
  and MUST NOT carry any conversation
  reference, membership, or existence signal
  for `C06B`

### Requirement: Allowlist Predicates Unchanged

**ID: mcp-tools-FR-008**

All input validation from mcp-tools-FR-006
MUST still hold: `conversation` and `from`
MUST be validated against `^[A-Z0-9]+$`,
`thread_ts`/`since`/`until` against
`^[0-9]+\.[0-9]+$`, `date` against
`^\d{4}-\d{2}-\d{2}$`, `query` required
with a 1024-byte cap, before any query.
A malformed filter MUST be a validation
error naming the field before any SQL runs.
`get_user` MUST stay workspace-level and not
allowlist-gated; this change does not gate
it. Store-layer busy/I/O errors MUST still
surface as tool errors naming the operation,
per mcp-tools-FR-006.

#### Scenario: Malformed conversation filter
still rejected before SQL

- **GIVEN** any `View`
- **WHEN** `search_messages` is called with
  `conversation: "x' OR '1'='1"`
- **THEN** it MUST fail with a validation
  error naming the invalid ID and MUST NOT
  execute SQL

## MODIFIED Requirements

None.

## REMOVED Requirements

No removals in this change.
