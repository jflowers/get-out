---
tag: build-lock
author: jay-flowers
category: gotcha
created_at: 2026-12-06T13:21:34Z
identity: build-lock-20261206T132134-jay-flowers
tier: draft
as_of: "get-out@5c6c982"
evidence:
  - "dewey:specs/009-optional-semantic-search-ollama-embeddings/data-model.md"
  - "dewey:specs/009-optional-semantic-search-ollama-embeddings/tasks.md"
---

In get-out spec 009 (optional semantic search), the embeddings build-lock floor is enforced by pkg/config's Settings.Validate as MinEmbeddingsBuildLockTimeout = 60s (inclusive: 60s passes, 59s rejected when embeddings.enabled is true), derived from 2x the 30s heartbeat interval that pkg/build's lock renewal uses. pkg/config cannot import pkg/build (import cycle, same constraint documented on BuildConfig.Validate), so the floor is a hardcoded duration constant in pkg/config/types.go while the heartbeat lives in pkg/build — if T038 changes the 30s heartbeat interval, MinEmbeddingsBuildLockTimeout must be updated in lockstep or the cross-field check silently loses its 2x margin. The spec's boundary wording conflicted ("MUST exceed twice the heartbeat interval" vs ">= 60 s"); the inclusive floor was chosen because every concrete statement of the number (FR-003 parenthetical, data-model validation summary, plan.md pseudocode) pins ">= 60 s".
