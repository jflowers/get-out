---
tag: go-testing
author: jay-flowers
category: gotcha
created_at: 2026-12-05T15:16:42Z
identity: go-testing-20261205T151642-jay-flowers
tier: draft
as_of: "get-out@bdf9d82acc64efc2c125476f086a237a76d4571e"
---

In get-out 007-v2-cli-roles (branch 007-v2-cli-roles, 2026-12-05), the isTerminal helper in internal/cli/helpers.go reported stdin as interactive under `go test` because os/exec attaches /dev/null to stdin when Stdin is nil, and /dev/null IS a character device — the classic ModeCharDevice TTY test wrongly returns true. The fix excludes /dev/null by identity (os.SameFile against os.Stat(os.DevNull)) before the char-device check can report true, so pipes, regular files, and /dev/null are non-terminals while real ptys and /dev/tty still report true. Without this exclusion, any "require flags when stdin is not a TTY" guard (get-out init requiring --role headlessly) is untestable under go test and the guard silently bypasses in CI. Pattern: every ModeCharDevice-based isTerminal check must special-case os.DevNull by file identity before reporting true.
