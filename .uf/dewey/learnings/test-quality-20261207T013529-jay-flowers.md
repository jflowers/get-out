---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-07T01:35:29Z
identity: test-quality-20261207T013529-jay-flowers
tier: draft
as_of: "get-out@164b510a316b7b1d0c9e53631bfea17b011fc2c3"
---

A test that feeds a dependency's deadline/cancellation error through a fake pins only the error translation, not the derivation. In get-out PR #150 (spec 009), semantic_search's 30s query-embed budget lived in a single context.WithTimeout line; removing it passed the entire suite because the fake embedder ignored its context argument — the mapping test (fake.err = context.DeadlineExceeded) satisfied the error-table row without the budget ever running. Fix pattern: give the test double context observability — record the received ctx and assert Deadline() is present and bounded, or block on <-ctx.Done() under a canceled parent — pinning the mitigation without waiting on real time. Generalizes the repo's seam discipline (Client.sleep, HeartbeatInterval): every timing or context contract needs an assertion surface on the test double, or it holds only by construction.
