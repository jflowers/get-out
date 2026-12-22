---
tag: documentation-drift
author: jay-flowers
category: pattern
created_at: 2026-12-22T23:18:05Z
identity: documentation-drift-20261222T231805-jay-flowers
tier: draft
as_of: "get-out@e6521baec671f0317ebffef3a52e0a6020407061"
---

When a pluggable backend lands beside an incumbent in get-out (e.g. the openai classifier backend beside local Ollama, #268), the documentation sweep must cover every surface that names the incumbent — not just the point-of-change sections. Concretely: grep the incumbent's name (e.g. "Ollama") across README.md (Features bullets, per-command doctor/check-suite descriptions, historical notes, Project Structure), AGENTS.md (Active Technologies, Project Structure, Run-section suite summaries, Recent Changes), config/*.json.example, and man/get-out.1. PR #269 updated the README prerequisites and settings-fields sections accurately but left the Features bullet, both doctor collector-suite descriptions, the Sensitivity Filtering note, and all of AGENTS.md still asserting Ollama-only behavior — so the docs contradicted doctor's actual output for openai-backend users. Point-of-change documentation alone is not a sweep.
