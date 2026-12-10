# Enterprise Grid: send all Slack cookies

## Problem

`pkg/chrome/token.go` extracts only the `d` cookie from the browser
session, and `pkg/slackapi/client.go` sends only `Cookie: d=<value>`.
On Slack Enterprise Grid workspaces (team IDs starting with `E`), the
API returns HTTP 403 with an empty body when only the `d` cookie is
present. The empty body causes `json.Unmarshal` to fail with
"unexpected end of JSON input".

This blocks `setup-browser` (Step 5), `doctor` (C3 token check), and
`collect` (all API calls) on Enterprise Grid workspaces.

## Cause

Enterprise Grid sessions require additional session cookies beyond `d`
for API authentication. Testing confirmed that sending all slack.com
cookies from the browser tab makes `auth.test` return 200 OK, while
sending only `d` returns 403 regardless of token format (Bearer header
or POST body) or cookie encoding (URL-encoded or decoded).

## Approach

1. `pkg/chrome/token.go`: extract all slack.com cookies and format them
   as a `name=value; name=value` cookie header string
2. `SlackCredentials`: add a `CookieHeader` field carrying all cookies;
   keep `Cookie` as the `d`-cookie value for display/logging
3. `pkg/slackapi/client.go`: in browser mode, send the full cookie
   header instead of only `d=<value>`
4. Update all callers (`pkg/collector`, `internal/cli`) to pass the
   full cookie header

## Constitution alignment

Constitution VIII Redaction-Before-Push is unaffected: the cookie
change is in the transport layer below the redaction pipeline.
