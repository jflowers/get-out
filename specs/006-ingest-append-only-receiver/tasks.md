# Tasks: Ingest Append-Only Receiver

**Input**: Design documents from `/specs/006-ingest-append-only-receiver/`
**Prerequisites**: plan.md (required), spec.md (required), research.md, data-model.md, contracts/ingest-api.md, contracts/cli.md, quickstart.md

**Tests**: Included as integration/unit verification tasks aligned with plan.md coverage floor (≥80% for `pkg/ingest/...` via `go test -race -count=1 -coverprofile=coverage.out ./pkg/ingest/...`). Tests are expected to verify contract compliance per the specification's independent test criteria.

**Organization**: Tasks are grouped by user story to enable independent implementation and testing of each story.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: Can run in parallel (different files, no dependencies)
- **[Story]**: Which user story this task belongs to (e.g., US1, US2, US3)
- Include exact file paths in descriptions

## Path Conventions

- **Single Go CLI**: `cmd/get-out/main.go` entry, `internal/cli/` for cobra commands, `pkg/ingest/` for business logic, `pkg/rawrecord/` for record contract (existing, consumed not modified)
- All new ingest business logic lives in `pkg/ingest/` (testable without real listener via `Options`/`Listener` injection, `Run(ctx, opts) error` pattern)
- CLI layer in `internal/cli/ingest.go` is thin (flag parsing → `ingest.Run`)

---

## Phase 1: Setup (Shared Infrastructure)

**Purpose**: Project initialization and basic structure — verify toolchain and create ingest package skeleton

- [x] T001 Create `pkg/ingest/` package directory and stub files (`pkg/ingest/doc.go`) per plan.md project structure
- [x] T002 Verify Go 1.25 toolchain and `pkg/rawrecord` contract builds with `go vet ./pkg/rawrecord/...` and `go mod tidy` in repo root
- [x] T003 Confirm test harness configuration (`go test -race -count=1 ./...`) and capture baseline coverage for `pkg/rawrecord` in repo root

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: Core infrastructure that MUST be complete before ANY user story can be implemented — response types, lock registry, server options/validation, and HTTP lifecycle skeleton

**⚠️ CRITICAL**: No user story work can begin until this phase is complete

- [x] T004 [P] Define `IngestResponse` and `RecordError` types plus envelope error shape (`{"error": "..."}`) in `pkg/ingest/response.go` per data-model.md §2 and contracts/ingest-api.md
- [x] T005 [P] Implement per-day-file lock registry (`type locks struct { m sync.Map }` keyed by archive-relative path `raw/T/C/yyyy/mm/dd.jsonl`, `get(path) *sync.Mutex`) in `pkg/ingest/lock.go` per data-model.md §7, FR-009, research.md §7
- [x] T006 Define `Options` struct (canonical per data-model.md §8: `Addr` default `127.0.0.1:8765`, `ArchiveRoot`, `MaxRequestBytes` default `10<<20`, `EnableMetrics`, `Timeouts ServerTimeouts` — zero fields fall back to FR-020 defaults —, `Stdout`, `Stderr`, `Listener net.Listener` injection) and startup validation helpers — loopback (`net.SplitHostPort`, host MUST be `127.0.0.1`, reject `0.0.0.0`, `:8765`, `192.168.x.x`, `::`) and archive root (`filepath.Abs` + `filepath.EvalSymlinks` to an absolute symlink-free path, reject empty/relative values, `MkdirAll` 0700 + writability check) in `pkg/ingest/server.go` per data-model.md §8, FR-001/FR-014/FR-015, research.md §2
- [x] T007 Implement HTTP server lifecycle (`type Server` with `http.ServeMux`, `NewServer(opts)`, `Run(ctx, opts) error`, routing for `POST /ingest` stub, `GET /healthz`, optional `GET /metrics`, server timeouts from `Options.Timeouts` per FR-020 — `ReadHeaderTimeout` 10s, `ReadTimeout` 30s, `WriteTimeout` 30s, `IdleTimeout` 120s; zero-valued fields fall back to these defaults — graceful shutdown via `http.Server.Shutdown` with 5s grace context on `ctx.Done()`) in `pkg/ingest/server.go` per FR-016/FR-017/FR-018/FR-020, research.md §1/§11/§13
- [x] T008 Implement bounded body + strict envelope parsing helper (`http.MaxBytesReader` with `opts.MaxRequestBytes`, `json.Decoder.UseNumber`, decode into `[]json.RawMessage`, trailing-data check via extra `dec.Decode`, empty body → 400, `[]` → 200 zeros, non-array → 400, `MaxBytesError` → 413) in `pkg/ingest/handler.go` per FR-002/FR-013, data-model.md §1, research.md §3/§4

**Checkpoint**: Foundation ready — server can start on `127.0.0.1:0` with injected listener, reject non-loopback at startup, and parse/validate envelope shape; user story implementation can now begin

---

