---
tag: testability
author: jay-flowers
category: pattern
created_at: 2026-12-10T19:18:39Z
identity: testability-20261210T191839-jay-flowers
tier: draft
as_of: "get-out@1a82089125af4d4ff090ff4038ac4be47bc394a1"
---

Extracting a pure helper like formatSlackCookies(cookies []*network.Cookie) (dValue, header string, err error) from chromedp-bound extraction lets table-driven tests cover domain filtering, URL-decode with fallback, join order, and exact missing-d error without mocking CDP — the Enterprise Grid fix was untestable until decomposed.
