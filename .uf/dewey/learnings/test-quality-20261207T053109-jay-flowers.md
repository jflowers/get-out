---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-07T05:31:09Z
identity: test-quality-20261207T053109-jay-flowers
tier: draft
as_of: "get-out@b6321dad6ec90c1bc9489340a63c73dd4f2f6452"
---

Seam-level tests cannot observe which boolean a cobra RunE forwards into which gate parameter. When RunE computes per-flag cmd.Flags().Changed() values and passes them to resolver seams, command-level tests must enumerate the single-flag positions (each flag alone, with the other layer sourced from settings), not just the both-flags and no-flags corners — otherwise a regression that couples the gates (e.g. OR-ing the two Changed() calls into one boolean) passes the entire suite while reintroducing the divergence the change fixed. Observed as the filed gap in get-out issue #165 (PR #163): the (--addr only, server.dataDir set) position was the unpinned corner where gate coupling would silently redirect the archive root to the inert flag default.
