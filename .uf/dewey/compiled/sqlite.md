---
topic: sqlite
tier: draft
compiled_at: 2026-12-21T23:34:49Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - sqlite-20261205T081224-jay-flowers
  - sqlite-20261205T081225-jay-flowers
  - sqlite-20261205T090619-jay-flowers
  - get-out-store-20261206T130610-jay-flowers
  - sqlite-file-permissions-20261205T081214-jay-flowers
---

# sqlite

## Read-only opens in WAL mode

With `modernc.org/sqlite`, opening a WAL-mode database with `mode=ro` in a non-writable directory requires both the `-wal` and `-shm` sidecars to exist and be readable; otherwise SQLite tries to create them and fails with `SQLITE_READONLY_DIRECTORY`. [sqlite-20261205T090619-jay-flowers]

A clean writable close after `wal_checkpoint(TRUNCATE)` removes both sidecars, so recreate them as empty files with permissions `0600` after closing. [sqlite-20261205T081224-jay-flowers, sqlite-20261205T090619-jay-flowers] This lets the serving process open the database without write permission on the database file or its directory and without performing WAL recovery. [sqlite-20261205T081224-jay-flowers]

If you deploy only a copy of the `.db` file, run the writable open-and-close path once to prepare the sidecars before serving it from a non-writable directory. [sqlite-20261205T090619-jay-flowers]

## WAL sidecar permissions on writes

SQLite creates `-wal` and `-shm` sidecars with the filesystem default permissions (often `0644`), not the database file's mode. [sqlite-file-permissions-20261205T081214-jay-flowers] Pre-creating the database at `0600` and tightening sidecar permissions only at `Open` is not enough: if a database is restored from just the `.db` file, the first batch write after `Open` can create sidecars at `0644` that carry committed message content. [sqlite-file-permissions-20261205T081214-jay-flowers] Tighten sidecar permissions after commit on every write that can create them; `Close` can return early when a concurrent reader holds the sidecars, leaving their permissions unchanged. [sqlite-file-permissions-20261205T081214-jay-flowers] Test sidecar modes after a batch write on a restored database, not just immediately after `Open`. [sqlite-file-permissions-20261205T081214-jay-flowers]

## Schema version checks on open

On read-only open, reject a stored `user_version` that is either older or newer than the binary expects. [sqlite-20261205T081225-jay-flowers]

On writable open, explicitly reject a stored `user_version` newer than the binary expects. [sqlite-20261205T081225-jay-flowers] A migrator that only applies migrations newer than the stored version will otherwise apply nothing and let a downgraded binary write against an unknown future schema. [sqlite-20261205T081225-jay-flowers]

## Foreign keys and type affinity in get-out

get-out's `pkg/store` declares foreign keys but does not enforce them: nothing in the repository sets `PRAGMA foreign_keys`, so SQLite's default of disabled enforcement applies. [get-out-store-20261206T130610-jay-flowers] The foreign key with `ON DELETE CASCADE` on `message_embeddings` in migration `0002` documents the intended lifecycle; `pkg/build` handles pruning explicitly. [get-out-store-20261206T130610-jay-flowers]

Tests on the pinned `modernc.org/sqlite` v1.59.0 verified that `STRICT` tables apply column affinity before checking the type: binding `'768'` as text to the `INTEGER` column `dimensions` succeeds, while binding `'seven'` fails with “cannot store TEXT value in INTEGER column”. [get-out-store-20261206T130610-jay-flowers] Foreign-key checks apply the parent key's affinity, so with enforcement enabled, a `TEXT` child ID of `'1'` matches an `INTEGER PRIMARY KEY` parent value of `1`: the insert succeeds, and deleting the parent triggers the cascade. [get-out-store-20261206T130610-jay-flowers] Cross-affinity joins between `messages.id` (`INTEGER`) and `message_embeddings.message_id` (`TEXT`), as well as `IN` lists, match through numeric-affinity coercion, allowing the `009` embeddings design to store rowids as decimal text behind a Go interface that uses string IDs. [get-out-store-20261206T130610-jay-flowers]
