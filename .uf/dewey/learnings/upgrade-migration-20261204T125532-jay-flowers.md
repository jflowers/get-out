---
tag: upgrade-migration
author: jay-flowers
category: gotcha
created_at: 2026-12-04T12:55:32Z
identity: upgrade-migration-20261204T125532-jay-flowers
tier: draft
as_of: "get-out@8ac55701166182da129c66fd02227ab1b198f22e"
---

When deleting a CLI command that manages OS-level side effects (launchd LaunchAgents, systemd user timers, cron entries, or wrapper scripts written outside the repo), removing the feature strands any already-installed schedulers with no supported teardown. Keep an `uninstall`/teardown path or have `doctor` detect an installed legacy service and print the manual removal commands (launchctl bootout / systemctl --user disable --now + rm), and document it in the migration notes.
