---
tag: go-testing
author: jay-flowers
category: pattern
created_at: 2026-12-09T21:34:04Z
identity: go-testing-20261209T213404-jay-flowers
tier: draft
as_of: "get-out@6b6d0224a3ff69c4866f6d0efffd6eea8ce2b8b6"
---

Requirement clauses with two directions need each direction pinned by its own assertion; scenario-matched tests cover only what the Given/When/Then spells out. Seen reviewing get-out PR #188 (collect-push-required): FR-004 says the test seam is "nil in production and set only from _test.go files", and resetCollectFlags did reset the new collectEmitterOverride seam in both directions — but the reset-contract test that pins every other seam variable against silent removal was not extended, so deleting a reset line would go undetected and turn later refusal tests order-dependent. FR-002 says a refused run leaves the directory "without a collector-state.json it did not already have", and the refusal rows asserted only the no-new-file half, not pre-existing-state byte-equality. When implementing tests from scenarios, enumerate the halves of each MUST sentence and give the untested half either an explicit assertion or an explicit accepted-gap note.
