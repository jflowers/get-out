---
tag: acceptance-criteria
author: jay-flowers
category: pattern
created_at: 2026-12-05T08:21:59Z
identity: acceptance-criteria-20261205T082159-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
evidence:
  - "dewey:.uf/artifacts/dispatch/3c541486-aa1f-4eb1-8440-7c2fd729dfe3.json"
  - "dewey:specs/007-get-out-collect-collect-redact-and-push/spec.md"
  - "learning/go-testing-20261204T125535-jay-flowers"
---

An exit-code success criterion that says "each exit-code class is exercised by a dedicated test" and then lists a subset of the FR contract's codes silently narrows the contract: implementers build to the success-criterion list, not the FR table, so the unlisted classes — and any precedence-ordering rule — end up unguarded at the gate. Enumerate every code in the success criterion itself, or make the criterion explicitly defer to the traceability matrix as the authoritative list, and give precedence rules their own Given/When/Then scenario. Extends learning/go-testing-20261204T125535-jay-flowers (runner-level exit-code regression tests over every spec-enumerated mode); observed in get-out spec 007, where SC-006 enumerated 5 of FR-015's 8 codes and the precedence ordering had no acceptance scenario at all.
