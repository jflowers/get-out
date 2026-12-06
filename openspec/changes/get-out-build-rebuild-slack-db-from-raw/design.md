## Context

get-out v2 (epic #18) Phase 1 is two changes:
#28 (`pkg/store`, now on main) defines the SQLite
+ FTS5 schema, the transactional write API with
revision resolution, and the allowlist-gated read
surface; this change (#29, `get-out build`) walks
the archive host's `raw/` tree and populates
`slack.db` through that API. The raw record contract
(#21) is settled: `MessageRecord` with identity
fields, post-redaction `text`, redaction block,
Slack metadata, provenance, `content_sha256`, and
append-only revision semantics — greatest
`collected_at` per `(conversation_id, ts)` wins,
file order breaks ties. The ingest receiver (#24)
is the sole writer to `raw/` under per-file locks,
writing day-bucketed JSONL to
`raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`
per `pkg/rawrecord.RecordPath`.

Today `pkg/store` exists but no database is ever
built. `serve` (#30-#32) will open `slack.db`
read-only, so `build` is the only writer.

## Goals / Non-Goals

### Goals

- Full rebuild that walks `raw/`, builds a temp DB,
  and atomically swaps it into `slack.db` without
  disturbing readers
- Incremental builds that reprocess only changed day
  files, tracked via a build-state sidecar, and
  produce identical results to full rebuilds
- Trigger wiring: manual CLI, debounced post-ingest
  hook, and `--watch` timer, serialized by a file
  lock and coexisting with read-only `serve`
- Preserve the store's determinism and revision
  semantics end-to-end (deleting and rebuilding
  yields identical query results)

### Non-Goals

- Ingest transport negotiation or raw/ replication
  (owned by #24; `build` reads whatever `raw/` holds)
- MCP server, tool surface, or name resolution
  (owned by #30-#32; they read through the `View`)
- Markdown rendering, embeddings, Dewey (#33
  optional, later)
- Archive replication, backup, or remote sync
- Schema evolution or migrations (schema v1 is
  settled in #28; `build` populates it)

## Decisions

Constitution alignment is assessed in the proposal;
the decisions below note where they lean on it.

### 1. New package `pkg/build` with a thin CLI wrapper

All walk, deserialize, batch, state, and trigger
logic lives in `pkg/build` as a library with no
cobra dependency; `internal/cli/build.go` owns flag
parsing and signal wiring and delegates one call
into the package. This keeps `pkg/build` testable
against a temp `raw/` tree and temp DBs with no CLI
involvement (Testability, Composability First), and
lets the ingest hook call the same incremental
function as the CLI (Autonomous Collaboration: the
typed build function is the artifact both triggers
share).

No new external dependencies are added. The SQLite
driver (`modernc.org/sqlite`) is already on `go.mod`
via #28; `pkg/build` imports only `pkg/store`,
`pkg/rawrecord`, and stdlib.

### 2. Temp-DB + `rename(2)` for full rebuild

Full rebuilds MUST NOT mutate the live database
file. The build creates `slack.db.building` in the
same directory (same filesystem, so `rename` is
atomic), opens it with `store.Open` (pre-create
`0600`, set `WAL`, run migrations), streams every
day file's records through `PutMessages` /
`PutConversations` / `PutUsers` in stable order,
closes with `WAL` checkpoint, fsyncs the parent
directory, then `rename(2)` onto `slack.db` and
fsyncs again. Readers that opened before the swap
retain a consistent WAL snapshot; readers opening
after see new data. If populate fails, the temp file
is removed and the live DB is untouched. This
mirrors `store`'s own close-time checkpoint contract
and satisfies the "never half-built" acceptance.

Rejected: writing in place and checkpointing — would
expose partial rows to readers during the populate.

### 3. Build-state sidecar for incremental builds

`slack.db.build.json` beside the database holds
`{version: 1, last_build_at, mode, files: {relPath:
{mtime, size, hash}}}` where each fingerprint's
mtime/size are cheap `stat(2)` gates and `hash` is
SHA-256 of content. Written atomically
(temp + rename, `0600`, fsynced) after every
successful build (full or incremental). Incremental
detection: path absent → new; mtime/size differ →
hash-compare (mtime jitter guard); all three match →
skip (no file read). Deleted files (sidecar entry
but no file) do not delete messages — raw is
additive; deletions are tombstone records with
`deleted: true` whose revision semantics already
handle it.

Corrupt or missing sidecar falls back to full
rebuild with a stderr warning rather than failing.

Rejected: offset tracking via `collector-state.json`
— that file tracks collect cursors on M1, not
archive-host file state, and couples two machines'
concerns.

### 4. Incremental apply is in-place with WAL

Incremental builds open the live database writable
with `Store.Open`, apply changed files batch by
batch, and close with checkpoint — no swap. This
preserves inode stability and relies on SQLite WAL
snapshot isolation for reader consistency (a reader
on a prior snapshot stays consistent until it
reopens). The sidecar is updated only after all
changed files succeed; partial failure leaves the
sidecar at its pre-build state so the next build
re-tries the failed files.

### 5. Trigger: debounced hook + watch timer

Both automatic triggers are specified here so #30
does not revisit them.

- **Post-ingest hook**: `pkg/ingest.Options` gains an
  optional `OnBatch func()` callback. `get-out
  ingest` wires it to a debouncer (default 30s
  window, configurable) that coalesces bursty batches
  into one `build --incremental` against the same
  archive root. The debounce is starvation-bounded —
  a pending build fires within ten times the window
  (5m at the default) of the first coalesced batch,
  so continuous ingest cannot postpone builds
  forever. When the callback is nil, ingest is
  unchanged — zero behavior change for standalone use.
- **Watch timer**: `get-out build --watch` runs
  incremental builds on a fixed interval (default 5m,
  `--watch-interval` min 10s) until SIGINT/SIGTERM,
  firing the first build immediately. Each iteration
  is an incremental pass (with full fallback).

Either trigger may be enabled; neither is required.
Both respect the file lock.

### 6. File lock serializes builds, not readers

Every build pass acquires an exclusive advisory lock
at `slack.db.lock` via the kernel's atomic primitive
(`flock(2)` `LOCK_EX`, non-blocking with bounded
retry, 5s timeout). Mutual exclusion relies solely on
the kernel lock — released by `close(2)` and by the
kernel on holder death — so the acquire path never
unlinks the lock file (a PID-file unlink-reclaim
protocol has a TOCTOU race where two contenders both
recreate the lock and enter the write path, and PID
recycling defeats liveness checks). The holder writes
its PID into the lock file (`0600`) as diagnostics
for timeout errors only.
Manual builds fail fast on timeout; watch iterations
log a warning and continue to the next interval;
debounced hook builds log a warning and re-arm the
window so the pending build is retried — lock
contention never fails the ingest process. The
lock is build-vs-build only — `Store.OpenReadOnly`
never acquires it, so `serve` is never blocked.

### 7. Ordering, batching, and error tolerance

Files are walked in lexicographic path order;
records within each file are in file order. The
walk never follows symbolic links: any link
encountered at any depth — team, conversation,
year, month, or day directory, or a day file,
pointing inside or outside the raw root — is
skipped with a warning (`lstat` semantics),
unconditionally; the layout's fixed five-level
depth is a defense-in-depth bound, not the primary
cycle guard. Before reading each day file the
walker takes a shared per-file lock — the same
lock ingest holds while appending (#24) — with a
bounded wait; on timeout the file is skipped for
this pass with a warning and picked up by the next
build, so a mid-append read never misclassifies a
torn line as a malformed-line warning. All
records are batched by day file and applied via the
store's transactional API so revision resolution
(greatest `collected_at` wins, file order breaks
equal ties) reproduces identically. Per-line
validation failures are warnings, not build failures;
only structural failures (unreadable raw root,
unwritable DB directory, lock timeout on manual
build) fail the command.

### 8. Conversation and user metadata: record-derived
with optional sidecar overrides

`conversations` and `users` rows are derived from the
records themselves (`team_id`, `conversation_id`,
`user_id`), which are always present. Optional
sidecar files `conversations.meta.json` and
`users.meta.json` under the archive root (maintained
by the collector or by manual curation) override
display metadata for the ids they name; the
`.meta.json` suffix distinguishes them from the
collector-scope `~/.get-out/conversations.json`
config on the laptop, which the build never reads.
Present sidecars are validated like every other path
input: canonical resolution to a regular non-symlink
file under the archive root, a 1 MiB size cap, and a
JSON object-of-strings shape; present-but-invalid
fails the build loudly, while absence never does.
Absent sidecars never fail the
build — record-derived identities alone populate the
tables. Overrides are resolved once per build and
applied through `PutConversations` / `PutUsers`
alongside the record-derived rows, keeping the write
path uniform.

## Risks / Trade-offs

- **WAL snapshot retention**: incremental builds
  hold a writable handle for the duration of the
  apply, so a long apply with many files retains WAL
  history. Mitigation: batch per file and checkpoint
  on close; typical archive increments are a handful
  of day files, not the whole tree.

- **mtime jitter**: networked filesystems and backup
  tools can bump mtime without changing content.
  Mitigation: hash-on-mismatch gate so jitter does
  not cause reprocessing; cost is one SHA-256 per
  candidate file, not per record.

- **Watch + hook lock contention**: both triggers
  targeting the same target contend on one lock.
  Mitigation: bounded timeout, warning-not-failure for
  watch iterations, and coalescing so the next
  interval picks up missed work.

- **No schema evolution in this change**: if schema
  v2 lands later, `build` will need to handle it
  (likely by detecting v2 and falling back to full
  rebuild). Tracked as a non-goal; the sidecar's
  `version` field leaves room for a future build
  format bump.

- **Atomic swap requires same-filesystem temp**: the
  temp DB must live beside the live DB so `rename` is
  atomic. If the archive root spans filesystems, the
  build validates that the temp directory is on the
  same device and fails with a clear error otherwise.
