## ADDED Requirements

None.

## MODIFIED Requirements

### Requirement: setup-browser Step Structure

Previously: Step 4 extracted the `xoxc-` token and `d` cookie from Chrome and
displayed masked token/cookie previews; Step 5 validated the extracted
credentials with `slackapi.NewBrowserClient(token, cookieHeader).ValidateAuth`.

The `setup-browser` command MUST execute 5 active wizard steps in sequence:

1. **Chrome profile** — Check/create dedicated profile directory at
   `~/.get-out/chrome-data/`
2. **Launch Chrome** — Check port, auto-launch if needed (using configured
   `slackWorkspaceUrl`, default `https://app.slack.com`), poll readiness
3. **Slack authentication** — Interactive prompt for user to sign in
4. **Verify Slack tab & workspace** — Connect via CDP, locate an authenticated
   Slack tab, and read non-secret workspace metadata (`TeamID`, `TeamDomain`)
   without extracting or displaying any token or cookie
5. **Validate against Slack API** — Call `ValidateAuth()` (`auth.test`) through
   the in-browser Chrome `TabTransport`, display team/user, and close the CDP
   connection without closing Chrome tabs

#### Scenario: Full successful flow without credential extraction

- **GIVEN** Chrome is running with a signed-in Slack tab
- **WHEN** Steps 4 and 5 of `get-out setup-browser` run
- **THEN** Step 4 MUST report the detected workspace without printing any
  `Token:` or `Cookie:` preview
- **AND** Step 5 MUST execute `auth.test` through `chrome.TabTransport` and
  report `OK (<team> / <user>)`

#### Scenario: Tab not signed in fails Step 4 cleanly

- **GIVEN** Chrome is running with a Slack tab stuck on an SSO/sign-in page or
  missing `localConfig_v2`
- **WHEN** Step 4 of `get-out setup-browser` runs
- **THEN** Step 4 MUST fail with a message explaining that the Slack tab is not
  signed in
- **AND** Step 5 MUST be skipped without sending any Slack API request

## REMOVED Requirements

None.
