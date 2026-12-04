# Tasks: Incremental Streaming Collector with Inline Threads

**Input**: Design documents from `/specs/006-collector-incremental-streaming/`
**Prerequisites**: plan.md, spec.md, research.md, data-model.md, contracts/collector.md, quickstart.md
**Feature Branch**: `006-collector-incremental-streaming` | **Originating Issue**: #23
**Tech Stack**: Go 1.25.0, `pkg/chrome` (CDP), `pkg/slackapi` (browser client + limiter), `pkg/rawrecord` (a306e77), `pkg/config` + `pkg/secrets`, cobra + huh/lipgloss

**Tests**: `go test -race -count=1 ./...` is the CI gate. FR-021/SC-006 require fake-client coverage for pagination, thread inline + re-check, edits as new revisions, and idempotent re-run. Tests run with injected fakes — no live Slack.

**Organization**: Tasks are grouped by user story so each story can be implemented, tested, and delivered as an independent increment. Foundational tasks block all stories.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: Can run in parallel (different files, no dependencies)
- **[Story]**: Which user story this task belongs to (e.g., US1, US2)
- Include exact file paths in descriptions
- Every task is one actionable unit — one file or one focused concern

## Path Conventions

All paths are repo-relative. New package is `pkg/collector/`; CLI wiring is `internal/cli/collect.go`. Runtime state file is `<configDir>/collector-state.json` honoring the global `--config` flag.

---

## Phase 1: Setup (Shared Infrastructure)

**Purpose**: Scaffold the new package and its test harness so subsequent phases have a place to land.

- [x] T001 Create package scaffold `pkg/collector/` with stub files `collector.go`, `state.go`, `scope.go`, `errors.go` and verify `go build ./pkg/collector/...` succeeds in `pkg/collector/collector.go`
- [x] T002 Add test fixtures and fake helpers scaffold for `pkg/collector` — `fake_client.go` and `fake_emitter.go` stubs that satisfy the planned interfaces in `pkg/collector/fake_client.go`

**Checkpoint**: `go vet ./pkg/collector/...` passes; package imports without cycle.

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: Shared data model, state persistence, collection scope, and narrow interfaces that every user story depends on. No user story work can begin until this phase is complete.

**⚠️ CRITICAL**: This phase BLOCKS all user story phases.

### Data model (per `data-model.md` + `research.md` Decisions 1–2, 7–8)

- [x] T003 Define `ConversationState`, `ThreadState` (map-entry doc type), and `UserState` with JSON tags, validation helpers, and `IsConversationKey` in `pkg/collector/state.go`
- [x] T004 Define `CollectorState` with custom `MarshalJSON`/`UnmarshalJSON` that partitions the flat object into `Conversations` + reserved `users` key, validates conversation IDs `^[CDGW][A-Z0-9]+$` and `ts` `^[0-9]+\.[0-9]+$`, and fails fast on corrupt input in `pkg/collector/state.go`
- [x] T005 Define `CollectionScope` (ordered, deduplicated `IDs` + `ByID` map) and `CollectorRunResult`/`ConversationResult`/`RunSummary` aggregate types in `pkg/collector/scope.go`
- [x] T006 Define `Options` struct and `New` constructor that validates non-empty scope and returns an error naming the missing scope in `pkg/collector/collector.go`

### State persistence (FR-012, FR-014, research Decisions 1 + 8, SC-002)

- [x] T007 Implement `StateStore` interface, `FileStateStore` with `Load` (missing file → empty state, corrupt → error naming path, no delete/overwrite) and `Save` (write to `<path>.tmp` with 0600 via `rawrecord.FilePerm` + `os.Rename`) honoring `--config` override via `config.DefaultConfigDir()` in `pkg/collector/state.go`
- [x] T008 Implement `MemoryStateStore` test double backed by maps with exported `Writes` counter for SC-002 byte-equal assertions in `pkg/collector/state.go`
- [x] T009 Implement `CollectionScope` loader: read `<configDir>/conversations.json` via `config.LoadConversations`, filter to `Export == true`, deduplicate by ID (keep first), validate at least one entry, fail fast naming missing scope, and never call `conversations.list` in `pkg/collector/scope.go`

