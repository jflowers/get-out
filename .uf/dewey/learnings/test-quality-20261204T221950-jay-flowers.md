---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-04T22:19:50Z
identity: test-quality-20261204T221950-jay-flowers
tier: draft
as_of: "get-out@ab8cf437fb70a8d2a60b39bfe8c62609f4e4a53b"
---

Pure allow-list validators (isValidPort, isAllowListedSegment, isLoopbackHost, hasWhitespaceOrControl) that are only indirectly tested via composite Validate hide boundary regressions; promote them to direct table-driven unit tests (Fix Strategy add_tests, Q3 quick wins) so boundary values (0, 65535, '+22', multi-byte UTF-8, empty segment) are locked. Observed in get-out pkg/config/types.go code review.
