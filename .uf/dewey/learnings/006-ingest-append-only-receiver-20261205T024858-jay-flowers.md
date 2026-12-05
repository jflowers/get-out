---
tag: 006-ingest-append-only-receiver
author: jay-flowers
category: gotcha
created_at: 2026-12-05T02:48:58Z
identity: 006-ingest-append-only-receiver-20261205T024858-jay-flowers
tier: draft
as_of: "get-out@3d8b755faebc0b7f0d4cd40ffb57071da03cf58c"
---

Resuming /uf.unleash after a context-thrash storm works entirely from durable state — get_progress (completed_steps, phase verdicts), uf_unleash_detect_resume (artifact-authoritative step statuses), the branch gate, and the human-decision record re-anchored the pipeline with only code review, retrospective, and demo remaining; the compression summary was never trusted. Two machinery notes from that resume: first, relay_spec_review_gate mechanically re-surfaces the sealed APPROVE WITH ADVISORIES spec-review verdict (canonical ESCALATED) even when a covering human decision is already recorded — an orchestrator-level consent decision that explicitly covers "later relay_spec_review_gate outputs that mechanically re-surface the same AWA iteration-3 verdict (same correlation id)" resolves it without re-asking the human; second, the checkpoint machinery's declared step set may not include step names the command template references (code-review-preflight was rejected with undeclared_step/SYNTH-003), in which case asking through the question tool and skipping the moot bookkeeping record — with the decision recorded via record_human_decision for the audit trail — is the clean path, since no gate is being overridden when the underlying check genuinely passes.
