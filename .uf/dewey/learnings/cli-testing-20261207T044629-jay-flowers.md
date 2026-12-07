---
tag: cli-testing
author: jay-flowers
category: gotcha
created_at: 2026-12-07T04:46:29Z
identity: cli-testing-20261207T044629-jay-flowers
tier: draft
as_of: "get-out@164b510a316b7b1d0c9e53631bfea17b011fc2c3"
---

Cobra flag-over-settings consultation gates need mixed-flag RunE tests, not just seam tests. When a command resolves several settings through per-flag Changed() gates (e.g. ingest's --archive-root and --addr each gating its own settings layer), seam-level tests pass the gate booleans directly and cannot see which Changed() flag the RunE actually feeds them. No-flag and both-flag end-to-end tests also cannot catch a gate mixup, because every gate is open (or closed) under both combinations. Only the single-flag positions — flag A explicit, flag B absent, settings carrying B's layer — make a contaminated gate observable; without them, a regression like Changed("A") || Changed("B") silently resolves the ungated setting from the inert cobra flag default instead of settings, reintroducing exactly the command-divergence bug the gates exist to fix.
