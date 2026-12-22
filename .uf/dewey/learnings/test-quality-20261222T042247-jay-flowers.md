---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-22T04:22:47Z
identity: test-quality-20261222T042247-jay-flowers
tier: draft
as_of: "get-out@cad09d2240bd20beb159fa49ca796d251e8b30c2"
---

A fake that replays canned pages cannot verify that a resumed run requests the right window. pkg/collector/resume_test.go's windowedClient implements Slack's bounded-window semantics over a plain ts list — exclusive oldest and latest bounds, cursor-as-upper-bound, newest-first ordering, configurable pageSize and a failAfter counter — so tests assert the exact request bounds (calls[0].Oldest == newest_ts, calls[1].Latest == oldest_ts) and the exact emitted sequence, proving the resume asks for the correct remainder and never re-emits the saved range, not merely that it terminates.
