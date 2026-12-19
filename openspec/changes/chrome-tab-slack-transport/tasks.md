<!--
  [P] marks tasks eligible for parallel execution.
  Add [P] when a task: (a) touches different files from
  other [P] tasks in the group, (b) has no dependency
  on prior tasks in the group, (c) can safely execute
  without ordering constraints.
  Do NOT add [P] when tasks modify the same file —
  parallel workers will cause merge conflicts.
  Tasks without [P] run sequentially first, then [P]
  tasks run in parallel.
-->

## 1. Pre-Implementation Verification

- [x] 1.1 Verify in-tab `fetch` behavior on the signed-in Enterprise Grid Chrome tab (verified 2026-12-18: tab settles on `https://app.slack.com/client/E030G10V24F/...`; `localConfig_v2` lives on `app.slack.com` with `team.url = https://redhat.enterprise.slack.com/`; `_x_gantry=true` is required for CORS with `credentials: "include"` and makes both `auth.test` and `conversations.history` return HTTP 200 `{ ok: true }`)
- [x] 1.2 Verify `chromedp` v0.14.2 remote-allocator lifecycle: discovered `allocCancel()` sends `Target.closeTarget` and closes the Slack tab; verified `GET /json/version` + `GET /json/list` + `chromedp.DialContext(ctx, target.WebSocketDebuggerURL)` + `conn.Close()` spawns zero `about:blank` tabs (`Before: 2 -> During: 2`) and closes zero tabs on detach (`After: 2`)

## 2. `pkg/chrome` In-Browser Transport & Cookie Extraction Removal

- [x] 2.1 Refactor `pkg/chrome/chrome.go`: connect via `/json/version` + direct page WebSocket (`chromedp.DialContext`) without calling `chromedp.NewContext(allocCtx)` (eliminating the blank-tab leak); add `IsAuthenticatedSlackURL` excluding `/signin`, `/sso/`, `/ssb/`, `/workspace-signin`, `/get-started`, and bare `https://app.slack.com/`; implement safe `Session.Close()` that closes only client WebSocket connections without sending `Target.closeTarget`; remove `Session.Token` and `Session.Cookie` fields
- [x] 2.2 Replace `pkg/chrome/token.go` with `pkg/chrome/workspace.go`: non-secret workspace discovery (`WorkspaceInfo` with `TeamID`, `TeamDomain`, `TeamURL`, `APIBaseURL()`, `DiscoverWorkspace`), typed auth errors (`ErrNoSlackTab`, `ErrNotSignedIn`, `ErrAuthRedirect`, `IsAuthError`), and remove `SlackCredentials`, `ExtractCredentials`, `ExtractCredentialsForTeam`, `extractSlackCookies`, `formatSlackCookies`, and `cdproto/network`
- [x] 2.3 Create `pkg/chrome/transport.go`: implement `TabExecutor` interface, production `cdpConnExecutor` (`Runtime.evaluate` over `chromedp.DialContext` with `AwaitPromise: true`, `ReturnByValue: true`), `TabTransport` implementing `http.RoundTripper` (mutex serialization, Slack HTTPS URL guard, stripping Go `Cookie`/`Authorization` headers, `?_x_gantry=true`, in-page `localConfig_v2` `xoxc-` read + form-body injection, `credentials: "include"`, `redirect: "manual"`, `AbortController` deadline timeout, 10 MiB body cap, `Retry-After`/`Content-Type` header forwarding, `not_signed_in`/`auth_redirect`/`timeout` mapping, and mid-run target-loss detection), plus `(s *Session) SlackTransport(ctx)`
- [x] 2.4 Update `pkg/chrome/chrome_test.go` and add `pkg/chrome/transport_test.go`: remove `formatSlackCookies`/`SlackCredentials` tests; add table-driven unit tests for `IsAuthenticatedSlackURL`, `DiscoverWorkspace`, `WorkspaceInfo.APIBaseURL`, `TabTransport.RoundTrip` (200 JSON, 429 + `Retry-After`, `opaqueredirect`/3xx → `ErrAuthRedirect`, missing in-page `xoxc-` → `ErrNotSignedIn`, non-Slack URL refusal, Go `Cookie`/`Authorization` stripping, deadline/timeout abort, 10 MiB cap, and zero-secret error hygiene)

## 3. `pkg/slackapi` Chrome Client & Auth Error Classification

- [x] 3.1 [P] Update `pkg/slackapi/errors.go` and `pkg/slackapi/errors_test.go`: add `ErrCodeDBSCCookieInvalid = "dbsc_cookie_invalid"` and classify it as `*AuthError` in `classifyError` and `IsAuthError`
- [x] 3.2 [P] Update `pkg/slackapi/client.go` and `pkg/slackapi/client_test.go`: replace `AuthModeBrowser` / `NewBrowserClient(token, cookie)` / `Client.cookie` with `AuthModeChrome` / `NewChromeClient(transport http.RoundTripper, opts ...ClientOption)`; send `Authorization` only in `AuthModeAPI`; classify HTTP `401`, `403`, and `3xx` as `*AuthError` before `json.Unmarshal`; update tests to exercise `NewChromeClient` and HTTP 401/403/3xx auth classification

## 4. `pkg/collector` & `internal/cli` Caller Migration

- [x] 4.1 Update `pkg/collector/errors.go` and `pkg/collector/errors_test.go`: extend `collector.IsAuthError` to recognize `chrome.IsAuthError` across wrapped error chains while keeping Chrome connection errors non-auth
- [x] 4.2 Update `pkg/collector/collector.go` and `pkg/collector/collector_test.go`: add `Close func()` to `SlackClientWire`; update `WireSlackClient` to attach via `session.SlackTransport`, build `slackapi.NewChromeClient` with `slackapi.WithBaseURL(ws.APIBaseURL())`, run `ValidateAuth(ctx)` before returning, and close the session on failure; remove `newBrowserSlackClient` cookie-header test and add unit tests for the new wiring seam and `ValidateAuth` fail-fast
- [x] 4.3 [P] Update `internal/cli/collect.go` and collect CLI tests: defer `wire.Close()` in `collectRun`; verify exit `4` (`ExitAuth`) for missing/unsigned-in Slack tab, SSO redirect, `ValidateAuth` failure, and mid-run sign-out, and exit `1` (`ExitUnexpected`) for unreachable Chrome CDP
- [x] 4.4 [P] Update `internal/cli/selfservice.go` and `internal/cli/selfservice_test.go`: migrate `doctor` check C3 (`checkTokenValid`) and `setup-browser` Steps 4–5 to `SlackTransport` + `slackapi.NewChromeClient(...).ValidateAuth`; remove `extractedCreds`, `slackValidateAuth(token, cookie)`, and token/cookie preview lines; verify no secrets appear in output and C3 skip/fail/pass behavior is preserved

## 5. Constitution, Documentation & Verification

- [x] 5.1 [P] Amend `.specify/memory/constitution.md`: update Principle IV (Browser-Session API Execution via CDP `fetch`, no credential extraction) and Principle VI (Slack credentials never leave Chrome); bump Last Amended note
- [x] 5.2 [P] Update `README.md` and `AGENTS.md`: document the in-browser Chrome transport, removal of cookie extraction, recommended Enterprise Grid `slackWorkspaceUrl` start URL, and Chrome Memory Saver guidance for multi-day backfills
- [x] 5.3 Verify constitution alignment against all principles in `proposal.md` (confirm zero cookie/token extraction remains anywhere in `pkg/` or `internal/cli/`, no `network.GetCookies` calls remain, `go build -v ./...`, `go vet ./...`, and `go test -race -count=1 ./...` all pass)
