---
tag: cli-removal
author: jay-flowers
category: gotcha
created_at: 2026-12-03T20:38:59Z
identity: cli-removal-20261203T203859-jay-flowers
tier: draft
as_of: "get-out@33db316019f59fb73dd907ee4591280b7105386d"
---

When removing a CLI command, audit every user-facing reference to it: doctor/error remediation hints (not just docs) still tell users to run the deleted command. In get-out #19 the discover.go deletion left `hint("Run: get-out discover")` in checkConversations/checkPeople, producing unknown-command dead ends at runtime.
