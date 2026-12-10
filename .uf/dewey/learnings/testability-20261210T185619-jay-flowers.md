---
tag: testability
author: jay-flowers
category: pattern
created_at: 2026-12-10T18:56:19Z
identity: testability-20261210T185619-jay-flowers
tier: draft
as_of: "get-out@e67d46dda2b28e65b3511a648dcbf756d112b221"
---

Pure transformation logic embedded in CDP/chromedp-bound methods (filter, decode, format, required-field detection, sitting between chromedp.Run and the return statement) is effectively untestable in place. Extract it as a package-level function over the wire type — e.g. formatSlackCookies(cookies []*network.Cookie) (dValue, header string, err error) in pkg/chrome — and cover it with table-driven tests: join order, URL-decode of %3D-style values, decode-error fallback, domain filtering, exact missing-required error text, empty input. get-out carried this gap twice: openspec/changes/pass-ci-quality-gates left task 5.5 ("Add tests for extractSlackCookie") unchecked, and the Enterprise Grid all-cookies rewrite (#196) widened the same function still without tests.
