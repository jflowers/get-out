---
tag: secrets-backend
author: jay-flowers
category: gotcha
created_at: 2026-12-03T20:39:00Z
identity: secrets-backend-20261203T203900-jay-flowers
tier: draft
as_of: "get-out@33db316019f59fb73dd907ee4591280b7105386d"
---

A doctor-style orphan/credential check must receive the active secret backend (KeychainStore vs FileStore). Without it, a store.Get-based orphan warning fires on top of the file-existence check for --no-keyring users (double-reporting) and emits a macOS-only `security delete-generic-password` hint in a binary that also ships Linux.
