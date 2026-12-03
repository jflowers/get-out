## Context

get-out currently exports Slack conversations to
Google Docs on Drive. The export path is the
project's largest coupled subsystem: OAuth
(`pkg/gdrive/auth.go`, `credentials.json` /
`token.json`, keychain storage), Drive/Docs API
client (`pkg/gdrive/client.go`, `folder.go`,
`docs.go`), doc construction and cross-link
rewriting (`pkg/exporter/docwriter.go`,
`structure.go`), a second-pass cross-link resolver
that re-opens every doc, an 8 MB Drive-backed
checkpoint index (`pkg/exporter/index.go`), and
five CLI entry points that drive it (`auth`,
`export`, `list`, `discover`, `service`).
A local markdown/Dewey layer (`mdwriter.go`,
`mdfile.go`) was added on top but is also out of
scope for the v2 archive design.

Epic #18 defines the v2 replacement: raw
append-only JSONL on lap1 (`collect` over SSH),
a rebuildable SQLite + FTS5 cache (`build`), and
a read-only MCP server (`serve`). Google Drive
serves no role in that pipeline. Removing it first
is Phase 0 of the epic — it unblocks the collector
work, eliminates OAuth as a failure mode, and
removes the mutable-Drive coupling that violates
the Phase 0 goal of write-once raw storage.

Proposal constitution alignment (all PASS) found
this removal strengthens every org principle:
less runtime coupling, fewer mandatory deps, and
more machine-parseable provenance.

## Goals / Non-Goals

### Goals

- Delete every file, type, flag, config key, and
  dependency that exists only to serve Drive export.
- Leave the build green on all three CI checks:
  `go build ./...`, `go vet ./...`,
  `go test -race -count=1 ./...`.
- Leave zero imports of `google.golang.org/api/drive`
  or `google.golang.org/api/docs`.
- Update `README.md`, `AGENTS.md`, and the project
  constitution so they no longer describe Drive
  export as the output sink.
- Preserve the useful extraction and filtering
  packages (`pkg/chrome`, `pkg/slackapi`,
  `pkg/ollama`, `pkg/secrets`, and the non-Docs
  parts of `pkg/parser`) without behavioral change.

### Non-Goals

- Deleting Google Docs that already exist in a
  user's Drive. That decision belongs to the Drive
  owner, not this codebase.
