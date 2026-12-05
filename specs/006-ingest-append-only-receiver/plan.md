# Implementation Plan: Ingest Append-Only Receiver

**Branch**: `006-ingest-append-only-receiver` | **Date**: 2026-12-04 | **Spec**: [spec.md](./spec.md)
**Input**: Feature specification from `/specs/006-ingest-append-only-receiver/spec.md`

## Summary

Build `pkg/ingest` + `get-out ingest` — an HTTP server bound to `127.0.0.1` that is the sole writer to `raw/`. It accepts `POST /ingest` batches (JSON arrays of `MessageRecord`), validates each record with `rawrecord.ValidateBytes` + a classifier guard for unredacted records, derives destination paths via `RecordPath`/`DayBucket`, deduplicates with `DedupKey` against on-disk state and within-batch keys, appends with `O_APPEND` + `fsync` under per-file locking, and returns `{accepted, duplicate, rejected, errors}`. Exposes mandatory `GET /healthz` (FR-017); optionally exposes `GET /metrics` (FR-018).

## Technical Context

**Language/Version**: Go 1.25.0
**Primary Dependencies**: `net/http` (stdlib HTTP server), `github.com/spf13/cobra` v1.10.2 (CLI), `github.com/charmbracelet/log` (logging), `pkg/rawrecord` (record contract: `MessageRecord`, `ValidateBytes`, `RecordPath`, `DayBucket`, `DedupKey`, `FilePerm`/`DirPerm`), `golang.org/x/sync` already available via indirect
**Storage**: Local filesystem `raw/` JSONL tree — `raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl` (0600 files, 0700 dirs); no database
**Testing**: `go test -race -count=1 ./...`
**Target Platform**: Linux (lap1 archive host) + macOS dev; single-process, single-host
**Project Type**: Single Go CLI binary (`cmd/get-out/main.go` entry point)
**Performance Goals**: 100 valid records accepted and durable within 2s on loopback (SC-001); 413 on oversized body within 1s (SC-006)
**Constraints**: Loopback-only binding enforced at startup (FR-001/FR-015); bounded request body (default 10 MiB, FR-013); no shell/SQL/template construction from record fields and no record content in logs or error strings (FR-014); graceful SIGTERM drain (FR-016); bounded server timeouts — ReadHeaderTimeout 10s, ReadTimeout 30s, WriteTimeout 30s, IdleTimeout 120s (FR-020)
**Scale/Scope**: Batches of ~100-500 records (few KiB each); ~thousands of day files; concurrent per-file appends from multiple collectors

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

| Principle | Status | Notes |
|-----------|--------|-------|
| I. Session-Driven Extraction | ✅ Pass | Ingest receiver does not touch extraction. Browser session / Slack API paths unchanged. |
| II. Go-First Architecture | ✅ Pass | All new code in Go. No external language dependencies. Minimal new deps (stdlib `net/http` only). |
| III. Stealth & Reliability | ✅ Pass | No change to CDP/browser automation. Ingest is a separate listener on loopback; does not affect Slack header mimicry or rate-limit handling. |
| IV. Two-Tier Extraction Strategy | ✅ Pass | No change to extraction tiers. Ingest is downstream of extraction — it receives already-captured records. |
| V. Concurrency & Resilience | ✅ Pass | Per-file locking + `O_APPEND` preserves append-only invariant under concurrency. Drain on SIGTERM. No checkpoint/resume in this phase. |
| VI. Security First | ✅ Pass | Archive root stays on user-owned local storage with 0600/0700 modes via `rawrecord` constants. Loopback binding only; `..` traversal rejected via `^[A-Z0-9]+$` + `RecordPath`. No credentials in new code. Record fields never shell-expanded. |
| VII. Output Format | ✅ Pass | Retired per #19; v2 JSONL contract from #21 consumed here as designed. |
| VIII. Google Drive Integration | ✅ Pass | Retired per #19; no Drive code touched. |
| IX. Documentation Maintenance | ✅ Pass | README/AGENTS updates tracked in quickstart + tasks; no CLI flag change without docs. |

**No violations. Proceeding to Phase 0.**

## Project Structure

### Documentation (this feature)

```text
specs/006-ingest-append-only-receiver/
├── plan.md              # This file
├── research.md          # Phase 0 output — design decisions
├── data-model.md        # Phase 1 output — entity definitions
├── quickstart.md        # Phase 1 output — setup/verification steps
├── contracts/           # Phase 1 output — HTTP interface contracts
│   ├── ingest-api.md    # POST /ingest, GET /healthz, GET /metrics
│   └── cli.md           # get-out ingest flags
└── tasks.md             # Phase 2 output (created by /speckit.tasks)
```

### Source Code (repository root)

