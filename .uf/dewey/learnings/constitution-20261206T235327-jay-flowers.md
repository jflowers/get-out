---
tag: constitution
author: jay-flowers
category: gotcha
created_at: 2026-12-06T23:53:27Z
identity: constitution-20261206T235327-jay-flowers
tier: draft
as_of: "jflowers/get-out@ba0456169522db377753a0efdc094187dcf9fdb8"
---

Amending .specify/memory/constitution.md (to v2.0.0, 2026-12-06, branch opsx/update-readme-agents-md-and-constitution) held two traps worth remembering. First, replacing Drive-era principles VII/VIII with four new principles required renumbering Documentation Maintenance from IX to XI, because the naive insertion (four principles as VII–X) collides with the already-taken IX. Second, principle VI Security First's method-(b) 0600 sentence had to stay byte-identical because five code files (pkg/rawrecord/layout.go and pkg/store/*) cite it — any future constitution edit must grep for code that quotes constitution text before rewording. The footer convention is "Version: X.Y.Z | Ratified: <original date> | Last Amended: YYYY-MM-DD (#N change-name)", with the Ratified date never changing across amendments.
