## Context

`get-out` runs on a two-host pipeline: a collector host (macOS) attaches to a
dedicated headed Chrome profile (`~/.get-out/chrome-data/`) over CDP port 9222,
streams Slack history/threads/users through `pkg/slackapi` and `pkg/collector`,
classifies and redacts each message via Granite Guardian (`pkg/redact`), and
pushes records over an SSH tunnel to `lap1` (`pkg/push` → `pkg/ingest`).

Today, `pkg/chrome/token.go` extracts `xoxc-` from `localStorage` and all
`slack.com` cookies via `network.GetCookies()`, and `pkg/slackapi/client.go`
replays them from Go's `net/http` client to `https://slack.com/api/...`. Under
Enterprise Grid workspaces with Chrome Device Bound Session Credentials (DBSC),
Chrome binds short-lived session cookies to a hardware-backed private key and
rotates them every few minutes. Replaying copied cookies outside Chrome fails
with `403`, `dbsc_cookie_invalid`, or `invalid_auth` and causes Slack to
terminate the browser's session.

This design moves Slack HTTP execution into the signed-in Chrome tab behind a
standard `http.RoundTripper` (`pkg/chrome.TabTransport`), preserving the
entire pipeline above the HTTP transport layer. Constitution alignment is
assessed in `proposal.md`; each decision below notes how it supports
Autonomous Collaboration, Composability First, Observable Quality, and
Testability.

## Goals / Non-Goals

### Goals

- Execute every Slack Web API request (`auth.test`, `conversations.history`,
  `conversations.replies`, `conversations.info`, `conversations.members`,
  `conversations.list`, `users.info`, `users.list`) inside the signed-in
  Chrome Slack tab using `window.fetch` with `credentials: "include"`.
- Keep all Slack credentials (`xoxc-` token and every cookie) strictly inside
  Chrome: Go reads only non-secret workspace metadata (`TeamID`, `TeamDomain`,
  `TeamURL`) and never receives, stores, or transmits credentials.
- Detect unsigned-in tabs, SSO redirects, HTTP 401/403, and
  `dbsc_cookie_invalid` before or during a run without sending risky retries,
  exiting cleanly with exit `4` (`ExitAuth`), while keeping Chrome CDP
  unreachability as exit `1` (`ExitUnexpected`).
- Eliminate the `about:blank` tab leak in `chrome.Connect` and detach cleanly
  on shutdown without ever closing the user's Slack tab (`Target.closeTarget`).
- Migrate all three callers (`collect`, `doctor` C3, `setup-browser` Steps 4–5)
  and remove all cookie/token extraction code outright.
- Keep `pkg/chrome`, `pkg/slackapi`, `pkg/collector`, and `internal/cli` fully
  unit-testable without a live Chrome instance.

### Non-Goals

- Changing `pkg/collector`'s streaming, checkpointing (`collector-state.json`),
  `pkg/redact`, `pkg/push`, `pkg/tunnel`, `pkg/ingest`, `pkg/build`, or
  `pkg/mcpserver`.
- Automating Red Hat SSO / MFA sign-in inside Chrome.
- Supporting out-of-process cookie replay or a fallback cookie-copying mode.
- Modifying the user's external dotfiles repo (noted as an operational companion
  change: setting Chrome's start URL to the Enterprise Grid workspace URL and
  optionally disabling Memory Saver).

## Decisions

### 1. Implement `http.RoundTripper` in `pkg/chrome` behind a `TabExecutor` seam

`pkg/chrome/transport.go` introduces `TabTransport`, which implements
`http.RoundTripper` (Composability First: plugs directly into
`http.Client{Transport: transport}` under `pkg/slackapi`).

To satisfy Testability (Unbound Force Principle IV) without needing Chrome in
unit tests, `TabTransport` depends on a narrow interface rather than calling
`chromedp` directly:

```go
type TabExecutor interface {
    Eval(ctx context.Context, expr string, result any) error
}
```

In production, `cdpTabExecutor` runs `chromedp.Run` with
`runtime.Evaluate(expr).WithAwaitPromise(true).WithReturnByValue(true)` on the
attached Slack tab target context. In tests, a fake `TabExecutor` inspects the
generated JS / JSON payload and returns scripted fetch envelopes or CDP errors.

