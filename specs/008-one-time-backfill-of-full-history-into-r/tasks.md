# Tasks: One-Time Backfill of Full History into raw JSONL

**Input**: Design documents from `/specs/008-one-time-backfill-of-full-history-into-r/`
**Prerequisites**: plan.md, spec.md, research.md, data-model.md, contracts/collect.md, contracts/calibrate.md, contracts/verify.md, quickstart.md

## Format: `[ID] [P?] [Story] Description`

- **[P]**: Can run in parallel (different files, no dependencies)
- **[Story]**: Which user story this task belongs to (e.g., US1, US2, US3)
- Include exact file paths in descriptions

---

## Phase 1: Setup (Shared Infrastructure)

**Purpose**: Project initialization and prerequisite verification

- [x] T001 Verify existing collect contract still passes `go test -race -count=1 ./...` in repo root
- [x] T002 [P] Document interim batch-size constants and their values in `specs/008-one-time-backfill-of-full-history-into-r/research.md` (research §2 interim defaults)
- [x] T003 [P] Create requirements checklist entry for FR-001..FR-015 in `specs/008-one-time-backfill-of-full-history-into-r/checklists/requirements.md`

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: Shared helpers and validation that all user stories depend on — MUST complete before any story work

**⚠️ CRITICAL**: No user story work can begin until this phase is complete

- [x] T004 Add batch flag validation helper `validateBatchSize(name string, v int) error` (1..500 bounded, clear error string) in `internal/cli/collect.go`
- [x] T005 Add `collectRedactBatchSize` and `collectIngestBatchSize` package vars with defaults from `pkg/batch` constants (`DefaultRedactBatchSize` 100, `DefaultIngestBatchSize` 50 interim — single source per data-model §3 defaults table) and `init()` flag wiring (`--redact-batch-size`, `--ingest-batch-size`) in `internal/cli/collect.go`
- [x] T006 Add batch defaults announcement log line `collect: batch sizes — redact <r>/call, ingest <i>/POST` at start of `collectRun` in `internal/cli/collect.go` (FR-005, logged only when `hasPush`)
- [x] T007 Extend or document reuse of existing `Exit*` values for calibrate/verify in `internal/cli/exitcodes.go`
- [x] T008 Create shared test helper `resetCollectFlags(t *testing.T)` coverage for new batch flags in `internal/cli/collect_flags_test.go` (CS-007 deviation per plan E2E isolation)
- [x] T009 Create skeleton for `validateBatchSize` rejecting 0, -1, 501 and accepting 1, 100, 500 in `internal/cli/collect_flags_test.go`

**Checkpoint**: Foundation ready — user story implementation can now begin in parallel

---

## Phase 3: User Story 1 — Batch the Full-History Backfill (Priority: P1) 🎯 MVP

**Goal**: Operator runs `get-out collect --full` over all 39 conversations with Granite Guardian redaction via batched POSTs — collapsing ~80K Ollama calls to ~800 and seeding `raw/` without Google Docs import (FR-001, FR-002, FR-003, FR-008, FR-009, FR-010, FR-012, FR-015)

**Independent Test**: Run `get-out collect --full` against 2–3 conversations with a fake Ollama classifier that counts `Classify` calls; assert one `Classify` call covers `chunkSize` records and ingest receives batched bare-array POSTs with redaction provenance.

### Tests for User Story 1

- [ ] T010 [US1] Unit test for `batchingEmitter` buffer and flush triggers in `pkg/batch/emitter_test.go` (fill → flush, conversation boundary → flush, `Flush()` at end) — no [P]: same file as T011–T013, run sequentially
- [ ] T011 [US1] Unit test for `batchingEmitter` ack-gated state promotion and per-batch durable persistence in `pkg/batch/emitter_test.go` (staged `map[convID]batchStaging` promoted only on ack, `StateStore.Save` called per acked batch so the on-disk state file reflects each ack immediately, discarded on failure — including `Save` failure after an ack: run aborts, promotion discarded, checkpoint not advanced, re-run re-collects per spec Edge Cases — byte-equal on empty)
- [ ] T012 [US1] Unit test for `batchingEmitter` fail-closed redaction in `pkg/batch/emitter_test.go` (`RedactBatch` error → no POST, exit 6, no state advance)
- [ ] T013 [US1] Unit test for `batchingEmitter` classifier call count in `pkg/batch/emitter_test.go` (200 records at chunkSize 100 → ≤2 Classify calls)
- [ ] T014 [P] [US1] Integration test for `collect --full` with batch flags wiring in `internal/cli/collect_test.go` (new flags validated before Slack/tunnel, defaults logged, exit 2 on zero/negative)

