<!--
  [P] marks tasks eligible for parallel execution.
  Add [P] when a task: (a) touches different files from
  other [P] tasks in the group, (b) has no dependency on
  prior tasks in the group, (c) can safely execute
  without ordering constraints.
  Do NOT add [P] when tasks modify the same file —
  parallel workers will cause merge conflicts.
  Tasks without [P] run sequentially first, then [P]
  tasks run in parallel.
-->

## 1. Package foundation and walker

- [x] 1.1 Create `pkg/build/` with `doc.go` —
  package GoDoc for the build layer: the temp-DB +
  swap full rebuild, the fingerprint sidecar for
  incremental builds, the debounced hook and watch
  timer triggers, and the build-vs-build file lock
  that never blocks readers — and a shared test
  fixture helper that seeds a temporary `raw/` tree
  (team/conversation/day files via `pkg/rawrecord`)
  and a temporary target directory for the database,
  reusable by every phase below
- [x] 1.2 [P] Implement the raw-tree walker in
  `pkg/build/walk.go` with tests in `walk_test.go` —
  discover `raw/{team}/{conversation}/{yyyy}/{mm}/
  {dd}.jsonl` under a given raw root in lexicographic
  order; read each file line-by-line, validate with
  `rawrecord.ValidateBytes`, emit valid
  `MessageRecord`s in stable order, count and warn on
  malformed lines to stderr without aborting (first
  10 per-file warnings, then per-file and build-wide
  summary counts); skip
  symlinks with `lstat` semantics — the skip is
  unconditional: never follow any link regardless of
  target, with traversal
  bounded to the layout depth; cover
  empty tree, missing raw root, malformed lines,
  symlink skipping (escaping, internal, directory
  and day-file links), and
  deterministic ordering
- [x] 1.3 [P] Implement path and permission helpers in
  `pkg/build/paths.go` with tests in `paths_test.go` —
  resolve defaults for `--raw-root` and `--db` from
  `pkg/config`'s archive-root resolution (flag >
  config > env > default `~/.get-out`), validate
  every path against the canonical traversal guard
  per build-full-rebuild FR-006 — `filepath.Abs`,
  then `filepath.EvalSymlinks` on the longest
  existing prefix, then resolved-path prefix
  containment against the archive root, rejecting
  `..`-containing, absolute-path, and
  symlink-target escapes before any I/O — create
  parent directories
  `0700`, and expose permission constants `0600`/`0700`
  without literals (SC-005); tests for traversal
  rejection (including absolute-path escape and
  symlink-target escape), default resolution, and
  parent creation

## 2. Full rebuild — temp-DB and atomic swap

- [x] 2.1 Implement the full-rebuild core in
  `pkg/build/full.go` with tests in `full_test.go` —
  create a temp database `slack.db.building` in the
  target directory, verifying before populate that
  the target's parent directory and the
  temp-creation directory share a `stat(2)` device
  (error naming both paths on mismatch, per
  build-full-rebuild FR-004), open with
  `Store.Open`, stream walker records into
  transactional batches (`PutMessages` /
  `PutConversations` / `PutUsers`) preserving file
  order for revision tie-breaks, close with WAL
  checkpoint, fsync the parent directory, `rename(2)`
  onto `slack.db`, fsync again; on failure remove
  the temp file and leave the live DB untouched;
  tests for populate-and-swap, failure cleanup, empty
  tree → valid empty DB, the temp file living
  beside the target, and device-mismatch rejection
  (injectable stat returning distinct devices)
- [x] 2.2 Implement conversation/user metadata
  resolution in `pkg/build/metadata.go` with tests in
  `metadata_test.go` — derive `conversations` and
  `users` rows from record identities
  (`team_id`/`conversation_id`/`user_id`), merge
  optional archive-root `conversations.meta.json` /
  `users.meta.json` sidecar overrides when present per
  build-full-rebuild FR-009 (never reading
  collector-scope config; present sidecars validated
  — canonical resolution to a regular non-symlink
  file under the archive root, 1 MiB cap, JSON
  object-of-strings shape, present-but-invalid →
  non-zero exit naming the file), and apply via
  `PutConversations` / `PutUsers`; tests for both
  FR-009 scenarios — sidecar absent (record-derived
  rows only, build succeeds) and sidecar override
  (a sidecar naming `C01` as `#general` wins over the
  record-derived row) — plus rejection of a
  symlinked sidecar, an oversized sidecar, and
  malformed JSON
