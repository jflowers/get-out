---
tag: review-insight
author: jay-flowers
category: context
created_at: 2026-12-05T14:12:59Z
identity: review-insight-20261205T141259-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
evidence:
  - ".uf/artifacts/dispatch/4dbf809f-ad17-4515-8b8c-edc99ae40037.json"
  - "specs/007-get-out-collect-collect-redact-and-push/spec.md"
  - "internal/cli/collect.go"
  - "internal/cli/exitcodes.go"
---

get-out issue #25 (branch 007-get-out-collect-collect-redact-and-push, closed 2026-12-05) finished its six-session /uf.unleash run with the code-review council returning APPROVE WITH ADVISORIES: 6/6 reviewer runs successful, pre-flight 3/3 PASS, and 11 LOW advisories whose underlying fixes the prior child had already applied, with the spec Status line refreshed to the measured coverage (pkg/push 97.1%, pkg/tunnel 98.1%, internal/cli/collect.go 89.9% per-file). The advisory record names the durable follow-ups, none blocking: package-level flag/tunnel seams in internal/cli/collect.go (a CS-007/AP-003 deviation with the injected-options refactor tracked as the isolation-correct follow-up), substring-based transport-error classification in internal/cli/exitcodes.go (typed sentinels preferred), path-safety helpers duplicated across internal/cli and pkg/collector/pkg/config, the failing-redactor-factory exit-3 sub-path left unpinned, an unreachable loadPushConfig url.Parse defensive branch, a geteuid()==0 skip that hides the state-save-failure test under root, two unpinned pkg/push contract edges (negative MaxRetries, 400 non-retry request count), and the untested main.go os.Exit(exitCode) bridge. Spec review had sealed at iteration 4 with all 18 findings adjudicated: 5 accepted-limitation carry-forwards (dial-only SSH probe, 413-stall, foreign-listener negative scenario, line-coverage-only floors, the 006-spec Status edit) and 13 human-authorized apply-to-override conversions under decision 8cb9152a, each fix verified on disk with the full suite and vet green. The lean resume worked because detection trusts dispatch artifacts keyed to HEAD over checkpoint claims — the approving code artifact completed the step even though its checkpoint had never been recorded — and byte-comparing proposed lessons against existing .uf/dewey/learnings/ files prevented duplicate stores.
