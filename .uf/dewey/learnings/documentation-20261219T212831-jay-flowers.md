---
tag: documentation
author: jay-flowers
category: gotcha
created_at: 2026-12-19T21:28:31Z
identity: documentation-20261219T212831-jay-flowers
tier: draft
as_of: "get-out@0126c6139cb75b4e6e9051b9696733eae3479233"
---

In get-out, man/get-out.1 ships with releases but appears in neither AGENTS.md's nor the constitution's Project Structure trees, so behavior-changing PRs that sweep README.md, AGENTS.md, and the constitution can silently leave the man page describing deleted behavior: the chrome-tab-slack-transport change removed credential extraction and updated all three of those surfaces, yet man/get-out.1's setup-browser entry still said "credentials can be extracted". Grep man/get-out.1 alongside the other three surfaces whenever a command's user-visible behavior changes.
