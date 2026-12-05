# Implementation Plan: One-Time Backfill of Full History into raw JSONL

**Branch**: `008-one-time-backfill-of-full-history-into-r` | **Date**: 2026-12-05 | **Spec**: [spec.md](./spec.md)
**Input**: Feature specification from `/specs/008-one-time-backfill-of-full-history-into-r/spec.md`

## Summary

Seed lap1's `raw/` JSONL archive by running `get-out collect --full` over all `conversations.json` entries (~80K messages) with Granite Guardian redaction. The existing `pushingEmitter` classifies and POSTs one record at a time (batch-of-1) — correct for the 15-minute incremental cadence but infeasible for 80K messages (~80K Ollama generate calls vs ~800 at chunkSize 100). This change delivers a batched push path, configurable batch sizes with calibration-derived defaults, a throughput calibration harness for the M1, per-conversation count recording, a verification report against the old `export-index.json`, and a runbook — without executing the 80K run itself.

## Technical Context

**Language/Version**: Go 1.25.0

**Primary Dependencies**: `pkg/collector` (streaming engine,
`SlackClient`/`RecordEmitter`/`StateStore` seams, `FileStateStore`
0600 atomic, `collector.Full` re-stream), `pkg/redact`
(`Redactor.RedactBatch`, `Classifier` interface, `chunkSize` 100,
`classifyTimeout` 30s, `ValidCategories`/`ErrInvalidCategory`),
`pkg/ollama` (`Guardian.Classify` — one Ollama generate call per
batch, `ValidCategories`, retry + err-on-caution fallback),
`pkg/rawrecord` (`MessageRecord` v1, `Validate` (in-memory
struct check) and `ValidateBytes` (wire/JSONL boundary),
`RecordPath`/`DedupKey`/`ContentHash`/`StripRaw`, `FilePerm`
0600/`DirPerm` 0700), `pkg/push` (`Pusher.PostBatch` — bare JSON
array POST to `/ingest`, 30s timeout, 3×5xx retry, `validateAck`
with `accepted+duplicate+rejected == batchLen`), `pkg/tunnel`
(`Manager.Ensure` — probe-or-spawn `ssh -N -L`), `pkg/config`
(`CollectorConfig`/`ServerConfig`/`ConversationsConfig` with
`IngestEndpoint` HTTPS, `SSHTarget` allow-list, traversal guard),
`pkg/chrome` CDP credential extraction, `cobra` v1.10.2,
`charmbracelet/log`

**Storage**: JSON files in `~/.get-out/` (or `--config`
override) — `conversations.json` (scope, read-only),
`collector-state.json` (checkpoint: `last_seen_ts` + per-thread
`latest_reply` + `users` map, 0600 atomic, ack-gated, persisted
per acked batch on the batched path),
`raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl` on lap1
(ingest sole writer, dedup by content-hash). No database.
`export-index.json` on collector machine is the read-only
verification baseline (not in repo).

**Testing**: `go test -race -count=1 ./...`; fakes for Slack
client (`FakeSlackClient`), classifier (`FakeClassifier`/
`FakeRedactor`), ingest (`httptest` server + temp archive
root), SSH tunnel (`tunnel.Manager` with stub `ssh` binary via
`collectSSHPath` seam), plus synthetic `raw/` census and
`export-index.json` fixtures for verification; calibration
tests against stub Ollama; exit-code matrix per
`internal/cli/exitcodes.go` (0/1/2/3/4/5/6/7)

**Target Platform**: macOS M1 launchd every 15 min (primary:
incremental + backfill), Linux secondary (lap1 ingest)

**Project Type**: Single Go binary (`cmd/get-out/main.go` entry
point)

**Performance Goals**: Batched classification ≤1 Ollama
generate call per `chunkSize` (100) messages → ≤800 calls for
80K messages; ingest ≤1 POST per `ingestBatchSize` records; one
history page + one thread page resident (bounded-memory,
FR-020); calibration at ≥3 batch sizes reports msgs/sec and
p50/p95 latency

**Constraints**: Owner-only state file (0600, atomic rename,
ack-gated — no advance on failed/rejected batch), per-batch
durable Save on the batched path, fail-closed redaction (no
unredacted POST on classification failure — exit 6), SSH
allow-list injection guard, stable exit codes, no concurrent
Slack calls bypassing limiter, no local `raw/` writes on M1
when `collector.ingestEndpoint` set, no message text in logs
or error strings (MR-FR-001)

**Scale/Scope**: Personal use; 39 conversations, ~42K messages
+ ~37K thread replies (2023-01–2026-08, estimate; actual may
be higher/lower per deletions and messages since 2026-08),
~800 batches at chunkSize 100

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

