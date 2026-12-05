---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T03:52:28Z
identity: test-quality-20261205T035228-jay-flowers
tier: draft
as_of: "get-out@34354145acd1edea4746cf87fdcb26bbe3a873ea"
---

Multi-file partial-persistence failure paths can be tested without a production seam when the writer processes files in deterministic (sorted) order: make the lexicographically-later file's parent directory read-only (chmod 0500) so earlier files append+fsync before the later open fails — producing a real partial-persistence 500 whose per-file progress map mixes durable>0 and durable=0. Caveat: chmod-based failure injection self-skips under root (os.Geteuid() == 0), so pair it with a fault-injection seam when the failure must be deterministic in root CI containers, and note the seam is also the only way to count fsync calls for one-fsync-per-file accounting contracts.
