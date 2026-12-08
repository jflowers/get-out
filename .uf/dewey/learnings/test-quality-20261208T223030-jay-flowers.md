---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-08T22:30:30Z
identity: test-quality-20261208T223030-jay-flowers
tier: draft
as_of: "get-out@c759db6c61bf34531a071b281ce7d1d04bf9d2cf"
---

When a PR changes a behavioral constant (a timeout, a default model name), two verification steps are routinely skipped and both bit get-out PR #177 (30 s → 10 min classify timeout, granite-guardian → granite3-guardian): (1) the defaults test must assert the new value as a literal — asserting r.field != pkgConst is tautological (constant compared to itself) and cannot detect drift, and in #177 the default classify timeout had no assertion at all while tasks.md claimed "tests" for it; (2) grep the package for every rendering of the old value, including hyphenated and adjectival spellings — #177 updated "30 seconds"/"30 s" comment references but missed RedactBatch's error-taxonomy comment saying "the 30-second wall clock", leaving documentation that contradicts the code. A defaults test with a literal want forces step 1 mechanically: writing `want: 10 * time.Minute` next to a comment still describing 30 seconds is impossible to miss.
