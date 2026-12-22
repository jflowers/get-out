---
tag: documentation
author: jay-flowers
category: gotcha
created_at: 2026-12-22T06:04:14Z
identity: documentation-20261222T060414-jay-flowers
tier: draft
as_of: "get-out@59d346805b1b023f4d55ca1a6de291f168c7286c"
---

In get-out, man/get-out.1 drifted two changes behind the binary: it still described collect as appending raw records under <configDir>/raw/ (a writer retired by collect-refuses-without-ingest-endpoint) and summarized collect's exit codes as "0 on success or partial success", contradicting FR-015's stable 0-7 table (issue #256; reconciled in PR #263). README.md and AGENTS.md had been updated by those earlier changes, but nothing in CI ties the man page to internal/cli/exitcodes.go or the CLI surface, so the shipped man page regressed silently. Any change to a command's behavior, flags, or exit codes must audit man/get-out.1 alongside README.md and AGENTS.md — it is a release artifact with no drift tripwire.