### Narrow interfaces (per `contracts/collector.md`, `pkg/slackapi` reuse)

- [x] T010 Define `SlackClient` narrow interface (`GetConversationHistory`, `GetConversationReplies`, `GetUserInfo`) and `RecordEmitter`/`UserEmitter`/`Redactor` interfaces with method docs and error-classification contract in `pkg/collector/collector.go`
- [x] T011 Define `StateStore` error helpers and collector-specific error wrapping that delegates to `slackapi.Is*` classifiers (`IsAuthError`, `IsNotFoundError`, `IsRateLimitError`) in `pkg/collector/errors.go`

### Contract tests for foundational invariants

- [x] T012 [P] Add tests for `CollectorState` JSON round-trip, reserved `users` key partitioning, corrupt-file fail-fast, missing-file empty state, and `FileStateStore` 0600 + atomic rename in `pkg/collector/state_test.go`
- [x] T013 [P] Add tests for `CollectionScope` loader: filter `export:true`, dedup duplicate IDs, fail fast on missing/empty scope, and never emit for unlisted IDs in `pkg/collector/scope_test.go`
- [x] T051 Add security-control verification tests: `FileStateStore.Save` rejects a symlinked target path; state and scope loads reject a `--config` path containing `..` traversal segments (canonicalization + prefix verification); `New`/state validation rejects `TeamID` outside the safe charset; and typed auth errors carry no `xoxc`/`d` cookie/`Authorization` material in their message or wrapped errors in `pkg/collector/state_test.go` (numbered out of phase order to preserve task IDs referenced across artifacts)

**Checkpoint**: `go test -race -count=1 ./pkg/collector/...` passes for T003–T013 and T051; foundation is ready and user story phases can begin.

---

## Phase 3: User Story 1 — Bounded-Memory Streaming Collection (Priority: P1) 🎯 MVP

**Goal**: Stream `conversations.history` one page at a time and emit `pkg/rawrecord.MessageRecord` records without holding more than one history page in memory (FR-004, FR-005, FR-009, FR-010, FR-020, SC-001).

**Independent Test**: Run the collector against a fake `SlackClient` that returns 50 pages of 200 messages each and assert peak heap stays under a fixed budget (one history page + one thread page, `runtime.ReadMemStats`) and all pages are emitted in order without growth proportional to N.

### Implementation for User Story 1

- [ ] T014 [US1] Implement `Collector.Run` pagination loop: derive `oldest` from `CollectorState.LastSeenTS` per conversation (empty on first run → omit `oldest` per FR-005), call `GetConversationHistory` with `Limit: 200` and `Cursor`, emit records page-by-page, release page before next fetch, handle `HasMore` + `next_cursor` cursor advancement, and skip boundary messages where `ts <= last_seen_ts` in `pkg/collector/collector.go`
- [ ] T015 [US1] Implement record construction per #21 contract: `ContentHash` over pre-redaction canonical JSON via `rawrecord.ContentHash` (FR-010/FR-011), `RecordPath` UTC day bucket, `StripRaw`, `Validate` against `raw-record.schema.json` v1 (FR-009/FR-010), and `RedactionInfo{Redacted:false}` when redactor is nil (FR-011: nil→unredacted, non-nil→apply redaction before emit) in `pkg/collector/collector.go`
- [ ] T016 [US1] Handle empty page with `has_more: true` (advance via cursor, not completion) and out-of-order `ts` within a page (emit in observed order, advance `last_seen_ts` from greatest `ts` seen across all pages/threads) in `pkg/collector/collector.go`
- [ ] T017 [US1] Implement per-conversation failure isolation: `conversations.history` error for one conversation is recorded in `ConversationResult.Err`, does not abort remaining in-scope conversations, and `RunSummary` reports per-conversation outcomes in `pkg/collector/collector.go`
- [ ] T018 [US1] Handle edit/delete record emission: when `subtype: message_deleted` emit tombstone `MessageRecord{Deleted:true}` preserving `ts` + `conversation_id`; when re-observed message has same `ts` but different `content_sha256` emit new `MessageRecord` revision with updated `text`/`edited` and newer `collected_at` (FR-017/FR-018 edge cases) in `pkg/collector/collector.go`
- [ ] T050 [US1] Implement global auth-failure fail-fast: credential-extraction failure before the run, or 401/`IsAuthError` from any conversation at any point (even after earlier conversations succeeded), aborts the run immediately — no further conversations processed, in-flight conversation's staged state discarded, no state file written (every checkpoint remains at its pre-run value; per-conversation isolation does not apply to auth failures) — plus test: two-conversation run where the second returns 401 after the first succeeds, asserting the run aborts, the state file is untouched, and the surfaced typed error carries no auth material (`xoxc`/`d` cookie/`Authorization`) in `pkg/collector/collector.go` (numbered out of phase order to preserve task IDs referenced across artifacts)

