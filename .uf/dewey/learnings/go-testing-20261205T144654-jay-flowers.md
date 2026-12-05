---
tag: go-testing
author: jay-flowers
category: pattern
created_at: 2026-12-05T14:46:54Z
identity: go-testing-20261205T144654-jay-flowers
tier: draft
as_of: "get-out@4e36614931f551af1046742105225607b9ab8ea5"
---

When cobra flags must bind to package-level variables (unavoidable when the command registry and test runners share a package), isolate them with a reset helper that defends both leak directions and pin the helper itself with a meta-test. get-out PR #86's resetCollectFlags zeroes collectFull/collectConversation/collectSSHPath/collectTunnelReadyTimeout immediately at call time (so a test cannot inherit state leaked by an earlier failing test) AND re-zeroes via t.Cleanup (so a test that mutates mid-body cannot leak forward even when it fails before resetting by hand); TestResetCollectFlags_IsolatesInheritedAndLeakedFlagState pins both directions including subtest cleanup ordering. Without the immediate reset, a leaked short tunnel timeout silently shortens later tests; without the cleanup re-reset, a failed --full test poisons every subsequent run. The pattern converts a CS-007 package-variable deviation into a contract rather than a hope.
