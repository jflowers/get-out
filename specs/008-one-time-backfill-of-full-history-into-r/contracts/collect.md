# Contract: get-out collect CLI (backfill-extended)

**Feature**: `008-one-time-backfill-of-full-history-into-r` | **Extends**: `007/collect.md`

## Command

```
get-out collect [--config <dir>] [--full] [--conversation <id>]
                [--redact-batch-size <n>] [--ingest-batch-size <n>]
```

Composition: `--full` and `--conversation` may be combined as before. New batch flags compose with all combinations.

## Flags

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| --config | string | `~/.get-out` | Config dir (conversations.json, settings.json, collector-state.json) |
| --full | bool | false | Ignore stored last_seen_ts, re-stream from oldest |
| --conversation | string | "" | Restrict to one conversation ID (must be in scope) |
| --redact-batch-size | int | 100 | Texts per Classify call (chunkSize). Positive bounded 1–500. Zero/negative/non-int → exit 2. Default per data-model.md §3 defaults table (single source) |
| --ingest-batch-size | int | 50* | Records per POST /ingest. Positive bounded 1–500. Zero/negative/non-int → exit 2. *Interim default until calibration — see data-model.md §3 defaults table (single source); runbook records final default |
| --json-logs | bool | false | Machine-readable JSON progress (existing global flag, now gains batch fields) |

Validation: batch flags checked before Slack/tunnel work (same early return as other bad-args, FR-012 pattern). Out-of-range (≤0 or >500) emits `collect: --redact-batch-size must be 1..500: got <n>` or `collect: --ingest-batch-size must be 1..500: got <n>` on stderr and exit 2. NaN from bad parse is flag parse → exit 2 via cobra (`FlagErrorFunc`).

## Batching Behavior

| IngestBatchSize | Redaction path | POST path | State advance |
|-----------------|----------------|-----------|---------------|
| 1 | `RedactBatch` per record with chunkSize (existing `pushingEmitter`) | one record per bare array POST | per-record ack |
| >1 | buffer `ingestBatchSize` records; `RedactBatch` with chunkSize chunks (≤ ceil(N/chunkSize) Classify calls) then `PostBatch` bare array | one bare array per batch | per-batch ack (staged map `batchStaging{ greatestSeen, threadLatest }` promoted only on ack) |

Guarantees:
- `ingestBatchSize > 1` uses `batchingEmitter` from the `pkg/batch` package (decorates `RecordEmitter`, no collector modification; `internal/cli/collect.go` stays thin cobra wiring and injects it via `collector.Options.Emitter`).
- Flush triggers: buffer full, conversation boundary (next Emit has different conversation ID), end-of-conversation / end-of-Run `Flush()`.
- No buffered records remain un-POSTed at end of a conversation (FR-008).
- Every record carries `redaction` provenance; `RedactBatch` error or any `Classify` error → no POST, exit 6, checkpoint not advanced (FR-002 fail-closed).
- Rejected records (`rejected > 0`) → whole batch transport failure exit 5, no state advance (FR-008).
- Empty re-run after successful backfill emits zero batches, zero POSTs, byte-equal `collector-state.json`.

## Tunnel

Unchanged from 007: `collector.sshTarget` allow-list `validateSSHTarget`, probe-or-spawn `ssh -N -L <local>:127.0.0.1:<remotePort>`, reuse existing, teardown only owned. Backfill MUST NOT open a new tunnel per batch and MUST NOT POST outside the tunnel (FR-012). Multiple batches share one `Ensure` session for the run duration.

## Exit Codes

Unchanged from 007 FR-015 / contracts/collect.md §Exit Codes. Stable for launchd/alerting. Batch errors map to existing classes:

| Condition | Code |
|-----------|------|
| unknown --conversation, bad batch size, flag parse | 2 |
| missing scope / unconfigured ingestEndpoint | 3 |
| auth anywhere (even mid-batch) | 4 |
| transport/tunnel/unreachable ingest / batch rejected | 5 |
| classifier down / Classify error / invalid category | 6 |
| partial (≥1 conv succeeded, ≥1 failed non-auth, e.g. one batch failed, others acked) | 7 |
| unexpected (incl. checkpoint Save failure after an acked batch) | 1 |
| success (all batches acked) | 0 |

