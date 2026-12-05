---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-05T08:12:17Z
identity: test-quality-20261205T081217-jay-flowers
tier: draft
as_of: "get-out@b020a1ab02d26c32ab25ad385d6d808b94e35f4a"
---

When a package validates every shape-constrained input (IDs, timestamps) with dedicated malformed-input tests, audit the option structs for shape-constrained fields the envelope missed — optional filter fields are the usual escape. In get-out's pkg/store, SearchOptions.Since/Until were documented as canonical seconds.microseconds text but neither validated nor malformed-tested, while the parallel optional field thread_ts was both validated and tested at write and GetThread validated its thread_ts at read. On SQLite schemas that store ts as TEXT and compare range bounds lexicographically, a non-canonical bound (e.g. an RFC 3339 timestamp) silently empties the result set (Since) or unbounds it to match everything (Until) instead of erroring. The check: grep every option-struct GoDoc for shape claims, then confirm each claimed shape has both a validation site and a malformed-input test case.
