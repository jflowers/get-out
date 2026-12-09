---
tag: content-pipeline
author: jay-flowers
category: context
created_at: 2026-12-09T20:45:33Z
identity: content-pipeline-20261209T204533-jay-flowers
tier: draft
as_of: "get-out@10f37b30f4a6a4b12b35922f45490531ff3ae0fd"
---

get-out website-documentation gate precedent map (verified 2026-12-09 during PR #188 review): the unbound-force/website carries get-out documentation — open issue #505 tracks CLI-reference, installation/OAuth, and export-workflow updates from the Drive removal, and the 009 semantic-search code-review loop resolved its documentation-gate findings by filing #534 (docs), #535 (blog), #536 (tutorial) before merge. specs/007-v2-cli-roles/spec.md's Documentation Impact states the trigger rule for onboarding-surface CLI changes: "a GitHub issue in unbound-force/website MUST be filed before the implementing PR merges." The contrary exemption declared in specs/006-ingest-append-only-receiver/plan ("no website page documents it") predates #505's CLI-reference coverage and no longer holds. Curator reviews of operator-visible get-out CLI changes should duplicate-check the open website issues (#505, #534-era) and require a pre-merge tracking issue for changed workflows; bug-fix-class changes with no new command, capability, or workflow pattern stay below the blog/tutorial thresholds.
