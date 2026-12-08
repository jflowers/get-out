---
tag: prompt-injection
author: jay-flowers
category: pattern
created_at: 2026-12-08T23:08:18Z
identity: prompt-injection-20261208T230818-jay-flowers
tier: draft
as_of: "get-out@595fecd5cda37ef76e2cfbc814448c3ea1c382a5"
---

Replacing an escaped LLM prompt encoding (e.g. %q-quoted JSON batch) with a raw token-framed format (Granite Guardian's <|start_of_role|>/<start_of_turn>/<end_of_turn> frame sent with raw:true) silently removes injection immunity: untrusted text written verbatim into the frame can forge the control tokens and steer the verdict past every downstream guard (a parseable "No" is a trusted clean verdict; ingest-side classifier-proof checks cannot detect it). Neutralize frame-token occurrences in untrusted segments by breaking one rune of each occurrence with U+FFFD (the pkg/mcpserver sanitize precedent for untrusted delimiters), and pin the boundary with a table-driven prompt-contract test asserting on the raw rendered prompt that each structural token appears exactly once and injected occurrences are broken. A benign golden-string test alone does not cover the boundary, and a first-occurrence delimiter-parsing test helper can mask a partial fix.
