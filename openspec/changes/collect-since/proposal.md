## Why

A first walk and a `--full` walk always read a
conversation back to its first message. Every message is
classified before it is pushed, at about 2.5 seconds each
on the collector, so an old and busy channel takes many
hours to collect history nobody asked for. The operator
has no way to say how far back is far enough.

## What Changes

- An entry in `conversations.json` may set `collectSince`,
  a `YYYY-MM-DD` date. Collection of that conversation
  never goes before it.
- Entries without it behave as before.

## Capabilities

### New Capabilities

- `collect-since`: a start date per conversation.

### Modified Capabilities

- `collector` (specs/006): FR-005, every walk is bounded
  by `collectSince` when it is set.
- `collect` (specs/007): FR-012 and FR-014, `--full`
  re-streams from `collectSince` when it is set.

### Removed Capabilities

- None.

## Impact

- `pkg/config`: one optional field on
  `ConversationConfig`, validated on load.
- `pkg/collector`: the history walk drops messages before
  the date and stops once it has passed it.
- `internal/cli`, README and man page: help text only.
- State file, record schema and ingest: no change.
- An older get-out ignores the key with an unknown-key
  warning, and reads the whole history.
- Not covered: messages already in the archive. Setting a
  date removes nothing.

## Constitution Alignment

Assessed against the org principles, then the project
principles this change touches.

### I. Autonomous Collaboration

**Assessment**: PASS — collector and server still meet
only at `POST /ingest`.

### II. Composability First

**Assessment**: PASS — the field is optional and adds no
dependency.

### III. Observable Quality

**Assessment**: PASS — an invalid date fails the load and
names the entry and the value.

### IV. Testability

**Assessment**: PASS — covered with the in-package fakes.

### Project V. Concurrency & Resilience

**Assessment**: PASS — state still advances only after
the archive acknowledges the records.
