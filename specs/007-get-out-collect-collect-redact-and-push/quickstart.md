# Quickstart: get-out collect — Collect, Redact, and Push

**Feature**: `007-get-out-collect-collect-redact-and-push` | **Branch**: `007-get-out-collect-collect-redact-and-push`

## Prerequisites

- `get-out` built: `go build -o get-out ./cmd/get-out`
- Chrome profile with Slack login (`get-out setup-browser`)
- `~/.get-out/conversations.json` with in-scope IDs
- `~/.get-out/settings.json` with `collector.ingestEndpoint` (HTTPS URL) and `collector.sshTarget` (default lap1)
- Fleet SSH keys for lap1 (`ssh lap1 true` succeeds)
- On lap1: `get-out ingest` listening on 127.0.0.1:8765 (or port in ingestEndpoint)
- For redaction tests: nothing extra — tests inject in-process fake classifiers (no Ollama contact, no build tags; fixture contract: data-model §9). Ollama with `granite-guardian:8b` is only needed for production redaction

## First Run (incremental)

```bash
./get-out collect --config ~/.get-out
# → streams history+threads, redacts, POSTs via tunnel, advances state, prints per-conversation summary, exit 0
```

## Verify State and Archive

```bash
./get-out status --config ~/.get-out
# → shows per-conversation last_seen_ts and thread map
# On lap1:
ls -l ~/.get-out/raw/<team>/<conv>/2026/12/05.jsonl
cat ~/.get-out/raw/<team>/<conv>/2026/12/05.jsonl | jq .redaction
```

## Targeted and Full Runs

```bash
./get-out collect --conversation C12345 --config ~/.get-out
./get-out collect --full --config ~/.get-out
./get-out collect --full --conversation C12345 --config ~/.get-out
```

## Exit Codes (for launchd / alerting)

| Code | Meaning |
|------|---------|
| 0 | success |
| 2 | bad args / unknown --conversation |
| 3 | config or scope missing / unconfigured ingestEndpoint / corrupt state |
| 4 | Slack auth/session expired — needs human login |
| 5 | lap1 unreachable / tunnel failure / ingest 5xx or rejected |
| 6 | Ollama/classifier down |
| 7 | partial success (≥1 conv succeeded, ≥1 failed) |
| 1 | unexpected |

## Troubleshooting

- **auth failure (4)**: re-run `get-out setup-browser` to refresh Chrome session
- **transport (5)**: check `ssh lap1 true`, then `curl http://127.0.0.1:8765/healthz` over tunnel
- **classifier (6)**: check `curl http://localhost:11434/api/tags` lists `granite-guardian:8b`
- **unknown conversation (2)**: ID must be listed in `conversations.json`

## E2E Smoke (fake Slack + fake classifier + local ingest)

```bash
go test -race -count=1 -run 'TestCollect_E2E' ./internal/cli
```

These tests (`TestCollect_E2E_FakeSlackToLocalIngest_NoDuplicates` and
`TestCollect_E2E_InterruptedPushResumesWithoutLoss` in
`internal/cli/collect_e2e_test.go`) start a real `pkg/ingest.Server` on
a temp archive root, seed a
FakeSlackClient, run the full collect → push
loop, kill the server mid-batch to simulate interrupt, re-run, and assert
no duplicates / no state advance on failure / resume without loss.
