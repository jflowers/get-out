# Data Model: Ingest Append-Only Receiver

**Feature**: `006-ingest-append-only-receiver` | **Date**: 2026-12-04

The record contract (`MessageRecord`, validation, path layout, dedup key, perms) is owned by `pkg/rawrecord` and MUST NOT be redefined here. This document defines the ingest-layer entities that wrap that contract.

---

## 1. Batch Envelope

The POST body for `POST /ingest`.

- **Shape**: A single JSON value that MUST be an array. Each element is a record object (wire form of `MessageRecord` — 18 keys, `schema_version: 1`).
- **Wire type**: `[]json.RawMessage` decoded from the request body (one value, no trailing data).
- **Order**: Array index defines processing order and per-record error indexing.
- **Empty cases**:
  - Empty body (0 bytes, no JSON) → HTTP 400 (no envelope).
  - `[]` → HTTP 200 with `accepted:0, duplicate:0, rejected:0`.
- **Content-Type**: Ignored for rejection; body is always attempted as JSON.
- **Size**: Bounded by `MaxRequestBytes` (default 10 MiB) before decode; exceeding returns 413.

**Validation**: Envelope-level errors (non-array, trailing data, invalid JSON) are HTTP-level — no per-record accounting. A well-formed array always produces an `IngestResponse` with `accepted+duplicate+rejected == len(envelope)`.

---

## 2. Ingest Response

Returned as `200` JSON for well-formed batches (including partial success where some records are rejected).

```go
// IngestResponse is the JSON body of POST /ingest for a well-formed envelope.
type IngestResponse struct {
    Accepted  int           `json:"accepted"`
    Duplicate int           `json:"duplicate"`
    Rejected  int           `json:"rejected"`
    Errors    []RecordError `json:"errors"` // [] when none, never null
}

// RecordError describes the outcome of one rejected or duplicate record.
type RecordError struct {
    Index  int    `json:"index"`  // position in the POST array
    Reason string `json:"reason"` // human-readable; includes classifier guard reason
    Code   string `json:"code,omitempty"` // "duplicate" | "validation" | "classifier_guard" | "invalid_id"
}
```

**Invariants**:
- `Accepted + Duplicate + Rejected == len(envelope)` for every 200 response.
- `Errors` contains one entry per `rejected` and `duplicate` record (duplicates may omit `Code` or use `"duplicate"`; rejections use the classification code). `accepted` records have no entry.
- `Errors` is `[]` (not `null`) when empty.
- Error `reason` strings and logs MUST NOT embed record content (text, raw, attachments) — only array indices, schema JSON Pointers, error codes, and dedup-key components, which are non-sensitive identifiers (FR-014).

**Envelope error responses** (not `IngestResponse`):
- `400 {"error": "..."}` for malformed envelope / invalid JSON / trailing data.
- `413 {"error": "request body too large: limit 10485760 bytes"}` for oversized body.
- `500 {"error": "..."}` for durable-write failure (fsync error, disk full). The body includes a `files` array reporting per-file durable progress (e.g. `{"file": "raw/T/C/2026/12/04.jsonl", "durable": 42}`) so the collector can reconcile partial persistence. `durable` counts THIS REQUEST's records durably persisted (fsync'd) in that file — not total file lines — and the 500 body MUST NOT carry `accepted`/`duplicate`/`rejected` counts (those exist only on the 200 `IngestResponse`; a 500 never claims acceptance). A retried batch is safe: already-durable records return as `duplicate` on replay (dedup by `(conversation_id, ts, content_sha256)`), so the collector can blindly re-POST the batch.

---

## 3. Validated Record (internal)

Conceptual state of a record element after passing validation:

| Field | Source | Rule |
|-------|--------|------|
| `team_id` | element `team_id` | `^[A-Z0-9]+$` via `ValidateBytes` → `rawrecord.ErrInvalidID` if violated |
| `conversation_id` | element `conversation_id` | same |
| `ts` | element `ts` | `^[0-9]+\.[0-9]+$`, bucketed via `DayBucket(ts)` in UTC |
| `content_sha256` | element `content_sha256` | 64 lowercase hex via schema |
| `schema_version` | element `schema_version` | must be `1`; any other value → `rejected` |
| `redaction` | element `redaction` | always-present object `{redacted, categories, classifier, classified_at}` |
| `collector_host`, `collected_at` | element | `collected_at` RFC 3339 date-time via schema |

A validated record is eligible for the redaction guard (section 4) and then dedup (section 5).

---

## 4. Redaction Guard Result

Applies only when `redaction.redacted == false`:

| Check | Condition | On failure |
|-------|-----------|------------|
| `classifier` | `trimSpace(classifier) != ""` | `rejected`, `Code: classifier_guard`, reason: `missing classifier metadata` |
| `classified_at` | `time.Parse(time.RFC3339, classified_at) == nil` | same |
| `categories` | `len(categories) == 0` | same |

