---
tag: security
author: jay-flowers
category: pattern
created_at: 2026-12-19T21:28:31Z
identity: security-20261219T212831-jay-flowers
tier: draft
as_of: "get-out@0126c6139cb75b4e6e9051b9696733eae3479233"
---

Zero-credential Chrome transport (TabTransport over CDP Runtime.evaluate + window.fetch with credentials:include) eliminates cookie/token exfiltration to Go memory and preserves DBSC-managed session integrity; paired with in-page has_token boolean and workspace-only metadata it satisfies constitution VI without breaking Enterprise Grid DBSC rotation.
