---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T05:00:48Z
identity: test-quality-20261205T050048-jay-flowers
tier: draft
as_of: "get-out@5ca10944d8e32ea584781dba8716ac1ae7445989"
---

To enforce a no-re-read / single-detection-mechanism contract on a function that receives an already-loaded result, mutate or delete the source file between the load and the call, then assert the decision still fires from the loaded result. Loading a file and immediately calling the consumer leaves a re-reading implementation indistinguishable from a compliant one — the test passes either way, and any comment claiming the no-re-read contract is verified becomes misleading. Observed in get-out config-cleanup-v2 (PR #59): TestCheckPlaintextSlackToken's comment said 'the check must not re-read the file (D4)' while every scenario left settings.json untouched on disk between LoadSettings and checkPlaintextSlackToken.
