# Research: Ingest Append-Only Receiver

**Feature**: `006-ingest-append-only-receiver` | **Date**: 2026-12-04

## 1. HTTP Server Lifecycle & Graceful Shutdown

**Decision**: Use stdlib `net/http` + `http.Server` with `Shutdown(ctx)` driven by `signal.NotifyContext(SIGINT, SIGTERM)`, and bounded server timeouts per FR-020 (`ReadHeaderTimeout` 10s, `ReadTimeout` 30s, `WriteTimeout` 30s, `IdleTimeout` 120s; overridable via a `Timeouts` options field, never zero-value).

**Rationale**: Go's `net/http` is idiomatic, zero extra deps, and `Shutdown` already does what FR-016 requires: stop accepting new connections, wait for in-flight handlers to complete (up to a grace timeout), then close. The ingest process is a single-owner CLI long-run (`get-out ingest`) rather than a systemd unit with complex lifecycle, so `signal.NotifyContext` + `Shutdown` is sufficient. `ListenAndServe` on a pre-validated `127.0.0.1:PORT` matches FR-001/FR-015 without custom listener plumbing. The explicit timeouts bound every connection: a slow or hanging loopback client (buggy collector, hostile local process) cannot pin handler goroutines or file descriptors despite the loopback-only binding — Go's zero-value `http.Server` has no timeouts by default, which would leave availability unbounded.

**Alternatives considered**:
- `gin`/`echo`/`chi` — unnecessary; the API surface is 1-3 endpoints with no auth middleware, no templating, no sub-router nesting.
- `soheilhy/cmux` or TLS listener — out of scope; the SSH tunnel provides transport to lap1, and the socket is loopback-only.

**Verification**: `Server.Shutdown` testable by starting on `127.0.0.1:0`, sending SIGTERM-equivalent via `cancel()`, and asserting in-flight handler completes before `Run` returns.

---

## 2. Loopback Binding Enforcement

**Decision**: Validate `Addr` host component at startup: parse with `net.SplitHostPort`, check host == `127.0.0.1` (and optionally `::1` is rejected per spec text which says "It MUST NOT bind `0.0.0.0`, `::`, or any LAN-reachable address"). Default `127.0.0.1:8765`. Reject anything else with a startup error before `Listen`.

**Rationale**: FR-001 requires loopback-only; FR-015 says `get-out ingest --addr` host MUST be `127.0.0.1`. Startup rejection is fail-fast and auditable. Checking `SplitHostPort` host component catches `0.0.0.0`, `:8765` (empty host), and `192.168.x.x`.

**Alternatives considered**:
- Allow `localhost` — rejected because `localhost` can resolve to `::1` or dual-stack depending on OS, weakening the guarantee.
- Listen on `0.0.0.0` with firewall — rejected; spec explicitly forbids binding LAN addresses regardless of external firewall.

**Verification**: `TestRun_RejectsNonLoopbackAddr` asserts startup error for `0.0.0.0:8765`, `:8765`, `10.0.0.1:8765`. `TestRun_BindsLoopback` asserts `127.0.0.1:8765` succeeds.

---

## 3. Request Body Size Limiting

**Decision**: Wrap `r.Body` with `http.MaxBytesReader(w, r.Body, opts.MaxRequestBytes)` before any read/decode. Default `10 << 20` (10 MiB), configurable via `Options.MaxRequestBytes` → `--max-request-bytes` flag. On `*http.MaxBytesError` return `413 Payload Too Large` with no writes.

**Rationale**: `MaxBytesReader` is the stdlib's intended mechanism for bounded bodies. It limits total bytes read from the connection, not just `Content-Length` (which is attacker-controlled). Combining it with `io.LimitedReader` would be redundant. The spec (FR-013) sizes this at 10 MiB for typical batches.

**Alternatives considered**:
- Check `r.ContentLength` only — insufficient; chunked encoding omits it, and clients can lie.
- Read full body then check length — defeats the purpose (DoS via large allocation before rejection).

**Verification**: POST a body of `10 MiB + 1` byte; assert `413` and no file under `raw/`. POST exactly `10 MiB` of valid records; assert `200`.

---

## 4. JSON Envelope Parsing & Strict Validation

