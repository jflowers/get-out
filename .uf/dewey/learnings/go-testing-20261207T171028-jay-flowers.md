---
tag: go-testing
author: jay-flowers
category: gotcha
created_at: 2026-12-07T17:10:28Z
identity: go-testing-20261207T171028-jay-flowers
tier: draft
as_of: "get-out@889ad9db24a25cdf656484cdacce991245355fc5"
---

A test fake that discards its context parameter (e.g. `func (f *fakeQueryEmbedder) Embed(_ context.Context, text string)`) leaves deadline-derivation and retry-budget wiring unpinned: a timeout-classification test that injects context.DeadlineExceeded through the fake still passes if the production context.WithTimeout derivation is deleted entirely, and a call-count assertion of "one attempt" still passes if the real client is constructed with retries enabled — the fake never observes either. When the contract under test includes a deadline or retry budget, record ctx (or ctx.Deadline()) in the fake and assert the derived budget in one healthy-path test, and pin client-construction wiring with a construction-level assertion; the swap-in fake sits above both. Observed in PR #150 (get-out, spec 009 FR-012): pkg/mcpserver/tools_semantic_test.go's fakeQueryEmbedder made the 30-second query-embed deadline and the serve path's WithEmbedRetries(0) construction invisible to every test (tracked as issue #156).
