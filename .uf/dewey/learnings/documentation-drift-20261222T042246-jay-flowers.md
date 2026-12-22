---
tag: documentation-drift
author: jay-flowers
category: gotcha
created_at: 2026-12-22T04:22:46Z
identity: documentation-drift-20261222T042246-jay-flowers
tier: draft
as_of: "get-out@cad09d2240bd20beb159fa49ca796d251e8b30c2"
---

When a PR edits a stale documentation paragraph, review the entire entry the edit lands in, not just the added sentences. PR #254 accurately added checkpoint-save sentences to man/get-out.1's collect entry but carried forward, on a modified line, the pre-FR-015 claim "Exit code 0 on success or partial success; non-zero only when the scope is missing, the state file is corrupt, or every conversation failed" — contradicting the stable exit codes (partial=7, auth=4) and the PR's own FR-005 auth-abort behavior. Text carried onto a modified line is reviewable even when the wrong claim predates the change; refreshing an entry is the moment to reconcile the rest of it.
