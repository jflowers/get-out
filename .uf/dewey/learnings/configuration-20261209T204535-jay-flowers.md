---
tag: configuration
author: jay-flowers
category: gotcha
created_at: 2026-12-09T20:45:35Z
identity: configuration-20261209T204535-jay-flowers
tier: draft
as_of: "get-out@10f37b30f4a6a4b12b35922f45490531ff3ae0fd"
---

config.LoadSettings treats a missing settings.json as fall-through: it returns DefaultSettings with a nil error (pkg/config/load.go, os.IsNotExist branch). Only a file that exists but is unreadable, malformed, or fails validation produces a load error. Consequently, CLI-level "unconfigured host" tests (e.g., the collect refusal rows in internal/cli/collect_exitcode_test.go and loadpushconfig_test.go) can run against a config dir with no settings file at all and still reach the unconfigured-collector refusal — the missing-file case is behaviorally distinct from the malformed-file case and both need separate test rows.
