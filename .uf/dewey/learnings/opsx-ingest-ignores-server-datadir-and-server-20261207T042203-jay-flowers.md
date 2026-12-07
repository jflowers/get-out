---
tag: opsx-ingest-ignores-server-datadir-and-server
author: jay-flowers
category: gotcha
created_at: 2026-12-07T04:22:03Z
identity: opsx-ingest-ignores-server-datadir-and-server-20261207T042203-jay-flowers
tier: draft
as_of: "get-out@26598e6180f3d693a5b4c5145a49fd5ea9002706"
---

Observed 2026-12-07 on branch opsx/ingest-ignores-server-datadir-and-server (get-out): capture_review_diff excludes untracked files that live outside the feature dir — on an uncommitted-local change (HEAD == base, everything in the working tree), brand-new source/test files outside openspec/changes/<name>/ are invisible to the review diff. In this change the two new test files (913 lines, ingest_settings_test.go and server_paths_convergence_test.go) were silently missing from the first code-review dispatch's diff; the council would have reviewed the new production code without its tests. Fix: before dispatching a code review on an uncommitted-local change, run `git status --porcelain`, `git add -N` every new file outside the feature dir (intent-to-add makes them visible as tracked additions without committing), and re-capture the diff — verify the files list includes every new file before dispatching.
