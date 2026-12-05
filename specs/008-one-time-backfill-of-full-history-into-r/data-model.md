# Data Model: One-Time Backfill of Full History into raw JSONL

**Feature**: `008-one-time-backfill-of-full-history-into-r` | **Date**: 2026-12-05

This model extends the 007 collector contracts (see `specs/007-*/data-model.md` §1–§8). Entities §1–§3 reuse those definitions unchanged; §4–§8 are new for the batched backfill.

## 1. CollectionScope (from #23 / 007 §1, consumed)

Ordered, deduplicated `[]conversation_id` from `conversations.json` where `export_enabled` is true. Read-only, validated before Slack/tunnel work. `--conversation` narrows to one ID after load; `--full` does not change scope, only checkpoint origin (`oldest` vs `last_seen_ts`).

## 2. ConversationState (checkpoint, from #23 / 007 §2, consumed)

Stored in `collector-state.json` under `conversations[conversation_id]`:

```json
{
  "last_seen_ts": "1234567890.000200",
  "threads": { "<thread_ts>": "1234567890.000500" },
  "last_seen_at": "2026-12-05T10:00:00Z"
}
```

Plus top-level `users` map. `last_seen_ts` is greatest `ts` emitted+acked; `threads[thread_ts]` is greatest `latest_reply` for that thread. Advance only after batch ack (FR-008). 0600, atomic temp+rename, ack-gated; byte-equal on empty re-run.

## 3. CollectorRun (this change's orchestration, 007 §3 extended)

One `get-out collect [--full] [--conversation]` invocation:

- Inputs: `Options{ConfigDir, Full bool, Conversation string, RedactBatchSize int, IngestBatchSize int, Client SlackClient, Redactor, Pusher, Tunnel, StateStore, TeamID}`
- Steps: LoadScope → ValidateFlags (FR-003 positive/bounded) → WireClient → EnsureTunnel → NewCollector → StreamPages → **BufferMessageBatch** → RedactBatch → PostBatch → AdvanceStatePerBatchAck → ProgressLog → Summary
- Output: `RunSummary{PerConversation map[id]Result, Users, Totals, CalibrationDefaults}` + exit code (FR-011)

Batch flags: `--redact-batch-size` (texts per Classify call) and `--ingest-batch-size` (records per POST). Both positive bounded (1–500 inclusive); zero/negative/non-int/>500 → exit 2. Interim and final default values are defined in the table below — the **single authoritative defaults table** for this feature (research.md §2, contracts/collect.md §Flags, and quickstart.md reference it rather than restating values):

| Knob | Interim default (uncalibrated) | Final default | Durable record (FR-005) |
|------|-------------------------------|---------------|-------------------------|
| `--redact-batch-size` | 100 (mirrors `redact` `defaultChunkSize`) | M1 calibration recommendation | `pkg/batch` constants + runbook |
| `--ingest-batch-size` | 50 | M1 calibration recommendation | `pkg/batch` constants + runbook |

Interim defaults are labeled `interim (uncalibrated)` in the run-start log until the first M1 calibration completes (FR-005); the operator runs `get-out calibrate` before the 80K backfill and the runbook records the calibrated values.

## 4. MessageBatch (new — batched push unit)

A contiguous group of `MessageRecord` values buffered by `batchingEmitter` between flushes, classified together in `Redactor` chunks and POSTed as one bare JSON array to `POST /ingest`.

```
MessageBatch{
  Records        []MessageRecord // len ∈ [1, ingestBatchSize], validated via rawrecord.Validate (in-memory struct check) before buffering; rawrecord.ValidateBytes stays the wire/JSONL boundary check owned by the ingest receiver
  ChunkSize      int             // redactor chunkSize (default 100) — texts per Guardian.Classify call
  Classification {Latency ms, Chunks int, Error error} // fail-closed: error → no POST, exit 6
  IngestResult   {Accepted, Duplicate, Rejected int, Errors []RecordError} // accepted+duplicate+rejected == len(Records)
}
```

