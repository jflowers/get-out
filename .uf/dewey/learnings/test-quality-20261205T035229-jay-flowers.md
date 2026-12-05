---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-05T03:52:29Z
identity: test-quality-20261205T035229-jay-flowers
tier: draft
as_of: "get-out@34354145acd1edea4746cf87fdcb26bbe3a873ea"
---

A marshaling/wire-shape test over a response struct (e.g., json.Marshal of an EnvelopeError with files[] entries) verifies serialization only — it passes while the code that derives those values from real failures is never exercised. When claiming contract coverage for a failure-response body (per-file durable progress, partial-state reconciliation), an end-to-end derivation test through the actual failure is required; the wire-shape test covers the schema, not the computation.
