## Why

get-out v2 (epic #18) is a collector-to-archive
pipeline on the archive host:

```
collector -> POST /ingest -> raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl
  -> build -> slack.db (SQLite + FTS5, rebuildable cache)
  -> serve (read-only MCP, per-agent allowlists)
```

Three of the upstream contracts are settled and on
main: `pkg/rawrecord` (#21) defines the raw record and
its day-bucketed layout, `pkg/ingest` (#24) is the sole
writer to `raw/` under per-file locks, and `pkg/store`
(#28) defines the SQLite + FTS5 schema, the
revision-resolving write path, and the allowlist-gated
query surface (`Store` / `View`). The database itself
does not exist yet. Readers (`serve`, #30-#32) open it
read-only, so `build` is the only writer.

Today there is no `get-out build` command, no walker
over `raw/`, no incremental checkpoint, and no trigger
wiring. Operators must not hand-populate `slack.db`;
without `build`, `serve` has nothing to open, search is
unavailable, and the raw tree's value is locked behind
manual JSONL inspection.

## What Changes

Add the `get-out build` command (issue #29) as the
second half of epic Phase 1. The command walks the
archive host's `raw/` tree, deserializes each
`MessageRecord`, and populates a SQLite database through
`pkg/store`'s transactional write API, preserving its
revision semantics (greatest `collected_at` wins, file
order breaks ties) and determinism (same input order
yields identical query results). Two build modes share
the walk and write path:

- **Full rebuild**: enumerate every day file under
  `raw/`, write into a temporary database file in the
  same directory as the target, and atomically swap it
  into place with `rename(2)` so concurrent readers
  never observe a half-built database. The swap is the
  only mutation of the live `slack.db` path. The build
  populates the `conversations` and `users` tables
  from record-derived identities, with optional
  archive-root `conversations.meta.json` /
  `users.meta.json`
  sidecars overriding display metadata when present.

- **Incremental build**: reuse the previous database
  when present, and reprocess only the day files whose
  content changed since the last successful build. Change
  detection is tracked in a build-state sidecar
  (`slack.db.build.json`) holding per-file fingerprints
  (mtime + size as a cheap gate, content hash on
  mismatch) and the build metadata — `version`,
  `last_build_at` (RFC3339 UTC), and `mode` —
  matching the field names in `build-incremental`
  FR-002. An
  incremental build opens the existing database writable,
  applies the changed files transactionally, checkpoints
  the WAL, and fsyncs the directory entry — no swap is
  needed because readers hold WAL snapshots.

- **Trigger**: `build` is a CLI command first. Automatic
  triggering is layered in two optional, composable
  forms, decided here so #30 does not revisit it:
  (a) a post-ingest hook — `pkg/ingest` invokes `build
  --incremental` through a debounced callback (coalesced
  window, default 30s) when the archive host runs ingest
  and build in the same process; (b) a timer for
  standalone builds — `build --watch` runs incremental
  builds on a fixed interval (default 5m) until
  interrupted. Either trigger may be enabled; neither is
  required to run `build` manually. A file lock
  (`slack.db.lock`) serializes concurrent builds, and
  `serve`'s read-only open is unaffected by either.

- **Readers**: `serve` opens the database read-only
  through `Store.OpenReadOnly`, which never migrates and
  never writes. `build` is the sole writer, so WAL
  checkpointing on successful close keeps read-only opens
  clean after every build.

- **Determinism and acceptance**: deleting `slack.db`
  (and its sidecar) and running `build` reproduces an
  identical query result set; incremental and full builds
  over the same `raw/` tree produce the same data. Both
  properties are exercised by dedicated tests that run
  the build twice and compare every query surface.

## Capabilities

### New Capabilities

- `build-full-rebuild`: full walk of `raw/`, temp-DB
  build, and atomic swap into `slack.db`; CLI
  `get-out build [--raw-root --db]`
- `build-incremental`: changed-file detection via a
  build-state sidecar, incremental apply into the live
  database, and equivalence with full rebuilds
- `build-trigger`: post-ingest debounced hook and
  `--watch` timer; file-lock serialization of concurrent
  builds; read-only coexistence with `serve`

### Modified Capabilities

- None

### Removed Capabilities

- None

## Impact

- **New package `pkg/build/`**: walker over `raw/`,
  record deserialization and validation, batching into
  `pkg/store` writes, build-state sidecar, file locking,
  and trigger helpers (debouncer + watcher). No SQL is
  written here — all persistence goes through
  `pkg/store`.
- **`internal/cli/build.go` + `cmd/get-out` wiring**:
  `get-out build` with flags `--raw-root` (default
  `~/.get-out/raw` or archive root), `--db` (default
  `<archive-root>/slack.db`), `--incremental`,
  `--watch`, and `--watch-interval`; exit codes 0 on
  success, non-zero with a message naming the failing
  file or record on failure.
- **`pkg/ingest` (small)**: an optional post-ingest
  callback hook invoked after a successful batch append,
  debounced so bursty ingest does not thrash builds.
  When the callback is not configured, ingest is
  unchanged.
- **`pkg/config` (small)**: a new optional `build`
  section (`debounceInterval`, `lockTimeout`) with
  duration parsing and validation; values compose
  flag > config > env > default, and an absent section
  falls back to the defaults so existing configs stay
  valid without migration. `config/settings.json.example`
  gains a commented `build` section documenting both
  fields, their defaults, and their minimums.
- **`pkg/store` (reuse only)**: `Open`, `PutMessages` /
  `PutConversations` / `PutUsers`, `Close` with WAL
  checkpoint, and `OpenReadOnly` for the reader contract;
  no schema changes.
- **`pkg/rawrecord` (reuse only)**: `MessageRecord`,
  `ValidateBytes`, and `RecordPath` / `DayBucket`
  layout helpers; no contract changes.
- **No database schema change**: the store schema is
  version 1 as shipped in #28; `build` populates it.
- **Documentation**: package GoDoc for `pkg/build`;
  this change updates README.md with the `get-out
  build` usage, flags, and trigger notes and updates
  AGENTS.md — the `pkg/build/` Project Structure
  entry, a `get-out build` run example under
  Commands, a Recent Changes bullet, and the Active
  Technologies line (Constitution IX: user-facing
  changes ship with their documentation); #34 retains
  only the consolidated v2 narrative spanning all
  Phase 1 commands, not this change's command docs.
  The unbound-force/website documentation gate does
  not apply: get-out is a standalone CLI, not UF hero
  tooling — README.md and AGENTS.md are the
  documentation of record (same determination as
  006-ingest).
- **Content opportunity (not scoped)**: the rebuild
  story — raw JSONL tree as the source of truth,
  deterministic delete-and-rebuild, incremental
  equivalence — is runbook/tutorial material
  ("rebuilding your Slack archive database from raw
  JSONL"); recorded for the post-merge content
  pipeline (#34 narrative or a future blog post),
  not implemented in this change.

## Constitution Alignment

Assessed against the Unbound Force org constitution
and the local hero constitution
(.specify/memory/constitution.md).

### I. Autonomous Collaboration

**Assessment**: PASS

`build` is the artifact bridge between two
independently evolvable halves: ingest (and the raw
JSONL tree it owns) and serve (which reads only the
database). The database is a rebuildable cache,
versioned by `PRAGMA user_version` in `pkg/store` and
populated exclusively through its typed write API, so
writer and reader binaries evolve without runtime
coupling. The raw tree remains the source of truth;
slack.db can be deleted and rebuilt, and the build
records no state that cannot be re-derived from raw
plus the store schema. Build progress is observable
through the build-state sidecar, which is itself
re-derivable.

### II. Composability First

**Assessment**: PASS

`get-out build` is usable alone: point it at a `raw/`
tree and a database path and it rebuilds without
ingest, serve, or network. The trigger forms are
optional composition — the post-ingest hook is a plain
callback, and `--watch` is a loop around the same
incremental function — so standalone and embedded uses
do not impose mandatory dependencies on each other.
Packages added are `pkg/build` and a thin CLI wrapper;
no new external dependencies are introduced beyond
what `pkg/store` already carries (`modernc.org/sqlite`
remains the only SQLite driver, pure Go, no cgo).

### III. Observable Quality

**Assessment**: PASS

Build output is machine-verifiable: the rebuild
acceptance criteria are deterministic (full vs full,
incremental vs full yield identical query results) and
are exercised by tests that assert on the query surface
rather than on file existence. The build-state sidecar
is JSON with per-file fingerprints and a high-water
mark, so staleness is observable without re-reading the
tree. Errors name the failing file and record, with
operation context, and never embed record content.

### IV. Testability

**Assessment**: PASS

Every path is testable in isolation against a
temporary `raw/` tree and a temporary SQLite database
— no Slack, no Chrome, no Ollama, no network, no
archive host. Table-driven tests cover the walker,
full and incremental equivalence, atomic-swap
invariants, trigger debouncing, lock serialization,
and failure handling, runnable with
`go test -race -count=1 ./...`.
