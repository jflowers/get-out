# Implementation Plan: Optional Semantic Search
# via Ollama Embeddings in SQLite

**Branch**: `009-optional-semantic-search-ollama-embeddings`
| **Date**: 2026-12-06
| **Spec**: [spec.md](./spec.md)
**Input**: Feature spec from
`/specs/009-optional-semantic-search-ollama-embeddings/spec.md`

## Summary

Add optional semantic search to the lap1 archive.
During `get-out build` on lap1, each message's
sanitized redacted text is embedded through Ollama
(`granite-embedding:30m`) and stored as a BLOB in
`slack.db` alongside the message. During
`get-out serve`, a new `semantic_search` MCP tool
embeds the query, brute-force cosine-scores it
against stored vectors within the caller's
allowlist, and returns ranked results with the same
hardening, pagination, and 256 KiB cap as the five
existing tools. Embeddings are rebuildable and
optional: `build` and `serve` never hard-fail
without them.

## Technical Context

**Language/Version**: Go 1.25.0 (go.mod `go 1.25.0`,
single static binary per constitution II)

**Primary Dependencies**: `modernc.org/sqlite` v1.59.0
(pure Go, no cgo), `pkg/store` (migrations via
`PRAGMA user_version`, allowlist `View`),
`pkg/build` (full temp-DB swap + fingerprint sidecar
`slack.db.build.json` + `slack.db.lock` +
debounced `ingest --build`), `pkg/mcpserver`
(stdio server, 5 tools, `Presenter`, `sanitize.go`
from #32), `pkg/ollama` (`NewClient`, `Ping`,
`ModelAvailable` — new `Embed` endpoint),
`pkg/config` (`Settings.Validate`, traversal +
allow-list validators), `github.com/modelcontextprotocol/go-sdk`
v1.9.0, `cobra` v1.10.2, `charmbracelet/log`

**Storage**: `slack.db` SQLite via `modernc.org/sqlite`
(WAL, 0600/0700, checkpoint on close) + new
`message_embeddings` table (`BLOB` vector, `model`,
`dimensions`, `updated_at`). Build-state sidecar
(`.build.json`) extended with embeddings
completeness. `raw/` JSONL tree unchanged as build
source.

**Testing**: `go test -race -count=1 ./...`
plus `gaze` quality gate; fake Ollama server
(`httptest`), temp `raw/` + temp DB per test,
deterministic embedding vectors for ranking tests,
allowlist isolation tests, graceful-degradation
tests

**Target Platform**: Linux lap1 archive host
(`build` + `serve` + Ollama loopback); collector
(M1) unchanged; `get-out doctor` extended

**Project Type**: Single Go binary CLI
(`cmd/get-out/main.go`) with stdio MCP server

**Performance Goals**: ~100K messages x ~768 dims
brute-force scan <1s in pure Go; no ANN index;
incremental build embeds only new/changed messages
(stat fast-path, hash gate); debounced trigger
(30s default) reuses incremental path

**Constraints**: Go-only, no cgo, no `sqlite-vec`
(constitution II); plain `BLOB` + Go cosine;
vector interface abstracted for future index;
sanitized redacted text embedded (same as serve
renders); response 256 KiB cap + 8 KiB per-message
cap preserved; owner-only DB perms; build lock
serialization; `serve` read-only (no migration on
read path)

**Scale/Scope**: Personal archive ~100K messages;
one new table, one new MCP tool (6th), one optional
`embeddings` config section, one new `pkg/ollama`
method; `pkg/embeddings` or `pkg/store` embedding
store interface as seam

## Constitution Check

*GATE: Must pass before Phase 0 research.
Re-check after Phase 1 design.*

| Principle | Status | Notes |
|-----------|--------|-------|
| I. Session-Driven Extraction | Pass | Archive-host feature only. No new extraction. Credentials still via `pkg/chrome` CDP `localConfig_v2` + `pkg/slackapi`. No manual token added. |
| II. Go-First Architecture | Pass | All new code in Go. No cgo. Pure-Go `modernc.org/sqlite` only. No `sqlite-vec`. Single static binary. Deps minimal (`net/http` for Ollama embed). |
| III. Stealth & Reliability | Pass | Reuses existing CDP headers + `ratelimit.go`. Embedding is lap1-only, no new Slack surface. |
| IV. Two-Tier Extraction Strategy | Pass | Tier 1 API Mimicry unchanged. No DOM scraping. |
| V. Concurrency & Resilience | Pass | Build lock `slack.db.lock` covers embedding writes — held across the entire build+embedding sequence, heartbeat-renewed per completed embedding batch, with `build.lockTimeout` exceeding worst-case embedding time when embeddings are enabled. Fingerprint sidecar drives incremental. No new concurrency beyond optional sequential or bounded embedding batch. |
| VI. Security First | Pass | No hardcoded tokens. `slack.db` 0600, dirs 0700, temp+rename sidecar. Embedding uses loopback Ollama, no auth/TLS needed. No credential-bearing config. |
| VII. Output Format | Pass | v2 local archive (JSONL/SQLite/MCP) upheld. Embeddings are `BLOB` beside messages, not a new export format. |
| VIII. Google Drive Integration | Pass | Retired per #19. Not touched. |
| IX. Documentation Maintenance | Pass | README/AGENTS + `settings.json.example` updates tracked as tasks. No website issue needed — standalone CLI per spec. |

