---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-05T09:06:23Z
identity: test-quality-20261205T090623-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
---

Ordering-test tie gotcha (get-out PR #84, pkg/store FTS5 search): every search-ordering scenario used fixtures whose two matches deliberately tie on bm25 — the test's own GoDoc documents the tie — so all ordering assertions exercised only the ts DESC tie-break, and dropping or inverting ORDER BY bm25 would have passed the suite. When a query sorts on a primary key with tie-breaks, at least one test scenario must differentiate the primary key (e.g., different term frequency or body length) and assert the primary ordering directly, ideally against a ts order that would rank the winner differently.