## Phase 3: User Story 1 — Collector Delivers Batch to Archive (Priority: P1) 🎯 MVP

**Goal**: The receiver accepts a JSON array of `MessageRecord` objects, validates each record via `rawrecord.ValidateBytes`, derives destination via `RecordPath`/`DayBucket`, creates dirs (0700) and day files (0600), appends with `O_APPEND`+`fsync` under per-file lock, and returns `{accepted, duplicate, rejected, errors}`; `GET /healthz` returns liveness; `get-out ingest` CLI launches the server.

**Independent Test**: Start receiver with `t.TempDir()` as archive root on `127.0.0.1:0`, POST a JSON array of two valid `MessageRecord` objects whose `ts` values fall on `2026-12-04 UTC` (one with `redaction.redacted:false` carrying `classifier:"granite-guardian:8b"` + RFC3339 `classified_at`, one `redacted:true`), verify HTTP 200 `{"accepted":2,"duplicate":0,"rejected":0,"errors":[]}`, file `raw/{team}/{conversation}/2026/12/04.jsonl` exists with exactly two `\n`-terminated lines each passing `rawrecord.ValidateBytes` and matching `RecordPath`, second record spanning `2026-12-05` lands in its correct day file, `GET /healthz` returns `200 {"status":"ok"}`, and file mode `0600`/dirs `0700`.

