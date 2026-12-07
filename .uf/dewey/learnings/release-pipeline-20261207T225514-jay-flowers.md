---
tag: release-pipeline
author: jay-flowers
category: context
created_at: 2026-12-07T22:55:14Z
identity: release-pipeline-20261207T225514-jay-flowers
tier: draft
as_of: "get-out@2ce381a7afe38d2aec240894b8e74da6eec31b2d"
---

get-out's release process runs through jflowers/ship's shared go-release.yml (v0.13.0, SHA-pinned) since PR #175: `gh workflow run release.yml -f tag=vX.Y.Z` dispatched from main, ship's preflight creates the annotated tag after semver/tag-uniqueness/CI-OK/unreleased-commit checks, then GoReleaser, sign-macos, publish-cask, and verify-tap-install follow. The maintainer runbook is `.agent/workflows/release.md`, rewritten in the same PR. For documentation triage such release-infra changes are internal-only: the user-facing install path (jflowers/tools tap plus identically-named release archives) is unchanged, so no README/AGENTS.md/website-docs/blog/tutorial issue is warranted.
