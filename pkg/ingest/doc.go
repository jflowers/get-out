// Package ingest implements the append-only HTTP ingest receiver of the
// get-out v2 collector-to-archive pipeline: an HTTP server, launched as
// get-out ingest and bound exclusively to the loopback interface
// (127.0.0.1), that is the sole writer to the raw/ JSONL tree on the
// archive host (issue #24, epic #18). A collector running on a separate
// host reaches the receiver through an SSH tunnel that forwards a
// remote port to 127.0.0.1; no port is exposed on the LAN, and a
// configured listen address whose host is not 127.0.0.1 is rejected at
// startup with an error (FR-001).
//
// The raw tree the receiver appends to is the source of truth of the
// entire v2 pipeline — SQLite and every downstream consumer are
// rebuildable from it — which is why the write path is strictly
// append-only: day files are opened with O_APPEND, each record is
// written as one \n-terminated line in a single write, and the file is
// fsync'd before the response reports acceptance. Existing lines are
// never modified, reordered, or removed; a day file only grows
// (FR-012).
//
// # HTTP surface
//
// POST /ingest accepts a batch whose body is exactly one JSON value, an
// array of record objects (FR-002). The body is bounded — 10 MiB by
// default, configurable via --max-request-bytes — and an oversized body
// is rejected with 413 before any record is decoded or written
// (FR-013). Content-Type is advisory: the body is always attempted as
// JSON. The array is processed in request order, and the response
// reports accepted, duplicate, and rejected counts whose sum equals the
// array length, plus a per-record errors array indexing every duplicate
// and rejected record (FR-011). Partial success is not an HTTP error: a
// fully rejected or fully duplicate batch still returns 200.
//
// GET /healthz reports liveness without authentication and exposes no
// record contents (FR-017); it exists to support get-out doctor and
// external health checks. GET /metrics, when enabled, exposes
// Prometheus text counters for batches and accepted, duplicate, and
// rejected records (FR-018, optional).
//
// # Write path
//
// Every element of the batch travels the same pipeline, in array order:
//
//  1. Validation — the element's raw JSON bytes are checked with
//     rawrecord.ValidateBytes, which accepts only complete
//     schema_version 1 records; a failure rejects the record before any
//     disk access (FR-003).
//  2. Classifier guard — a record with redaction.redacted false must
//     prove the classifier ran: a non-empty classifier, an RFC 3339
//     classified_at, and empty categories. The guard is the bug-catch
//     that keeps an unfiltered collector from silently archiving
//     sensitive text (FR-004); redacted records skip it.
//  3. Path derivation — the destination is rawrecord.RecordPath's
//     raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl, bucketed from
//     the record's own ts by DayBucket in UTC. The receiver never
//     constructs paths by string concatenation outside that helper, so
//     an identifier failing ^[A-Z0-9]+$ is rejected and no write can
//     escape the raw/ tree (FR-005).
//  4. Dedup — rawrecord.DedupKey (conversation_id, ts, content_sha256)
//     is checked against the target day file's existing valid lines —
//     a torn final line is skipped, so it cannot mask a duplicate — and
//     against keys already accepted in this batch. A hit counts as
//     duplicate and writes nothing, which is what makes collector
//     retries safe (FR-010).
//  5. Append — the record's line is appended with O_APPEND in a single
//     write and fsync'd once per day file per request, under a
//     per-day-file lock held across the dedup scan, append, and fsync,
//     so concurrent writers to the same file serialize while writers to
//     disjoint files proceed in parallel (FR-007, FR-008, FR-009).
//
// Directories are created with rawrecord.DirPerm (0700) and day files
// with rawrecord.FilePerm (0600), and existing modes are never lowered
// (FR-006). A durable-write failure — disk full, fsync error — fails
// the request with 500 and per-file durable progress, never claiming
// acceptance for records that were not fsync'd. Files completed before
// the failure keep their records — append-only means no rollback — and
// a retried batch is safe because already-durable records return as
// duplicates (FR-008).
//
// # Consumed contract
//
// The record contract is owned by pkg/rawrecord (issue #21):
// MessageRecord, ValidateBytes, RecordPath and DayBucket, DedupKey,
// FilePerm and DirPerm, and the torn-write rules. This package consumes
// that contract and MUST NOT redefine it. The one wire decision owned
// here is the batch envelope — a bare JSON array of record objects —
// frozen as the v1 contract with the future collector: because a bare
// array cannot carry additive envelope fields, any envelope evolution
// is a breaking change requiring a new schema_version and
// receiver-side negotiation, never a silent extension of the array
// form.
//
// # Untrusted input
//
// All record content is untrusted data (FR-014). No field is executed,
// interpreted, or shell-expanded, and no field is used to construct
// shell commands, SQL, or template directives. Path derivation is
// symlink-safe: the archive root is resolved once at startup via
// filepath.Abs and filepath.EvalSymlinks to an absolute, symlink-free
// path, and every component of a derived write path is checked with
// Lstat before any directory creation or file open, so a symlink
// planted anywhere under raw/ cannot redirect a write outside the
// archive root — the record is rejected instead. Error reasons and logs
// carry only counts, array indices, schema JSON Pointers, error codes,
// and dedup-key components, never record text or raw JSON, because log
// files do not carry the 0600 permission guarantee of the archive.
//
// # Lifecycle and testability
//
// Run starts the server from an Options struct after startup
// validation: the listen host must be 127.0.0.1, and the archive root
// must resolve to an absolute, symlink-free, writable path (FR-001,
// FR-015). On startup the receiver logs its listening address and
// archive root at info level (FR-016). Every connection is bounded by
// FR-020 timeouts — ReadHeaderTimeout 10s, ReadTimeout 30s,
// WriteTimeout 30s, IdleTimeout 120s — so a slow or hanging client
// cannot pin handler goroutines or file descriptors; zero-valued
// timeout fields fall back to these defaults rather than shipping
// unbounded. On SIGINT or SIGTERM the receiver stops accepting new
// connections and drains in-flight POST handlers through their
// write+fsync+unlock sequence before exiting (FR-016).
//
// The business logic lives in this package, not in the command layer:
// internal/cli/ingest.go is a thin cobra wrapper that parses flags and
// delegates to Run (FR-019), following the Go convention pack's
// Options/Run pattern. Options carries the listen address, archive
// root, request limit, timeouts, and optional Listener, Stdout, and
// Stderr seams, so the receiver is testable without opening a real
// listener — tests inject a listener on 127.0.0.1:0 and cancel the
// context to simulate SIGTERM.
//
// The authoritative requirements live in the ingest-append-only-receiver
// feature spec (specs/006-ingest-append-only-receiver, issue #24); the
// record contract it consumes is raw-jsonl-record-schema (issue #21).
package ingest