Precedence on coincidence: auth (4) > transport (5) > classifier (6) > partial (7) > all-failed config/scope (3).

## Output

### stdout

- Scope line: `collect: N conversation(s) in scope` (from `LoadCollectionScope`).
- Flag announcement at start (when applicable): `collect: --full: re-streaming from oldest (ignoring stored checkpoint)` and `collect: filtered to conversation <id> (--conversation)`.
- Batch defaults announcement (new): `collect: batch sizes — redact <r>/call, ingest <i>/POST` logged at run start per FR-005 (durable defaults from the calibration runbook; interim constants are labeled `interim (uncalibrated)` until the first M1 calibration — values per data-model.md §3 defaults table).
- Per-conversation start (new): `collect: <conv> [name] — streaming from <oldest|oldest TS> (<reason>)`.
- Per-batch progress (new, FR-013): `collect: <conv> batch <i>/<total> — <n> records, classify <ms>ms, ingest <accepted>/<duplicate>/<rejected> (acked|failed: <class>)`. No message text or raw JSON in the line (MR-FR-001).
- Per-conversation summary line (extended): `collect: <conv> [name] — <pages> pages, <msgs> messages, <threads> threads, <batches> batches, avg classify <ms>ms, <redacted> redacted / <clean> clean — <accepted> accepted <duplicate> duplicate <rejected> rejected` (or `(no new data)` / `— failed: <error>` on per-conversation failure).
- Global summary: `collect: run complete — <records> records, <batches> batches, state advanced` (or `no state change` when empty).
- `--json-logs` gains per-batch fields: `batchIndex`, `batchSize`, `classificationMs`, `ingestResult{accepted,duplicate,rejected}`.

### stderr

- Per-conversation failures `collect: <conv> [name] — failed: <error>` and global failures (auth/transport/classifier).
- Batch-flag validation errors (see Flags table).

## State

`collector-state.json` at `StateDir` (0600, temp+rename). Advance only after batch ack (accepted or duplicate, zero rejected, accounting matches batch length) per FR-008/FR-009. Stage in-memory `map[convID]batchStaging` accumulated across `Emit` calls, promoted via `state.promoteConversation` per entry on ack and immediately persisted via `StateStore.Save` (0600 atomic temp+rename) — each acked batch is durable across process death, so an interrupted run loses at most the un-acked in-flight batch. Discarded on failure (no Save for a failed batch); a `Save` failure after an acked batch aborts the run (exit 1, `checkpoint save failed`) with the promotion discarded — the file keeps its pre-batch content and the batch is re-collected on the next run. Empty re-run → zero batches → zero `Save` → byte-equal.

## Errors

- Unknown `--conversation` → exit 2, no Slack/tunnel.
- Batch size out of range → exit 2, no Slack/tunnel.
- Missing scope / unconfigured `collector.ingestEndpoint` → exit 3, no Slack/tunnel.
- Auth failure anywhere (including mid-batch) → global abort, exit 4, in-flight staged state discarded.
- Transport failure (tunnel down, ingest 5xx/413/400, rejected) → exit 5, unacked batch staging not promoted.
- Ingest 413 persisting at `--ingest-batch-size 1` (single record over the 1 MiB request limit) → exit 5 naming the conversation and the record's DedupKey; no infinite retry, no silent skip (spec Edge Cases).
- Checkpoint `Save` failure after an acked batch (ENOSPC, permission, I/O) → exit 1 with `checkpoint save failed: <cause>`, promotion discarded, checkpoint not advanced; re-run re-collects and re-POSTs the batch (ingest content-hash dedup absorbs the duplicate).
- Classifier failure (Ollama down, Classify error, invalid category) → exit 6, batch not posted, staging discarded.
