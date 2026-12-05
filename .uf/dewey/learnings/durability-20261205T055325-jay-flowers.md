---
tag: durability
author: jay-flowers
category: gotcha
created_at: 2026-12-05T05:53:25Z
identity: durability-20261205T055325-jay-flowers
tier: draft
as_of: "get-out@82b6e8832a8d1bf5c570bb40b348d2cfa29d0f96"
---

For an append-only 'durable before acknowledged' JSONL writer, fsyncing the newly created day file is not enough: POSIX/ext4 do not guarantee that the directory entry naming a new file (or new intermediate directory) survives a crash unless the containing directory is also fsynced. Acknowledging 200/accepted after only file-level fsync leaves a silent data-loss window for the first batch that creates a day file or month directory; idempotent replay cannot recover it because the success response told the collector not to re-send.
