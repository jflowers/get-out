---
tag: test-coverage
author: jay-flowers
category: pattern
created_at: 2026-12-05T15:53:51Z
identity: test-coverage-20261205T155351-jay-flowers
tier: draft
as_of: "get-out@4e36614931f551af1046742105225607b9ab8ea5"
---

When a spec names exact timeout bounds as MUST-level contract (e.g. FR-008 "Chrome 2s / Slack 5s / token 5s / Ollama 5s / SSH 2s / ingest 2s"), each injectable seam that carries the bound — a dialFunc(network, addr, timeout) parameter, a default http.Client's Timeout, a context deadline — needs at least one fake or assertion that pins the value; the seam exists precisely to make the bound observable. In the 007-v2-cli-roles review every dial fake ignored the timeout parameter and the httpGetter interface hid the client Timeout, so a regression to an unbounded or inflated dial would have shipped green while counts, diagnostics, and secret-leak sentinels were all exhaustively pinned. One assertion per seam (timeout == 2*time.Second in a recording fake, a (*http.Client).Timeout type-assertion on the production default, a ctx.Deadline() check in one fake) closes the gap cheaply.
