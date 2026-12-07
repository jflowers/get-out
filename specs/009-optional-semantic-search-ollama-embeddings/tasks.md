# Tasks: Optional Semantic Search via Ollama Embeddings in SQLite

**Input**: Design documents from `/specs/009-optional-semantic-search-ollama-embeddings/`
**Prerequisites**: plan.md, spec.md, research.md, data-model.md, contracts/
**Branch**: `009-optional-semantic-search-ollama-embeddings` | **Date**: 2026-12-06

**Organization**: Tasks are grouped by user story. Each story is independently testable (see Independent Test per phase). Foundational work (config, store, Ollama client) blocks all stories.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: Can run in parallel (different files, no dependencies)
- **[Story]**: Which user story this task belongs to (US1–US4)
- Include exact file paths in every task description

---

## Phase 1: Setup (Shared Infrastructure)

**Purpose**: Baseline readiness; no new runtime behavior

- [x] T001 [P] Create migration file `pkg/store/migrations/0002_message_embeddings.sql` with `message_embeddings` DDL per `contracts/embeddings.md` (STRICT table, FK CASCADE, `idx_message_embeddings_model` index)
- [x] T002 [P] Add ` EmbeddingsConfig` struct and `EmbeddingsConfig.Validate()` to `pkg/config/types.go` per `data-model.md` §3 (fields: Enabled, Model, Endpoint, Dimensions, BatchSize) — plus the `Settings.Validate` cross-field lock floor (spec-review iteration-3 finding 3): when `embeddings.enabled` is true, reject `build.lockTimeout` <= 2x heartbeat interval (must be >= 60 s) with a validation error naming the required minimum
- [x] T003 [P] Wire `EmbeddingsConfig` defaults and validation into `pkg/config/load.go` (absent section → nil/inert; present section → defaults: `granite-embedding:30m`, `http://localhost:11434`, 768 dims, batch 16; validate only when present, including the `Settings.Validate` cross-field `build.lockTimeout` floor from spec-review iteration-3 finding 3)
- [x] T004 Register migration `0002_message_embeddings.sql` in `pkg/store/migrate.go` as `user_version = 2` via existing `PRAGMA user_version` mechanism (next sequential after `0001_init.sql`, the only existing migration — spec-review finding 12)

**Checkpoint**: `go vet ./pkg/config/... ./pkg/store/...` passes; existing tests still green

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: Interfaces and Ollama surface that every story needs; MUST complete before any US work

**⚠️ CRITICAL**: No user story work can begin until this phase is complete

