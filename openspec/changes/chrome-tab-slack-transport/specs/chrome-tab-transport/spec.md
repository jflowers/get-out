<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `chrome-tab-transport`):
  FR-001 through FR-008.
  Reserved for future changes of this capability: FR-009 and above.
  Requirement-id map:
    FR-001 Passive Authenticated-Tab Discovery
    FR-002 In-Browser HTTP RoundTripper Execution
    FR-003 Zero-Credential Guarantee (In-Page xoxc- Read)
    FR-004 Redirect, Status, and DBSC Auth Error Classification
    FR-005 Safe CDP Lifecycle (No Blank Tabs, No Tab Closure)
    FR-006 Slack API Chrome Client and Cookie Extraction Removal
    FR-007 Collector Wiring and Exit Code Semantics
    FR-008 Doctor Check Alignment
-->

## ADDED Requirements

### Requirement: Passive Authenticated-Tab Discovery

**ID: chrome-tab-transport-FR-001**

Before issuing any Slack Web API request, `pkg/chrome` MUST verify that Chrome
is reachable on the configured CDP port, locate candidate authenticated Slack
`page` targets via `/json/list`, and passively inspect
`localStorage.getItem('localConfig_v2')` inside candidate tabs (preferring
`app.slack.com/client/...` tabs first, since workspace-picker tabs such as
`https://<org>.enterprise.slack.com/` have no `localConfig_v2` under that
origin). Target selection MUST exclude non-`page` targets (service workers,
background pages, extensions) and MUST exclude Slack sign-in or SSO bounce
URLs (including paths starting with `/signin`, `/sso/`, `/ssb/`,
`/workspace-signin`, `/get-started`, and bare `https://app.slack.com/` without
a workspace path). When `localConfig_v2` contains multiple teams (such as an
Enterprise Grid org `E...` and member workspaces `T...`), discovery MUST prefer
the team whose ID matches the `/client/<ID>/` path segment of the tab URL,
falling back to the first team with a valid `xoxc-` token. If Chrome is
unreachable, discovery MUST return a connection error that does NOT classify as
an auth error. If Chrome is reachable but no authenticated Slack tab exists,
discovery MUST return `ErrNoSlackTab`. If no candidate tab's `localConfig_v2`
contains a team with a valid `xoxc-` token, discovery MUST return
`ErrNotSignedIn` without sending any network request.

#### Scenario: Signed-in Enterprise Grid tab discovered passively

- **GIVEN** Chrome is listening on port 9222 with a `page` tab at
  `https://app.slack.com/client/E030G10V24F/C06PUAB74JW`
- **AND** `localConfig_v2` in that tab holds a team entry for `E030G10V24F`
  with URL `https://redhat.enterprise.slack.com/` and an `xoxc-` token
- **WHEN** `DiscoverWorkspace` runs
- **THEN** it MUST return `WorkspaceInfo` with `TeamID == "E030G10V24F"`,
  `APIBaseURL() == "https://redhat.enterprise.slack.com/api"`, and zero Slack
  network requests MUST have been issued

#### Scenario: Tab on SSO sign-in bounce is rejected as not signed in

- **GIVEN** Chrome is reachable on port 9222
- **AND** the only Slack tab is at
  `https://redhat.enterprise.slack.com/sso/saml/start` (or Chrome bounced to
  `https://auth.redhat.com/...`)
- **WHEN** `DiscoverWorkspace` runs
- **THEN** it MUST return an error matching `chrome.IsAuthError(err) == true`
  (`ErrNoSlackTab` or `ErrNotSignedIn`)
- **AND** zero Slack API requests MUST be sent

#### Scenario: Tab has empty localConfig_v2

- **GIVEN** Chrome is reachable with a `page` tab on
  `https://app.slack.com/client/E030G10V24F/C06PUAB74JW`
- **AND** `localStorage.getItem('localConfig_v2')` returns `null` or contains
  no `xoxc-` token
- **WHEN** `DiscoverWorkspace` runs
- **THEN** it MUST return `ErrNotSignedIn` (`chrome.IsAuthError(err) == true`)
- **AND** zero Slack API requests MUST be sent

#### Scenario: Chrome CDP port is unreachable

- **GIVEN** no Chrome process is listening on the configured CDP port
- **WHEN** `Connect` runs
- **THEN** it MUST return a non-nil connection error
- **AND** `chrome.IsAuthError(err)` MUST be `false`

---

### Requirement: In-Browser HTTP RoundTripper Execution

**ID: chrome-tab-transport-FR-002**

