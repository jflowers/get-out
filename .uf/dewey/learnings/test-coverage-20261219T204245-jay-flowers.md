---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-19T20:42:45Z
identity: test-coverage-20261219T204245-jay-flowers
tier: draft
as_of: "get-out@93e8dbc2ff4118a141cc8d243784a2c39655026f"
---

A testability seam can invert coverage: the seam's consumer becomes fully hermetically testable while the production implementation of the seam ends up as the only code the race detector never sees. When a design justifies a narrow interface for testability (e.g. pkg/chrome's TabExecutor), grep the production implementation's constructor callsites (dialPageTarget) and confirm at least one test executes the real implementation — especially when the implementation grew beyond the design's description (design.md described cdpTabExecutor via chromedp.Run; the shipped cdpConnExecutor hand-rolls JSON-RPC over chromedp.Conn with a cancellation-watcher goroutine and reply-ID matching). Otherwise CI's `go test -race` passes while observing none of the new goroutines, and the riskiest concurrency code ships with zero regression protection.
