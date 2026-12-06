---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-06T04:47:55Z
identity: test-quality-20261206T044755-jay-flowers
tier: draft
as_of: "get-out@1f23a40cee32b1ad3e76db5df9915d1ce17acaba"
---

An injectable seam that ignores its contract parameters leaves those parameters unpinned. In get-out PR #87, the withDialFunc test fake received the timeout parameter but recorded only the dialed address, so all six FR-008 timeout literals could regress silently while the seam looked covered. Pattern: when a production seam passes a contract value (timeout, retry count, deadline) as a parameter, have the fake record that argument and assert it alongside the call count. Where the value is an inline literal rather than a parameter, a source-scan guard test (scan the .go source for the literal at test time — precedent: TestStatus_UsesRealStateStore) pins it without any seam change.
