---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-10T20:11:20Z
identity: test-quality-20261210T201120-jay-flowers
tier: draft
as_of: "get-out@e782deec9378c014522e377cfaca681c2ea7aaed"
---

Wire-level seam tests defeat type-safe field confusion. When a credentials struct grows parallel string fields where one is display-only and one is the wire format (get-out PR #197: SlackCredentials.Cookie vs the new CookieHeader), every wiring site compiles cleanly with either field, so a field-choice regression passes type checking and every test that stubs above the wiring point. Pin the choice at the wiring seam by driving the real constructor through the seam against a stub HTTP server, and build the fixture so the display and wire values DIFFER (Cookie: "d-cookie-secret", CookieHeader: "d=d-cookie-secret; b=abc123"): the wire assertion then fails on any regression to the display field. PR #197 applied this in pkg/collector's newBrowserSlackClient seam test after Enterprise Grid auth broke on exactly such a compiles-clean confusion, complementing the earlier discriminating-fixture lesson (reshape the fixture so old and new behavior diverge).