```text
get-out/
├── cmd/get-out/main.go
├── internal/cli/
│   ├── root.go          # existing
│   ├── ingest.go        # NEW: get-out ingest cobra command (thin)
│   ├── selfservice.go   # health/doctor checks (optional extension)
│   └── helpers.go
├── pkg/
│   ├── ingest/          # NEW PACKAGE
│   │   ├── server.go    # HTTP server lifecycle (listen, shutdown, routing)
│   │   ├── handler.go   # POST /ingest handler (parse, validate, dedup, append)
│   │   ├── append.go    # per-file append with dedup scan, lock, O_APPEND+fsync
│   │   ├── guard.go     # redaction classifier guard (FR-004)
│   │   ├── lock.go      # per-day-file lock registry (sync.Map of *sync.Mutex)
│   │   └── metrics.go   # counters for /metrics (optional)
│   ├── rawrecord/       # existing — consumed, not modified
│   └── config/          # existing
└── .specify/memory/constitution.md
```

**Structure Decision**: New business logic lives in `pkg/ingest` (testable without a real listener — `Options`/`Result` + `Run` pattern, injectable `FS` and `net.Listener` for tests). CLI layer in `internal/cli/ingest.go` is thin (flag parsing → `ingest.Run`). Follows Go convention pack AP-001/AP-002/AP-007 and existing `pkg/ollama` isolation pattern from 005.

## Phase 0: Research

**Status**: Complete
**Output**: [research.md](./research.md)

Key decisions:
1. HTTP server: stdlib `net/http` + `http.Server.Shutdown` for graceful drain
2. Per-file locking: `sync.Map` of `*sync.Mutex` keyed by relative day-file path (FR-009 requires per-file granularity; a global lock does not satisfy the spec)
3. Dedup: scan file lines → `DedupKey` set; skip final torn line; in-batch dedup via map in handler
4. Body limiting: `http.MaxBytesReader` before JSON decode; 413 on `MaxBytesError`
5. Strict envelope: `json.Decoder` + `UseNumber` + trailing-data check; empty body → 400, `[]` → 200 with zeros

## Phase 1: Design & Contracts

**Status**: Complete
**Output**: [data-model.md](./data-model.md), [contracts/ingest-api.md](./contracts/ingest-api.md), [contracts/cli.md](./contracts/cli.md), [quickstart.md](./quickstart.md)

Key design decisions:
1. `pkg/ingest.Options` — canonical definition in data-model.md §8 (`Addr`, `ArchiveRoot`, `MaxRequestBytes`, `EnableMetrics`, `Timeouts ServerTimeouts`, `Listener`, `Stdout`, `Stderr`) + `Run(ctx, opts) error` with signal-aware context
2. Handler validates record-by-record in array order; never concatenates paths outside `RecordPath`
3. Append path: `MkdirAll(0700)` → dedup scan → `OpenFile(O_APPEND|O_CREATE|O_WRONLY, 0600)` → single `Write` per line, one `Sync` per file per request, under lock
4. Redaction guard is ingest-layer only (beyond `ValidateBytes`); classified unredacted records pass with `classifier`+`classified_at`
5. `GET /healthz` mandatory (FR-017 MUST); `GET /metrics` optional (FR-018 MAY) — Prometheus text format if implemented

## Phase 2: Tasks

**Status**: Pending — run `/speckit.tasks` next

## Testing Strategy

### Coverage Floor

- **≥80%** line coverage for `pkg/ingest/...` (all new code)
- Measurement: `go test -race -count=1 -coverprofile=coverage.out ./pkg/ingest/...`

### Test Tiers

| Tier | Scope | Technique |
|------|-------|-----------|
| Unit | `guard.go`, `lock.go`, `append.go` | `t.TempDir()` + direct function calls; no listener |
| Handler | `handler.go` | `net/http/httptest` (`httptest.NewServer` / `httptest.NewRequest` + `ResponseRecorder`); injected archive root + lock registry |
| Integration | `server.go` full `POST /ingest` lifecycle | Real listener on `127.0.0.1:0` (OS-assigned port) + `http.Client` POSTs; concurrent clients via `golang.org/x/sync/errgroup` |
| Security | traversal, loopback enforcement, size limit | Assert `errors.Is(err, rawrecord.ErrInvalidID)`, no file outside `raw/`, 413 on oversized body, startup rejection on non-loopback addr |

### Exclusions

- Real SSH tunnel integration excluded; loopback contract verified by binding `127.0.0.1` and rejecting non-loopback `--addr` at startup.
- Long-running soak/performance benchmarks excluded from CI. SC-001 (2s) and SC-006 (1s) are performance targets measured on development hardware; CI runs them as shorter-timeout smoke checks under `testing.Short()` (see the SC annotations in spec.md).

### Documentation & Content Coverage

- README.md (usage, flags, curl examples) and AGENTS.md (project structure, build/run commands) are the documentation of record for #24 — tracked as task T034.
- The `unbound-force/website` documentation gate does not apply to this change: `get-out` is a standalone CLI, not UF hero tooling, and no website page documents it. No website issue is required.
- Content-coverage opportunities — a blog post on the append-only ingest design and a collector-integration tutorial — are deferred to epic #18 completion, when the collector work (#20–#23) and the end-to-end story exist to write against. They are not tasks in #24.

## Complexity Tracking

> No constitution violations to justify. All new code follows existing patterns.
