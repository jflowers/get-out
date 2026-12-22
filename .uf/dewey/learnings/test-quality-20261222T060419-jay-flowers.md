---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-22T06:04:19Z
identity: test-quality-20261222T060419-jay-flowers
tier: draft
as_of: "get-out@59d346805b1b023f4d55ca1a6de291f168c7286c"
---

To pin an ordering MUST of the form \"X must happen before Y\", make the test fail DURING Y (e.g., a failingEmitter that errors mid-emission) rather than merely failing the run after Y — only then does the test prove X already held when Y started. PR #263's failingEmitter rewrites of the out-of-order drop tests fail during the disordered page's emission, so the range-removal precondition (checkpoint dropped before any of the page's records can be acked) must already be satisfied for the surviving writes to match.
