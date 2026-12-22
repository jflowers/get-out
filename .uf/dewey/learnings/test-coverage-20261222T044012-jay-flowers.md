---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-22T04:40:12Z
identity: test-coverage-20261222T044012-jay-flowers
tier: draft
as_of: "get-out@0e9be522b7f1820569eb198e52e4c4d00095cc58"
---

A unit test that hand-builds a composite error and feeds it to a classifier pins the classification, not the composition. get-out's TestCollectExitError_AuthOutranksFailedSave hand-assembles errors.Join(authWrap, persistWrap) for collectExitError, so it stays green even if the production path (pkg/collector abortRun joining the auth wrap with stateSaver.flush) stops building the joined error; the healthy-store run tests cannot catch it either, because a nil flush collapses errors.Join to the auth wrap alone. Scenario-level MUST clauses that name composite behavior ("the error names both failures") need at least one run-driven test through the assembling path with both failure injections live, or the composition clause regresses silently.
