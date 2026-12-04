---
tag: test-coverage
author: jay-flowers
category: gotcha
created_at: 2026-12-04T12:54:53Z
identity: test-coverage-20261204T125453-jay-flowers
tier: draft
as_of: "get-out@8ac55701166182da129c66fd02227ab1b198f22e"
---

In pkg/rawrecord/hash.go, checkNumbers/validJSONNumber re-validate number grammar that the preceding json.Decoder pass already enforces (the decoder rejects NaN/Infinity/malformed numbers at scan time), so the walk's rejection branch is unreachable through the public API — tests named "rejects non-finite numbers" actually pin the decode error path, and the branch's documented error message is unproducible. When layering defense-in-depth validation, check whether each layer is reachable through the public surface; if a redundant layer is kept deliberately, unit-test it directly (pure grammar functions are cheap to table-test) or the code's documented error shapes will go untested.
