---
tag: uf-unleash
author: jay-flowers
category: context
created_at: 2026-12-06T06:19:39Z
identity: uf-unleash-20261206T061939-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
---

Resuming a /uf.unleash run whose spec-review gate holds an escalated advisory (APPROVE WITH ADVISORIES persisted as canonical decision ESCALATED): relay_spec_review_gate mechanically reports gate_paused: true even when a covering human decision is already recorded — the relay cannot see the human-decision record. The resolution path is exactly what the relay text says: the recorded decision (e.g. 4c6fec6d on jflowers/get-out opsx/pkg-mcpserver-get-out-serve-read-only-mc, 2026-12-06, confirming apply-5/accept-1 for iteration 3, correlation 298732f5) is cited via the checkpoint tool's human_decision_ref argument on every implement/implement-phase-N advancement checkpoint, after which advancement and per-task delegation auto-checkpoints succeed. The sealed iteration must never be re-dispatched to seek a different verdict; uf_unleash_detect_resume reporting spec_review incomplete is expected noise from the same mechanical view.