### Tests for User Story 1

- [ ] T019 [US1] Add streaming tests: 50-page cursor chain completes with all messages emitted in order, empty page with `has_more:true` advances via cursor, `oldest` omitted on first run and set to `last_seen_ts` on incremental run, and `oldest==inclusive` boundary message is skipped via `ts <= last_seen_ts` in `pkg/collector/collector_test.go`
- [ ] T020 [US1] Add record-contract tests: `MessageRecord` validates against schema v1, `content_sha256` is hash of pre-redaction canonical JSON, `RecordPath` is UTC day bucket of record's own `ts`, nil redactor emits `Redacted:false` with empty `Categories`, and tombstone `Deleted:true` preserves `ts`/`conversation_id` in `pkg/collector/collector_test.go`
- [ ] T021 [US1] Add bounded-memory benchmark: fake client returns 50k messages (~1 KiB text payload each) across 50+ pages and peak heap assertion via `runtime.ReadMemStats` stays under the SC-001 budget — growth ≤ 32 MiB above the pre-run baseline (O(page size), not O(N); an O(N) accumulation at 50k × ~1 KiB ≈ 50 MiB would exceed it) in `pkg/collector/collector_test.go`

**Checkpoint**: US1 fully functional — `go test -race -count=1 ./pkg/collector/... -run TestCollect_Stream` passes and the memory benchmark proves SC-001.

---

## Phase 4: User Story 2 — Idempotent Re-Run With No New Messages (Priority: P1)

**Goal**: A re-run with no new Slack activity loads per-conversation state, emits zero records, makes no pushes, and leaves state byte-equal (FR-012, FR-013, FR-019, SC-002). Depends on US1 streaming being complete.

**Independent Test**: Run the collector twice against a fake client with identical state: seed a conversation, run once, capture emitted count, run again with no new messages, verify zero new records and byte-equal `collector-state.json` (or `MemoryStateStore.Writes == 0`).

### Implementation for User Story 2

- [ ] T022 [US2] Implement per-conversation staging + promote-after-success: accumulate candidate `last_seen_ts`/`threads`/`users` mutations in staging during streaming, promote only after that conversation's history + inline threads are fully emitted (FR-013), and write `collector-state.json` atomically once after all conversations only if at least one advanced — otherwise do not touch the file so byte-equal holds in `pkg/collector/collector.go`
- [ ] T023 [US2] Implement interrupt safety: `context` cancellation (SIGINT/SIGTERM) discards the in-flight conversation's staging and does not advance its checkpoint so next run resumes from prior `last_seen_ts` in `pkg/collector/collector.go`
- [ ] T024 [US2] Implement `oldest` incremental window: on re-run pass `oldest` as `last_seen_ts` so Slack returns 0 messages and threads; re-check threads only if `latest_reply` advanced (handled in US3 phase) and users only if `updated` advanced (handled in US4 phase) in `pkg/collector/collector.go`

### Tests for User Story 2

- [ ] T025 [US2] Add idempotent re-run test: seed state, run twice with unchanged Slack state, assert second run emits zero records, `StateStore.Save` not called (`Writes==0`), and state file byte-equal before/after using `MemoryStateStore` in `pkg/collector/collector_test.go`
- [ ] T026 [US2] Add staging isolation test: inject failure mid-conversation, assert that conversation's checkpoint does not advance while other conversations' staged state is promoted and overall `RunSummary` records per-conversation errors in `pkg/collector/collector_test.go`

