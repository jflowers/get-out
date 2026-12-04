---
tag: uf-unleash
author: jay-flowers
category: gotcha
created_at: 2026-12-04T21:47:30Z
identity: uf-unleash-20261204T214730-jay-flowers
tier: draft
as_of: "get-out@ab8cf437fb70a8d2a60b39bfe8c62609f4e4a53b"
---

In this repo's speckit/openspec tasks.md files, phase-3+ tasks are formatted `- [ ] [P] 3.3 Update ...` (parallel marker BEFORE the task number), so parse_tasks reports their id as "[P]", not "3.3". mark_task_complete with task_id "3.3" fails TASK_NOT_FOUND; pass the id exactly as parse_tasks reported it ("[P]") — it flips the first unchecked line carrying that id, which is the earliest such task (verify position before relying on it, e.g. when several [P] tasks are open). Sibling tasks 3.1/3.2 in config-cleanup-v2 were completed this way; task 3.4 will need the same call.