**Decision**: Use `json.Decoder` on the size-limited body:
- `dec.UseNumber()` to avoid float64 loss on `ts` (which is a string but defensive).
- Decode into `[]json.RawMessage` as the envelope (one JSON value, must be array type).
- After the array decode, call `dec.Buffered()` / extra `dec.Decode(&trail)` to detect trailing data after the array → `400`.
- Empty body (zero bytes read) → `400` (no JSON). `[]` → `200` with `accepted:0, duplicate:0, rejected:0` (explicit edge case per spec).
- `Content-Type` is ignored entirely (spec: MUST still attempt parse; MUST NOT reject on Content-Type alone; no warning is contracted — the API contract documents it as advisory).
- Non-array envelope (`{}`, number, string, `null`) → `400` "envelope must be JSON array".

**Rationale**: The spec's batch envelope is a single JSON array of record objects — not a wrapper object. Strict trailing-data rejection prevents ambiguous inputs. Using `json.RawMessage` per element lets the handler validate each element individually with `rawrecord.ValidateBytes` without double-unmarshaling the whole batch into typed structs first.

**Alternatives considered**:
- `json.Unmarshal` full body at once — simpler but allocates the entire 10 MiB as one slice before knowing validity; decoder is equivalent and gives trailing-data detection.
- Wrapper object `{records: [...]}` — considered in spec draft; spec decided on bare array as the v1 contract, with additive envelope fields reserved for future bumping.

**Verification**: Table-driven handler tests for: empty body → 400, `42` → 400, `[{"team_id":...}]` → per-record validation path, trailing `[] []` → 400, `[]` → 200 zeros.

---

## 5. Per-Record Validation & Redaction Guard

**Decision**: For each `json.RawMessage` element in order:
1. Try `rawrecord.ValidateBytes(elemBytes)` — this enforces the embedded JSON Schema (schema_version 1 only, `^[A-Z0-9]+$` on IDs, `content_sha256` hex shape, `redaction` shape, array null-vs-[] rules, etc.). Any failure → `rejected` with `field: <schema JSON Pointer>` + message.
2. If `ValidateBytes` passes, apply ingest-layer redaction guard (FR-004): only when `redaction.redacted == false`, check `classifier` non-empty/non-whitespace, `classified_at` is RFC 3339, `categories` is empty. Failure → `rejected` with reason `missing classifier metadata`.
3. `redacted: true` records pass regardless of classifier metadata (spec edge case) — schema's own `categories`/`classifier` rules still apply via step 1.

**Rationale**: The record contract (`pkg/rawrecord`) owns the schema; ingest consumes it, not redefines it. The guard adds intent beyond what the schema error would say generically — so an unfiltered collector bug is distinguishable as "missing classifier metadata" rather than a schema pointer.

**Alternatives considered**:
- Re-validate `redacted: false` categories via schema alone — possible but the distinct error reason is required by FR-004 acceptance criterion.
- Add guard inside `pkg/rawrecord` — rejected; the guard is ingest policy, not record contract. Redacted records bypass it.

---

## 6. Destination Path Derivation

**Decision**: For each accepted record, call `rawrecord.RecordPath(&record)` and `rawrecord.DayBucket(record.TS)` only indirectly through `RecordPath` (which already calls `DayBucket`). Never concatenate `team_id`/`conversation_id` into paths outside `RecordPath`. Derive archive-root-relative `rel` then `filepath.Join(archiveRoot, filepath.FromSlash(rel))` to produce the host path. Check `errors.Is(err, rawrecord.ErrInvalidID)` to classify path-traversal rejects.

**Rationale**: `RecordPath` already enforces `^[A-Z0-9]+$`, does `path.Join` with `raw/` prefix, and has an escape assertion. Reusing it eliminates duplication and is the spec's MUST path. `filepath.FromSlash` converts the contract's slash-separated `rel` to the host OS separator safely.

**Alternatives considered**:
- Build path from `RecordPath` components manually — violates FR-005's "MUST NOT construct paths by string concatenation outside those helpers."

---

## 7. Per-File Locking & Concurrent Appends

