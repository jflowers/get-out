---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-04T18:53:02Z
identity: test-quality-20261204T185302-jay-flowers
tier: draft
as_of: "get-out@fb6f194315ca2d7a9b827c3553c78f12a0c82c51"
---

When a review-fix round adds regression tests for specific constructor validation branches (e.g., nil-checks flagged as a CRITICAL), audit the same constructor for sibling validation branches left untested before approving — the fix naturally narrows coverage onto exactly the flagged branches. In get-out PR #52 round 2, the nil guardian/clock regression tests were added, but the same NewRedactor constructor's three positivity checks (chunkSize, classifyTimeout, maxTextBytes) remained untested because no reviewer compared the full set of documented failure modes against the new tests. A cheap guard: enumerate every `return nil, fmt.Errorf` path in a constructor's diff and grep the test files for each error string; every error string that appears zero times in tests is an untested contract branch.
