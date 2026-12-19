---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-19T21:28:36Z
identity: test-quality-20261219T212836-jay-flowers
tier: draft
as_of: "get-out@0126c6139cb75b4e6e9051b9696733eae3479233"
---

A hermetic protocol stand-in that records every received frame proves what was sent, not what wasn't. When the safety contract is an absence — never send Target.closeTarget, never open about:blank tabs — the recorded frame log must be turned into a negative assertion after every lifecycle path (Close, cancellation, server-side disconnect); otherwise the guarantee rests on code inspection and a regression that emits the forbidden frame passes the whole suite. In get-out's transport_cdp_test.go, cdpFrameLog already captures every CDP frame the executor sends, yet only the success subtest reads it, so FR-005's no-close-target guarantee has no automated pin.
