---
tag: redaction
author: jay-flowers
category: pattern
created_at: 2026-12-04T17:21:57Z
identity: redaction-20261204T172157-jay-flowers
tier: draft
as_of: "get-out@294a6de2d5e86c07f23eab1c900d79147e6283e7"
---

pkg/redact batch pipeline keeps a single 30s deadline from first chunk start and propagates the caller's context to every Classify call; empty batches short-circuit without touching the classifier, and cardinality mismatches or unknown categories fail closed with no partial records emitted.
