---
tag: audit-logging
author: jay-flowers
category: pattern
created_at: 2026-12-06T12:59:31Z
identity: audit-logging-20261206T125931-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
---

Testing a no-echo audit/logging contract: first prove each forbidden needle (query text, filter values, message bodies, display names, redaction placeholders) actually flowed to the tool caller — so its later absence from the log sink is a real result rather than an empty-response artifact — then sweep the flushed sink for every needle only after Close returned, which is the happens-before edge that makes unsynchronized buffer reads race-free under -race. For blocked-sink scenarios, make the writer goroutine's stuck state deterministic with an `entered` channel closed from inside Write (via sync.Once) before flooding the bounded buffer and asserting the exact drop count; and pick needle shapes that cannot collide with the log's own fields (dotted timestamps instead of calendar dates, which would collide with an RFC 3339 ts on that day).
