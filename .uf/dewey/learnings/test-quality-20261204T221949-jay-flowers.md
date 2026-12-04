---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-04T22:19:49Z
identity: test-quality-20261204T221949-jay-flowers
tier: draft
as_of: "get-out@ab8cf437fb70a8d2a60b39bfe8c62609f4e4a53b"
---

When Load* functions change return shape to *Result with embedded Settings plus Warnings/UnknownKeys, every caller branch (missing file, defaults, valid file, invalid file) must assert both the typed config and the P0 Warning side effects; asserting only the config leaves contract coverage at 0% for the warnings tier despite full line coverage. Observed in get-out config-cleanup-v2 code review: TestLoadSettings and TestLoadPeople verified SlackWorkspaceURL/LogLevel on the happy and defaults paths but never asserted len(Warnings)==0 or len(UnknownKeys)==0.
