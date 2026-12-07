-- pkg/store/migrations/0002_message_embeddings.sql — store schema version 2.
--
-- Optional semantic-search vector storage (speckit feature
-- 009-optional-semantic-search-ollama-embeddings, contracts/embeddings.md).
-- One row per embedded message: the L2-normalized embedding of the message's
-- sanitized post-redaction text, encoded as a little-endian float32 BLOB by
-- pkg/build after embedding the text through Ollama. pkg/build is the sole
-- writer (FR-003); pkg/mcpserver reads via OpenReadOnly and never migrates.
--
-- The table is derived data twice over: the raw JSONL tree is the source of
-- truth, messages is its rebuildable cache, and vectors are a rebuildable
-- cache over messages. It therefore stores no message text, tolerates
-- absence — a database without it remains valid, and the reader surfaces
-- the missing feature rather than a schema error (FR-011) — and rebuilds
-- with `get-out build` run with embeddings enabled.
--
-- Versioning follows 0001_init.sql: the Go migrator in pkg/store applies
-- this script inside one transaction and stamps PRAGMA user_version = 2 —
-- the next sequential version after 0001_init.sql, the only existing
-- migration at spec time (spec-review finding 12) — and the file itself
-- carries no PRAGMA statements. Unlike 0001, this script also carries IF
-- NOT EXISTS guards, as the 009 contract specifies, so it stays idempotent
-- under a bare re-run as well as the version gate; the version gate remains
-- the primary replay protection.
--
-- STRICT makes the declared column types load-bearing (SQLite 3.37+): a
-- wrong-typed write — text where the BLOB belongs, a non-integer dimensions
-- — fails in the engine instead of surfacing later as a decode error inside
-- Scan. Creating the STRICT table doubles as a driver capability check in
-- the same fail-loud role messages_fts plays for FTS5: a driver built from
-- SQLite older than 3.37 rejects this script and fails migration rather
-- than silently accepting a loosely typed table.
--
-- The foreign key is declared lifecycle documentation, not a runtime
-- constraint: nothing in this repository sets PRAGMA foreign_keys = ON, so
-- SQLite's default (enforcement off) governs and no vector write is ever
-- rejected by it. ON DELETE CASCADE records the invariant — a vector dies
-- with its message — which the writer maintains explicitly, deleting
-- vectors for message ids absent from the rebuilt messages table even when
-- embedding generation is disabled (FR-005, spec-review finding 5). Unlike
-- messages' deliberately absent foreign key to conversations (0001:
-- conversation metadata may legitimately be absent at write time), this
-- edge has a guaranteed order — the writer stores vectors only after the
-- messages transaction commits — so a parent row always exists first.

-- Embeddings: one row per embedded message, keyed by the message it embeds.
-- message_id carries the messages.id value (the INTEGER rowid alias) in
-- decimal text form, because the embeddings store's Go contract is
-- string-id-shaped (Put/Delete/Get/Scan); joins back to messages.id resolve
-- through SQLite's cross-affinity comparison, which applies numeric
-- affinity to the text operand. Deterministic insert order (#29's
-- rebuild-equality prerequisite) keeps rowids stable across full rebuilds,
-- so vectors stay attached to their messages through a drop-and-rebuild.
CREATE TABLE IF NOT EXISTS message_embeddings (
    message_id TEXT PRIMARY KEY,     -- messages.id (rowid alias) as decimal text
    embedding  BLOB NOT NULL,        -- little-endian float32, L2-normalized; writer enforces length = dimensions*4
    model      TEXT NOT NULL,        -- producing model, e.g. granite-embedding:30m
    dimensions INTEGER NOT NULL      -- vector length in float32 elements
        CHECK (dimensions > 0 AND dimensions <= 4096), -- mirrors EmbeddingsConfig.dimensions bounds
    updated_at TEXT NOT NULL,        -- embedding write time, RFC 3339, like messages.collected_at
    FOREIGN KEY (message_id) REFERENCES messages(id)
        ON DELETE CASCADE
) STRICT;

-- Serves model-drift detection — counting stored vectors by model after a
-- configuration change decides whether the next build re-embeds everything
-- — at near-zero cost on a low-cardinality column. Point lookups and
-- change-driven deletes go through the PRIMARY KEY.
CREATE INDEX IF NOT EXISTS idx_message_embeddings_model ON message_embeddings (model);