### 2. Read `xoxc-` in-page and send it in the form body

On every `RoundTrip(req)`, the in-page async IIFE:

1. Reads `localStorage.getItem('localConfig_v2')` inside the tab and selects
   the `xoxc-` token for the discovered `teamID` (or the first valid `xoxc-`
   team if `teamID` is empty). If `localConfig_v2` is missing or has no valid
   `xoxc-` token, it returns `{ error_kind: "not_signed_in" }` immediately —
   **making zero network requests**.
2. Ensures `_x_gantry=true` is set in the target URL's query string.
   Verified empirically against Red Hat's Enterprise Grid (`E030G10V24F`):
   from `https://app.slack.com`, Slack responds with `Access-Control-Allow-Origin: *`
   unless `_x_gantry=true` is present, which Chrome blocks under
   `credentials: "include"` (`WildcardOriginNotAllowed`). Adding
   `_x_gantry=true` (matching Slack's own Gantry SPA) makes Slack reflect
   `Access-Control-Allow-Origin: https://app.slack.com` with
   `Access-Control-Allow-Credentials: true`, and both `auth.test` and
   `conversations.history` return HTTP 200 `{ ok: true }`.
3. Parses the form-encoded POST body passed from Go (`URLSearchParams`),
   appends `token=<xoxc>`, and posts it with
   `Content-Type: application/x-www-form-urlencoded`, `credentials: "include"`,
   and `redirect: "manual"`.
4. Never returns `token` in its result object or error strings.

**Rationale**:
- Matching Slack's web client (form-body `token`, no `Authorization` header)
  keeps `fetch()` a CORS simple request, avoiding `OPTIONS` preflights even
  when the tab origin is `https://app.slack.com` and the API host is
  `https://redhat.enterprise.slack.com`.
- Chrome manages all cookies and DBSC key proofs natively.
- Go memory, crash dumps, and error chains can never contain `xoxc-` or `d`.

**API base URL derivation**: During passive workspace discovery, the tab
returns each team's non-secret `{ id, domain, url }` from `localConfig_v2`.
`WorkspaceInfo.APIBaseURL()` derives `<scheme>://<host>/api` from `team.url`
when it is a valid `https://*.slack.com` URL (for example,
`https://redhat.enterprise.slack.com/api`), falling back to
`https://slack.com/api`.

**Allow-list guard on `RoundTrip`**: `TabTransport.RoundTrip` validates that
`req.URL` uses `https` and a Slack host (`IsSlackURL`), refusing to proxy
arbitrary URLs through the user's browser session. It also ignores/strips any
`Cookie` or `Authorization` headers on `req`.

### 3. Passive pre-flight discovery before any API call

Before constructing `TabTransport`, `Session.DiscoverWorkspace(ctx)` performs
two read-only checks with zero Slack network traffic:

1. **Target filtering & ordering via `/json/list`**: Collect all `type == "page"`
   targets whose URL satisfies `IsAuthenticatedSlackURL(url)` — a `*.slack.com`
   host whose path does NOT begin with sign-in/SSO prefixes (`/signin`,
   `/sso/`, `/ssb/`, `/workspace-signin`, `/get-started`) and is not bare
   `https://app.slack.com/` without a workspace path. Sort candidates so
   `https://app.slack.com/client/...` tabs come first: on Enterprise Grid,
   Chrome often also has a workspace-picker tab open at
   `https://<org>.enterprise.slack.com/` whose `localStorage` does NOT contain
   `localConfig_v2` (which lives under the `https://app.slack.com` origin). If
   Chrome is unreachable, return the connection error (exit 1). If Chrome is
   reachable but no qualifying Slack tab exists, return `ErrNoSlackTab`
   (exit 4).
2. **In-tab `localConfig_v2` check**: Iterate over the ordered candidate tabs,
   attaching directly to each and evaluating a read-only JS snippet that
   extracts non-secret team metadata `{ team_id, team_domain, team_url,
   has_token }` (boolean only — never the token value). When a tab has multiple
   teams in `localConfig_v2` (e.g. an Enterprise Grid org `E...` plus member
   workspaces `T...`), prefer the team whose `id` matches the `/client/<ID>/`
   segment of `window.location.pathname` (falling back to the first team with
   `has_token == true`). If no candidate tab holds a valid `xoxc-` token,
   return `ErrNotSignedIn` (exit 4).

Only after both passive checks pass does `collector.WireSlackClient` run
`client.ValidateAuth(ctx)` (`auth.test`) through `TabTransport`.

### 4. Direct target attachment (no blank-tab leak) and safe detach

Currently `chrome.Connect` calls `chromedp.NewContext(allocCtx)` with no
target ID, which creates a new `about:blank` tab on every invocation and leaks
it forever because `Session.Close` is a no-op.

New lifecycle (verified against `chromedp` v0.14.2):
- **Important finding**: `chromedp.NewRemoteAllocator` + `WithTargetID` sends
  `Target.closeTarget` whenever `allocCancel` or `tabCancel` runs — closing the
  user's Slack tab. Instead, `pkg/chrome` uses `chromedp.DialContext` (exported
  directly by `chromedp` v0.14.2 over `gobwas/ws`, zero new dependencies) to
  connect directly to the page target's `webSocketDebuggerUrl` from `/json/list`.
