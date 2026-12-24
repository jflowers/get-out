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

### Requirement: Constitution guardrails

The `## Guardrails` section of `/speckit.constitution` MUST allow writes to
`.specify/memory/constitution.md` and `.specify/templates/*-template.md`, and
MUST forbid changes outside `.specify/`.

#### Scenario: Agent amends the constitution

- **GIVEN** a requested constitution amendment
- **WHEN** an agent runs `/speckit.constitution`
- **THEN** its guardrails allow it to write the constitution
- **AND** they forbid changes to source code

### Requirement: Issue creation guardrails

The `## Guardrails` section of `/speckit.taskstoissues` MUST forbid local
file changes and MUST limit issues to the repository of the current remote.

#### Scenario: Agent files issues from tasks

- **GIVEN** a feature with a `tasks.md`
- **WHEN** an agent runs `/speckit.taskstoissues`
- **THEN** issues are created only in the current remote's repository
- **AND** no local file changes