| Principle | Status | Notes |
|-----------|--------|-------|
| I. Session-Driven Extraction | ✅ Pass | Credentials exclusively via `pkg/chrome` CDP `localConfig_v2` `xoxc` + `d` cookie (`collector.WireSlackClient`). No manual OAuth tokens. Backfill source is Slack API only — no Google Docs import (FR-010). |
| II. Go-First Architecture | ✅ Pass | All new code in Go. New packages under `pkg/` (`pkg/batch`, `pkg/calibrate`, `pkg/verify` or `internal/cli` subcommands). Single static binary, minimal deps. |
| III. Stealth & Reliability | ✅ Pass | Reuses existing CDP session + natural headers + shared `slackapi` rate limiter (429 backoff). Ingest POST behind SSH forward unchanged. No new Slack API surfaces. |
| IV. Two-Tier Extraction Strategy | ✅ Pass | Tier 1 API Mimicry exclusively: `conversations.history`, `conversations.replies`, `users.info`. No DOM scraping. |
| V. Concurrency & Resilience | ✅ Pass | Checkpoint reinstated as `collector-state.json` with per-conversation staging + ack-gated promote (FR-008/FR-009). Batch granularity resume: failed batch re-collected on next run, acked batch deduplicated by ingest. Interrupt stops at batch boundary, checkpoint at last ack. |
| VI. Security First | ✅ Pass | No hardcoded tokens. State 0600 atomic. SSH allow-list enforced. Redaction at push boundary — every record classified before POST, fail-closed on classifier error (FR-002). No message text in logs. |
| VII. Output Format | ✅ Pass | v2 local archive (raw/ JSONL) — no Drive. Records validated via `rawrecord.Validate` before push; ingest enforces schema + redaction guard. |
| VIII. Google Drive Integration | ✅ Pass | Retired per #19. No Drive code. Backfill explicitly does not import from Docs (FR-010). |
| IX. Documentation Maintenance | ✅ Pass | README/AGENTS updates + runbook (`quickstart.md`) tracked as tasks; CLI flags documented before merge. New `calibrate`/`verify` commands and `collect` batch flags are user-facing — a `unbound-force/website` tracking issue MUST be filed per the Website Documentation Gate before the implementing PR merges (task T065, spec.md Documentation Impact). |

**Initial gate: PASS. No violations — proceeding to Phase 0.**

**Re-check after Phase 1 design: PASS.** Detailed design in `research.md`, `data-model.md`, `contracts/collect.md` preserves all principles: batch-level ack-gated state + 0600 atomic rename (VI), fail-closed batch redaction (VI), SSH allow-list (VI), bounded-memory streaming (V), single-Ollama-call-per-chunk (II/III — rate limiter not bypassed).

## Project Structure

### Documentation (this feature)

```text
specs/008-one-time-backfill-of-full-history-into-r/
├── plan.md              # This file
├── research.md          # Phase 0 output — batching, calibration, state-advance, verification decisions
├── data-model.md        # Phase 1 output — BackfillRun, MessageBatch, ThroughputSample, VerificationReport entities
├── quickstart.md        # Phase 1 output — runbook: prereqs, calibration, collect --full, resume, verification
├── contracts/           # Phase 1 output — CLI + batch contracts
│   ├── collect.md       # get-out collect --full batch flags, exit codes, progress logging contract
│   ├── calibrate.md     # get-out calibrate flags and output contract (throughput table + recommendation)
│   └── verify.md        # get-out verify flags and output contract (per-conversation diff report)
└── tasks.md             # Phase 2 output (created by /speckit.tasks)
```

### Source Code (repository root)

