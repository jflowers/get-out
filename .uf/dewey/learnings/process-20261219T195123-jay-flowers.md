---
tag: process
author: jay-flowers
category: gotcha
created_at: 2026-12-19T19:51:23Z
identity: process-20261219T195123-jay-flowers
tier: draft
as_of: "get-out@475fa8bf24952c4bfd0ce46d5625bd7d5b1d0e56"
---

Task checkboxes are review gates (get-out GOVERNANCE protected category 8; convention pack MP-019: a task is complete only when its own verification passes). A task marked [x] that names specific tests must actually deliver them: chrome-tab-slack-transport task 2.4 promised a DiscoverWorkspace test that was never written, while the shared attachSignedInSlackTab helper behind SlackTransport tests made the gap look covered. Before checking off a test task, grep the test files for each promised symbol — shared-helper coverage of a sibling function is not coverage of the named function.
