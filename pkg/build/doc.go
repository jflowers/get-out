// Package build rebuilds the Slack archive database (slack.db) from the
// raw JSONL tree. It walks the archive host's raw/ tree —
// raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl day files laid out by
// pkg/rawrecord and written solely by pkg/ingest — deserializes each line
// into a rawrecord.MessageRecord, and populates the SQLite + FTS5 database
// through pkg/store's transactional write API, preserving the store's
// revision semantics (greatest collected_at per (conversation_id, ts)
// wins, file order breaks equal ties) and its determinism (the same input
// order yields identical query results).
//
// The raw tree is the write-once source of truth; the database is a
// rebuildable cache. build is the only writer of slack.db — every reader
// (serve, and the query surface behind it) opens the database read-only
// through store.OpenReadOnly, which never migrates, never writes, and is
// never blocked by a build. Deleting the database and running build again
// reproduces it; no build state exists that cannot be re-derived from the
// raw tree plus the store schema.
//
// The package is a library with no cobra dependency: internal/cli owns
// flag parsing, path validation, and signal wiring, and delegates one
// call into the package; the post-ingest hook calls the same build
// functions as the CLI. It writes no SQL of its own — all persistence
// goes through pkg/store — and adds no dependencies beyond what
// pkg/store already carries.
//
// # Full rebuild
//
// A full rebuild MUST NOT write directly into the live database file. It
// walks every day file under the raw root in deterministic order —
// lexicographic file path, then line order within a file — so equal
// collected_at tie-breaks reproduce identically across builds. The walk
// uses lstat semantics throughout: any symbolic link encountered at any
// depth is skipped unconditionally with a warning, never followed
// regardless of its target, and traversal is additionally bounded to the
// layout's fixed five-level depth. Before reading a day file the walker
// acquires a shared flock(2) lock on it with a bounded wait (default 5s):
// a file still held by a writer at the file level — an in-flight append in
// another process — is skipped for the pass with a warning naming it and
// picked up by the next build, so a line mid-append is never misread as a
// malformed line. Each line is parsed and validated with
// rawrecord.ValidateBytes; per-line validation failures are counted and
// reported as warnings, never build failures — only structural failures
// (an unreadable raw root, an unwritable database directory, lock
// contention on a manual build) fail the command.
//
// The rebuild creates a temporary database (slack.db.building) in the same
// directory as the target — the same filesystem, so the swap is atomic —
// created with mode 0600 before SQLite ever opens it, populates it by
// opening it writable through store.Open and streaming every record
// through PutMessages, PutConversations, and PutUsers, closes it with a
// WAL checkpoint, fsyncs the parent directory, and atomically replaces
// the live database with rename(2), fsyncing the directory again so the
// rename survives a crash. The rename is the only mutation of the live
// path; if the populate phase fails, the temporary file is removed and
// the live database is untouched. Conversations and users are populated
// from record-derived identities, with optional archive-root
// conversations.meta.json / users.meta.json sidecars overriding display
// metadata when present. An empty or missing raw tree produces a valid
// empty database, not an error.
//
// # Incremental builds
//
// Every successful build — full or incremental — writes a build-state
// sidecar at <db>.build.json: JSON holding version, last_build_at
// (RFC 3339 UTC), mode ("full" or "incremental"), and a files map from
// each day file's raw-root-relative path to a fingerprint {mtime, size,
// hash}, where mtime and size are cheap stat gates and hash is the
// SHA-256 of the file's content. The sidecar is written atomically —
// temp file, fsync, rename, directory fsync — with mode 0600.
//
// An incremental build reuses the previous database and reprocesses only
// the day files whose content changed since the last successful build: a
// path absent from the sidecar is new; a file whose mtime or size differ
// is hash-compared so mtime jitter alone does not cause reprocessing; a
// file whose mtime, size, and hash all match is skipped without reading
// its content. A file recorded in the sidecar but deleted from the tree
// never deletes messages — the raw store is additive, and deletions are
// tombstone records. Changed files are applied in place: the live
// database opens writable, each file's records apply as one transactional
// batch, and close checkpoints the WAL — no swap, so the file's inode is
// stable and readers on prior WAL snapshots stay consistent. The sidecar
// is updated only after every changed file succeeds; on partial failure
// it retains its pre-build state so the next build re-attempts the failed
// files. A missing, corrupt, or version-mismatched sidecar — or no prior
// database — falls back to a full rebuild with a warning rather than
// failing.
//
// Over the same raw tree, an incremental build sequence and a single full
// rebuild produce identical query results; both properties are pinned by
// acceptance tests that build twice and compare every query surface.
//
// # Triggers
//
// build is a CLI command first: one pass, exit 0 on success, non-zero on
// failure. Two optional, composable automatic triggers layer on top, and
// neither is required to run a build manually:
//
//   - Post-ingest hook: pkg/ingest exposes an optional callback invoked
//     after a successful batch append changes the raw tree. The callback
//     is debounced — bursty batches within the window (default 30s,
//     configurable) coalesce into one incremental build — and
//     starvation-bounded, so a pending build fires within ten times the
//     window of the first coalesced batch no matter how continuous the
//     ingest traffic is. When the callback is not configured, ingest is
//     unchanged.
//
//   - Watch timer: build --watch runs incremental builds on a fixed
//     interval (default 5m, minimum 10s) until interrupted. The first
//     build runs immediately; SIGINT/SIGTERM cancels any in-flight build
//     — awaiting the current per-file transaction so it commits or rolls
//     back as a whole, bounded at 10 seconds with a forced rollback —
//     closes the store through its checkpoint path, releases the lock,
//     and exits 0.
//
// # Locking
//
// Every build pass — full, incremental, hook-triggered, or
// watch-iterated — acquires an exclusive advisory lock at <db>.lock
// before any write, using the kernel's atomic primitive (flock(2)
// LOCK_EX) with non-blocking acquisition and bounded retry (default 5s).
// Mutual exclusion relies solely on the kernel lock — released by close
// and automatically when the holder process dies — so the lock file is
// never unlinked to acquire it; the holder writes its PID into the file
// (created 0600) as timeout diagnostics only, never to decide
// acquisition. A manual build that times out fails fast; a watch
// iteration logs a warning and continues; a debounced hook build re-arms
// its window so the pending build is retried. The lock is build-vs-build
// only: read-only opens never acquire it, so serve is never blocked by a
// build in any mode.
//
// # Test fixture
//
// The package exports a shared test fixture — Fixture, NewFixture, and
// NewSeededFixture — that seeds a temporary raw/ tree with valid
// MessageRecord JSONL day files (constructed and validated through
// pkg/rawrecord) and a separate temporary target directory for the
// database. It is the backbone of this package's own tests and of the
// internal/cli build tests, following the exported test-double pattern
// pkg/collector established. Test files wrap its error-returning API
// with t.Fatalf helpers so goroutine-driven tests can report failures
// without calling FailNow off the test goroutine.
package build
