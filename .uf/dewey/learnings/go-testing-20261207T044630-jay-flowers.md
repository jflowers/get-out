---
tag: go-testing
author: jay-flowers
category: gotcha
created_at: 2026-12-07T04:46:30Z
identity: go-testing-20261207T044630-jay-flowers
tier: draft
as_of: "get-out@164b510a316b7b1d0c9e53631bfea17b011fc2c3"
---

For unreadable-file fixtures in Go tests, a directory where the file should be (EISDIR) beats chmod 0000. Mode-based unreadability silently passes under root — Docker CI containers and root test environments bypass file-mode checks, so a chmod-0000 "unreadable" fixture reads fine and the failure-path test vacuously succeeds. os.Mkdir a directory over the file path yields EISDIR on every platform and under every user, including root, keeping the failure path deterministic. get-out's TestLoadIngestSettings_UnusableSettingsFailStartup documents this tradeoff inline.