- [x] T005 [P] Implement `EmbeddingsStore` interface + `BLOBEmbeddingsStore` with BLOB encode/decode (little-endian `float32`, L2-normalize on Put, dimension guard) in `pkg/store/embeddings.go` per `contracts/embeddings.md` (methods: `Put`, `PutBatch`, `Delete`, `Get`, `Scan`, `Count`; `ScoredMessage` type; `OpenReadOnly` no-migrate path for absent table) — including the required `pkg/store` change from spec-review finding 11: `OpenReadOnly`'s version-skew guard MUST accept `user_version` <= expected (older DBs valid; missing tables surface via `ErrNoSuchTable`) and refuse only `user_version` > expected, so pre-embeddings databases open read-only and degrade `semantic_search` per FR-011
- [x] T006 [P] Add `Embed(ctx, text) ([]float32, error)` and `EmbedBatch(ctx, []string) ([][]float32, error)` to `pkg/ollama/client.go` per `contracts/ollama-embed.md` (POST `/api/embed` with `input` array, fallback to `/api/embeddings` on 404, `float64→float32` convert, dimension-mismatch typed error, L2-normalize, context-aware, reuse existing `WithHTTPClient` seam — 60 s per-batch HTTP timeout; transient failures (5xx/429/network) retried with bounded exponential backoff, at most 3 retries, 500 ms base delay, 8 s max delay, full jitter, honoring a server `Retry-After` (capped at 60 s) in place of computed backoff per FR-012 and `contracts/ollama-embed.md` retry policy (spec-review iteration-2 finding 12)
- [x] T007 Extend `BuildState` in `pkg/build/state.go` with optional embeddings fields per `data-model.md` §4 (`embeddings_model`, `embeddings_dimensions`, `embeddings_incomplete`, `embeddings_error`, `embeddings_updated_at` with `omitempty`; `ReadBuildState` tolerates old sidecars; `WriteBuildState` stays `version:1`)
- [x] T008 Create embedding orchestrator `pkg/build/embeddings.go` per `plan.md` (`Embedder` interface, `EmbedMessages` batching over sanitized redacted text, empty-after-sanitize skip, dimension check, warn-on-failure never fails build, injected `Embedder` + `EmbeddingsStore` — the orchestrator preserves re-attempt-only-unembedded semantics: a batch that fails after retries leaves its messages unembedded (sidecar `embeddingsIncomplete`) so the next incremental build re-attempts exactly those messages, never a forced full backfill per FR-012 (spec-review iteration-2 finding 12)
- [x] T009 [P] Add unit tests for `pkg/store/embeddings.go` BLOB round-trip, cosine scoring, allowlist filtering, and absent-table degradation in `pkg/store/embeddings_test.go`
- [x] T010 [P] Add unit tests for `pkg/ollama` Embed/EmbedBatch with `httptest` fake (deterministic vectors, dimension-mismatch, empty-input guard, fallback probe) in `pkg/ollama/embed_test.go`

**Checkpoint**: `go test -race -count=1 ./pkg/store/... ./pkg/ollama/... ./pkg/build/... ./pkg/config/...` passes

---

## Phase 3: User Story 1 — Build Embeds Every Message and Stores Vectors (Priority: P1) 🎯 MVP

**Goal**: With embeddings enabled and Ollama reachable, `get-out build` (full and incremental trigger) embeds each message's sanitized redacted text and stores the vector; a full rebuild and an incremental rebuild over the same `raw/` tree produce identical embedding sets (FR-002, FR-003, FR-004, FR-013)

**Independent Test**: Temp `raw/` with two day files (four messages) + fake Ollama returning deterministic vectors: run `get-out build` against temp DB, verify four message rows and four vectors via `EmbeddingsStore.Count`/`Get`; run `--incremental` with no `raw/` change and verify zero Ollama calls and unchanged DB (spec US1 Independent Test + SC-001)

### Implementation for User Story 1

- [x] T011 [P] [US1] Wire embedding into full-build path in `pkg/build/full.go` — embed after `PutMessages` txn commits, call `EmbedMessages` then `PutBatch` in a second txn, update `BuildState` embeddings fields, never hold message txn over Ollama latency
- [x] T012 [US1] Wire embedding into incremental-build path in `pkg/build/incremental.go` — for new/changed day files embed only eligible messages, call `Delete` for removed ids on changed files, reuse existing `CompareFiles`/`ChangeSet` fingerprint sidecar, respect additive-log rule for deleted day files per `research.md` §6
- [x] T013 [P] [US1] Wire `EmbeddingsConfig` into `internal/cli/build.go` — construct `ollama.Client` from `EmbeddingsConfig.Endpoint`/`Model` when enabled, inject `Embedder` into `pkg/build` Options, add `--build` flag passthrough for `internal/cli/ingest.go` debounce trigger per FR-014
- [x] T014 [P] [US1] Enforce sanitized redacted text as embedding input in `pkg/build/embeddings.go` per FR-013 and `research.md` §7/§10 — use the shared `pkg/sanitize` package (extracted from mcpserver per spec-review iteration-2 finding 5; `pkg/build` MUST NOT import `pkg/mcpserver`; delimiters and 8 KiB truncation are display-only and stay in `pkg/mcpserver`); stamp the sidecar normalization marker (`embeddings_normalization: "sanitize-v1"`) so a future sanitization change triggers full re-embed per FR-013; empty-after-sanitize messages produce no vector and are never returned as hits
- [x] T015 [US1] Add integration tests for full build embedding + byte-equivalent rebuild check in `pkg/build/build_embeddings_test.go` (temp `raw/` + temp DB + fake Ollama; N messages → N vectors; incremental with no change → zero new calls)
- [x] T016 [US1] Add integration test for incremental single-day-file change (one new message → exactly one new embedding, total N+1) in `pkg/build/build_embeddings_test.go`

**Checkpoint**: US1 scenarios pass — `Given` N messages, `When` build completes, `Then` N vectors retrievable; `Given` no `raw/` change, incremental makes zero Ollama calls (spec US1 acceptance scenarios 1–2)

---

## Phase 4: User Story 2 — Agent Finds Relevant Messages by Meaning (Priority: P1)

**Goal**: Local agent calls new `semantic_search` MCP tool with natural-language query; server embeds query via Ollama, cosine-scores against stored vectors within the agent's allowlist, returns ranked results with same presentation, pagination, 256 KiB cap, and untrusted-content hardening as existing tools (FR-007, FR-008, FR-009, FR-010)

**Independent Test**: Temp DB seeded with three messages ("deploy failed due to OOM", "lunch at noon", "pod evicted for memory pressure") + fake embedder returning orthogonal vs. close vectors: call `semantic_search` with "memory pressure crash" and verify the two memory messages rank above lunch and every result is within caller's allowlist (spec US2 Independent Test + SC-002, SC-003)

### Implementation for User Story 2

- [x] T017 [P] [US2] Implement `semantic_search` MCP tool handler in `pkg/mcpserver/tools_semantic.go` per `contracts/semantic-search.md` (input: `query` required 1..1024 bytes + `limit`/`offset`/`conversation`/`from`/`since`/`until`; validate empty/whitespace query without Ollama call; sanitize the query through the shared `pkg/sanitize` package after validation and before embedding — FR-013 query/document normalization parity, with empty-after-sanitize queries returning a validation error and no Ollama call (spec-review iteration-3 finding 2); embed the sanitized query via `ollama.Embed`; `EmbeddingsStore.Scan` with allowlist before scoring; dot-product cosine, sort descending, slice by offset/limit with `has_more` probe)
- [x] T018 [P] [US2] Register sixth tool in `pkg/mcpserver/server.go` — register `semantic_search` with agent-guidance description, inject `EmbeddingsConfig` endpoint/model at `New` time, store Ollama client on `Server` (same pattern as `Presenter`), test seam via `Server` constructor
- [x] T019 [US2] Wire response presentation through `pkg/mcpserver/present.go` per `contracts/semantic-search.md` — per-result sanitization + `<<< untrusted >>>` delimiters + inner-delimiter breaking + 8 KiB per-message rune cap with `[truncated]` + permalink + `score` field + `has_more`/`next_offset` + 256 KiB response cap (reuse `sanitize.go`/`present.go` helpers, no duplication) per FR-009/FR-010
- [x] T020 [US2] Enforce allowlist fail-closed in `pkg/mcpserver/tools_semantic.go` per FR-008 — `server.mcpAccessConfig` and `--allowlist` precedence via existing `store.View` predicate; empty allowlist → zero results no error; never return messages outside caller's allowlist
- [x] T021 [US2] Wire embeddings config into `internal/cli/serve.go` — pass `EmbeddingsConfig` endpoint/model to `pkg/mcpserver` constructor so `semantic_search` can embed queries (no new flags beyond existing `--db`/`--allowlist`)
- [x] T022 [US2] Add integration tests for `semantic_search` ranking, allowlist isolation, pagination, and hardening in `pkg/mcpserver/tools_semantic_test.go` (seeded DB + deterministic fake embedder; two-conversation allowlist test; bidi/zero-width fixtures; 256 KiB cap with large limit)
- [x] T023 [US2] Add unit tests for `semantic_search` input validation (empty/whitespace query, bad ID/ts patterns, limit/offset clamping) in `pkg/mcpserver/tools_semantic_test.go`

**Checkpoint**: US2 scenarios pass — allowlisted query returns only allowed conversation, ranked by cosine, with sanitized/delimited presentation; empty-allowlist returns zero results (spec US2 acceptance scenarios 1–3)

---

## Phase 5: User Story 3 — System Degrades Gracefully Without Ollama or Without Embeddings (Priority: P2)

**Goal**: Build never hard-fails without Ollama; serve starts and serves five existing tools without embeddings; `semantic_search` returns structured unavailable error with remediation hint; partial-embedding searches stay valid (FR-006, FR-011, FR-015)

**Independent Test**: Two temp DBs — one built with Ollama down (verify messages present, embeddings absent, exit 0 with warning), one served with no embeddings (verify `list_conversations` still works and `semantic_search` returns unavailable error with hint) (spec US3 Independent Test + SC-004, SC-005)

### Implementation for User Story 3

- [x] T024 [US3] Handle Ollama-unavailable during build in `pkg/build/embeddings.go` + callers — on unreachable/error/dimension-mismatch: log warning naming model + cause, store no vectors for batch, mark `BuildState.embeddingsIncomplete=true` + `embeddingsError`, exit 0 with message tables intact per FR-006 and `research.md` §9 (no truncation/padding)
- [x] T025 [US3] Handle serve without embeddings in `pkg/mcpserver/tools_semantic.go` — detect absent `message_embeddings` table via `sqlite.ErrNoSuchTable`/zero-count path (no migration on read-only `OpenReadOnly`), return structured unavailable error per `contracts/semantic-search.md` § Absent Embeddings (names condition, states optional+rebuildable, suggests `get-out build` with embeddings enabled); never fail server or other tools per FR-011
- [x] T026 [US3] Scope Ollama reachability in serve query path in `pkg/mcpserver/tools_semantic.go` — on Ollama down at query time return tool error `embed query: Ollama unreachable, suggest retry` per `contracts/semantic-search.md` Error Cases; do not cache failure across calls
- [x] T027 [US3] Add `get-out doctor` embeddings check in `internal/cli/doctor.go` per FR-015 and `research.md` §8 — when `embeddings.enabled` true: `ollama.Ping` then `ModelAvailable`; report fail with hint when down/missing; when disabled/absent: no embeddings check runs
- [x] T028 [US3] Add graceful-degradation tests in `pkg/build/build_embeddings_test.go` and `pkg/mcpserver/tools_semantic_test.go` — build with dead endpoint (exit 0, sidecar `embeddingsIncomplete:true`, messages intact); serve against pre-change DB (five tools work, `semantic_search` returns unavailable error with hint); dimension-mismatch batch skipped with warning (spec edge case)
- [x] T029 [US3] Add empty-after-sanitize and empty-query edge-case tests in `pkg/build/embeddings_test.go` and `pkg/mcpserver/tools_semantic_test.go` — fully-redacted/empty message skipped with no vector; empty/whitespace query returns validation error naming field with no Ollama call (spec edge cases)

**Checkpoint**: US3 scenarios pass — build with Ollama down exits 0 with warning + sidecar incomplete; serve without table starts and `semantic_search` returns structured unavailable error (spec US3 acceptance scenarios 1–3)

---

## Phase 6: User Story 4 — Incremental Builds Stay Fast and Deterministic (Priority: P2)

**Goal**: Incremental builds embed only new/changed messages (fingerprint-gated, `Ollama` not called for unchanged day files), delete vectors for removed messages on changed-file rewrites, backfill gaps from prior incomplete builds, and yield identical `semantic_search` rankings to a full rebuild over same `raw/` history (FR-005, FR-014)

**Independent Test**: Build from A (N messages), append M messages to `raw/`, run `--incremental`, compare DB and `semantic_search` rankings to a fresh full rebuild from A+M — result IDs and ordering identical (spec US4 Independent Test + SC-006, SC-007)

### Implementation for User Story 4

- [x] T030 [US4] Implement incremental delete-on-change and no-op on unchanged in `pkg/build/incremental.go` — for `Changed` day file: `Delete` vectors for message ids no longer in file then `PutBatch` for new ids; for `Unchanged`: zero Ollama calls zero writes; for `Deleted` day file: follow additive-log rule (no mass delete) per `research.md` §6. Disabled-path branches per FR-005 and spec edge case (spec-review iteration-2 findings 8/11): when embeddings are disabled, still delete vectors for message IDs no longer present in the rebuilt messages table (presence-based pruning), and for a day file that CHANGED while disabled, delete that file's message vectors and mark `embeddingsIncomplete` so stale vectors of edited text are never searchable and the next enabled build backfills them
- [x] T031 [US4] Implement backfill of incomplete embeddings on incremental in `pkg/build/incremental.go` — when `BuildState.embeddingsIncomplete` true or current `EmbeddingsConfig` model/dims differ from sidecar, scan `messages` LEFT JOIN `message_embeddings` for null-vector ids and embed those regardless of file status; model/dims mismatch triggers full re-embed on next build per `data-model.md` §4
- [x] T032 [US4] Wire debounced post-ingest trigger through same incremental path in `internal/cli/ingest.go` — `get-out ingest --build` with `build.debounceInterval` invokes `pkg/build` incremental embedding path (no separate trigger) per FR-014
- [x] T033 [US4] Add incremental correctness tests in `pkg/build/build_embeddings_test.go` — single-day-file change embeds exactly one, removed-message vector deleted, unchanged file triggers zero calls, incremental vs. full rebuild over same `raw/` history yields identical `Count` and identical `semantic_search` ordering for fixed query (spec US4 acceptance scenarios 1–3); also assert the disabled-path pruning of FR-005 — an incremental build with embeddings disabled still deletes vectors of messages removed from `raw/`, and a changed-while-disabled day file has its vectors dropped with `embeddingsIncomplete` marked (spec-review iteration-2 finding 8)
- [x] T034 [US4] Add backfill and rebuildability tests in `pkg/build/build_embeddings_test.go` — partial build (Ollama down) → incremental with Ollama up backfills missing vectors and subsequent `semantic_search` finds them (spec US3 scenario 4 / SC-007); delete `slack.db` + sidecar + full rebuild reproduces identical embedding set per FR-016

**Checkpoint**: US4 scenarios pass — incremental embeds exactly new/changed, deletes removed vectors, backfills incomplete, full vs. incremental rankings identical

---

## Phase 7: Polish & Cross-Cutting Concerns

**Purpose**: Docs, examples, lock invariants, final verification

- [x] T035 [P] Update `config/settings.json.example` with commented `embeddings` section (enabled, model, endpoint, dimensions, batchSize) per `data-model.md` §3
- [x] T036 [P] Update `README.md` — document `semantic_search` tool alongside five existing tools (purpose, parameters, allowlist behavior, pagination, degradation note) per spec Documentation Impact
- [x] T037 [P] Update `AGENTS.md` — add `pkg/ollama` embeddings surface + `message_embeddings` table to Active Technologies and `pkg/mcpserver` tools count (5→6) + optional `embeddings` settings section to Project Structure
- [x] T038 Implement lock heartbeat renewal in `pkg/build/lock.go` and verify serialization covers embedding writes — renewal fires (a) on every completed embedding batch and (b) at least every 30 s while a batch is in flight (worst-case batch: 60 s timeout × 4 attempts + backoff ≈ 4.5 min, so the ticker is what keeps the lock alive); renewal is atomic; on renewal failure the build stops issuing embedding batches, writes no further vectors, completes non-embedding tables, and marks `embeddingsIncomplete` with the cause; a contending build waits `build.lockTimeout` then exits non-zero naming the lock path, never steals; `build.lockTimeout` MUST exceed 2× the heartbeat interval (≥ 60 s when embeddings are enabled) per FR-003 (spec-review iteration-2 finding 9, HIGH: this is implementation work, not verification-only). Add lock-coverage + heartbeat tests in `pkg/build/lock_test.go`: concurrent `get-out build --watch` incremental backfill must not corrupt `message_embeddings` (spec edge case: watch + backfill), renewal keeps the lock alive through a slow fake Embedder, and renewal failure fails soft with `embeddingsIncomplete`
- [x] T039 Run `quickstart.md` validation end-to-end — enable embeddings, full build, verify `SELECT count(*) FROM message_embeddings`, incremental change, serve smoke (`semantic_search` ranked query), doctor check (enabled/disabled/down states), troubleshooting table
- [x] T040 Run `go test -race -count=1 ./...` and `go vet ./...` with coverage check (`-coverprofile=coverage.out`) — no regression in `pkg/store`, `pkg/build`, `pkg/mcpserver`; per-file floors for new code hold per `plan.md` Testing Strategy

**Checkpoint**: All gates green — `doctor` embeddings check in all three states, quickstart commands succeed, CI equivalent passes locally

---

## Dependencies & Execution Order

### Phase Dependencies

- **Setup (Phase 1)**: No dependencies — can start immediately
- **Foundational (Phase 2)**: Depends on Setup (migration + config + state shape) — BLOCKS all user stories
- **User Stories (Phases 3–6)**: All depend on Foundational completion
  - US1 (Phase 3) and US2 (Phase 4) are both P1; US1 should land first (US2 needs vectors, but US2 tests can use seeded DBs with fake embedder without waiting for US1 live builds)
  - US3 (Phase 5) depends on US1+US2 (degradation requires both build and serve paths to exist)
  - US4 (Phase 6) depends on US1 (incremental logic refines the same build files)
  - Or sequentially in priority order: US1 → US2 → US3 → US4
- **Polish (Phase 7)**: Depends on all desired user stories being complete

### User Story Dependencies

- **US1 (P1) Build embeds**: Can start after Foundational — no dependencies on other stories
- **US2 (P1) Agent semantic search**: Can start after Foundational — ideally after US1, but test-seeded DBs allow parallel start; runtime depends on US1-produced vectors
- **US3 (P2) Graceful degradation**: Depends on US1 (build failure path) + US2 (serve unavailable path) — should be independently testable as specified (temp DBs without real builds)
- **US4 (P2) Incremental fast & deterministic**: Depends on US1 (incremental is a refinement of the build embedding path) — US2 rankings used as oracle for determinism check

### Within Each User Story

- Store/Ollama surface before service/orchestrator that consumes it
- Migration/config before writer; writer before reader
- Core implementation before `internal/cli` wiring
- Implementation before integration tests for that story
- Edge-case tests after happy-path tests

### Parallel Opportunities

- T001–T004 (Setup) can be done in any order except T004 after T001
- T005 (`pkg/store/embeddings.go`) and T006 (`pkg/ollama/client.go`) can run in parallel — different packages, no dependencies; T007–T008 after them
- T009 and T010 (foundational tests) can run in parallel after T005/T006
- Once Foundational completes, US1 and US2 can start in parallel if staffed (different files: `pkg/build/*` vs `pkg/mcpserver/*`)
- Within US2, T017/T022 can be developed together (handler + its tests)
- Different polish doc tasks (T035–T037) can run in parallel — different files

---

## Parallel Example: User Story 1

```bash
# After Foundational (Phase 2) completes, parallelize US1 wiring:
Task T011 "Wire embedding into full-build path in pkg/build/full.go"
Task T013 "Wire EmbeddingsConfig into internal/cli/build.go"
# These touch different files with no ordering dependency

# Then sequential dependency:
Task T015 "Integration tests for full build embedding in pkg/build/build_embeddings_test.go"
# depends on T011+T012 being done (needs the wired paths to test)
```

## Parallel Example: User Story 2

```bash
# After Foundational, parallelize serve-side work:
Task T017 "Implement semantic_search handler in pkg/mcpserver/tools_semantic.go"
Task T018 "Register sixth tool in pkg/mcpserver/server.go"
# Different files; handler must exist before registration is testable

# Then:
Task T022 "Integration tests for ranking + allowlist in pkg/mcpserver/tools_semantic_test.go"
# depends on T017+T018+T020
```

---

## Implementation Strategy

### MVP First (User Story 1 Only)

1. Complete Phase 1: Setup (migration + config)
2. Complete Phase 2: Foundational (EmbeddingsStore + Ollama Embed + orchestrator)
3. Complete Phase 3: User Story 1 (full + incremental build wiring + sanitized input)
4. **STOP and VALIDATE**: Run US1 Independent Test — temp `raw/` with 4 messages → 4 vectors, incremental with no change → 0 calls
5. Deploy/demo if ready — `slack.db` now has vectors even before serve exposes them

### Incremental Delivery

1. Setup + Foundational → foundation ready (config, store, Ollama, orchestrator)
2. + US1 → build produces vectors (MVP) → validate with fake Ollama
3. + US2 → agent semantic search works → validate ranking + allowlist + hardening
4. + US3 → graceful degradation → validate Ollama-down build + no-embeddings serve + doctor
5. + US4 → incremental stays fast → validate determinism (full vs. incremental rankings identical)
6. + Polish → docs + quickstart verification + CI green

Each increment is independently demonstrable without breaking previous stories.

### Parallel Team Strategy

With multiple developers after Foundational:

- Developer A: US1 + US4 (build-side, same files: `pkg/build/*`)
- Developer B: US2 + US3 serve-side (`pkg/mcpserver/*` + `internal/cli/serve.go` + `internal/cli/doctor.go`)
- Coordinate on `pkg/build/embeddings.go` (shared) and `internal/cli/build.go` seam

---

## Notes

- [P] = different files, no dependencies, safe to parallelize; unmarked tasks run sequentially first (MP-017). [P] markers were added across the tasks below to match the Parallel Opportunities and Parallel Examples sections (spec-review iteration-2 finding 7, MEDIUM: the sections claimed parallelism the task lines never marked)
- [US1]–[US4] label maps task to spec user story for traceability (MP-020)
- Each phase ends at a checkpoint that runs the test suite; next phase MUST NOT begin while checkpoint fails (MP-018)
- Exact file paths are contractual — adjust only with a spec amendment if plan's structure changes
- Out-of-scope siblings per spec (collection, ingest, FTS5, Dewey, SSE/HTTP, fleet, multi-model) MUST NOT appear as tasks
- Constitution II (pure Go, no cgo, single binary) applies to every task — `sqlite-vec`/cgo tasks would be invalid