- [x] T009 [US1] Implement per-record append path — decode/validate each `json.RawMessage` via `rawrecord.ValidateBytes`, derive path via `rawrecord.RecordPath` + `filepath.Join(archiveRoot, filepath.FromSlash(rel))`, `os.MkdirAll(dir, rawrecord.DirPerm)`, `os.OpenFile(path, O_APPEND|O_CREATE|O_WRONLY, rawrecord.FilePerm)`, single `Write(line+"\n")` per record with exactly one `Sync()` per file per request (after that request's last append to the file) before unlock, never temp-and-rename, handle `errors.Is(err, rawrecord.ErrInvalidID)` as `rejected` in `pkg/ingest/append.go` per FR-003/FR-005/FR-006/FR-007/FR-008, data-model.md §3/§6/§9, research.md §6/§9
- [x] T010 [US1] Implement `POST /ingest` handler core — parse envelope in array order (T008 helper), for each element: `ValidateBytes` → on fail `rejected` with `code:"validation"` + schema JSON Pointer, on pass derive path + acquire per-file lock (`locks.get(relPath)`), scan dedup (Phase 3 naive: just append; full dedup in US2), append via `append.go` helper, build `IngestResponse` with `accepted+duplicate+rejected == len(batch)` and `errors:[{index,reason,code}]` where `errors:[]` not `null`, return 200 even on partial `rejected`, 500 on `Sync`/`MkdirAll` failure (500 body carries per-file durable progress per data-model.md §2; already-durable files keep their records — append-only, no rollback, retry safe via dedup) in `pkg/ingest/handler.go` per FR-002/FR-003/FR-005/FR-011/FR-012, contracts/ingest-api.md, research.md §5/§10
- [x] T011 [US1] Wire request size limiting and content handling — `http.MaxBytesReader(w, r.Body, MaxRequestBytes)` before decode, map `*http.MaxBytesError` to `413 {"error":"request body too large: limit 10485760 bytes"}`, ignore `Content-Type` (still attempt JSON parse, MUST NOT reject on missing/wrong type), handle empty body `400 {"error":"empty request body"}`, empty array `[]` `200 {accepted:0,duplicate:0,rejected:0,errors:[]}`, non-array envelope `400 {"error":"invalid envelope: expected JSON array"}`, trailing data `400 {"error":"invalid JSON: ..."}`, non-object elements `→ rejected` per-element in `pkg/ingest/handler.go` per FR-002/FR-013, spec edge cases, research.md §3/§4
- [x] T012 [P] [US1] Implement `GET /healthz` handler returning `200 application/json {"status":"ok"}` with no auth and no record contents in `pkg/ingest/server.go` per FR-017, contracts/ingest-api.md
- [x] T013 [US1] Ensure UTC bucketing and append-only file growth — use `rawrecord.DayBucket(ts)` (UTC, not local) for path, verify `O_APPEND` single `write(2)` per line under lock, verify existing lines never modified/reordered/removed, file only grows, final line always `\n`-terminated, add edge-case handling for `ts` on midnight boundary and `Content-Type` tolerance in `pkg/ingest/handler.go` and `pkg/ingest/append.go` per FR-007/FR-012, spec edge cases, research.md §9
- [x] T014 [P] [US1] Implement `get-out ingest` cobra command with flags `--addr` (default `127.0.0.1:8765`, host MUST be `127.0.0.1`), `--archive-root` (default `~/.get-out`; resolved via `filepath.Abs` + `filepath.EvalSymlinks` to an absolute symlink-free path at startup, empty/relative values rejected, `MkdirAll` 0700 + writability check, fail fast; raw tree at `<archive-root>/raw/`), `--max-request-bytes` (default `10485760`), `--metrics` bool, thin `Options` delegation to `pkg/ingest.Run`, startup info logging of listening address + archive root in `internal/cli/ingest.go` per FR-015/FR-016/FR-019, contracts/cli.md, research.md §11
- [x] T015 [US1] Register ingest subcommand in CLI root (`rootCmd.AddCommand(newIngestCmd())`) and wire global persistent flags inheritance (`--config`, `--no-keyring`, `--verbose`, `--debug`) with correct help text in `internal/cli/root.go` and `internal/cli/ingest.go` per FR-019
- [x] T016 [US1] Add signal-aware context handling — `signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)` in `internal/cli/ingest.go` Run, pass to `ingest.Run`, verify `Run` drains in-flight `POST /ingest` handlers (lock→scan→append→fsync→unlock) before `Shutdown` returns, new connections refused within 1s, exit 0 on SIGTERM, exit 1 on startup validation failure in `internal/cli/ingest.go` and `pkg/ingest/server.go` per FR-016, research.md §13

**Checkpoint**: At this point, User Story 1 is fully functional — a collector can POST batches through an SSH tunnel to `127.0.0.1:8765` and records land durably in the correct `raw/` day files with correct perms; verify with quickstart.md steps 1–3

---

## Phase 4: User Story 2 — Idempotent Replay Protects Archive (Priority: P1)

**Goal**: Replaying the same batch writes nothing new; duplicates are detected via `rawrecord.DedupKey(conversation_id/ts/content_sha256)` against on-disk state (skipping torn final line) and within-batch keys; existing file bytes are byte-identical after duplicate/rejected requests; file only grows.

**Independent Test**: POST a batch of three valid distinct records, verify `accepted:3`; POST the identical batch again and verify `accepted:0,duplicate:3,rejected:0`, day file byte size unchanged, `bytes.Equal(before, after)` with identical prefix; POST batch `[A,B,C]` where A,B already exist and C is new → `accepted:1,duplicate:2` and only C appended; POST batch with two identical dedup keys internally → first `accepted` second `duplicate` same response, one line written; verify torn-write handling (append torn line failing `ValidateBytes` then POST matching dedup key → accepted because torn not in dedup set).

- [x] T017 [US2] Implement on-disk dedup scan helper — `os.Open` day file if exists, `bufio.Scanner` over lines, `rawrecord.ValidateBytes(line)` per line (skip any line failing validation as torn — though per spec only final line can be torn, defensively skip all invalid), extract `conversation_id/ts/content_sha256` via light unmarshal or `DedupKey` on decoded record, build `existingKeys map[string]struct{}` (key = `conversation_id/ts/content_sha256`) in `pkg/ingest/append.go` per FR-010, data-model.md §5, research.md §8
- [x] T018 [US2] Implement within-batch + on-disk dedup check in handler — maintain `batchKeys map[string]struct{}` per request, for each valid record compute `DedupKey`, if key in `batchKeys` → `duplicate` (`code:"duplicate"`, `reason:"duplicate record"`), else if key in `existingKeys` → `duplicate`, else append and insert into `batchKeys`, ensure `accepted+duplicate+rejected == len(batch)` and `errors` lists duplicates with `index` in `pkg/ingest/handler.go` per FR-010/FR-011, data-model.md §5
- [x] T019 [US2] Enforce append-only invariant in dedup path — ensure no read-modify-write of prior lines, no truncation, no compaction, file only grows; after any fully-duplicate or fully-rejected batch the file holds exactly N bytes and `bytes.Equal(prefixBefore, prefixAfter)` with prefix being entire pre-request content, add verification helper for tests in `pkg/ingest/append.go` per FR-012, SC-004, spec edge cases
- [x] T020 [US2] Expand per-file lock scope to correctly serialize dedup race — hold `locks.get(relPath).Lock()` for entire `scan → check → append → fsync` sequence so two concurrent POSTs scanning before either appends cannot both write same dedup key; release only after `Sync`+`Close` in `pkg/ingest/append.go` per FR-009/FR-010, research.md §7

**Checkpoint**: At this point, User Stories 1 AND 2 work — replaying any batch is safe, archive is provably append-only; verify with quickstart.md step 3 replay and SC-002

---

## Phase 5: User Story 3 — Guard Against Unfiltered Collector (Priority: P2)

**Goal**: Records with `redaction.redacted==false` that lack classifier proof are rejected with distinct `missing classifier metadata` reason; valid classified unredacted records pass; malformed schema, oversized bodies, and path-traversal identifiers are rejected with per-record errors and 413/400; no unfiltered content or traversal file is ever written.

**Independent Test**: POST batch mixing (a) valid classified unredacted (`redaction:{redacted:false,categories:[],classifier:"granite-guardian:8b",classified_at:"2026-12-04T10:00:00Z"}`) → accepted, (b) unclassified `redaction:{redacted:false,classifier:"",classified_at:"2026-12-04T10:00:00Z"}` → rejected `classifier_guard`, (c) `schema_version:2` → rejected `validation`, (d) `team_id:"../../etc"` failing `^[A-Z0-9]+$` → rejected `invalid_id`; verify only (a) appended and response lists specific reasons for (b)–(d); POST body >10 MiB → 413 with no writes; POST `team_id:"../../etc"` verified no file outside `raw/` created.

- [x] T021 [P] [US3] Implement redaction classifier guard function — check when `redaction.redacted == false`: `strings.TrimSpace(classifier) != ""`, `time.Parse(time.RFC3339, classified_at) == nil` must succeed, `len(categories) == 0`, otherwise return error `missing classifier metadata: ...`; when `redacted == true` skip entirely (schema still applies via ValidateBytes) in `pkg/ingest/guard.go` per FR-004, data-model.md §4, research.md §5
- [x] T022 [US3] Integrate guard into handler processing order — after `ValidateBytes` passes, unmarshal `redaction` field or decode full record to check `redacted`, if false run `guard.Check`, on failure mark `rejected` with `Code:"classifier_guard"` and `Reason:"missing classifier metadata: <detail>"`, do not derive path or attempt write in `pkg/ingest/handler.go` per FR-003/FR-004, research.md §5
- [x] T023 [US3] Enhance per-record error taxonomy and response completeness — map `ValidateBytes` failure → `Code:"validation"` + schema JSON Pointer reason, `ErrInvalidID` from `RecordPath` → `Code:"invalid_id"`, `classifier_guard` failure → `Code:"classifier_guard"`, duplicate → `Code:"duplicate"`, ensure every `rejected`/`duplicate` has `Index` (array position) + `Reason`, `errors` array always complete, `accepted+duplicate+rejected == len(batch)` even for all-rejected batches returning 200 in `pkg/ingest/response.go` and `pkg/ingest/handler.go` per FR-011, contracts/ingest-api.md
- [x] T024 [US3] Handle guard bypass and schema edge cases — verify `redaction.redacted:true` with empty categories + absent classifier is ACCEPTED (guard skipped, schema's own rules via ValidateBytes handle it), `schema_version` other than 1 rejected via ValidateBytes, `collected_at` RFC3339 + required keys missing rejected, `redacted:false` with non-empty `categories` rejected via guard, `collector_host`/`collected_at` malformed rejected in `pkg/ingest/guard.go` and `pkg/ingest/handler.go` per FR-003/FR-004, spec edge cases
- [x] T025 [US3] Verify oversized and traversal rejection leaves no writes — body > `MaxRequestBytes` → `413 {"error":"request body too large: limit 10485760 bytes"}` before any decode or file touch, `team_id`/`conversation_id` failing `^[A-Z0-9]+$` → `rejected` and assert archive root contains no new entry outside `raw/` (walk `archiveRoot` and ensure only `raw/` subtree exists), symlink escape: plant a symlink on a derived write path (parent dir or day file pointing outside `archiveRoot`), POST a valid record → `rejected` (`path_symlink`) with no bytes written through the link and the symlink target untouched in `pkg/ingest/handler.go` and `pkg/ingest/append.go` per FR-005/FR-013/FR-014, SC-006/SC-007, data-model.md §6 symlink defense

**Checkpoint**: At this point, User Stories 1–3 work — unfiltered collector bugs cannot silently archive sensitive text; verify with quickstart.md steps 4–6 and SC-005/SC-007

---

## Phase 6: User Story 4 — Concurrent Writers (Priority: P2)

**Goal**: Concurrent `POST /ingest` requests targeting the same UTC day file never interleave bytes mid-record; every line remains valid newline-terminated JSON passing `ValidateBytes`; concurrent POSTs to disjoint day files proceed in parallel (per-file not global lock); dedup races are correctly serialized (same key from concurrent POSTs → one accepted, one duplicate).

**Independent Test**: Launch 20 parallel clients each POSTing a distinct valid record (distinct `content_sha256` and `ts` but same `team_id/conversation_id/yyyy/mm/dd`) to the same day file via `golang.org/x/sync/errgroup`, verify file contains exactly 20 lines each parsing as JSON + `ValidateBytes`, no line contains bytes from two records; repeat with 10 clients same file; verify two concurrent POSTs to different day files do not block each other (parallel timing); verify two concurrent POSTs with same dedup key → total one line, one `accepted` one `duplicate`.

- [x] T026 [US4] Harden per-file lock registry for contention — use `sync.Map LoadOrStore` pattern to safely reuse `*sync.Mutex` per `raw/T/C/yyyy/mm/dd.jsonl` key, ensure mutex not copied after first use, verify per-file granularity (disjoint keys have independent mutexes) not global, add `func (l *locks) get(path string) *sync.Mutex` correctly in `pkg/ingest/lock.go` per FR-009, data-model.md §7, research.md §7
- [x] T027 [US4] Ensure append atomicity and torn-write resilience under concurrency — guarantee single `f.Write(line+"\n")` per record (no buffered writer splitting across syscalls), `O_APPEND` + single `Sync` per file per request before unlock, `f.Close` before unlock, verify existing torn final line (failing `ValidateBytes`) is skipped for dedup and not treated as existing key, new appends go after torn line without truncating in `pkg/ingest/append.go` per FR-007/FR-008/FR-010, research.md §8/§9, spec torn-write edge case
- [x] T028 [P] [US4] Add concurrency integration test: same-file parallel appends — start server on `127.0.0.1:0` with temp archive, launch N=20 goroutines each POSTing 1 distinct valid record for same day file, verify file has exactly N lines, each line `ValidateBytes`-valid, no interleaved bytes, file size = sum of line lengths in `pkg/ingest/server_test.go` per SC-003, US4 acceptance 1
- [x] T029 [US4] Add disjoint-file and dedup-race concurrency tests — (a) 2 concurrent POSTs to different day files (`T123/C456/2026/12/04` vs `T999/C999/2026/12/04` vs `T123/C456/2026/12/05`) verify both succeed and don't block (timed), (b) 2 concurrent POSTs carrying same dedup key → one results in `accepted:1` the other `duplicate:1` and file has 1 line, (c) second POST arriving while first holds lock waits rather than interleaving or spurious failure in `pkg/ingest/server_test.go` per FR-009/FR-010, US4 acceptance 2–3, SC-003

**Checkpoint**: All user stories functional — concurrent collector workers can safely POST in parallel; verify SC-003 and spec US4 acceptance criteria

---

## Phase 7: Polish & Cross-Cutting Concerns

**Purpose**: Optional metrics, graceful shutdown hardening, security/permissions audit, documentation, and end-to-end validation

- [x] T030 [P] Implement optional `GET /metrics` Prometheus text exposition — in-memory `sync/atomic.Int64` counters `getout_ingest_batches_total`, `getout_ingest_records_accepted_total`, `getout_ingest_records_duplicate_total`, `getout_ingest_records_rejected_total` incremented in handler, rendered as `# HELP`/`# TYPE` + `counter` text format (no `prometheus/client_golang` dep, hand-rolled), return `200 text/plain; version=0.0.4` when `--metrics` enabled else `404` in `pkg/ingest/metrics.go` and `pkg/ingest/server.go` per FR-018, data-model.md §10, research.md §12
- [x] T031 Implement SIGTERM/SIGINT graceful drain with bounded grace — `Run` stops accepting new connections on `ctx.Done()`, in-flight handlers complete `lock→scan→append→fsync→unlock` (bounded 5s `context.WithTimeout` for `Server.Shutdown`), beyond grace MAY close connections, log shutdown at info level, verify with `context.WithCancel` simulating SIGTERM in `pkg/ingest/server.go` and `internal/cli/ingest.go` per FR-016, SC-008, research.md §1/§13
- [x] T032 Audit security invariants — assert record content fields never used for shell/SQL/template construction, no `os/exec`, symlink-safe path derivation per data-model.md §6 (archive root resolved absolute+symlink-free at startup; `os.Lstat` walk of every path component under the resolved root before `MkdirAll`/open; a symlink component → record rejected `path_symlink`, never followed), `filepath.Join` + `filepath.FromSlash(rel)` only after `RecordPath` validation, never `path.Join` with raw fields, all record content treated as untrusted data, error reasons and logs never embed record content (only indices, schema pointers, codes, dedup-key components per FR-014), add defensive comment citing FR-014 in `pkg/ingest/handler.go` and `pkg/ingest/append.go` per FR-014
- [x] T033 Verify filesystem permission invariants — `os.MkdirAll(dir, rawrecord.DirPerm)` (0700) and `os.OpenFile(..., rawrecord.FilePerm)` (0600) always, existing dirs/files modes not lowered on subsequent appends, `stat` checks in tests assert `0600` file + `0700` dirs after multi-batch sequence, handle disk-full/`Sync` failure → `500` with per-file durable progress in the body (data-model.md §2) and no `accepted` reported for failed records in `pkg/ingest/append.go` per FR-006/FR-008, spec recovery edge case
- [x] T034 [P] Update documentation and verify coverage floor — update `README.md` (get-out ingest usage, flags, quickstart curl examples), `AGENTS.md` (project structure `pkg/ingest/`, build/run commands), run `go test -race -count=1 -coverprofile=coverage.out ./pkg/ingest/...` and assert ≥80% line coverage for `pkg/ingest/...`, ensure `go vet ./...` passes, sync `spec.md`/`plan.md` if any API drift in repo root and `pkg/ingest/` per constitution IX, plan.md testing strategy; the unbound-force/website documentation gate does not apply (get-out is a standalone CLI, not UF hero tooling — no website issue required; README.md + AGENTS.md are the documentation of record)
- [x] T035 Run end-to-end quickstart validation — execute all 8 steps in `quickstart.md` (temp archive start, POST valid batch, replay idempotent, guard rejection, size limit 413, loopback enforcement, shutdown + permission checks, `go test -race -count=1 ./...`), capture curl/server logs, verify SC-001 (100 records <2s loopback), SC-002 (replay byte-size unchanged), SC-003 (20 parallel), SC-004 (prefix unchanged), SC-005 (classifier guard), SC-006 (413 <1s), SC-007 (no traversal file), SC-008 (SIGTERM drain) in repo root per spec Success Criteria

---

## Dependencies & Execution Order

### Phase Dependencies

- **Setup (Phase 1)**: No dependencies — can start immediately
- **Foundational (Phase 2)**: Depends on Setup completion — BLOCKS all user stories
- **User Stories (Phase 3+)**: All depend on Foundational phase completion
  - US1 (P1) is the MVP and has no story dependencies — implement first
  - US2 (P1) depends on US1's handler + append path (adds dedup to US1's append)
  - US3 (P2) depends on US1's validation path (adds guard layer)
  - US4 (P2) depends on US1's append + US2's dedup + Foundational locks (concurrent correctness)
  - US3 and US4 can proceed in parallel after US1+US2 if staffed, but US4 benefits from US2's dedup scan being correct under lock
- **Polish (Phase 7)**: Depends on all desired user stories being complete; metrics (T030) and coverage (T034) can start earlier in parallel

### User Story Dependencies

- **User Story 1 (P1) — Collector Delivers Batch**: Can start after Foundational (Phase 2) — No dependencies on other stories; provides base handler + CLI + healthz
- **User Story 2 (P1) — Idempotent Replay**: Depends on US1 (extends handler's append path with dedup scan + within-batch set + append-only invariant); independently testable by replaying US1's batches
- **User Story 3 (P2) — Guard Against Unfiltered Collector**: Depends on US1 (extends validation with classifier guard) and logically independent of US2 dedup, but should be implemented after US1 (can be parallel with US2); independently testable by mixing valid/invalid records
- **User Story 4 (P2) — Concurrent Writers**: Depends on US1+US2+Foundational locks (requires correct per-file locking + dedup + O_APPEND); independently testable via parallel client harness

### Within Each User Story

- Tests (if included) should be written to drive the handler contract before final implementation — but for this receiver, integration tests via `httptest`/`127.0.0.1:0` listener are the acceptance harness
- Response types before handler logic
- Validation before path derivation before dedup before append
- Append durability before reporting `accepted`
- Story complete and its checkpoint validated before moving to next priority

### Parallel Opportunities

- **Within Setup**: T001 (skeleton) sequential; T002 (vet) can run in parallel with T001 if directory exists
- **Within Foundational**: T004 (response.go) and T005 (lock.go) can run in parallel (different files, no deps) — marked [P]
- **Within US1**: T012 (healthz) and T014 (CLI) can run in parallel with handler tasks (different files) — marked [P]
- **Within US3**: T021 (guard.go) can run in parallel (standalone file) — marked [P]
- **Within US4**: T028 and T029 both write `pkg/ingest/server_test.go`, so they run sequentially (MP-017 same-file rule); only T028 is marked [P]
- **Within Polish**: T030 (metrics.go) and T034 (docs) can run in parallel — marked [P]
- **Across stories after Foundational**: US3 guard logic and US4 lock hardening can be developed in parallel once US1's base handler exists (different files/concerns)
- **Different user stories**: With multiple developers, after Foundational completes, assign Developer A→US1, Developer B→US3 (guard is isolated in guard.go + handler hook), Developer C→US4 locks — but US2's dedup integration should land before US4's race tests for correct semantics

---

## Parallel Example: User Story 1 (MVP)

```bash
# Validate US1 independently after Foundational completion:
# 1. Build and start on ephemeral port with temp archive
go build -o get-out ./cmd/get-out
TMPDIR=$(mktemp -d)
./get-out ingest --addr 127.0.0.1:8765 --archive-root "$TMPDIR" &
PID=$!; sleep 1

# 2. Test POST batch (FR-002/FR-003/FR-005) — 2 valid records same UTC day
curl -s -X POST http://127.0.0.1:8765/ingest -H 'Content-Type: application/json' --data-binary @records.json
# → {"accepted":2,"duplicate":0,"rejected":0,"errors":[]}
ls "$TMPDIR/raw/T123/C456/2026/12/04.jsonl"  # exists, 2 lines

# 3. Test cross-day bucketing (FR-005 via DayBucket)
curl -s -X POST http://127.0.0.1:8765/ingest --data-binary @cross-day.json
# → {"accepted":2,...} with records in 2026/12/04.jsonl and 2026/12/05.jsonl

# 4. Test healthz (FR-017) + permissions (FR-006)
curl -s http://127.0.0.1:8765/healthz  # → {"status":"ok"}
stat -c '%a' "$TMPDIR/raw/T123/C456/2026/12/04.jsonl"  # 600
stat -c '%a' "$TMPDIR/raw/T123"                         # 700

# 5. Test empty edge cases
curl -s -X POST http://127.0.0.1:8765/ingest --data-binary @- <<< '[]'
# → {"accepted":0,"duplicate":0,"rejected":0,"errors":[]}
curl -s -X POST http://127.0.0.1:8765/ingest --data-binary @- <<< ''
# → 400 empty request body

kill -TERM $PID; wait $PID; rm -rf "$TMPDIR"

# Parallel dev tasks for US1:
# Task A: handler + append logic (handler.go, append.go)
# Task B: healthz endpoint (server.go)
# Task C: CLI command (internal/cli/ingest.go)
```

## Parallel Example: User Story 2 (Idempotent Replay)

```bash
# Replay safety after US1 is green:
TMPDIR=$(mktemp -d)
./get-out ingest --addr 127.0.0.1:8765 --archive-root "$TMPDIR" & PID=$!
curl -s -X POST http://127.0.0.1:8765/ingest --data-binary @batch3.json  # → accepted:3
SIZE1=$(wc -c < "$TMPDIR/raw/T123/C456/2026/12/04.jsonl")
curl -s -X POST http://127.0.0.1:8765/ingest --data-binary @batch3.json  # → accepted:0 duplicate:3
SIZE2=$(wc -c < "$TMPDIR/raw/T123/C456/2026/12/04.jsonl"); [ "$SIZE1" = "$SIZE2" ] && echo "SC-002 pass"
# Mixed: curl --data-binary @mixed.json  # → accepted:1 duplicate:2 (A,B existed + C new)
# Torn: append broken line to day file then POST matching key → accepted (torn skipped)
kill -TERM $PID; wait $PID; rm -rf "$TMPDIR"
```

## Parallel Example: User Story 3 (Guard)

```bash
# Guard after US1:
# Valid classified unredacted → accepted
curl -s -X POST http://127.0.0.1:8765/ingest --data-binary @classified-unredacted.json
# → {"accepted":1,"duplicate":0,"rejected":0}

# Unclassified → rejected classifier_guard
curl -s -X POST http://127.0.0.1:8765/ingest --data-binary @unclassified.json
# → {"accepted":0,"rejected":1,"errors":[{"index":0,"reason":"missing classifier metadata...","code":"classifier_guard"}]}

# Oversized → 413 no writes, traversal → rejected invalid_id no outside file
curl -s -i -X POST http://127.0.0.1:8765/ingest --data-binary @/tmp/big.json | head -1  # → 413
curl -s -X POST http://127.0.0.1:8765/ingest --data-binary @traversal.json  # → rejected, no file outside raw/
```

## Parallel Example: User Story 4 (Concurrent Writers)

```bash
# Concurrency after US1+US2+locks:
# 20 parallel distinct records same day file → 20 lines
go test -run TestConcurrentAppends_SameDayFile -count=1 -race ./pkg/ingest -v
# → PASS: 20 lines, each ValidateBytes, no interleaving

# Dedup race: 2 concurrent same dedup key → 1 line
go test -run TestConcurrentAppends_DedupRace -count=1 -race ./pkg/ingest -v
# → PASS: accepted:1 duplicate:1 in one response set

# Disjoint files parallel
go test -run TestConcurrentAppends_DisjointDayFiles -count=1 -race ./pkg/ingest -v
# → PASS: both files complete without blocking
```

---

## Implementation Strategy

### MVP First (User Story 1 Only)

1. Complete Phase 1: Setup → ingest package skeleton exists, rawrecord vet passes
2. Complete Phase 2: Foundational (CRITICAL — blocks all stories) → Server can bind 127.0.0.1, parse envelope, return healthz
3. Complete Phase 3: User Story 1 → Collector batch lands durably, healthz works, CLI works
4. **STOP and VALIDATE**: Run US1 independent test (POST 2 valid records, cross-day, healthz, perms, empty cases, loopback rejection `0.0.0.0:8765` error)
5. Deploy/demo if ready — ingest is the sole writer to `raw/`; SQLite/MCP have data to read

### Incremental Delivery

1. Complete Setup + Foundational → Foundation ready (T001–T008)
2. Add User Story 1 → Test independently → Deploy/Demo (MVP!) (T009–T016)
3. Add User Story 2 → Test replay/append-only → Deploy/Demo (T017–T020) — now retries are safe
4. Add User Story 3 → Test guard/traversal/size → Deploy/Demo (T021–T025) — now archive is protected from unfiltered collector
5. Add User Story 4 → Test concurrent writers → Deploy/Demo (T026–T029) — now parallel collectors safe
6. Polish → metrics, drain hardening, docs, coverage gate (T030–T035)

Each story adds value without breaking previous stories: US1 writes, US2 dedups, US3 guards, US4 scales, Polish observes.

### Parallel Team Strategy

With multiple developers after Foundational:

1. Team completes Setup + Foundational together (T001–T008)
2. Once Foundational is done:
   - Developer A: User Story 1 (handler + append + CLI) — T009–T016
   - Developer B: User Story 3 (guard.go is isolated) — can start T021 in parallel with A, then integrate T022 after A's handler lands
   - Developer C: Foundational locks hardening for US4 — can start T026 (lock.go) in parallel with A
3. Once US1 merges:
   - Developer A → US2 (dedup scan) T017–T020
   - Developer B → finish guard integration T022–T025
   - Developer C → concurrency tests T028–T029 (requires A's handler + A2's dedup under lock)
4. Stories integrate sequentially on `main`: US1 → US2 → US3/US4 → Polish

---

## Task Count Summary

- **Total tasks**: 35 (T001–T035)
- **Phase 1 Setup**: 3 tasks
- **Phase 2 Foundational**: 5 tasks (2 parallel)
- **Phase 3 US1 (P1) MVP**: 8 tasks (2 parallel)
- **Phase 4 US2 (P1)**: 4 tasks
- **Phase 5 US3 (P2)**: 5 tasks (1 parallel)
- **Phase 6 US4 (P2)**: 4 tasks (1 parallel)
- **Phase 7 Polish**: 6 tasks (2 parallel)
- **Parallel opportunities**: 8 tasks marked [P] across 5 phases; they can run in parallel when staffing allows

## Independent Test Criteria Per Story

- **US1 — Collector Delivers Batch**: Start on `127.0.0.1:0` with `t.TempDir()`, POST 2 valid records same UTC day → `accepted:2` + file with 2 `ValidateBytes` lines at `RecordPath`, cross-day → 2 day files, `GET /healthz` → `200 {"status":"ok"}`, perms `0600`/`0700`, `[]` → zeros, empty body → 400, non-loopback `--addr` → startup error
- **US2 — Idempotent Replay**: Replay same batch 3 records twice → second `accepted:0,duplicate:3` + file size unchanged + prefix identical; mixed `[A(existing),B(existing),C(new)]` → `accepted:1,duplicate:2` only C appended; within-batch duplicate → one `accepted` one `duplicate`; torn final line skipped for dedup
- **US3 — Guard Against Unfiltered**: Mixed batch `(classified unredacted → accepted, unclassified → rejected classifier_guard, schema_version:2 → rejected validation, team_id:"../../etc" → rejected invalid_id)` only classified written with specific per-record errors; oversized >10MiB → 413 no writes; traversal → no file outside `raw/`
- **US4 — Concurrent Writers**: 20 parallel distinct records same day → 20 valid lines no interleaving; 10 concurrent same file → sum of unique; disjoint files parallel no blocking; same dedup key concurrent → 1 line, one `duplicate`; torn-write not masking duplicate

## Suggested MVP Scope

**Just User Story 1 (T001–T016)** is the MVP — it delivers the only write path to the archive. Without it no records land on lap1 and the entire v2 pipeline (SQLite, MCP, backfill) has nothing to read. US1 alone satisfies SC-001, SC-004, SC-006–SC-008 partially, FR-001–003, FR-005–008, FR-011–013, FR-015–017, FR-019, and the 5 basic edge cases.

Recommended incremental cut: MVP = Phase 1 + Phase 2 + US1 (16 tasks). Add US2 (dedup) immediately after as P1 — together they cover replay safety (SC-002) and should be considered MVP+1 before any production batch replay.

## Format Validation

- All 35 tasks follow checklist format: `- [ ] [TaskID] [P?] [Story?] Description with file path` ✅
- Task IDs are sequential T001–T035 in execution order ✅
- [P] marker only on parallelizable tasks (different files, no deps on incomplete tasks) ✅
- [Story] label ([US1]–[US4]) present on all user-story phase tasks, absent on Setup/Foundational/Polish ✅
- Each task includes exact file path (`pkg/ingest/...`, `internal/cli/...`, `repo root`) ✅
- No vague tasks, no same-file conflicts for [P] tasks ✅
- Dependencies section and parallel examples included ✅

## Notes

- [P] tasks = different files, no dependencies (safe to parallelize)
- [Story] label maps task to specific user story for traceability to spec.md acceptance scenarios
- Each user story is independently completable and testable via its Independent Test harness
- FR-014 security mandate (no shell/SQL/template from record fields) is enforced throughout but explicitly audited in T032
- Verify tests fail before implementing when using TDD: `go test -run <TestName> -count=1` should fail before handler exists
- Commit after each task or logical group (e.g., after Foundational, after each US checkpoint)
- Stop at any checkpoint to validate story independently via quickstart.md steps
- Avoid: vague tasks, same-file conflicts for parallel tasks, cross-story dependencies that break independence

