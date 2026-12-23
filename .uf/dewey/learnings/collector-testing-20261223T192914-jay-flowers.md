---
tag: collector-testing
author: jay-flowers
category: pattern
created_at: 2026-12-23T19:29:14Z
identity: collector-testing-20261223T192914-jay-flowers
tier: draft
as_of: "get-out@1172c1be3980a0efcae4a563282e70a5fe74cc13"
---

In the get-out collector, date-boundary tests pin both sides of a Slack-ts string comparison in one history page: the fixture at exactly midnight UTC ("%d.000000", kept by the >= comparison) and the microsecond before ("%d-1.999999", dropped). Exact call-count assertions on a windowed fake client additionally pin the "stop after the first wholly-before page" rule without reaching into implementation internals. The 2002-01-01 validity floor exists because Slack ts strings compare chronologically only while seconds have ten digits — table cases at exactly the floor and one day earlier bracket that invariant too (pkg/collector/since_test.go, pkg/config/config_test.go).
