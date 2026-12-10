---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-10T19:18:41Z
identity: test-coverage-20261210T191841-jay-flowers
tier: draft
as_of: "get-out@1a82089125af4d4ff090ff4038ac4be47bc394a1"
---

In get-out, struct-presence tests like TestSlackCredentials_Fields (pkg/chrome/chrome_test.go:156) — assign a literal to a struct field, then assert the field equals the same literal — cannot fail against any wrong implementation and give false assurance of coverage. When a change adds or grows a contract function coupled to chromedp/CDP (extractSlackCookies, spec FR-001/FR-005: slack.com domain filter, %3D URL-decode with raw-value fallback, name=value; name=value header join, exact "no 'd' cookie found for slack.com" error), extract the pure logic into a helper that takes []*network.Cookie and table-drive it, so the test fails when the contract is reverted or re-broken. A function already tracked as untested must not ship a rename plus a larger contract without closing the gap: pass-ci-quality-gates task 5.5 has flagged the predecessor extractSlackCookie (CRAP 30) since before the Enterprise Grid change, and bug-fix PRs closing a user-facing issue (#196, Enterprise Grid 403) must carry their regression test in the same change per TC-006.
