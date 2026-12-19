---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-19T21:28:35Z
identity: test-quality-20261219T212835-jay-flowers
tier: draft
as_of: "get-out@0126c6139cb75b4e6e9051b9696733eae3479233"
---

A negative-path classification contract (exit-code routing, auth-vs-transport) tested only with synthetic errors injected through a seam proves the routing logic, not the provenance — the branch inside the wiring function that produces the classified error stays unexecuted. Pair the synthetic table with at least one test that drives the real dependency to its genuine failure (reserve a loopback port, release it, dial it) so classification origin is pinned end-to-end. In get-out PR #221 this pattern (TestCollectRun_WireConnectFailureFromRealDialExitsOne) closed the exit-1 gap, and the same technique extends further than it was applied: an httptest server answering /json/version plus /json/list with no Slack tabs hermetically drives the sibling attach-failure branch (ErrNoSlackTab → exit 4) that still has only synthetic coverage.
