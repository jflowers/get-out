<!-- FR allocation: DR-FR-001 through DR-FR-010 for
     capability drive-removal. Future changes to this
     capability MUST continue from DR-FR-011. This is a
     new capability introduced by this change; all
     requirements are ADDED invariants for the
     post-removal state. Sibling capabilities: background-service
     (FR-BS-001..), slack-message-export (FR-001..FR-018 at
     specs/001-slack-message-export/spec.md), distribution
     (specs/003-distribution/spec.md), sensitivity-filter
     (FR-001..015 at specs/005-sensitivity-filter/spec.md). -->

## ADDED Requirements

### Requirement: Post-Removal Build Verification

The project MUST build, vet, and test clean after
Drive removal with no Drive references remaining.

ID: DR-FR-001

The repository after this change MUST satisfy all
of the following verification criteria: `go build
./...` succeeds, `go vet ./...` reports no issues,
`go test -race -count=1 ./...` passes, and no file
under `pkg/`, `internal/`, or `cmd/` imports
`google.golang.org/api/drive` or
`google.golang.org/api/docs`.

#### Scenario: Build passes after Drive deletion

- **GIVEN** all Drive files and imports have been
  removed
- **WHEN** `go build ./...` is run from the
  repository root
- **THEN** the command MUST exit with status 0
- **AND** no undefined-symbol or missing-package
  errors MUST be reported

#### Scenario: Vet reports no issues

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `go vet ./...` is run
- **THEN** the command MUST exit with status 0
- **AND** no vet warnings MUST be reported

#### Scenario: Tests pass with race detector

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `go test -race -count=1 ./...` is run
- **THEN** the command MUST exit with status 0
- **AND** no test failure MUST be reported

#### Scenario: No Drive imports remain

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `grep -r "google.golang.org/api/drive"
  --include="*.go"` and the equivalent for
  `google.golang.org/api/docs` are run
- **THEN** both commands MUST produce no matches

### Requirement: Dependency Set Trimmed

The Go module MUST NOT require Google Drive or Docs
API packages after this change.

ID: DR-FR-002

`go.mod` MUST NOT contain requirements for
`google.golang.org/api` Drive or Docs packages, and
`golang.org/x/oauth2` MUST be removed if no
remaining package imports it. `go.mod` and `go.sum`
MUST be the result of `go mod tidy` after all
Drive files are deleted.

#### Scenario: go.mod has no Drive API

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `grep "google.golang.org/api" go.mod`
  is run
- **THEN** the command MUST produce no output
  containing `drive` or `docs`

#### Scenario: go mod tidy is clean

- **GIVEN** `go.mod` has been updated to remove
  unused Google deps
- **WHEN** `go mod tidy` is run
- **THEN** the command MUST exit with status 0
- **AND** `git diff -- go.mod go.sum` MUST show
  only removals of Google API deps (no unrelated
  version bumps)

### Requirement: Project Documentation Updated

`README.md`, `AGENTS.md`, and the constitution
MUST NOT describe Google Drive as the output sink.

ID: DR-FR-003

`README.md` and `AGENTS.md` MUST NOT describe
Google Drive or Docs export, OAuth setup, or Drive
folder configuration. Principle VII and VIII of
`.specify/memory/constitution.md` MUST NOT
mandate Drive export.

#### Scenario: README has no Drive instructions

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `grep -i "google drive" README.md` is
  run
- **THEN** no matches describing Drive export as
  the output sink MUST remain (historical
  references in changelog entries MAY remain if
  clearly marked as prior behavior)

#### Scenario: AGENTS.md has no Drive tech stack

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `grep -i "google.*drive\|google.*docs"
  AGENTS.md` is run
- **THEN** no matches describing Drive as the
  active output mechanism MUST remain
- **AND** the Active Technologies and Project
  Structure sections MUST reflect the post-removal
  package set

#### Scenario: Constitution VII and VIII retired

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `.specify/memory/constitution.md` is
  read