Relationships: `Batch → Records (1..ingestBatchSize)`; `Run → Batches (0..N)`; `ConversationState` advanced per acked batch, not per record. Single-record compatibility: `ingestBatchSize==1` delegates to `pushingEmitter.Emit` (existing path).

Flush triggers: (a) buffer reaches `ingestBatchSize`, (b) conversation boundary (next Emit has different conversation ID), (c) end-of-conversation / end-of-Run `Flush()`.

State promotion on ack: `state.promoteConversation(id, staged.greatestSeen, collectedAt, staged.threadLatest)` per entry in `staged map[conversationID]batchStaging`, then immediate `StateStore.Save` (0600 atomic temp+rename) — each acked batch is durable across process death, so an interrupted run loses at most the un-acked in-flight batch; on failure staging discarded, next run re-collects from prior `last_seen_ts` (FR-009) — failure includes `Save` error after an ack (ENOSPC/permission/IO): the run aborts with exit 1 and a `checkpoint save failed` error, the promotion is discarded, and the re-run re-collects and re-POSTs the batch. Ingest dedup via `content_sha256` prevents duplicates on `--full` re-run. Zero batches → zero `Save` calls → byte-equal on empty re-run (FR-008).

## 5. ThroughputSample (new — calibration measurement point)

One measurement at a given batch size from the calibration harness:

```
ThroughputSample{
  BatchSize     int     // e.g. 25, 50, 100, 200
  MsgsPerSec    float64 // totalMsgs / totalDuration
  P50Ms         float64 // median per-batch latency (ms)
  P95Ms         float64 // 95th percentile (ms)
  ErrorRate     float64 // failures / iterations
  Samples       int     // iterations (default 3)
  Endpoint      string  // Ollama endpoint tested
  Model         string  // e.g. granite-guardian:8b
}
```

Collection: `CalibrationRun{BatchSizes []int, Iterations int, Samples []ThroughputSample, Recommended int, Pacing string}`. Recommendation: highest `MsgsPerSec` with `ErrorRate < 5%` and `P95Ms < 30000`; tie-break smallest batch size. Harness does NOT write to `raw/` or advance checkpoint (FR-004). `Endpoint` (and every output form) carries the endpoint with URL userinfo stripped; `--output` JSON is written atomically — temp file `O_EXCL|O_NOFOLLOW` (0600) then rename — per contracts/calibrate.md §Output.

## 6. VerificationReport (new — raw/ vs export-index census)

Per-conversation comparison between the `raw/` census and the old `export-index.json` baseline:

```
VerificationEntry{
  ConversationID   string
  BackfillCount    int    // messages + thread replies in raw/ day files
  BackfillThreads  int    // subset with thread_ts != nil
  BackfillUsers    int    // user snapshots in users/ if present
  OldIndexCount    int    // message_count from export-index.json (0 if absent)
  OldIndexTS       string // last_message_ts from baseline
  Delta            int    // BackfillCount - OldIndexCount
  Status           string // "pass" (delta >= 0) or "flag" (delta < 0)
  Reason           string // explains shortfall where Slack no longer serves (archived/deleted)
  RedactedCount    int    // records with redaction.redacted == true
  CleanCount       int    // remainder
}
VerificationReport{
  Entries       []VerificationEntry // union of census + baseline IDs (all 39 when both present)
  CensusTotals  Totals              // aggregate across conversations
  BaselineAvail bool               // false → report emits census only with "baseline unavailable"
  GeneratedAt   string             // RFC3339
}
```

Tolerance: `delta >= 0` is pass (new messages since 2026-08 expected to increase counts, FR-007). Shortfall is `flag` with reason, not whole-report failure. Missing/corrupt baseline degrades to census-only (FR-007 graceful).

Census walk safety: `--archive-root` is canonicalized (`filepath.Abs` + `filepath.EvalSymlinks`) before the walk and the canonical path is the walk root; `filepath.WalkDir` does not follow symlinked directories, and day-file entries that are symlinks are skipped via `os.Lstat` before open (warned, never read through) — a planted symlink cannot widen reads beyond the archive root. `--baseline` is an operator-named plain file read.

