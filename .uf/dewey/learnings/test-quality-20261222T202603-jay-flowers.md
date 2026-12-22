---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-22T20:26:03Z
identity: test-quality-20261222T202603-jay-flowers
tier: draft
as_of: "get-out@3815ebdc4d4eaf1d286a8143ccd850932dd9a94d"
---

A regression test pinning "a late thread reply must not advance last_seen_ts" only bites when the fixture places the reply ABOVE the checkpoint: with the reply below it, the checkpoint cannot advance under either the correct or the buggy rule, so the pin is vacuous for the advancement bug. The checkpoint-excludes-replies fix (#253) protects two reply-fetch paths — the inline first-observation fetch and the latest_reply re-check gate — and each path needs its own above-checkpoint fixture. The re-check path's original test (TestCollect_LateReplyReCheck_NewerLatestReplyRefetchesAndEmitsOnlyNewReplies) deliberately placed its reply below the checkpoint, so the advancement rule stayed unpinned for that path until TestCollect_Checkpoint_RecheckedReplyDoesNotAdvance placed the reply above both the checkpoint and a mid-range channel message the next run must still collect. When auditing checkpoint-regression coverage, enumerate the fetch paths and check each pin's fixture actually crosses the boundary the bug would move.
