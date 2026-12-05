-- pkg/store/migrations/0001_init.sql — store schema version 1.
--
-- Initial DDL of the get-out store (OpenSpec change
-- sqlite-fts5-schema-and-queries, issue #28; store-schema capability
-- FR-002, FR-003, FR-005, FR-006). The raw JSONL tree is the source of
-- truth and this database is a rebuildable cache over it, so the raw
-- message blob is deliberately not duplicated: queryable record fields
-- are real columns, richer Slack metadata rides as JSON-encoded columns,
-- and anything the columns lose is recoverable by rebuilding from raw.
--
-- Versioning is owned by the Go migrator in pkg/store, which applies
-- this file inside a transaction when PRAGMA user_version is below 1
-- and stamps user_version = 1 afterwards; the file itself therefore
-- carries no PRAGMA statements, and re-application is prevented by the
-- version gate rather than by IF NOT EXISTS guards. Creating the FTS5
-- virtual table doubles as the driver's FTS5 availability check
-- (FR-001): a driver without FTS5 fails migration loudly instead of
-- silently degrading to unindexed search.

-- Conversations: one row per known Slack conversation. IDs match
-- ^[A-Z0-9]+$ (validated by the write path before any SQL runs); type
-- holds pkg/models.ConversationType values; members is a JSON array of
-- user IDs. Upserts by id, last-write-wins (write path).
CREATE TABLE conversations (
    id      TEXT PRIMARY KEY,        -- ^[A-Z0-9]+$
    name    TEXT NOT NULL,
    type    TEXT NOT NULL,           -- pkg/models.ConversationType values
    members TEXT NOT NULL            -- JSON array of user IDs
);

-- Users: one row per known Slack user, workspace-level. deleted and
-- is_bot are boolean-valued integers (0 = false, 1 = true). Upserts by
-- id, last-write-wins (write path).
CREATE TABLE users (
    id           TEXT PRIMARY KEY,   -- ^[A-Z0-9]+$
    display_name TEXT NOT NULL,
    real_name    TEXT NOT NULL,
    deleted      INTEGER NOT NULL DEFAULT 0,
    is_bot       INTEGER NOT NULL DEFAULT 0
);

-- Messages: one row per (conversation_id, ts). Top-level messages and
-- thread replies share the table, told apart by nullable thread_ts; the
-- UNIQUE constraint is the revision-resolving upsert's conflict target
-- (FR-004: an incoming record replaces the stored row when its
-- collected_at is greater than or equal to the stored one, the >=
-- reproducing the rawrecord contract's file-order tie-break). There is
-- deliberately no foreign key to conversations: build order is not
-- guaranteed and conversation metadata may legitimately be absent, so
-- message rows must be storable before or without it.
CREATE TABLE messages (
    id                   INTEGER PRIMARY KEY, -- rowid alias; FTS external-content key
    team_id              TEXT NOT NULL,
    conversation_id      TEXT NOT NULL,
    ts                   TEXT NOT NULL,       -- canonical seconds.microseconds
    thread_ts            TEXT,                -- NULL for top-level messages
    user_id              TEXT,                -- NULL for bot_id-only messages
    subtype              TEXT,
    text                 TEXT,                -- post-redaction; NULL when source has none
    deleted              INTEGER NOT NULL DEFAULT 0,
    redacted             INTEGER NOT NULL DEFAULT 0,
    redaction_categories TEXT NOT NULL,       -- JSON array
    edited               TEXT,                -- JSON when present, NULL otherwise
    reactions            TEXT NOT NULL,       -- JSON array
    files                TEXT NOT NULL,       -- JSON array
    attachments          TEXT NOT NULL,       -- JSON array
    collected_at         TEXT NOT NULL,       -- RFC 3339
    collector_host       TEXT NOT NULL,
    content_sha256       TEXT NOT NULL,
    UNIQUE (conversation_id, ts)
);

-- Serves conversation-scoped ts range scans — day-context queries bound
-- ts >= dayStart AND ts < dayEnd within one conversation (FR-003:
-- lexicographic order on canonical ts text is chronological order).
CREATE INDEX idx_messages_conversation_ts ON messages (conversation_id, ts);

-- Thread lookups by parent ts. Partial: only replies (thread_ts IS NOT
-- NULL) enter the index; top-level messages never inflate it.
CREATE INDEX idx_messages_thread ON messages (thread_ts) WHERE thread_ts IS NOT NULL;

-- Full-text index over message text: external-content FTS5 joined to
-- messages by rowid, so messages owns the data and messages_fts owns
-- only the inverted index. unicode61 with remove_diacritics 2 matches
-- case-insensitively and folds diacritics, which suits Slack-ish text
-- (user-ID mentions, link labels, code blocks). Indexed text is the
-- record's post-redaction text, verbatim.
CREATE VIRTUAL TABLE messages_fts USING fts5 (
    text,
    content = 'messages',
    content_rowid = 'id',
    tokenize = 'unicode61 remove_diacritics 2'
);

-- The three triggers below keep messages_fts synchronized with messages
-- on every write path (FR-005) — the canonical FTS5 external-content
-- pattern. The revision-resolving upsert fires messages_ai on its insert
-- path and messages_au on its DO UPDATE branch, so edits and tombstones
-- reindex; a DO UPDATE whose WHERE clause rejects an older incoming
-- revision updates nothing and fires no trigger, leaving the index
-- untouched. COALESCE(..., '') appears in every body so NULL text
-- indexes as empty: the external-content 'delete' command must be fed
-- exactly the values that were originally indexed (never NULL, or the
-- index corrupts), and textless rows must be storable, updatable, and
-- reindexed without error while matching no search term.

-- Index a newly inserted row.
CREATE TRIGGER messages_ai AFTER INSERT ON messages BEGIN
    INSERT INTO messages_fts(rowid, text) VALUES (new.id, COALESCE(new.text, ''));
END;

-- Retract a deleted row's index entry.
CREATE TRIGGER messages_ad AFTER DELETE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, text) VALUES ('delete', old.id, COALESCE(old.text, ''));
END;

-- Retract the old entry, then index the new one: the path the upsert's
-- DO UPDATE branch takes.
CREATE TRIGGER messages_au AFTER UPDATE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, text) VALUES ('delete', old.id, COALESCE(old.text, ''));
    INSERT INTO messages_fts(rowid, text) VALUES (new.id, COALESCE(new.text, ''));
END;