`pkg/chrome` MUST provide `TabTransport` implementing `http.RoundTripper` over
a narrow `TabExecutor` interface (`Eval(ctx, expr, result)`). Every `RoundTrip`
call MUST:

1. Serialize access to the attached tab with a mutex.
2. Reject any request whose URL is not an `https` Slack URL (`IsSlackURL`),
   refusing to proxy non-Slack origins through the user's browser.
3. Ensure `_x_gantry=true` is set in the target URL's query parameters (so
   Slack reflects the `https://app.slack.com` CORS origin with credentials
   instead of wildcard `*`), and execute `window.fetch` inside the Slack tab
   with `credentials: "include"`, `redirect: "manual"`, and
   `Content-Type: application/x-www-form-urlencoded`.
4. Bound each in-page `fetch` with an `AbortController` timeout derived from
   `req.Context().Deadline()` (defaulting to 30 seconds when no deadline is
   set) and clear the timer in `finally`.
5. Cap response body size at 10 MiB inside the tab before returning over CDP.
6. Return an `*http.Response` carrying the HTTP status code, status text,
   response headers (including `Retry-After` and `Content-Type` when present),
   and response body.

#### Scenario: Successful POST through TabTransport

- **GIVEN** a `TabTransport` backed by a `TabExecutor` returning HTTP 200 with
  body `{"ok":true,"messages":[]}` and header `Content-Type: application/json`
- **WHEN** `RoundTrip` is called with `POST https://redhat.enterprise.slack.com/api/conversations.history`
  and form body `channel=C06PUAB74JW&limit=200`
- **THEN** the JS payload MUST invoke `fetch` with `credentials: "include"`,
  `redirect: "manual"`, and `token` appended in-page to the form body
- **AND** `RoundTrip` MUST return an `*http.Response` with `StatusCode == 200`
  and readable JSON body `{"ok":true,"messages":[]}`

#### Scenario: 429 response preserves Retry-After header

- **GIVEN** the tab's `fetch` receives HTTP 429 with `Retry-After: 12`
- **WHEN** `RoundTrip` completes
- **THEN** the returned `*http.Response` MUST have `StatusCode == 429` and
  `resp.Header.Get("Retry-After") == "12"`

#### Scenario: Non-Slack URL is refused

- **GIVEN** a `TabTransport`
- **WHEN** `RoundTrip` is called with `https://example.com/api/auth.test`
- **THEN** `RoundTrip` MUST return a non-nil error without invoking
  `TabExecutor.Eval`

#### Scenario: Request context deadline aborts in-page fetch

- **GIVEN** a request whose context has a 500 ms deadline
- **WHEN** `RoundTrip` invokes `TabExecutor.Eval` and the in-page fetch reports
  an `AbortError` / timeout
- **THEN** `RoundTrip` MUST return an error wrapping `context.DeadlineExceeded`
- **AND** MUST NOT cancel the parent tab context

---

### Requirement: Zero-Credential Guarantee (In-Page `xoxc-` Read)

**ID: chrome-tab-transport-FR-003**

Slack credentials (`xoxc-` session tokens and all `slack.com` cookies) MUST NOT
leave Chrome. The Go process MUST NOT request cookies over CDP, MUST NOT read
the `xoxc-` token value back into Go memory, and MUST NOT accept or forward
`Cookie` or `Authorization` headers in `TabTransport`. On each `RoundTrip`, the
in-page script MUST read the `xoxc-` token directly from
`localStorage.getItem('localConfig_v2')` inside Chrome, attach it to the form
POST body, and omit it from all return values and error messages.

#### Scenario: Discovery returns only non-secret workspace metadata

- **GIVEN** a signed-in tab whose `localConfig_v2` contains
  `token: "xoxc-secret-value"`
- **WHEN** `DiscoverWorkspace` inspects the tab
- **THEN** the returned `WorkspaceInfo` struct MUST contain only non-secret
  fields (`TeamID`, `TeamDomain`, `TeamURL`) and MUST NOT contain the `xoxc-`
  token string anywhere in its fields or error outputs

#### Scenario: Go-supplied Cookie or Authorization headers are ignored

- **GIVEN** an `*http.Request` carrying `Cookie: d=leaked` and
  `Authorization: Bearer xoxc-leaked`
- **WHEN** passed to `TabTransport.RoundTrip`
- **THEN** neither header value MUST appear in the JS expression sent to
  `TabExecutor.Eval`

#### Scenario: Token disappears from localStorage mid-run

