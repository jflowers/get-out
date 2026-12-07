# Quickstart: Optional Semantic Search
# via Ollama Embeddings

**Branch**: `009-optional-semantic-search-ollama-embeddings`
**Spec**: [spec.md](./spec.md)
**Plan**: [plan.md](./plan.md)

## Prerequisites

- Go 1.25.0+ (`go version`)
- lap1 archive host with `raw/` + `slack.db`
  (from `get-out build` get-out-build-rebuild)
- Ollama on `localhost:11434` with
  `granite-embedding:30m` installed:
  `ollama list` shows the model.
- `get-out` binary built:
  `go build -o get-out ./cmd/get-out`

## 1. Enable Embeddings

Edit `~/.get-out/settings.json` (or
`--config` override):

```json
{
  "embeddings": {
    "enabled": true,
    "model": "granite-embedding:30m",
    "endpoint": "http://localhost:11434",
    "dimensions": 384,
    "batchSize": 16
  }
}
```

Absent `embeddings` or `enabled:false` leaves
feature inert — build and serve behave as
before.

Validate config:

```bash
./get-out doctor
# embeddings: Ollama reachable, model available
```

## 2. Build with Embeddings

Full rebuild (temp-DB + atomic swap):

```bash
./get-out build --config ~/.get-out
# WARN only if Ollama down: embeddings
# incomplete, exit 0, messages intact
```

Incremental (fingerprint sidecar):

```bash
./get-out build --incremental
# embeds only new/changed messages
# backfills incomplete from prior run
```

Debounced post-ingest (already wired):

```bash
./get-out ingest --build --build-debounce 30s
# same incremental path
```

Verify vectors:

```bash
sqlite3 ~/.get-out/data/slack.db \
  "SELECT count(*) FROM message_embeddings;"
# should equal: SELECT count(*) FROM messages;
# minus empty-after-sanitize messages
```

Also check sidecar:

```bash
cat ~/.get-out/data/slack.db.build.json | jq \
  '.embeddings_incomplete, .embeddings_model'
# null + "granite-embedding:30m" when ok
# (embeddings_incomplete is omitempty —
# absent on a complete build, not false)
```

## 3. Serve and Query

Start MCP server (stdio):

```bash
./get-out serve \
  --db ~/.get-out/data/slack.db \
  --allowlist C06SERVA,C06SERVB
```

Agent tool call (`semantic_search`):

```json
{
  "query": "memory pressure crash",
  "limit": 10
}
```

Response is ranked by cosine similarity,
sanitized, delimited, 256 KiB capped, with
`has_more` + `next_offset`.

Without embeddings, `semantic_search` returns
one of TWO distinct structured unavailability
errors — disabled config vs missing table
(each names its own fix):

```
semantic_search: embeddings are not enabled
on this server — set the embeddings section
in settings.json to enable semantic search
```

```
semantic_search: no embeddings available —
embeddings are optional and rebuildable; run
get-out build with embeddings enabled to
create them
```

Other five tools keep working.

## 4. Graceful Degradation

**Ollama down during build**:

```bash
# stop Ollama, then build
./get-out build
# exit 0, messages intact, sidecar
# embeddings_incomplete: true
# WARN "embeddings: batch failed; its
# messages are left unembedded for the
# next build to re-attempt" with
# error="... connection refused
# (after 3 retries)"

# start Ollama, incremental backfills
./get-out build --incremental
# zero messages re-embedded except missing
```

**Serve without embeddings**:

```bash
# use pre-change DB
./get-out serve --db old/slack.db
# list_conversations, search_messages work
# semantic_search returns unavailable error
```

## 5. Incremental Correctness Check

Do a full vs. incremental equivalence check:

```bash
# Full
./get-out build
cp ~/.get-out/data/slack.db /tmp/full.db

# Append one day file to raw/, then incremental
./get-out build --incremental

# Compare counts
sqlite3 /tmp/full.db "SELECT count(*) FROM message_embeddings;"
sqlite3 ~/.get-out/data/slack.db \
  "SELECT count(*) FROM message_embeddings;"
# incremental total should be N+M (spec SC-006)

# Semantic ranking should be identical for same
# raw/ history: rebuild from empty via full and
# compare semantic_search ordering (SC-007)
```

## 6. Doctor

```bash
./get-out doctor
# when embeddings enabled:
#   ✓ Embeddings: Ollama OK (http://localhost:11434)
#   ✓ Embeddings model: OK (granite-embedding:30m)
# when disabled:
#   (no embeddings line)
# when Ollama down:
#   ✗ Embeddings: Ollama not reachable at <endpoint>
```

## 7. Tests

```bash
go test -race -count=1 ./...
# includes:
# - pkg/ollama embed with httptest fake
# - pkg/store embeddings BLOB + cosine
# - pkg/build incremental embed + backfill
# - pkg/mcpserver semantic_search ranking +
#   allowlist + hardening
```

## Troubleshooting

| Symptom | Fix |
|---------|-----|
| `dimension mismatch` warn | `dimensions` in config must match model (384 for granite-embedding:30m) |
| `no embeddings available` | run `get-out build` with enabled embeddings |
| `Ollama unreachable` at query | check `ollama serve` is running on endpoint |
| `model not available` | `ollama pull granite-embedding:30m` |
| incremental embeds 0 when expect M | check `raw/` changed, fingerprint sidecar not stale |
