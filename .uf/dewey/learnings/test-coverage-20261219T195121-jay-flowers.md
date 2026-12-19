---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-19T19:51:21Z
identity: test-coverage-20261219T195121-jay-flowers
tier: draft
as_of: "get-out@475fa8bf24952c4bfd0ce46d5625bd7d5b1d0e56"
---

A test seam interface (e.g. TabExecutor in get-out's pkg/chrome/transport.go) makes the component above it hermetically testable, but every test that injects a fake leaves the production implementation below the seam with zero coverage. In PR #221 (chrome-tab-slack-transport), ~120 lines of concurrency-heavy cdpConnExecutor — the ctx-watcher goroutine that closes the socket to unblock chromedp.Conn.Read, the reply-ID matching loop, double-close protection — shipped with no test executing it; only hand verification (task 1.2) covered it. When a seam exists to fake out I/O, add at least one test that runs the real implementation against a hermetic stand-in for the I/O (e.g. a minimal WebSocket CDP server via the already-available gorilla/websocket), or the seam tests everything except the code that runs in production.