**Decision**: A registry `type locks struct { m sync.Map }` keyed by relative day-file path (`raw/T123/C456/2026/12/04.jsonl`) storing `*sync.Mutex`. Callers do `mu := locks.get(path); mu.Lock(); defer mu.Unlock()`. Wrap the dedup scan + append + fsync sequence. FR-009 requires per-file granularity — a global (process-wide) lock does not satisfy the spec — and `sync.Map` + per-path mutex is trivial while satisfying the concurrency acceptance criterion (parallel POSTs to disjoint files don't block each other).

**Rationale**: The spec's concurrency criterion (SC-003, US4) requires no interleaved lines under 20 parallel POSTs to the same file. Per-file mutex + `O_APPEND` gives that: the lock ensures the scan+append sequence is atomic per file, and `O_APPEND` guarantees single-writer atomicity at the syscall layer even if the lock were imperfect. The lock also prevents torn dedup races (two concurrent POSTs both scanning before either appends and both writing the same dedup key).

**Alternatives considered**:
- `os.File` advisory `flock` — not needed; locking is in-process only per spec assumption (single ingest process on lap1).
- Channel-per-file or `singleflight` — heavier, no benefit at this concurrency level.
- Global `sync.Mutex` — would satisfy append-only but would block disjoint files; per-file adds minimal complexity so it's preferred.

**Verification**: `TestConcurrentAppends_SameDayFile` (20 goroutines, distinct dedup keys, same day file) → 20 lines. `TestConcurrentAppends_DisjointDayFiles` → parallel disjoint files unaffected. `TestConcurrentAppends_DedupRace` → same dedup key from concurrent POSTs → 1 line, other is `duplicate`.

---

## 8. Idempotent Dedup & Torn-Write Handling

**Decision**: Before appending to a day file, scan existing lines:
- `os.Open` file if it exists; `bufio.Scanner` over lines.
- For each line: `rawrecord.ValidateBytes(line)` — if it fails, treat as torn write (only possible on the final line per spec, but scanning defensively skips any invalid line). If valid, unmarshal lightly to extract `conversation_id`, `ts`, `content_sha256` (or use `DedupKey` on decoded record) and insert into `existingKeys map[string]struct{}`.
- Also maintain `batchKeys map[string]struct{}` for in-batch dedup: first occurrence of a dedup key in this request is checked against `existingKeys`; subsequent occurrences in the same batch are `duplicate` without re-scanning disk.
- Only keys absent from both maps are appended.

**Rationale**: FR-010 requires scanning the target day file's lines and skipping a final line that fails `ValidateBytes` as a torn write — so a torn line cannot mask a duplicate. The dedup key is exactly `DedupKey` (`conversation_id/ts/content_sha256`) per spec and per `pkg/rawrecord/layout.go`.

**Alternatives considered**:
- SQLite-backed dedup index — out of scope; future epic builds SQLite from `raw/`, not the other way around. File scan is correct for the expected scale (day files are small: < few thousand lines).
- Hash of full record — would miss content-equivalent records with different `CollectedAt`; `DedupKey` is the contract for logical identity.

**Verification**: `TestReplay_IsIdempotent` (POST same batch twice → second `accepted:0, duplicate:3`, file size unchanged). `TestTornWrite_SkippedForDedup` (append torn line, then POST record matching torn dedup key → accepted because torn line not in dedup set).

---

## 9. Append Durability (O_APPEND + fsync)

**Decision**: Append each accepted record as `line = canonicalBytes + "\n"` with:
- `os.MkdirAll(dir, rawrecord.DirPerm)` (0700) before open.
- `os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rawrecord.FilePerm)` (0600).
- Single `f.Write(line)` per record (no buffered writer that splits across syscalls).
- `f.Sync()` after that request's last accepted record for the file, before unlock — exactly one fsync per file per request (FR-008's stated granularity: a request appending to N distinct day files performs N syncs; a request whose records are all duplicates or rejected performs zero).
- `f.Close()` before unlocking.
- Every line including final line is `\n`-terminated (FR-007) — already guaranteed by `+"\n"` and never using temp-and-rename.

**Rationale**: FR-007 mandates `O_APPEND` (not temp+rename) and FR-008 mandates `fsync` before reporting `accepted`. The spec also documents that a torn final line is detectable as a `ValidateBytes` failure — so a crash between `Write` and `Sync` cannot silently corrupt prior lines.

**Alternatives considered**:
- `Write` + per-line `Sync` — correct but slower and not required; FR-008 contracts one fsync per file per request, which holds durability before the lock is released and the response sent.
- `file.Sync` only on `Close` — not sufficient; `Close` without `Sync` does not guarantee durability.

---

## 10. Response Shape & Status Codes

