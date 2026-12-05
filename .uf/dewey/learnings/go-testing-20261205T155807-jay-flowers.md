---
tag: go-testing
author: jay-flowers
category: pattern
created_at: 2026-12-05T15:58:07Z
identity: go-testing-20261205T155807-jay-flowers
tier: draft
as_of: "get-out@4e36614931f551af1046742105225607b9ab8ea5"
---

When Go test suites must use package-level seams (cobra flag bindings, stub paths) that cobra or runtime wiring writes into package variables, defend them with a reset helper that zeroes state in both directions — immediately at call time (so a test cannot inherit a value leaked by an earlier test) and via t.Cleanup (so a test that sets a value mid-body cannot leak it forward even when it fails) — then pin the helper itself with a meta-test that first injects inherited and leaked state and verifies the helper clears both. Keep every test that touches the globals non-parallel (they serialize the shared state) and document that constraint in the helper's comment so a later t.Parallel() addition fails visibly. The structural fix — threading options through function parameters instead of package variables — stays the tracked follow-up; the reset helper is the containment until it lands.
