---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-05T12:51:57Z
identity: test-quality-20261205T125157-jay-flowers
tier: draft
as_of: "get-out@f1c0bd368e53a59ac06c375029c6478efca938e5"
---

Exit-code classification that mixes typed sentinels with substring heuristics needs a test fixture reproducing the realistic error text of each class's primary failure mode. get-out 007's collect exit codes route classifier failures through an errClassifierDown sentinel while transport is classified by substring needles ("connection refused", "push:", "tunnel:", "ingest"); a real Ollama-down error carries both the sentinel and a "connection refused" dial message, so the correct exit 6 (not 5) depends on checking the sentinel before the substring heuristic — an ordering the production code documents in comments as intentional. Every test scripted the fake classifier error as needle-free text ("fake classifier: ollama is down"), leaving that ordering unpinned: reordering the checks would pass the whole suite while misclassifying production Ollama outages as transport failures. Fix pattern: one fixture whose classifier error text embeds a transport needle (e.g. "POST http://localhost:11434: connection refused"), asserting the classifier exit code through both the run-level and per-conversation aggregation branches.