- **THEN** principle VII (Output Format — all output
  MUST be Google Docs) and principle VIII (Google
  Drive Integration) MUST NOT mandate Drive export
  as the required output sink

### Requirement: Google Drive Package Absent

The `pkg/gdrive/` package (OAuth, Drive/Docs
client, folder management, Docs creation) MUST be
absent after this change.

ID: DR-FR-004

The entire `pkg/gdrive/` directory (`auth.go`,
`client.go`, `folder.go`, `docs.go`, and all tests)
MUST be deleted. No file in the repository MUST
import `pkg/gdrive` or implement Drive OAuth flow
(scopes, token exchange). Read-only filesystem
existence checks for orphaned `credentials.json`/`token.json`
to surface `doctor` warnings and `init` migration notes are
permitted and do not violate this requirement.

#### Scenario: gdrive package is absent

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `ls pkg/gdrive/` is run
- **THEN** the command MUST report no such
  directory or an empty listing
- **AND** `grep -r "pkg/gdrive" --include="*.go"`
  MUST produce no matches

#### Scenario: No OAuth scopes or credential handling

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `grep -r "GoogleCredentialsFile\|
  GoogleDriveFolderID" --include="*.go"
  --include="*.json" pkg/ internal/` is run outside
  of historical docs
- **THEN** no active code path MUST handle Google
  OAuth scopes, `credentials.json`, or
  `token.json`

### Requirement: Exporter Drive Layer Absent

`pkg/exporter/docwriter.go`, `structure.go`, and
their cross-link resolution MUST be absent.

ID: DR-FR-005

Both files and their tests MUST be deleted. No
exporter code MUST perform Drive doc creation,
folder hierarchy organization, or second-pass
cross-link rewriting that re-opens every doc.

#### Scenario: docwriter and structure are absent

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `ls pkg/exporter/docwriter.go
  pkg/exporter/structure.go` is run
- **THEN** both paths MUST not exist

#### Scenario: Cross-link pass is gone

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `grep -r "CrossLink"
  --include="*.go" pkg/` is run
- **THEN** no exporter code implementing a second
  Drive rewriting pass MUST be found

### Requirement: Markdown Export Layer Absent

`pkg/exporter/mdwriter.go` and `mdfile.go` MUST be
absent after this change.

ID: DR-FR-006

Both files and their tests MUST be deleted. The
markdown/Dewey layer is explicitly out of scope for
v2 and no new markdown writer is introduced in this
change.

#### Scenario: markdown writer is absent

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `ls pkg/exporter/mdwriter.go
  pkg/exporter/mdfile.go` is run
- **THEN** both paths MUST not exist

### Requirement: OAuth CLI Commands Absent

`internal/cli/auth.go` (`auth login`, `auth status`)
MUST be absent and the `auth` command group MUST
not be registered.

ID: DR-FR-007

`internal/cli/auth.go` and its tests MUST be
deleted. The CLI help MUST not list `auth` as a
command.

#### Scenario: auth command is absent

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** the user runs `get-out auth login` or
  `get-out auth status`
- **THEN** the CLI MUST report an unknown command
  error (or not list `auth` in `get-out --help`)

### Requirement: Export, List, Discover, and Service Commands Absent

`export`, `list`, `discover`, and `service
install/uninstall` commands MUST be absent.

ID: DR-FR-008

`internal/cli/export.go`, `list.go`, `discover.go`,
and `service.go` (and their tests) MUST be deleted.
No CLI command in the built binary MUST invoke
Drive export, and no launchd/systemd service for
Drive export MUST be created by this binary.

#### Scenario: export and discover are absent

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** the user runs `get-out export` or
  `get-out discover` or `get-out list`
- **THEN** the CLI MUST report an unknown command
  error (or not list those commands in
  `--help`)

#### Scenario: service install is absent

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** the user runs `get-out service install`
  (or `get-out install` if that was the service
  entry point)
- **THEN** the CLI MUST report an unknown command
  error, and no launchd/systemd file MUST be
  created by this binary

### Requirement: Drive Checkpoint Index Absent

