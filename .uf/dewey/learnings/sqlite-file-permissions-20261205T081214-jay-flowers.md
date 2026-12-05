---
tag: sqlite-file-permissions
author: jay-flowers
category: gotcha
created_at: 2026-12-05T08:12:14Z
identity: sqlite-file-permissions-20261205T081214-jay-flowers
tier: draft
as_of: "get-out@b020a1ab02d26c32ab25ad385d6d808b94e35f4a"
---

SQLite in WAL mode creates the -wal and -shm sidecar files from the filesystem default (often 0644), not the database file's mode. A store that pre-creates the database at 0600 and tightens sidecars only at Open still has a gap: if a database is restored as just the .db file (no sidecars), the first post-open batch write creates fresh sidecars at 0644 carrying committed message content, and the write path must re-tighten them after commit (or Close's early-return when a concurrent reader holds them leaves them untightened too). Always tighten sidecars after every write that can create them, and test sidecar modes after a batch write on a restored db, not only immediately after Open.