Baseline schema (external, not in repo): `export-index.json` on collector machine with per-conversation `message_count`, `last_message_ts`, plus optional per-thread / daily-doc counts. Verifier handles whatever subset is present.

## 7. BatchProgress (new — per-batch observability)

Log line emitted after each batch ack/failure at conversation+b-batch granularity (FR-013), without leaking message text or raw JSON (MR-FR-001):

```
BatchProgress{
  ConversationID       string
  BatchIndex           int
  BatchSize            int
  ClassificationMs     int64
  Accepted, Duplicate, Rejected int
  Status               string // "acked" | "failed: <class>"
}
```

Rendered as `collect: <conv> batch <i>/<total> — <n> records, classify <ms>ms, ingest <a>/<d>/<r> (acked)`. Summary line extended: `N pages, M messages, K threads, B batches, avg classify <ms>ms, R redacted / C clean`. JSON-log mode gains `batchIndex`, `batchSize`, `classificationMs`, `ingestResult` fields.

## 8. Options/Result Shapes (new + updated)

```go
// internal/cli — updated collect flags (new fields)
type collectOptions struct {
  ConfigDir        string
  Full             bool
  Conversation     string
  RedactBatchSize  int // --redact-batch-size (defaults per §3 table, 1..500, exit 2 if invalid)
  IngestBatchSize  int // --ingest-batch-size (defaults per §3 table, 1..500, exit 2 if invalid)
}

// pkg/batch/emitter.go — batching emitter (new package; internal/cli stays thin cobra wiring)
type batchStaging struct {
  greatestSeen string
  threadLatest map[string]string
}
type batchingEmitter struct {
  buf       []*rawrecord.MessageRecord
  staged    map[string]batchStaging
  redactor  *redact.Redactor
  pusher    *push.Pusher
  state     *collector.CollectorState
  store     collector.StateStore // per-batch durable Save after promote (0600 atomic temp+rename)
  out       io.Writer
  // + ingestBatchSize, redactBatchSize, per-conversation totals
}
func (b *batchingEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error
func (b *batchingEmitter) Flush(ctx context.Context) error // redact+push+ack-gated promote+durable Save; no-op when buf empty

// internal/cli/calibrate.go — calibration harness (new)
type calibrateOptions struct {
  Endpoint    string  // --endpoint (default config.DefaultOllamaEndpoint)
  Model       string  // --model (default config.DefaultOllamaModel)
  BatchSizes  []int   // --batch-sizes (default [25,50,100,200])
  Iterations  int     // --iterations (default 3)
  MessageFile string  // --message-file (optional fixture)
  Output      string  // --output (optional recommendation JSON path)
}
type calibrateResult struct {
  Samples     []ThroughputSample
  Recommended int
  Pacing      string
}

// internal/cli/verify.go — verification (new)
type verifyOptions struct {
  ArchiveRoot string // --archive-root (default server.dataDir or --config; canonicalized Abs+EvalSymlinks before walk)
  Baseline    string // --baseline (export-index.json path)
  Output      string // --output (text|json, default text)
}
type verifyResult = VerificationReport // §6
```

All constructors validate and return early errors; domain logic under `internal/cli` delegates to `pkg/` seams (`redact.Classifier`, `push.Pusher`, `ollama.Guardian`) testable via fakes without real Ollama/Slack/lap1.

## 9. Redaction Provenance (from #22, restated for testability)

Inherited from 007 §9 — the record-level `redaction` block (`classifier`, `classifiedAt`, `categories`, `redacted` bool) is present on every POSTed record (FR-002). `batchingEmitter` clones each buffered record before handing it to `Redactor.RedactBatch` (same clone-before-mutate discipline as 007's `pushingEmitter`), so classification never mutates the collector's validated record. Sensitive text replaced with `[REDACTED: <category>]`; `content_hash` remains verifiable. Tests assert per-batch `Classify` call count ≤ ceil(N/chunkSize) and that sensitive positions carry the placeholder + provenance triple.
