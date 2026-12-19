---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-19T20:42:44Z
identity: test-quality-20261219T204244-jay-flowers
tier: draft
as_of: "get-out@93e8dbc2ff4118a141cc8d243784a2c39655026f"
---

In pkg/chrome/transport.go, every TabTransport.RoundTrip guard that returns before the TabExecutor.Eval seam (nil request/URL, nil executor, 1 MiB request-body cap) shipped with zero test coverage while all seven tests exercised only post-guard paths. When a fake seam records invocation counts (fakeTabExecutor.evalCalls), each pre-seam guard branch needs a table-driven case asserting both the specific error text and zero seam invocations — otherwise deleting the guard passes the whole suite. Cap-style guards built on io.LimitReader(max+1) also need both-edge boundary cases (exactly max passes through to the seam, max+1 fails before it) to lock the off-by-one.
