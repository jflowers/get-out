---
tag: collector
author: jay-flowers
category: context
created_at: 2026-12-04T20:21:40Z
identity: collector-20261204T202140-jay-flowers
tier: draft
as_of: "get-out@d5995a7ca1f4ba95ef5f684211f00bc75de8df97"
evidence:
  - "dewey:pkg/collector/collector.go"
  - "dewey:pkg/collector/collector_test.go"
  - "dewey:specs/006-collector-incremental-streaming/tasks.md"
---

In specs/006-collector-incremental-streaming, T024's `oldest` incremental-window mechanics were front-loaded into T014's streaming walk (collector.go collectConversation: `Oldest: lastSeen` in HistoryOptions, boundary skip `msg.TS <= lastSeen`, first-run omission per FR-005) and T022's save-if-advanced rule. T024's actual deliverable was the empty-re-run contract test — a window-honoring Slack (seeded checkpoint + one empty terminal page per conversation) proving one history call per conversation with Oldest == stored last_seen_ts, zero emissions, zero RepliesCalls, NewLastSeenTS == "", StateAdvanced == false, Writes unchanged from the seed, and post-run Load() entries byte-intact. Landed as TestCollect_OldestWindow_EmptyReRunEmitsNothingAndWritesNoState. A future implementer reading T024's task text ("Implement... in pkg/collector/collector.go") should not hunt for missing window code — it exists at the HistoryOptions construction. T025 (two-run idempotence, state file byte-equal) and T026 (staging isolation) extend the same MemoryStateStore.Writes + Load()-content assertion pattern; the empty-first-run and loose-Slack (ignores oldest, returns old messages) complements live in TestCollect_NoNewMessages_CheckpointDoesNotAdvance.
