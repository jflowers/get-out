---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-22T06:04:18Z
identity: test-quality-20261222T060418-jay-flowers
tier: draft
as_of: "get-out@59d346805b1b023f4d55ca1a6de291f168c7286c"
---

When a bug fix deletes a shared mechanism applied at several call sites, enumerate every site the mechanism touched and give each a discriminating regression test — a test whose fixture exercises only other sites, or whose inputs fall outside the mechanism's trigger condition, passes with the mechanism present and locks nothing. In PR #263 (checkpoint-excludes-replies, issue #253), the reply-folding bug manifested at two walkHistory fetch sites (the inline first-observed parent fetch and the latestReplyAdvanced-gated re-check), but the new regression test discriminated only the inline site; the pre-existing re-check tests placed every late reply below the checkpoint and so passed pre-fix. A boundary audit — \"for each deleted code path, what input reaches it?\" — closes the gap.
