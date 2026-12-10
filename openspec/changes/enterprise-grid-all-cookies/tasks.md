# Tasks

- [x] T001: Rename `extractSlackCookie` → `extractSlackCookies`, return `(dValue, cookieHeader, error)`
- [x] T002: Add `CookieHeader` field to `SlackCredentials`; populate in both `ExtractCredentials` and `ExtractCredentialsForTeam`
- [x] T003: Change `doRequest` and `DownloadFile` to send cookie as-is (remove `d=` prefix)
- [x] T004: Update `WireSlackClient` to pass `CookieHeader`
- [x] T005: Update `slackValidateAuth` and `setup-browser` Step 5 to pass `CookieHeader`
- [x] T006: Update `pkg/chrome` tests
- [x] T007: Update `pkg/slackapi` tests
- [x] T008: CI parity