- [x] 2.3 [P] Add the rebuild-determinism acceptance
  test in `pkg/build/rebuild_test.go` — build the
  same `raw/` fixture twice after deleting
  `slack.db` and its sidecar, then assert that every
  query surface (search with each filter, thread,
  day context with reply counts, user, listing)
  returns identical rows in identical order, plus the
  atomic-swap invariant (reader sees old data during
  populate, new data after rename)
- [x] 2.4 [P] Implement the file-lock primitive in
  `pkg/build/lock.go` with tests in `lock_test.go` —
  exclusive advisory lock at `<db>.lock` via
  `flock(2)` `LOCK_EX` acquired non-blocking with
  bounded retry (5s default timeout), the lock file
  created `0600` with the holder PID written as
  diagnostics only (never used to decide acquisition,
  never unlinked to acquire — the kernel releases the
  lock on holder death), release on close; build-
  vs-build only — `Store.OpenReadOnly` never acquires
  it; tests for acquire/release, timeout against a
  live holder, kernel release after holder death
  (helper process exits holding the lock), and that
  readers are not blocked

## 3. Incremental builds — sidecar and change detection

- [x] 3.1 Implement the build-state sidecar in
  `pkg/build/state.go` with tests in `state_test.go` —
  JSON `slack.db.build.json` (`version`, `last_build
  _at`, `mode`, `files: {relPath: {mtime, size,
  hash}}`) written atomically with full durability
  (temp + rename with the temp fsynced before and
  the parent directory fsynced after, per
  build-full-rebuild FR-004's swap discipline,
  `0600`) after every successful build; read with
  corruption fallback (missing/unreadable/invalid
  version → treated as absent with a stderr warning);
  tests for write+read, atomic replace, permission,
  and corruption fallback
- [x] 3.2 Implement fingerprinting and change
  detection in `pkg/build/fingerprint.go` with tests
  in `fingerprint_test.go` — fingerprint each day file
  (`stat` mtime/size, SHA-256 on demand), compare
  current tree against sidecar: absent path → new,
  mtime/size mismatch → hash-gate, all match → skip;
  deleted files do not remove messages; tests for
  jitter (mtime changed, hash matches → unchanged),
  new file, changed content, and deleted file
  retention
- [x] 3.3 Implement the incremental apply path in
  `pkg/build/incremental.go` with tests in
  `incremental_test.go` — fall back to full rebuild
  when no prior DB/sidecar, otherwise open live DB
  writable, apply only changed files batch by batch
  preserving revision semantics (greatest
  `collected_at` wins), checkpoint WAL on close, and
  update sidecar only after all changed files succeed
  (partial failure leaves sidecar at pre-build);
  tests for changed-only apply, fallback, and partial-
  failure sidecar invariant
- [x] 3.4 Add the incremental-full equivalence
  acceptance test in `pkg/build/equivalence_test.go` —
  build fixture `R` via full rebuild into `D_full`,
  build subset `R0` full then incremental with
  `R \\ R0` into `D_incr`, and assert every query
  surface is identical between `D_full` and `D_incr`;
  include edit and tombstone revisions across the
  two phases

## 4. Triggers — post-ingest hook and watch timer

- [x] 4.1 Add the optional post-ingest callback to
  `pkg/ingest` in `pkg/ingest/build_hook.go` with
  tests in `build_hook_test.go` — new `Options`
  field `OnBatch func()` (nil by default, zero
  behavior change), invoked after a successful batch
  that accepted or deduplicated at least one record;
  debounce helper in `pkg/build/trigger.go` (window
  default 30s, coalesces bursts into one incremental
  build against the same archive root); tests for
  hook invoked, debounce coalescing, nil hook no-op,
  deduplicate-only batches still triggering,
  max-wait firing under continuous batches (the
  starvation bound), hook-build lock timeout
  (warning + re-arm, ingest unaffected), and
  debounce floor validation (below 1s rejected)
- [x] 4.2 Implement the watch timer in
  `pkg/build/watch.go` with tests in
  `watch_test.go` — `RunWatch(ctx, opts)` running
  incremental builds on a fixed interval (default 5m,
  `--watch-interval` min 10s, Go duration string),
  first build immediately, each iteration holding the
  file lock, exiting 0 on SIGINT/SIGTERM with the
  in-flight per-file transaction awaited
  (commit-or-rollback as a whole, store closed
  through its checkpoint path, bounded at 10s with
  forced rollback, a warning naming the timed-out
  file, and exit 0 on timeout) before lock release;
  watch-iteration lock contention logs a
  warning and continues rather than exiting; tests
  for interval validation, immediate first build,
  periodic firing, SIGINT exit (in-flight batch not
  partially applied), stuck-transaction SIGINT
  timeout (forced rollback, warning, exit 0), and
  lock-contention warning
