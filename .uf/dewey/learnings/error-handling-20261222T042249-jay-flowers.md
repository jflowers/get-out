---
tag: error-handling
author: jay-flowers
category: gotcha
created_at: 2026-12-22T04:22:49Z
identity: error-handling-20261222T042249-jay-flowers
tier: draft
as_of: "get-out@cad09d2240bd20beb159fa49ca796d251e8b30c2"
---

When an error contract is a JOIN of two failure modes (get-out's abortRun joins the auth wrap with saver.flush()), a test that hand-builds the joined error only pins the downstream classifier — it survives a production refactor that drops the join or returns one error alone. The composition seam needs an end-to-end driver (auth-failing client plus save-failing store through Run), or the spec's "error names both failures" clause has no regression witness.