**Initial gate: PASS. No violations. Proceed to
Phase 0.**

**Re-check after Phase 1 design: PASS.** Detailed
design in `research.md`, `data-model.md`,
`contracts/` preserves all principles: BLOB +
interface abstraction (II), lock serialization (V),
0600/0700 + read-only serve (VI), rebuildable
optional surface (V).

## Project Structure

### Documentation (this feature)

```text
specs/009-optional-semantic-search-ollama-embeddings/
├── plan.md              # This file
├── research.md          # Phase 0 — Ollama API, BLOB scan,
│                        # concurrency, config shape, sidecar extension
├── data-model.md        # Phase 1 — Embedding, EmbeddingsTable,
│                        # BuildState extension, SemanticQuery
├── quickstart.md        # Phase 1 — prerequisites, flags, verify
├── contracts/           # Phase 1 — interface contracts
│   ├── embeddings.md    # store interface + migration
│   ├── ollama-embed.md  # pkg/ollama Embed endpoint
│   └── semantic-search.md # MCP tool schema + behavior
└── tasks.md             # Phase 2 (speckit.tasks — not by plan)
```

### Source Code (repository root)

```text
get-out/
├── cmd/get-out/main.go          # entry (no change)
├── internal/cli/
│   ├── build.go                 # UPDATED: wire embedding into
│   │                            # full + incremental paths,
│   │                            # --build flags, progress
│   ├── serve.go                 # UPDATED: pass embedding store
│   │                            # to mcpserver (6th tool)
│   ├── doctor.go                # UPDATED: embeddings check
│   ├── ingest.go                # reuses build trigger (no change
│   │                            # beyond debounce passthrough)
│   └── root.go                  # global flags (no change)
├── pkg/
│   ├── build/
│   │   ├── full.go              # UPDATED: embed after PutMessages
│   │   ├── incremental.go       # UPDATED: embed only new/changed,
│   │   │                        # delete vectors for removed,
│   │   │                        # backfill incomplete
│   │   ├── state.go             # UPDATED: embeddings completeness
│   │   │                        # fields in BuildState
│   │   ├── fingerprint.go       # reused (no change)
│   │   ├── walk.go              # reused
│   │   ├── embeddings.go        # NEW: embedding orchestrator
│   │   │                        # (batch, sanitize, Ollama call,
│   │   │                        # dimension check, write)
│   │   └── lock.go / trigger.go # reused (lock covers embeddings)
│   ├── store/
│   │   ├── migrate.go           # UPDATED: new migration adds
│   │   │                        # message_embeddings
│   │   ├── migrations/
│   │   │   └── 0002_message_embeddings.sql # NEW
│   │   ├── embeddings.go        # NEW: EmbeddingsStore interface
│   │   │                        # + BLOB scan + cosine
│   │   └── store.go / view.go   # reused (View allowlist)
│   ├── ollama/
│   │   ├── client.go            # UPDATED: Embed / Embeddings
│   │   │                        # method (api/embed)
│   │   └── guardian.go          # unchanged
│   ├── mcpserver/
│   │   ├── tools_semantic.go    # NEW: semantic_search handler
│   │   ├── sanitize.go          # UPDATED: thin wrapper over
│   │   │                        # pkg/sanitize (delimit/truncate
│   │   │                        # presentation stays here)
│   │   ├── present.go           # reused (8 KiB + permalinks)
│   │   ├── server.go            # UPDATED: 6th tool registration
│   │   └── transport.go         # unchanged (stdio)
│   ├── sanitize/                # NEW: shared low-level sanitization
│   │   └── sanitize.go          # extracted from mcpserver (spec-
│   │                            # review iteration-2 finding 5);
│   │                            # pure functions — UTF-8→U+FFFD,
│   │                            # ASCII control block, bidi/
│   │                            # zero-width, CR/CRLF→LF — no
│   │                            # build/mcpserver deps; single
│   │                            # normalization authority for
│   │                            # embedding AND display input
│   ├── config/
│   │   ├── types.go             # UPDATED: EmbeddingsConfig as
│   │   │                        # top-level optional
│   │   │                        # Settings.Embeddings section
│   │   │                        # (mirrors CollectorConfig/
│   │   │                        # ServerConfig per data-model
│   │   │                        # §3 / research.md §4 —
│   │   │                        # spec-review iteration-2
│   │   │                        # finding 6) + Settings.Validate
│   │   │                        # cross-field lock floor:
│   │   │                        # build.lockTimeout >= 2x
│   │   │                        # heartbeat (>= 60 s) when
│   │   │                        # embeddings enabled
│   │   │                        # (spec-review iteration-3
│   │   │                        # finding 3)
│   │   └── load.go              # UPDATED: defaults + validation
│   └── rawrecord/                # unchanged (MessageRecord source)
├── config/
│   └── settings.json.example    # UPDATED: embeddings example
└── .specify/memory/constitution.md
```

