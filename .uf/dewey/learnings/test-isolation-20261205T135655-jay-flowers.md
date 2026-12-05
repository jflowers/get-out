---
tag: test-isolation
author: jay-flowers
category: pattern
created_at: 2026-12-05T13:56:55Z
identity: test-isolation-20261205T135655-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
---

When production wiring is refactored to package-level test seams (e.g., collectFull/collectConversation/collectSSHPath vars with a resetCollectFlags helper), pin the isolation mechanism itself with a meta-test: a test that deliberately leaks flag state, resets, and asserts every flag returns to its production default. In get-out 007, TestResetCollectFlags_IsolatesInheritedAndLeakedFlagState does exactly this — it means a future test that forgets the reset fails deterministically instead of leaking state into whichever test runs next (order-dependent failure). This converts a convention ("always call resetCollectFlags") into an enforced invariant, which is materially stronger than a comment.
