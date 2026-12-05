<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `store-schema`): FR-001 through FR-009.
  Reserved for future changes of this capability: FR-010 and above.
  Sibling capabilities: `store-access` requirements live in specs/store-access/spec.md;
  `store-queries` requirements live in specs/store-queries/spec.md.
  Requirement-id map: FR-001 Pure-Go SQLite Driver; FR-002 Flat Messages Table;
  FR-003 Timestamp Text Representation; FR-004 Revision Resolution at Write Time;
  FR-005 FTS5 Index Synchronization; FR-006 Conversations and Users Tables;
  FR-007 Schema Versioning and Migration; FR-008 File Permissions and WAL Discipline;
  FR-009 Database Path Validation.
-->

## ADDED Requirements

### Requirement: Pure-Go SQLite Driver

The store MUST use a pure-Go SQLite driver with no cgo build requirement, so the single-binary, cross-compiling build contract of the project is preserved. The chosen driver MUST provide FTS5. Opening or migrating a database MUST fail with a clear error if FTS5 is unavailable, rather than silently degrading to unindexed search. The driver dependency MUST be pinned to a specific released version in `go.mod` — acquired as `go get <module>@<version>`, never a bare unpinned `go get` — so the committed `go.mod`/`go.sum` fix the module and its transitive dependencies for reproducible builds, and the pinned version MUST pass a vulnerability scan (`govulncheck`) before the change is considered complete.

#### Scenario: Dependency is pinned and scanned

- **GIVEN** the store package added to the module
- **WHEN** `go.mod` and `go.sum` are inspected
- **THEN** the SQLite driver appears at one exact released version with its transitive dependencies recorded, and a `govulncheck` run over the module reports no known vulnerabilities in that dependency tree

#### Scenario: Binary builds without cgo

- **GIVEN** the repository with the store package added
- **WHEN** `CGO_ENABLED=0 go build ./...` runs
- **THEN** the build succeeds with no cgo requirement

#### Scenario: FTS5 is available in the driver

- **GIVEN** a database opened by the store
- **WHEN** the schema migration creates the FTS5 virtual table
- **THEN** creation succeeds, proving the driver ships FTS5

### Requirement: Flat Messages Table

The store MUST keep top-level messages and thread replies in a single `messages` table, told apart by `thread_ts`: replies carry the parent's `ts` in `thread_ts`, top-level messages carry NULL. The table MUST enforce uniqueness on `(conversation_id, ts)` and MUST carry the queryable fields of the raw record as columns: `team_id`, `conversation_id`, `ts`, `thread_ts`, `user_id`, `subtype`, `text`, `deleted`, redaction state (flag and categories), `edited`, `reactions`, `files`, `attachments`, `collected_at`, `collector_host`, and `content_sha256`. Richer Slack metadata (`reactions`, `files`, `attachments`, `edited`) MUST be stored as JSON-encoded columns; the complete original message object is not duplicated into the database — the raw JSONL tree remains its source of truth. The table MUST NOT require a matching `conversations` row (no enforced foreign key), so message records can be stored before or without conversation metadata.

#### Scenario: Reply is distinguishable from top-level message

- **GIVEN** a top-level message with `ts` `1775347200.000100` and a reply whose `ts` is `1775433600.000200` and whose `thread_ts` is `1775347200.000100`
- **WHEN** both records are stored
- **THEN** both occupy one row each in `messages`
- **AND** the reply's `thread_ts` equals the parent's `ts` while the parent's `thread_ts` is NULL

#### Scenario: Message without conversation metadata is storable

- **GIVEN** a message record for conversation `C06NOMETA` with no corresponding `conversations` row
- **WHEN** the record is stored
- **THEN** storage succeeds
- **AND** listing conversations does not include `C06NOMETA`

### Requirement: Timestamp Text Representation

Message timestamps (`ts`, `thread_ts`) MUST be stored as TEXT in Slack's canonical `seconds.microseconds` form with a six-digit fractional part, matching the rawrecord contract. Because the canonical form is fixed-width within the current epoch, lexicographic ordering of the text MUST be used as chronological ordering, and UTC day scoping MUST derive from the integer-seconds prefix of `ts`.

#### Scenario: Text ordering is chronological

- **GIVEN** messages with `ts` `1775347200.000100` and `1775347200.000200` in one conversation
- **WHEN** they are ordered by the stored `ts` text
- **THEN** `1775347200.000100` precedes `1775347200.000200`

#### Scenario: UTC day membership derives from the seconds prefix

