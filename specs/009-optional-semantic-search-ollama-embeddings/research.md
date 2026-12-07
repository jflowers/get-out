# Research: Optional Semantic Search via
# Ollama Embeddings in SQLite

**Branch**: `009-optional-semantic-search-ollama-embeddings`
**Date**: 2026-12-06
**Spec**: [spec.md](./spec.md)

## Overview

This document resolves all unknowns for plan
phase 0. The spec already decides four points
(granularity, storage, Ollama-down, serve
without embeddings). Research closes remaining
plan-level unknowns: Ollama embedding endpoint,
BLOB encoding, concurrency, config shape,
sidecar extension, and incremental semantics.

No spec markers remain — the spec states zero
open questions. One clarification (concurrency
choice) is delegated to this plan; it is
resolved here.

## 1. Ollama Embeddings Endpoint

**Decision**: Primary endpoint is
`POST /api/embed` with JSON `{model, input}`.
Response shape is `{embeddings: [][]float32}`.
Keep `POST /api/embeddings` with
`{model, prompt}` as fallback probe for older
Ollama builds.

**Rationale**: Ollama docs and CHANGELOG show
`/api/embed` superseded `/api/embeddings` in
0.1.48+. `/api/embed` supports single string or
string array in `input` and returns batched
`embeddings`. Using `input` array allows one
HTTP round-trip per batch. Existing
`pkg/ollama/client.go` already POSTs JSON to
`/api/generate` and `/api/tags` with same
`net/http` + `context` pattern, so same helpers
apply.

**Batched shape**: `POST /api/embed`
`{"model":"granite-embedding:30m",
"input":["hello","world"]}` returns
`{"model":"...","embeddings":[[...],[...]]}`.
Single-input call uses one-element array and
unwraps one vector. Batch size is operator
config (`batchSize`, default 16).

**Fallback**: If `/api/embed` returns 404, retry
once against `/api/embeddings` with `prompt`.
This handles lap hosts that have not updated
Ollama. The fallback logs at debug level.

**Redirect policy** (spec-review iteration-3
finding 1, HIGH security): embed requests never
follow HTTP redirects — `CheckRedirect` returns
`http.ErrUseLastResponse` and any 3xx is a typed
transport error naming the status and `Location`
host, not retried (batch skipped, sidecar
incomplete). The POST body is sanitized Slack
text; a compromised loopback service must not be
able to exfiltrate it via a `Location` header to
an external host, which would defeat the
loopback-only endpoint guard (FR-001).

**Alternatives considered**:
- Only `/api/embeddings` (legacy). Rejected —
  single-prompt only, no batch, deprecated.
- OpenAI-compat `/v1/embeddings`. Rejected —
  not enabled by default on Ollama loopback,
  adds auth surface.

**Verification**: `httptest.NewServer` fake that
returns deterministic vectors by hashing input;
unit test asserts `Embed("hello")` hits
`/api/embed` with correct JSON and decodes
`float64` -> `float32`. Integration test swaps
fake to 404 to exercise fallback.

## 2. Vector Storage and Query

**Decision**: Table `message_embeddings` with
columns `message_id TEXT PRIMARY KEY`,
`embedding BLOB NOT NULL`, `model TEXT NOT NULL`,
`dimensions INTEGER NOT NULL`,
`updated_at TEXT NOT NULL`,
`FOREIGN KEY(message_id) REFERENCES messages(id)
ON DELETE CASCADE`. BLOB holds little-endian
`float32` sequence (4 * dims bytes). Query is
brute-force cosine in Go behind
`EmbeddingsStore` interface.

**Rationale**: `modernc.org/sqlite` is pure Go
with no cgo. `sqlite-vec` is a C loadable
extension requiring cgo, breaks single static
binary (constitution II). At ~100K rows * 768
dims * 4 bytes ~= 300 MiB vectors, brute-force
scan with early allowlist filter is <1s on
lap1 (measured in `pkg/build` full rebuild
benchmarks: 1000-row batch PutMessages ~15ms).
BLOB is portable, needs no virtual table.

**Cosine path**: Vectors are L2-normalized once
at write (divide by norm, guard zero-norm as
skip). Query vector is normalized at serve time.
Cosine then reduces to dot product, one pass
over `float32` slices with `float64` accumulator.
Null/zero-norm vectors are skipped, never
returned.

**Interface abstraction**:
`EmbeddingsStore` declares
`Put(ctx, id, vec)`, `PutBatch(ctx, ids, vecs)`,
`Delete(ctx, id)`, `Get(ctx, id)`,
`Scan(ctx, allowlist)`, `Count(ctx)`.
`BLOBEmbeddingsStore` is the BLOB scan impl.
Future `HNSWEmbeddingsStore` can implement same
interface with no tool change (FR-004).

**Alternatives considered**:
- `sqlite-vec` virtual table. Rejected — cgo,
  non-portable under `modernc`.
- F32 BLOB with no normalization (raw cosine).
  Kept normalization at write for dot-product
  fast path; raw would double compute.