**Decision**: JSON response type:
```go
type IngestResponse struct {
    Accepted  int           `json:"accepted"`
    Duplicate int           `json:"duplicate"`
    Rejected  int           `json:"rejected"`
    Errors    []RecordError `json:"errors"`
}
type RecordError struct {
    Index  int    `json:"index"`
    Reason string `json:"reason"`
    Code   string `json:"code,omitempty"` // "duplicate" | "validation" | "classifier_guard" | "invalid_id"
}
```
- `accepted+duplicate+rejected == len(batch)` always.
- `RecordError.Index` is the array index in the POST body.
- Success envelope `[]` → `200` with `accepted:0, duplicate:0, rejected:0, errors:[]` (empty array, not nil — matches `MarshalJSON` invariant for arrays).
- Malformed envelope / non-array → `400` with JSON `{"error": "..."}`.
- Oversized body → `413` with JSON `{"error": "request body too large: limit 10485760 bytes"}`.
- `POST /ingest` with `accepted+duplicate+rejected` always returns `200` even when `rejected > 0` (partial success is not HTTP error per spec edge case).
- Disk-full / `Sync` failure → `500` (no `accepted` reported for records that failed durability).
- `GET /healthz` → `200 {"status":"ok"}` (no auth).
- `GET /metrics` (if implemented) → Prometheus text format, counters for batches/records by outcome.

**Rationale**: Matches FR-011 acceptance contract and common existing test expectations from similar POST endpoints in the codebase. `errors: []` (not `null`) follows the same "arrays as `[]` never `null`" rule as `MessageRecord`.

---

## 11. CLI Wiring Pattern

**Decision**: `internal/cli/ingest.go` defines:
- `Options` — the canonical struct is data-model.md §8 (`pkg/ingest.Options`): `Addr`, `ArchiveRoot`, `MaxRequestBytes`, `EnableMetrics`, `Timeouts ServerTimeouts` (zero fields fall back to FR-020 defaults), `Listener net.Listener` (test seam), `Stdout`, `Stderr`
- `Run(ctx context.Context, opts Options) error` — validates addr loopback, resolves archive root (default `~/.get-out` when `--archive-root` is unset; `filepath.Abs` + `filepath.EvalSymlinks`; empty or relative values fail), checks writability, creates `ingest.Server`, blocks on `signal.NotifyContext` until cancellation, then graceful shutdown.
- `newIngestCmd()` — cobra command `get-out ingest` with flags `--addr` (default `127.0.0.1:8765`), `--archive-root` (default `~/.get-out`), `--max-request-bytes` (default `10485760`), `--metrics` bool to enable `/metrics`.

Follows AP-001 (Options/Result), AP-002 (business logic in `pkg/ingest`, CLI delegates), AP-003 (injectable writers). Business logic testable without a real listener by passing a `net.Listener` (e.g., `127.0.0.1:0`) into `Server`.

**Alternatives considered**:
- `fflag` or `viper` for config — not needed; existing CLI uses cobra+pflag directly.

---

## 12. Metrics (Optional)

**Decision**: If `GET /metrics` is implemented, use in-memory `sync/atomic` counters (`batchesTotal`, `acceptedTotal`, `duplicateTotal`, `rejectedTotal`) incremented in the handler, rendered as Prometheus text exposition format by a simple handler (no `prometheus/client_golang` dependency unless already present — it is not, so a hand-rolled text format is sufficient for the spec's minimal counter set).

**Rationale**: FR-018 is MAY — minimal counters, no histogram/gauge needed. Adding `prometheus/client_golang` would be a new dep for a single endpoint; hand-rolled text format is lighter and spec-compliant.

**Alternatives considered**:
- `prometheus/client_golang` — would be justified if metrics grow; defer until then.

---

## 13. Context & Signal Handling

**Decision**: `Run` accepts `context.Context` already wrapped with `signal.NotifyContext`. Server's `Shutdown` is called with a short timeout context (e.g., 5s). In-flight handlers complete their `lock→scan→append→fsync→unlock` before `Shutdown` returns. Connections beyond grace period MAY be closed (spec assumption).

**Rationale**: FR-016 graceful shutdown. `signal.NotifyContext` is the idiomatic Go 1.16+ pattern; it cancels the context on SIGINT/SIGTERM, which `Run` uses to trigger `Shutdown`.

---

## 14. Dependencies & Tooling

**Decision**: No new module dependencies beyond stdlib + existing `pkg/rawrecord`. The ingest package imports: `net/http`, `net`, `context`, `os`, `path/filepath`, `encoding/json`, `sync`, `bufio`, `io`, `errors`, `fmt`, `time` (for RFC 3339 check via `time.Parse`), `strings`, `net/netip` (optional for strict `127.0.0.1` check).

**Rationale**: Go-first, minimal deps (constitution II). The whole receiver is implementable with stdlib + `rawrecord`; adding an HTTP router or metrics library would violate zero-waste.
