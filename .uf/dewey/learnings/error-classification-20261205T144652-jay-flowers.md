---
tag: error-classification
author: jay-flowers
category: pattern
created_at: 2026-12-05T14:46:52Z
identity: error-classification-20261205T144652-jay-flowers
tier: draft
as_of: "get-out@4e36614931f551af1046742105225607b9ab8ea5"
---

When error classification mixes typed sentinels (errors.Is) with substring heuristics, add a test fixture whose error text carries a competing class's substring wrapped in the sentinel — the realistic production shape. In get-out PR #86, a real Ollama outage surfaces as a classifier-down sentinel wrapping a dial error containing "connection refused" (a transport needle); the sentinel-first ordering is pinned by TestCollectExitCode_ClassifierErrorWithTransportNeedleStillExitsSix and TestCollectExitError_ClassifierSentinelOutranksTransportNeedle, both added in review iteration 3. Pure-class fixtures (every other classifier-failure test used needle-free error text) stay green when the classification order is wrong, so the ordering bug was invisible until a cross-class fixture reproduced the production shape. Rule of thumb: for every pair of classification mechanisms, at least one fixture must cross them.
