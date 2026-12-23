---
tag: collector
author: jay-flowers
category: gotcha
created_at: 2026-12-23T19:29:15Z
identity: collector-20261223T192915-jay-flowers
tier: draft
as_of: "get-out@1172c1be3980a0efcae4a563282e70a5fe74cc13"
---

pkg/collector walkHistory applies collectSince through keep() before the emit loop, which makes the date stricter than historyWindow.oldest: the oldest bound has exceptions (edited messages re-emit, late replies re-fetch threads) while the date has none. Regression tests for such a filter must cover first, incremental, and full walks separately — each walk type reaches those exceptions through a different code path, so a single-walk test can pass while another walk type still lets the exception override the date. TestCollect_Since_NoExceptionForEditsOrThreads demonstrates the matrix as subtests.
