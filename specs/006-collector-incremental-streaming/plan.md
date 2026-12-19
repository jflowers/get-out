# Implementation Plan: Incremental Streaming Collector with Inline Threads

**Branch**: `006-collector-incremental-streaming` | **Date**: 2026-12-04 | **Spec**: [spec.md](./spec.md)
**Input**: Feature specification from `/specs/006-collector-incremental-streaming/spec.md`

## Summary

Introduce `pkg/collector`, the v2 incremental streaming collector that replaces the v1 export path. It reuses existing `pkg/chrome` CDP credential extraction and `pkg/slackapi` browser client, streams `conversations.history` one page at a time (FR-004/FR-020 bounded-memory, SC-001), fetches thread replies inline via `conversations.replies` with late-reply re-check via `latest_reply` string comparison (FR-006/FR-007/FR-008, SC-003/SC-004), folds in `users.info` refresh for the full state-tracked set (FR-015, SC-007), and emits `pkg/rawrecord.MessageRecord` records (FR-009/FR-010) to the `raw/` JSONL layout from #21. Scope is strictly `conversations.json` (FR-003, US-5) and checkpoint state lives in a single JSON file at `~/.get-out/collector-state.json` honoring `--config` (FR-012/FR-014, 0600 + atomic rename). Rate limiting is handled through the existing `pkg/slackapi/ratelimit.go` limiter with 429 `Retry-After` backoff (FR-016, SC-008). The collector is suitable for 15-minute launchd scheduling on M1 with failure isolation and no side effects on empty re-runs (FR-013/FR-019, SC-002).

## Technical Context

