## Why

Issue #253. When a walk completed in one run,
`last_seen_ts` became the greatest ts emitted, thread
replies included. Replies are fetched after the history
page that holds their parent, so a reply can be newer than
anything history had returned. A channel message posted
between the two is older than the checkpoint, so the next
run never asks for it. The message is lost silently.

## What Changes

- `last_seen_ts` advances only to the greatest ts on the
  history pages the walk emitted, for first, incremental
  and `--full` walks. Resumed first walks already do this
  (collect-resumable-walks FR-003).
- Reply progress stays in the per-thread `threads` map.

## Capabilities

### New Capabilities

- None.

### Modified Capabilities

- `collect-resumable-walks`: FR-007 is added.
- `collector` (specs/006): the out-of-order edge case,
  FR-012, and the Conversation State entity.
- `collect` (specs/007): the CollectorState data model.

### Removed Capabilities

- None.

## Impact

- `pkg/collector`: the checkpoint candidate; the thread
  functions no longer return a ts.
- State file: no schema change.
- Not covered: messages already skipped. A stored
  `last_seen_ts` does not say whether it came from a
  reply. One `get-out collect --full` run recovers them.

## Constitution Alignment

Assessed against the org principles, then the project
principles this change touches.

### I. Autonomous Collaboration

**Assessment**: PASS — collector and server still meet
only at `POST /ingest`.

### II. Composability First

**Assessment**: N/A — no new dependency or coupling.

### III. Observable Quality

**Assessment**: N/A — no output changes.

### IV. Testability

**Assessment**: PASS — covered with the in-package fakes.

### Project V. Concurrency & Resilience

**Assessment**: PASS — state still advances only after
the archive acknowledges the records.