When `redaction.redacted == true`, the guard is skipped entirely — the record is valid regardless of classifier metadata (schema's own `categories`/`classifier` rules still apply via `ValidateBytes`).

**Example classified unredacted record** (passes guard):
```json
{"redaction": {"redacted": false, "categories": [], "classifier": "granite-guardian:8b", "classified_at": "2026-12-04T10:00:00Z"}}
```

**Example unfiltered record** (fails guard):
```json
{"redaction": {"redacted": false, "categories": [], "classifier": "", "classified_at": "2026-12-04T10:00:00Z"}}
```

---

## 5. Dedup Key

Defined by `rawrecord.DedupKey(*MessageRecord)` — composite string:

```
dedupKey = conversation_id + "/" + ts + "/" + content_sha256
```

- Two records with the same dedup key represent the same observed content for the same message; they MUST NOT produce two lines in the same day file.
- Dedup is checked against:
  1. **On-disk state**: scan target day file's existing valid lines (skip final torn line that fails `ValidateBytes`) → `existingKeys map[dedupKey]struct{}`.
  2. **Within batch**: `batchKeys map[dedupKey]struct{}` — first occurrence in array order is the candidate; subsequent occurrences in same POST are `duplicate` in `IngestResponse`.

**Torn-write footnote**: A final line that fails `ValidateBytes` is not inserted into `existingKeys`, so it cannot mask a duplicate. New records append after the torn line without truncating (readers skip it per rawrecord reader contract).

---

## 6. Day File

Derived via `rawrecord.RecordPath(&record)` → `raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`.

| Property | Value |
|----------|-------|
| Path | `raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl` via `RecordPath` |
| Bucketing | `DayBucket(ts)` in UTC — `time.Unix(sec,0).UTC().Format("2006/01/02")` |
| Line format | One canonical `MessageRecord` JSON per line, `ValidateBytes`-valid, `\n`-terminated (including final line) |
| File mode | `0600` (`rawrecord.FilePerm`) |
| Dir modes | `0700` (`rawrecord.DirPerm`) |
| Growth | Append-only: `O_APPEND` single `write(2)` + `fsync` per file per request; no truncation, no temp-and-rename |
| Torn detection | Final line failing `ValidateBytes` is a torn write; dedup scan skips it |

**Invariants**:
- Existing lines never modified, reordered, or removed (FR-012).
- File only grows or stays equal; prefix before a POST is byte-identical after it.

**Symlink defense (FR-014)**:

1. At startup the archive root is resolved once via `filepath.Abs` + `filepath.EvalSymlinks` to an absolute, symlink-free `root`; all write paths are derived from this resolved root.
2. For each record, `RecordPath` yields the relative path `raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`; the absolute write path is `filepath.Join(root, rel)`.
3. Before `MkdirAll` or file open, the receiver walks each existing path component under `root` with `os.Lstat`:
   - an existing component that is a symlink → reject the record (`path_symlink`); never follow, never delete;
   - an existing component that is neither a directory nor a regular file (FIFO, device, socket) → reject (`path_not_dir`).
4. The day file is opened `O_APPEND|O_CREATE|O_WRONLY` only after its parent directory passes the walk; an existing day file that is a symlink is rejected (`path_symlink`).
5. TOCTOU note: components are re-checked with `Lstat` immediately before each open while the per-file lock is held. The in-process lock serializes ingest-internal writers only. An external process with write permission under the archive root is outside this spec's threat model; the mitigation for that residual check-to-open window is the 0700, owner-controlled archive-root permissions — the same trust boundary that protects the archive data itself.

Result: a symlink planted at any level of `raw/` cannot redirect a write outside the archive root — affected records are rejected with per-record errors and nothing is written through the link.

---

## 7. Per-File Lock Registry

```go
// locks holds per-day-file mutexes keyed by archive-relative path.
type locks struct {
    m sync.Map // map[string]*sync.Mutex
}
func (l *locks) get(path string) *sync.Mutex
```

- Key: archive-relative day-file path (e.g., `raw/T123/C456/2026/12/04.jsonl`).
- The `sync.Mutex` per key serializes dedup scan + append + fsync for that file.
- Different day files have independent mutexes; concurrent POSTs to disjoint files proceed in parallel.
- Locks are in-process only; not persisted across restarts (crash recovery relies on torn-write invariant, not lock files).

---

## 8. Server Options & Lifecycle

```go
// ServerTimeouts bounds every connection (FR-020). Zero-valued fields fall
// back to the FR-020 defaults, so a zero-value Timeouts never ships unbounded.
type ServerTimeouts struct {
    ReadHeaderTimeout time.Duration // default 10s
    ReadTimeout       time.Duration // default 30s
    WriteTimeout      time.Duration // default 30s
    IdleTimeout       time.Duration // default 120s
}

type Options struct {
    Addr             string         // default "127.0.0.1:8765", host MUST be 127.0.0.1
    ArchiveRoot      string         // directory under which raw/ lives; resolved absolute+symlink-free at startup
    MaxRequestBytes  int64          // default 10 << 20 (10 MiB)
    EnableMetrics    bool           // if true, expose GET /metrics
    Timeouts         ServerTimeouts // optional per-field overrides; zero fields fall back to FR-020 defaults
    Listener         net.Listener   // optional; when nil the server creates its own listener from Addr (test seam)
    Stdout           io.Writer      // for startup log
    Stderr           io.Writer      // for error log
}
```

**Canonical definition**: this struct is the canonical `pkg/ingest.Options`; contracts/cli.md and plan.md quote it. Any field change happens here first.

**Startup checks**:
- `Addr` host component parses as `127.0.0.1` via `net.SplitHostPort`; otherwise fail with error before `Listen`.
- `ArchiveRoot` resolves via `filepath.Abs` + `filepath.EvalSymlinks` to an absolute, symlink-free path; an empty or relative value fails. The resolved root exists or can be `MkdirAll` with `0700`; otherwise fail.

**Runtime**:
- `Run(ctx context.Context, opts Options) error` — starts `http.Server`, routes `POST /ingest`, `GET /healthz`, optionally `GET /metrics`; drains on `ctx.Done()` (wired to `signal.NotifyContext` in CLI).
- Server timeouts (FR-020): `ReadHeaderTimeout` 10s, `ReadTimeout` 30s, `WriteTimeout` 30s, `IdleTimeout` 120s — every connection is bounded so a hanging client cannot pin goroutines or file descriptors. The typed `Options.Timeouts` (`ServerTimeouts`) overrides defaults per field; zero-valued fields fall back to the FR-020 defaults, so an unbounded server never ships.

---

## 9. State Transitions (per record in a batch)

```
                    ┌─ invalid envelope ──→ 400 {error}
POST /ingest ───────┤
                    └─ valid array ──→ for each element in order:
                                        │
                         ValidateBytes ──┼─ fail ──→ rejected (errors[+1])
                                        │             (never touches disk)
                                        └─ pass ──→ guard (if redacted==false)
                                                      │
                                           fail ──→ rejected (classifier_guard)
                                           pass ──→ dedup check
                                                      │
                                           exists ─→ duplicate (errors[+1])
                                           new ───→ append (O_APPEND+fsync)
                                                      └─ ok  → accepted
                                                      └─ err → 500 (accepted not reported)
```

Batch-level HTTP status:
- Well-formed array (even if all `rejected` or all `duplicate`) → `200` with `IngestResponse`.
- Oversized body before decode → `413`.
- Malformed envelope → `400`.
- Durable-write failure during append → `500` with per-file durable progress in the body (see §2); files completed before the failure keep their records — no rollback (append-only).

---

## 10. Health & Metrics (optional)

### Health

```json
{"status": "ok"}
```
- `GET /healthz` → `200 application/json`, no auth, indicates receiver is ready to accept POSTs.

### Metrics (Prometheus text)

```
# HELP getout_ingest_batches_total Total ingest batches received.
# TYPE getout_ingest_batches_total counter
getout_ingest_batches_total 42
# HELP getout_ingest_records_accepted_total Records accepted.
# TYPE getout_ingest_records_accepted_total counter
getout_ingest_records_accepted_total 100
# HELP getout_ingest_records_duplicate_total Records counted as duplicate.
# TYPE getout_ingest_records_duplicate_total counter
getout_ingest_records_duplicate_total 7
# HELP getout_ingest_records_rejected_total Records rejected.
# TYPE getout_ingest_records_rejected_total counter
getout_ingest_records_rejected_total 3
```

Counters are `atomic.Int64` incremented in the handler; rendering is a simple text handler.

---

## 11. Relationships

```
Batch Envelope (JSON array)
 └─ 0..N elements (json.RawMessage)
     ├─ ValidateBytes ──→ rejected on failure
     ├─ Redaction Guard (if redacted==false) ──→ rejected on missing classifier metadata
     ├─ Dedup Key (conversation_id/ts/content_sha256)
     │   ├─ vs existingKeys (scan of Day File, skipping torn final line)
     │   └─ vs batchKeys (in-batch set) ──→ duplicate
     └─ Day File (RecordPath)
         ├─ created with FilePerm 0600 / DirPerm 0700
         ├─ appended with O_APPEND + fsync
         └─ serialized by per-file lock from Lock Registry
```