**Checkpoint**: US1 + US2 both independently testable — `go test -race -count=1 ./pkg/collector/...` passes with zero-emission re-run and byte-equal state.

---

## Phase 5: User Story 3 — Thread Replies Inline With Late-Reply Catch-Up (Priority: P1)

**Goal**: Fetch thread replies inline via `conversations.replies` when a parent indicates replies, and re-check old threads whose `latest_reply` is newer than stored so late replies are not missed (FR-006, FR-007, FR-008, SC-003, SC-004). Depends on US1 streaming and US2 staging.

**Independent Test**: Seed a conversation with two threads, advance only one thread's `latest_reply`, run the collector, and verify it fetches exactly the updated thread and emits new replies with correct `thread_ts`.

### Implementation for User Story 3

- [ ] T027 [US3] Implement thread detection and inline fetch: when a streamed message has `reply_count > 0`, `reply_users` present, or `thread_ts == ts`, call `GetConversationReplies` with parent `ts`, follow `next_cursor` until `has_more` is false (independently cursor-driven per FR-008), and emit each reply as `MessageRecord` with `thread_ts` set to parent `ts` in `pkg/collector/collector.go`
- [ ] T028 [US3] Implement late-reply re-check via `latest_reply` string comparison: if `latest_reply` on the history parent is lexicographically `>` stored `Threads[thread_ts]`, re-fetch the thread and emit only replies with `ts > stored_latest_reply`; if `latest_reply` is malformed (`!^[0-9]+\.[0-9]+$`) treat as newer than stored and re-check without crashing; do not re-fetch threads whose `latest_reply` has not advanced in `pkg/collector/collector.go`
- [ ] T029 [US3] Handle thread edge cases: `thread_not_found` / deleted-parent response is a no-op without error, and thread reply pagination exhaustion returns to history pagination only after `has_more` is false in `pkg/collector/collector.go`

### Tests for User Story 3

- [ ] T030 [US3] Add inline thread tests: parent with `reply_count:3` triggers `conversations.replies` and replies are emitted with `thread_ts` set to parent `ts`; thread with paginated replies (3 pages) follows `next_cursor` to exhaustion and emits every reply exactly once in `pkg/collector/collector_test.go`
- [ ] T031 [US3] Add late-reply re-check tests: parent older than `last_seen_ts` but with newer `latest_reply` is re-fetched and only new replies emitted; unchanged `latest_reply` is not re-fetched; `thread_not_found` is a no-op; malformed `latest_reply` is treated as newer and triggers re-check without panic in `pkg/collector/collector_test.go`

**Checkpoint**: US1 + US2 + US3 all pass independently — late replies to 30-day-old threads are collected in the next incremental run with correct `thread_ts` (SC-003, SC-004).

---

## Phase 6: User Story 4 — User Profile Changes Folded Into Collection (Priority: P2)

**Goal**: Fold the v1 `discover` flow into the collector by refreshing `users.info` for the full state-tracked set and emitting user snapshots only when `updated` advances (FR-015, SC-007). Depends on US2 state file for the user set.

**Independent Test**: Fake client returns users with `updated` timestamps; change one user's `display_name`, run the collector, and verify a user snapshot with the new name is emitted while unchanged users are skipped.

### Implementation for User Story 4

- [ ] T032 [US4] Implement user refresh set: each run fetches `users.info` for `encountered_this_run ∪ state.Users` deduplicated, sequentially through the shared limiter at Tier 4 (600ms), and emits a user snapshot only when `fetched.Updated > stored[uid]`; per-user fetch errors (`user_not_found`, API errors) are recorded/skipped and do not abort message collection in `pkg/collector/collector.go`
- [ ] T033 [US4] Wire user emission surface: multiplex through `RecordEmitter` or companion `UserEmitter` seam so the collector does not force a future ingest rewrite; `state.Users` map is advanced only after successful emission and promoted with per-conversation staging in `pkg/collector/collector.go`

