## Why

`get-out` currently signs in to Slack by reading the `xoxc-` session token from
`localStorage` and copying `slack.com` cookies out of Chrome over CDP
(`pkg/chrome/token.go`), then replaying those credentials from Go's own
`net/http` client against `https://slack.com/api/...` (`pkg/slackapi/client.go`).

On Slack Enterprise Grid workspaces protected by Chrome's Device Bound Session
Credentials (DBSC) — such as Red Hat's Enterprise Grid org (`E030G10V24F`) —
copying cookies out of Chrome fails by design:

1. Sending only the `d` cookie returns HTTP 403 with an empty body (#196) or
   `dbsc_cookie_invalid`.
2. Chrome binds the short-lived session cookie to a hardware-backed private key
   that never leaves Chrome and rotates it every few minutes. Even copying all
   `slack.com` cookies (#197) yields a snapshot that expires quickly and cannot
   be renewed outside Chrome.
3. Replaying stale or incomplete credentials outside Chrome causes Slack to
   answer `invalid_auth` and terminate the browser's Slack session — signing
   out the dedicated `get-out` Chrome profile mid-backfill.

A multi-day backfill makes thousands of API calls, so any design that copies
session cookies out of Chrome will repeatedly fail and trigger sign-outs.

Executing Slack API requests **inside the signed-in Chrome tab** via CDP
`Runtime.evaluate` calling the tab's own `fetch(..., { credentials: "include" })`
solves this cleanly:

- Chrome attaches all cookies and refreshes the DBSC-bound cookie itself.
- The `xoxc-` token is read from `localStorage` inside the tab and sent in the
  form body (matching Slack's own web client), so **neither the token nor any
  cookie ever leaves Chrome or enters Go memory**.
- Wrapping this execution in an `http.RoundTripper` underneath `pkg/slackapi`
  preserves rate limiting, pagination, `pkg/collector`, Granite Guardian
  redaction, SSH push, and everything on `lap1`.

This supersedes `openspec/changes/enterprise-grid-all-cookies` (#196/#197).

## What Changes

- **`pkg/chrome` — In-browser `http.RoundTripper` (`TabTransport`)**:
  - Replace credential extraction with an in-browser Slack API transport that
    runs `fetch` inside the signed-in Slack tab via CDP `Runtime.evaluate`
    (`awaitPromise: true`).
  - Read `xoxc-` from `localStorage.getItem('localConfig_v2')` **inside the
    tab** on each request and send it in the `application/x-www-form-urlencoded`
    POST body; never copy `xoxc-` or cookies into Go memory.
  - Use `credentials: "include"` and `redirect: "manual"`, bounding each call
    with an in-page `AbortController` timeout and a 10 MiB response size cap.
  - Perform passive pre-flight discovery before any API call: list targets via
    `/json/list`, attach directly to the authenticated Slack page target
    (eliminating the `about:blank` tab leak in `chrome.Connect`), exclude
    sign-in/SSO bounce URLs, and read only non-secret workspace metadata
    (`TeamID`, `TeamDomain`, `TeamURL`, `HasToken`).
  - Export typed auth errors (`ErrNoSlackTab`, `ErrNotSignedIn`,
    `ErrAuthRedirect`) and `IsAuthError(err)` so callers distinguish Chrome
    unreachability (exit 1) from unauthenticated/missing Slack sessions (exit 4).
  - Remove cookie and token extraction outright (`SlackCredentials`,
    `ExtractCredentials`, `ExtractCredentialsForTeam`, `extractSlackCookies`,
    `formatSlackCookies`, `Session.Token`, `Session.Cookie`).
- **`pkg/slackapi` — Chrome transport client & auth error classification**:
  - Replace `NewBrowserClient(token, cookie)` / `AuthModeBrowser` and the
    `Cookie` header path with `NewChromeClient(transport http.RoundTripper, opts ...ClientOption)` (`AuthModeChrome`). Retain `NewAPIClient` (`AuthModeAPI`) for bot-token compatibility.
  - Classify `dbsc_cookie_invalid`, HTTP `401`, HTTP `403`, and `3xx` responses
    as `*AuthError` before JSON unmarshaling.
- **`pkg/collector` & `internal/cli` — Migrate all three callers**:
  - Update `collector.WireSlackClient` to attach to the Slack tab, build a
    `slackapi.NewChromeClient` targeting the workspace API origin, run
    `ValidateAuth` (`auth.test`) at startup, and return a `Close` cleanup hook
    that detaches cleanly without sending `Target.closeTarget`.
  - Extend `collector.IsAuthError` to recognize `chrome.IsAuthError(err)` so
    missing/unauthenticated Slack tabs and mid-run SSO bounces exit `4`
    (`ExitAuth`), while Chrome/CDP connection failures stay exit `1`
    (`ExitUnexpected`).
  - Migrate `doctor` (check C3) and `setup-browser` (Steps 4–5) to the same
    in-browser transport so no CLI command ever copies cookies out of Chrome.
    Remove token/cookie previews from `setup-browser` output.
- **Constitution & documentation**:
  - Amend Constitution Principle IV (and VI) in `.specify/memory/constitution.md`
    to reflect in-browser CDP `fetch` execution with zero credential extraction.
  - Update `README.md` and `AGENTS.md` (including guidance on Enterprise Grid
    start URLs and disabling Chrome Memory Saver for long backfills).

## Capabilities

### New Capabilities

- `chrome-tab-transport`: Execute Slack Web API requests inside an
  authenticated Chrome Slack tab through a CDP-backed `http.RoundTripper`,
  reading `xoxc-` in-page so credentials never leave Chrome, with passive
  pre-flight checks and fail-fast auth error classification.

### Modified Capabilities

- `setup-browser`: Steps 4 and 5 verify an authenticated Slack tab and validate
  the session via the in-browser Chrome transport instead of extracting and
  displaying `xoxc-` tokens and `d` cookies.

### Removed Capabilities

- `enterprise-grid-cookies` / browser cookie extraction: Removed outright per
  the Zero-Waste Mandate. Copying `slack.com` cookies out of Chrome fails under
  DBSC and can trigger session revocation.

## Impact

- `pkg/chrome/`: New `transport.go` (`TabTransport`, `TabExecutor`,
  `WorkspaceInfo`, `DiscoverWorkspace`, `SlackTransport`, typed auth errors);
  `chrome.go` attaches directly to existing targets without spawning blank tabs
  and closes the allocator cleanly without closing user tabs; `token.go`
  stripped of all cookie/token extraction (replaced by non-secret workspace
  discovery).
- `pkg/slackapi/`: `client.go` replaces `NewBrowserClient` / `AuthModeBrowser`
  / `cookie` field with `NewChromeClient` / `AuthModeChrome`, and classifies
  HTTP 401/403/3xx before JSON decoding; `errors.go` adds
  `dbsc_cookie_invalid` as an auth error.
- `pkg/collector/`: `collector.go` updates `SlackClientWire` (adds `Close`) and
  `WireSlackClient` (runs `ValidateAuth` over the in-browser transport);
  `errors.go` extends `IsAuthError` to cover `chrome.IsAuthError`.
- `internal/cli/`: `collect.go` defers `wire.Close()`; `selfservice.go` updates
  `doctor` C3 and `setup-browser` Steps 4–5 to use the in-browser transport and
  removes `extractedCreds` and token/cookie previews.
- `.specify/memory/constitution.md`, `README.md`, `AGENTS.md`: Updated to match
  the in-browser execution model.
- Website: unbound-force/website#826 tracks the post-merge documentation work
  (setup guide, collect troubleshooting, doctor docs, and blog/tutorial
  opportunities), filed before merge per the docs gate.
- No new external Go dependencies: `gobwas/ws` (already an indirect dependency
  via `chromedp`) is promoted to a direct `require` for the hermetic CDP
  stand-in test; production code uses existing `chromedp` / `cdproto/runtime`
  and stdlib `net/http`.
- Operator-visible: `collect` depends on the Slack tab staying alive and signed
  in for the duration of a run; if the tab is not signed in or signs out
  mid-run, `collect` stops cleanly with exit `4` without sending unauthenticated
  calls, and resumes from the ack-gated checkpoint on the next run.

## Constitution Alignment

Assessed against the Unbound Force org constitution and project constitution
(`.specify/memory/constitution.md`).

### I. Autonomous Collaboration (Org)

**Assessment**: PASS — collector and archive server continue to communicate
only through the `POST /ingest` contract and WORM raw JSONL records; changing
the Slack HTTP transport on the collector host introduces no coupling to `lap1`.

### II. Composability First (Org)

**Assessment**: PASS — `TabTransport` implements Go's standard
`http.RoundTripper` interface behind a narrow `TabExecutor` seam, keeping
`pkg/chrome`, `pkg/slackapi`, and `pkg/collector` independently usable with no
new external dependencies.

### III. Observable Quality (Org)

**Assessment**: PASS — startup and mid-run auth failures surface deterministically
with exit code `4` (`ExitAuth`), while Chrome CDP unreachability stays exit `1`
(`ExitUnexpected`), and error messages name the failure phase without leaking
any secret material.

### IV. Testability (Org)

**Assessment**: PASS — isolating CDP `Runtime.evaluate` behind `TabExecutor`
makes `TabTransport`, `WorkspaceInfo` discovery, redirect/status/timeout
handling, `slackapi.NewChromeClient`, `collector.WireSlackClient`, and `doctor`
/ `setup-browser` 100% unit-testable in isolation without a live Chrome process.

### Project Principles (`.specify/memory/constitution.md`)

- **I. Collector Extraction (Chrome CDP)**: PASS — continues attaching to the
  dedicated headed Chrome profile (`~/.get-out/chrome-data/`) via CDP with no
  manual OAuth/API key setup.
- **II. Go-First Architecture**: PASS — pure Go using existing `chromedp` and
  stdlib `net/http`; minimal in-page JS snippet only to invoke `window.fetch`
  and read `localStorage` inside Chrome.
- **III. Stealth & Reliability**: PASS — requests originate from the real headed
  Chrome tab with genuine browser cookies, TLS fingerprint, headers, and DBSC
  refresh; rate-limit exponential backoff in `pkg/slackapi` is preserved.
- **IV. Browser-Session API Extraction**: PASS (requires constitution amendment)
  — Principle IV currently specifies extracting `xoxc` and `xoxd` cookies; this
  change amends Principle IV to in-browser API execution via CDP `fetch`, which
  fulfills the same goal without breaking DBSC sessions.
- **V. Concurrency & Resilience**: PASS — ack-gated `collector-state.json`
  guarantees clean resume after an exit-4 auth stop or Chrome restart; 429
  backoff is preserved.
- **VI. Security First**: PASS — strictly stronger than today: `xoxc-` tokens
  and Slack cookies never leave Chrome and never enter `get-out` memory, logs,
  or error messages.
- **VII–X (WORM JSONL, Redaction-Before-Push, Read-Only Agent Access, Two-Layer
  Access Control)**: N/A — transport swap sits strictly upstream of collection
  and redaction; archive and MCP layers are untouched.
- **XI. Documentation Maintenance**: PASS — tasks include updating
  `constitution.md`, `README.md`, and `AGENTS.md`.
