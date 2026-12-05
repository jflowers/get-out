---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-05T05:00:49Z
identity: test-quality-20261205T050049-jay-flowers
tier: draft
as_of: "get-out@5ca10944d8e32ea584781dba8716ac1ae7445989"
---

When a spec requires a config/example artifact to be deleted (a negative example-parity clause like 'channels.json.example MUST NOT exist'), the deletion alone satisfies the spec only until a merge or scaffolding regression reintroduces the file — nothing fails. Pair every negative parity clause with an os.Stat absence assertion beside the positive parse-clean example tests, so the requirement is enforced symmetrically. Observed in get-out config-cleanup-v2 (PR #59): CC-FR-005 had four clauses; the three parse-clean clauses were machine-checked by ExampleParsesClean tests while the channels.json.example absence clause had no test at all.
