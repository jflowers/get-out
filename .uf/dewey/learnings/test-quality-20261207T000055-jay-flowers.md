---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-07T00:00:55Z
identity: test-quality-20261207T000055-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
evidence:
  - "dewey:pkg/mcpserver/tools_list_test.go"
  - "dewey:pkg/mcpserver/tools_user_test.go"
  - "dewey:pkg/sanitize/sanitize.go"
---

Fixed-point idempotence assertion for normalization output (get-out change 009, FR-013): instead of enumerating blocked runes at every call site that checks presented text, assert sanitize.Sanitize(presented) == presented. Because sanitization is idempotent, any blocked codepoint, invalid UTF-8, leftover CR, or normalizable content still present would change under a second pass, so the fixed-point check is a complete no-blocked-content assertion that survives future blocklist widening without touching each call site. It cannot false-positive because normalization is a projection on already-clean text — strictly stronger than a per-rune blocklist scan and immune to blocklist drift between test and production. Used in get-out pkg/mcpserver tools_list_test.go / tools_user_test.go after the blocklist moved to the shared pkg/sanitize authority. (Submitted by divisor-testing in the 009 code-review council, correlation 76c6fc5f.)
