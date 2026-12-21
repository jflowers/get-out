---
topic: release-pipeline
tier: draft
compiled_at: 2026-12-21T23:34:21Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - release-pipeline-20261207T225512-jay-flowers
  - release-pipeline-20261207T225514-jay-flowers
  - release-pipeline-20261207T225515-jay-flowers
---

# release-pipeline

## Release workflow

Since PR #175, get-out has used the SHA-pinned v0.13.0 of `jflowers/ship`’s shared `go-release.yml` workflow. [release-pipeline-20261207T225514-jay-flowers]
From main, dispatch the workflow with `gh workflow run release.yml -f tag=vX.Y.Z`. [release-pipeline-20261207T225514-jay-flowers]
The preflight checks semantic versioning, tag uniqueness, CI status, and the presence of unreleased commits before creating the annotated tag; GoReleaser, `sign-macos`, `publish-cask`, and `verify-tap-install` then run in that order. [release-pipeline-20261207T225514-jay-flowers]
The maintainer runbook is `.agent/workflows/release.md`, which was rewritten in PR #175. [release-pipeline-20261207T225514-jay-flowers]

## Install verification

A Go module whose path lacks the `/v2` suffix, such as `github.com/jflowers/get-out`, cannot be installed with `go install ...@v2.x` because the Go tool requires the major-version path suffix for v2.0.0+ tags. [release-pipeline-20261207T225512-jay-flowers]
Repositories publishing v2.0.0+ tags without changing their module paths must verify installation through another channel, such as a Homebrew tap or a release-asset download. [release-pipeline-20261207T225512-jay-flowers]
The get-out release workflow introduced in PR #175 documents this constraint in a header comment and verifies installation through the Homebrew tap rather than a `go_install` check. [release-pipeline-20261207T225512-jay-flowers]
Mise installs get-out from GitHub release assets. [release-pipeline-20261207T225512-jay-flowers]

## Failure recovery and publish verification

If a run fails after preflight creates the version tag, dispatching it again with the same tag will fail the tag-uniqueness check. [release-pipeline-20261207T225515-jay-flowers]
Document the recovery procedure alongside the normal release steps: remove the failed release and its tag with `gh release delete <tag> --cleanup-tag` before dispatching again. [release-pipeline-20261207T225515-jay-flowers]
Use a real publish run to verify that the tag was created, the release assets were published, and the Homebrew tap update was pushed. [release-pipeline-20261207T225515-jay-flowers]
`goreleaser release --snapshot` skips the GitHub release publisher, so it does not exercise `release.extra_files`. [release-pipeline-20261207T225515-jay-flowers]

## Documentation triage

Treat the workflow migration as an internal release-infrastructure change: the user-facing installation channels remain the `jflowers/tools` tap and the same release archive names. [release-pipeline-20261207T225514-jay-flowers]
No follow-up issue is needed for the README, `AGENTS.md`, website docs, blog, or tutorials. [release-pipeline-20261207T225514-jay-flowers]
