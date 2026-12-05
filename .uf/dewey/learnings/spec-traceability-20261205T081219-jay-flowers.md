---
tag: spec-traceability
author: jay-flowers
category: gotcha
created_at: 2026-12-05T08:12:19Z
identity: spec-traceability-20261205T081219-jay-flowers
tier: draft
as_of: "get-out@b020a1ab02d26c32ab25ad385d6d808b94e35f4a"
---

A task list derived from a spec can silently drop scenarios, and a green task checklist then masks an untested MUST. In get-out's sqlite-fts5-schema-and-queries change, store-schema FR-008 carried the scenario "Checkpoint failure is returned, not swallowed" with a MUST-level requirement, but tasks.md 2.2's test enumeration for the same file omitted it — so all 16 tasks completed and every phase checkpoint went green while the busy-checkpoint error branch in Store.Close had zero coverage. When verifying test completeness for a spec-gated change, enumerate the spec's Scenario blocks directly (one test per GIVEN/WHEN/THEN) rather than trusting the task list's restatement of them; the delta between the two lists is exactly where untested requirements hide.
