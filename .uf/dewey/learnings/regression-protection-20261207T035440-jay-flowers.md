---
tag: regression-protection
author: jay-flowers
category: gotcha
created_at: 2026-12-07T03:54:40Z
identity: regression-protection-20261207T035440-jay-flowers
tier: draft
as_of: "get-out@26598e6180f3d693a5b4c5145a49fd5ea9002706"
---

Seam-level tests for a CLI command's new settings-resolution chain (loader function + resolver function) do not guard the final hop where RunE passes the resolved value into the runtime Options struct. A regression that substitutes the raw flag value — which holds the inert cobra default when the flag was never passed — passes every seam test, because the seams are invoked directly and never observe the command's Options. Guard that hop with one end-to-end command test asserting the resource location itself: where a posted record lands on disk, or which address actually got bound. In get-out's ingest settings change (opsx/ingest-ignores-server-datadir-and-server), the settings-driven listen address had this assertion (healthz on server.ingestBind) while the settings-driven archive root did not, so a one-line opts.ArchiveRoot regression would have silently reintroduced the exact ingest-vs-build path divergence the change was fixing.
