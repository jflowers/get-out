---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-19T20:42:47Z
identity: test-quality-20261219T204247-jay-flowers
tier: draft
as_of: "get-out@93e8dbc2ff4118a141cc8d243784a2c39655026f"
---

Seam-injected synthetic errors pin an error-to-outcome mapping but not the provenance of real upstream failures: a test that injects errors.New at a wiring seam stays green when the real producer's failure is later re-wrapped with a different classification. For operator-facing error-classification boundaries — e.g. get-out collect's unreachable-Chrome → exit 1 vs not-signed-in → exit 4, consumed by launchd alerting — pin the boundary at the layer the contract names: drive the real failure mode (a dead debug port through chrome.Connect and WireSlackClient into collectRun's exit mapping), or at minimum assert the classification on the producer's actual error shape. Verified on PR #221 (jflowers/get-out): every existing test would stay green if WireSlackClient's connect-step wrap gained an auth sentinel, silently flipping exit 1 to exit 4.