- `chrome.Connect(ctx, cfg)` verifies CDP reachability via HTTP
  `GET http://127.0.0.1:<port>/json/version` without opening any browser target
  — zero blank tabs created.
- `Session.SlackTransport(ctx)` lists targets via `/json/list`, selects the
  authenticated Slack page target, and dials its `webSocketDebuggerUrl` with
  `chromedp.DialContext`, sending `Runtime.evaluate` (`awaitPromise: true`,
  `returnByValue: true`) directly as `cdproto.Message` frames under a mutex.
- `Session.Close()` closes only the page WebSocket (`conn.Close()`): it never
  sends `Target.closeTarget` or `Target.createTarget`, so the user's Slack tab
  stays open even on Ctrl+C, `SIGTERM`, or explicit close.
- `SlackClientWire` exposes `Close func()`, which `collectRun`, `doctor`, and
  `setup-browser` invoke via `defer`.

### 5. Per-request serialization, timeouts, size cap, and error mapping

- **Serialization**: `TabTransport` guards `RoundTrip` with a `sync.Mutex` so
  concurrent callers cannot interleave CDP evaluations on one tab.
- **Timeout**: Compute remaining duration from `req.Context().Deadline()`
  (default 30s). Pass that timeout into the in-page `AbortController`
  (`setTimeout(() => controller.abort(), timeoutMs)`) cleared in `finally`, AND
  race the CDP `Eval` against `req.Context().Done()` without canceling the
  parent `tabCtx`.
- **Size cap**: Enforce a 10 MiB text response cap inside the JS helper before
  returning over CDP so a malformed/oversized response cannot exhaust CDP
  message buffers; `pkg/slackapi` retains its 10 MiB `io.LimitReader` guard as
  defense in depth.
- **Headers**: Return `Retry-After` and `Content-Type` from `resp.headers` in
  the JSON envelope so `pkg/slackapi`'s 429 backoff honors `Retry-After` when
  exposed.
- **Redirect & auth failure mapping**:
  - JS `error_kind: "not_signed_in"` → `chrome.ErrNotSignedIn`
  - JS `error_kind: "auth_redirect"` (`resp.type === "opaqueredirect"` or
    `300 <= status < 400`) → `chrome.ErrAuthRedirect`
  - JS `error_kind: "timeout"` → `context.DeadlineExceeded`
  - CDP target-closed / execution-context-destroyed mid-run → check `/json/list`
    once; if no authenticated Slack tab remains (e.g., navigated to SSO or
    closed), return `chrome.ErrNotSignedIn` (exit 4); if Chrome itself is gone,
    return the transport/CDP error (exit 1).
  - In `pkg/slackapi`:
    - `doRequest` checks `resp.StatusCode` **before** `json.Unmarshal`:
      - `429` → `*RateLimitError` (existing)
      - `401`, `403`, or `300..399` → `*AuthError{Code: fmt.Sprintf("http_%d", resp.StatusCode)}`
    - `classifyError` and `IsAuthError` add `ErrCodeDBSCCookieInvalid = "dbsc_cookie_invalid"` as an auth error.
  - In `pkg/collector/errors.go`:
    - `collector.IsAuthError` delegates to both `slackapi.IsAuthError` and
      `chrome.IsAuthError`, preserving acyclic package dependencies
      (`pkg/chrome` does not import `pkg/slackapi`).

