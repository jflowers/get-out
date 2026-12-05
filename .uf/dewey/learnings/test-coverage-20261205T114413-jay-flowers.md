---
tag: test-coverage
author: jay-flowers
category: pattern
created_at: 2026-12-05T11:44:13Z
identity: test-coverage-20261205T114413-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
evidence:
  - "dewey:.uf/artifacts/dispatch/d01d05fc-8378-4b10-be59-85cc55f625c9.json"
---

A review-iteration fix that changes derived configuration is only closed when a test pins the derived value, not the input. In get-out's 007 collect change, the FR-007 fix rewrote the push target to the tunnel's loopback URL inside loadPushConfig, but every E2E fixture already configured a loopback http ingestEndpoint — making the rewrite an identity function for all test inputs — so a regression reintroducing the direct-to-remote https bypass would pass the entire suite. When a fix lives in a derivation function, add a table-driven unit test over input shapes where the derivation is non-trivial (here: non-loopback https endpoint → loopback push target, default port, default sshTarget), because E2E fixtures that happen to match the derivation's output hide the regression the fix was meant to prevent.
