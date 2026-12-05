# Contract: Ingest HTTP API

**Feature**: `006-ingest-append-only-receiver` | **Date**: 2026-12-04

---

## Endpoint: `POST /ingest`

Accepts a batch of `MessageRecord` objects for append-only ingestion.

### Request

```
POST /ingest HTTP/1.1
Host: 127.0.0.1:8765
Content-Type: application/json
Content-Length: <n>

[<MessageRecord>, <MessageRecord>, ...]
```

- **Body**: Exactly one JSON value that MUST be an array. Each element is a record object (wire form of `MessageRecord` with all 18 keys, `schema_version: 1`). An array element that is not an object (number, string, `null`) is a per-record `rejected` entry — HTTP 200 with the element counted in `rejected` and an error at its index — not an envelope error; envelope `400` applies only when the body itself is not a JSON array.
- **Content-Type** is advisory; the server MUST attempt JSON parse regardless.
- **Size limit**: Default 10 MiB (`10485760` bytes), configurable via `--max-request-bytes`. Exceeding it yields `413` before any write.
- **Empty cases**: `[]` → `200` with zeros. Empty body (0 bytes) → `400`.

### Success Response (envelope valid)

```
HTTP/1.1 200 OK
Content-Type: application/json

{
  "accepted": 2,
  "duplicate": 1,
  "rejected": 1,
  "errors": [
    {"index": 1, "reason": "duplicate record", "code": "duplicate"},
    {"index": 3, "reason": "rawrecord: validate: /team_id: String length must be greater than or equal to 1; ...", "code": "validation"}
  ]
}
```

- `accepted + duplicate + rejected == request array length` always.
- `rejected` includes validation failures, classifier guard failures, and path-derivation failures.
- `duplicate` includes on-disk duplicates and within-batch duplicates.
- `errors` is `[]` (not `null`) when empty.
- `200` is returned even when `rejected > 0` or `duplicate > 0` — partial success is not an HTTP error.

### Error Responses

| Condition | Status | Body |
|-----------|--------|------|
| Body exceeds `MaxRequestBytes` | `413` | `{"error": "request body too large: limit 10485760 bytes"}` |
| Body is not a JSON array (e.g., `{}`, `42`, `null`) | `400` | `{"error": "invalid envelope: expected JSON array"}` |
| Invalid JSON / trailing data after array | `400` | `{"error": "invalid JSON: ..."} ` |
| Empty body (0 bytes) | `400` | `{"error": "empty request body"}` |
| Durable-write failure (fsync, disk full) | `500` | `{"error": "failed to persist records: ...", "files": [{"file": "raw/T/C/2026/12/04.jsonl", "durable": 42}]}` — `durable` = this request's records fsync'd in that file (not total file lines); the 500 body MUST NOT carry `accepted` counts; files completed before the failure keep their records (append-only, no rollback); retry is safe — already-durable records return `duplicate` on replay |

No record is written before the envelope is validated as an array. No accepted record is reported unless its line was `fsync`'d.

### Behavior Per Record

Processing is in array order, one element at a time:

1. `rawrecord.ValidateBytes` on the element's raw JSON bytes.
   - Failure → `rejected`, reason includes schema JSON Pointer and message.
2. If valid and `redaction.redacted == false`:
   - `classifier` must be non-empty/non-whitespace, `classified_at` must be RFC 3339, `categories` must be `[]`.
   - Any failure → `rejected` with `reason: "missing classifier metadata: ..."`, `code: "classifier_guard"`.
   - `redacted: true` bypasses this check (schema validation still applies).
3. If valid, derive path via `rawrecord.RecordPath`:
   - `ErrInvalidID` → `rejected`, `code: "invalid_id"` (path traversal attempt).
   - Symlink on the derived write path (per data-model.md §6 Lstat walk) → `rejected`, `code: "path_symlink"` (symlink escape attempt).
4. If valid path, dedup against on-disk file (skipping final torn line) and within-batch set:
   - Duplicate → `duplicate`, `code: "duplicate"`.
   - New → append `line + "\n"` with `O_APPEND` + `fsync`, count as `accepted`.

### Examples

#### Valid batch (two new records, same day)

Request:

