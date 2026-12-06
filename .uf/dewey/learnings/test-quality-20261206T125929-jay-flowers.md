---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-06T12:59:29Z
identity: test-quality-20261206T125929-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
---

Cross-vector indistinguishability testing for authorization gates: for every tool or argument vector that can reach gated data, assert the disallowed-response is byte-identical to the missing-resource response (marshal both and compare the JSON, plus pin the stable empty/not-found envelope), and pair every vector with a control view (full allowlist or sibling profile) that proves the hidden data exists — so each zero-row assertion pins the gate, not an absent fixture. Vectors worth covering: direct ID, cross-record dereference (a gated record's thread_ts aimed at an allowlisted conversation), unfiltered search hits, enumeration, and lookups of records whose only membership is gated. Applied in get-out PR #140 (pkg/mcpserver/profiles_test.go) to prove issue #31's "disallowed conversation cannot be reached through any tool" criterion.
