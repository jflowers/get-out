---
tag: 006-ingest-append-only-receiver
author: jay-flowers
category: gotcha
created_at: 2026-12-05T02:48:53Z
identity: 006-ingest-append-only-receiver-20261205T024853-jay-flowers
tier: draft
as_of: "get-out@3d8b755faebc0b7f0d4cd40ffb57071da03cf58c"
---

Storm-interrupted agent sessions leave half-applied refactors in the working tree, and the git index is the tell: after a context-thrash abort on 006-ingest-append-only-receiver, pkg/ingest/concurrency_test.go showed AM status (staged add plus unstaged edit), and the unstaged edit was a partial conversion of postFixture from a t.Fatalf form to an error-returning form — it referenced a validFixtureRecord helper that did not exist yet and left callers on the old signature, breaking go vet and the test build. The right recovery is to complete the refactor in the direction the working-tree diff already establishes (its new doc comment stated the intent: FailNow must run only on the test goroutine) rather than reverting to the staged version, then verify with the exact CI commands (go vet ./... and go test -race -count=1 ./...). Caveat the fix surfaced in review: converting one test file's goroutine call sites can miss identical t-carrying call sites in sibling test files of the same package (append_test.go still had one), so grep the whole package for the t-carrying helper inside goroutine bodies after introducing a t-free form.
