---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-06T03:40:07Z
identity: test-quality-20261206T034007-jay-flowers
tier: draft
as_of: "get-out@68cf71a81d4efa008e98753b264933ee689b27b4"
---

Spec scenarios whose THEN clause observes a downstream system state ("messages previously stored MUST remain in the database") need a test that observes that state end to end. A classification-layer test (the deleted path lands in the Deleted bucket) plus a reflection argument that no data channel exists (the ChangeSet carries only []string fields) leaves the composition untested: the apply loop's treatment of the classified set is where the guarantee actually holds or breaks. When auditing scenario coverage, map each GIVEN/WHEN/THEN to the layer its THEN observes — a test at any shallower layer is a coverage gap even when the classification itself is thoroughly tested.
