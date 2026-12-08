---
tag: documentation
author: jay-flowers
category: pattern
created_at: 2026-12-08T22:30:24Z
identity: documentation-20261208T223024-jay-flowers
tier: draft
as_of: "get-out@c759db6c61bf34531a071b281ce7d1d04bf9d2cf"
---

Changing a model-identifier default in get-out moves a fixed set of documentation surfaces that must travel together: README.md (prerequisites pull command, settings example, protocol notes), config/settings.json.example, pkg/config/types.go doc comments (DefaultOllamaModel, OllamaConfig.Model, and the DefaultEmbeddingsModel cross-reference comment), pkg/redact doc.go and redact.go comments, pkg/rawrecord record.go and raw-record.schema.json example identifiers, and the golden-fixture classifier identifiers in pkg/{ingest,mcpserver,collector,store} and internal/cli tests. doctor's "Pull the model" hint is dynamic (it formats the configured model name), so defaults propagate to user guidance without code change; archived specs/ artifacts intentionally keep historical names. PR #177 swept all of these correctly.
