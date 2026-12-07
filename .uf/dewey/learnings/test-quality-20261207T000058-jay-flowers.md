---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-07T00:00:58Z
identity: test-quality-20261207T000058-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
evidence:
  - "dewey:pkg/store/migrate_test.go"
  - "dewey:pkg/store/store_test.go"
  - "dewey:pkg/store/migrate.go"
---

Genuine older-schema database fixtures through the real embedded migration script (get-out change 009): to test forward compatibility against a pre-migration database, read the real embedded migration script (fs.ReadFile(migrationsFS, "migrations/0001_init.sql")) and apply it through the production migration loader over a fstest.MapFS containing only that script, then seed rows through normal helpers. The fixture cannot drift from the shipped artifact because it IS the shipped artifact — the test fails if the real script changes shape — and it exercises the actual loader path and the actual historical schema rather than a hand-paraphrased CREATE TABLE, so upgrade-path tests (v1 database + new registry) prove the actual deployment path. Used in pkg/store/migrate_test.go TestMigrate_UpgradesVersionOneDatabaseToEmbeddings and pkg/store/store_test.go TestOpenReadOnly_AcceptsOlderVersionRefusesNewer. (Submitted by divisor-testing in the 009 code-review council, correlation 76c6fc5f.)