### Tests for User Story 4

- [ ] T034 [US4] Add user-refresh tests: full state-tracked set is fetched (encountered + state users), emission gated on `updated` advancing, unchanged users emit nothing, and per-user `users.info` failure does not abort message collection in `pkg/collector/collector_test.go`

**Checkpoint**: Profile changes are observed in the next run without a separate `discover` command — SC-007 passes with fake client.

---

## Phase 7: User Story 5 — Collection-Scope Access Control via conversations.json (Priority: P2)

**Goal**: The collector is scoped strictly to `conversations.json` — it reads that file as its access-control boundary and never enumerates the workspace (FR-003, SC-005-adjacent). Scope loading was scaffolded in Foundational; this phase hardens enforcement and fail-fast messaging.

**Independent Test**: Write a `conversations.json` with two listed IDs, seed fake client with three conversations, run the collector, and verify only the two listed IDs are collected; missing/empty scope fails fast naming the missing scope.

### Implementation for User Story 5

- [ ] T035 [US5] Enforce scope-as-boundary end-to-end: assert no `conversations.list` discovery path is called, ignore/de-drop any message from an unlisted conversation even if observed via a future API surface, and propagate the Foundational loader's fail-fast error with path context for missing/empty scope in `pkg/collector/collector.go`
- [ ] T036 [US5] Harden scope edge handling: idempotent dedup of duplicate conversation IDs in `conversations.json` to one entry per ID, stable ordering for deterministic `RunSummary`, and error messages that name the missing scope per US-5 acceptance scenarios in `pkg/collector/scope.go`

### Tests for User Story 5

- [ ] T037 [US5] Add scope enforcement tests: two-ID scope collects only those two IDs (third seeded conversation ignored), unlisted conversation ID is not emitted even if observed, duplicate IDs in scope collapse to one collection pass, and missing/empty scope fails fast with an error naming the missing scope in `pkg/collector/scope_test.go`

**Checkpoint**: Scope boundary is proven — no over-collection and clear fail-fast on misconfiguration.

---

## Phase 8: User Story 6 — Respect Slack Rate Limits (Priority: P3)

**Goal**: Respect Slack rate limits using the existing `pkg/slackapi/ratelimit.go` limiter with `Retry-After` backoff so the collector never overwhelms the API during thread bursts (FR-016, SC-008).

**Independent Test**: Fake client returns 429 with `Retry-After: 2` on the second page; verify the collector backs off for that duration, retries the same page, and completes.

### Implementation for User Story 6

- [ ] T038 [US6] Wire the shared `RateLimiter` — construct the real `*slackapi.Client` via `pkg/chrome` credential extraction (`localStorage.getItem('localConfig_v2')` + `d` cookie, FR-001/FR-002) with `DefaultTierIntervals` (Tier 3 1200ms for `conversations.history`/`conversations.replies`, Tier 4 600ms for `users.info`), route all Slack calls through `client.request` (`Wait` + `RecordSuccess`/`RecordRateLimit`, up to 3 retries), and ensure no concurrent calls bypass the limiter (sequential: one history page → its threads → next page) in `pkg/collector/collector.go`
- [ ] T039 [US6] Handle exhausted retry correctly: when 429 retries are exhausted, fail the run (or per-conversation entry under failure isolation) with an error identifying the endpoint and retry count in `pkg/collector/collector.go`

### Tests for User Story 6

- [ ] T040 [US6] Add rate-limit tests using a fake `SlackClient` that returns `*RateLimitError{RetryAfter:2s}` / typed 429: collector backs off for `Retry-After`, retries the same page, paces `conversations.replies` through the shared limiter (verify `NoOpRateLimiter` vs real limiter behavior), and fails with endpoint + retry count when retries are exhausted in `pkg/collector/collector_test.go`

**Checkpoint**: `conversations.history` + `conversations.replies` + `users.info` all pace through the shared limiter; burst thread fetches do not exceed Tier 3 interval.

---

## Phase 9: Polish & Cross-Cutting Concerns

