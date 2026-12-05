---
tag: go-testing
author: jay-flowers
category: pattern
created_at: 2026-12-05T13:31:15Z
identity: go-testing-20261205T133115-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
---

When cobra flag registration forces package-level variables (BoolVar/StringVar bind package vars, not closure state), defend test isolation with a reset helper that zeroes state at call time AND re-zeroes via t.Cleanup, then pin the helper itself with a dedicated meta-test that simulates both inherited state (a prior test's leak reaching a later test) and mid-test mutation (a subtest re-polluting after its own reset). get-out 007's resetCollectFlags plus TestResetCollectFlags_IsolatesInheritedAndLeakedFlagState demonstrates the pattern: without the meta-test, a future edit to the helper — or a new package variable the helper forgets — would silently reintroduce order dependence into a suite whose tests must stay non-parallel precisely because of that shared flag state. The meta-test is what makes the isolation contract itself a regression-protected behavior.
