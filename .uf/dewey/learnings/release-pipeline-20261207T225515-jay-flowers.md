---
tag: release-pipeline
author: jay-flowers
category: gotcha
created_at: 2026-12-07T22:55:15Z
identity: release-pipeline-20261207T225515-jay-flowers
tier: draft
as_of: "get-out@2ce381a7afe38d2aec240894b8e74da6eec31b2d"
---

When a release pipeline's preflight creates the version tag (e.g. ship's go-release.yml), a failed run cannot simply be re-dispatched: the tag-uniqueness preflight rejects the retry. Document a recovery path (delete the tag and release with `gh release delete <tag> --cleanup-tag`) alongside the happy-path runbook, and verify multi-stage external side effects (tag, release assets, Homebrew tap push) on a real publish run rather than `goreleaser release --snapshot`, which skips the GitHub release publisher and thus never exercises `release.extra_files`.
