---
tag: test-fixtures
author: jay-flowers
category: pattern
created_at: 2026-12-04T22:44:59Z
identity: test-fixtures-20261204T224459-jay-flowers
tier: draft
as_of: "get-out@ab8cf437fb70a8d2a60b39bfe8c62609f4e4a53b"
evidence:
  - "session:uf.unleash/opsx-config-cleanup-v2"
  - "dewey:openspec/changes/config-cleanup-v2/specs/config-cleanup/spec.md"
---

When a spec clause requires a deleted legacy file to stay absent (e.g. CC-FR-005 "channels.json.example MUST NOT exist"), lock it with a stat-based absence test that assembles the filename from parts ("channels" + ".json.example"). A literal filename in test code makes the change's own "no active references" sweep grep report false positives from the test source — the same fixture technique already used for removed-identifier strings (learning test-fixtures-20261204T125537). One-time pre-flight greps verify the deletion but do not prevent reintroduction.
