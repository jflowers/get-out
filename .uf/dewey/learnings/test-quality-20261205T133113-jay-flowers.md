---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T13:31:13Z
identity: test-quality-20261205T133113-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
---

A table row named for default-value substitution must assert the substituted values, not merely non-nil construction. Before trusting a "want non-nil" row to pin defaulting, walk the constructor chain: if no constructor validates the field (ollama.NewClient stores endpoint and model verbatim; redact.NewRedactor ignores model), the row has zero discriminating power over the default-substitution branch — deleting the branch keeps the suite green while the documented default silently breaks. Observed in get-out 007: TestNewSettingsRedactor_OllamaSectionDrivesConfiguration's "enabled section defaults endpoint and model" row only pinned non-nil, leaving newSettingsRedactor's endpoint/model defaulting unverified. Countermeasure: extract the defaulting into a pure helper and table-test it against the default constants, or expose the effective value on the constructed type and assert equality.