- **GIVEN** a message with `ts` `1775432699.999999` (2026-04-05T23:59:59.999999Z) and a reply with `ts` `1775433600.000100` (2026-04-06T00:00:00.000100Z)
- **WHEN** their UTC days are derived
- **THEN** the message belongs to 2026-04-05 and the reply to 2026-04-06

### Requirement: Revision Resolution at Write Time

The write path MUST keep exactly one row per `(conversation_id, ts)`: an incoming record replaces the stored row if and only if its `collected_at` is greater than or equal to the stored record's `collected_at`. The greater-or-equal comparison makes a later-processed record with an identical `collected_at` win, mirroring the rawrecord contract's file-order tie-break. Batch writes MUST be transactional: either every record in the batch is applied or none is.

#### Scenario: Newer edit replaces stored state

- **GIVEN** a stored record for `(C06ABC123, 1775347200.000100)` with `collected_at` `2026-04-05T10:00:00Z` and text "first draft"
- **WHEN** a record with the same `(conversation_id, ts)`, `collected_at` `2026-04-06T10:00:00Z`, and text "second draft" is stored
- **THEN** the row's text is "second draft" and its `collected_at` is `2026-04-06T10:00:00Z`

#### Scenario: Older re-arrival does not regress

- **GIVEN** a stored record whose `collected_at` is `2026-04-06T10:00:00Z`
- **WHEN** the same `(conversation_id, ts)` arrives again with `collected_at` `2026-04-05T10:00:00Z`, as happens when a rebuild re-processes older day files
- **THEN** the stored row is unchanged

#### Scenario: Equal collected_at, later write wins

- **GIVEN** two records with the same `(conversation_id, ts)` and identical `collected_at`
- **WHEN** both are stored in order
- **THEN** the row reflects the second record, matching the file-order tie-break

#### Scenario: Tombstone is stored as row state

- **GIVEN** a stored live message and a later record for the same `(conversation_id, ts)` with `deleted` true
- **WHEN** the tombstone record is stored
- **THEN** the row is marked deleted and retains the tombstone's `collected_at`

#### Scenario: Failing record aborts the batch

- **GIVEN** a batch of records of which one fails validation
- **WHEN** the batch is stored
- **THEN** the write fails and no record from the batch, including valid ones, is persisted

### Requirement: FTS5 Index Synchronization

The store MUST maintain an FTS5 virtual table over message text, external-content joined to `messages` by rowid, and MUST keep it synchronized with every insert, update, and delete of message rows (via triggers or an equivalent mechanism applied on every write path). The index MUST use a case-insensitive Unicode tokenizer suitable for Slack text. The synchronization mechanism MUST treat NULL message text as empty for indexing (for example `COALESCE(text, '')` in the trigger definitions), so rows without text are stored, updated, and reindexed without error and match no search term.

#### Scenario: Edit reindexes

- **GIVEN** a stored message whose text is "first draft"
- **WHEN** an edit changes the text to "second draft"
- **THEN** a search for "second" matches the message and a search for "first" does not

#### Scenario: Index follows row replacement

- **GIVEN** the revision-resolution write path
- **WHEN** an older record is re-processed and the stored row is unchanged
- **THEN** the index is unchanged as well, and no duplicate index entries exist for the row

#### Scenario: NULL text indexes as empty

- **GIVEN** a message record whose text is NULL
- **WHEN** it is stored and its row is later superseded by an edit
- **THEN** both writes succeed without error
- **AND** the message matches no search term

### Requirement: Conversations and Users Tables

