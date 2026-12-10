# Enterprise Grid cookies — spec

## Requirements

<!-- MP-014: FR-001 through FR-005 allocated -->

### FR-001 Extract all Slack cookies

`extractSlackCookies` (renamed from `extractSlackCookie`) MUST collect
every cookie whose domain contains `slack.com` from the browser tab
and return them as a formatted cookie header string
(`name=value; name=value`). Cookie values MUST be URL-decoded before
formatting, since CDP returns them URL-encoded but the HTTP Cookie
header expects decoded values. The `d` cookie MUST still be identified
and returned separately for display purposes.

### FR-002 SlackCredentials carries the full cookie header

`SlackCredentials` gains a `CookieHeader string` field containing the
formatted header from FR-001. The existing `Cookie string` field is
retained with the `d`-cookie value only, for preview display in
`setup-browser` and logging. Both `ExtractCredentials` and
`ExtractCredentialsForTeam` populate both fields.

### FR-003 Slack API client sends all cookies

`NewBrowserClient` accepts the full cookie header (its `cookie`
parameter now carries the formatted header, not just the `d` value).
`doRequest` and `DownloadFile` set `Cookie` to the value as-is,
without prepending `d=`. The `d=` prefix is removed.

### FR-004 Callers pass the full header

`pkg/collector.WireSlackClient`, `slackValidateAuth` in
`internal/cli/selfservice.go`, and `setup-browser` Step 5 all pass
`creds.CookieHeader` instead of `creds.Cookie` to
`NewBrowserClient`.

### FR-005 Backward-compatible error on missing d cookie

If no `d` cookie is found among the slack.com cookies,
`extractSlackCookies` MUST return an error (the same error text as
today: "no 'd' cookie found for slack.com"). Other cookies may be
absent without error.

## Edge cases

- **Non-Enterprise workspaces:** sending all cookies is harmless; the
  `d` cookie alone was sufficient but additional cookies are ignored.
- **URL-encoded cookie values:** CDP returns values like `%3D` for
  `=`; they must be decoded before the Cookie header.
- **Empty cookie jar:** returns the same error as today.
