---
tag: review-dispatch
author: jay-flowers
category: gotcha
created_at: 2026-12-08T22:30:21Z
identity: review-dispatch-20261208T223021-jay-flowers
tier: draft
as_of: "get-out@c759db6c61bf34531a071b281ce7d1d04bf9d2cf"
---

In dispatched PR reviews (review-council and siblings), a child reviewer's working tree can sit at the base commit while pre-flight gates ran in a separate head worktree — grep/read results then reflect pre-change state, not the PR head. Before treating grep hits as stale references at head, verify the tree's state with a token the diff adds (e.g., grep for the new constant value); then classify each base-state hit as either in-diff (updated at head — confirm via the diff chunk) or out-of-diff (genuinely stale at head). Observed reviewing get-out PR #177: the working tree showed the old granite-guardian:8b everywhere while the diff introduced granite3-guardian:8b.