The store MUST keep a `conversations` table (`id` primary key, `name`, `type` with values from the project's conversation type model, `members` as a JSON array of user IDs) and a `users` table (`id` primary key, `display_name`, `real_name`, `deleted`, `is_bot`). Writes to both MUST upsert by `id` with last-write-wins semantics.

#### Scenario: Conversation round-trips with members

- **GIVEN** a conversation `C06ABC123`, name "engineering", type "channel", members `["U06U1", "U06U2"]`
- **WHEN** it is stored and read back
- **THEN** all four fields round-trip, with members preserved as an array of IDs

#### Scenario: Conversation upsert replaces stale metadata

- **GIVEN** a stored conversation named "engineering-old"
- **WHEN** the same conversation ID is stored with name "engineering-new"
- **THEN** reading it back yields "engineering-new"

#### Scenario: User flags round-trip

- **GIVEN** users `U06HUMAN` (not deleted, not bot), `U06GONE` (deleted), and `U06BOT` (bot)
- **WHEN** all three are stored and read back
- **THEN** each user's `deleted` and `is_bot` flags match what was stored

### Requirement: Schema Versioning and Migration

The schema MUST carry its version in `PRAGMA user_version`. Opening a database for writing MUST create the schema if absent and apply pending migrations idempotently. Opening read-only MUST NOT migrate and MUST fail with a clear error when the database's version does not match the version the binary knows — whether older or newer — so a reader never serves a schema it does not understand.

#### Scenario: Fresh database is migrated

- **GIVEN** no database file exists
- **WHEN** it is opened for writing
- **THEN** the schema is created and `user_version` reports the current version

#### Scenario: Reopening is a no-op

- **GIVEN** a database already at the current version
- **WHEN** it is reopened for writing
- **THEN** opening succeeds, no migration re-runs, and existing data is intact

#### Scenario: Read-only open rejects version mismatch

- **GIVEN** a database whose `user_version` differs from the binary's known version
- **WHEN** it is opened read-only
- **THEN** the open fails with an error naming the version mismatch
- **AND** the database is not modified

### Requirement: File Permissions and WAL Discipline

The database file MUST be created with mode `0600` (owner read/write only), following the constitution's approved pattern for plain-text data on user-owned local storage (constitution VI, method b). Permission enforcement MUST NOT be creation-only: a writable open MUST verify the mode of a pre-existing database file and tighten it to `0600` when it is more permissive (for example a file restored by `cp` or `scp` at `0644`), and the store MUST ensure the WAL journal and shared-memory sidecar files (`-wal`, `-shm`) are never more permissive than `0600`, verifying and tightening them when WAL journaling is active, since the driver creates them from filesystem defaults. The `0700` parent directories provide containment; the file-level checks are defense in depth on top of it. A writable store MUST use WAL journaling for concurrent readers during writes, and closing a writable store MUST checkpoint the WAL so that a subsequent read-only open requires no write access and no recovery. A checkpoint failure on close MUST be returned to the caller, never swallowed. A read-only open of a database that requires WAL recovery — a non-empty WAL left by an unclean shutdown, without a valid shared-memory index — MUST fail with a clear error naming the recovery requirement rather than serving stale or partially built content, while a writable open of the same database MUST rely on SQLite's normal WAL recovery and succeed.

#### Scenario: Database file is owner-only

- **GIVEN** a database created by the store
- **WHEN** its file mode is inspected
- **THEN** the mode is `0600`

#### Scenario: Read-only open after a clean close

- **GIVEN** a database that was populated and closed by a writable store
- **WHEN** it is opened read-only
- **THEN** the open succeeds and queries work without write access to the file or its directory

#### Scenario: A pre-existing permissive file is tightened on open

- **GIVEN** a database file at mode `0644` created outside the store
- **WHEN** the store opens it for writing
- **THEN** the open succeeds and the file's mode is `0600`

#### Scenario: WAL sidecar files stay owner-only

- **GIVEN** a writable store with WAL journaling active
- **WHEN** the `-wal` and `-shm` sidecar files exist alongside the database
- **THEN** neither is more permissive than `0600`

#### Scenario: Checkpoint failure is returned, not swallowed

- **GIVEN** a writable store whose WAL checkpoint on close fails
- **WHEN** the store is closed
- **THEN** the failure is returned to the caller as an error

#### Scenario: Read-only open refuses a database needing recovery

- **GIVEN** a database with a non-empty WAL and no valid shared-memory index, as left by an unclean shutdown
- **WHEN** it is opened read-only
- **THEN** the open fails with a clear error naming the WAL recovery requirement
- **AND** a writable open of the same database succeeds through normal WAL recovery

### Requirement: Database Path Validation

The path handed to a writable or read-only open MUST be validated before the database is opened: an empty path MUST be rejected, and a path whose `filepath.Clean` form still contains a `..` element MUST be rejected with a clear error naming the offending path, so the store cannot be pointed above an intended root by traversal (convention pack SC-003/SC-004). All derived paths — parent directories and SQLite sidecar files — MUST be constructed with `filepath.Join`, never string concatenation. The store does not confine the path to a single configured root (callers may open databases anywhere they are authorized, including test directories); the guarantee is traversal safety, not location.

#### Scenario: Traversal path is rejected

- **GIVEN** an open request for `../../../etc/get-out.db`
- **WHEN** the path is validated
- **THEN** the open fails with an error naming the path
- **AND** no file is created or opened

#### Scenario: Cleanable path is accepted

- **GIVEN** an open request for `archive/../archive/slack.db` under an authorized root
- **WHEN** the path is validated
- **THEN** the cleaned path resolves within the root and the open proceeds

## MODIFIED Requirements

None

## REMOVED Requirements

None
