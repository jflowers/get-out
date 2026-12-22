<!--
  Requirement-numbering allocation
  (convention pack MP-014):
  Allocated to this change
  (capability `collect-resumable-walks`):
  FR-007.
  Reserved for future changes of this
  capability: FR-008 and above.
  FR-001 through FR-006 are allocated to
  openspec/changes/resumable-first-walks/.
  Sibling capabilities: the collector's
  requirements live in
  specs/006-collector-incremental-streaming/
  spec.md.
  Requirement-id map: FR-007 Checkpoint Counts
  Only History.
-->

## ADDED Requirements

### Requirement: Checkpoint Counts Only History

**ID: collect-resumable-walks-FR-007**

When any walk completes, `last_seen_ts` MUST advance only
to the greatest ts served by history pages. A thread reply
MUST NOT advance it. Reply progress MUST be recorded in
the conversation's `threads` map.

#### Scenario: a message is posted during the walk
- **GIVEN** a walk that has fetched the newest history page
- **WHEN** a channel message and then a newer thread reply
  are posted, and the walk emits the reply
- **THEN** `last_seen_ts` is the newest message of that
  page, and the next run emits the channel message

#### Scenario: the next run after a late reply
- **GIVEN** a completed walk that emitted a reply newer
  than `last_seen_ts`
- **WHEN** the next run finds nothing new
- **THEN** it emits nothing and leaves the state file
  byte-equal

## MODIFIED Requirements

None here. The Speckit requirements are amended in the
spec named above. FR-001, FR-005 and FR-006 are clarified
in `openspec/changes/resumable-first-walks`.

## REMOVED Requirements

None.
