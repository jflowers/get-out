---
tag: test-fixtures
author: jay-flowers
category: gotcha
created_at: 2026-12-04T12:55:37Z
identity: test-fixtures-20261204T125537-jay-flowers
tier: draft
as_of: "get-out@8ac55701166182da129c66fd02227ab1b198f22e"
---

In removal changes whose task verification greps source for removed identifiers (e.g. `grep -r \"localExport\" --include=\"*.go\"`), test fixtures must avoid literal matches of those identifiers — use a generic orphan-field name like \"orphanField\" — or the verification grep reports false positives from the test code itself. Observed in get-out PR #39: TestConversationConfig_OrphanFieldTolerance replaced the old LocalExport field test and deliberately used a generic unknown-field name so the Drive-removal verification greps stay clean while still pinning the config-parsing tolerance contract.
