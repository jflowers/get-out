---
tag: uf-unleash
author: jay-flowers
category: pattern
created_at: 2026-12-06T06:19:36Z
identity: uf-unleash-20261206T061936-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
---

When a uf_delegate_command child aborts with a retryable context_thrash error (3 consecutive compactions, no substantive progress), the child often completed its file work before thrashing on verification/reporting — the aborted run on jflowers/get-out opsx/pkg-mcpserver-get-out-serve-read-only-mc (2026-12-06, task 5.1) had fully written internal/cli/serve.go, serve_test.go, and the Presenter threading. Recovery pattern: inspect the working tree (git status, build, targeted package tests, read the new files), then re-delegate the SAME task as a tight verify-and-complete prompt stating exactly what already exists and passing, instructing audit-against-contract plus full CI parity with no rewrite. The re-delegation verified with zero code changes needed. Do not restart the task from scratch and do not discard in-flight work on a storm abort.