- Replacing `export`/`list`/`discover`/`service`
  with the v2 `collect`/`status`/MCP surface. That
  is subsequent Phase 0 work (#20-#27).
- Designing the JSONL, SQLite, or MCP layers. This
  change only clears the ground for them.
- Migrating or converting the checkpoint index. The
  index file on Drive is abandoned; the new
  checkpoint contract is defined later. No new local archive path or
  path validation is introduced in this removal — path-injection
  safeguards (SC-003/SC-004 traversal, 0600/0755) are deferred to the
  JSONL/SQLite contract in #20-#27.

## Decisions

### D1 — Delete whole packages, not feature flags

**Decision**: Remove `pkg/gdrive/` and the Drive-only
exporter files entirely rather than gating them
behind a flag.

**Rationale**: The requirement is "remove entirely"
per issue #19. Flag-gating would preserve dead code,
deps, and tests, violating the Zero-Waste mandate.
Deletion also guarantees the acceptance check ("no
import of drive/docs remains") cannot be bypassed.

**Alternatives considered**: Deprecation alias
(`export` prints "use collect"). Rejected because
it keeps the Drive path executable during the
cutover and confuses the Phase 0 checkpoint.

### D2 — Delete markdown/Dewey layer with Drive

**Decision**: Also delete `pkg/exporter/mdwriter.go`
and `mdfile.go` in this change, even though they
are local-only.

**Rationale**: The proposal explicitly marks the
markdown layer out of scope for v2. Keeping it
would leave orphaned helpers whose only caller
(`exporter.go`'s Drive loop) is deleted, and would
imply a contract the v2 JSONL design has not yet
ratified.

### D3 — Strip CLI commands to a minimal stub set

**Decision**: Remove `internal/cli/auth.go`,
`export.go`, `list.go`, `discover.go`, and
`service.go` (and their tests). Keep `root.go`,
`helpers.go`, `status.go` (adapted to the new
checkpoint contract or stubbed), and `selfservice.go`
/ `init` / `doctor` / `setup-browser` which do not
depend on Drive.

**Rationale**: The proposal lists these four
commands for removal; `service install/uninstall`
is part of the same background-export surface.
Removing the files entirely is clearer than leaving
commands that return "not implemented" and simpler
to review than surgical flag removal inside each
handler.

**Consequence**: `go test` must not reference the
deleted command tests. Shared helpers that only
served those tests are deleted with them.

### D4 — Trim go.mod in the same change

**Decision**: Remove `google.golang.org/api`,
`golang.org/x/oauth2`, and any transitive deps
that become unused, then run `go mod tidy`.

**Rationale**: The acceptance criterion requires no
Drive import remains. Leaving the deps in `go.mod`
would keep them in the supply chain and fail
`govulncheck` coverage of dead code. Doing the
tidy in the same change keeps the removal atomic
and reviewable as one diff.

**Trade-off**: `go.mod` diff is noisy. Reviewers
are asked to verify it with `grep -r google.
golang.org/api` rather than reading the full
`go.sum` delta.

### D5 — Documentation and constitution update

**Decision**: Rewrite `README.md` and `AGENTS.md` to
remove Drive features, OAuth setup, and Drive
folder configuration. Amend `.specify/memory/
constitution.md` principles VII and VIII to retire
the "all output MUST be Google Docs" and "Drive
integration MUST be used" mandates; the new archive
contract is documented under issue #34.

**Rationale**: The proposal's second acceptance
check is "README and AGENTS.md no longer describe
Drive export." The constitution is the source of
truth for that contract; leaving VII/VIII in place
would make the code and constitution contradict.

### D6 — Preserve useful parser surface

**Decision**: Keep `pkg/parser/` mrkdwn helpers that
are not Docs-specific (e.g., text extraction,
mention resolution patterns) and delete only the
Docs-formatting helpers if any.

**Rationale**: The proposal says to keep "the useful
parts of pkg/parser." Downstream v2 work needs
mrkdwn conversion for JSONL enrichment; deleting
the whole package would force reimplementation.

### D7 — Sensitivity filter disposition

**Decision**: Delete `pkg/exporter/sensitivity.go` and `sensitivity_test.go` with the markdown/Dewey layer.

**Rationale**: The mandatory fail-closed Granite Guardian gate was tied exclusively to the local markdown path that this change deletes. No new local archive path is introduced in this change (Non-Goals defer JSONL/SQLite to #20-#27), so the filter has no caller and would be dead code violating Zero-Waste. It is reintroduced with JSONL enrichment in #22 where a local sink exists.

### D8 — Status concrete contract

**Decision**: `internal/cli/status.go` reports `checkpoint: unavailable (Drive removal Phase 0, resume via JSONL in #20-#27)` with exit 0, deterministic empty output, no Drive import, and no WORM provenance until new checkpoint lands.

**Rationale**: Single concrete behavior replaces the prior ambiguous OR, making DR-FR-009 verifiable and preserving Observable Quality.

## Risks / Trade-offs

- **Breaking change is intentional** — any script
  calling `get-out export` or `auth login` will
  break until `collect` lands. Mitigated by the
  epic-level coordination in #18 and by the
  out-of-scope guarantee that existing Docs in Drive
  are not deleted.
- **Partial CLI surface** — between this change and
  #20-#27 the CLI will have fewer commands than
  before. The task list adds a temporary
  "unknown command" help note so users understand
  the gap is expected.
- **Test churn** — roughly 40% of test files touch
  Drive. Deleting them lowers line coverage
  transiently. The change's constitution alignment
  task verifies that remaining tests still pass
  with `-race` and that `go vet` is clean; coverage
  recovery is tracked in the follow-on changes.
- **Dependency audit noise** — reviewers must
  distinguish "removed Drive deps" from "unrelated
  version bumps" in `go.sum`. The task list
  requires `go mod tidy` be run exactly once after
  deletions and that `grep` for Drive imports is
  part of verification.
- **Constitution amendment scope** — only principles
  VII/VIII are touched; the extraction, concurrency,
  and security principles (I-VI) remain in force
  and continue to constrain `pkg/chrome` and
  `pkg/slackapi`.

<!-- scaffolded by uf vdev -->