- **GIVEN** a previously signed-in tab whose `localConfig_v2` is cleared or
  signed out before the next `RoundTrip`
- **WHEN** `RoundTrip` executes in-page
- **THEN** the script MUST detect the missing `xoxc-` token before calling
  `fetch`, return `{ error_kind: "not_signed_in" }`, and `RoundTrip` MUST
  return `ErrNotSignedIn` (`chrome.IsAuthError(err) == true`)

---

### Requirement: Redirect, Status, and DBSC Auth Error Classification

**ID: chrome-tab-transport-FR-004**

Authentication failures from either the in-browser transport or Slack's JSON
responses MUST classify deterministically as auth errors before any JSON
decoding or retry:

1. In `pkg/chrome`, an in-page `fetch` result with `type === "opaqueredirect"`
   or `300 <= status < 400` MUST return `ErrAuthRedirect`
   (`chrome.IsAuthError(err) == true`).
2. In `pkg/slackapi`, `doRequest` MUST inspect `resp.StatusCode` before
   `json.Unmarshal`: HTTP `401`, HTTP `403`, and `3xx` responses MUST return
   `*slackapi.AuthError` (never a JSON parse error).
3. In `pkg/slackapi`, `classifyError` and `IsAuthError` MUST classify
   `dbsc_cookie_invalid` (`ErrCodeDBSCCookieInvalid`) as `*slackapi.AuthError`,
   alongside `invalid_auth`, `token_revoked`, `account_inactive`, and
   `not_authed`.

#### Scenario: Fetch receives SSO redirect

- **GIVEN** the tab's session expired and `fetch` with `redirect: "manual"`
  returns `type: "opaqueredirect"` (status 0) or HTTP 302
- **WHEN** `TabTransport.RoundTrip` processes the response envelope
- **THEN** it MUST return `ErrAuthRedirect` without following the redirect
- **AND** `chrome.IsAuthError(err)` MUST be `true`

#### Scenario: Empty-body HTTP 403 classifies as AuthError

- **GIVEN** Slack responds with HTTP 403 and an empty body
- **WHEN** `slackapi.Client` processes the response
- **THEN** it MUST return `*slackapi.AuthError` (`slackapi.IsAuthError(err) == true`)
- **AND** MUST NOT return `"unexpected end of JSON input"`

#### Scenario: Slack returns dbsc_cookie_invalid

- **GIVEN** Slack responds with HTTP 200 and
  `{"ok":false,"error":"dbsc_cookie_invalid"}`
- **WHEN** `slackapi.Client` classifies the response error
- **THEN** it MUST return `*slackapi.AuthError{Code: "dbsc_cookie_invalid"}`
- **AND** `slackapi.IsAuthError(err)` MUST be `true`

---

### Requirement: Safe CDP Lifecycle (No Blank Tabs, No Tab Closure)

**ID: chrome-tab-transport-FR-005**

Connecting to Chrome and attaching to the Slack tab MUST NOT spawn new browser
tabs (no `about:blank` tab leak). Closing a `chrome.Session` or canceling the
caller's context (for example, on `SIGINT`/`SIGTERM`) MUST release the Go CDP
WebSocket connection without sending `Target.closeTarget`, leaving the user's
Slack tab open and undisturbed.

#### Scenario: Connect and attach create zero new tabs

- **GIVEN** Chrome is running with one Slack tab
- **WHEN** `chrome.Connect` and `session.SlackTransport` run
- **THEN** Chrome MUST NOT open any new `about:blank` target
- **AND** `session.SlackTransport` MUST attach directly to the existing Slack
  tab's `TargetID`

#### Scenario: Session Close leaves user's Slack tab open

- **GIVEN** an active `Session` attached to the user's Slack tab
- **WHEN** `session.Close()` is called or the caller's context is canceled
- **THEN** the CDP connection MUST close without sending `Target.closeTarget`
- **AND** the Slack tab MUST remain open in Chrome

---

### Requirement: Slack API Chrome Client and Cookie Extraction Removal

**ID: chrome-tab-transport-FR-006**

`pkg/slackapi` MUST provide `NewChromeClient(transport http.RoundTripper, opts ...ClientOption) *Client`
with `AuthModeChrome`, which routes all requests through `transport` without
setting `Authorization` or `Cookie` headers. `NewAPIClient` (`AuthModeAPI`)
MUST be retained for bot-token compatibility. All cookie extraction and
cookie-replay code MUST be removed outright from `pkg/chrome` and
`pkg/slackapi`.

#### Scenario: NewChromeClient sends no Authorization or Cookie headers

