---
tag: upgrade-migration
author: jay-flowers
category: gotcha
created_at: 2026-12-04T12:55:33Z
identity: upgrade-migration-20261204T125533-jay-flowers
tier: draft
as_of: "get-out@8ac55701166182da129c66fd02227ab1b198f22e"
---

When a feature removal makes its secrets orphaned, also remove the matching secret-migration step in `init`. Otherwise `init` re-creates exactly the store entries a newly-added doctor orphan check tells users to delete, and its silent deletion of the plaintext file can contradict freshly-written 'this command does not auto-delete user files' messaging.
