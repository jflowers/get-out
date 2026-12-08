---
tag: security
author: jay-flowers
category: gotcha
created_at: 2026-12-08T23:08:15Z
identity: security-20261208T230815-jay-flowers
tier: draft
as_of: "get-out@595fecd5cda37ef76e2cfbc814448c3ea1c382a5"
---

When a classifier prompt uses raw-mode literal frame tokens (<start_of_turn>, <end_of_turn>, <start_of_risk_definition>, <|start_of_role|> etc.) with untrusted Slack content interpolated, break inner delimiter occurrences with U+FFFD replacement before rendering — same precedent pkg/mcpserver uses for untrusted delimiters — so the outer framing stays the sole parseable boundary. Pin with a table-driven test that classifies a message embedding all frame tokens and asserts the rendered prompt carries each token exactly once (outer frame) and the injected byte is broken. This preserves FR-002 frame fidelity while closing the Constitution VIII bypass where a forged No verdict passes classifier_guard via empty categories.
