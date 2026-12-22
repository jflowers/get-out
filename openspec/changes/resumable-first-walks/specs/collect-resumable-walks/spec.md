<!--
  Requirement-numbering allocation
  (convention pack MP-014):
  Allocated to this change
  (capability `collect-resumable-walks`):
  FR-001 through FR-006.
  Reserved for future changes of this
  capability: FR-007 and above.
  Sibling capabilities: the collector's
  requirements live in
  specs/006-collector-incremental-streaming/
  spec.md; the collect command's live in
  specs/007-get-out-collect-collect-redact-and-push/
  spec.md.
  Requirement-id map: FR-001 Page Checkpoint
  On First Walks; FR-002 Resume From The Saved
  Range; FR-003 Completion; FR-004 Save Each
  Completed Conversation; FR-005 Authentication
  Abort Keeps Progress; FR-006 Out-Of-Order
  Pages.
-->

## ADDED Requirements

### Requirement: Page Checkpoint On First Walks

**ID: collect-resumable-walks-FR-001**

While walking a conversation that has no `last_seen_ts`,
the collector MUST durably save the emitted range
(`backfill.newest_ts`, `backfill.oldest_ts`) after each
non-final history page whose records and inline threads
were all acknowledged. It MUST NOT save a page that
failed partway. The messages a resumed run collects above
the range (FR-002) are the exception: they MUST be added
to it only when all of them were acknowledged, because a
partial save would claim the gap between them.

#### Scenario: transport failure partway through
- **GIVEN** a first walk whose third page fails
- **WHEN** the run ends
- **THEN** the state holds the range of pages one and two
  and `last_seen_ts` is empty

### Requirement: Resume From The Saved Range

**ID: collect-resumable-walks-FR-002**

A run that finds a saved range MUST first collect
messages newer than `newest_ts`, then continue with
messages older than `oldest_ts`. It MUST NOT emit
messages inside the range again.

#### Scenario: resumed run
- **GIVEN** a saved range and new messages above it
- **WHEN** `get-out collect` runs
- **THEN** the new messages are emitted, then the older
  remainder, and nothing inside the range

### Requirement: Completion

**ID: collect-resumable-walks-FR-003**

When a resumed walk completes, `last_seen_ts` MUST become
the greatest ts served by history pages, excluding thread
replies, and the saved range MUST be removed.

#### Scenario: a late thread reply
- **GIVEN** a resumed walk that emits a thread reply newer
  than every history message
- **WHEN** the walk completes
- **THEN** `last_seen_ts` is the newest history message

### Requirement: Save Each Completed Conversation

**ID: collect-resumable-walks-FR-004**

The collector MUST save state when a conversation
completes and advanced, before it starts the next one. An
empty run MUST still leave the file byte-equal.

#### Scenario: the process is killed
- **GIVEN** one completed conversation and one in progress
- **WHEN** the process is killed
- **THEN** the completed conversation's checkpoint is on
  disk

### Requirement: Authentication Abort Keeps Progress

**ID: collect-resumable-walks-FR-005**

An authentication failure MUST stop the run and exit 4,
even when saving the checkpoint also failed.
It MUST NOT revert conversation advancements acknowledged
earlier in that run, and MUST NOT advance the failing
conversation past its last acknowledged page. An abort
during the user profile refresh saves no user
advancements; the next run emits the profiles of users
already tracked in state again.

#### Scenario: session expires on the second conversation
- **GIVEN** a first conversation that completed
- **WHEN** the second fails authentication
- **THEN** the run aborts and only the first advanced

#### Scenario: the checkpoint cannot be saved either
- **GIVEN** a run whose checkpoint saves all fail
- **WHEN** a conversation fails authentication
- **THEN** the exit code is 4 and the error names both
  failures

#### Scenario: session expires during the user refresh
- **GIVEN** a run whose conversations all completed
- **WHEN** a profile fetch fails authentication
- **THEN** the conversations stay saved, no user
  advancement is saved, and the next run emits the
  profiles of users already tracked in state again

### Requirement: Out-Of-Order Pages

**ID: collect-resumable-walks-FR-006**

If a page holds a message newer than the saved
`oldest_ts`, the collector MUST remove the saved range
before emitting that page and MUST NOT save another one
during that walk. (Rest amended by
`openspec/changes/checkpoint-excludes-replies`.) While a resumed run collects messages
above the range, it MUST instead keep the range and extend
it only to the newest message of the pages before the
out-of-order one.

#### Scenario: a later page is newer
- **GIVEN** a saved range after page one
- **WHEN** page two is newer and fails
- **THEN** no range is saved and the next run walks from
  the start

#### Scenario: a newer page above the saved range
- **GIVEN** a resumed run collecting newer messages
- **WHEN** a later page holds a message posted mid-walk
- **THEN** `newest_ts` stops at the earlier pages' newest
  message, and the next run asks for everything above it

## MODIFIED Requirements

None. The amended requirements live in the Speckit specs
named above and are amended there.

## REMOVED Requirements

None.
