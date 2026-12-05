---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T03:05:52Z
identity: test-quality-20261205T030552-jay-flowers
tier: draft
as_of: "jflowers/get-out@c23a13515b0ff9b82496c2c6f4a1ece3b78774a8"
evidence:
  - "dewey:.uf/artifacts/dispatch/f4aa6ef0-c2c2-45c5-b5ce-51d82bd2bae5.json"
  - "dewey:pkg/collector/collector_test.go#TestCollect_RateLimit_Transient429OnHistoryPage_BacksOffRetriesSamePageAndCompletes"
  - "dewey:pkg/collector/collector_test.go#TestCollect_RateLimit_RepliesBurst_PacesThroughSharedLimiter_NoOpVsRealPacing"
---

When a test double cannot stage the behavior under test — e.g., a fake API client returns injected errors but never performs backoff/retry — wire the real production client against a scripted httptest.Server instead of extending the fake, and say so in a comment naming what the fake cannot do. Assert at that layer only what that layer owns: the served Retry-After floor (not the exact backoff curve, which belongs to the client package's unit tests, noted in a scope comment) and byte-identical retry requests (forms[i].Encode() == forms[j].Encode()). Isolate the property under test with a tiny-interval limiter (5ms) so the Retry-After floor, not production Tier-3 pacing, is the timing observed; measure pacing separately with a differential design — one run on the production limiter, one on a NoOp limiter, same fixture — asserting a Tier-3 lower bound and that the slowest unpaced gap beats the quickest paced gap. Derive timing bounds from production constants (e.g., slackapi.DefaultTierIntervals()[endpoint]) rather than hardcoded copies so the test tracks production changes automatically. Seen in get-out 006-collector-incremental-streaming: TestCollect_RateLimit_Transient429OnHistoryPage_BacksOffRetriesSamePageAndCompletes and TestCollect_RateLimit_RepliesBurst_PacesThroughSharedLimiter_NoOpVsRealPacing (pkg/collector/collector_test.go).