**Purpose**: CLI wiring, edge-case hardening, documentation, and end-to-end verification that affect multiple stories.

### CLI and integration

- [ ] T041 Implement `get-out collect [--config <dir>]` command — load scope via `CollectionScope` loader, build Slack browser client via `pkg/chrome` credential extraction, run `Collector.Run`, print per-conversation `RunSummary` to stdout/stderr, and exit 0 on partial success / non-zero only when scope is missing, state is corrupt, or every conversation failed in `internal/cli/collect.go`
- [ ] T042 Wire `collect` command into `cmd/get-out/main.go` (or `internal/cli/root.go` registration) and add CLI help text describing `collect` behavior, `--config` override, and exit codes in `internal/cli/root.go`
- [ ] T043 Add `doctor` health note for `collector-state.json` (orphaned `export-index.json` warning, corrupt `collector-state.json` detection) and ensure it remains non-blocking per `contracts/collector.md` CLI contract in `internal/cli/selfservice.go`
- [ ] T044 Add `status` reporting for collector checkpoint summary (non-blocking; may surface per-conversation `last_seen_ts` counts) in `internal/cli/status.go`

### Edge cases and cross-cutting correctness

- [ ] T045 Harden cross-cutting edge cases in one pass: state file corrupt/unreadable fails fast naming path without delete/overwrite, missing state file on first run treats all in-scope conversations as unseen (`oldest` not set), edited messages emit new `MessageRecord` with distinct `content_sha256` + newer `collected_at` (SC-005) verifiable via `DedupKey`, and per-conversation staging never moves `LastSeenTS` backward in `pkg/collector/collector.go`
- [ ] T046 Add fake-client contract tests that prove SC-006 end-to-end: history pagination across multiple cursors, thread inline fetch and late-reply re-check, edits producing new revisions, and idempotent re-run (zero records, byte-equal) all pass with no live Slack in `pkg/collector/collector_test.go`

### Validation and documentation

- [ ] T047 [P] Run `quickstart.md` validation scenarios end-to-end: first run streams from oldest history with non-zero records, immediate re-run is zero records with byte-equal state, late reply to old thread is collected with correct `thread_ts`, user display-name change is observed as updated snapshot, and `diff ~/.get-out/collector-state.json /tmp/before.json` is empty on empty run in `specs/006-collector-incremental-streaming/quickstart.md` (manual verification, no code change)
- [ ] T048 [P] Add or update `README.md` with `get-out collect` usage, state file location/permissions, launchd `StartInterval: 900` example, and per-conversation `RunSummary` log-line example per constitution §IX in `README.md`
- [ ] T049 Update `AGENTS.md` project structure to include `pkg/collector/` (`collector.go`, `state.go`, `scope.go`, `errors.go`, `fake_client.go`) and `internal/cli/collect.go` plus `config/conversations.json` scope note in `AGENTS.md`

---

## Dependencies & Execution Order

### Phase Dependencies

- **Setup (Phase 1)**: No dependencies — can start immediately.
- **Foundational (Phase 2)**: Depends on Setup — BLOCKS all user story phases.
- **User Stories (Phases 3–8)**: All depend on Foundational completion.
  - Phases 3 (US1), 4 (US2), 5 (US3) are P1 and carry the MVP; US1 must come first because US2/US3 build on its streaming loop and staging.
  - Phase 6 (US4, P2) depends on Foundational user-state shape — can start after US2 staging lands, or after US3.
  - Phase 7 (US5, P2) depends on Foundational scope loader — refinements can land at any point after Foundational; placed here to avoid churn on the happy path.
  - Phase 8 (US6, P3) depends on Foundational limiter contract — burst-pacing tests are meaningful once US3 thread bursts exist.
  - Once Foundational completes, US4–US6 can proceed in parallel if staffed.
- **Polish (Phase 9)**: Depends on all desired user stories being complete; CLI wiring (T041–T044) has no business logic left behind it.

### User Story Dependencies

