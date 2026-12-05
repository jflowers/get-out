# Contract: get-out calibrate CLI

**Feature**: `008-one-time-backfill-of-full-history-into-r`

## Command

```
get-out calibrate [--config <dir>] [--endpoint <url>] [--model <name>]
                  [--batch-sizes <csv>] [--iterations <n>]
                  [--message-file <path>] [--output <path>]
```

## Flags

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| --config | string | `~/.get-out` | Config dir (read Ollama defaults when --endpoint/--model omitted) |
| --endpoint | string | `config.DefaultOllamaEndpoint` | Ollama base URL. MUST parse as `http://` or `https://` with a non-empty host (validated via `net/url` before any network contact); invalid → exit 2 |
| --model | string | `config.DefaultOllamaModel` (`granite-guardian:8b`) | Ollama model name |
| --batch-sizes | string (CSV ints) | `25,50,100,200` | Batch sizes to test. Each int positive 1–500; empty/zero/negative/non-int → exit 2 |
| --iterations | int | 3 | Iterations per batch size. Positive 1–10; out of range → exit 2 |
| --message-file | string | "" | Path to fixture messages (one text per line or JSON array). When empty, synthetic lorem of varying lengths is used |
| --output | string | "" | Optional path to write recommendation JSON. Parent dirs not auto-created; unwritable → exit 3. Temp file created `O_EXCL\|O_NOFOLLOW` then renamed (no symlink following, no clobbering an existing temp) |

All flags validated before any Ollama contact (bounded values; `--endpoint` URL shape via `net/url` — scheme http/https, host non-empty; same early-return pattern as collect batch flags and the `collector.ingestEndpoint` HTTPS guard in `pkg/config`, SC-002 discipline). `FlagErrorFunc` maps flag parse errors to exit 2.

## Behavior

For each `batchSize` in `--batch-sizes` (in order given), for `i` in 1..`--iterations`:

1. Build `batchSize` texts: from `--message-file` (cycling if file shorter than largest batch) or synthetic lorem (lengths ~20–500 chars, deterministic seed for reproducibility).
2. Call `Guardian.Classify(ctx, texts)` through `pkg/ollama.Guardian` (real `pkg/ollama.Client`, honoring `ctx` and 30s `classifyTimeout` per Classify call). Wall-clock latency measured per call.
3. Record success (valid `ValidCategories` response) or failure (error, invalid category, timeout/OOM).

Aggregates per `batchSize`:

- `msgsPerSec = totalMsgs / totalDuration`
- `p50Ms`, `p95Ms` from sorted per-call latencies
- `errorRate = failures / iterations`

Recommendation: batch size with highest `msgsPerSec` where `errorRate < 5%` and `p95Ms < 30000`; tie-break smallest batch size (robust to context window). When no size meets the thresholds, recommend the smallest batch size with a warning `calibrate: no batch size met thresholds; recommending <n> — review p95/errorRate`.

Does NOT write to `raw/` or advance `collector-state.json` (FR-004) — pure measurement tool with no `collector-state.json` interaction.

## Output

### stdout (human-readable table + recommendation)

```
calibrate: Ollama <endpoint> model <model> — <len(batchSizes)> sizes × <iterations> iterations
calibrate: size  msgs/sec  p50(ms)  p95(ms)  error%  status
calibrate:   25    12.3     180     220     0.0%  ok
calibrate:   50    18.1     310     380     0.0%  ok
calibrate:  100    22.4     620     780     0.0%  ok  ← recommended
calibrate:  200    19.8    1400    31000    33.3%  p95/timeout
calibrate: recommended --ingest-batch-size 100 (--redact-batch-size 100) — 22.4 msgs/sec, p95 780ms
calibrate: expected backfill (80K msgs, at --redact-batch-size 100 / --ingest-batch-size 100 — see data-model.md §3 defaults table): ~59 min classification + Slack rate-limit overhead (~1200ms/page)
```

No message text or raw JSON in output (MR-FR-001). The endpoint is logged and serialized with URL userinfo (`user:pass@`) stripped — credentials never reach stdout or the `--output` JSON (Constitution VI, SC-001).

### --output JSON (optional, machine-readable)

When `--output <path>` given, written atomically: temp file created with `O_EXCL|O_NOFOLLOW` (0600) in the output's parent directory, then renamed over the target:

```json
{
  "endpoint": "http://localhost:11434",
  "model": "granite-guardian:8b",
  "generatedAt": "2026-12-05T10:00:00Z",
  "samples": [
    {"batchSize": 25, "msgsPerSec": 12.3, "p50Ms": 180, "p95Ms": 220, "errorRate": 0, "iterations": 3},
    {"batchSize": 50, "msgsPerSec": 18.1, "p50Ms": 310, "p95Ms": 380, "errorRate": 0, "iterations": 3}
  ],
  "recommendedBatchSize": 100,
  "pacing": "default (no inter-batch delay; Slack rate limiter governs)",
  "warning": ""
}
```

`--output` omitted → no file written.

### --json-logs

When global `--json-logs` set, each per-batch-size measurement emitted as a JSON line with `batchSize`, `msgsPerSec`, `p50Ms`, `p95Ms`, `errorRate`; recommendation line as `{"recommendedBatchSize": 100, "pacing": "..."}`.

## Exit Codes

| Code | Condition |
|------|-----------|
| 0 | all tested sizes completed (recommendation emitted even when some sizes failed) |
| 1 | unexpected (panic, nil config load) |
| 2 | bad args (batch size / iterations out of range, flag parse) |
| 3 | config / file (unreadable --message-file, unwritable --output) |
| 6 | classifier-down (all Classify calls failed — Ollama unreachable/model missing) |

Partial success (≥1 size succeeded, ≥1 failed) is still exit 0 with the failed sizes shown as `error%` + reason; the recommendation uses only passing sizes.

## Errors

- `--batch-sizes` contains non-int / ≤0 / >500 → `calibrate: --batch-sizes entry must be 1..500: got <v>` exit 2.
- `--endpoint` not an `http://`/`https://` URL with a non-empty host → `calibrate: --endpoint must be an http(s) URL with a host: got <v>` exit 2 (before any network contact).
- `--iterations` ≤0 or >10 → `calibrate: --iterations must be 1..10: got <n>` exit 2.
- `--message-file` unreadable / empty → `calibrate: --message-file unreadable: <path>: <err>` exit 3.
- Ollama unreachable for all sizes → exit 6, no recommendation JSON file created.
- All sizes failed due to context window / timeout → emit table with failures + warning, recommend smallest size, exit 0 (operator can retry with smaller sizes).
