---
tag: cli-testing
author: jay-flowers
category: pattern
created_at: 2026-12-23T19:29:16Z
identity: cli-testing-20261223T192916-jay-flowers
tier: draft
as_of: "get-out@1172c1be3980a0efcae4a563282e70a5fe74cc13"
---

To assert that CLI config validation fails before any side-effectful wiring, inject a wire function whose body calls t.Error and returns a stub value — the test then fails loudly if the code under test ever reaches the wiring step. Combined with errors.As on *ExitError for the exit code and a substring check naming the offending value, this pins requirements of the form "exits N before any <side effect>" without integration machinery (see TestCollectRun_InvalidCollectSinceExitsConfig pinning collect-since FR-002).
