---
tag: graceful-degradation
author: jay-flowers
category: pattern
created_at: 2026-12-07T00:01:00Z
identity: graceful-degradation-20261207T000100-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
evidence:
  - "dewey:specs/009-optional-semantic-search-ollama-embeddings/spec.md"
  - "dewey:pkg/build/embeddings.go"
  - "dewey:pkg/mcpserver/tools_semantic.go"
---

When adding an optional, rebuildable capability to a pipeline (get-out 009: Ollama embeddings stored in SQLite), the capability must own every degradation path it can encounter while core features observe zero behavior change. Build-time: embed only after the message tables commit, so an Ollama outage yields exit 0 with all messages and keyword search intact, plus an embeddingsIncomplete sidecar marker that the next incremental build backfills. Startup: serve starts fine against a DB with no embeddings, including pre-change databases. Query-time: the tool returns one of two structured unavailable errors — disabled-config vs missing-table — each naming its own remediation, so a caller can tell "turn it on in settings.json" from "run get-out build"; an endpoint outage at query time is a third, scoped tool error suggesting retry. In every one of those states the other five MCP tools are unaffected. The rule that emerged: an optional feature pays for its optionality by making each degradation state distinct, actionable, and isolated to the feature's own surface — never a reliability gate for the archive.
