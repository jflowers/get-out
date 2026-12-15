---
topic: sqlite
tier: draft
compiled_at: 2026-12-15T13:15:32Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - sqlite-20261205T081224-jay-flowers
  - sqlite-20261205T081225-jay-flowers
  - sqlite-20261205T090619-jay-flowers
---

# sqlite

## Read-only opens in WAL mode

With `modernc.org/sqlite`, opening a WAL-mode database with `mode=ro` in a non-writable directory requires both the `-wal` and `-shm` sidecars to exist and be readable; otherwise SQLite tries to create them and fails with `SQLITE_READONLY_DIRECTORY`. [sqlite-20261205T090619-jay-flowers]

A clean writable close after `wal_checkpoint(TRUNCATE)` removes both sidecars, so recreate them as empty files with permissions `0600` after closing. [sqlite-20261205T081224-jay-flowers, sqlite-20261205T090619-jay-flowers] This lets the serving process open the database without write permission on the database file or its directory and without performing WAL recovery. [sqlite-20261205T081224-jay-flowers]

If you deploy only a copy of the `.db` file, run the writable open-and-close path once to prepare the sidecars before serving it from a non-writable directory. [sqlite-20261205T090619-jay-flowers]

## Schema version checks on open

On read-only open, reject a stored `user_version` that is either older or newer than the binary expects. [sqlite-20261205T081225-jay-flowers]

On writable open, explicitly reject a stored `user_version` newer than the binary expects. [sqlite-20261205T081225-jay-flowers] A migrator that only applies migrations newer than the stored version will otherwise apply nothing and let a downgraded binary write against an unknown future schema. [sqlite-20261205T081225-jay-flowers]
