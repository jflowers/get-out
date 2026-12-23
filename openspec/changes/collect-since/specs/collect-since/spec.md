<!--
  Requirement-numbering allocation
  (convention pack MP-014):
  Allocated to this change
  (capability `collect-since`):
  FR-001 through FR-005.
  Reserved for future changes of this
  capability: FR-006 and above.
  Sibling capabilities: the collector's
  requirements live in
  specs/006-collector-incremental-streaming/
  spec.md, the command's in
  specs/007-get-out-collect-collect-redact-and-push/
  spec.md, and resumable walks' in
  openspec/changes/resumable-first-walks/.
  Requirement-id map: FR-001 Start Date Per
  Conversation; FR-002 Invalid Dates Fail The Load;
  FR-003 Nothing Before The Date; FR-004 Walks Stop
  At The Date; FR-005 Progress Counts Only Kept
  Messages.
-->

## ADDED Requirements

### Requirement: Start Date Per Conversation

**ID: collect-since-FR-001**

A `conversations.json` entry MAY set `collectSince` to a
`YYYY-MM-DD` date, meaning 00:00 UTC on that day. An entry
without it, or with an empty value, MUST be collected as
if the field did not exist.

#### Scenario: one conversation has a date
- **GIVEN** two conversations in scope, one with
  `collectSince`
- **WHEN** both are collected for the first time
- **THEN** the one without it is read back to its first
  message

### Requirement: Invalid Dates Fail The Load

**ID: collect-since-FR-002**

A `collectSince` that is not a `YYYY-MM-DD` date, is in
the future, or is before 2002-01-01 MUST fail the load of
`conversations.json` with an error naming the value. A
scope built without the file MUST be held to the same
rule.

#### Scenario: a mistyped date
- **GIVEN** an entry with `"collectSince": "09/01/2026"`
- **WHEN** `get-out collect` runs
- **THEN** it exits 3 before any Slack request

### Requirement: Nothing Before The Date

**ID: collect-since-FR-003**

First, resumed, incremental and `--full` walks, with or
without `--conversation`, MUST NOT emit a channel message
whose ts is before `collectSince`, edited or not, and MUST
NOT fetch its thread. A message at exactly 00:00 UTC on
that day MUST be emitted.

#### Scenario: a full walk
- **GIVEN** a completed conversation and a `collectSince`
  later than its first message
- **WHEN** `get-out collect --full` runs
- **THEN** only messages from that date on are emitted

### Requirement: Walks Stop At The Date

**ID: collect-since-FR-004**

A walk that sends no `oldest` MUST stop after the first
page that has messages but none on or after
`collectSince`, and count as complete.

#### Scenario: a long history before the date
- **GIVEN** a conversation with many pages before the date
- **WHEN** its first walk runs
- **THEN** it requests at most one page that lies entirely
  before the date, and saves `last_seen_ts`

### Requirement: Progress Counts Only Kept Messages

**ID: collect-since-FR-005**

Messages before `collectSince` MUST NOT extend the saved
`backfill` range or advance `last_seen_ts`.

#### Scenario: the date is moved back mid-walk
- **GIVEN** a first walk interrupted after a page with
  messages on both sides of the date
- **WHEN** the date is moved back and the next run resumes
- **THEN** the messages dropped from that page are emitted

#### Scenario: the date is set mid-walk
- **GIVEN** a saved range that already reaches back past a
  newly set date
- **WHEN** the next run resumes
- **THEN** the walk completes without emitting older
  messages

## MODIFIED Requirements

None here. The Speckit requirements are amended in
`specs/006-collector-incremental-streaming/spec.md` and
`specs/007-get-out-collect-collect-redact-and-push/spec.md`.

## REMOVED Requirements

None.
