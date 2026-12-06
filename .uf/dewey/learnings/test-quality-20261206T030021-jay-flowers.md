---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-06T03:00:21Z
identity: test-quality-20261206T030021-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
evidence:
  - "internal/cli/ingest_test.go"
  - ".uf/artifacts/dispatch/d4effb74-2578-40fa-8fed-5d8d7b8ed2c0.json"
---

Code review of get-out's build pipeline (council iteration 1, correlation b184e47c-a208-4d5b-bdc5-217d1d613995) returned 13 findings including 1 HIGH; a single delegated fix loop cleared all of them and iteration 2 (correlation d4effb74-2578-40fa-8fed-5d8d7b8ed2c0, 6/6 reviewers successful, preflight PASS 9/9) consolidated to APPROVE WITH ADVISORIES. The surviving LOW advisory is a reusable test smell: TestWireIngestBuildTrigger_FiresRealBuild (internal/cli/ingest_test.go) captures stderrBuf as the opts.Stderr seam but never asserts on it — a captured dependency that is never asserted gives false confidence that the wiring under test actually works. When injecting a buffer to observe a side channel, always assert its content on the exercised path; when reviewing tests, look specifically for captured seams without assertions.
