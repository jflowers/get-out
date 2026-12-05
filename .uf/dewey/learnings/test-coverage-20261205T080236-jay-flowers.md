---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-05T08:02:36Z
identity: test-coverage-20261205T080236-jay-flowers
tier: draft
as_of: "jflowers/get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
evidence:
  - "dewey:.uf/artifacts/dispatch/915a9f0c-c88c-4071-bbcf-88b4380febeb.json"
  - "dewey:specs/007-get-out-collect-collect-redact-and-push/tasks.md"
---

A checked validation task in a retrospectively-authored spec is itself a testable claim. get-out 007's tasks.md had T015 checked ('final validation ... ensure >=80% for pkg/push/pkg/tunnel') while both packages contained zero test files, and T013 checked with its named test file (collect_exitcode_test.go) nonexistent and no classifier-to-exit-6 case anywhere — both marks falsifiable by a one-line glob or grep. When a spec header says 'Status: Implemented — in review', verify completion-checkbox claims against the tree before treating the traceability matrix as evidence: confirm each task's named test files exist and each named test function is present. Honest gap-tracking in a matrix does not compensate for completion marks that contradict it.
