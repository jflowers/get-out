## Why

`/speckit.implement` exists to write source code, but its `## Guardrails`
section says "NEVER modify source code". It carries the block meant for the
spec-phase commands. An agent running the command gets contradictory
instructions and may refuse the work.

uf now defines a separate block for this command in `/uf.init` Step 6. This
repo still has the old one.

## What Changes

Replace the `## Guardrails` section of
`.opencode/commands/speckit.implement.md` with the implementation block from
`/uf.init` Step 6, word for word.

## Capabilities

### New Capabilities
- None

### Modified Capabilities
- `speckit-implement-guardrails`: the guardrails allow source changes within
  the active feature's plan

### Removed Capabilities
- None

## Impact

One agent prompt. No Go code, tests, CI or configuration change.

## Constitution Alignment

### I. Autonomous Collaboration

**Assessment**: PASS. The command still works from `tasks.md`.

### II. Composability First

**Assessment**: N/A. No dependency is added; Dewey is already configured here.

### III. Observable Quality

**Assessment**: PASS. The command must now run `/uf.review-council` before
completing implementation.

### IV. Testability

**Assessment**: N/A. No runtime code changes.
