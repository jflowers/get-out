---
tag: semantic-search
author: jay-flowers
category: pattern
created_at: 2026-12-07T00:01:07Z
identity: semantic-search-20261207T000107-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
evidence:
  - "dewey:pkg/sanitize/sanitize.go"
  - "dewey:specs/009-optional-semantic-search-ollama-embeddings/spec.md"
---

When embedding user queries against embedded documents (get-out 009 semantic_search), both sides must pass through the SAME text normalization function or cosine similarity silently degrades: a query normalized one way against documents stored under a different normalization compares vectors from two different spaces. The architectural enabler was extracting message-text sanitization out of pkg/mcpserver into a shared pkg/sanitize and running the query through it before embedding, so query vectors and stored document vectors live in one normalized space. Whenever a similarity pipeline has a text-preparation step, that step must be a single shared authority referenced by both the ingestion path and the query path — duplication there is invisible until ranking quality drifts.
