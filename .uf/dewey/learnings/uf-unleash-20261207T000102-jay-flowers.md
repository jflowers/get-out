---
tag: uf-unleash
author: jay-flowers
category: pattern
created_at: 2026-12-07T00:01:02Z
identity: uf-unleash-20261207T000102-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
evidence:
  - "dewey:specs/009-optional-semantic-search-ollama-embeddings/tasks.md"
---

When a single uf_delegate_command child thrashes on a large implement-plus-test task (get-out 009 phase 6: two thrashed delegations), the recovery that worked was splitting the scope rather than re-delegating the whole thing: delegate the implementation first with tests explicitly out of scope, then delegate test authorship separately against the now-existing surface. Two ingredients made the split land green on the first attempt after the combined delegation had thrashed: write the new tests into a fresh test file instead of appending to a large existing one (the child reads less context and cannot trip over established helpers' assumptions), and keep each prompt naming only its half of the contract. The anti-pattern is asking one child session to both implement a non-trivial surface and author its full test suite in a single context window.
