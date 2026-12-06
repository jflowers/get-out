---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-06T13:48:42Z
identity: test-coverage-20261206T134842-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
---

When a strict parser gains a second input shape, port the existing shape's entire malformed-input test matrix to the new shape before adding the new shape's novel cases — and when one task enumerates rejection behaviors while a separate task enumerates the tests, diff the two lists. In get-out PR #140 (per-agent conversation allowlists), task 1.1 required the access-config loader to reject "wrong types, missing conversations inside a profile" for the new profiles shape, but task 1.2's test list silently omitted both, and five implemented error branches in parseProfiles/parseProfile shipped untested while their legacy-flat counterparts were all pinned by exact-string tests. The gap had real regression teeth: the pointer-decode nil check (a null profile value) is the only guard against a nil-map dereference panic.
