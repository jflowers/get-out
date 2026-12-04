---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-04T22:45:04Z
identity: test-coverage-20261204T224504-jay-flowers
tier: draft
as_of: "get-out@ab8cf437fb70a8d2a60b39bfe8c62609f4e4a53b"
evidence:
  - "session:uf.unleash/opsx-config-cleanup-v2"
  - "dewey:internal/cli/selfservice.go"
---

Tests that feed a consumer only real loader results cannot pin single-source contracts or cover fallback branches. When a check must consume a passed structured result rather than re-reading the file (e.g. doctor's checkPlaintextSlackToken over LoadResult.UnknownKeys), add a synthetic-result case whose passed result diverges from disk (result names the key while the on-disk file omits it) so a re-reading regression fails loudly, plus a Warnings-without-UnknownKeys case to reach the forward-compat fallback branch. The test already constructs synthetic nil results, so this fits its established idiom.
