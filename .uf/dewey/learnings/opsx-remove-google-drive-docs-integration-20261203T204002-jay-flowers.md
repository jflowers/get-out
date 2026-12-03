---
tag: opsx-remove-google-drive-docs-integration
author: jay-flowers
category: pattern
created_at: 2026-12-03T20:40:02Z
identity: opsx-remove-google-drive-docs-integration-20261203T204002-jay-flowers
tier: draft
as_of: "get-out@33db316019f59fb73dd907ee4591280b7105386d"
---

Review insight from the get-out Google Drive removal change (branch opsx/remove-google-drive-docs-integration, 2026-12-03, issue #19 under epic #18): the code-review council's first iteration on a large deletion surfaced 19 findings concentrated almost entirely in the seams a deletion leaves behind rather than in the deleted code itself — README/man-page/release-config references to removed commands, doctor remediation hints pointing at deleted binaries, a deprecated config field whose comment promised a migration warning that was never implemented, and contract-test comments that over-promised invariants the hermetic test setup never exercised. Fixing all 19 findings in a single commit and re-dispatching the full council (every included reviewer, not just the ones that reported findings) returned an approving verdict on iteration 2 with only LOW/MEDIUM advisory residuals. The reusable pattern for removal changes: budget review attention for the prose and hint surfaces adjacent to the deleted code — the Go compiler guarantees the code seams close, but nothing greps the documentation for you.
