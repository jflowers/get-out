---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-07T05:31:07Z
identity: test-quality-20261207T053107-jay-flowers
tier: draft
as_of: "get-out@b6321dad6ec90c1bc9489340a63c73dd4f2f6452"
---

When a cobra command binds a non-empty default to a flag and production code gates on Flags().Changed() rather than the flag's value, tests exercising the no-flag position should populate the flags struct with the command's inert default value and assert it never wins: pass it as a decoy through the seam, and in end-to-end tests assert the negative (no data tree under the inert-default root) alongside the positive (the durable effect landed under the settings layer). Value-based gating regressions that swallow the settings layer then fail a concrete filesystem assertion instead of passing silently. Observed in get-out PR #163: TestIngestCmd_WritesToServerDataDir's inertRoot negative check, plus the inert-decoy flagValue cases in TestResolveIngestPaths_UnifiedChain, TestResolveIngestAddr_UnifiedChain, and TestServerRolePathsConvergence.
