---
tag: filesystem-testing
author: jay-flowers
category: gotcha
created_at: 2026-12-06T12:59:32Z
identity: filesystem-testing-20261206T125932-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
---

Testing owner-only (0600) permission gates on config files: write fixtures with an explicit 0o600 mode — umask can only clear permission bits, never set them, so the explicit mode survives file creation under any umask and the fixture deterministically passes the gate. Invalid-mode cases (0644/0640/0604/0666) chmod after writing and work even when the test runs as root, because the gate checks mode bits rather than actual read access — unlike read-denial tests, which must skip as root since root bypasses mode bits.
