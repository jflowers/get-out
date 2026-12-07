# Task 1.1 — Inventory verification record

Verified 2026-12-06 against `main` @ `ba04561`
(`ba0456169522db377753a0efdc094187dcf9fdb8`). At verification time
`HEAD` == `main` == `origin/main`, and the working tree differed from
`main` only by this untracked change directory, so working-tree state
and `main` are equivalent. All path checks below were run against the
`main` ref via `git ls-tree`.

## Verdict

**PASS — no blockers for task 1.1.** Every path named in the task's
inventory exists on `main`. Two discrepancies between the design's
inventory *enumerations* and the landed tree were found in the
reverse direction (landed code the design's lists do not name); they
do not block task 1.1 but MUST be honored by tasks 2.4 and 3.1 —
see Task-blocker notes below.

## Verified inventory (all PRESENT on `main`)

Packages (14):

- `pkg/build` — doc.go, fingerprint.go, fixture.go, full.go,
  incremental.go, lock.go, metadata.go, paths.go, state.go,
  trigger.go, walk.go, watch.go
- `pkg/ingest` — append.go, build_hook.go, doc.go, envelope.go,
  guard.go, handler.go, lock.go, options.go, response.go, server.go
- `pkg/mcpserver` — accessconfig.go, audit.go, doc.go, present.go,
  sanitize.go, server.go, tools_context.go, tools_list.go,
  tools_search.go, tools_thread.go, tools_user.go, transport.go
- `pkg/store` — aroundts.go, daycontext.go, doc.go, entities.go,
  migrate.go, migrations/0001_init.sql, search.go, store.go,
  thread.go, types.go, view.go, write.go
- `pkg/collector` — collector.go, errors.go, fake_client.go,
  fake_emitter.go, scope.go, state.go
- `pkg/rawrecord` — doc.go, hash.go, layout.go,
  raw-record.schema.json, record.go, redact.go, schema.go,
  validate.go (+ testdata goldens)
- `pkg/redact` — doc.go, guardian.go, redact.go
- `pkg/push` — client.go
- `pkg/tunnel` — manager.go
- `pkg/chrome` — chrome.go, token.go
- `pkg/slackapi` — client.go, errors.go, ratelimit.go, types.go
- `pkg/ollama` — client.go, doc.go, guardian.go
- `pkg/config` — config.go, types.go
- `pkg/secrets` — file.go, keychain.go, migrate.go, store.go

internal/cli files (5):

- `internal/cli/collect.go`
- `internal/cli/ingest.go`
- `internal/cli/serve.go`
- `internal/cli/status.go`
- `internal/cli/exitcodes.go`

Config examples (2):

- `config/settings.json.example` — valid JSON; top-level keys
  `slackWorkspaceUrl`, `logLevel`, `ollama`, `collector`, `server`,
  `build` (matches the documented optional role/build sections)
- `config/mcp-profiles.json.example` — valid JSON; top-level key
  `profiles` (matches the #31 profile-map shape)

## Supporting checks

- Drive-era packages are ABSENT on `main`: `pkg/gdrive` and
  `pkg/exporter` resolve to no tree entry (removal per #19 landed).
- `go.mod` on `main` carries the v2 stack the design names:
  `go 1.25.0`, `modernc.org/sqlite v1.59.0`,
  `github.com/modelcontextprotocol/go-sdk v1.9.0`,
  `github.com/spf13/cobra v1.10.2`,
  `github.com/zalando/go-keyring v0.2.6`,
  `github.com/charmbracelet/huh v1.0.0`,
  `github.com/charmbracelet/lipgloss v1.1.0`,
  `github.com/charmbracelet/log v1.0.0`.
- `cmd/get-out/main.go` present (single binary entry point).
- Current-tree residue the change already plans to fix was
  confirmed (these are NOT discrepancies — the proposal/design
  know about them): AGENTS.md structure tree omits `pkg/store`,
  `internal/cli/build.go`, and `config/mcp-profiles.json.example`;
  README structure tree omits `internal/cli/ingest.go`,
  `internal/cli/serve.go`, `internal/cli/build.go`,
  `pkg/mcpserver`, `pkg/store`, `pkg/build`, and
  `config/mcp-profiles.json.example`.

## Task-blocker notes (discrepancies for tasks 2.4 and 3.1)

**TB-1 — `pkg/models` and `pkg/parser` are live on `main` but
absent from the design's package enumerations.** Design Decision 4
and task 3.1 enumerate exactly the 14 packages from task 1.1 (build,
ingest, mcpserver, store, push, tunnel + retained collector,
rawrecord, redact, chrome, slackapi, ollama, config, secrets). The
landed tree additionally contains `pkg/models` (shared domain types)
and `pkg/parser` (Slack mrkdwn conversion), both of which the
current AGENTS.md and README structure trees list. Regenerating from
the design's lists literally would DROP two live packages.
Resolution: the landed tree is authoritative (Decision 4's own title
is "full regeneration from the landed tree, not a patch"); tasks
2.4 and 3.1 MUST retain `pkg/models` and `pkg/parser`.

**TB-2 — `internal/cli/build.go` is live on `main` but unnamed by
every regeneration list.** The file (the `get-out build` cobra
command, landed with get-out-build) is absent from: the current
AGENTS.md structure tree, the current README structure tree, design
Decision 4's internal/cli enumeration, the ADOC-FR-001 scenario's
file list, and task 2.4's add-list. Tasks 2.4 and 3.1 MUST add
`internal/cli/build.go` or the regenerated trees will not "agree
with AGENTS.md and the landed code" / "every listed path MUST exist
on main" in the direction the design intends (true dependency
surface). The ADOC spec scenario list (`collect.go`, `ingest.go`,
`serve.go`, `status.go`, `exitcodes.go`) remains satisfied — it
names files that MUST exist, not an exhaustive set — but the
regenerated trees themselves MUST be complete.

**Retained-files reminder (non-blocking).** `internal/cli` holds ten
non-test .go files on `main`: build.go, collect.go, exitcodes.go,
helpers.go, ingest.go, root.go, selfservice.go, serve.go, spinner.go,
status.go. The current AGENTS.md tree lists all but build.go; keep
the nine it lists and add build.go. `config/` holds four example
files on `main`: conversations.json.example,
mcp-profiles.json.example, people.json.example,
settings.json.example; the ADOC-FR-003 scenario requires referencing
the settings and mcp-profiles examples (the other two exist and may
be referenced).

## Authoritative landed listings (copy source for tasks 2.4 / 3.1)

```text
cmd/get-out/main.go

internal/cli/  (non-test): build.go collect.go exitcodes.go
    helpers.go ingest.go root.go selfservice.go serve.go
    spinner.go status.go

pkg/  (16): build chrome collector config ingest mcpserver models
    ollama parser push rawrecord redact secrets slackapi store
    tunnel

config/  (examples, git-tracked): conversations.json.example
    mcp-profiles.json.example people.json.example
    settings.json.example
```

go.mod versions for the Active Technologies regeneration: Go 1.25.0;
`modernc.org/sqlite` v1.59.0 (store/build);
`github.com/modelcontextprotocol/go-sdk` v1.9.0 (serve);
`github.com/spf13/cobra` v1.10.2;
`github.com/zalando/go-keyring` v0.2.6;
`github.com/charmbracelet/huh` v1.0.0;
`github.com/charmbracelet/lipgloss` v1.1.0;
`github.com/charmbracelet/log` v1.0.0.
