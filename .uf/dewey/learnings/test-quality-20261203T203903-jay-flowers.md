---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-03T20:39:03Z
identity: test-quality-20261203T203903-jay-flowers
tier: draft
as_of: "get-out@33db316019f59fb73dd907ee4591280b7105386d"
---

In removal/refactor changes, when a new test asserts a negative contract such as "command X never creates file Y", audit every sibling path the command still executes (migration/copy loops, template scaffolding, cached restores) before writing the claim. A hermetic setup (fresh HOME, empty t.TempDir) can silently exclude the path that still materializes Y — e.g., get-out's init test claimed init "never creates" orphaned credentials.json while managedFiles/migrateFiles still copied it from the old config dir, a contradiction provable from the suite's own pre-existing migrateFiles tests. Cross-check any "never" assertion against existing tests of the shared helpers the command calls.
