---
tag: testing-patterns
author: jay-flowers
category: pattern
created_at: 2026-12-05T02:47:56Z
identity: testing-patterns-20261205T024756-jay-flowers
tier: draft
as_of: "get-out@3d8b755faebc0b7f0d4cd40ffb57071da03cf58c"
---

Split fixture builders into a t.Fatalf wrapper for the test goroutine and an error-returning core for concurrency tests. The repo's validRecord(t, ts)→(rec,wire) thinly wraps validFixtureRecord(ts)→(rec,wire,err) so goroutines call the err-returning variant and report via t.Errorf, avoiding FailNow-from-non-test-goroutine contract violations. PostFixture follows the same pattern returning (accepted,duplicate,rejected,err). Enables -race -count=1 parallel append/dedup-race tests without Goexit side effects.