The Drive-backed 8 MB JSON checkpoint index MUST be
absent.

ID: DR-FR-009

The checkpoint index implementation that wrote to
Drive MUST be deleted. No exporter code MUST read
or write a Drive-backed checkpoint index.

#### Scenario: Drive checkpoint index is absent

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `grep -r "ExportIndex"
  --include="*.go" pkg/exporter/` is run
- **THEN** no code implementing the Drive-backed
  checkpoint index MUST be found

#### Scenario: Status reports checkpoint unavailable concretely

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `get-out status` is run (with or without `--config`)
- **THEN** it MUST exit with status 0
- **AND** output MUST contain `checkpoint: unavailable (Drive removal Phase 0, resume via JSONL in #20-#27)`
- **AND** it MUST NOT import `google.golang.org/api` or read Drive
- **AND** it MUST perform zero filesystem writes (no path handling, no new archive path) — status is read-only; future JSONL writers MUST validate paths with `filepath.Join` + traversal check and set 0600/0755

#### Scenario: Status handles I/O errors gracefully

- **GIVEN** `~/.get-out/` is missing or unreadable due to permission denied
- **WHEN** `get-out status` is run
- **THEN** it MUST exit with status 0 or 2 with a user-facing error wrapped with context (`fmt.Errorf("status context: %w", err)`)
- **AND** it MUST not panic or write partial state

### Requirement: Markdown Local-Export Flags Absent

The `--local-export-dir` flag and `localExport`
conversation field from the Drive export path MUST
be absent.

ID: DR-FR-010

The `--local-export-dir` flag and `localExport`
handling that were part of the Drive export path
MUST be deleted along with the markdown writer. A
future v2 collector MAY reintroduce local output
under a different contract, but no local markdown
export MUST be performed by this codebase after this
change.

#### Scenario: local export flag is absent

- **GIVEN** the repository is in the post-removal
  state
- **WHEN** `grep -r "local-export-dir"
  --include="*.go" internal/cli/` is run
- **THEN** no `--local-export-dir` flag MUST be
  registered

## MODIFIED Requirements

_None_ — this capability adds post-removal invariants; Drive capability retirement is documented under REMOVED.

## REMOVED Requirements

The following Drive-centric capabilities and legacy requirements are retired by this change. After merge, the legacy specs' contradictory Drive mandates are not authoritative; this capability's ADDED invariants are the source of truth for output sink and checkpoint behavior.

- `drive-export`: Creating and updating Google Docs in Drive (OAuth, `pkg/gdrive/`, `gdriveClient`, `FolderStructure`, `DocWriter`, Drive/Docs API calls) — retired. Supersedes `specs/001-slack-message-export/spec.md` FR-002, FR-011, FR-012, FR-013, FR-014-015 and `specs/003-distribution/spec.md` FR-004, FR-010 where they mandate Drive as output sink.
- `drive-checkpoint-index`: 8 MB JSON checkpoint index on Drive (`pkg/exporter/index.go`, `ExportIndex`) — retired, interim resume unavailable per Phase 0 waiver (see proposal V and constitution amendment for V suspension until #20-#27); supersedes FR-007/SC-004 resume mandate until JSONL checkpoint lands in #20-#27.
- `cross-link-resolution`: Second-pass rewriting of every doc to replace Slack URLs with Drive links — retired.
- `drive-cli-auth` / `drive-cli-commands`: `auth` (login/status), `export`, `list`, `discover`, `service install/uninstall` CLI surface — retired; supersedes `openspec/specs/background-service.md` `get-out export --sync` requirement.
- `markdown-export` and `sensitivity-filter`: `mdwriter`/`mdfile` local markdown path and `pkg/exporter/sensitivity.go` filter (tied to that path, specs/005-sensitivity-filter FR-001..015) — retired as out-of-scope for v2; superseded until reintroduced with JSONL enrichment in #22; supersedes `openspec/changes/local-markdown-export` which is archived as part of this change (no concurrent active spec retains those files).

<!-- scaffolded by uf vdev -->
