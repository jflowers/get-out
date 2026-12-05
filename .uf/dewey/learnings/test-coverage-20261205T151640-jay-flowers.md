---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-05T15:16:40Z
identity: test-coverage-20261205T151640-jay-flowers
tier: draft
as_of: "get-out@bdf9d82acc64efc2c125476f086a237a76d4571e"
---

Extracting helpers out of an untestable TUI function (e.g. a huh form that cannot run headless under go test) is only half the fix for its coverage gap — the extracted helpers must get their own unit tests in the same change, or the extraction silently re-creates the gap one level down. In get-out 007-v2-cli-roles, initInteractive (Gaze CRAP 72, 0% coverage) was decomposed into promptRolePreselect, validateCollectorPromptValue/validateServerPromptValue, and collectorPromptFields/serverPromptFields specifically so the logic could be tested headlessly, but only initPromptError received a direct test; the pure five-branch promptRolePreselect and the seed chains duplicating the already-tested builder fallback chains shipped with zero coverage. Reliable pattern: when a refactor's stated rationale is testability, the diff's test additions must name every extracted helper, and any documented equivalence between extracted logic and an already-tested chain (prompt seeds == builder fallback values) gets a pinning test so drift fails a test instead of shipping a stale prompt.
