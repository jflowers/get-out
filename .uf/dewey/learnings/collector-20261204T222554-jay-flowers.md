---
tag: collector
author: jay-flowers
category: pattern
created_at: 2026-12-04T22:25:54Z
identity: collector-20261204T222554-jay-flowers
tier: draft
as_of: "get-out@3339276ba9b7f4898dcdb7e99508caabea601539"
evidence:
  - "pkg/collector/collector_test.go"
  - "pkg/collector/fake_client.go"
  - "pkg/collector/collector.go"
  - "specs/006-collector-incremental-streaming/tasks.md#T031"
---

T031 (spec 006, US-3 late-reply re-check tests) — four patterns for testing the FR-007 gate in pkg/collector/collector_test.go: (1) The spec's "independent test" is the best fixture shape: seed TWO thread parents on one re-served history page (loose-Slack window ignoring oldest), advance only one thread's latest_reply past its stored Threads entry, and assert exactly one conversations.replies call — the unchanged sibling makes gate discrimination observable and implements the acceptance scenario verbatim. (2) Loud-failure teeth: seed NO replies pages for threads that must NOT be fetched — FakeSlackClient errors loudly on an unseeded queue, so a leaking gate fails the conversation instead of passing vacuously; no mock-verification needed. (3) The below-checkpoint late reply is the interesting promotion shape: place the late reply's ts between the stored latest_reply and the conversation's last_seen_ts, then assert NewLastSeenTS == "" while NewThreadLatest is non-empty — thread-only advancement still saves (Run promotes on either candidate; promoteConversation guards LastSeenTS/LastSeenAt behind a non-empty lastSeenTS, so the save merges only the Threads entry). (4) Verify tests have teeth by mutating latestReplyAdvanced both directions: always-true must fail the unchanged-thread tests (via the loud fake), always-false must fail the re-check tests on the replies-call count — then revert. Also discovered: pkg/collector's user refresh (US-4/FR-015) is NOT yet wired — GetUserInfo is declared on the SlackClient interface but never called, so collector tests need no seeded fake users.