- Store `TEXT` JSON array. Rejected — 3x
  storage, parse overhead.

**Verification**: Round-trip test: `Put` then
`Get` asserts byte-equal BLOB; cosine test with
orthogonal vs. close vectors; allowlist filter
test (C1/C2 isolation).

## 3. Concurrency During Build

**Decision**: Embedding during `get-out build`
runs sequentially by default (one Ollama call
per message, or per batch of N messages). An
optional bounded concurrent mode
(`EmbeddingsConfig.concurrency`, default 1) may
be added later behind `errgroup` + semaphore
but is not required for this slice.

**Rationale**: Spec clarifications state
concurrency is a plan choice constrained by
`slack.db.lock` and Ollama client thread safety.
`pkg/ollama.Client` uses `http.Client` which is
safe for concurrent use; `pkg/store` has
`SetMaxOpenConns(1)`, so DB writes serialize
even if Ollama calls fan out. Sequential keeps
the change minimal and debuggable at ~100K rows
(one batch of 16 at ~50ms per batch is still
~5 min for 100K, acceptable for nightly or
debounced build). The debounced trigger (30s)
already batches many ingest events into one
build, so per-build parallelism is not on the
hot path.

**Alternatives considered**:
- Immediate `errgroup` with 4-way fan-out.
  Deferred — adds complexity, needs Ollama
  rate limit tuning, not needed for scale.
- Embed inside `PutMessages` transaction.
  Rejected — Ollama latency would hold
  SQLite write txn; instead embed after
  message rows commit, then batch `Put`
  embeddings in a second txn.

**Verification**: Full vs. incremental build
over same `raw/` tree produce identical
`Count` and `Search` rankings; concurrency=1
is the tested path for this slice.

## 4. Configuration Shape

**Decision**: Top-level optional `embeddings`
section in `settings.json`, separate from
existing `ollama` (Guardian), `collector`,
`server`, `build` sections.

Shape:

```json
"embeddings": {
  "enabled": true,
  "model": "granite-embedding:30m",
  "endpoint": "http://localhost:11434",
  "dimensions": 384,
  "batchSize": 16
}
```

Absent `embeddings` or `enabled:false` means
inert — no embedding, no doctor check, no
migration side-effect beyond no-op.

**Validation**: Same style as `CollectorConfig` /
`ServerConfig` / `BuildConfig` — `Validate()`
checks `endpoint` URL shape (http/https,
loopback-only host — `localhost`, `127.0.0.0/8`,
`::1`, mirroring the `ServerConfig.IngestBind` rule;
non-loopback rejected — no userinfo, no whitespace),
`model` non-empty when enabled,
`dimensions` 1..4096, `batchSize` 1..128.
Traversal guard where paths would appear
(none in this section). `LoadSettings` applies
defaults when section present with empty fields:
endpoint `http://localhost:11434`, model
`granite-embedding:30m`, dimensions 384,
batchSize 16.

**Alternatives considered**:
- Reuse existing `ollama` section for embeddings.
  Rejected — Guardian and embeddings have
  different models, dimensions, and batch needs;
  overloading `OllamaConfig` would conflate
  opt-in surfaces.
- Extend `BuildConfig` with embedding fields.
  Rejected — embeddings are a cross-cutting
  concern (build + serve + doctor), not just
  build tuning. Standalone section is clearer.
- Put config inside `server` section.
  Rejected — `build` needs endpoint/model too;
  top-level avoids duplication.

**Verification**: `Validate` table-driven tests
for bad endpoint, zero dims, oversized batch;
`LoadSettings` with absent section leaves
`Settings.Embeddings` nil.

## 5. Build-State Sidecar Extension

**Decision**: Extend `BuildState` in
`pkg/build/state.go` with optional embeddings
fields: `embeddingsModel string`,
`embeddingsDimensions int`,
`embeddingsIncomplete bool`,
`embeddingsError string`,
`embeddingsUpdatedAt *time.Time`.
JSON keys `embeddings_model`,
`embeddings_dimensions`,
`embeddings_incomplete`,
`embeddings_error`,
`embeddings_updated_at`.
Version stays 1 — new fields are optional with
`omitempty`/`zero-value` tolerance in
`ReadBuildState`, so old sidecars decode as
incomplete.

**Rationale**: Incremental path needs to know
when embeddings are stale to backfill. Existing
sidecar already holds per-file fingerprints,
`mode`, `last_build_at`. Adding embeddings
completeness there avoids a second sidecar file
and keeps atomic temp+rename durability. Old DBs
without embeddings decode as nil/incomplete,
which triggers backfill on next build with
Ollama reachable.

**Incremental rule**: On next incremental build,
if `embeddingsIncomplete` or if current
`EmbeddingsConfig` model/dims differ from
sidecar, re-embed all messages whose day files
are new/changed plus any messages missing
vectors (left-join `messages` vs.
`message_embeddings`).

**Alternatives considered**:
- Separate `slack.db.embeddings.json` sidecar.
  Rejected — doubles atomic-write ceremony,
  complicates watch/debounce trigger.
