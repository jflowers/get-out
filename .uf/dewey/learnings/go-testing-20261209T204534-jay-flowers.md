---
tag: go-testing
author: jay-flowers
category: pattern
created_at: 2026-12-09T20:45:34Z
identity: go-testing-20261209T204534-jay-flowers
tier: draft
as_of: "get-out@10f37b30f4a6a4b12b35922f45490531ff3ae0fd"
---

Retiring a production code path by moving it into a _test.go file yields two independent enforcement layers: (1) the compiler — production code referencing a symbol defined only in a test file fails `go build` since test files are excluded from the production build; and (2) a source-scan guard test (e.g., TestRawTreeEmitter_NotInProductionSources in internal/cli) that glob-scans non-test *.go files for the retired identifiers, failing when someone re-introduces the type into a production file. The second layer catches the case the first cannot: a full re-implementation moved back into production source. This is the pattern collect-push-required FR-003 used to remove get-out's unredacted local raw-tree emit path while keeping the emitter available as a deterministic test fixture.