- [x] 4.3 Wire `internal/cli/build.go` and
  `internal/cli/ingest.go` with tests — `get-out
  build [--raw-root --db --incremental --watch
  --watch-interval --build-debounce]` and the `get-
  out ingest --build --build-debounce` flag wiring
  that connects the ingest callback to the debounced
  incremental build; flag defaults via `pkg/config`,
  the canonical traversal guards from 1.3 (Abs +
  EvalSymlinks on the longest existing prefix,
  resolved-path prefix containment against the
  archive root, per build-full-rebuild FR-006), and
  error context naming the
  failing file or operation; exit-code contract (0
  on success, non-zero on structural failure,
  warnings for per-line rejections); thin CLI (flag
  parsing + signal wiring, all behavior in the
  packages); `config/settings.json.example` gains a
  commented `build` section documenting
  `debounceInterval` and `lockTimeout` with their
  defaults and minimums

## 5. Verification and alignment

- [x] 5.1 Convention-pack and GoDoc sweep over
  `pkg/build` and the CLI — `gofmt`/`goimports`
  clean with three import groups (CS-001/CS-002);
  GoDoc on every exported symbol starting with the
  identifier (CS-004, DR-001); errors wrapped with
  operation context via `fmt.Errorf` (CS-006); no
  mutable package-level state (CS-007); permission
  constants not literals (SC-005); tests named
  `TestXxx_Description` (TC-003), table-driven where
  inputs vary (TC-006), asserting specific values
  (TC-009), with no inter-test ordering (TC-010)
- [x] 5.2 CI parity gate — replicate the exact checks
  from `.github/workflows/ci.yml` locally: `go mod
  download`, `go build -v ./...`, `go vet ./...`,
  `go test -race -v -count=1 -coverprofile=
  coverage.out ./...`, plus `CGO_ENABLED=0 go build
  ./...` proving no cgo (the `modernc.org/sqlite`
  driver stays pure Go), and `govulncheck ./...`
  confirming no known vulns in the pinned driver
  tree; every check must pass before review
- [x] 5.3 Verify constitution alignment against the
  proposal's assessments — I Autonomous Collaboration
  (build as artifact bridge between ingest/raw and
  serve/DB, versioned and rebuildable, no runtime
  coupling); II Composability First (`get-out build`
  usable alone, triggers are optional composition,
  no new external deps); III Observable Quality
  (deterministic rebuild + incremental equivalence,
  build-state sidecar, error context, no silent
  corruption); IV Testability (entire suite green
  under `go test -race -count=1 ./...` with no
  Slack, Chrome, Ollama, or archive host); fix or
  report any gap
- [x] 5.4 Update user-facing documentation — add the
  `get-out build` usage, flags (`--raw-root --db
  --incremental --watch --watch-interval`), exit-code
  contract, and trigger notes (debounced post-ingest
  hook, watch timer) to README.md; in AGENTS.md add
  the `pkg/build/` Project Structure entry, a
  `get-out build` run example under ## Commands, a
  Recent Changes bullet for this feature, and the
  Active Technologies line for `pkg/build` (Go 1.25,
  modernc.org/sqlite via `pkg/store`, no new external
  deps); verify the documented examples match the
  implemented flag defaults (Constitution IX — docs
  ship with the change, not in #34)

## Parallelization notes

- Within phase 1: 1.2 (`walk.go` + `walk_test.go`)
  and 1.3 (`paths.go` + `paths_test.go`) touch
  different files and depend only on the 1.1
  backbone (doc.go + shared fixture) that runs
  sequentially first — both marked [P]
- Within phase 2: 2.1 (full-rebuild core) and 2.2
  (`metadata.go`, which integrates metadata
  resolution into the core's populate path) run
  sequentially first; then 2.3 (`rebuild_test.go`)
  and 2.4 (`lock.go` + `lock_test.go`) — different
  files, dependent only on the 2.1 core — run in
  parallel, both marked [P]; file order matches
  execution order, so unmarked tasks precede [P]
  tasks per MP-017
- Phase 3 stays sequential: 3.1 → 3.2 → 3.3 → 3.4 is
  a dependency chain (sidecar → fingerprints →
  apply → equivalence)
- Phase 4 stays sequential: 4.3 (CLI wiring) depends
  on both 4.1 and 4.2, and unmarked tasks run before
  [P] tasks, so no [P] tail is possible
- Phase 5 stays sequential: the 5.1 sweep must land
  before the 5.2 CI parity gate runs
