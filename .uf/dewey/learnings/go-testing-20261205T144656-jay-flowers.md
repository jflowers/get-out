---
tag: go-testing
author: jay-flowers
category: pattern
created_at: 2026-12-05T14:46:56Z
identity: go-testing-20261205T144656-jay-flowers
tier: draft
as_of: "get-out@4e36614931f551af1046742105225607b9ab8ea5"
---

Replace sleep-based test synchronization with state-proving polls, and report poll failures with t.Errorf (not t.Fatalf) when the poll may run off the test goroutine. get-out PR #86's E2E helpers are the template: waitForDial polls until a TCP dial succeeds; waitForRefused polls until a dial fails — proof the listener is genuinely closed, which a fixed sleep cannot establish because it races the listener's shutdown drain; waitForSpawned polls an exec seam until the spawn fired (a sleep-then-listen could start the listener before Ensure's first probe and flip the test onto the wrong path). The tunnel tests document why t.Errorf: Fatalf calls runtime.Goexit, which terminates the wrong goroutine when invoked from a server or helper goroutine; callers on the test goroutine treat a false return as fatal. Bounded deadline + tiny sleep + loud named failure beats any fixed delay for both determinism and debuggability.