**Language/Version**: Go 1.25.0
**Primary Dependencies**: Chromedp (CDP via `pkg/chrome`), `pkg/slackapi` (`client.go`, `ratelimit.go`, `errors.go`, `types.go`), `pkg/rawrecord` (commit a306e77 — `MessageRecord`, `RecordPath`, `ContentHash`, `StripRaw`, `FilePerm`), `pkg/config` (`conversations.json` scope), `pkg/secrets` (if credential helpers needed), cobra v1.10.2 (CLI), charmbracelet/huh + lipgloss (existing self-service UX)
**Storage**: JSON files in `~/.get-out/` (no database) — `conversations.json` (scope, read-only for collector), `collector-state.json` (new; single JSON object keyed by conversation ID with `last_seen_ts` + per-thread `latest_reply` map + top-level `users` map per Clarifications; `~/.get-out/` canonical root per 003-distribution, honoring `--config` override), plus `raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl` day-bucketed JSONL per #21 layout (emitter target; transport to archive host ingest is #24 out of scope)
**Testing**: `go test -race -count=1 ./...` (existing project standard); fake `SlackClient` + `RecordEmitter` + `StateStore` (`MemoryStateStore`) for FR-021/SC-006 required coverage: pagination, thread inline + re-check, edits → new revision, idempotent re-run; bounded-memory benchmark with `runtime.ReadMemStats`
**Target Platform**: macOS (M1 launchd every 15 min — primary), Linux (CLI secondary)
**Project Type**: Single Go binary (CLI)
**Performance Goals**: SC-001: 50k messages across 50+ pages completes with peak heap = one history page + one thread page (O(page size), not O(N)); SC-002 empty re-run is zero-emission/zero-push/byte-equal; SC-008 429 `Retry-After` backoff completes within 15-minute window; typical sync 5-20 new messages per conversation per run at `~/.get-out/` scope (tens to low hundreds of users) via `users.info` Tier 4 (~100/min)
**Constraints**: Owner-only state file (0600 per FR-014/constitution VI(b)), atomic rename writes, no concurrent Slack API calls bypassing limiter (FR-016), handle 429 `Retry-After` with retry, malformed `latest_reply` re-check without crash, dedup duplicate IDs in scope, `oldest` omitted on first run (FR-005), thread `thread_not_found` → no-op, state only advances after fully emitted page+threads (FR-013), no database per AGENTS.md, no hardcoded credentials per constitution VI
**Scale/Scope**: Personal use; `conversations.json` typically <10 curated conversations (DMs, group DMs, channels), tens to low hundreds of users in state-tracked set, hundreds of entries in state file, single M1 collector host pushing to archive host ingest (#24)

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

| Principle | Status | Notes |
|-----------|--------|-------|
| I. Session-Driven Extraction | ✅ Pass | Collector obtains credentials exclusively via existing `pkg/chrome` CDP `localStorage.getItem('localConfig_v2')` `xoxc` + `d` cookie path. No manual OAuth tokens or API keys when valid browser session exists (FR-001/FR-002). Uses `pkg/slackapi` browser client for all calls. |
| II. Go-First Architecture | ✅ Pass | New `pkg/collector/` is pure Go (package + narrow `SlackClient`/`RecordEmitter`/`StateStore`/`Redactor` interfaces per contracts/collector.md). Single static binary with minimized deps (existing limiter + rawrecord only). |
| III. Stealth & Reliability | ✅ Pass | Reuses existing CDP browser session and natural user headers; consumes shared `pkg/slackapi/ratelimit.go` pacing (Tier 3/4 intervals) and `Retry-After` 429 backoff. No new stealth surface. |
| IV. Two-Tier Extraction Strategy | ✅ Pass | Uses Tier 1 API Mimicry exclusively: `conversations.history`, `conversations.replies`, `users.info` via internal endpoints. No DOM scraping needed; two-tier unchanged. |
| V. Concurrency & Resilience | ✅ Pass | Phase 0 suspension refers to removed export, not collection — checkpoint is reinstated as `collector-state.json` per #20-#27/#34 and FR-012/013/014. Run is launchd-suitable (start from state, bounded work, per-conversation summary, failure isolation). Sequential streaming with one-page invariant avoids `errgroup` concurrency that would bypass limiter; matches constitution checkpoint intent. |
| VI. Security First | ✅ Pass | No hardcoded `xoxc`/cookies. Tokens read from active browser session at runtime. State file written 0600 on user-owned local storage (method (b) approved pattern consistent with `token.json`/`credentials.json` precedent). No credentials beyond state-derived Slack timestamps persisted. |
| VII. Output Format | ✅ Pass | Drive retired per #19/#34; v2 local archive contract applies. Collector emits `pkg/rawrecord.MessageRecord` valid against `raw-record.schema.json` draft 2020-12 v1 with `content_sha256` over pre-redaction canonical JSON, filed at `RecordPath` UTC day bucket — verbatim #21 contract for ingest validity. |
| VIII. Google Drive Integration | ✅ Pass | Retired per #19. No Drive dependency. Collector transport-agnostic via `RecordEmitter` seam; ingest receiver is #24. |
| IX. Documentation Maintenance | ✅ Pass | AGENTS.md, README.md, constitution updates tracked in tasks. Change requires documentation before commit per Governance. |

**Initial gate: PASS. No violations — proceeding to Phase 0.**

**Re-check after Phase 1 design: PASS.** All principles remain satisfied with detailed design in `research.md`, `data-model.md`, and `contracts/collector.md`. Per-conversation staging + promote-after-success preserves FR-013, 0600 + atomic rename in `FileStateStore` preserves VI, shared limiter preserves III.

**Website Documentation Gate (AGENTS.md)**: this
change adds a user-facing CLI command
(`get-out collect`) and a new on-disk contract
(`collector-state.json`). An issue in
`unbound-force/website` tracking the required
documentation MUST be filed before the
implementing PR merges (alongside T048/T049
local docs tasks).
*(Superseded 2026-12-07: get-out is not an Unbound Force project and has no website; the gate was removed from AGENTS.md and no `unbound-force/website` issue is required.)*

## Project Structure

### Documentation (this feature)

```text
specs/006-collector-incremental-streaming/
├── plan.md              # This file (/speckit.plan command output)
├── research.md          # Phase 0 output — state file, user refresh, streaming, threads, rate-limit, record contract, failure isolation decisions
├── data-model.md        # Phase 1 output — ConversationState, ThreadState, UserState, CollectorState, CollectionScope, MessagePage, Collector entities
├── quickstart.md        # Phase 1 output — prerequisites, first run, incremental re-run, state file, verification
├── contracts/           # Phase 1 output — interface contracts
│   └── collector.md     # SlackClient, RecordEmitter, UserEmitter, StateStore, Redactor, Collector, CLI, behavioral scenarios
└── tasks.md             # Phase 2 output (/speckit.tasks command - NOT created by /speckit.plan)
```

### Source Code (repository root)

```text
get-out/
├── cmd/get-out/main.go           # CLI entry point (wire collect command; no structural change)
├── internal/cli/
│   ├── root.go                   # Base command + global --config flag (honored for state file path)
│   ├── selfservice.go            # init, doctor, setup-browser (doctor may add collector-state.json health note, non-blocking)
│   ├── collect.go                # NEW: collect command — loads scope, builds Slack client via pkg/chrome, runs collector, prints RunSummary
│   ├── status.go                 # Existing status command (may surface collector checkpoint later, non-blocking)
│   └── helpers.go                # Shared formatting helpers
├── pkg/
│   ├── chrome/                   # CDP client (chrome.go, token.go) — unchanged, reused
│   ├── slackapi/                 # Browser client (client.go, ratelimit.go, errors.go, types.go) — unchanged, reused via SlackClient interface
│   ├── rawrecord/                # Record contract a306e77 (record.go, layout.go, hash.go, redact.go, schema.go, validate.go) — unchanged, consumed
│   ├── config/                   # Config loading (config.go, types.go) — unchanged, provides conversations.json scope + config dir
│   ├── secrets/                  # SecretStore interface + KeychainStore/FileStore — unchanged
│   ├── parser/                   # Slack mrkdwn conversion — unchanged
│   ├── ollama/                   # Ollama REST API client (005) — unchanged
│   ├── models/                   # Shared domain types (ConversationType) — unchanged
│   └── collector/                # NEW PACKAGE (this feature)
│       ├── collector.go          # Collector orchestrator — Run loop, per-conversation streaming, thread inline + re-check
│       ├── state.go              # CollectorState / ConversationState / UserState, FileStateStore (0600 + atomic rename), MemoryStateStore for tests
│       ├── scope.go              # CollectionScope loader — read conversations.json, filter export:true, dedup, validate non-empty
│       └── errors.go             # Collector-specific error typing/wrapping if needed (delegates to slackapi.Is* helpers)
├── config/                       # Example config files (gitignored except examples)
│   ├── settings.json
│   ├── conversations.json        # Scope source — user-curated list of DM/group DM/channel IDs
│   └── people.json
└── ~/.get-out/                   # Runtime config dir (honors --config override)
    ├── chrome-data/              # Chrome profile (setup-browser)
    ├── conversations.json        # Scope — copied/deployed here
    ├── collector-state.json      # NEW: per-conversation checkpoint (FR-012; replaces export-index.json; 0600)
    ├── settings.json
    └── export-index.json         # Legacy v1 checkpoint (orphaned; warning only if present)
```

**Structure Decision**: Single-project CLI layout per constitution and AGENTS.md. New `pkg/collector/` package isolates all incremental-streaming logic behind `SlackClient`/`RecordEmitter`/`StateStore`/`Redactor` interfaces, keeping the real `*slackapi.Client` and state file I/O as the default wiring and enabling fake-client tests (FR-021) without live Slack. Existing packages (`pkg/chrome`, `pkg/slackapi`, `pkg/rawrecord`, `pkg/config`) are reused, not modified, except for a minimal new CLI file `internal/cli/collect.go` that wires the collector command.

## Complexity Tracking

> **Fill ONLY if Constitution Check has violations that must be justified**

| Violation | Why Needed | Simpler Alternative Rejected Because |
|-----------|------------|-------------------------------------|
| — | — | — |

No constitution violations to justify. All new code follows existing patterns.
