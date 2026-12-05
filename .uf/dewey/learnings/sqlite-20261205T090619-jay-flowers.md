---
tag: sqlite
author: jay-flowers
category: gotcha
created_at: 2026-12-05T09:06:19Z
identity: sqlite-20261205T090619-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
---

modernc.org/sqlite read-only opens (`mode=ro`) of a WAL-mode database require the `-wal` and `-shm` sidecar files to already exist and be readable; SQLite will otherwise try to create them (a directory write), which fails with SQLITE_READONLY_DIRECTORY in a non-writable directory. A clean writable close that checkpoints with `wal_checkpoint(TRUNCATE)` must therefore re-create the empty sidecar pair so a later read-only open needs no write access. A bare copied `.db` (no sidecars) is not read-only-openable until a writable open runs once.