### 6. Replace `NewBrowserClient` with `NewChromeClient` and delete cookie extraction

Per the Zero-Waste Mandate and decision to remove cookie extraction outright:
- `pkg/chrome`: Remove `SlackCredentials`, `ExtractCredentials`,
  `ExtractCredentialsForTeam`, `extractSlackCookies`, `formatSlackCookies`,
  `Session.Token`, `Session.Cookie`, and `cdproto/network`. Keep
  `ListAvailableTeams` only if used or remove if unused (verify callsites;
  currently unused outside tests, so evaluate removal or keep strictly
  non-secret `TeamInfo` for `DiscoverWorkspace`).
- `pkg/slackapi`: Replace `AuthModeBrowser` / `NewBrowserClient(token, cookie)`
  / `Client.cookie` with `AuthModeChrome` /
  `NewChromeClient(transport http.RoundTripper, opts ...ClientOption)`.
  In `doRequest` and `DownloadFile`, only attach `Authorization: Bearer ...`
  when `c.mode == AuthModeAPI && c.token != ""`.
- `internal/cli/selfservice.go`:
  - `doctor` check C3 switches from `ExtractCredentials` + `slackValidateAuth`
    to `SlackTransport` + `NewChromeClient` + `ValidateAuth` (behind a
    injectable seam matching the existing hermetic test pattern).
  - `setup-browser` Steps 4–5 switch to `SlackTransport` + `ValidateAuth`,
    displaying workspace team/domain rather than token/cookie previews, and
    removing `extractedCreds`.

## Risks / Trade-offs

- **Dependency on a live, signed-in Slack tab**: If Chrome is closed, Memory
  Saver discards the tab, or Red Hat SSO expires, `collect` stops with exit 4
  (or exit 1 if Chrome is down).
  - *Mitigation*: `collector-state.json` is ack-gated per batch, so stopping
    and resuming on the next `launchd` tick loses zero data and duplicates
    nothing. Companion operational setup (dotfiles Chrome launch URL set to
    `https://redhat.enterprise.slack.com/archives/C06PUAB74JW` plus disabling
    Chrome Memory Saver / `HighEfficiencyModeAvailable`) keeps the tab alive
    across restarts and idle periods.
- **Cross-origin `Retry-After` header visibility**: If the signed-in tab
  settles on `https://app.slack.com` while API calls target
  `https://redhat.enterprise.slack.com/api/...`, browsers hide `Retry-After`
  from JS unless Slack sends `Access-Control-Expose-Headers: Retry-After`.
  - *Mitigation*: `pkg/slackapi`'s `RateLimiter` already defaults to 1s and
    doubles the interval on every 429 regardless of `Retry-After`. A one-time
    read-only DevTools console check on the signed-in tab before implementation
    will confirm exact origin and header behavior.
- **`DownloadFile` binary payloads**: `get-out` v2 does not call `DownloadFile`
  in production, and `TabTransport` reads responses as UTF-8 text (`resp.text()`),
  which covers all JSON Slack Web API endpoints. If file downloads are ever
  reintroduced over `TabTransport`, the JS helper would need base64 encoding for
  non-text MIME types. Documented explicitly as a non-goal for now.
- **`chromedp` remote-allocator teardown semantics**: Canceling a `chromedp`
  target context sends `Target.closeTarget`, which would close the user's Slack
  tab.
  - *Mitigation*: Never cancel the target context; close only the allocator
    connection, and pin this with an explicit verification task against
    `chromedp` v0.14.2 before merging.
