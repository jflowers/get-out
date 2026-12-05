---
tag: sqlite
author: jay-flowers
category: gotcha
created_at: 2026-12-05T08:12:24Z
identity: sqlite-20261205T081224-jay-flowers
tier: draft
as_of: "get-out@b020a1ab02d26c32ab25ad385d6d808b94e35f4a"
---

A WAL-mode SQLite database opens read-only on a write-restricted file and directory only when the -wal and -shm sidecar files already exist and are readable. After a TRUNCATE checkpoint on Close, SQLite deletes both sidecars; pre-create them empty at mode 0600 so the serving path can later open mode=ro with no write permission on the file or directory and perform no WAL recovery.
