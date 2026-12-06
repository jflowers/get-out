---
tag: uf-unleash
author: jay-flowers
category: gotcha
created_at: 2026-12-06T03:00:23Z
identity: uf-unleash-20261206T030023-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
---

Delegating /uf.unleash implement tasks to cobalt-crush-dev child sessions on enmaas/rits/zai-org/glm-5-3 hit recurring child_empty_response failures (finish reason: length — the child burns its output budget on reasoning before writing anything): task 1.3 twice, 3.2 twice, 3.3 three times, 4.2a three times, 4.3a once. What worked, in order of preference: (1) zero-read embedding — extract the exact declarations the child needs (types, function signatures, via awk/grep) into the prompt and forbid reads; (2) split scope into implementation-only and tests-as-follow-up delegations; (3) the third retry often lands; (4) after 3 consecutive failures, have the orchestrator implement directly (same persona, same go convention pack) and verify via the phase gate, recording it as an environmental entry in the phase checkpoint inventory — precedent set on tasks 3.3 and 4.2a and subsequently accepted by the review council.
