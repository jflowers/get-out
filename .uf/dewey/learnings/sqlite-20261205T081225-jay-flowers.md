---
tag: sqlite
author: jay-flowers
category: pattern
created_at: 2026-12-05T08:12:25Z
identity: sqlite-20261205T081225-jay-flowers
tier: draft
as_of: "get-out@b020a1ab02d26c32ab25ad385d6d808b94e35f4a"
---

SQLite schema version skew must be guarded on BOTH open modes. A read-only open that refuses older and newer user_version is not enough: a writable open whose migrator only applies migrations newer than the stored version will silently proceed on a schema newer than the binary (migrate applies nothing). Add an explicit stored > expected refusal to the writable path too, so a downgraded binary cannot write against an unknown future schema.
