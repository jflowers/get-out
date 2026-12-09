---
tag: review-process
author: jay-flowers
category: gotcha
created_at: 2026-12-09T21:34:01Z
identity: review-process-20261209T213401-jay-flowers
tier: draft
as_of: "get-out@6b6d0224a3ff69c4866f6d0efffd6eea8ce2b8b6"
---

When re-reviewing a PR after author replies, verify every prior-round finding against head-state content before re-raising it. In get-out PR #188 round 2 (collect-refuses-without-ingest-endpoint), one prior-round LOW was correctly disputed by the author: it quoted a test comment ("falls back to the raw-tree emitter") from the diff's pre-image, but the diff itself had replaced that comment — at head the comment already described the injected emitter seam. Diff pre-image text cannot be stale at head because the diff removed it; findings must pin to the + side of changed hunks or to lines the diff proves untouched, while on-disk reads from the review checkout (which may sit at the base SHA) must be reconciled against the diff before flagging anything as missed. Two other prior LOWs (AGENTS.md "Last updated" stamp, README launchd exit-3 note) did persist at head and were worth re-raising as advisories.
