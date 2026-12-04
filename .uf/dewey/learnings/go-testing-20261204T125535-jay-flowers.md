---
tag: go-testing
author: jay-flowers
category: pattern
created_at: 2026-12-04T12:55:35Z
identity: go-testing-20261204T125535-jay-flowers
tier: draft
as_of: "get-out@8ac55701166182da129c66fd02227ab1b198f22e"
---

Exit-code contracts for CLI commands need a dedicated regression test at the command-runner (RunE) level for every documented mode, not only at the extracted core-function level. A core function with no error return (e.g. statusCore(w io.Writer) in get-out's Phase 0 status) cannot catch a runner that starts returning errors; the runner-level test must be table-driven over the fixture states the spec enumerates (healthy config dir, missing/unreadable config dir) so each exit-status scenario has its own failing-test vector. Observed in get-out PR #39: TestRunStatus_ExitsZero claimed degraded-mode coverage but only exercised the healthy path, leaving DR-FR-009 Scenario 3's exit-0-or-2 contract unguarded.
