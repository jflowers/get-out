---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-19T20:42:48Z
identity: test-quality-20261219T204248-jay-flowers
tier: draft
as_of: "get-out@93e8dbc2ff4118a141cc8d243784a2c39655026f"
---

When a change adds a new error-classification branch (e.g., collector.IsAuthError = chrome.IsAuthError(err) || anyChainLink(err, slackapi.IsAuthError)), every side of the boundary needs a negative test whose fixture carries the real producer's provenance. errors.Is matches sentinel identity, not message text, so a lookalike string error (fmt.Errorf("connecting to Chrome: connection refused")) passes trivially and cannot detect a sentinel-broadening regression. For exit-code contracts consumed by automation (launchd), pin each classification branch with an error produced by — or faithfully derived from — the real code path: dial an unbound loopback port (or port 0) to obtain a genuine connect error, or add the classification assertion to an existing integration-point test that already produces the real error.