- **US1 (Bounded-Memory Streaming, P1)**: After Foundational — no dependencies on other stories; delivers the core streaming + `MessageRecord` contract.
- **US2 (Idempotent Re-Run, P1)**: After Foundational + US1 — staging + `oldest` window only meaningful once streaming exists.
- **US3 (Thread Replies Inline, P1)**: After Foundational + US1 + US2 — inline fetch needs streaming, late-reply needs per-thread stored map from US2 state.
- **US4 (User Profile Refresh, P2)**: After Foundational — uses `state.Users` map; benefits from US2 staging but not strictly blocked by US3.
- **US5 (Access Control, P2)**: After Foundational — loader + deduplication already present; this phase proves the boundary invariants.
- **US6 (Rate Limits, P3)**: After Foundational — limiter reuse is end-to-end; burst-pacing assertions gain coverage once US3 thread fetches exist.

```
Phase 1 (Setup) → Phase 2 (Foundational) ─┬→ Phase 3 (US1 P1 Streaming) → Phase 4 (US2 P1 Idempotent) → Phase 5 (US3 P1 Threads)
                                           ├→ Phase 6 (US4 P2 Users)
                                           ├→ Phase 7 (US5 P2 Scope)
                                           └→ Phase 8 (US6 P3 Rate Limits)
                                                              │
                                                              ▼
                                                        Phase 9 (Polish)
```

### Within Each User Story

- Types/models before Collector methods
- Collector methods before edge-case hardening
- Core implementation before integration
- Tests that assert contract behavior alongside implementation (not pure TDD gate)
- Story checkpoint passes before moving to next priority

### Parallel Opportunities

- All Setup tasks marked [P] can run in parallel (none currently — T001 → T002 is sequential)
- Within Foundational: T003, T008, T012, T013 can run in parallel across files; T004 depends on T003 (same file `state.go`), T005 → T009 share `scope.go`
- Once Foundational completes, US4 (users), US5 (scope), and US6 (rate limits) can start in parallel if staffed
- Test tasks within a story are sequential by default — most share `pkg/collector/collector_test.go`; per MP-017, `[P]` applies only across different files with no dependencies (e.g., T012 `state_test.go` ∥ T013 `scope_test.go`)
- CLI polish tasks T047, T048 are parallel (different files `quickstart.md`/`README.md` are docs-only)
- Different user stories can be worked on in parallel by different team members after US1 lands

---

## Parallel Example: User Story 1

```bash
# After Foundational, US1 implementation is sequential on collector.go —
# but its tests split cleanly once streaming lands:

# Launch test tasks for US1 together (same file, independent functions):
Task: "Streaming tests — cursor chain, empty page, oldest, boundary skip" in pkg/collector/collector_test.go
Task: "Record-contract tests — schema v1, ContentHash, RecordPath, tombstone" in pkg/collector/collector_test.go
Task: "Bounded-memory benchmark — 50k messages, peak heap budget" in pkg/collector/collector_test.go
```

## Parallel Example: Foundational

```bash
# Foundational has real file-level parallelism — T003 (state.go) and T005 (scope.go)
# touch different files and have no ordering constraint:

Task: "Define ConversationState/UserState helpers" in pkg/collector/state.go
Task: "Define CollectionScope + RunSummary types" in pkg/collector/scope.go

# Test packs are file-parallel when they validate different invariants:
Task: "CollectorState JSON round-trip + 0600/rename tests" in pkg/collector/state_test.go
Task: "CollectionScope loader tests — filter, dedup, fail-fast" in pkg/collector/scope_test.go
```

---

## Implementation Strategy

### MVP First (User Stories 1–3 Only)

1. Complete Phase 1: Setup (T001–T002)
2. Complete Phase 2: Foundational (T003–T013) — CRITICAL, blocks all stories
3. Complete Phase 3: US1 Streaming (T014–T021, T050) — **STOP and VALIDATE**: streaming benchmark passes
4. Complete Phase 4: US2 Idempotent (T022–T026) — **STOP and VALIDATE**: byte-equal re-run
5. Complete Phase 5: US3 Threads (T027–T031) — **STOP and VALIDATE**: late-reply catch-up
6. Deploy/demo if ready — three P1 stories together are the v2 collector MVP for 15-minute launchd

