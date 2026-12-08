---
tag: prompt-construction
author: jay-flowers
category: gotcha
created_at: 2026-12-08T23:08:12Z
identity: prompt-construction-20261208T230812-jay-flowers
tier: draft
as_of: "get-out@595fecd5cda37ef76e2cfbc814448c3ea1c382a5"
---

When rendering untrusted Slack text into Granite Guardian's raw-mode prompt frame (pkg/ollama/buildGuardianPrompt), neutralize embedded frame tokens by breaking each occurrence with U+FFFD at the rendering boundary, mirroring pkg/mcpserver's escapeClosingDelimiter precedent; keep frame tokens as package-level non-configurable constants and pin with a test that asserts the rendered prompt contains each frame token exactly once.
