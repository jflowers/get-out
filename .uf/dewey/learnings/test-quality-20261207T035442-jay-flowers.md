---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-07T03:54:42Z
identity: test-quality-20261207T035442-jay-flowers
tier: draft
as_of: "get-out@26598e6180f3d693a5b4c5145a49fd5ea9002706"
---

When a resolution chain must ignore an absent CLI flag's inert default (cobra binds a default value into the flags struct even when the flag is never passed), make a gate leak observable by feeding that inert default into the flags struct as a live decoy: call the seam with the decoy value and assert the resolved output equals the settings/environment layer — and, where startup renders paths to a writer seam, assert the decoy string never appears in the output. get-out's internal/cli ingest settings tests apply this throughout (TestResolveIngestPaths_UnifiedChain's no-flag cases, TestResolveIngestPaths_ReceiverAndTriggerAgree, server_paths_convergence_test.go), so a consultation-gate leak fails as a wrong-path assertion instead of passing silently.
