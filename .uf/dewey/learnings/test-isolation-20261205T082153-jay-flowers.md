---
tag: test-isolation
author: jay-flowers
category: gotcha
created_at: 2026-12-05T08:21:53Z
identity: test-isolation-20261205T082153-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
evidence:
  - "dewey:.uf/artifacts/dispatch/3c541486-aa1f-4eb1-8440-7c2fd729dfe3.json"
  - "dewey:specs/007-get-out-collect-collect-redact-and-push/plan.md"
  - "grep resetCollectFlags internal/ pkg/ → no matches (verified 2026-12-05)"
---

Spec/plan artifacts that assert implementation state in prose — e.g. a test-isolation mitigation described as "(landed with task T007)" — go stale the moment that task is reopened, and implementers who trust the prose skip adding the guardrail. Express mitigations as task-checkbox deliverables (so reopening the task reopens the mitigation) or re-verify "landed" claims against the tree before writing them. Observed in get-out spec 007: plan.md claimed a resetCollectFlags(t) helper invoked via t.Cleanup had landed with T007/T008, while no such helper existed anywhere in internal/cli and both tasks stood reopened with their flag tests undelivered — leaving documented package-level flag state (shared mutable test state) unmitigated exactly where the upcoming tests would write it.
