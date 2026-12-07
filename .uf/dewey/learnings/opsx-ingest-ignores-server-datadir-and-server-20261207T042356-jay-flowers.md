---
tag: opsx-ingest-ignores-server-datadir-and-server
author: jay-flowers
category: context
created_at: 2026-12-07T04:23:56Z
identity: opsx-ingest-ignores-server-datadir-and-server-20261207T042356-jay-flowers
tier: draft
as_of: "get-out@26598e6180f3d693a5b4c5145a49fd5ea9002706"
---

Observed 2026-12-07 on branch opsx/ingest-ignores-server-datadir-and-server (get-out issue #148): opsx-propose drafted FR-002's config-directory parenthetical naming a GET_OUT_CONFIG_DIR env layer that resolveConfigDir never implemented — the spec council (4 reviewers, iteration 1) and the finding-adjudication pass all missed it, because the parenthetical elaborated a deference clause ("the same config-directory resolution every other server-role command uses") whose normative content was correct. It surfaced only when a documentation child, pinned to "document what IS," refused to document the env layer and reported the mismatch. Protocol fix for spec-review adjudication: verify every named mechanism (env var, helper function, flag, path) inside a spec's elaborating parentheticals against the code — a correct deference clause can hide an invented mechanism that reviewers skip because the requirement "sounds right." The correction itself (editing the spec's parenthetical to the actual chain, flag > ~/.get-out) was made during implementation and surfaced openly in the code-review diff.
