---
tag: get-out-store
author: jay-flowers
category: gotcha
created_at: 2026-12-06T13:06:10Z
identity: get-out-store-20261206T130610-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
evidence:
  - "pkg/store/migrations/0002_message_embeddings.sql"
  - "pkg/store/store.go"
  - "pkg/store/migrate.go"
  - "pkg/store/migrations/0001_init.sql"
---

get-out's pkg/store schema declares foreign keys that are never enforced: nothing in the repo sets PRAGMA foreign_keys, so SQLite's default (enforcement off) governs — the FK + ON DELETE CASCADE on message_embeddings (0002) is declarative lifecycle documentation, with pruning done explicitly by pkg/build. Empirically verified on the pinned modernc.org/sqlite v1.59.0: (1) STRICT tables apply column affinity BEFORE the strict type check, so a numeric-text bind like '768' into INTEGER dimensions succeeds while 'seven' fails with "cannot store TEXT value in INTEGER column"; (2) FK checks carry parent-key affinity, so a TEXT child id '1' matches an INTEGER PRIMARY KEY parent value 1 — inserts pass and CASCADE fires if enforcement is ever enabled; (3) cross-affinity joins (messages.id INTEGER = message_embeddings.message_id TEXT) and IN-lists match via the same numeric-affinity coercion, which is what lets the 009 embeddings design store rowids as decimal text behind a string-id-shaped Go interface.
