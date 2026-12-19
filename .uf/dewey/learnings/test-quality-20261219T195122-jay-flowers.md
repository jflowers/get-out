---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-19T19:51:22Z
identity: test-quality-20261219T195122-jay-flowers
tier: draft
as_of: "get-out@475fa8bf24952c4bfd0ce46d5625bd7d5b1d0e56"
---

Substring assertions over a generated JS payload verify the template is present, not that the per-request payload is correct. In get-out's pkg/chrome/transport_test.go, the TabTransport success test checks `credentials: 'include'` and `_x_gantry=true` substrings but never asserts the JSON argument's url/method/body/timeout_ms/max_bytes — a regression dropping the request form body from the payload passes every test because the fake TabExecutor ignores the expression, and downstream collector tests bypass TabTransport entirely. When a serialized payload embedded in an expression is the contract, parse the embedded JSON argument and assert full payload fields.
