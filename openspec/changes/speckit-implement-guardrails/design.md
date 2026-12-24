## Context

See `proposal.md`, including its constitution alignment. The wrong text is
the last section of each file.

## Goals / Non-Goals

### Goals
- Remove the contradiction from all three commands.
- Match uf's text, so a later `/uf.init` run finds nothing to correct.

### Non-Goals
- Changing the six spec-phase commands, where the old rule is right.

## Decisions

### D1: Copy the blocks from `/uf.init` Step 6

Writing our own wording would be replaced the next time `/uf.init` runs.

## Risks / Trade-offs

A forced `uf init` regenerates these files without the blocks. That is tracked
in unbound-force/unbound-force#1730.