**Structure Decision**: Single-project CLI layout
per constitution. New `pkg/build/embeddings.go`
isolates Ollama batching + dimension guard behind
injected `Embedder` interface. New
`pkg/store/embeddings.go` isolates BLOB store
behind `EmbeddingsStore` interface so future index
replaces scan. New `pkg/mcpserver/tools_semantic.go`
follows per-file tool registration. Existing
packages reused via interfaces; `internal/cli`
stays thin.

## Complexity Tracking

> No constitution violations to justify. All new
> code follows existing patterns (Options/Result +
> Run, interface injection, atomic sidecar writes,
> allow-list fail-closed, 0600/0700 perms).

## Phase 0: Research

**Status**: Complete
**Output**: [research.md](./research.md)

Key decisions:

1. Ollama API: `POST /api/embed` with `model` +
   `input` returns `embeddings: [][]float64`;
   older `POST /api/embeddings` with `prompt`
   kept as fallback probe. `httptest` fake
   returns deterministic vectors.

2. Storage: `message_embeddings` table
   `(message_id TEXT PK FK, embedding BLOB,
   model TEXT, dimensions INT, updated_at)`
   with little-endian `float32` BLOB; Go
   `math` cosine over normalized vectors;
   `EmbeddingsStore` interface abstracts scan.

3. Concurrency: sequential embedding by default
   (spec leaves choice to plan); optional bounded
   concurrency via `errgroup` + semaphore is
   future enhancement, not this slice. Lock
   `slack.db.lock` serializes builds.

4. Config: optional `embeddings` section
   (`enabled`, `model`, `endpoint`,
   `dimensions`, `batchSize`) with HTTPS/loopback
   and traversal validation; absent/disabled is
   inert — no doctor check, no embedding.

5. Sidecar: `BuildState` gains
   `embeddingsModel`, `embeddingsDimensions`,
   `embeddingsIncomplete`, `embeddingsError` so
   incremental backfill and doctor observe
   staleness.

## Phase 1: Design & Contracts

**Status**: Complete
**Output**: [data-model.md](./data-model.md),
[contracts/embeddings.md](./contracts/embeddings.md),
[contracts/ollama-embed.md](./contracts/ollama-embed.md),
[contracts/semantic-search.md](./contracts/semantic-search.md),
[quickstart.md](./quickstart.md)

Key design decisions:

1. `pkg/store/embeddings.go`: `EmbeddingsStore`
   interface (`Put`, `Delete`, `Get`, `Scan`,
   `Count`) + `BLOBEmbeddingsStore` impl;
   cosine helper normalizes once at write and
   again at query; brute-force scan filtered by
   allowlist before scoring.

2. `pkg/ollama/client.go`: `Embed(ctx, text)
   ([]float32, error)` + `EmbedBatch(ctx,
   []string) ([][]float32, error)` over
   `/api/embed`; dimension mismatch surfaces as
   typed error; testable via `WithHTTPClient`.

3. `pkg/build/embeddings.go`: `Embedder`
   interface injected; `EmbedMessages(ctx, store,
   msgs, sanitizer)` batches, skips empty, checks
   dimensions, logs warn on Ollama failure, never
   fails build.

4. `pkg/mcpserver/tools_semantic.go`:
   `semantic_search` input `{query, limit, offset,
   conversation, since, until}`; query embedded
   live, allowlist fail-closed, results via
   `Presenter` with delimiters + 256 KiB cap.

5. Config + doctor: `EmbeddingsConfig` defaults
   (`granite-embedding:30m`,
   `http://localhost:11434`, 384 dims);
   doctor checks `ollama.Ping` + `ModelAvailable`
   only when enabled.

## Phase 2: Tasks

**Status**: Pending — `tasks.md` created by
`/speckit.tasks` (not this command).

## Testing Strategy

### Coverage Floor

- New code `pkg/store/embeddings.go`,
  `pkg/build/embeddings.go`,
  `pkg/mcpserver/tools_semantic.go`,
  `pkg/ollama` embed method cover line
  coverage via `go test -race -count=1`
  `-coverprofile=coverage.out`
- Per-file floors enforced at code review;
  no regression in existing `pkg/store`,
  `pkg/build`, `pkg/mcpserver`
- Measurement: `go test -race -count=1`
  `-coverprofile=coverage.out ./...`

### Test Tiers

| Tier | Scope | Technique |
|------|-------|-----------|
| Unit | BLOB encode/decode, cosine, allowlist filter | table-driven, no I/O |
| Unit | `pkg/ollama` Embed | `httptest` fake, dim mismatch |
| Integration | full + incremental build + embedding counts | temp raw/ + temp DB + fake Ollama |
| Integration | `semantic_search` ranking + allowlist | seeded DB + orthogonal vectors |
| E2E | Ollama down -> warn + incomplete flag | dead endpoint build |
| E2E | serve without embeddings -> unavailable error | pre-change DB serve |
