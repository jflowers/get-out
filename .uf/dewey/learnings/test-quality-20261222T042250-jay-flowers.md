---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-22T04:22:50Z
identity: test-quality-20261222T042250-jay-flowers
tier: draft
as_of: "get-out@cad09d2240bd20beb159fa49ca796d251e8b30c2"
---

A convergence regression for checkpoint-resumption bugs is best driven as a bounded restart loop: N runs each failing after k fetches against one persistent in-memory store, asserting the union of emissions contains every message exactly once and the walk finishes within the bound. Without the fix each run restarts from scratch and the loop exhausts; with the fix the test also pins no-duplicate re-emission across resume boundaries in a single deterministic test.
