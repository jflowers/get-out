// Package store implements the SQLite + FTS5 persistence layer of
// the get-out v2 collector-to-archive pipeline: a rebuildable cache
// of Slack messages built from the raw JSONL tree, and the
// allowlist-gated query surface that the read-only MCP server
// composes its tools over.
//
// The store runs on modernc.org/sqlite, a pure-Go SQLite driver
// with FTS5 compiled in. It requires no cgo, so the project's
// single-binary, cross-compiling build contract is preserved and
// the archive host needs no C toolchain. The driver is pinned to a
// specific released version in go.mod, fixing the module and its
// transitive pure-Go dependencies for reproducible builds.
//
// # Store and View
//
// Capabilities are split in two, and the split is structural. A
// Store owns the database lifecycle — open, migrate, close — and
// the transactional write path: PutMessages, PutConversations, and
// PutUsers each apply their whole batch in one transaction,
// all-or-nothing, so a failing record aborts the batch and
// persists nothing. Message revisions resolve at write time: an
// incoming record replaces the stored row for its
// (conversation_id, ts) if and only if its collected_at is greater
// than or equal to the stored record's, the greater-or-equal
// comparison reproducing the rawrecord contract's file-order
// tie-break. Tombstones are ordinary revisions — stored as row
// state with their collected_at, and excluded from every read.
//
// A View owns every read. Views are constructed only through
// Store.View with an explicit allowlist of conversation IDs; the
// Store itself MUST NOT expose a method that returns message or
// conversation content, so there is no ungated query path to
// forget. Views fail closed. An empty allowlist is valid and means
// nothing is authorized: every read succeeds with zero rows. A
// conversation outside the allowlist is indistinguishable from one
// that does not exist — no rows, no error, no response naming the
// conversation. Every identifier, allowlist members and query
// filters alike, is validated against ^[A-Z0-9]+$ before any SQL
// runs; every value a query carries reaches SQL as a bound
// parameter, never string interpolation; and agent-supplied search
// terms are FTS5-phrase-quoted, so operators, wildcards, and
// unbalanced quotes are inert.
//
// # Schema versioning
//
// The schema carries its version in PRAGMA user_version. Opening a
// database for writing creates the schema if absent and applies
// pending migrations idempotently in order; reopening an
// already-current database applies nothing and preserves data.
// Opening read-only MUST NOT migrate and MUST refuse a database
// newer than the binary knows, so a reader never serves a schema it
// does not understand. An older database is valid: schema versions
// grow by adding optional features, so a database that predates a
// migration opens and serves everything it has, and the feature the
// missing tables would back surfaces per-query — the embeddings
// store reports its absent table as ErrNoSuchTable, which the
// serving path degrades per FR-011 — rather than failing the open.
// Creating the FTS5 virtual table doubles as the
// driver's FTS5 availability check: a driver without FTS5 fails
// migration loudly rather than silently degrading to unindexed
// search.
//
// Schema v1 keeps top-level messages and thread replies in one
// flat messages table, told apart by a nullable thread_ts and
// unique on (conversation_id, ts), with no enforced foreign key to
// conversations, so rebuilds are order-insensitive and messages
// can be stored before or without conversation metadata.
// Timestamps are Slack's canonical seconds.microseconds text, in
// which lexicographic order is chronological order and UTC day
// scoping derives from the integer-seconds prefix. An
// external-content FTS5 table over message text, keyed to the
// messages rowid and synchronized by triggers on every write path,
// keeps the full-text index from drifting from the rows.
//
// # Source of truth
//
// The raw JSONL tree (the rawrecord contract) is the source of
// truth; this database is a rebuildable cache over it, living on
// the same host. The complete raw message blob is therefore never
// duplicated into the database: queryable fields are real columns,
// richer Slack metadata — reactions, files, attachments, edited —
// rides as JSON-encoded columns, and anything the columns lose is
// recoverable by rebuilding from the raw tree. Every message row
// carries its provenance (collected_at, collector_host,
// content_sha256) linking it to the raw record it was built from,
// and every query orders by explicit columns, so identical data
// yields identical results: deleting the database and rebuilding
// reproduces the same query result set.
//
// # File permissions and WAL discipline
//
// The database holds the same class of owner-only data as the raw
// JSONL tree and follows the same discipline (constitution VI,
// method b): the database file is created with mode 0600,
// pre-created before the first open so SQLite's umask default
// never applies, and parent directories with mode 0700.
// Enforcement is not creation-only — a writable open verifies and
// tightens the mode of a pre-existing database file, and of the
// WAL and shared-memory sidecar files, to 0600 whenever more
// permissive. Writable stores run with WAL journaling so builds
// write while readers query; closing a writable store checkpoints
// the WAL so a later read-only open needs no write access and no
// recovery, and checkpoint failures are returned to the caller,
// never swallowed. A read-only open of a database that requires
// WAL recovery fails with a clear error rather than serving stale
// content. Paths are validated before open — an empty path, or one
// whose filepath.Clean form still contains a .. element, is
// rejected — and all derived paths are constructed with
// filepath.Join.
//
// The authoritative requirements live in the store-schema,
// store-access, and store-queries capability specs (OpenSpec
// change sqlite-fts5-schema-and-queries, issue #28).
package store
