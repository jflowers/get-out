---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-10T18:56:18Z
identity: test-quality-20261210T185618-jay-flowers
tier: draft
as_of: "get-out@e67d46dda2b28e65b3511a648dcbf756d112b221"
---

When a behavior change alters how a wire value is constructed, reshaping the test fixture so existing assertions keep producing the same expected value strips the suite of its ability to discriminate old from new behavior. In get-out PR #197, NewBrowserClient's cookie semantics changed from prepend-'d=' to send-verbatim, and the shared fixture changed "test-cookie" to "d=test-cookie": both the old and new implementations emit Cookie: "d=test-cookie", so every assertion passes before AND after the fix. Anchor regression assertions to a value only the NEW contract produces — e.g. a multi-pair header "d=v1; b=v2" — so any drift (re-prefixing, re-encoding, pair-dropping) fails a test.