```text
get-out/
├── cmd/get-out/main.go              # CLI entry point (wire new subcommands)
├── internal/cli/
│   ├── root.go                      # Base command + global --config flag (consumed)
│   ├── collect.go                   # UPDATED: add --redact-batch-size / --ingest-batch-size flags; wire pkg/batch emitter when batch size > 1 (thin cobra wiring only)
│   ├── calibrate.go                 # NEW: get-out calibrate — throughput harness (synthetic messages → Ollama at multiple batch sizes → recommendation)
│   ├── verify.go                    # NEW: get-out verify — census raw/ vs export-index.json comparison report
│   ├── exitcodes.go                 # Existing stable exit codes 0/1/2/3/4/5/6/7 (consumed)
│   ├── helpers.go                   # Shared formatting helpers (consumed)
│   └── status.go                    # Existing collector checkpoint display (consumed)
├── pkg/
│   ├── chrome/                      # CDP client — unchanged, reused
│   ├── slackapi/                    # Browser client + ratelimit — unchanged, reused
│   ├── rawrecord/                   # Record contract a306e77 — consumed, not modified
│   ├── collector/                   # Streaming collector — consumed (state, scope, streaming); NOT modified (decorator approach needs no EmitBatch seam)
│   ├── batch/                       # NEW (008): batchingEmitter (emitter.go) — RecordEmitter decorator: buffer N records, RedactBatch per chunk, PostBatch per ingest batch, ack-gated per-batch state promote + durable 0600 Save; DefaultRedactBatchSize/DefaultIngestBatchSize constants; own emitter_test.go
│   ├── redact/                      # Redaction — consumed (Redactor.RedactBatch, Classifier seam, ValidCategories)
│   ├── ollama/                      # Ollama client/guardian — consumed
│   ├── config/                      # Config loading — consumed (CollectorConfig/ServerConfig)
│   ├── push/                        # Ingest HTTP client — consumed (Pusher.PostBatch, ack policy)
│   ├── tunnel/                      # SSH forward manager — consumed (Manager.Ensure)
│   └── ingest/                      # Server side — consumed as contract, not modified
└── .specify/memory/constitution.md
```

**Structure Decision**: New CLI logic in `internal/cli` (thin: flag parsing → domain wiring). The batching emitter lives in a new `pkg/batch` package (`emitter.go`) — it owns real domain logic (buffering, ack-gated staging, per-batch durable state persistence) with its own unit-test matrix, so it gets a package like every other push-boundary concern (`pkg/push`, `pkg/tunnel`, `pkg/redact`); `internal/cli/collect.go` only parses flags and injects the emitter via `collector.Options.Emitter`. A `pkg/collector` seam was considered and rejected — research §1 already rejects modifying the collector for a push-layer optimization, and a decorator in its own package keeps the collector's contract and test matrix untouched. Calibration and verification are separate `internal/cli` subcommands (`calibrate.go`, `verify.go`) that may extract thin `pkg/calibrate`/`pkg/verify` helpers for testability. Follows Go convention pack AP-001/AP-002/AP-007 and existing `pkg/collector` injection pattern (Options/Result + Run, no global state). The batching emitter follows the same seam discipline: it satisfies `collector.RecordEmitter` so the collector needs no modification — the collector streams records into it one at a time, and it flushes in batches.

## Complexity Tracking

> No constitution violations to justify. All new code follows existing patterns (Options/Result + Run, interface injection, atomic state writes, allow-list validation, fail-closed redaction).

## Phase 0: Research

**Status**: Complete
**Output**: [research.md](./research.md)

Key decisions:

1. **Batched push path**: A `batchingEmitter` — in a new `pkg/batch` package, keeping `internal/cli` thin cobra wiring — decorates `collector.RecordEmitter` — the collector streams records one at a time into it (no collector change needed), it buffers up to `ingestBatchSize` records, calls `redactor.RedactBatch` once (which internally chunks at its `chunkSize` — default 100 — into Ollama calls), then `pusher.PostBatch` once. The batched path is the shipped default — interim constants `DefaultRedactBatchSize=100` / `DefaultIngestBatchSize=50` per the data-model.md §3 defaults table, final values from M1 calibration (FR-005) — while `ingestBatchSize=1` maps to the existing `pushingEmitter` (single-record compatibility for the incremental cadence) and batching activates when `ingestBatchSize > 1`. This preserves the collector's single-goroutine, bounded-memory, and rate-limiter contracts while collapsing ~80K Ollama calls to ~800.

2. **Configurable batch sizes**: Two knobs — `--redact-batch-size` (Redactor chunk size, default 100 from `defaultChunkSize`) and `--ingest-batch-size` (records per POST, default from calibration; interim default 50, values per the data-model.md §3 defaults table — the single authoritative source, constants in `pkg/batch`). Both positive, both reject zero/negative with clear error (FR-003), both logged at run start (FR-005). No `settings.json` field for batch sizes — CLI flags only, so calibration can recommend values without a config round-trip.

3. **State advance at batch granularity, durably**: The batching emitter stages per-conversation checkpoint advancement in-memory across the batch (greatest `ts` + per-thread `latest_reply` for each record's conversation, derived from the same `laterSlackTS` / `latestReply` logic the collector already applies). On a successful batch ack (`accepted+duplicate+rejected == batchLen`, `rejected==0`), it promotes the batch's staged advancements into the run's `CollectorState` (the same `promoteConversation` the collector's `Run` loop uses per-conversation, but now per-batch) **and immediately persists via `StateStore.Save`** (0600 atomic temp+rename) — each acked batch is durable across process death, so an interrupted multi-hour run loses at most the un-acked in-flight batch. On a failed batch (transport error, classifier error, or rejected records), it discards the batch's staging and saves nothing — no checkpoint advances, next run re-collects the failed batch (FR-008/FR-009). An empty re-run leaves state byte-equal (zero batches → zero Saves).