### Incremental Delivery

1. Setup + Foundational → Foundation ready
2. Add US1 (Streaming) → Test independently → Demo (streaming proves bounded heap)
3. Add US2 (Idempotent) → Test independently → Demo (re-run proves repeatable cadence)
4. Add US3 (Threads) → Test independently → Demo (late replies prove archive completeness)
5. Add US4 (Users) → Test independently → Demo (profile refresh folds in `discover`)
6. Add US5 (Scope) → Test independently → Demo (access-control boundary proven)
7. Add US6 (Rate Limits) → Test independently → Demo (429 backoff + pacing proven)
8. Polish — CLI, docs, launchd example

Each story adds value without breaking previous stories.

### Parallel Team Strategy

With multiple developers after Foundational (T003–T013) completes:

- Developer A: US1 → US2 → US3 chain (P1, sequential — streaming → staging → threads)
- Developer B: US4 (Users) — independent of streaming except for user-set staging
- Developer C: US5 (Scope enforcement) — independent refinement of the loader
- Developer D: US6 (Rate limits) — independent pacing invariants, richer once US3 thread bursts exist
- All converge on Polish (Phase 9) for CLI integration and doc sweep

---

## Notes

- [P] tasks = different files, no dependencies (per meta-prompt MP-017; same file MUST NOT both carry [P])
- [Story] label maps task to its user story for traceability (MP-020)
- Each user story is independently testable — acceptance scenarios in `spec.md` carry concrete Given/When/Then
- `pkg/slackapi` already provides `GetConversationHistory`, `GetConversationReplies`, `GetUserInfo` + `ratelimit.go` — collector reuses them, does not reimplement
- `pkg/rawrecord` already provides `MessageRecord`, `ContentHash`, `RecordPath`, `DedupKey`, `Validate` — this feature conforms to that contract verbatim (commit a306e77)
- `pkg/chrome` already provides `ExtractCredentials` (CDP `localConfig_v2` + `d` cookie) — collector reuses it per FR-001/FR-002
- `pkg/config` already provides `LoadConversations` — collector wraps it with filter/dedup/fail-fast per FR-003
- State file is `~/.get-out/collector-state.json` honoring `--config` (Clarifications in spec.md; 0600 + atomic rename per FR-014)
- User refresh set is full state-tracked `encountered ∪ state.Users` (Clarifications; Tier 4 600ms); empty-run emits nothing so SC-002 byte-equal still holds
- `conversations.json` + `people.json` in `config/` are gitignored except examples
- Stop at any checkpoint to validate story independently — `go test -race -count=1 ./pkg/collector/...`

---

## Task Summary

| Phase | Focus | Tasks | Parallel |
|-------|-------|-------|----------|
| 1 | Setup | T001–T002 (2) | — |
| 2 | Foundational | T003–T013, T051 (12) | 2 [P] |
| 3 | US1 Streaming (P1) 🎯 | T014–T021, T050 (9) | 0 [P] |
| 4 | US2 Idempotent (P1) | T022–T026 (5) | 0 [P] |
| 5 | US3 Threads (P1) | T027–T031 (5) | 0 [P] |
| 6 | US4 User Refresh (P2) | T032–T034 (3) | 0 [P] |
| 7 | US5 Scope ACL (P2) | T035–T037 (3) | 0 [P] |
| 8 | US6 Rate Limits (P3) | T038–T040 (3) | 0 [P] |
| 9 | Polish | T041–T049 (9) | 2 [P] |
| **Total** | | **51 tasks** | **4 [P]** |

- **Tasks per user story**: US1: 8, US2: 5, US3: 5, US4: 3, US5: 3, US6: 3
- **Independent test criteria**: Each story's section carries its Given/When/Then acceptance gate runnable with a fake `SlackClient` (no live Slack)
- **Suggested MVP scope**: Phases 1–5 (Setup + Foundational + US1–US3) — three P1 stories delivering bounded streaming, idempotent re-runs, and thread catch-up for 15-minute launchd
- **Format validation**: All 51 tasks follow `- [ ] TNNN [P?] [USx?] Description with file path`

