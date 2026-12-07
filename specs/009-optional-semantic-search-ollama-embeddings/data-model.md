# Data Model: Optional Semantic Search
# via Ollama Embeddings

**Branch**: `009-optional-semantic-search-ollama-embeddings`
**Date**: 2026-12-06
**Spec**: [spec.md](./spec.md)
**Research**: [research.md](./research.md)

## Overview

This model describes the storage and config
entities for optional semantic search. Messages
stay the source of truth in `raw/` + `slack.db`;
embeddings are derived, rebuildable, and
optional.

## Entities

### 1. Embedding

Per-message dense vector stored as BLOB,
one row per eligible Slack message.

| Field | Type | Constraint | Notes |
|-------|------|------------|-------|
| `message_id` | TEXT PK | FK -> `messages(id)`, CASCADE | Slack ts-based id |
| `embedding` | BLOB | NOT NULL, 4*`dimensions` bytes | little-endian `float32` |
| `model` | TEXT | NOT NULL, non-empty | e.g. `granite-embedding:30m` |
| `dimensions` | INTEGER | NOT NULL, 1..4096 | matches BLOB size /4 |
| `updated_at` | TEXT (RFC3339) | NOT NULL | embedding write time |

**Derivation**: `embedding` is L2-normalized
`float32` vector of sanitized redacted text.
Normalized at write so cosine is dot product
at query time.

**Validation**:
- `embedding` byte length MUST equal
  `dimensions * 4`.
- `dimensions` MUST equal
  `EmbeddingsConfig.dimensions` at write time;
  mismatch is rejected and batch skipped.
- Empty after sanitization -> no row created.
- `put` is idempotent via `INSERT OR REPLACE`.

**Relationships**:
- 1:1 with `messages` (optional — message
  without embedding is valid).
- Owned by `pkg/build`; read-only for
  `pkg/mcpserver`.

**State**:
- Absent (no row or table) -> unavailable.
- Present + normalized -> searchable.
- Sidecar `embeddingsIncomplete=true` ->
  present rows remain searchable, missing rows
  are backfilled next build.

---

### 2. Embeddings Table (`message_embeddings`)

SQLite table migrated via `pkg/store`.

```sql
CREATE TABLE IF NOT EXISTS message_embeddings (
  message_id TEXT PRIMARY KEY,
  embedding BLOB NOT NULL,
  model TEXT NOT NULL,
  dimensions INTEGER NOT NULL,
  updated_at TEXT NOT NULL,
  FOREIGN KEY (message_id) REFERENCES messages(id)
    ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS
  idx_message_embeddings_model
  ON message_embeddings(model);
```

**Migration**: `0002_message_embeddings.sql`
applied through `PRAGMA user_version`
mechanism in `pkg/store/migrate.go`.
`serve` opens `slack.db` read-only via
`OpenReadOnly`; it never migrates — a DB
without this table is valid and returns
unavailable error for `semantic_search`.

**Permissions**: `slack.db` 0600, dirs 0700,
WAL checkpoint on close — same as existing
store (FR-008).

---

### 3. EmbeddingsConfig

Optional top-level `settings.json` section.

```go
type EmbeddingsConfig struct {
  Enabled    bool   `json:"enabled"`
  Model      string `json:"model,omitempty"`
  Endpoint   string `json:"endpoint,omitempty"`
  Dimensions int    `json:"dimensions,omitempty"`
  BatchSize  int    `json:"batchSize,omitempty"`
}
```