- Store completeness in SQLite `metadata`
  table. Possible but requires writable check
  from read-only doctor path; sidecar is
  simpler.

**Verification**: `WriteBuildState` with
embeddings fields round-trips; `ReadBuildState`
of old v1 file without embeddings fields
succeeds with zero values; incremental test
asserts backfill after prior partial build.

## 6. Incremental Semantics and Deletion

**Decision**: Incremental build reuses
per-file fingerprint sidecar to decide which
messages to embed or delete:
- `New` day file: embed all its eligible
  messages.
- `Changed` day file: delete vectors for
  messages no longer in file, embed new/changed
  messages (determined by re-reading `raw/`
  file's `MessageRecord`s).
- `Deleted` day file: removed day files do not
  delete messages per `fingerprint.go` comment
  (additive log, tombstones only). Embedding
  deletion follows same rule — vectors for
  messages whose day file was deleted stay
  until tombstone handled, unless explicit
  re-embed finds id absent.
- `Unchanged`: no Ollama calls, no vector
  writes.

Backfill: if sidecar says incomplete, also
scan `messages` left-join
`message_embeddings` for ids with null vector
and embed those regardless of file status.

**Rationale**: Mirrors `pkg/build` existing
incremental contract (`CompareFiles`,
`ChangeSet`). Avoids re-embedding unchanged
messages, keeps debounced builds cheap.

**Alternatives considered**:
- Re-embed every message on incremental.
  Rejected — too expensive for 30s debounce.
- Delete vectors when day file deleted.
  Rejected — additive archive never deletes
  messages on file removal.

## 7. Text Normalization and Empty Handling

**Decision**: Build embeds the sanitized
redacted text — the `pkg/sanitize`
normalization output (the same low-level
sanitization serve applies before its
presentation framing, per §10 and FR-013;
delimiters and the 8 KiB display cap are
presentation-only and not part of embedding
input). Empty after sanitization (whitespace,
fully redacted) skips embedding, stores no
vector, and `semantic_search` never returns it
as hit (edge case in spec).

**Rationale**: Query and document vectors must
be in same normalized space to rank
meaningfully. Reusing serve's sanitizer avoids
embedding control-char noise that serve would
strip at display time.

**Alternatives considered**:
- Embed raw Slack text. Rejected — bidi/
  zero-width divergence, sensitive content
  reintroduced.
- Embed after-redaction but pre-sanitize.
  Rejected — mismatch with rendered form.

## 8. Doctor Integration

**Decision**: `get-out doctor` adds embeddings
check only when `embeddings.enabled` is true.
Check runs `ollama.NewClient(endpoint,
model).Ping` then `ModelAvailable`; reports
fail when down or model missing, with hint to
run `get-out build --full` after fixing.
When disabled/absent, no check runs.

**Rationale**: Follows spec FR-015; mirrors
existing `OllamaConfig` conditional check for
Guardian but gated on new `embeddings`
section. Uses same code path as Guardian
check to avoid duplication.

## 9. Error Handling and Dimension Mismatch

**Decision**: Unexpected Ollama response
dimension (not matching `dimensions` config)
is treated as Ollama-unavailable for that
batch: log warning naming model and
expected/actual dims, store no vectors for
batch, mark sidecar incomplete, exit 0.
No truncation or padding.

**Rationale**: Spec edge case requires reject
+ warn + incomplete flag. Prevents corrupt
cosine scores from mixed-dim store.

**Alternatives considered**:
- Truncate/pad to expected dims. Rejected —
  corrupts ranking silently.
- Fail build non-zero. Rejected — optional
  feature must not gate archive.

## 10. Sanitization and Hardening Reuse

**Decision**: the pure sanitization
rules (#32: invalid UTF-8 → U+FFFD,
blocked ASCII controls, bidi/zero-width
handling, CR/CRLF → LF) are extracted
into a new shared low-level package
`pkg/sanitize` — spec-review iteration-2
finding 5 (CRITICAL): `pkg/build` must
not import `pkg/mcpserver` (data layer
importing presentation layer creates an
upward dependency and a potential
build→mcpserver→store cycle).
`pkg/mcpserver/sanitize.go` becomes a
thin wrapper over `pkg/sanitize`,
keeping its presentation concerns
(`<<< untrusted Slack content >>>`
delimiters, inner-delimiter breaking
with U+FFFD, 8 KiB cap on rune
boundaries with `[truncated]`) —
byte-equal behavior. `pkg/build` embeds
`pkg/sanitize` output (FR-013), making
it the single normalization authority
for both query and document vectors:
future presentation changes can never
silently change embedding input and
invalidate stored vectors.

**Rationale**: Spec FR-009/FR-010 require same
hardening as existing content tools (#32).
Extracting the shared core guarantees byte-equal
behavior, avoids drift, and fixes the layering
violation.

## Open Questions

None remain. All spec decisions are closed and
plan unknowns are resolved above. Future
considerations (ANN index, chunk embeddings,
multi-model) are out of scope per spec.
