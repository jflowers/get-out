---
tag: slack-auth
author: jay-flowers
category: pattern
created_at: 2026-12-19T21:28:34Z
identity: slack-auth-20261219T212834-jay-flowers
tier: draft
as_of: "get-out@0126c6139cb75b4e6e9051b9696733eae3479233"
---

Chrome Device Bound Session Credentials (DBSC) on Slack Enterprise Grid bind short-lived session cookies to a hardware-backed key inside Chrome and rotate them every few minutes. Copying cookies out of Chrome and replaying them from a Go net/http client fails with 403 empty-body, dbsc_cookie_invalid, or invalid_auth, and can trigger Slack revoking the browser session mid-backfill. The durable pattern: execute Slack Web API calls inside the signed-in tab via CDP Runtime.evaluate calling window.fetch with credentials:'include' and redirect:'manual', reading the xoxc- token from localStorage in-page into the form POST body (matching Slack's web client keeps fetch a CORS-simple request, avoiding OPTIONS preflights). Add _x_gantry=true to the query string so Slack reflects Access-Control-Allow-Origin: https://app.slack.com with credentials instead of wildcard '*', which Chrome rejects under credentials:'include'. Wrapping the in-page execution in an http.RoundTripper preserves rate limiting, pagination, and retry layers unchanged. Classify HTTP 401/403/3xx and dbsc_cookie_invalid as auth errors before JSON decoding so long-running collectors exit with a distinct auth code instead of JSON parse noise.
