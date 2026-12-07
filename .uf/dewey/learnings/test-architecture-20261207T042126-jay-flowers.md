---
tag: test-architecture
author: jay-flowers
category: pattern
created_at: 2026-12-07T04:21:26Z
identity: test-architecture-20261207T042126-jay-flowers
tier: draft
as_of: "get-out@26598e6180f3d693a5b4c5145a49fd5ea9002706"
---

CLI wiring hops need durable-effect regression tests, not just seam tests. In get-out's ingest-server-paths change (issue #148), every resolution-seam test (resolveIngestPaths, convergence tests) passed while a one-line RunE regression (Options.ArchiveRoot: flags.archiveRoot — the inert cobra flag default) would still have reintroduced the bug, because seams bypass RunE's opts construction. The fix pattern (TestIngestCmd_WritesToServerDataDir): run the command settings-driven with NO flags, drive one real record through the full stack (POST /ingest), assert the durable effect lands under the settings-derived root with exact byte content, and add a negative check that the inert flag-default root (computed via the same defaultConfigDir() the command binds, under a redirected HOME) received nothing. Carry the inert flag value explicitly as a decoy in seam tests too — under an open consultation gate it must never masquerade as the explicit layer.
