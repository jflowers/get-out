---
tag: spec-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-05T18:22:01Z
identity: spec-quality-20261205T182201-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
evidence:
  - "specs/008-one-time-backfill-of-full-history-into-r/tasks.md"
  - "specs/008-one-time-backfill-of-full-history-into-r/data-model.md"
  - "pkg/batch/emitter.go"
---

Speckit task lists can invert dependencies across phases: specs/008's T005 (Phase 2, foundational — blocks all user stories) requires collectRedactBatchSize/collectIngestBatchSize to default from pkg/batch constants, but the constants' formal home is T015 in Phase 3 (which Phase 2 blocks). Resolve by materializing the minimal constant definitions early in their final file (pkg/batch/emitter.go with only DefaultRedactBatchSize=100 / DefaultIngestBatchSize=50), NOT by inlining literals in internal/cli (which would break the data-model §3 single-source table) or by skipping the foundational task (which stalls the phase). The later task then extends the existing file instead of creating it. Symptom to watch for: a Phase-N task's description names an artifact another Phase-N+1 task "creates".
