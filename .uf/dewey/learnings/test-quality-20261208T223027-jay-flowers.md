---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-08T22:30:27Z
identity: test-quality-20261208T223027-jay-flowers
tier: draft
as_of: "get-out@c759db6c61bf34531a071b281ce7d1d04bf9d2cf"
---

A scripted fake server that structurally validates every incoming request against the protocol frame turns every subsequent behavioral assertion into a protocol-conformance check for free. In get-out's rewritten pkg/ollama/guardian_test.go (PR #177), fakeGuardian.handler runs each captured prompt through parseQuestion, which fails the test unless the prompt carries exactly one message in <start_of_turn>/<end_of_turn> and exactly one risk definition in <start_of_risk_definition>/<end_of_risk_definition>, and maps the definition back to a gate/category name. Because every question the Guardian asks passes through this validator, any drift in prompt shape (batching two messages, dropping the frame, mangling a definition) fails whichever test touches it, without a dedicated prompt-shape test per scenario. Prefer fakes that parse and reject out-of-protocol requests over fakes that blindly answer.