```json
[
  {
    "schema_version": 1,
    "team_id": "T123",
    "conversation_id": "C456",
    "ts": "1701388800.000000",
    "thread_ts": null,
    "user": "U789",
    "subtype": null,
    "text": "hello",
    "deleted": false,
    "redaction": {"redacted": false, "categories": [], "classifier": "granite-guardian:8b", "classified_at": "2026-12-04T10:00:00Z"},
    "edited": null,
    "reactions": [],
    "files": [],
    "attachments": [],
    "collected_at": "2026-12-04T10:01:00Z",
    "collector_host": "laptop",
    "content_sha256": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    "raw": {"text": "hello"}
  },
  {
    "schema_version": 1,
    "team_id": "T123",
    "conversation_id": "C456",
    "ts": "1701388800.000001",
    "thread_ts": null,
    "user": "U789",
    "subtype": null,
    "text": "world",
    "deleted": false,
    "redaction": {"redacted": false, "categories": [], "classifier": "granite-guardian:8b", "classified_at": "2026-12-04T10:00:00Z"},
    "edited": null,
    "reactions": [],
    "files": [],
    "attachments": [],
    "collected_at": "2026-12-04T10:01:00Z",
    "collector_host": "laptop",
    "content_sha256": "b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9",
    "raw": {"text": "world"}
  }
]
```

Response:

```json
{"accepted": 2, "duplicate": 0, "rejected": 0, "errors": []}
```

Side effect: `raw/T123/C456/2026/12/04.jsonl` contains two `\n`-terminated lines (0600, dirs 0700).

#### Mixed valid/duplicate/rejected

Request: `[validNew, alreadyStored, invalidSchemaVersion]`

Response:

```json
{
  "accepted": 1,
  "duplicate": 1,
  "rejected": 1,
  "errors": [
    {"index": 1, "reason": "duplicate record", "code": "duplicate"},
    {"index": 2, "reason": "rawrecord: validate: /schema_version: Must be 1, ...", "code": "validation"}
  ]
}
```

HTTP status: `200` (partial success).

#### Guard rejection (unfiltered collector)

Record with `redaction: {redacted: false, categories: [], classifier: "", classified_at: ""}`

Response excerpt:

```json
{"accepted": 0, "duplicate": 0, "rejected": 1, "errors": [{"index": 0, "reason": "missing classifier metadata: redaction.classifier must not be empty", "code": "classifier_guard"}]}
```

#### Oversized body

Response:

```
HTTP/1.1 413 Payload Too Large
Content-Type: application/json

{"error": "request body too large: limit 10485760 bytes"}
```

No file is touched.

---

## Endpoint: `GET /healthz`

Liveness probe. Mandatory per spec (FR-017 MUST) — `get-out doctor` integration depends on it. No authentication.

### Request

```
GET /healthz HTTP/1.1
Host: 127.0.0.1:8765
```

### Response

```
HTTP/1.1 200 OK
Content-Type: application/json

{"status": "ok"}
```

- No authentication required.
- No record contents exposed.
- Returns `200` when the receiver is ready to accept `POST /ingest`.

---

## Endpoint: `GET /metrics` (optional)

Prometheus text exposition format. Optional per spec (MAY expose).

### Request

```
GET /metrics HTTP/1.1
Host: 127.0.0.1:8765
```

### Response

```
HTTP/1.1 200 OK
Content-Type: text/plain; version=0.0.4

# HELP getout_ingest_batches_total Total ingest batches received.
# TYPE getout_ingest_batches_total counter
getout_ingest_batches_total 3
# HELP getout_ingest_records_accepted_total Records accepted and persisted.
# TYPE getout_ingest_records_accepted_total counter
getout_ingest_records_accepted_total 5
# HELP getout_ingest_records_duplicate_total Records counted as duplicate.
# TYPE getout_ingest_records_duplicate_total counter
getout_ingest_records_duplicate_total 2
# HELP getout_ingest_records_rejected_total Records rejected.
# TYPE getout_ingest_records_rejected_total counter
getout_ingest_records_rejected_total 1
```

No auth. Counters are in-memory and reset on process restart (append durability is in `raw/`, not metrics).

---

## Operational Notes

**Collector interaction (via SSH tunnel)**:

```
collector host                      lap1 (archive host)
     │                                     │
     │  ssh -L 8765:127.0.0.1:8765 lap1   │  get-out ingest --addr 127.0.0.1:8765
     │ ─ ─ ─ tunnel ─ ─ ─ ─ ─ ─ ─ ─ ─ → │  listens on 127.0.0.1:8765 (never 0.0.0.0)
     │  POST /ingest (localhost:8765)     │  POST /ingest
     │ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ ─ → │  → validate, dedup, append to raw/
     │  ← 200 {accepted,duplicate,errors}│
```

No port is exposed on the LAN. The spec forbids binding non-loopback addresses; startup rejects such `--addr` values.
