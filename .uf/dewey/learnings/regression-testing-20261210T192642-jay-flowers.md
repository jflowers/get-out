---
tag: regression-testing
author: jay-flowers
category: gotcha
created_at: 2026-12-10T19:26:42Z
identity: regression-testing-20261210T192642-jay-flowers
tier: draft
as_of: "get-out@1a82089125af4d4ff090ff4038ac4be47bc394a1"
---

When a transport-contract change swaps implicit formatting for as-is forwarding (e.g., removing a "d=" prefix from a Cookie header), reshaping the existing test fixture so old assertions stay green provides zero regression protection: a single-pair fixture that already carries the prefix (e.g. "d=test-cookie") is the one input under which the old prefixing and the new as-is forwarding emit identical wire bytes, so a wholesale revert of the fix keeps the suite green while re-breaking the bug. Lock such changes with a wire-level test on the input that DISTINGUISHES the two implementations — a multi-pair header ("d=v1; b=v2; d-s=a%20b") asserted verbatim via r.Header.Get("Cookie") against httptest — which fails under the old implementation regardless of fixture churn (TC-006, go TC-009). Symptom to watch for in review: a bug-fix PR whose only test changes are fixture string edits with unchanged assertion strings.
