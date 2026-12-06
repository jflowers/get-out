---
tag: testing-patterns
author: jay-flowers
category: pattern
created_at: 2026-12-06T06:19:31Z
identity: testing-patterns-20261206T061931-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
---

Prove validate-before-query ordering behaviorally with a closed store, without mocks or instrumentation: construct the view, close the underlying store handle, then call the surface under test twice — once with a malformed input (it must fail with the validation error, never the store's closed-handle error, proving validation ran before any SQL) and once with a well-formed input (it must fail with the closed-handle error, proving the query path is reached only after validation). jflowers/get-out uses the technique in pkg/mcpserver/tools_user_test.go, pkg/mcpserver/tools_errors_test.go (cross-tool FR-006 matrix), and pkg/store/aroundts_test.go (TestGetAroundTSContext_InjectionPayloadRejectedBeforeSQL, proving injection payloads never reach SQL); it requires only that the store surfaces a distinctive closed-handle error text. It turns an ordering claim that is normally only a code comment into an executable assertion. (Submitted by divisor-testing reviewing opsx/pkg-mcpserver-get-out-serve-read-only-mc, 2026-12-06, dispatch 97c94ca0.)
