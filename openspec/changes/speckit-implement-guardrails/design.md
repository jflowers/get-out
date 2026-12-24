## Context

See `proposal.md`, including its constitution alignment. The wrong text is
the last section of the file.

## Goals / Non-Goals

### Goals
- Remove the contradiction from `/speckit.implement`.
- Match uf's text, so a later `/uf.init` run finds nothing to correct.

### Non-Goals
- Changing any other command. `speckit.constitution.md` and
  `speckit.taskstoissues.md` carry the same old block and are not touched.

## Decisions

### D1: Copy the block from `/uf.init` Step 6

Writing our own wording would be replaced the next time `/uf.init` runs.

## Risks / Trade-offs

A forced `uf init` regenerates this file without the block. That is tracked
in unbound-force/unbound-force#1730.
