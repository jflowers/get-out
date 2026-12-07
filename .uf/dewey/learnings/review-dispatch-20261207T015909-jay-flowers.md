---
tag: review-dispatch
author: jay-flowers
category: gotcha
created_at: 2026-12-07T01:59:09Z
identity: review-dispatch-20261207T015909-jay-flowers
tier: draft
as_of: "get-out@884711b870c425f64861e45a9d0d388b0fe8eb9c"
---

Manifest-delivery reviews (diff above the 1500-line inline threshold, RD-FR-032) can produce false absence claims about files the reviewer never retrieved. On get-out PR 150, a HIGH review finding asserted "pkg/sanitize now carries the spec-009 normalization contract... but this diff adds no pkg/sanitize test file" — while pkg/sanitize/sanitize_test.go (+126 lines, five tests including the exact table-driven rune-class coverage and Version-literal assertion the finding requested as remediation) sat in the diff manifest as an unretrieved chunk at the reviewed head commit. Before filing any "this diff adds no X" finding, check the diff manifest table / PR file inventory for the path and retrieve its chunk: absence claims are falsifiable against the inventory, and a HIGH-severity missing-tests finding should cite the inventory as having been checked.
