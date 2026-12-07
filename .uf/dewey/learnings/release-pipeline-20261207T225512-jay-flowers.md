---
tag: release-pipeline
author: jay-flowers
category: gotcha
created_at: 2026-12-07T22:55:12Z
identity: release-pipeline-20261207T225512-jay-flowers
tier: draft
as_of: "get-out@2ce381a7afe38d2aec240894b8e74da6eec31b2d"
---

A Go module whose path lacks the /v2 suffix (e.g. github.com/jflowers/get-out) cannot be installed with `go install ...@v2.x` — the go tool requires the major-version path suffix for v2.0.0+ tags. get-out's release workflow (PR #175) documents this in a header comment and verifies releases by installing from the Homebrew tap instead of a go_install check; mise installs from GitHub release assets. Any repo releasing v2.0.0+ tags without re-pathing its module must route install verification through non-go-install channels (tap install, release-asset download).