4. **Throughput calibration harness**: `get-out calibrate` — a new cobra subcommand that takes `--endpoint` / `--model` (defaulting to `config.DefaultOllamaEndpoint`/`DefaultOllamaModel`; `--endpoint` is validated as an `http://`/`https://` URL with a non-empty host via `net/url` before any network contact — same early-return discipline as the `collector.ingestEndpoint` HTTPS guard), a set of batch sizes to test (e.g., 25/50/100/200), iterations per size, and synthetic or fixture message texts. For each size it calls `Guardian.Classify` through the existing `pkg/ollama` client, measures per-batch latency, and reports msgs/sec, p50/p95, error rate, and a recommended batch size + pacing (the size with best throughput at acceptable error/latency, with a conservative tie-break toward smaller sizes). The harness does not write to `raw/` or advance checkpoint state (FR-004) — it is a pure measurement tool with its own temp config.

5. **Verification**: `get-out verify` — a new cobra subcommand that reads `raw/` (or a configurable archive root) census (per-conversation message count + thread reply count + user snapshot count via `rawrecord.RecordPath` day-file walk) and a configurable `export-index.json` path, emits a per-conversation comparison (backfill count, old index count, delta, pass/flag with reason). Tolerates higher counts (new messages since 2026-08), flags shortfalls with reason (archived/deleted conversations), and degrades gracefully when the baseline is missing or corrupt (FR-006/FR-007).

6. **Progress logging**: Per-conversation + per-batch progress lines on stdout (FR-013): conversation ID, batch index/size, classification latency, ingest result (`accepted`/`duplicate`/`rejected`). No message text or raw JSON in logs (MR-FR-001). The existing `formatCollectSummary` per-conversation summary gains batch fields (batches, avg batch latency, redacted vs clean).

## Phase 1: Design & Contracts

**Status**: Complete
**Output**: [data-model.md](./data-model.md), [contracts/collect.md](./contracts/collect.md), [contracts/calibrate.md](./contracts/calibrate.md), [contracts/verify.md](./contracts/verify.md), [quickstart.md](./quickstart.md)

Key design decisions:

1. `pkg/batch/emitter.go` — `batchingEmitter` type: `type batchingEmitter struct { buf []*rawrecord.MessageRecord; staged map[string]batchStaging; redactor *redact.Redactor; pusher *push.Pusher; state *collector.CollectorState; store collector.StateStore; out io.Writer }` with `Emit` (buffer + flush when full or on conversation boundary) and `Flush` (redact + push + ack-gated promote + immediate `store.Save` per acked batch — 0600 atomic temp+rename, durable across process death). `batchStaging` per conversation holds `greatestSeen` + `threadLatest map[string]string`. Satisfies `collector.RecordEmitter`; inject via `collector.Options.Emitter` — no collector modification; `internal/cli` stays thin cobra wiring.

2. `internal/cli/collect.go` flag additions: `--redact-batch-size int` (default 100, maps to `redact.WithChunkSize`), `--ingest-batch-size int` (defaults per the data-model.md §3 defaults table — single source; interim 50, final from the calibration runbook; override via flag). Validation: both positive, zero/negative → exit 2 with clear error. Logged at run start alongside scope size.

3. `internal/cli/calibrate.go` — `calibrateCmd` cobra subcommand: flags `--endpoint`, `--model`, `--batch-sizes` (comma-separated ints, default `25,50,100,200`), `--iterations` (default 3), `--message-file` (optional fixture; otherwise synthetic lorem). For each batch size × iteration, build synthetic texts of that size, call `Guardian.Classify`, measure latency, collect `ThroughputSample{BatchSize, MsgsPerSec, P50, P95, ErrorRate}`. Recommend the size with highest throughput at error rate <5% and p95 <30s; log and persist recommendation to stdout + optional `--output` file. Test seam: inject `GuardianClassifier` fake.

