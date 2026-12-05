# Quickstart: One-Time Backfill of Full History into raw JSONL

**Feature**: `008-one-time-backfill-of-full-history-into-r` | **Branch**: `008-one-time-backfill-of-full-history-into-r`

Runbook for the operator-executed 80K-message backfill on the M1. This change delivers the tooling; it does not execute the backfill itself (spec Out of Scope).

## Prerequisites

```bash
# Build
go build -o get-out ./cmd/get-out

# Chrome profile with Slack login (dedicated profile at ~/.get-out/chrome-data/)
./get-out setup-browser          # verifies Slack session via CDP
./get-out doctor --config ~/.get-out   # checks conversations.json, settings.json, Chrome session

# Scope — 39 conversations with export enabled
cat ~/.get-out/conversations.json | jq 'length'

# Settings — collector + server roles (see config/settings.json.example)
# ~/.get-out/settings.json must have:
#   collector.ingestEndpoint (HTTPS URL whose port drives the tunnel, e.g. https://lap1.example.com:8765/ingest)
#   collector.sshTarget (allow-listed [user@]host[:port], e.g. lap1)
#   server.dataDir (archive root on lap1, e.g. /data/get-out or ~/.get-out)
cat ~/.get-out/settings.json | jq '.collector, .server'

# SSH tunnel — fleet keys already provisioned on M1 (assumed present, not provisioned here)
ssh lap1 true                    # must succeed (probe-or-spawn uses existing keys)

# On lap1 — ingest receiver bound on 127.0.0.1:8765 (or port from ingestEndpoint)
# The M1's get-out collect opens the local forward; lap1 just runs the server
get-out ingest --archive-root /data/get-out   # on lap1, binds 127.0.0.1:8765

# Ollama — granite-guardian:8b model on M1
ollama pull granite-guardian:8b
ollama serve &                   # or launchd
curl http://localhost:11434/api/tags | jq '.models[].name' | grep granite-guardian

# No Google Docs import — backfill source is Slack API via CDP/browser session only (FR-010)
```

## Calibration — Measure Ollama Throughput on M1

```bash
# Default sizes 25,50,100,200 × 3 iterations with synthetic lorem (~seconds to minutes)
./get-out calibrate --config ~/.get-out

# Custom sizes/iterations, fixture messages, save recommendation
./get-out calibrate --config ~/.get-out \
  --batch-sizes 25,50,100,200 --iterations 3 \
  --message-file fixtures/lorem.txt \
  --output /tmp/calibration.json

# Read recommendation → use shipped defaults (logged at run start per FR-005)
cat /tmp/calibration.json | jq '{recommendedBatchSize, pacing, samples}'
# Output: throughput table + "calibrate: recommended --ingest-batch-size 100 (--redact-batch-size 100) — 22.4 msgs/sec, p95 780ms"

# Expected duration from calibration: msgsPerSec × 80K + Slack rate-limit overhead
# e.g. at --redact-batch-size 100 / --ingest-batch-size 100 (defaults per data-model.md §3 table):
#   22 msgs/sec × 80K = ~60 min classification + ~1200ms/page × ~400 pages ≈ 8 min Slack = ~70 min total
# Use the table's msgsPerSec and your page count (conversations.json scope × avg pages per conversation) to estimate
# Every duration estimate assumes the batch sizes it was computed at — restate them when quoting durations
```

