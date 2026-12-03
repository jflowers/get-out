---
tag: uf-unleash-review-loop
author: jay-flowers
category: pattern
created_at: 2026-12-03T20:40:04Z
identity: uf-unleash-review-loop-20261203T204004-jay-flowers
tier: draft
as_of: "get-out@33db316019f59fb73dd907ee4591280b7105386d"
---

Pattern from the get-out #19 /uf.unleash run (2026-12-03): when a code-review council iteration returns REQUEST CHANGES, applying every finding in one commit, re-running the exact CI commands parsed from .github/workflows/ci.yml as the pre-flight soft gate, and re-dispatching the identical plan through dispatch_review_runs (fresh correlation_id per iteration, consolidate_dispatch with provenance pinned to the fixed head SHA) converged to APPROVE WITH ADVISORIES in exactly two iterations. Re-anchoring a mid-pipeline resume on get_progress and parse_tasks rather than on memory or compression summaries avoided redoing completed steps, and capture_review_diff against upstream/main automatically scoped the re-review diff to the feature branch's own commits. Storing the council's lesson proposals via dewey_store_learning immediately after consolidation kept the review insights durable and searchable.
