---
tag: error-handling
author: jay-flowers
category: gotcha
created_at: 2026-12-04T18:19:32Z
identity: error-handling-20261204T181932-jay-flowers
tier: draft
as_of: "get-out@7485cbf9ca066ef292750a5eeb5338f1ff9a3a37"
---

In Go, storing a typed nil concrete (*T) in an interface value is non-nil and bypasses `if x == nil` checks; fail-closed library constructors must validate concrete nils before boxing into interfaces, and validate injected func dependencies (e.g., WithClock) after applying Options, to convert wiring errors into (nil, error) rather than deferred panics that break collector retry/dead-letter semantics.
