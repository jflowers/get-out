---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T11:12:37Z
identity: test-quality-20261205T111237-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
evidence:
  - "dewey:.uf/artifacts/dispatch/e691a4ca-dbcb-4b66-a2ab-3af5000313e5.json"
  - "dewey:internal/cli/collect_test.go"
---

When a success criterion enumerates a closed set of contract values (exit codes, error classes, status enums), hand-written per-class tests silently drop classes — and the dropped class is always the fallthrough that no other test pins. In get-out's 007 collect change, SC-006 enumerated all eight exit codes, tests asserted codes 2-7, and exit 1 (ExitUnexpected) was never asserted anywhere: the one test reaching the generic-error fallthrough (TestCollectRun_WireFailureFailsFastBeforeAnyRun) stopped at errors.Is() without checking the classification. This is the second occurrence of the same failure mode in this repo. Countermeasures: (a) derive the runner-level exit-code table by iterating the declared constant set and asserting each class has at least one row (a completeness meta-test over the enum), or (b) make the per-class test names mechanically enumerable from the spec (SC-006 → TestExitCode_N for every N) so a missing row is visible in the test list itself. Reviewer heuristic: grep for each enumerated constant's name across *_test.go; a constant that appears only in production code is an unpinned contract value.
