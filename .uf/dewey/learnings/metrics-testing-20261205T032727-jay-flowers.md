---
tag: metrics-testing
author: jay-flowers
category: gotcha
created_at: 2026-12-05T03:27:27Z
identity: metrics-testing-20261205T032727-jay-flowers
tier: draft
as_of: "get-out@0100000382af5c4017b3405ec20d5094fc85b1ef"
---

Metrics-counter tests that exercise only one batch shape cannot detect increment-placement bugs. When handler counters are incremented inside a conditional branch (e.g., `if len(groups) > 0` around the append path), a test batch that always takes the branch verifies nothing about the shapes that skip it — an empty array or fully-rejected batch answered HTTP 200 can silently miss every counter, contradicting the counter's own doc comment. Test each counter across the batch-shape matrix (empty, fully-rejected, duplicate-only, mixed) and assert that every counter the exposition names actually moves; a batch of one accepted + one rejected record exercises only the happy increment path.
