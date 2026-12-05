---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-05T13:56:57Z
identity: test-coverage-20261205T135657-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
---

When verifying task-completion claims that name test files, check the *filenames the task text predicts*, not just that the described behaviors exist somewhere in the tree. In get-out 007, a remediation pass corrected earlier falsified task marks (all previously-missing named tests now exist), yet T006 still names `collect_push_test.go` — a file that was never created — because the behaviors landed under collect_e2e_test.go/collect_exitcode_test.go/collect_flags_test.go. The claim's substance was true while its pointer was stale. Verification should end with a name-reconciliation pass: for every checked task naming a test file, confirm that exact path exists; likewise refresh recorded metrics (spec Status lines carrying coverage percentages) so the artifact numbers match the measured pre-flight values.