| Field | Default (when section present) | Validate |
|-------|-------------------------------|----------|
| `enabled` | `false` | bool |
| `model` | `granite-embedding:30m` | non-empty when `enabled` |
| `endpoint` | `http://localhost:11434` | URL http/https, loopback-only host (`localhost`, `127.0.0.0/8`, `::1` — mirrors `ServerConfig.IngestBind` rule; non-loopback rejected with an error naming the host), no userinfo, no whitespace |
| `dimensions` | `384` (granite-embedding:30m's actual output; corrected from 768 during T039 live validation) | 1..4096 |
| `batchSize` | `16` | 1..128 |

**Rules**:
- Absent section (`s.Embeddings == nil`) or
  `enabled:false` means feature inert: no
  embedding during build, no doctor check,
  `semantic_search` unavailable.
- `Settings.Validate` delegates to
  `EmbeddingsConfig.Validate()` only when
  present.
- Cross-field lock floor (spec-review
  iteration-3 finding 3, MEDIUM resilience):
  when `embeddings.enabled` is true,
  `Settings.Validate` MUST fail closed unless
  the sibling `build.lockTimeout` exceeds twice
  the heartbeat interval (>= 60 s when
  embeddings are enabled, per FR-003); the
  validation error names the required minimum.
  The check lives in `Settings.Validate` (it
  reads the `build` section), while
  `EmbeddingsConfig.Validate()` keeps the
  section-local rules above.
- `LoadSettings` applies defaults per present
  section, mirroring `CollectorConfig` /
  `ServerConfig` pattern.

**Example** (`settings.json.example`):

```json
"embeddings": {
  "enabled": true,
  "model": "granite-embedding:30m",
  "endpoint": "http://localhost:11434",
  "dimensions": 384,
  "batchSize": 16
}
```

---

### 4. BuildState Extension

`BuildState` in `pkg/build/state.go` gains
optional embeddings completeness fields.

```go
type BuildState struct {
  Version     int    `json:"version"`
  LastBuildAt time.Time `json:"last_build_at"`
  Mode        string `json:"mode"`
  Files       map[string]FileFingerprint `json:"files"`

  // New — optional, omitempty
  EmbeddingsModel      string     `json:"embeddings_model,omitempty"`
  EmbeddingsDimensions int        `json:"embeddings_dimensions,omitempty"`
  EmbeddingsNormalization string  `json:"embeddings_normalization,omitempty"`
  EmbeddingsIncomplete bool       `json:"embeddings_incomplete,omitempty"`
  EmbeddingsError      string     `json:"embeddings_error,omitempty"`
  EmbeddingsUpdatedAt  *time.Time `json:"embeddings_updated_at,omitempty"`
}
```

**Semantics**:
- `EmbeddingsIncomplete` true means at least
  one batch failed (Ollama down, dim mismatch).
  Next incremental build backfills missing
  vectors.
- `EmbeddingsModel` / `Dimensions` record
  what was attempted; mismatch with current
  config triggers full re-embed on next build.
- `EmbeddingsNormalization` records the
  `pkg/sanitize` version used to normalize
  embedding input (e.g. `sanitize-v1`); a
  sidecar marker differing from the compiled-in
  version triggers full re-embed on next build
  (spec-review iteration-2 finding 10).
- Old sidecars without these fields decode as
  `Incomplete=true` when embeddings now enabled.
- Lock-renewal failure during embedding marks
  `Incomplete=true` with the cause (FR-003
  fail-soft). The config-level guarantee that
  makes renewal viable — `build.lockTimeout`
  exceeding twice the heartbeat interval (>= 60 s
  when embeddings are enabled) — is enforced
  fail-closed by `Settings.Validate` at load time
  (spec-review iteration-3 finding 3).
- `WriteBuildState` stamps `Version=1` still;
  new fields are additive, no version bump.
- Atomic temp+rename durability unchanged.

**State transitions**:
- Build success with Ollama ok -> `incomplete:
  false`, `error:""`, `updated_at: now`.
- Build with Ollama failure -> `incomplete:
  true`, `error: cause`, vectors partial.
- Build with embeddings disabled -> fields
  absent, existing vectors untouched.
- Config model/dims change -> next build
  detects mismatch and re-embeds all.
- `pkg/sanitize` normalization version change
  -> next build detects marker mismatch and
  re-embeds all.

---

### 5. Semantic Search Query

Runtime MCP tool input, not persisted.

```go
type SemanticSearchInput struct {
  Query        string `json:"query"`                  // required, trimmed, 1..1024 bytes
  Limit        int    `json:"limit,omitempty"`        // default 50, max 200
  Offset       int    `json:"offset,omitempty"`        // default 0, max 10000
  Conversation string `json:"conversation,omitempty"` // optional filter [A-Z0-9]+
  From         string `json:"from,omitempty"`         // optional author [A-Z0-9]+
  Since        string `json:"since,omitempty"`        // optional ts lower bound
  Until        string `json:"until,omitempty"`        // optional ts upper bound
}
```

**Validation** (mirrors `search_messages`):
- `query` trimmed; empty -> validation error,
  no Ollama call.
- `limit` clamped 1..200, default 50; 0
  resolves to 50.
- `offset` clamped 0..10000; beyond cap
  returns zero rows.
- ID filters regex `^[A-Z0-9]+$`.
- TS bounds `^[0-9]+\.[0-9]+$`.

**Execution**:
1. Validate input.
2. Sanitize `query` via the shared `pkg/sanitize`
   package (FR-013 parity with build-side document
   text); empty after sanitize -> validation
   error naming `query`, no Ollama call
   (spec-review iteration-3 finding 2; sync per
   iteration-4 advisory).
3. Embed the sanitized `query` via
   `ollama.Embed`.
4. `EmbeddingsStore.Scan(allowlist)` ->
   filtered candidate vectors.
5. Cosine score (dot product of normalized
   vectors), sort descending.
6. Slice by `offset`/`limit`, probe +1 for
   `has_more`.
7. `Presenter` renders with sanitization +
   delimiters + 256 KiB cap.

**Response** (`SearchResponse` via
`Presenter.PresentSearch`):
- `results: []Message` each with sanitized
  text, delimiters, permalink, `score`.
- `has_more: bool`, `next_offset: int`.

---

### 6. Allowlist (Reused)

Per-agent conversation allowlist from
`server.mcpAccessConfig` or `--allowlist`
flag, resolved by `pkg/mcpserver` and
enforced by `store.View`.

`semantic_search` MUST enforce same
fail-closed allowlist as five existing tools:
empty allowlist -> zero results, no error.
Allowlist filtering happens before cosine
scoring (scan only allowed ids).

---

## Relationships Diagram

```text
raw/ JSONL day files
  │  Walk + fingerprint
  ▼
messages table (canonical)
  │  1:0..1
  ▼
message_embeddings (BLOB, normalized)
  ▲                          │
  │  build writes            │  serve reads
  │  (Embedder + Store)      │  (Embed query +
  │                          │   BLOB scan +
  │                          │   cosine + View)
EmbeddingsConfig ──► BuildState sidecar
(enabled/model)      (incomplete flag)
```

## Indexes and Performance

- PK on `message_id` serves point lookup
  and `DELETE` for changed files.
- Secondary index on `model` for
  model-drift detection (future).
- No vector index for this slice;
  brute-force scan is ~100K * 384
  float ops (100K * 384 * 4 bytes ≈
  150 MB) <1s. Future `HNSW` index can
  be added behind `EmbeddingsStore`.

## Validation Summary

| Rule | Enforcement |
|------|-------------|
| BLOB size = dims*4 | `Put` validates, rejects mismatch |
| dims 1..4096 | `EmbeddingsConfig.Validate` |
| endpoint URL shape | `EmbeddingsConfig.Validate` |
| lockTimeout floor when embeddings enabled | `Settings.Validate` cross-field (>= 60 s, fail-closed) |
| empty sanitized text skip | `pkg/build/embeddings.go` batch loop |
| allowlist fail-closed | `mcpserver` + `store.View` |
| sidecar atomic write | `WriteBuildState` temp+rename+fsync |
| read-only serve never migrates | `OpenReadOnly` version check |
