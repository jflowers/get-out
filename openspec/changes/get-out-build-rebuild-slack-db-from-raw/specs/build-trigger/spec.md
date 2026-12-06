<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability
  `build-trigger`): FR-001 through FR-006.
  Reserved for future changes of this capability:
  FR-007 and above.
  Sibling capabilities in this change:
  `build-full-rebuild` (delta at
  specs/build-full-rebuild/, FR-001 through FR-010)
  and `build-incremental` (delta at
  specs/build-incremental/, FR-001 through FR-007).
  Requirement-id map: FR-001 Manual Trigger;
  FR-002 Post-Ingest Debounced Hook;
  FR-003 Watch Timer; FR-004 Trigger
  Composition; FR-005 Build Serialization
  via File Lock; FR-006 Read-Only
  Coexistence with Serve.
-->

## ADDED Requirements

### Requirement: Manual Trigger

build-trigger-FR-001

`get-out build` (and `get-out build --incremental`)
MUST be invocable as a standalone CLI command that
performs exactly one build pass and exits. The
command MUST return 0 on success and non-zero on
failure. No trigger wiring is required to use this
mode; it is the default and primary way to rebuild
during development, CI, and manual operations.

#### Scenario: Single manual build exits

- **GIVEN** a `raw/` tree and no running ingest or
  watch process
- **WHEN** `get-out build` is run from a shell
- **THEN** the build MUST complete one pass, write
  the database (and sidecar on success), and exit 0

### Requirement: Post-Ingest Debounced Hook

build-trigger-FR-002

`pkg/ingest` MUST expose an optional post-ingest
callback that `get-out ingest` can wire to trigger
incremental builds. When configured, the callback
MUST be invoked after each successful batch append
that accepted or deduplicated at least one record
(i.e., the `raw/` tree changed). The trigger MUST
be debounced: multiple ingest batches arriving within
the debounce window (default 30s, configurable via
`build.debounceInterval` in config or the ingest
flag `--build-debounce`, minimum 1s — values below
MUST be rejected at flag/config validation with an
error naming the value and the minimum) MUST
coalesce into a single
incremental build fired after the window elapses
since the last ingest batch. The debounce MUST be
starvation-bounded: a pending build MUST fire no
later than ten times the debounce window (5 minutes
at the 30s default) after the first coalesced
batch, so continuous ingest traffic cannot postpone
builds indefinitely. The debounced trigger
MUST run `build --incremental` against the same
archive root the ingest wrote to. When the callback
is not configured — the default for standalone
`get-out build` usage — `pkg/ingest` behavior MUST
be unchanged.

#### Scenario: Bursty ingest coalesces into one build

- **GIVEN** an ingest receiver with the post-ingest
  hook configured (debounce 30s) and 5 batches
  arriving within 10s
- **WHEN** the ingest stream settles and the debounce
  window elapses
- **THEN** exactly one incremental build MUST fire
- **AND** the resulting database MUST contain records
  from all 5 batches

#### Scenario: Debounce window is configurable

- **GIVEN** an ingest receiver configured with
  `--build-debounce 5s`
- **WHEN** two batches arrive 6s apart
- **THEN** two incremental builds MUST fire, one
  after each window

#### Scenario: Continuous ingest cannot starve builds

- **GIVEN** an ingest receiver with the hook
  configured (debounce 30s) receiving batches every
  10s indefinitely
- **WHEN** 5 minutes elapse from the first pending
  batch
- **THEN** at least one incremental build MUST have
  fired within that window despite the debounce
  window never being idle

#### Scenario: Debounce below the minimum is rejected

- **GIVEN** `get-out ingest --build --build-debounce
  100ms`
- **WHEN** flag validation runs
- **THEN** the command MUST exit non-zero with an
  error naming the value and the 1s minimum

#### Scenario: Hook not configured leaves ingest
unchanged

- **GIVEN** `pkg/ingest` started without a
  post-ingest callback
- **WHEN** a batch is ingested
- **THEN** no build MUST be triggered and ingest
  behavior MUST be identical to before this change

### Requirement: Watch Timer

build-trigger-FR-003

`get-out build --watch` MUST run incremental builds
on a fixed interval until interrupted (SIGINT /
SIGTERM). The interval MUST default to 5m and be
configurable via `--watch-interval` (Go duration
string, e.g., `5m`, `30s`, `1h`). The first build
after entering watch mode MUST run immediately (no
initial wait), then repeat every interval. Each
iteration MUST be an incremental build (with
full-rebuild fallback when no prior state exists).
The watch loop MUST exit 0 on SIGINT/SIGTERM after
cleanly cancelling the in-flight build and
releasing the file lock; cancellation MUST await
the in-flight per-file transaction so it either
commits or rolls back as a whole (never a
partially-applied file), and the store MUST be
closed through its normal checkpoint path before
the lock is released. The await MUST be bounded at
10 seconds: if the in-flight transaction has not
settled by then — a stuck SQLite transaction or
blocked I/O — the loop MUST force a rollback of
that transaction, emit a warning naming the
timed-out day file, release the lock, and still
exit 0, so signal handling never hangs
indefinitely. An interval below 10s MUST
be rejected at flag validation with an error naming
the too-short interval.

#### Scenario: Watch runs on interval

- **GIVEN** `get-out build --watch
  --watch-interval 30s` started over a `raw/` tree
- **WHEN** 90s elapse and a new day file lands at
  45s
