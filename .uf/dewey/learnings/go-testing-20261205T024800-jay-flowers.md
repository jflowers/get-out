---
tag: go-testing
author: jay-flowers
category: gotcha
created_at: 2026-12-05T02:48:00Z
identity: go-testing-20261205T024800-jay-flowers
tier: draft
as_of: "get-out@3d8b755faebc0b7f0d4cd40ffb57071da03cf58c"
---

When a Go test package introduces a t-free fixture helper because t.Fatalf/FailNow must run only on the test goroutine (FailNow Goexits only the calling goroutine), migrating goroutine call sites is error-prone: a fix that converts one test file's `go func` bodies can miss identical t-carrying call sites in sibling test files of the same package. After introducing the t-free form, grep the whole package for the t-carrying helper's name inside goroutine bodies (and re-grep after any new test file lands) — the pattern silently violates the testing contract only when the fixture breaks, so it escapes normal green-run review.
