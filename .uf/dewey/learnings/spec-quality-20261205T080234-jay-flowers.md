---
tag: spec-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T08:02:34Z
identity: spec-quality-20261205T080234-jay-flowers
tier: draft
as_of: "jflowers/get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
evidence:
  - "dewey:.uf/artifacts/dispatch/915a9f0c-c88c-4071-bbcf-88b4380febeb.json"
  - "dewey:specs/007-get-out-collect-collect-redact-and-push/data-model.md"
  - "dewey:specs/007-get-out-collect-collect-redact-and-push/contracts/push.md"
---

When a spec suite is reconciled mid-review to a different granularity (get-out 007's M1 batch-of-1 POSTs), the reconciliation must be propagated to every artifact that states the old semantics — FRs, contracts, task test-case lists, and edge cases. In 007 the note landed in research.md §2/§3 and data-model §4 but not in contracts/push.md ('advance state for accepted records'), the per-record-rejection edge case, FR-004/FR-005's batch scope, or T002/T005's test-case lists — leaving the ack-gating and fail-closed invariants with contradictory assertions across artifacts, unwritable as tests from the suite alone. Reviewer practice: when a reconciliation/marker note appears in one artifact, grep every sibling artifact for the old granularity's vocabulary ('batch', 'advance state for accepted', buffer sizes) and check each task's enumerated test cases against the reconciled semantics.
