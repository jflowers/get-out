---
tag: go-testing
author: jay-flowers
category: gotcha
created_at: 2026-12-05T15:58:09Z
identity: go-testing-20261205T155809-jay-flowers
tier: draft
as_of: "get-out@4e36614931f551af1046742105225607b9ab8ea5"
---

Error-text-only assertions cannot observe retry-loop traversal. When an HTTP client contract distinguishes terminal failures (4xx, 413) from retried ones (5xx, network errors), asserting only the returned error string leaves the two behaviors indistinguishable: a regression that makes a 4xx retryable — or a degenerate retry count that performs zero attempts — passes the suite. Assert the test server's recorded request count alongside every error assertion (one request for terminal classes, MaxRetries+1 for exhausted retries), including for network-error paths where the count comes from a closure rather than the server. Pin the MaxRetries defaulting edge too: if only zero maps to the default, a negative value can silently produce a zero-attempt loop.
