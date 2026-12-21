---
topic: documentation
tier: draft
compiled_at: 2026-12-21T23:31:51Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - documentation-20261208T223024-jay-flowers
  - documentation-20261209T213403-jay-flowers
  - documentation-20261210T185616-jay-flowers
  - documentation-20261210T201118-jay-flowers
---

# documentation

## Changing a default model identifier

When changing a default model identifier in `get-out`, update the README prerequisites pull command, settings example, and protocol notes together with `config/settings.json.example`. [documentation-20261208T223024-jay-flowers]

In `pkg/config/types.go`, update the doc comments for `DefaultOllamaModel` and `OllamaConfig.Model`, including the cross-reference in the `DefaultEmbeddingsModel` comment. [documentation-20261208T223024-jay-flowers]

Update the comments in `pkg/redact`’s `doc.go` and `redact.go`, the example identifiers in `pkg/rawrecord`’s `record.go` and `raw-record.schema.json`, and the golden-fixture classifier identifiers in the `pkg/{ingest,mcpserver,collector,store}` and `internal/cli` tests. [documentation-20261208T223024-jay-flowers]

The doctor’s “Pull the model” hint formats the configured model name, so it picks up the new default without a code change; archived `specs/` artifacts intentionally retain their historical names. [documentation-20261208T223024-jay-flowers]

PR #177 is a reference for a complete update. [documentation-20261208T223024-jay-flowers]

## Annotating superseded behavior across specs

When a change supersedes behavior recorded in multiple specs, grep the spec corpus for the old identifier or behavior and add an inline parenthetical amendment or supersession note at every live restatement, not just at the requirement being amended. [documentation-20261209T213403-jay-flowers]

In PR #188, `collect-push-required` FR-003 removed the retention of `rawTreeEmitter` solely as a test/pre-v2 seam for endpoint-less runs, but the supersession note landed only on the retention clause in `specs/007` FR-019 and missed the amendment note in `specs/006` FR-012 that restated it. [documentation-20261209T213403-jay-flowers]

The existing “*(Amended by 007 — FR-019...)*” note in `specs/006` FR-012 shows where to record the supersession so a grep for `rawTreeEmitter` finds it alongside the old wording. [documentation-20261209T213403-jay-flowers]

## Planning documentation updates for collector changes

At proposal time, add a short “Documentation impact” callout to the OpenSpec `proposal.md` naming the prose that describes the contract being changed; for Spec Kit, follow the “Documentation Impact” section in `specs/007-v2-cli-roles/spec.md`. [documentation-20261210T201118-jay-flowers]

Give `tasks.md` an explicit documentation-sync task so changes to credential extraction or other user-visible collector behavior update the top-level docs in the same PR as the specs: the mechanism prose in `README.md`, the per-change Recent Changes entry in `AGENTS.md`, and the constitution’s extraction-strategy wording when affected. [documentation-20261210T185616-jay-flowers]

Constitution principle IV names the `xoxd` session cookie, Governance requires documentation for extraction-strategy changes, and #34 (`update-readme-agents-md-and-constitution`) is the precedent for a dedicated constitution amendment. [documentation-20261210T185616-jay-flowers]

PR #197 switched Enterprise Grid from a `d`-only cookie header to the full `slack.com` cookie set, but the README’s “How It Works” section still described extracting the `xoxd` cookie and using an `xoxc` token plus a `d` cookie. [documentation-20261210T185616-jay-flowers, documentation-20261210T201118-jay-flowers]

Constitution principle IV and the `AGENTS.md` Recent Changes section were also left out of sync; review caught the drift, and the documentation follow-up was deferred to post-merge issue #199. [documentation-20261210T185616-jay-flowers, documentation-20261210T201118-jay-flowers]
