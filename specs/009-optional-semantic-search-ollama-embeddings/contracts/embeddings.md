# Contract: Embeddings Store

**Package**: `pkg/store/embeddings.go`
**Migration**: `pkg/store/migrations/0002_message_embeddings.sql`
**Consumers**: `pkg/build` (writer), `pkg/mcpserver` (reader)
**Date**: 2026-12-06

## Interface: EmbeddingsStore

Abstracts vector storage so a future index can
replace the brute-force scan with no tool
change (FR-004).

```go
// EmbeddingsStore persists per-message vectors
// as BLOBs. Put/Delete are called by build;
// Scan/Search are called by serve.
type EmbeddingsStore interface {
  // Put stores one normalized vector for the
  // message id. BLOB length MUST be dims*4.
  Put(ctx context.Context, id string,
    vec []float32, model string,
    dims int) error

  // PutBatch stores vectors for ids in one
  // transaction. ids and vecs length MUST
  // match; each vec length MUST be dims.
  PutBatch(ctx context.Context, ids []string,
    vecs [][]float32, model string,
    dims int) error

  // Delete removes the vector for id.
  // Missing id is not an error.
  Delete(ctx context.Context,
    id string) error

  // Get returns the vector for id or
  // sql.ErrNoRows when absent.
  Get(ctx context.Context,
    id string) ([]float32, string, int, error)

  // Scan returns allowed message ids with
  // their vectors and scores. allowlist is
  // the fail-closed set from store.View;
  // empty allowlist returns zero rows.
  // Caller provides query vector (already
  // normalized). Scoring is dot product.
  Scan(ctx context.Context,
    allowlist []string,
    queryVec []float32,
    limit, offset int) ([]ScoredMessage, error)

  // Count returns total embedded rows.
  Count(ctx context.Context) (int, error)
}

type ScoredMessage struct {
  MessageID string
  Score     float64 // cosine (dot of normalized)
  Model     string
  Dims      int
}
```

## Impl: BLOBEmbeddingsStore

```go
// BLOBEmbeddingsStore implements
// EmbeddingsStore via plain BLOB column +
// brute-force cosine (FR-004).
type BLOBEmbeddingsStore struct {
  db *sql.DB
  dims int // expected dims for guard
}
```

**Encoding**: `float32` slice -> `BLOB` as
little-endian `binary.LittleEndian.PutUint32`
per element (4 bytes). Decoding reverses.
`Put` normalizes vector before encode
(L2 norm, zero-norm skip -> no row).

**Scan algorithm**:
1. `SELECT message_id, embedding, model,
   dimensions FROM message_embeddings
   WHERE message_id IN (allowlist)`
   — the IN clause MUST be built with
   parameterized placeholders (one `?` per
   allowlist entry), never string
   concatenation of allowlist values
   (spec-review finding 7: SC-004
   defense-in-depth). The allowlist MUST
   be chunked into groups of at most 500
   placeholders per statement — well under
   modernc.org/sqlite's
   SQLITE_MAX_VARIABLE_NUMBER (999) —
   executed per chunk, and the chunk
   results merged before decoding/scoring,
   so no valid allowlist of any supported
   size fails at the driver layer
   (spec-review iteration-2 finding 3,
   MEDIUM); the `^[A-Z0-9]+$` regex and a
   bounded max allowlist length (matching
   the access-config loader's limits)
   remain the outer validation (or
   fail-closed empty -> return 0).
2. Decode each BLOB to `[]float32`.
3. Guard `len(vec) == len(queryVec)`;
   a systematic mismatch (query dims !=
   stored `dimensions`) surfaces as the
   structured dimension-mismatch error (see
   contracts/semantic-search.md Error
   Cases, spec-review finding 4), not
   silent skips; an isolated corrupt row is
   skipped + warned.
4. `score = dot(vec, queryVec)` (both
   normalized, so dot == cosine).
5. Sort descending by score.
6. Slice `offset`/`limit`, probe limit+1
   for `has_more`.

**Performance**: ~100K * 768 dot products <
1s on lap1 (Go `float64` accumulator).

## SQL Migration

File: `0002_message_embeddings.sql`

```sql
CREATE TABLE IF NOT EXISTS message_embeddings (
  message_id TEXT PRIMARY KEY,
  embedding BLOB NOT NULL,
  model TEXT NOT NULL,
  dimensions INTEGER NOT NULL
    CHECK (dimensions > 0 AND dimensions <= 4096),
  updated_at TEXT NOT NULL,
  FOREIGN KEY (message_id) REFERENCES messages(id)
    ON DELETE CASCADE
) STRICT;

CREATE INDEX IF NOT EXISTS
  idx_message_embeddings_model
  ON message_embeddings(model);
```

**Migrator**: `migrate(db)` via
`PRAGMA user_version` in `pkg/store/migrate.go`.
Stamped as version 2 — the next sequential
version after `0001_init.sql`, the only
existing migration at spec time (spec-review
finding 12: prior drafts assumed versions 2-3
had landed via #28/#29; they had not).
`OpenReadOnly` version-skew
rule (spec-review finding 11, HIGH
inter-spec-consistency): it MUST accept any
database with `user_version` **less than or equal
to** the binary's expected version — a
pre-embeddings database is valid, and tables from
missing migrations report absent via
`sqlite.ErrNoSuchTable`, surfacing as the FR-011
unavailable condition, never an open failure. It
MUST refuse `user_version` **greater than**
expected (newer-than-binary, forward
incompatibility) with a clear error. The prior
"refuses newer/older mismatch" behavior is changed
by this contract: refusing older databases would
break US3's optional-feature guarantee and regress
the five existing tools on pre-change databases.

**Serve read-only**: DB without this table (older
`user_version`) is valid — reachable under the
version-skew rule above. `Scan` and `Count` detect
`sqlite.ErrNoSuchTable` and return zero /
unavailable, not schema error (edge case in spec).

## Contracts

### Writer (pkg/build)

- Calls `PutBatch` after `PutMessages` txn
  commits; Ollama latency never holds message
  txn.
- On `Changed` day file: `Delete` vectors
  for removed message ids, `PutBatch` for
  new ids.
- On `Deleted` day file: no delete (additive
  archive).
- Vector pruning follows message presence
  regardless of the embeddings-enabled setting:
  message IDs no longer present in the rebuilt
  messages table have their vectors deleted
  even when embedding generation is disabled
  (spec-review finding 5).
- Dimension mismatch -> warn, mark
  `embeddingsIncomplete`, no store call.
- Empty sanitized text -> skip, no store call.

### Reader (pkg/mcpserver)

- Opens store via `OpenReadOnly` (no migrate).
- Constructs `BLOBEmbeddingsStore{db, dims}`.
- `Scan` receives allowlist from `View`.
- Never writes.

## Error Cases

| Condition | Result |
|-----------|--------|
| BLOB bytes %4 !=0 | `Scan` skips + warn, count excludes |
| dims mismatch | `Put` error, batch skipped |
| allowlist empty | zero results, no error |
| table absent | zero results, unavailable flag |
| no rows in allowlist | zero results, no error |