### Implementation for User Story 1

- [ ] T015 [P] [US1] Define `batchStaging{ greatestSeen string, threadLatest map[string]string }` type, `batchingEmitter` struct, and `DefaultRedactBatchSize`/`DefaultIngestBatchSize` interim constants (single source per data-model §3 defaults table) in `pkg/batch/emitter.go` per data-model §8
- [ ] T016 [US1] Implement `batchingEmitter.Emit(ctx, r *rawrecord.MessageRecord) error` in `pkg/batch/emitter.go` (validate via `rawrecord.Validate`, buffer, accumulate `staged` via `laterSlackTS`/`latestReply` logic, flush when `len(buf)==ingestBatchSize` or conversation boundary detected)
- [ ] T017 [US1] Implement `batchingEmitter.Flush(ctx) error` in `pkg/batch/emitter.go` (clone → `redactor.RedactBatch` per `redactBatchSize` chunks → `pusher.PostBatch` bare JSON array → `validateAck` accounting `accepted+duplicate+rejected==batchLen` and `rejected==0` → promote via `state.promoteConversation` per staged entry → immediate `StateStore.Save` (0600 atomic temp+rename) so each acked batch is durable across process death, discard on failure without Save)
- [ ] T018 [US1] Wire `batchingEmitter` behind `ingestBatchSize > 1` branch in `collectRun` in `internal/cli/collect.go` (preserve `pushingEmitter` when `collectIngestBatchSize==1`; pass `redactor` with `redact.WithChunkSize(collectRedactBatchSize)`, `state`, and the run's `StateStore` from collector options; share single `mgr.Ensure` tunnel for all batches per FR-012) — `internal/cli` stays thin cobra wiring; emitter domain logic lives in `pkg/batch`
- [ ] T019 [US1] Add per-conversation start log `collect: <conv> [name] — streaming from <oldest|ts> (<reason>)` in `pkg/batch/emitter.go` or `internal/cli/collect.go`
- [ ] T020 [US1] Add per-batch progress log `collect: <conv> batch <i>/<total> — <n> records, classify <ms>ms, ingest <a>/<d>/<r> (acked|failed: <class>)` in `pkg/batch/emitter.go` (FR-013, no message text per MR-FR-001)
- [ ] T021 [US1] Extend `formatCollectSummary` in `internal/cli/collect.go` with batch fields `— <batches> batches, avg classify <ms>ms, <redacted> redacted / <clean> clean` and update global summary `— <records> records, <batches> batches`
- [ ] T022 [US1] Ensure `collectRun` returns correct exit codes per updated contract in `internal/cli/collect.go` (batch rejected → exit 5 per FR-008, classifier error in batch → exit 6 per FR-002, batch size flag error → exit 2 per FR-003, precedence auth 4 > transport 5 > classifier 6 > partial 7)
- [ ] T023 [US1] Add `--json-logs` batch fields `batchIndex`, `batchSize`, `classificationMs`, `ingestResult{accepted,duplicate,rejected}` in `pkg/batch/emitter.go`
- [ ] T024 [US1] Add E2E test for SC-001 batched backfill in `internal/cli/collect_e2e_test.go` (temp archive root ingest on 127.0.0.1:0, fake Slack + fake classifier, `--ingest-batch-size 50` → day files written with redaction provenance block)

**Checkpoint**: At this point, batched `collect --full` is fully functional and testable independently — MVP complete

---

## Phase 4: User Story 2 — Calibrate Ollama Throughput on M1 (Priority: P1)

**Goal**: Operator runs `get-out calibrate` to measure Ollama throughput at multiple batch sizes and receives a recommended batch size and pacing for the backfill (FR-004, FR-005)

**Independent Test**: Run `get-out calibrate` against a live or stub Ollama with synthetic messages; assert it outputs a throughput table and recommended batch size without touching `raw/` or checkpoint state.

### Tests for User Story 2

- [ ] T025 [US2] Unit test for throughput aggregation (msgsPerSec, p50/p95, errorRate) in `internal/cli/calibrate_test.go` — no [P]: same file as T026–T028, run sequentially
- [ ] T026 [US2] Unit test for recommendation logic (highest throughput at errorRate<5% and p95<30s, tie-break smallest) in `internal/cli/calibrate_test.go`
- [ ] T027 [US2] Unit test for calibrate flag validation in `internal/cli/calibrate_test.go` (`--batch-sizes` entry 0/>500/NaN → exit 2, `--iterations` 0/>10 → exit 2, `--endpoint` not http(s) URL with host → exit 2)
- [ ] T028 [US2] Unit test asserting calibrate does not write to `raw/` or advance checkpoint in `internal/cli/calibrate_test.go`

### Implementation for User Story 2

- [ ] T029 [P] [US2] Define `calibrateOptions{ Endpoint, Model, BatchSizes []int, Iterations int, MessageFile, Output string }` and `ThroughputSample`/`calibrateResult` types in `internal/cli/calibrate.go` per data-model §8 and contracts/calibrate.md
- [ ] T030 [US2] Implement `calibrateCmd` cobra command and flag parsing in `internal/cli/calibrate.go` (flags `--endpoint`, `--model` defaulting to `config.DefaultOllamaEndpoint`/`DefaultOllamaModel`, `--batch-sizes` CSV default `25,50,100,200`, `--iterations` default 3, `--message-file`, `--output` per contracts/calibrate.md)
- [ ] T031 [US2] Implement measurement loop in `internal/cli/calibrate.go` (for each batchSize × iteration: build N synthetic lorem texts of deterministic seed, call `ollama.Guardian.Classify` via `pkg/ollama`, measure wall-clock latency, record success/failure)
- [ ] T032 [US2] Implement aggregation and recommendation in `internal/cli/calibrate.go` (per size compute `msgsPerSec = totalMsgs/totalDuration`, sorted p50/p95, `errorRate = failures/iterations`; recommend highest throughput meeting thresholds with smallest tie-break)
- [ ] T033 [US2] Implement human-readable table output and `--output` JSON file (temp+rename, 0600) in `internal/cli/calibrate.go` per contracts/calibrate.md §Output
- [ ] T034 [US2] Wire `calibrateCmd` into CLI tree in `internal/cli/root.go` (register `calibrateCmd` as subcommand of `rootCmd`)
- [ ] T035 [US2] Implement `--json-logs` mode for calibrate in `internal/cli/calibrate.go` (per-measurement JSON line with batchSize/msgsPerSec/p50Ms/p95Ms/errorRate)
- [ ] T036 [US2] Add `GuardianClassifier` fake/Test seam with synthetic latency helper in `internal/cli/calibrate_test.go` or `pkg/ollama/fake_test.go`

**Checkpoint**: At this point, calibration harness is fully functional and independently testable — operator can measure and choose batch sizes before committing to 80K

---

## Phase 5: User Story 3 — Verify Counts Against Old Export Index (Priority: P2)

**Goal**: Operator runs `get-out verify` to compare `raw/` census against `export-index.json` baseline with per-conversation pass/flag report (FR-006, FR-007)

**Independent Test**: Feed synthetic `raw/` census and synthetic `export-index.json` into `get-out verify`; assert per-conversation diff report with pass/flag per conversation and graceful degradation when baseline missing/corrupt.

### Tests for User Story 3

- [ ] T037 [US3] Unit test for raw census walk in `internal/cli/verify_test.go` (temp `raw/{team}/{conv}/yyyy/mm/dd.jsonl` tree → counts per conversation including threads via `thread_ts`, redacted vs clean) — no [P]: same file as T038–T039, run sequentially
- [ ] T038 [US3] Unit test for diff logic and tolerance in `internal/cli/verify_test.go` (`delta >=0` is pass, `delta <0` is flag with reason, union of census+baseline IDs)
- [ ] T039 [US3] Unit test for missing/corrupt baseline graceful degradation in `internal/cli/verify_test.go` (census-only with `baseline unavailable`, corrupt JSON → stderr warning then census-only, exit 0 per FR-007)

### Implementation for User Story 3

- [ ] T040 [P] [US3] Define `verifyOptions{ ArchiveRoot, Baseline, Output string }` and `VerificationEntry`/`VerificationReport` types in `internal/cli/verify.go` per data-model §6 and contracts/verify.md
- [ ] T041 [US3] Implement `verifyCmd` cobra command and flag parsing in `internal/cli/verify.go` (`--archive-root` default from `server.dataDir` or `~/.get-out` canonicalized via `filepath.Abs`+`filepath.EvalSymlinks`, `--baseline` path, `--output text|json` default text, validation before walk per contracts/verify.md)
- [ ] T042 [US3] Implement census walk in `internal/cli/verify.go` (`filepath.WalkDir` under canonical `<archive-root>/raw`, parse each JSONL line via `rawrecord.ValidateBytes` wire-boundary validation, skip symlinked day-file entries via `os.Lstat` with warning, count per conversation `backfillCount`/`backfillThreads`/`backfillUsers`/`redactedCount`/`cleanCount` plus `censusTotals` aggregates, skip malformed with warning)
- [ ] T043 [US3] Implement baseline loading in `internal/cli/verify.go` (read configurable `export-index.json`, handle optional fields `message_count`/`last_message_ts`/`per_thread`/`per_day`, graceful missing/corrupt → `baselineAvailable=false`)
- [ ] T044 [US3] Implement diff computation in `internal/cli/verify.go` (union of census+baseline IDs, `delta = backfill - old`, `status` pass when `delta>=0` else flag with explanatory `reason`)
- [ ] T045 [US3] Implement text and JSON output rendering in `internal/cli/verify.go` (human table sorted by conversation ID per contracts/verify.md + pretty-printed JSON report per spec)
- [ ] T046 [US3] Wire `verifyCmd` into CLI tree in `internal/cli/root.go`
- [ ] T047 [US3] Handle `--output` and archive-root error exits in `internal/cli/verify.go` (`--output` not text/json → exit 2, archive root missing → exit 3, census I/O error → exit 3 per contracts/verify.md)

**Checkpoint**: At this point, verification command is fully functional — operator can sanity-check backfill completeness against old export

---

## Phase 6: User Story 4 — Resume and Observe a Long Run (Priority: P2)

**Goal**: Long-running 80K backfill provides per-conversation and per-batch progress, ack-gated checkpoint, and safe resumption after interruption (FR-008, FR-009, FR-011, FR-013)

**Independent Test**: Interrupt a backfill mid-conversation (SIGINT or killed tunnel); assert next run resumes from last ack, prints progress since start, and exits with correct code for partial success.

### Tests for User Story 4

- [ ] T048 [US4] Unit test for interrupted batch not advancing checkpoint in `pkg/batch/emitter_test.go` (failed PostBatch → staging discarded, state not saved) — no [P]: same file as T049, run sequentially
- [ ] T049 [US4] Unit test for SIGINT handling at batch boundary in `pkg/batch/emitter_test.go` (ctx cancelled → stop at next batch boundary, checkpoint at last ack)
- [ ] T050 [P] [US4] Integration test for resume after transport failure in `internal/cli/collect_e2e_test.go` (kill ingest mid-batch → exit 5, checkpoint not advanced for failed batch, next run re-collects it)
- [ ] T051 [P] [US4] Integration test for resume after classifier-down in `internal/cli/collect_e2e_test.go` (classifier error mid-batch → exit 6, batch not posted, next run retries it)
- [ ] T052 [P] [US4] Integration test for empty re-run byte-equal and `--full` re-run dedup in `internal/cli/collect_e2e_test.go` (empty → exit 0, `collector-state.json` byte-equal; `--full` re-POST of acked batch → ingest content-hash dedup, no duplicates in raw/)
- [ ] T064 [US4] Integration test for 413/ENOSPC transport-error mapping in `internal/cli/collect_e2e_test.go` (fake ingest responds 413 to a batch POST → exit 5, staging not promoted, checkpoint not advanced, re-run with smaller `--ingest-batch-size` re-collects and succeeds; 413 persisting at `--ingest-batch-size 1` → exit 5 naming conversation + DedupKey, no retry loop; ingest-side disk-full surfaced as 5xx → same exit-5 mapping per spec Edge Cases)

### Implementation for User Story 4

- [ ] T053 [US4] Ensure `batchingEmitter` respects `ctx` cancellation at batch boundaries in `pkg/batch/emitter.go` (check `ctx.Err()` between `RedactBatch` and `PostBatch`, stop at next boundary per research §7)
- [ ] T054 [US4] Ensure interrupt path preserves per-conversation progress counters and exit-code precedence in `internal/cli/collect.go` (auth 4 > transport 5 > classifier 6 > partial 7, interrupted → resume-able per FR-011)
- [ ] T055 [US4] Extend per-conversation summary with `formatCollectSummary` already carrying batch fields from US1 to show progress since ack (if US1 summary extension not yet done, complete it here) in `internal/cli/collect.go`
- [ ] T056 [US4] Add test for `formatCollectSummary` extended line covering `B batches, avg classify <ms>ms, R redacted / C clean` in `internal/cli/collect_test.go`
- [ ] T057 [US4] Verify incremental contract unchanged in `pkg/collector/collector_test.go` (non-`--full` honors `last_seen_ts`, empty → byte-equal, bounded-memory one history page + one thread page resident per FR-015)

**Checkpoint**: At this point, long-running backfill is operable — observable, resumable, and correctness-gated

---

## Phase 7: Polish & Cross-Cutting Concerns

**Purpose**: Documentation, coverage, and cross-cutting validation

- [ ] T058 [P] Update batch flags and calibrate/verify usage in `README.md` (quickstart.md as source of truth)
- [ ] T059 [P] Update `AGENTS.md` active technologies (single delta-only 008 bullet), project structure (new `pkg/batch`, `internal/cli/calibrate.go`, `internal/cli/verify.go`), and one consolidated Recent Changes entry (calibration defaults note in `config/settings.json.example` cross-referenced by T060)
- [ ] T060 [P] Update calibration-derived batch defaults note in `config/settings.json.example`
- [ ] T061 Verify coverage floors per plan Testing Strategy — `go test -race -count=1 -coverprofile=coverage.out ./...` then `go tool cover -func=coverage.out` in repo root (new `pkg/batch/emitter.go`, `internal/cli/calibrate.go`, `internal/cli/verify.go` ≥80%; updated `internal/cli/collect.go` ≥75%; no regression in `pkg/*`)
- [ ] T062 Run `quickstart.md` validation end-to-end in repo root (synthetic scope: small conversation set, fake classifier, temp ingest — exercise every code block in order)
- [ ] T063 Run `go vet ./...` and `golangci-lint run` (if configured) in repo root and fix all findings
- [ ] T065 File the `unbound-force/website` tracking issue for the new `calibrate`/`verify` commands and `collect` batch flags (Website Documentation Gate — user-facing CLI surface; the issue must exist before the implementing PR merges; see spec.md Documentation Impact)

---

## Dependencies & Execution Order

### Phase Dependencies

- **Setup (Phase 1)**: No dependencies — can start immediately
- **Foundational (Phase 2)**: Depends on Setup completion — BLOCKS all user stories
- **User Stories (Phase 3+)**: All depend on Foundational phase completion
  - User stories can then proceed in parallel (if staffed)
  - Or sequentially in priority order (P1 → P1 → P2 → P2)
- **Polish (Final Phase)**: Depends on all desired user stories being complete

### User Story Dependencies

- **User Story 1 (P1)**: Can start after Foundational (Phase 2) — No dependencies on other stories. **MVP — delivers core value**
- **User Story 2 (P1)**: Can start after Foundational (Phase 2) — Depends on US1 defaults being defined but independently testable (calibration does not touch `raw/` or state, FR-004). Can run in parallel with US1 after flags exist.
- **User Story 3 (P2)**: Can start after Foundational (Phase 2) — No dependency on US1/US2 at code level (reads `raw/` + baseline only). Independently testable via synthetic fixtures.
- **User Story 4 (P2)**: Depends on US1 (batched emitter must exist to test resume semantics), but its own checkpoints extend US1 — should be implemented after US1 batching lands.

### Within Each User Story

- Tests (if included) MUST be written and FAIL before implementation
- Models before services
- Services before endpoints
- Core implementation before integration
- Story complete before moving to next priority

### Parallel Opportunities

- All Setup tasks marked [P] can run in parallel
- All Foundational tasks marked [P] can run in parallel (within Phase 2)
- Once Foundational phase completes, US1–US4 implementation can start in parallel (if team capacity allows), with US4 gated on US1's emitter landing
- All tests for a user story marked [P] can run in parallel
- Different user stories can be worked on in parallel by different team members

---

## Parallel Example: User Story 1

```bash
# User Story 1 unit tests share pkg/batch/emitter_test.go — launch sequentially (same file):
Task: "Unit test for batchingEmitter buffer and flush triggers in pkg/batch/emitter_test.go"
Task: "Unit test for batchingEmitter ack-gated state promotion in pkg/batch/emitter_test.go"
Task: "Unit test for batchingEmitter fail-closed redaction in pkg/batch/emitter_test.go"
Task: "Unit test for batchingEmitter classifier call count in pkg/batch/emitter_test.go"
# (collect_test.go integration wiring runs in parallel — different file)

# Launch implementation sub-tasks for User Story 1 together (where files differ):
Task: "Define batchStaging and batchingEmitter struct in pkg/batch/emitter.go"
# Then sequentially (same file):
Task: "Implement batchingEmitter.Emit in pkg/batch/emitter.go"
Task: "Implement batchingEmitter.Flush in pkg/batch/emitter.go"
Task: "Wire batchingEmitter behind ingestBatchSize > 1 in internal/cli/collect.go"
```

---

## Implementation Strategy

### MVP First (User Story 1 Only)

1. Complete Phase 1: Setup
2. Complete Phase 2: Foundational (CRITICAL — blocks all stories)
3. Complete Phase 3: User Story 1
4. **STOP and VALIDATE**: Test User Story 1 independently — `go test -race -count=1 ./internal/cli -run TestBatchingEmitter` and small-scope `collect --full` with fake classifier
5. Deploy/demo if ready — `raw/` can already be seeded end-to-end

### Incremental Delivery

1. Complete Setup + Foundational → Foundation ready
2. Add User Story 1 → Test independently → Demo (MVP! — raw/ seeding works)
3. Add User Story 2 → Test independently → Demo (calibration gauges 80K duration)
4. Add User Story 3 → Test independently → Demo (verification sanity-checks completeness)
5. Add User Story 4 → Test independently → Demo (long-run operability hardened)
6. Each story adds value without breaking previous stories
7. Polish → coverage floors verified, quickstart validated

### Parallel Team Strategy

With multiple developers:

1. Team completes Setup + Foundational together
2. Once Foundational is done:
   - Developer A: User Story 1 (batchingEmitter — critical path)
   - Developer B: User Story 2 (calibrate — needs only BatchSizes definition, can run in parallel after T004–T005)
   - Developer C: User Story 3 (verify — entirely independent, synthetic fixtures)
3. Developer A completes US1 → picks up US4 (resume/observe extends US1's emitter)
4. Stories complete and integrate independently

---

## Notes

- [P] tasks = different files, no dependencies
- [Story] label maps task to specific user story for traceability
- Each user story should be independently completable and testable
- Verify tests fail before implementing
- Commit after each task or logical group
- Stop at any checkpoint to validate story independently
- Avoid: vague tasks, same file conflicts, cross-story dependencies that break independence
- US1 is MVP — it alone satisfies SC-001, SC-002, SC-006, SC-007's core
- US4 extends US1's progress/resume — implement after US1 lands, not before
- Interim default `collectIngestBatchSize=50` until calibration recommends final value; runbook records durable default — values per data-model §3 defaults table (single source; constants in `pkg/batch`)
