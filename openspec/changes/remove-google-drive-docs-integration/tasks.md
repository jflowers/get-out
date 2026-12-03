<!--
  [P] marks tasks eligible for parallel execution.
  A task is parallel-eligible when it:
  (a) touches different files from other [P] tasks in the group,
  (b) has no dependency on prior tasks in the group,
  (c) can safely execute without ordering constraints.
  Do NOT add [P] when tasks modify the same file.
  Tasks without [P] run sequentially first, then [P] tasks run in parallel.
-->

## 1. Pre-removal inventory and baseline

- [x] 1.1 Record pre-removal baseline: run `go build ./...`, `go vet ./...`, and inventory Drive imports with `grep -r "google.golang.org/api" --include="*.go"` to confirm deletion scope in `openspec/changes/remove-google-drive-docs-integration/proposal.md` files list

## 2. Delete Drive package and exporter Drive layer

- [x] 2.1 Delete `pkg/gdrive/` directory entirely (`pkg/gdrive/auth.go`, `client.go`, `folder.go`, `docs.go`, and all `*_test.go` files) and verify no remaining import of `pkg/gdrive` exists
- [x] 2.2 Delete `pkg/exporter/docwriter.go`, `pkg/exporter/structure.go`, `pkg/exporter/index.go`, `pkg/exporter/sensitivity.go` and their tests (`docwriter_test.go`, `structure_test.go`, `structure_core_test.go`, `exporter_core_test.go` Drive helpers, `index_test.go`, `sensitivity_test.go`) and remove Drive-related fields/helpers from `pkg/exporter/exporter.go` (delete `gdriveClient`, `FolderStructure`, `DocWriter`, `ExportIndex`, `MarkdownWriter`, `googleCredentialsFile`, `localExportDir` fields; retain pure helpers `GroupMessagesByDate`, `SortedDates`, `FilterMainMessages`, `GetThreadParents`); if no retained helpers remain, delete package stubs; verify no `ExportIndex` remains
- [x] 2.3 Delete `pkg/exporter/mdwriter.go`, `pkg/exporter/mdfile.go` and their tests (`mdwriter_test.go`, `mdfile_test.go`) — markdown/Dewey layer out of scope for v2

## 3. Remove Drive-dependent CLI commands and config

- [x] 3.1 Delete `internal/cli/auth.go` and `internal/cli/auth_test.go`, and remove the `auth` subcommand registration from `internal/cli/root.go`
- [x] 3.2 Delete `internal/cli/export.go`, `internal/cli/export_test.go`, `internal/cli/export_core_test.go`, `internal/cli/list.go`, `internal/cli/list_test.go`, `internal/cli/discover.go`, `internal/cli/discover_test.go`, `internal/cli/discover_core_test.go`, `internal/cli/service.go`, and `internal/cli/service_test.go`, and remove their command registrations from `internal/cli/root.go`
- [x] 3.3 Remove Drive-related config surface from `pkg/config/types.go` (`GoogleCredentialsFile`, `GoogleDriveFolderID`, `GoogleEmail`, `LocalExportOutputDir`/`localExport` Conversation flag) and update `pkg/config/config_test.go` to remove Drive folder-id and local-export test cases; verify with `grep -r "googleDriveFolderId\|googleCredentialsFile\|localExport" --include="*.go" --include="*.json"`
- [x] 3.4 Adapt `internal/cli/status.go` to remove Drive index dependency: make `status` report `checkpoint: unavailable (Drive removal Phase 0, resume via JSONL in #20-#27)` with exit 0 and deterministic empty output, no Drive import, no WORM provenance until new checkpoint contract; verify `get-out status` does not import `google.golang.org/api` and `grep -r "ExportIndex" pkg/exporter/` produces no matches

## 4. Dependencies and documentation

- [x] 4.1 Trim Go module: remove `google.golang.org/api`, `golang.org/x/oauth2`, and any unused transitive Google deps from `go.mod`, run `go mod tidy`, and verify `go.sum` reflects only retained dependencies
- [x] 4.2 Update `README.md` to remove Drive export features, OAuth setup, Drive folder configuration, and `auth`/`export`/`list`/`discover` usage examples; add breaking-change migration notice (coordinated under epic #18, `collect`/`status`/MCP replacement in #20-#27, orphaned credential cleanup: delete `~/.get-out/credentials.json`, `token.json`, keychain entries); update `AGENTS.md` Active Technologies and Project Structure; update `internal/cli/root.go` help text (Short/Long) to remove Drive prerequisites and examples; enumerate website pages (CLI reference, installation/OAuth setup, export workflow guide) for website issue
- [x] 4.3 Amend `.specify/memory/constitution.md` principles V (annotate interim suspension: export removed so no resume path in this phase, checkpoint reinstated with JSONL in #20-#27), VII and VIII to retire the Google Docs and Drive integration mandates and point to the v2 local archive contract (issue #34)

- [x] 4.4 Audit `pkg/parser/` for Docs-specific helpers (e.g., Google Docs batching/format helpers) per Design D6: delete Docs-coupled helpers or retain pure mrkdwn helpers with rationale; verify no `google.golang.org/api` import remains in parser

- [x] 4.5 Archive superseded sibling change `openspec/changes/local-markdown-export/` to `openspec/changes/archive/local-markdown-export-2026-12-03/` and note supersession in proposal/specs (resolves inter-spec contradiction on `mdwriter.go`/`mdfile.go`)

## 5. Verification and constitution alignment

- [x] 5.1 Verify build: run `go build ./...`, `go vet ./...`, `go test -race -count=1 ./...` — all MUST pass; run `grep -r "google.golang.org/api/drive\|google.golang.org/api/docs" --include="*.go"` — MUST produce no matches
- [x] 5.2 Verify constitution alignment: confirm proposal assessments I-IX remain valid post-implementation (I-IV PASS, V PASS with interim no-checkpoint acknowledged, VI PASS with orphaned credential note, VII/VIII RETIRED, IX PASS with README/AGENTS/constitution updated); record verification in task completion notes

<!-- scaffolded by uf vdev -->
