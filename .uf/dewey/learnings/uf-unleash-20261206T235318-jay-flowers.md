---
tag: uf-unleash
author: jay-flowers
category: gotcha
created_at: 2026-12-06T23:53:18Z
identity: uf-unleash-20261206T235318-jay-flowers
tier: draft
as_of: "jflowers/get-out@ba0456169522db377753a0efdc094187dcf9fdb8"
---

In unattended /uf.unleash runs (branch opsx/update-readme-agents-md-and-constitution, 2026-12-06), when the spec-review loop's final iteration consolidates to APPROVE WITH ADVISORIES, the persisted canonical decision is ESCALATED and every implement / implement-phase-N checkpoint call rejects with escalated_advisory_unrelayed until the call carries a human_decision_ref naming a recorded decision covering the relayed advisory. Two operational facts: the covering reference must be supplied on EACH advancement-step checkpoint call (the hold does not lift globally after one covered call — omitting it on implement-phase-2 rejected the call until the decision_id was passed again), and the cleanest source is passing the proceed decision through uf_delegate_command's human_decisions on the first implement delegation, so the stamped decision_id both covers the wrapper's auto-checkpoint and can be cited on later phase checkpoints. When the question tool's automated decision engine defers with NO_SECOND_OPINION (low confidence, no gathered context), a simplified binary re-ask with a clear Recommended option gets a confident answer.
