---
tag: go-testing
author: jay-flowers
category: pattern
created_at: 2026-12-05T03:05:49Z
identity: go-testing-20261205T030549-jay-flowers
tier: draft
as_of: "jflowers/get-out@c23a13515b0ff9b82496c2c6f4a1ece3b78774a8"
evidence:
  - "dewey:.uf/artifacts/dispatch/61434d01-f338-4af5-9dfa-230f692415e4.json"
  - "dewey:pkg/collector/collector_test.go#TestCollect_RateLimit_RepliesBurst_PacesThroughSharedLimiter_NoOpVsRealPacing"
  - "dewey:pkg/collector/collector_test.go#TestCollect_RateLimit_Transient429OnHistoryPage_BacksOffRetriesSamePageAndCompletes"
---

Differential timing assertions for rate-limiter tests in Go: assert lower bounds on paced waits (gap >= tier interval minus a small tolerance — load only widens them, so they hold under CI contention) and prove pacing with a cross-run differential (max unpaced gap < min paced gap), never with an absolute wall-clock upper bound on unpaced round-trips — a fixed "<500ms" budget on localhost HTTP flakes the moment a CI runner stalls. Applied in get-out 006-collector-incremental-streaming, TestCollect_RateLimit_RepliesBurst_PacesThroughSharedLimiter_NoOpVsRealPacing (pkg/collector/collector_test.go:2436-2451): the paced lower bound and the differential are load-safe; only the redundant absolute no-op bound is fragile. Confirmed by review iteration 1 (finding: the absolute bound flakes on CI runner stalls) and fixed by dropping it while keeping the differential.
