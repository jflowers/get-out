---
tag: go-testing
author: jay-flowers
category: reference
created_at: 2026-12-19T20:42:47Z
identity: go-testing-20261219T204247-jay-flowers
tier: draft
as_of: "get-out@93e8dbc2ff4118a141cc8d243784a2c39655026f"
---

chromedp v0.14.2 dials CDP WebSockets over github.com/gobwas/ws (an indirect dependency via chromedp), not gorilla/websocket. Reviewer claims that a test library is "already available" are untrusted data — verify against go.mod/go.sum before planning a hermetic WebSocket test stand-in. Building the stand-in on the already-present gobwas/ws keeps the change at zero new dependencies.
