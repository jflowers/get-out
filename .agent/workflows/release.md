---
description: How to create a new release of get-out
---

# Release Process

Releases run through `.github/workflows/release.yml`, which calls
jflowers/ship's shared `go-release.yml`. Don't create or push tags
yourself: the workflow's preflight creates the tag once its checks pass.

## Prerequisites
- Changes merged to `main`
- `CI OK` passed on `main`'s HEAD

## Steps

### 1. Pick the version

Use semantic versioning (`vMAJOR.MINOR.PATCH`):
- **Major** (v2.0.0): Breaking changes
- **Minor** (v1.1.0): New features, backward compatible
- **Patch** (v1.0.1): Bug fixes only

### 2. Run the release

```bash
gh workflow run release.yml --repo jflowers/get-out -f tag=v2.0.0
```

The run, in order:
- **Preflight**: semver, tag uniqueness, `CI OK` on HEAD, unreleased
  commits; creates the annotated tag
- **GoReleaser**: macOS + Linux (amd64/arm64) archives, checksums, cosign
  signatures, SBOMs, and a GitHub Release with grouped notes
- **Sign macOS**: Developer ID signing and notarization of the darwin
  archives, with `checksums.txt` rewritten to match
- **Publish cask**: `Casks/get-out.rb` in `jflowers/homebrew-tools`, with
  the signed checksums, after `brew audit`
- **Verify**: `brew install --cask` from the tap, then `get-out --version`

### 3. Verify release

```bash
gh run watch --repo jflowers/get-out "$(gh run list --repo jflowers/get-out --workflow release.yml --limit 1 --json databaseId --jq '.[0].databaseId')"
```

Check: https://github.com/jflowers/get-out/releases