The defaults shipped in `pkg/batch` (`--redact-batch-size 100`, `--ingest-batch-size 50` interim (uncalibrated) — single source: the defaults table in `data-model.md` §3; updated after calibration with the runbook's durable recommendation per FR-005) are the backfill's pacing; the backfill uses them when no explicit flags given and logs them at start: `collect: batch sizes — redact 100/call, ingest 50/POST` (interim values are labeled `interim (uncalibrated)` until the first M1 calibration).

## Backfill — Run get-out collect --full

```bash
# Full scope over all conversations.json entries — batched classification + POST via SSH tunnel
./get-out collect --full --config ~/.get-out

# With explicit batch sizes (override defaults from calibration)
./get-out collect --full --config ~/.get-out --redact-batch-size 100 --ingest-batch-size 100

# Targeted full re-stream of one conversation (composes with --full)
./get-out collect --full --conversation C04KFBJTDJR --config ~/.get-out

# Progress — per-conversation + per-batch (FR-013), no message text
# stdout:
#   collect: 39 conversation(s) in scope
#   collect: --full: re-streaming from oldest (ignoring stored checkpoint)
#   collect: batch sizes — redact 100/call, ingest 50/POST
#   collect: C01ABCD [general] — streaming from oldest
#   collect: C01ABCD batch 1/16 — 50 records, classify 620ms, ingest 50/0/0 (acked)
#   collect: C01ABCD [general] — 12 pages, 842 messages, 120 threads, 16 batches, avg classify 610ms, 12 redacted / 830 clean
#   collect: run complete — 79000 records, 1580 batches, state advanced

# Flags must be positive bounded 1..500; zero/negative → exit 2 with clear error
./get-out collect --full --redact-batch-size 0        # → collect: --redact-batch-size must be 1..500: got 0, exit 2
./get-out collect --full --ingest-batch-size -5       # → collect: --ingest-batch-size must be 1..500: got -5, exit 2
```

### Exit Codes (FR-011, for launchd / alerting)

| Code | Meaning | Action |
|------|---------|--------|
| 0 | success — all batches acked | verify (below) |
| 2 | bad args (batch size, unknown --conversation) | fix flags, re-run |
| 3 | config/scope (missing conversations.json, unconfigured ingestEndpoint) | fix config, re-run |
| 4 | auth (Slack session expired) | `get-out setup-browser` to refresh CDP session |
| 5 | transport (tunnel/ingest unreachable, rejected batch, 5xx) | check `ssh lap1 true`, `curl http://127.0.0.1:8765/healthz` over tunnel |
| 6 | classifier down (Ollama down, Classify error, invalid category) | `curl http://localhost:11434/api/tags`, restart Ollama |
| 7 | partial (≥1 conv succeeded, ≥1 failed non-auth) | inspect stderr per-conversation failures, re-run resumes failed batches |
| 1 | unexpected | inspect stderr, file an issue |

## Resume — Interrupted Backfill

```bash
# Interrupt stop is at batch boundary, checkpoint at last ack-gated value (FR-009)
# SIGINT/SIGTERM cancels at next batch boundary, not mid-batch
^C
# → collect: interrupted — checkpoint at last ack (C12, batch 8/16); re-run to resume

# Resume — no manual state edit, same command
./get-out collect --full --config ~/.get-out
# → re-collects only not-yet-acked batches from last_seen_ts per conversation
# → acked batches deduplicated by ingest content-hash dedup (no duplicates in raw/)

# Verify empty re-run after successful backfill
./get-out collect --full --config ~/.get-out
# → collect: 39 conversation(s) in scope
# → collect: C01ABCD — 0 pages, 0 messages (no new data) — for each conversation
# → collect: run complete — 0 records, 0 batches, no state change
# → collector-state.json byte-equal (FR-008)

# Failure cases preserved for resume
# Transport mid-run → exit 5, checkpoint not advanced for failed batch, next run re-collects it
# Classifier down mid-run → exit 6, batch not posted, next run retries it
./get-out collect --full --config ~/.get-out  # resumes from last ack after either failure
```

## Verification — Counts Against Old Export Index

```bash
# Census of raw/ always works (no baseline needed)
./get-out verify --config ~/.get-out
# → verify: census of /home/user/.get-out/raw — 39 conversations, 42000 messages (37000 thread replies, 120 redacted / 78880 clean) in 900 day files

# Diff against old export-index.json baseline (configurable path, not in repo)
./get-out verify --config ~/.get-out --baseline /path/to/export-index.json
# → verify: census of <archive-root>/raw — 39 conversations, ...
# → verify: baseline: /path/to/export-index.json — 39 conversations
# → verify: conversation          backfill  old  delta  status  reason
# → verify: C01ABCD [general]          842  801    +41  pass
# → verify: C02EFGH [random]           120  140    -20  flag    archived — Slack history no longer served

# Missing/corrupt baseline degrades to census-only (FR-007 graceful)
./get-out verify --config ~/.get-out --baseline /no/such/file.json
# → verify: baseline unreadable: /no/such/file.json: no such file — emitting census only

# Machine-readable report for downstream tooling
./get-out verify --config ~/.get-out --baseline /path/to/export-index.json --output json | jq '.entries[] | select(.status=="flag")'
./get-out verify --config ~/.get-out --output json > /tmp/verify.json

# Custom archive root (when --config and server.dataDir differ)
./get-out verify --archive-root /data/get-out --baseline /path/to/export-index.json

# Flags: census-only when --baseline omitted or unavailable; delta >= 0 is pass (new messages since 2026-08 expected)
```

## Incremental Cadence (unchanged, FR-015)

```bash
# 15-minute launchd — non---full run honors last_seen_ts, byte-equal when empty
./get-out collect --config ~/.get-out
# → collect: C01ABCD — 1 pages, 0 messages (no new data) when no new Slack messages
# → batched path MUST NOT regress incremental throughput or memory bounds (one history page + one thread page resident)
```

## Troubleshooting

| Symptom | Cause | Fix |
|---------|-------|-----|
| exit 4 auth | Slack session expired | `get-out setup-browser` |
| exit 5 transport | SSH tunnel / lap1 ingest down | `ssh lap1 true`; on lap1 `get-out ingest --archive-root /data/get-out` |
| exit 6 classifier | Ollama down / model missing | `curl localhost:11434/api/tags` then `ollama pull granite-guardian:8b` |
| p95 >30s / OOM at batch 200 | batch larger than Ollama context window | re-run calibrate with smaller sizes; use `--redact-batch-size 50` |
| verification flags shortfall | conversation archived/deleted in Slack since old export | expected — report explains reason per FR-007; no recovery in scope |
| `collector-state.json` byte-equal after failure | unacked batch not promoted (correct per FR-008) | re-run same `get-out collect --full` command |
