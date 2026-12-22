## Why

Issue #251. On the collector, `get-out collect` never
converges: 29 of 44 conversations have no checkpoint, so
every run walks and classifies their whole history again.

A checkpoint moves only when a conversation's whole
history has been emitted, and the state file is written
once, at the end of the run. A first walk that takes an
hour is likely to meet a dropped Chrome connection, a
tunnel failure, or an ingest restart, and any of them
discards the whole walk. `collect` installs no signal
handler, so SIGTERM or a reboot also discards the
conversations that had already finished.

specs/007 FR-009 already says the advance is
"per-conversation, not per-run: already-acked
conversations stay advanced even when later batches in
the same run fail". The implementation did not do that
for a killed run or an authentication abort.

## What Changes

- A first walk saves a resumable position after each
  history page whose records and threads were all
  acknowledged. It is a new optional `backfill` object on
  the conversation's `collector-state.json` entry:
  `newest_ts` and `oldest_ts`, the range already emitted.
- The next run first collects what is newer than
  `newest_ts`, so new messages are not delayed by a long
  backfill, then continues below `oldest_ts`.
- State is saved as each conversation completes, not once
  at the end of the run.
- An authentication abort keeps the advancements already
  acknowledged. It still stops the run and exits 4.
- `get-out status` shows a conversation whose first walk
  is in progress.

## Capabilities

### New Capabilities

- `collect-resumable-walks`: first walks make durable
  progress across failed runs.

### Modified Capabilities

- `collector` (specs/006): FR-013 and the interrupt and
  authentication edge cases.
- `collect` (specs/007): FR-009, whose per-conversation
  advance now also holds for a killed or auth-aborted run.

### Removed Capabilities

- None.

## Impact

- `pkg/collector`: state schema, history walk, `Run`.
- `internal/cli/status.go`: in-progress row.
- State file: additive. A file without `backfill` loads
  unchanged. An older binary ignores the field and walks
  from the start, as it does today.
- Not covered: incremental walks and `--full` walks still
  checkpoint only on completion.

## Constitution Alignment

Assessed against the org principles, then the project
principles this change touches.

### I. Autonomous Collaboration

**Assessment**: PASS — collector and server still meet
only at `POST /ingest`.

### II. Composability First

**Assessment**: N/A — no new dependency or coupling.

### III. Observable Quality

**Assessment**: PASS — `status` reports backfill progress.

### IV. Testability

**Assessment**: PASS — covered with the in-package fakes.

### Project V. Concurrency & Resilience

**Assessment**: PASS — state still advances only after
the archive acknowledges the records.

### Project VIII. Redaction-Before-Push

**Assessment**: PASS — a classifier failure fails the
page, and a failed page is never checkpointed.
