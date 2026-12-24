## ADDED Requirements

### Requirement: Implementation guardrails

The `## Guardrails` section of `/speckit.implement` MUST state that the
command writes source code, and MUST limit changes to the active feature's
implementation plan. It MUST NOT contain the spec-phase rule against
modifying source code.

#### Scenario: Agent implements a planned task

- **GIVEN** a feature whose `tasks.md` has an open task that needs a source
  change
- **WHEN** an agent runs `/speckit.implement`
- **THEN** its guardrails allow that source change
- **AND** they tell it not to make changes unrelated to the task group
