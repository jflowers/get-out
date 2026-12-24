## Why

`/speckit.implement` exists to write source code, but its `## Guardrails`
section says "NEVER modify source code". It carries the block meant for the
spec-phase commands. An agent running the command gets contradictory
instructions and may refuse the work.

`/speckit.constitution` and `/speckit.taskstoissues` carry the same block. It
forbids the first from writing the constitution it exists to update, and
tells the second to write spec files when it only creates GitHub issues.

uf now defines a separate block for each command in `/uf.init` Step 6. This
repo still has the old ones.

## What Changes

Replace the `## Guardrails` section of `speckit.implement.md`,
`speckit.constitution.md` and `speckit.taskstoissues.md` in
`.opencode/commands/` with that command's own block from `/uf.init` Step 6,
word for word.

## Capabilities

### New Capabilities
- None

### Modified Capabilities
- `speckit-implement-guardrails`: the guardrails allow source changes within
  the active feature's plan, and the other two commands get rules that match
  what they do

### Removed Capabilities
- None

## Impact

Three agent prompts. No Go code, tests, CI or configuration change.

## Constitution Alignment

### I. Autonomous Collaboration

**Assessment**: PASS. The commands still work from the same artifacts.

### II. Composability First

**Assessment**: N/A. No dependency is added; Dewey is already configured here.

### III. Observable Quality

**Assessment**: PASS. `/speckit.implement` must now run `/uf.review-council` before
completing implementation.

### IV. Testability

**Assessment**: N/A. No runtime code changes.
