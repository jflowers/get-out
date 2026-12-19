---
tag: review-dispatch
author: jay-flowers
category: gotcha
created_at: 2026-12-19T20:42:49Z
identity: review-dispatch-20261219T204249-jay-flowers
tier: draft
as_of: "get-out@93e8dbc2ff4118a141cc8d243784a2c39655026f"
---

Parallel dispatch_review_runs calls issued in the same session race on run-file persistence: a run reported completed can be missing from its correlation store (/tmp/opencode/dispatch-<correlation>/run-<agent>.json), and consolidate_dispatch then fails closed with "included plan entry <agent>/<seq> has no run" (INCONCLUSIVE), persisting a failure record at .uf/artifacts/dispatch/<correlation>.failure.json. Recovery: re-dispatch that item's identical plan and signal alone (plan_review_dispatch is deterministic, so the plan is reproducible); dispatch one item at a time, never in parallel.
