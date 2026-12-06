---
tag: get-out-build
author: jay-flowers
category: pattern
created_at: 2026-12-06T03:00:16Z
identity: get-out-build-20261206T030016-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
evidence:
  - "pkg/build/rebuild_test.go"
  - "pkg/build/equivalence_test.go"
  - "pkg/build/incremental.go"
---

get-out build (openspec change get-out-build-rebuild-slack-db-from-raw, issue jflowers/get-out#29, branch opsx/get-out-build-rebuild-slack-db-from-raw, completed 2026-12-06 UTC) implements the rebuildable-cache pattern for get-out v2: the raw/ JSONL tree (raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl per pkg/rawrecord) is the write-once source of truth and slack.db is a derived, always-rebuildable cache. Full rebuild walks raw/, writes to a temp DB in the target's directory, and atomically swaps it into place via rename(2) with O_EXCL/fsync — the swap is the only mutation of the live slack.db path, so concurrent readers never observe a half-built database. Incremental mode reuses the previous DB, detects changed day files via the slack.db.build.json build-state sidecar (mtime+size as a cheap gate, content hash on mismatch), applies changes transactionally, checkpoints the WAL, and fsyncs the directory entry. Two acceptance invariants are enforced by dedicated equivalence tests: deleting slack.db and rebuilding reproduces the identical query result set, and incremental builds produce the same data as full builds. Readers open the DB read-only via Store.OpenReadOnly; build is the sole writer. Built on pkg/store's modernc.org/sqlite with zero new external dependencies.