4. `internal/cli/verify.go` — `verifyCmd` cobra subcommand: flags `--archive-root` (default from `server.dataDir` or `--config`), `--baseline` (export-index.json path), `--output` (text/json). Walk `raw/` day files via `filepath.WalkDir`, count per conversation (messages, replies via `thread_ts != nil`, users via `users/` path). Load baseline JSON (per-conversation `message_count`/`last_message_ts` + optional per-thread/daily-doc counts). Emit per-conversation diff: `backfillCount`, `oldCount`, `delta`, `status` (pass/flag), `reason` (e.g., archived, deleted, new messages). Missing/corrupt baseline → emit census only with flag `baseline unavailable`.

5. `quickstart.md` runbook: prerequisites (Chrome session via `setup-browser`, Ollama `granite-guardian:8b` via `ollama pull`, SSH keys, lap1 ingest running on `127.0.0.1:8765`), calibration steps (`get-out calibrate` → read recommendation → use defaults), exact `get-out collect --full` invocation, expected duration from calibration (msgs/sec × 80K + Slack rate-limit overhead — every duration figure states its assumed `--redact-batch-size`/`--ingest-batch-size` and cross-references the data-model.md §3 defaults table), resume procedure (`get-out collect --full` again — ack-gated resume, no manual state edit), verification (`get-out verify --baseline /path/to/export-index.json`).

## Phase 2: Tasks

**Status**: Complete — generated by `/speckit.tasks`; see [tasks.md](./tasks.md)

## Testing Strategy

### Coverage Floor

- **≥80%** line coverage for new code: `pkg/batch/emitter.go`, `internal/cli/calibrate.go`, `internal/cli/verify.go` (and any extracted `pkg/calibrate`/`pkg/verify` helpers)
- **≥75%** for updated `internal/cli/collect.go` orchestration (flags + batch wiring + exit-code paths)
- Measurement: `go test -race -count=1 -coverprofile=coverage.out ./...`
- Derive per-file coverage via `go tool cover -func=coverage.out` parsing (not package aggregate)
- No coverage regression in pre-existing `pkg/collector`, `pkg/redact`, `pkg/ollama`, `pkg/push`, `pkg/ingest`, `pkg/tunnel`
- **Coverage ratchet**: a drop below floors or regression in existing packages fails validation — compare against measured profile, not eyeballed

### Test Tiers

| Tier | Scope | Technique |
|------|-------|-----------|
| Unit | `pkg/batch/emitter.go` (buffer, flush on full/boundary, redact+push, ack-gated staging, per-batch durable Save, fail-closed on classifier/rejected) | `FakeSlackClient` + `FakeClassifier` returning canned `ClassifyResult` per position + `httptest` ingest + `MemoryStateStore`; assert staged state promoted + persisted per ack (on-disk state file reflects each acked batch), byte-equal on empty/failed batch, one Classify call per chunk |
| Unit | `calibrate.go` (throughput measurement, p50/p95, recommendation, no raw/state writes) | Fake Ollama `Guardian` with synthetic latency; assert throughput table and recommendation without touching `raw/` or checkpoint |
| Unit | `verify.go` (census walk, diff report, missing/corrupt baseline graceful) | Temp `raw/` tree with synthetic day files + synthetic `export-index.json`; assert per-conversation pass/flag and graceful degradation |
| Integration | `collect.go` updated orchestration (new flags, batch path selection, exit codes, progress logging) | Fake Slack + fake classifier + `httptest` ingest + temp state; assert batch flags validated (exit 2 on zero/negative), defaults logged, batch POSTs received as bare arrays, state byte-equal on failure, exit code per class |
| E2E | SC-001 (fake Slack + fake classifier → batched POST → local ingest → day files with redacted placeholder) | Temp archive root ingest server on `127.0.0.1:0`, fake Slack/classifier wiring, `--ingest-batch-size > 1` |
| E2E | SC-006/SC-003 (kill ingest mid-batch → state not advanced → re-run → no duplicates, empty re-run byte-equal) | Temp archive root, interrupt after N batches via closing server or context cancel, assert no duplicates and byte-equal on empty re-run |

### E2E Isolation Constraints

Every E2E/integration test runs fully isolated — no shared mutable state, no ambient ports, no writes outside temp tree:

- Each test creates its own `t.TempDir()` for config dir, archive root, state files — nothing under real `~/.get-out/`
- Ingest servers on `127.0.0.1:0` (ephemeral), never fixed port
- Each test writes its own `conversations.json`/`settings.json`/`collector-state.json` — state assertions on the test's file only
- No test depends on execution order or leftovers; `collectFull`/`collectConversation`/`collectRedactBatchSize`/`collectIngestBatchSize` package vars (if any) reset via `resetCollectFlags(t)` helper per existing CS-007 deviation
- No message text in error strings or logs (MR-FR-001) — assert logs carry counts/IDs only