- **THEN** builds MUST have fired at ~0s, ~30s,
  ~60s, and ~90s, and the ~60s build MUST have
  picked up the new file

#### Scenario: Watch exits on SIGINT

- **GIVEN** `get-out build --watch` running
- **WHEN** SIGINT is delivered
- **THEN** the process MUST cancel the in-flight
  build if any, with the current per-file batch
  committed or rolled back as a whole and the store
  closed through its checkpoint path, release
  `slack.db.lock`, and exit 0

#### Scenario: Stuck transaction is
force-rolled-back on SIGINT

- **GIVEN** a watch build whose in-flight per-file
  transaction is stuck (e.g., blocked I/O)
- **WHEN** SIGINT is delivered and the 10-second
  await bound elapses
- **THEN** the loop MUST force a rollback of the
  stuck transaction, emit a warning naming the
  timed-out day file, release `slack.db.lock`, and
  exit 0

#### Scenario: Interval below minimum is rejected

- **GIVEN** `--watch --watch-interval 5s`
- **WHEN** flag validation runs
- **THEN** the command MUST exit non-zero with an
  error naming the interval and the 10s minimum

### Requirement: Trigger Composition

build-trigger-FR-004

The two automatic triggers — post-ingest hook and
watch timer — MAY be enabled together or
independently. When both are enabled (ingest is
running with a debounced hook and `--watch` is also
active on the same archive root), the build's file
lock MUST serialize them so only one build runs at a
time; the trigger that loses the lock MUST treat the
lock contention as a skipped build — the watch loop
logs a warning and continues, and the debounced hook
logs a warning and re-arms its window so the pending
build is retried — so neither automatic trigger
exits non-zero. Manual `get-out build`
invocations against the same target while a watch or
hook build holds the lock MUST fail fast with a lock
error as specified in `build-full-rebuild`.

#### Scenario: Hook and watch serialize via lock

- **GIVEN** a watch timer and a post-ingest hook
  both targeting the same `slack.db`
- **WHEN** both fire simultaneously
- **THEN** one build MUST acquire `slack.db.lock` and
  run; the other MUST log a lock-contention warning
  and skip the build without exiting the watch loop
- **AND** when the loser is the debounced hook, its
  pending build MUST be retried after the window
  re-arms

### Requirement: Build Serialization via File Lock

build-trigger-FR-005

Every build pass — full, incremental, hook-triggered,
or watch-iterated — MUST acquire an exclusive advisory
lock at `<db>.lock` before any write, using the
kernel's atomic lock primitive (`flock(2)` `LOCK_EX`,
acquired non-blocking with bounded retry). Mutual
exclusion MUST rely solely on the kernel lock: it is
released by `close(2)` and automatically by the
kernel when the holder process dies, so no contender
ever needs to unlink the lock file to acquire it. The
holder MUST write its PID into the lock file (created
`0600`) as diagnostics only; the PID MUST NOT be used
to decide acquisition. Lock acquisition MUST time out
after 5s (configurable via `build.lockTimeout`); on
timeout the build MUST exit
non-zero with an error naming the lock file and the
holding PID when discoverable (read from the lock
file, best-effort). A manual build that times out
on the lock MUST exit non-zero; a watch-iteration
that times out MUST log a warning and continue to the
next interval rather than exiting the watch loop. A
debounced hook build that times out MUST log a
warning, re-arm the debounce window so the pending
build is retried (change detection is
fingerprint-based, so the retry picks up every
changed file, not just the dropped batch's), and
MUST NOT propagate a failure into the ingest process.

#### Scenario: Lock timeout is bounded

- **GIVEN** a build holding `slack.db.lock`
- **WHEN** a second build attempts to acquire it
- **THEN** the second build MUST wait up to 5s and
  then fail with an error naming the lock file and,
  when available, the holder PID

#### Scenario: Crashed holder does not block the next
build

- **GIVEN** a `slack.db.lock` left behind by a
  crashed process
- **WHEN** a new build attempts to acquire the lock
- **THEN** the build MUST acquire it immediately —
  the kernel released the crashed holder's `flock`
  on process death — and proceed without removing
  the lock file

### Requirement: Read-Only Coexistence with Serve

build-trigger-FR-006

Read-only opens of `slack.db` by `serve` (via
`Store.OpenReadOnly`) MUST NOT be blocked by the
build lock and MUST NOT be disturbed by concurrent
builds. Full rebuilds achieve this via temp-DB and
atomic swap (readers see old or new snapshot, never
partial); incremental builds achieve it via WAL
snapshot isolation (readers on a prior WAL snapshot
remain consistent until they reopen). The build lock
MUST NOT be held in a way that prevents
`OpenReadOnly` from succeeding — the lock is
build-vs-build, not build-vs-reader.

#### Scenario: Readers are not blocked by build

- **GIVEN** a full rebuild in progress (populate
  phase) and an incremental build waiting on the lock
- **WHEN** `serve` opens the database read-only and
  runs a search
- **THEN** the search MUST succeed and return the
  pre-build data with no errors

#### Scenario: Readers see consistent snapshots

- **GIVEN** a reader transaction started before a
  build's swap or incremental apply
- **WHEN** the build completes during the transaction
- **THEN** the in-flight transaction MUST continue to
  see its original snapshot; a new transaction after
  the build MUST see the new data

## MODIFIED Requirements

None.

## REMOVED Requirements

None.