- **GIVEN** a `slackapi.Client` constructed with `NewChromeClient(fakeTransport)`
- **WHEN** `GetConversationHistory` is called
- **THEN** the `*http.Request` delivered to `fakeTransport.RoundTrip` MUST have
  no `Authorization` header and no `Cookie` header
- **AND** all existing rate-limiting and pagination behavior MUST continue
  working unchanged

---

### Requirement: Collector Wiring and Exit Code Semantics

**ID: chrome-tab-transport-FR-007**

`collector.WireSlackClient` MUST attach to the signed-in Slack tab via
`chrome.Session.SlackTransport`, construct `slackapi.NewChromeClient` with the
workspace's `APIBaseURL()`, validate the session via `ValidateAuth`
(`auth.test`) before returning, and return a non-nil `Close` function on
`SlackClientWire` that `collectRun` defers. `collector.IsAuthError` MUST return
`true` for both `slackapi.IsAuthError` and `chrome.IsAuthError` anywhere in the
unwrap chain.

In `get-out collect`:
- Missing Slack tab, tab on SSO/sign-in page, missing `localConfig_v2` /
  `xoxc-`, `ValidateAuth` failure, or mid-run auth loss MUST exit `4`
  (`ExitAuth`) without advancing checkpoints for unacknowledged records.
- Chrome CDP port unreachable MUST exit `1` (`ExitUnexpected`).

#### Scenario: Collect exits 4 when Slack tab is not signed in

- **GIVEN** Chrome is running on port 9222 with no signed-in Slack tab (or a
  tab bounced to SSO)
- **WHEN** `get-out collect` runs
- **THEN** `collect` MUST fail before opening the SSH tunnel, advance no
  checkpoints, and exit with status `4` (`ExitAuth`)

#### Scenario: Collect exits 1 when Chrome is unreachable

- **GIVEN** Chrome is not running on port 9222
- **WHEN** `get-out collect` runs
- **THEN** `collect` MUST fail before opening the SSH tunnel and exit with
  status `1` (`ExitUnexpected`)

#### Scenario: Collect exits 4 on mid-run sign-out

- **GIVEN** a `collect` run that has already acknowledged conversation A and
  then hits `ErrAuthRedirect`, `ErrNotSignedIn`, HTTP 403, or
  `dbsc_cookie_invalid` on conversation B
- **WHEN** the error propagates through `collector.Run`
- **THEN** `collector.Run` MUST abort immediately, preserve conversation A's
  acknowledged checkpoint, leave conversation B's checkpoint untouched, and
  exit with status `4` (`ExitAuth`)

---

### Requirement: Doctor Check Alignment

**ID: chrome-tab-transport-FR-008**

`get-out doctor` collector check C3 MUST verify the Slack session through the
in-browser `TabTransport` and `slackapi.NewChromeClient(...).ValidateAuth(ctx)`
— the exact path `collect` uses — without extracting cookies or tokens.

#### Scenario: Doctor C3 passes via in-browser transport

- **GIVEN** Chrome is running with a signed-in Slack tab and `auth.test`
  returns `ok: true` for team "Red Hat" and user "jflowers"
- **WHEN** `get-out doctor` runs check C3
- **THEN** C3 MUST pass naming team and user without extracting or logging any
  token or cookie

#### Scenario: Doctor C3 skips when Chrome is unreachable or no Slack tab exists

- **GIVEN** Chrome is unreachable or has no Slack tab
- **WHEN** `get-out doctor` runs check C3
- **THEN** C3 MUST report a skip warning (not pass, not fail) matching the
  existing C3 skip contract

#### Scenario: Doctor C3 fails when Slack tab is not signed in

- **GIVEN** Chrome has a Slack tab that is signed out or fails `auth.test`
- **WHEN** `get-out doctor` runs check C3
- **THEN** C3 MUST fail with remediation `Run: get-out setup-browser`

## MODIFIED Requirements

None (see sibling delta spec `specs/setup-browser/spec.md` for `setup-browser`
modifications).

## REMOVED Requirements

### Requirement: Browser Cookie Extraction (`enterprise-grid-cookies`)

Removed outright (`ExtractCredentials`, `ExtractCredentialsForTeam`,
`extractSlackCookies`, `formatSlackCookies`, `SlackCredentials`,
`CookieHeader`, `NewBrowserClient`, `AuthModeBrowser`, and `Client.cookie`).
Copying cookies out of Chrome is incompatible with Chrome DBSC on Enterprise
Grid workspaces and can trigger session revocation.
