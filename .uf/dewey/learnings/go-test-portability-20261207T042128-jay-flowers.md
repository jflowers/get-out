---
tag: go-test-portability
author: jay-flowers
category: gotcha
created_at: 2026-12-07T04:21:28Z
identity: go-test-portability-20261207T042128-jay-flowers
tier: draft
as_of: "get-out@26598e6180f3d693a5b4c5145a49fd5ea9002706"
---

On macOS, t.TempDir() lives behind the /var → /private/var symlink, so byte-for-byte path assertions against code that canonicalizes (e.g. build.CanonicalPath / filepath.EvalSymlinks) fail locally while passing on Linux CI (where canonicalize is a no-op). The get-out ingest tests solve this with a canonicalize(t, path) test helper that derives expected values through the SAME guard/resolver the code under test delegates to, so comparisons are canonical-to-canonical. Related wrinkle: two components may agree only in the resolved spelling — e.g. build canonicalizes an expanded ~ while serve keeps the Clean-only form — so fixtures should pin the symlink-resolved spelling of the temp dir to make all consumers agree byte-for-byte.
