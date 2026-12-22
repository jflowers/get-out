package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/jflowers/get-out/pkg/chrome"
	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ollama"
	"github.com/jflowers/get-out/pkg/secrets"
	"github.com/jflowers/get-out/pkg/slackapi"
	"github.com/spf13/cobra"
)

// driveIDPattern removed in #19 — Drive folder ID validation no longer needed.

// ---------------------------------------------------------------------------
// T009: Shared lipgloss style constants
// ---------------------------------------------------------------------------

var (
	passStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	warnStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	failStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	dimStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	boxStyle  = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("63")).
			Padding(0, 1)
)

func pass(msg string) { fmt.Println(passStyle.Render("  ✓ " + msg)) }
func warn(msg string) { fmt.Println(warnStyle.Render("  ⚠ " + msg)) }
func fail(msg string) { fmt.Println(failStyle.Render("  ✗ " + msg)) }
func hint(msg string) { fmt.Println(dimStyle.Render("    → " + msg)) }

// ---------------------------------------------------------------------------
// T011/T012: init command
// ---------------------------------------------------------------------------

// initFlags holds the values of init's role-aware flags (specs/007-v2-cli-roles
// T013, data-model.md InitWrite). Every field defaults to the empty string —
// deliberately NOT the contracts/cli.md §1.2 contract defaults — so an omitted
// flag is indistinguishable from an explicitly empty one: the T015/T016
// flag-to-config builders fall back to the existing settings.json value before
// applying the contract default on a fresh run, which is what keeps an
// idempotent re-run from clobbering an operator's non-default value
// (contracts/cli.md §1.4: an explicitly empty --ingest-endpoint "" behaves
// like an omitted flag).
type initFlags struct {
	// Role is the host role to provision: "collector" or "server". It is
	// required in non-interactive mode, but cmd.MarkFlagRequired is
	// intentionally NOT used — the T014 guard validates it manually so the
	// error message can name `--role collector|server` exactly as the spec
	// edge case demands (research.md Decision 1).
	Role string
	// SlackWorkspaceURL feeds the common slackWorkspaceUrl field (both roles).
	SlackWorkspaceURL string
	// IngestEndpoint feeds collector.ingestEndpoint (HTTPS, non-empty host,
	// no userinfo). Empty means not-yet-configured and is valid at init
	// (FR-002).
	IngestEndpoint string
	// SSHTarget feeds collector.sshTarget ([user@]host[:port] allow-list).
	// The lap1 default is applied by the builder, never by the flag.
	SSHTarget string
	// StateDir feeds collector.stateDir (no ".." traversal). The
	// ~/.get-out/collector-state default is applied by the builder.
	StateDir string
	// DataDir feeds server.dataDir (no ".." traversal). The ~/.get-out/data
	// default is applied by the builder.
	DataDir string
	// IngestBind feeds server.ingestBind (loopback host, port 1-65535). The
	// 127.0.0.1:8765 default is applied by the builder.
	IngestBind string
	// MCPAccessConfig feeds server.mcpAccessConfig (no ".." traversal).
	// Empty means MCP access is not configured and is valid at init (FR-003).
	MCPAccessConfig string
}

// initFlagValues is the package-level binding target for init's flags. CS-007
// discourages mutable package-level state; this var follows the same
// documented exception the root command's global flags (configDir,
// chromePort, noKeyring) already make — cobra flag registration needs a
// stable address, and tests reset it through resetCommandFlags (setting each
// flag back to its declared default) rather than reassigning the var.
var initFlagValues initFlags

var initCmd = &cobra.Command{
	Use:          "init",
	Short:        "Initialize the get-out configuration directory",
	SilenceUsage: true,
	Long: `Initialize the get-out configuration directory (~/.get-out/) and
provision this host's v2 role (collector or server) in settings.json.

This command will:
  1. Create ~/.get-out/ if it doesn't exist
  2. Migrate existing files from ~/.config/get-out/ (if present)
  3. Create starter templates for missing config files
  4. Provision the host's role into settings.json (see below)
  5. Print next steps

Role provisioning:

  Interactive (stdin is a TTY): a prompt asks which role this host fills —
  collector (the M1 workstation) or server (the lap1 archive host) — then
  prompts for that role's fields. Each prompt is pre-filled with the
  current settings.json value; submitting the pre-filled value or clearing
  it keeps the current value. Canceling a prompt with Ctrl-C exits
  non-zero without writing settings.json.

  Non-interactive: pass --role collector or --role server (required when
  stdin is not a TTY) plus any of:

    --slack-workspace-url <url>   slackWorkspaceUrl (common to both roles)
    --ingest-endpoint <https-url> collector.ingestEndpoint — HTTPS URL of
                                   the ingest receiver (empty = not yet
                                   configured)
    --ssh-target <target>         collector.sshTarget — [user@]host[:port]
                                   (default lap1)
    --state-dir <path>            collector.stateDir (default
                                   ~/.get-out/collector-state)
    --data-dir <path>             server.dataDir (default ~/.get-out/data)
    --ingest-bind <host:port>     server.ingestBind — loopback only
                                   (default 127.0.0.1:8765)
    --mcp-config <path>           server.mcpAccessConfig (empty = MCP
                                   access not configured)

  A flag scoped to the other role is rejected. An omitted flag keeps the
  existing settings.json value (an explicitly empty flag behaves the
  same); on a fresh host the defaults above apply.

Validation reuses pkg/config's Settings.Validate — the same rules the
loader enforces, never a re-implementation: collector.ingestEndpoint
must be HTTPS with a non-empty host and no userinfo; collector.sshTarget
must match the [user@]host[:port] allow-list; server.ingestBind must be
a loopback host with a port in 1-65535; and stateDir, dataDir, and
mcpAccessConfig must not contain ".." path segments. The --config
directory itself is held to the same rule: a value containing ".."
traversal segments is rejected before any file is probed or written.
An invalid value fails with the field named (for example
collector.ingestEndpoint: ...) before anything is written.

Merge and idempotency:

  init overwrites only the chosen role's section; the other role's
  section is preserved byte-equal, so a dual-role host provisions each
  role with its own invocation (init --role collector, then init --role
  server). Re-running init for an already-configured role offers the
  current values as defaults and overwrites only that role's section;
  identical re-run values rewrite a byte-equal file. The merged settings
  are validated before the write, and settings.json is written atomically
  with mode 0600 — a failed run never leaves a partial or truncated file.

Orphaned Drive credentials (~/.get-out/credentials.json, token.json) and
keychain entries from v1 SHOULD be deleted manually. This command does not
auto-delete user files.

Run this command once after installing get-out.`,
	RunE: runInit,
}

func init() {
	f := initCmd.Flags()
	f.StringVar(&initFlagValues.Role, "role", "", "host role to provision: collector or server (required in non-interactive mode)")
	f.StringVar(&initFlagValues.SlackWorkspaceURL, "slack-workspace-url", "", "Slack workspace URL (common to collector and server roles)")
	f.StringVar(&initFlagValues.IngestEndpoint, "ingest-endpoint", "", "collector.ingestEndpoint: HTTPS URL of the ingest receiver (empty = not yet configured)")
	f.StringVar(&initFlagValues.SSHTarget, "ssh-target", "", "collector.sshTarget: SSH tunnel target [user@]host[:port] (default lap1)")
	f.StringVar(&initFlagValues.StateDir, "state-dir", "", "collector.stateDir: collector state directory (default ~/.get-out/collector-state)")
	f.StringVar(&initFlagValues.DataDir, "data-dir", "", "server.dataDir: server data directory (default ~/.get-out/data)")
	f.StringVar(&initFlagValues.IngestBind, "ingest-bind", "", "server.ingestBind: loopback host:port for the ingest receiver (default 127.0.0.1:8765)")
	f.StringVar(&initFlagValues.MCPAccessConfig, "mcp-config", "", "server.mcpAccessConfig: path to the MCP access config (empty = not configured)")
	rootCmd.AddCommand(initCmd)
}

// managedFiles are the config files that migration copies between directories.
// credentials.json/token.json are orphaned Drive files kept only for migration warning (DR-FR-004).
var managedFiles = []string{
	"settings.json",
	"conversations.json",
	"people.json",
	"credentials.json",
	"token.json",
}

// sensitiveFiles require mode 0600.
var sensitiveFiles = map[string]bool{
	"credentials.json": true,
	"token.json":       true,
}

// scaffoldConfigDir creates the config directory and starter files if they
// don't already exist. It returns the names of files that were created.
//
// A dir containing ".." traversal segments is rejected before any probe
// (T022): the guard judges the raw value — never a Clean'd form — so
// neither the Stat nor the MkdirAll below can touch or create directories
// outside the intended root. That is the same refusal boundary collect, the
// orphan checks, and pkg/collector's loaders apply to a --config value
// (SC-003/SC-004); runInit applies it to the flag before this helper runs,
// and the guard here covers direct callers.
func scaffoldConfigDir(dir string) (created []string, err error) {
	// T022: traversal guard before any probe (SC-003 — no Stat on a
	// traversing path). hasTraversalSegments is helpers.go's centralized
	// rule (T004); the message matches the collector loaders' refusal.
	if hasTraversalSegments(dir) {
		return nil, fmt.Errorf(`config dir %q contains ".." traversal segments`, dir)
	}
	// Check if exists and is a dir.
	info, err := os.Stat(dir)
	if err == nil && !info.IsDir() {
		return nil, fmt.Errorf("%s exists but is not a directory", dir)
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to stat config dir: %w", err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create config dir: %w", err)
	}

	// Create starter conversations.json if absent.
	convPath := filepath.Join(dir, "conversations.json")
	if _, err := os.Stat(convPath); os.IsNotExist(err) {
		template := []byte(`{"conversations":[]}` + "\n")
		if err := os.WriteFile(convPath, template, 0644); err != nil {
			return nil, fmt.Errorf("failed to create conversations.json: %w", err)
		}
		created = append(created, "conversations.json")
	}

	// Create starter settings.json if absent.
	settingsPath := filepath.Join(dir, "settings.json")
	if _, err := os.Stat(settingsPath); os.IsNotExist(err) {
		if err := os.WriteFile(settingsPath, []byte("{}\n"), 0600); err != nil {
			return nil, fmt.Errorf("failed to create settings.json: %w", err)
		}
		created = append(created, "settings.json")
	}

	return created, nil
}

// initRoleCollector and initRoleServer name the two host roles init
// provisions (FR-001). Shared constants rather than raw string literals so
// the T014 guard, the T015/T016 flag-to-config builders, and the T019
// interactive flow all spell the role values identically.
const (
	initRoleCollector = "collector"
	initRoleServer    = "server"
)

// roleScopedFlag pairs one of init's role-scoped flags with the role that
// owns it, per the contracts/cli.md §1.2 flag-ownership table. The common
// --slack-workspace-url flag is deliberately absent: both roles own it, so
// it can never be role-inactive.
type roleScopedFlag struct {
	name  string // flag name without the leading "--"
	owner string // initRoleCollector or initRoleServer
	value string // parsed flag value; "" means not supplied (§1.4)
}

// validateInitInvocation is init's role-aware invocation guard (T014,
// FR-001/FR-006, contracts/cli.md §1.4 and §1.2, spec Edge Case 1). It runs
// before scaffoldConfigDir and any other write, so a rejected invocation
// leaves the filesystem untouched — no starter templates, no migrated
// files, no settings.json, no secret migration — which the T012 and T014
// atomicity cases assert.
//
// Guard rules, in order:
//
//   - Non-interactive stdin with no --role fails with §1.4's exact wording
//     (cobra's "Error:" prefix completes the contracted message shape) so a
//     scripted init cannot silently scaffold a role-less config. Interactive
//     runs defer role selection to the huh prompt flow (T019), which is why
//     a TTY passes this branch.
//   - A --role value outside {collector, server} fails naming the allowed
//     values; the value is never silently coerced — huh.Select constrains
//     the enum interactively (research.md Decision 1), this guards it
//     non-interactively.
//   - A role-scoped flag supplied for the inactive role (e.g. --ingest-bind
//     with --role collector) fails naming the flag and the mismatch.
//     contracts/cli.md §1.2 lets the implementer choose error-or-ignore;
//     this implementation errors rather than ignores: ignoring would
//     silently discard the operator's value, and refusing the invocation
//     outright is the cleanest way to honor §1.2's "MUST NOT persist into
//     wrong section" — a mistargeted script fails fast instead of writing
//     half its intent. An explicitly empty flag behaves like an omitted one
//     (§1.4), so only a non-empty value counts as a mismatch.
//
// The guard validates invocation shape only. Field-level validation
// (HTTPS, allow-list, loopback, traversal) is owned by pkg/config's
// Settings.Validate and is enforced by the T015-T018 builders before any
// write (research.md Decision 2); this function never re-implements those
// rules.
func validateInitInvocation(flags initFlags, interactive bool) error {
	if flags.Role == "" {
		if !interactive {
			return fmt.Errorf("--role collector|server is required in non-interactive mode")
		}
		return nil
	}
	if flags.Role != initRoleCollector && flags.Role != initRoleServer {
		return fmt.Errorf("invalid --role value %q: must be collector or server", flags.Role)
	}
	scoped := []roleScopedFlag{
		{name: "ingest-endpoint", owner: initRoleCollector, value: flags.IngestEndpoint},
		{name: "ssh-target", owner: initRoleCollector, value: flags.SSHTarget},
		{name: "state-dir", owner: initRoleCollector, value: flags.StateDir},
		{name: "data-dir", owner: initRoleServer, value: flags.DataDir},
		{name: "ingest-bind", owner: initRoleServer, value: flags.IngestBind},
		{name: "mcp-config", owner: initRoleServer, value: flags.MCPAccessConfig},
	}
	for _, f := range scoped {
		if f.value != "" && f.owner != flags.Role {
			return fmt.Errorf("--%s is a %s-only flag and cannot be combined with --role %s (remove the flag or re-run with --role %s)",
				f.name, f.owner, flags.Role, f.owner)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// T015: init flag-to-config builder (collector role)
// ---------------------------------------------------------------------------

// firstNonEmpty returns the first value that is not the empty string, or ""
// when every value is empty. It spells init's per-field fallback chain in
// one place: a non-empty flag value wins, then the existing settings.json
// value, then the contracts/cli.md §1.2 contract default the caller passes
// last. The existing value outranking the default is what keeps an
// idempotent re-run from clobbering an operator's non-default value with
// the fresh-run default (FR-005); an empty flag is indistinguishable from
// an omitted one because every init flag's declared default is "" (see
// initFlags).
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// buildCollectorConfig is init's collector flag-to-config builder (T015,
// FR-002, contracts/cli.md §1.4): it resolves the collector section's
// fields from the invocation's flags and the existing settings and returns
// the built section for mergeSettings (T017) to splice into the merged
// Settings as the new collector pointer.
//
// Per-field resolution is flag value, then existing settings.json value,
// then the contracts/cli.md §1.2 contract default:
//
//   - IngestEndpoint has no non-empty default: "" means not-yet-configured
//     and is valid at init (FR-002) because CollectorConfig.Validate checks
//     each rule only when the field is non-empty. A fresh run may
//     legitimately persist an empty endpoint, and a re-run whose flag is
//     omitted or explicitly empty keeps the existing endpoint (§1.4).
//   - SSHTarget falls back to config.DefaultCollectorSSHTarget only when
//     neither the flag nor the existing section supplies a value.
//   - StateDir falls back to config.DefaultCollectorStateDir the same way.
//
// existing is read, never mutated: the section is snapshotted by value and
// the returned section is freshly allocated, so the caller's role pointers
// stay intact for the merge's preserve-or-replace semantics (FR-004). A nil
// existing (fresh host) or a nil Collector section simply contributes no
// fallback values.
//
// Validation (FR-006, research.md Decision 2) runs through a temporary
// Settings{Collector: built} before any merge or write can consume the
// section: pkg/config's Settings.Validate owns the HTTPS, allow-list, and
// traversal rules (this builder never re-implements them), and the
// temporary Settings is the exact surface the merged file will be validated
// through — so init cannot build a section the loader would later reject.
// The wrapped error keeps the validator's field prefix
// (collector.ingestEndpoint: ...) for the contracts/cli.md §1.6 error
// shape.
func buildCollectorConfig(flags initFlags, existing *config.Settings) (*config.CollectorConfig, error) {
	// Snapshot the existing collector section by value: the merge (T017)
	// replaces the Collector pointer wholesale, and a build that wrote
	// through the existing pointer would leak partial values into the
	// settings being merged even when this build is rejected.
	var prev config.CollectorConfig
	if existing != nil && existing.Collector != nil {
		prev = *existing.Collector
	}

	built := &config.CollectorConfig{
		// IngestEndpoint: flag, then existing; "" (not-yet-configured)
		// is the contract default and is valid per FR-002.
		IngestEndpoint: firstNonEmpty(flags.IngestEndpoint, prev.IngestEndpoint),
		SSHTarget:      firstNonEmpty(flags.SSHTarget, prev.SSHTarget, config.DefaultCollectorSSHTarget),
		StateDir:       firstNonEmpty(flags.StateDir, prev.StateDir, config.DefaultCollectorStateDir),
	}

	if err := (&config.Settings{Collector: built}).Validate(); err != nil {
		return nil, fmt.Errorf("invalid collector config: %w", err)
	}
	return built, nil
}

// ---------------------------------------------------------------------------
// T016: init flag-to-config builder (server role)
// ---------------------------------------------------------------------------

// buildServerConfig is init's server flag-to-config builder (T016, FR-003,
// contracts/cli.md §1.4): it resolves the server section's fields from the
// invocation's flags and the existing settings and returns the built section
// for mergeSettings (T017) to splice into the merged Settings as the new
// server pointer.
//
// Per-field resolution mirrors buildCollectorConfig (T015): flag value,
// then existing settings.json value, then the contracts/cli.md §1.2
// contract default:
//
//   - DataDir falls back to config.DefaultServerDataDir only when neither
//     the flag nor the existing section supplies a value.
//   - IngestBind falls back to config.DefaultServerIngestBind the same way.
//     The fallback is load-bearing: ServerConfig.Validate checks the bind
//     unconditionally (CC-FR-002 gives it no when-non-empty carve-out — an
//     empty bind is a missing address, not an unset option), so the chain
//     is what lets a fresh or legacy-empty section validate.
//   - MCPAccessConfig has no non-empty default: "" means MCP access is
//     not configured and is valid at init (FR-003) because
//     ServerConfig.Validate checks the traversal rule only when the field
//     is non-empty.
//
// existing is read, never mutated: the section is snapshotted by value and
// the returned section is freshly allocated, so the caller's role pointers
// stay intact for the merge's preserve-or-replace semantics (FR-004). A nil
// existing (fresh host) or a nil Server section simply contributes no
// fallback values.
//
// Validation (FR-006, research.md Decision 2) runs through a temporary
// Settings{Server: built} before any merge or write can consume the
// section: pkg/config's Settings.Validate owns the loopback, port, and
// traversal rules (this builder never re-implements them), and the
// temporary Settings is the exact surface the merged file will be validated
// through — so init cannot build a section the loader would later reject.
// The wrapped error keeps the validator's field prefix
// (server.ingestBind: ...) for the contracts/cli.md §1.6 error shape.
func buildServerConfig(flags initFlags, existing *config.Settings) (*config.ServerConfig, error) {
	// Snapshot the existing server section by value: the merge (T017)
	// replaces the Server pointer wholesale, and a build that wrote
	// through the existing pointer would leak partial values into the
	// settings being merged even when this build is rejected.
	var prev config.ServerConfig
	if existing != nil && existing.Server != nil {
		prev = *existing.Server
	}

	built := &config.ServerConfig{
		// DataDir and IngestBind fall back to the contracts/cli.md §1.2
		// defaults when neither the flag nor the existing value supplies
		// one; MCPAccessConfig's "" (not configured) is itself the
		// contract default and is valid per FR-003.
		DataDir:         firstNonEmpty(flags.DataDir, prev.DataDir, config.DefaultServerDataDir),
		IngestBind:      firstNonEmpty(flags.IngestBind, prev.IngestBind, config.DefaultServerIngestBind),
		MCPAccessConfig: firstNonEmpty(flags.MCPAccessConfig, prev.MCPAccessConfig),
	}

	if err := (&config.Settings{Server: built}).Validate(); err != nil {
		return nil, fmt.Errorf("invalid server config: %w", err)
	}
	return built, nil
}

// ---------------------------------------------------------------------------
// T017: init merge semantics
// ---------------------------------------------------------------------------

// mergeSettings is init's merge step (T017, FR-004/FR-005/FR-006,
// contracts/cli.md §1.5, research.md Decision 7): it splices the freshly
// built role section — buildCollectorConfig's (T015) or buildServerConfig's
// (T016) output — into the loaded settings and returns the merged Settings
// for atomicWriteSettings (T018) to persist. The merge is
// preserve-and-replace, never a rebuild:
//
//   - existing is what config.LoadSettings produced: tolerant of legacy
//     keys (each stale key loads as a warning, never an error) and
//     defaulted when the file is missing, so the merge starts from the
//     file's real typed contents — and because only this struct-constructed
//     result is ever marshaled, a legacy plaintext key such as
//     slackBotToken cannot survive into the written file. A load error MUST
//     abort before the merge (FR-004: init never merges from
//     silently-degraded defaults over a file it could not read); that gate
//     lives in the runInit wiring (T021), which is why a nil existing is
//     rejected here rather than quietly defaulted.
//   - merged := *existing copies the top-level Settings by value, so every
//     non-role field — slackWorkspaceUrl, logLevel, and the ollama section
//     — survives the merge untouched, with one exception: the collector
//     role enables the ollama section (collectorOllama), because collect
//     refuses to run without Granite Guardian (collect-push-required
//     FR-005/FR-008).
//   - Only the chosen role's pointer is replaced. The inactive role's
//     pointer is carried over by the copy, byte-equal: the merged file
//     re-marshals the exact section the loader produced — never a rebuilt
//     or re-defaulted copy — so what init last wrote for the inactive role
//     is exactly what it writes again (FR-004's inactive-section
//     preservation rule; the T010 contract checks it on the raw JSON).
//   - merged.Validate() runs before any write (FR-004/FR-006): a merge
//     that would produce settings the loader itself would reject returns
//     the validation error and no Settings, so the existing file stays
//     byte-identical. This is the second gate — the T015/T016 builders
//     already validated each built section in isolation; this one
//     validates the combined result, preserved sections included.
//
// Dual-role hosts require two invocations per the spec Clarifications:
// `get-out init --role collector` and then `get-out init --role server`
// (either order) — each run merges exactly one section, and no single-run
// dual-role flag is offered.
//
// newSection arrives as any because the two builders return distinct
// section types; role selects which pointer type is required, and a nil or
// mistyped section is rejected with the received type named — merging a
// nil section would silently drop the role from settings.json, which no
// init path may do.
func mergeSettings(existing *config.Settings, role string, newSection any) (*config.Settings, error) {
	if existing == nil {
		return nil, fmt.Errorf("existing settings must not be nil: load settings.json via config.LoadSettings and abort on a load error before merging (FR-004)")
	}

	// Copy the top-level Settings by value: every non-role field and the
	// inactive role's pointer carry over untouched, and only the chosen
	// role's pointer is replaced below. The caller's existing is never
	// written through — the builders' snapshot-by-value discipline
	// (T015/T016) keeps it that way on the way in.
	merged := *existing

	switch role {
	case initRoleCollector:
		section, ok := newSection.(*config.CollectorConfig)
		if !ok || section == nil {
			return nil, fmt.Errorf("role %s requires a non-nil *config.CollectorConfig section, got %T", role, newSection)
		}
		merged.Collector = section
		merged.Ollama = collectorOllama(existing.Ollama)
	case initRoleServer:
		section, ok := newSection.(*config.ServerConfig)
		if !ok || section == nil {
			return nil, fmt.Errorf("role %s requires a non-nil *config.ServerConfig section, got %T", role, newSection)
		}
		merged.Server = section
	default:
		return nil, fmt.Errorf("invalid role %q: must be %s or %s", role, initRoleCollector, initRoleServer)
	}

	// FR-004/FR-006: the merged Settings validates before any write. The
	// wrapped error keeps the validator's field prefix
	// (collector.ingestEndpoint: ...) for the contracts/cli.md §1.6 error
	// shape.
	if err := merged.Validate(); err != nil {
		return nil, fmt.Errorf("invalid merged settings: %w", err)
	}
	return &merged, nil
}

// collectorOllama returns the ollama section a collector needs
// (collect-push-required FR-008): collect classifies every message with
// Granite Guardian and refuses to run when ollama.enabled is not true. An
// absent section becomes an enabled one with the default endpoint and model
// written out; a disabled one is enabled with its endpoint and model kept;
// an enabled one is returned as is, so re-running init stays byte-equal.
// The existing section is never written through — a disabled one is copied
// before it is changed.
func collectorOllama(existing *config.OllamaConfig) *config.OllamaConfig {
	if existing == nil {
		return &config.OllamaConfig{
			Enabled:  true,
			Endpoint: config.DefaultOllamaEndpoint,
			Model:    config.DefaultOllamaModel,
		}
	}
	if existing.Enabled {
		return existing
	}
	enabled := *existing
	enabled.Enabled = true
	return &enabled
}

// ---------------------------------------------------------------------------
// T018: atomic settings write
// ---------------------------------------------------------------------------

// atomicWriteSettings persists s to path atomically (T018, FR-006,
// contracts/cli.md §1.7, research.md Decision 7): json.MarshalIndent with a
// two-space indent renders the merged Settings, the bytes land in a temp
// file beside the target with mode 0600, and os.Rename moves it into place.
// The temp file is created in the same directory as the target — same
// directory means same filesystem, which is what makes the rename an atomic
// replace — so a crash, ENOSPC, or permission error can never truncate or
// half-write settings.json: the target is never opened for writing (the
// same durability pattern FileStateStore.Save applies to the checkpoint).
// Any failure after the temp file exists removes it before returning, so no
// artifact of an aborted write lingers (the T012 atomicity contract).
//
// The config directory is pre-checked with os.Stat before any write is
// attempted (research.md Decision 7's writability edge case): a config path
// occupied by something other than a directory, or a directory that cannot
// even be stat'd (an unreadable parent), fails with an error naming the
// path before a single byte is written, and a missing config dir is created
// with 0700 — the same mode scaffoldConfigDir uses. A present-but-
// not-writable directory surfaces at the temp-file write, naming the path,
// with the existing settings.json left untouched.
//
// The path itself carries the same traversal guard runInit applies to the
// --config root (T022, SC-003): a path with ".." segments is refused before
// the Stat pre-check, naming the path. runInit guards the raw --config value
// before filepath.Join cleans it into settingsPath, so this guard is defense
// in depth for direct callers — a raw traversing path can never reach the
// writability probe, the temp-file write, or the rename.
//
// Idempotent re-runs render byte-equal files (T020, FR-005,
// contracts/cli.md §1.5): the merged Settings is the product of one
// deterministic chain — LoadSettings' typed load, the T015/T016 builders'
// flag→existing→default fallback, mergeSettings' preserve-and-replace —
// and this function is its single rendering step (json.MarshalIndent with
// a two-space indent over map-free structs, no timestamps or other
// run-varying input). Re-running init with identical values therefore
// rebuilds the same struct and re-renders the same bytes; a
// keep-everything re-run rewrites the file it just read, byte for byte.
//
// Only the struct-constructed s is marshaled — never bytes copied from an
// existing settings.json. config.Settings carries no slackBotToken field
// (the typed field was removed in #20; the loader reports the raw key as
// stale), so a legacy plaintext slackBotToken cannot survive into the
// written file (edge case, contracts/cli.md §4.4).
func atomicWriteSettings(path string, s *config.Settings) error {
	if s == nil {
		// json.MarshalIndent renders a nil *Settings as "null" — a file
		// LoadSettings would silently load as defaults — so refuse the
		// write rather than persist an empty document over real settings
		// (the same refusal FileStateStore.Save makes for a nil state).
		return fmt.Errorf("cannot write %s: settings is nil — pass mergeSettings' validated result, never a nil *Settings (FR-004)", path)
	}

	// T022: traversal guard, pre-Stat (SC-003 — no probe on a traversing
	// path). The raw path is judged, never a Clean'd form, so a ".."
	// segment cannot reach the writability probe, the temp-file write, or
	// the rename; the error names the path per contracts/cli.md §1.7.
	if hasTraversalSegments(path) {
		return fmt.Errorf(`cannot write %s: path contains ".." traversal segments`, path)
	}

	// Writability pre-check: scaffoldConfigDir's stat-first shape, so the
	// failures Stat can see — a config path occupied by a regular file, a
	// parent that cannot be traversed — error here, naming the path,
	// before any write is attempted (no truncated file on the edge case).
	configDir := filepath.Dir(path)
	info, err := os.Stat(configDir)
	if err == nil && !info.IsDir() {
		return fmt.Errorf("cannot write %s: config path %s exists but is not a directory", path, configDir)
	}
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("cannot write %s: failed to stat config dir %s: %w", path, configDir, err)
	}
	// Missing config dir: create it with 0700. MkdirAll is a no-op when
	// the directory already exists (it never re-chmods), so this also
	// closes the race where the dir vanishes between Stat and the write.
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return fmt.Errorf("cannot write %s: failed to create config dir %s: %w", path, configDir, err)
	}

	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("cannot write %s: failed to marshal settings: %w", path, err)
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		// WriteFile may have created a partial temp file before failing
		// (ENOSPC mid-write, EACCES on a read-only config dir). The temp
		// file is exclusively this call's — removing it cannot touch
		// anything else — and the target was never opened, so the
		// existing settings.json cannot have been truncated.
		os.Remove(tmp)
		return fmt.Errorf("cannot write %s: failed to write temp file %s: %w", path, tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		// The rename error outranks the removal's; a leftover temp file
		// would only fail the next run's write, never corrupt the target.
		os.Remove(tmp)
		return fmt.Errorf("cannot write %s: failed to rename %s into place: %w", path, tmp, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// T019: interactive init prompt flow
// ---------------------------------------------------------------------------

// initPromptField describes one huh.Input in initInteractive's second form:
// everything the flow needs to render, seed, validate, and harvest one
// per-role field. It is a plain data record — deliberately free of huh
// types — because an interactive huh form cannot run headlessly under go
// test: the flow functions stay small and the testable logic (prompt
// seeding and validation wiring) lives in this record's constructors and
// the validate*PromptValue helpers, which tests reach directly.
type initPromptField struct {
	// title is the huh Input title shown above the field.
	title string
	// description is the huh Input help line naming the settings.json
	// field and the empty-submit-keeps-current semantics.
	description string
	// seed is the value the Input is pre-filled with (FR-005): the
	// existing settings.json value when set, else the contracts/cli.md
	// §1.2 contract default. An untouched submit returns the seed and a
	// cleared submit returns ""; both mean keep the current value — the
	// downstream resolution (the T015/T016 builders for role fields, the
	// runInit wiring for the common slackWorkspaceUrl) treats an empty
	// submission like an omitted flag (contracts/cli.md §1.4).
	seed string
	// validate is huh's Validate callback for the field: it checks a
	// submitted value through the pkg/config validator chain (research.md
	// Decision 2 — consumed, never duplicated); an error re-prompts
	// inline via huh's error display.
	validate func(string) error
	// apply stores a submitted value into the initFlags the flow returns
	// — the same struct the non-interactive flag path fills — so both
	// paths resolve through the T015/T016 builders and the T017 merge
	// unchanged.
	apply func(*initFlags, string)
}

// validateSlackWorkspacePromptValue is the common slackWorkspaceUrl prompt's
// Validate callback (research.md Decision 2): the value is checked by
// config.ValidateSlackURL — the same exported validator LoadSettings applies
// at load time — never by a re-implemented copy of the rule. Settings.Validate
// deliberately omits the slackWorkspaceUrl shape check (its doc pins that
// check in LoadSettings), so that exported validator is this field's
// pkg/config surface. An empty value passes: an empty submit keeps the
// current value, and what persists is resolved downstream and re-validated
// by the merge.
func validateSlackWorkspacePromptValue(value string) error {
	if value == "" {
		return nil
	}
	return config.ValidateSlackURL(value)
}

// validateCollectorPromptValue is the collector prompts' Validate callback
// (research.md Decision 2 — consume pkg/config's rules, never duplicate
// them): it wraps the submitted value in a one-field config.Settings and
// calls Settings.Validate, the exact surface the T015 builder and the T017
// merge validate through, so a value the prompt accepts can never diverge
// from what the loader would later reject. An empty value passes: an empty
// submit keeps the current value, and the builder's fallback chain plus the
// merge's Validate resolve what actually persists.
func validateCollectorPromptValue(field, value string) error {
	if value == "" {
		return nil
	}
	probe := &config.CollectorConfig{}
	switch field {
	case "ingestEndpoint":
		probe.IngestEndpoint = value
	case "sshTarget":
		probe.SSHTarget = value
	case "stateDir":
		probe.StateDir = value
	default:
		return fmt.Errorf("internal error: unknown collector prompt field %q", field)
	}
	return (&config.Settings{Collector: probe}).Validate()
}

// validateServerPromptValue is the server prompts' Validate callback. It
// follows validateCollectorPromptValue's one-field Settings.Validate wiring
// with one structural accommodation: ServerConfig.Validate checks ingestBind
// unconditionally (CC-FR-002 — an empty bind is a missing address, not an
// unset option), so a probe carrying only dataDir or mcpAccessConfig would
// fail on its own empty bind. The probe therefore carries
// config.DefaultServerIngestBind as a companion: a constant, always-valid
// bind that only keeps the probe's unrelated fields from failing this
// field's check. The bind the user actually submits is validated by its own
// prompt, and both values are re-validated by the builder and the merge —
// the companion is wiring, not a second rule.
func validateServerPromptValue(field, value string) error {
	if value == "" {
		return nil
	}
	probe := &config.ServerConfig{IngestBind: config.DefaultServerIngestBind}
	switch field {
	case "dataDir":
		probe.DataDir = value
	case "ingestBind":
		probe.IngestBind = value
	case "mcpAccessConfig":
		probe.MCPAccessConfig = value
	default:
		return fmt.Errorf("internal error: unknown server prompt field %q", field)
	}
	return (&config.Settings{Server: probe}).Validate()
}

// slackWorkspacePromptField builds the slackWorkspaceUrl prompt field,
// common to both roles (FR-002). The seed is the existing value — which
// LoadSettings never leaves empty, it re-defaults "" to the default
// workspace URL — falling back to config.DefaultSettings for a
// hand-constructed existing, so the default literal stays owned by
// pkg/config.
func slackWorkspacePromptField(existing *config.Settings) initPromptField {
	seed := config.DefaultSettings().SlackWorkspaceURL
	if existing != nil && existing.SlackWorkspaceURL != "" {
		seed = existing.SlackWorkspaceURL
	}
	return initPromptField{
		title:       "Slack workspace URL",
		description: "slackWorkspaceUrl — common to both roles; https://*.slack.com (empty keeps current)",
		seed:        seed,
		validate:    validateSlackWorkspacePromptValue,
		apply:       func(f *initFlags, v string) { f.SlackWorkspaceURL = v },
	}
}

// collectorPromptFields builds the collector role's second-form prompts in
// research.md Decision 1's order: slackWorkspaceUrl, then the three
// collector fields. Each seed is the existing section's value, else the
// contracts/cli.md §1.2 contract default — the same fallback chain
// buildCollectorConfig (T015) resolves through — and existing is read,
// never mutated (the section is snapshotted by value). IngestEndpoint has
// no non-empty default: "" means the collector is not yet configured and
// is valid at init (FR-002).
func collectorPromptFields(existing *config.Settings) []initPromptField {
	var prev config.CollectorConfig
	if existing != nil && existing.Collector != nil {
		prev = *existing.Collector
	}
	return []initPromptField{
		slackWorkspacePromptField(existing),
		{
			title:       "Ingest endpoint",
			description: "collector.ingestEndpoint — HTTPS URL of the ingest receiver (empty keeps current)",
			seed:        prev.IngestEndpoint,
			validate:    func(v string) error { return validateCollectorPromptValue("ingestEndpoint", v) },
			apply:       func(f *initFlags, v string) { f.IngestEndpoint = v },
		},
		{
			title:       "SSH tunnel target",
			description: "collector.sshTarget — [user@]host[:port], allow-list characters only (empty keeps current)",
			seed:        firstNonEmpty(prev.SSHTarget, config.DefaultCollectorSSHTarget),
			validate:    func(v string) error { return validateCollectorPromptValue("sshTarget", v) },
			apply:       func(f *initFlags, v string) { f.SSHTarget = v },
		},
		{
			title:       "Collector state directory",
			description: "collector.stateDir — checkpoint directory, no \"..\" segments (empty keeps current)",
			seed:        firstNonEmpty(prev.StateDir, config.DefaultCollectorStateDir),
			validate:    func(v string) error { return validateCollectorPromptValue("stateDir", v) },
			apply:       func(f *initFlags, v string) { f.StateDir = v },
		},
	}
}

// serverPromptFields builds the server role's second-form prompts in
// research.md Decision 1's order: slackWorkspaceUrl, then the three server
// fields. Seeds follow the same existing-then-default chain
// buildServerConfig (T016) resolves through, and existing is read, never
// mutated. MCPAccessConfig has no non-empty default: "" means MCP access
// is not configured and is valid at init (FR-003).
func serverPromptFields(existing *config.Settings) []initPromptField {
	var prev config.ServerConfig
	if existing != nil && existing.Server != nil {
		prev = *existing.Server
	}
	return []initPromptField{
		slackWorkspacePromptField(existing),
		{
			title:       "Server data directory",
			description: "server.dataDir — storage root for raw/ and slack.db, no \"..\" segments (empty keeps current)",
			seed:        firstNonEmpty(prev.DataDir, config.DefaultServerDataDir),
			validate:    func(v string) error { return validateServerPromptValue("dataDir", v) },
			apply:       func(f *initFlags, v string) { f.DataDir = v },
		},
		{
			title:       "Ingest bind address",
			description: "server.ingestBind — loopback host:port for the ingest receiver (empty keeps current)",
			seed:        firstNonEmpty(prev.IngestBind, config.DefaultServerIngestBind),
			validate:    func(v string) error { return validateServerPromptValue("ingestBind", v) },
			apply:       func(f *initFlags, v string) { f.IngestBind = v },
		},
		{
			title:       "MCP access config",
			description: "server.mcpAccessConfig — path to the MCP access config (empty keeps current)",
			seed:        prev.MCPAccessConfig,
			validate:    func(v string) error { return validateServerPromptValue("mcpAccessConfig", v) },
			apply:       func(f *initFlags, v string) { f.MCPAccessConfig = v },
		},
	}
}

// promptRolePreselect resolves the role initInteractive's huh Select
// preselects (research.md Decision 1): a --role carried by the invocation
// wins when it names a real role, then an existing section in settings.json
// — a re-run defaults to the role the host already fills — else "" for a
// fresh host, where huh highlights the first option and the user chooses.
// On a dual-role host collector wins for determinism; either way the
// operator can navigate to the other option before submitting.
func promptRolePreselect(role string, existing *config.Settings) string {
	if role == initRoleCollector || role == initRoleServer {
		return role
	}
	if existing != nil {
		if existing.Collector != nil {
			return initRoleCollector
		}
		if existing.Server != nil {
			return initRoleServer
		}
	}
	return ""
}

// initInteractive runs init's interactive prompt flow (T019, FR-001/FR-005,
// research.md Decision 1): a first huh form asks which role this host
// fills, and a second form of per-role huh.Input prompts collects the
// chosen role's fields. It returns the submitted values as an initFlags —
// the same struct the non-interactive flag path fills — so the T021
// orchestration can run both paths through the identical builder, merge,
// and atomic-write chain. role, the --role flag's binding target, is
// updated in place with the chosen role and echoed in flags.Role.
//
// Prompt seeding and per-field validation are deliberately not inline: the
// field specs come from collectorPromptFields/serverPromptFields and the
// Validate callbacks from the validate*PromptValue helpers, because a huh
// form cannot run headlessly under go test — this function only wires them
// together. Per field, the Input is pre-filled with the seed (existing
// value, else the contracts/cli.md §1.2 default); submitting the seed
// unchanged or clearing it to empty both keep the current value, because
// the downstream resolution treats an empty submission like an omitted
// flag (contracts/cli.md §1.4). A non-empty submission is validated inline
// through pkg/config (research.md Decision 2 — the rules are consumed,
// never duplicated) and an invalid entry re-prompts via huh's error
// display. An aborted form (Ctrl-C) is classified by initPromptError
// (T020): huh.ErrUserAborted is matched via errors.Is through the %w wrap
// and surfaces as a clean non-zero exit with nothing written (spec Edge
// Case 9).
func initInteractive(existing *config.Settings, role *string) (initFlags, error) {
	if role == nil {
		return initFlags{}, fmt.Errorf("initInteractive requires a non-nil role pointer — pass the --role flag's binding target so the select can record the chosen role")
	}

	// First form: role selection. Binding .Value(role) preselects the
	// option matching the incoming role (a valid --role, else an existing
	// section) and records the chosen role back through the same pointer.
	*role = promptRolePreselect(*role, existing)
	roleForm := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Which role does this host fill?").
				Options(
					huh.NewOption("collector", initRoleCollector),
					huh.NewOption("server", initRoleServer),
				).
				Value(role),
		),
	)
	if err := roleForm.Run(); err != nil {
		return initFlags{}, initPromptError("role selection", err)
	}

	// Second form: the chosen role's fields only — a collector operator
	// never sees server.* prompts and vice versa (research.md Decision 1).
	var fields []initPromptField
	switch *role {
	case initRoleCollector:
		fields = collectorPromptFields(existing)
	case initRoleServer:
		fields = serverPromptFields(existing)
	default:
		return initFlags{}, fmt.Errorf("internal error: role select returned unknown role %q", *role)
	}

	inputs := make([]huh.Field, 0, len(fields))
	values := make([]string, len(fields))
	for i, field := range fields {
		values[i] = field.seed
		inputs = append(inputs, huh.NewInput().
			Title(field.title).
			Description(field.description).
			Value(&values[i]).
			Validate(field.validate))
	}
	if err := huh.NewForm(huh.NewGroup(inputs...)).Run(); err != nil {
		return initFlags{}, initPromptError(*role+" fields", err)
	}

	// Harvest the submitted values into the flag-shaped result. Untouched
	// fields carry their seed and cleared fields carry "" — both resolve
	// to the kept current value downstream.
	flags := initFlags{Role: *role}
	for i, field := range fields {
		field.apply(&flags, values[i])
	}
	return flags, nil
}

// ---------------------------------------------------------------------------
// T020: Ctrl-C (huh abort) classification
// ---------------------------------------------------------------------------

// initPromptError converts a huh form error from initInteractive (T019)
// into the error the command returns (T020, spec Edge Case 9,
// contracts/cli.md §1.3 and §1.8): a user abort — the operator pressed
// Ctrl-C — is matched through the wrap chain with
// errors.Is(err, huh.ErrUserAborted) and surfaces as a clean "canceled,
// nothing written" error, while any other huh failure keeps T019's stage
// context. Both branches wrap the original error with %w, so the abort
// sentinel stays reachable at the command boundary (errors.Is keeps
// matching through any further wrapping there), and main.go's Execute
// error path turns the returned error into exit code 1 — the non-zero
// exit Edge Case 9 demands.
//
// The no-write half of Edge Case 9 holds by construction rather than by
// compensation: initInteractive completes before the merge/atomic-write
// chain runs, so an abort leaves settings.json exactly as it was — no
// role section is merged, no temp file is created, and an existing file
// stays byte-identical. There is deliberately no cleanup step here that
// could imply a write ever happened.
//
// stage names where the flow stopped ("role selection" or "<role>
// fields") so the operator can tell which form they escaped; err MUST be
// non-nil — both call sites guard on it.
func initPromptError(stage string, err error) error {
	if errors.Is(err, huh.ErrUserAborted) {
		return fmt.Errorf("init canceled at %s: no settings were written: %w", stage, err)
	}
	return fmt.Errorf("init canceled at %s: %w", stage, err)
}

// runInit is init's orchestration (T021, FR-001 through FR-006): it wires
// the T014 invocation guard, the settings load, the T015/T016 builders,
// the T017 merge, and the T018 atomic write into the role-provisioning
// flow the T009-T012 command-path tests pin.
//
// Ordering contract — validation before any write I/O. The write path
// follows the task's declared sequence (scaffold → migrate → atomic
// write), but every validation error MUST return "before I/O beyond
// read": T012's atomicity cases assert a failed run's config dir holds no
// scaffolded starter either, so the load, the interactive-or-flags
// branch, the builder validation, and the merge all run read-only first.
// scaffoldConfigDir, migrateFiles, and atomicWriteSettings only execute
// once the merged Settings has passed Settings.Validate — a rejected
// invocation leaves the config dir exactly as it was (FR-006,
// contracts/cli.md §1.4/§1.6/§1.8).
//
// Load gate (FR-004): a settings.json that exists but cannot be loaded —
// unreadable, malformed JSON, or failing load-time validation — aborts
// init rather than merging from silently-degraded defaults over a file it
// could not read. A missing file loads as defaults (pkg/config's
// documented behavior), which is the fresh-host path.
//
// The load also looks ahead through the legacy ~/.config/get-out
// directory, read-only: when the new config dir has no settings.json but
// the legacy one does, migrateFiles (below) carries that file over ahead
// of the write, so the merge builds on the legacy file's typed values —
// non-role fields and the inactive role's section preserved — instead of
// clobbering them with fresh defaults.
//
// Branch (contracts/cli.md §1.2/§1.3): a --role on the command line —
// required off-TTY by the T014 guard — drives the flag path through
// buildCollectorConfig/buildServerConfig directly; a TTY with no --role
// runs initInteractive (T019) first, whose submitted initFlags flow
// through the identical builder → merge → write chain.
//
// After the write: secrets.Migrate (unchanged Phase 0 wiring, non-fatal)
// and the role-aware next-steps box.
func runInit(cmd *cobra.Command, args []string) error {
	newDir := configDir
	settingsPath := filepath.Join(newDir, "settings.json")

	// T014: role-aware invocation guard. MUST run before scaffoldConfigDir
	// and any other write (contracts/cli.md §1.8, spec Edge Case 1) so a
	// rejected invocation leaves the config dir exactly as it was.
	if err := validateInitInvocation(initFlagValues, isTerminal()); err != nil {
		return err
	}

	// T022: --config traversal guard, before any probe. The first place
	// runInit would touch the config path is the legacy-lookahead Stat
	// below (then scaffoldConfigDir, migrateFiles, and the atomic write);
	// a --config value with ".." segments is rejected on its raw value
	// here instead — no Stat, no scaffold, no migration, no write — the
	// same refusal boundary collect and pkg/collector's loaders apply to
	// the flag (SC-003/SC-004; contracts/cli.md §1.8's "error naming
	// path, no partial file"). scaffoldConfigDir and atomicWriteSettings
	// re-apply the guard for direct callers.
	if hasTraversalSegments(newDir) {
		return fmt.Errorf(`config dir %q contains ".." traversal segments — use a --config directory without ".." segments`, newDir)
	}

	// Resolve the settings the merge builds on — read-only, before any
	// write. The new config dir's settings.json wins; when it is absent
	// but the legacy ~/.config/get-out copy exists, migrateFiles (below)
	// would carry that file over ahead of the write, so the merge loads
	// it now instead of clobbering its values with fresh defaults.
	home, _ := os.UserHomeDir()
	oldDir := filepath.Join(home, ".config", "get-out")
	loadPath := settingsPath
	if oldDir != newDir {
		if _, err := os.Stat(settingsPath); os.IsNotExist(err) {
			legacyPath := filepath.Join(oldDir, "settings.json")
			if _, statErr := os.Stat(legacyPath); statErr == nil {
				loadPath = legacyPath
			}
		}
	}

	// FR-004: a load error aborts — init never merges from
	// silently-degraded defaults over a file it could not read.
	loadResult, err := config.LoadSettings(loadPath)
	if err != nil {
		return fmt.Errorf("cannot provision role: load %s: %w", loadPath, err)
	}
	existing := loadResult.Settings

	// Branch (§1.2/§1.3): flags present drive the builders directly; a
	// TTY with no --role runs the huh prompt flow first. Off-TTY the T014
	// guard has already rejected a missing --role, so flags.Role is a
	// validated role on the flag path.
	flags := initFlagValues
	if isTerminal() && initFlagValues.Role == "" {
		flags, err = initInteractive(existing, &initFlagValues.Role)
		if err != nil {
			// initPromptError (T020) already classified an abort; nothing
			// has been written at this point, so returning keeps the
			// canceled-prompt "no settings were written" promise true.
			return err
		}
	}

	// Build and merge the chosen role's section — still read-only, so
	// every §1.6 field-prefixed validation error returns before
	// scaffoldConfigDir creates anything (T012's no-scaffolded-starter
	// atomicity contract).
	var section any
	switch flags.Role {
	case initRoleCollector:
		section, err = buildCollectorConfig(flags, existing)
	case initRoleServer:
		section, err = buildServerConfig(flags, existing)
	default:
		return fmt.Errorf("internal error: unresolved role %q after the invocation guard", flags.Role)
	}
	if err != nil {
		return err
	}
	merged, err := mergeSettings(existing, flags.Role, section)
	if err != nil {
		return err
	}

	// Common slackWorkspaceUrl: the wiring owns it (the T015/T016 builders
	// are role-scoped). An empty flag or prompt submission keeps the
	// loaded value — which LoadSettings never leaves empty, it re-defaults
	// "" to the default workspace URL — and a non-empty one is validated
	// by the same exported pkg/config validator the loader and the T019
	// prompt apply (research.md Decision 2 — consumed, never duplicated).
	if flags.SlackWorkspaceURL != "" {
		if err := config.ValidateSlackURL(flags.SlackWorkspaceURL); err != nil {
			return fmt.Errorf("slackWorkspaceUrl: %w", err)
		}
		merged.SlackWorkspaceURL = flags.SlackWorkspaceURL
	}

	// Write path, in the task's declared sequence: scaffold starter
	// files, migrate the legacy directory, then persist the validated
	// merge atomically (T018). scaffoldConfigDir's starter settings.json
	// ("{}") is immediately replaced by the atomic write — the starter
	// exists only for the no-role Phase 0 shape TestRunInit_Phase0
	// scaffolds; here the merged file is the real product.
	created, err := scaffoldConfigDir(newDir)
	if err != nil {
		return err
	}
	fmt.Printf("Config directory: %s\n", newDir)
	for _, name := range created {
		fmt.Printf("Created %s template.\n", name)
	}

	// Migration from old directory (Step 2).
	if oldDir != newDir {
		if _, err := os.Stat(oldDir); err == nil {
			fmt.Println("Found existing config at ~/.config/get-out — migrating files...")
			if err := migrateFiles(oldDir, newDir); err != nil {
				return fmt.Errorf("migration failed: %w", err)
			}
			fmt.Println("Migration complete. You may delete ~/.config/get-out/ when ready.")
		}
	}

	if err := atomicWriteSettings(settingsPath, merged); err != nil {
		return err
	}
	printProvisionedSettings(flags.Role, merged)
	fmt.Printf("✓ settings.json written to %s\n", settingsPath)

	// Step 5 removed: Drive folder ID prompt deleted in #19 (Drive removal Phase 0)
	// Orphaned Drive files are user-managed; no path handling added here.

	// Step 6: Migrate secrets to SecretStore (idempotent; safe to call every init).
	// Interactivity is derived from the TTY itself now that the legacy
	// --non-interactive flag is removed (T013): the huh confirm only makes
	// sense on a real terminal, and secrets.Migrate already treats a failed
	// prompt as non-interactive. The role-aware guard (T014) separately
	// rejects a role-less non-TTY run before this point.
	interactive := isTerminal()
	migratePromptFn := secrets.PromptFunc(func(message string) (bool, error) {
		var confirm bool
		form := huh.NewForm(
			huh.NewGroup(
				huh.NewConfirm().
					Title(message).
					Value(&confirm),
			),
		)
		if err := form.Run(); err != nil {
			return false, err
		}
		return confirm, nil
	})
	if err := secrets.Migrate(secretStore, configDir, interactive, migratePromptFn); err != nil {
		// Non-fatal: log but don't fail init
		fmt.Printf("Warning: secret migration incomplete: %v\n", err)
	}

	// Step 7: Print role-aware next steps.
	fmt.Println()
	fmt.Println(boxStyle.Render(initNextSteps(flags.Role)))

	return nil
}

// printProvisionedSettings echoes the accepted fields for the provisioned
// role (contracts/cli.md §1.3's output shape): one "✓ <field> = <value>"
// per resolved field, with the settings.json path printed by the caller
// after it. None of these fields are secrets — slackBotToken lives in the
// SecretStore, never in settings.json (§1.7/§4.4) — so every value is safe
// to echo. It runs only after atomicWriteSettings succeeded, so a failed
// run prints nothing partial.
func printProvisionedSettings(role string, s *config.Settings) {
	fmt.Printf("✓ slackWorkspaceUrl = %s\n", s.SlackWorkspaceURL)
	switch role {
	case initRoleCollector:
		if s.Collector == nil {
			return
		}
		endpoint := s.Collector.IngestEndpoint
		if endpoint == "" {
			endpoint = "(not yet configured)"
		}
		fmt.Printf("✓ collector.ingestEndpoint = %s\n", endpoint)
		fmt.Printf("✓ collector.sshTarget = %s\n", s.Collector.SSHTarget)
		fmt.Printf("✓ collector.stateDir = %s\n", s.Collector.StateDir)
		if s.Ollama != nil {
			endpoint, model := effectiveOllamaConfig(s.Ollama)
			fmt.Printf("✓ ollama.enabled = %t\n", s.Ollama.Enabled)
			fmt.Printf("✓ ollama.endpoint = %s\n", endpoint)
			fmt.Printf("✓ ollama.model = %s\n", model)
		}
	case initRoleServer:
		if s.Server == nil {
			return
		}
		fmt.Printf("✓ server.dataDir = %s\n", s.Server.DataDir)
		fmt.Printf("✓ server.ingestBind = %s\n", s.Server.IngestBind)
		mcp := s.Server.MCPAccessConfig
		if mcp == "" {
			mcp = "(not configured)"
		}
		fmt.Printf("✓ server.mcpAccessConfig = %s\n", mcp)
	}
}

// initNextSteps renders the role-aware next-steps box (T021): the
// recommended command sequence follows the role the host just
// provisioned, so a collector operator is pointed at the Chrome/collect
// pipeline and a server operator at the ingest receiver. The v1 Drive
// cleanup note stays in both variants — DR-FR-004 keeps orphaned
// credentials user-managed, and init is the one command a v1 upgrader is
// guaranteed to run.
func initNextSteps(role string) string {
	var b strings.Builder
	b.WriteString("Next Steps:\n")
	switch role {
	case initRoleCollector:
		b.WriteString("  1. Run: get-out setup-browser (launch Chrome + verify Slack)\n")
		b.WriteString("  2. Run: get-out doctor (collector health battery)\n")
		b.WriteString("  3. Run: get-out collect (first incremental pass)\n")
		b.WriteString("  4. Run: get-out status (checkpoint freshness)\n")
	case initRoleServer:
		b.WriteString("  1. Run: get-out doctor (server health battery)\n")
		b.WriteString("  2. Run: get-out ingest (append-only ingest receiver)\n")
		b.WriteString("  3. Run: get-out status (archive freshness lens)\n")
	}
	b.WriteString("\nOrphaned v1 Drive credentials at ~/.get-out/credentials.json,\n")
	b.WriteString("token.json and keychain entries SHOULD be deleted manually (this\n")
	b.WriteString("command never auto-deletes user files):\n")
	b.WriteString("  rm ~/.get-out/credentials.json ~/.get-out/token.json\n")
	return b.String()
}

// migrateFiles copies files from oldDir to newDir that don't already exist in newDir.
func migrateFiles(oldDir, newDir string) error {
	for _, filename := range managedFiles {
		srcPath := filepath.Join(oldDir, filename)
		dstPath := filepath.Join(newDir, filename)

		// Skip if source doesn't exist.
		if _, err := os.Stat(srcPath); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return fmt.Errorf("failed to stat %s: %w", srcPath, err)
		}

		// Skip if destination already exists.
		if _, err := os.Stat(dstPath); err == nil {
			continue
		}

		// Read source.
		data, err := os.ReadFile(srcPath)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", srcPath, err)
		}

		// Write destination with appropriate permissions.
		perm := os.FileMode(0644)
		if sensitiveFiles[filename] {
			perm = 0600
		}
		if err := os.WriteFile(dstPath, data, perm); err != nil {
			return fmt.Errorf("failed to write %s: %w", dstPath, err)
		}
		fmt.Printf("  Migrated %s\n", filename)
	}
	return nil
}

// isTerminal is defined in helpers.go

// ---------------------------------------------------------------------------
// T020–T025: doctor command
// ---------------------------------------------------------------------------

var doctorCmd = &cobra.Command{
	Use:          "doctor",
	Short:        "Check system health before exporting",
	SilenceUsage: true,
	Long: `Run health checks to diagnose common setup issues.

Checks:
  1.  Config directory exists and has correct permissions
  2.  conversations.json is valid
  3.  people.json is present
  4.  Chrome is reachable on the configured port
  5.  A Slack tab is open in Chrome
  6.  Ollama sensitivity filter reachable (collector: fails when ollama.enabled is not true)
  7.  Orphaned Drive credentials warning (credentials.json/token.json if present)
  8.  Legacy v1 background service warning (hourly scheduler removed in #19, if installed)
  9.  Collector checkpoint health (collector-state.json; a corrupt file is a warning)
  10. Orphaned v1 export-index.json warning (Drive-era checkpoint replaced by collector-state.json)
  11. Plaintext slackBotToken warning (legacy settings.json key, if present)

Orphaned Drive files, the legacy v1 service, and the plaintext slackBotToken
key are warnings only — the user SHOULD remove them manually.

The collector-state.json health note is non-blocking per the 006 collector
contract (contracts/collector.md): a corrupt checkpoint is reported as a
warning so scripted "doctor && collect" flows keep working — get-out collect
is the hard gate that fails fast on a corrupt state file.

Exits 0 when all checks pass or only warnings exist.
Exits 1 when any check fails.`,
	RunE: runDoctor,
}

func init() {
	rootCmd.AddCommand(doctorCmd)
}

func runDoctor(cmd *cobra.Command, args []string) error {
	home, _ := os.UserHomeDir()
	d := runDoctorChecks(os.Stdout, home, runtime.GOOS)
	if d.failCount > 0 {
		os.Exit(1)
	}
	return nil
}

// doctor aggregates one doctor run's output and pass/warn/fail counters.
// It owns the writer its checks print to, so tests capture doctor output
// by construction (a bytes.Buffer) instead of swapping the process-global
// os.Stdout — the previous captureStdout test helper was a cross-test
// isolation hazard under -race -count=1, and counter updates used to
// spread across three pointer parameters (Constitution: Testability;
// Go pack TC-005/TC-010).
type doctor struct {
	w         io.Writer
	passCount int
	warnCount int
	failCount int
	// dualRole gates section's role labels: true only when the run detected
	// both a collector and a server section in settings.json.
	// runDoctorChecks sets it after LoadSettings (T024's wiring; the server
	// suite's section call sites land with T032); the zero value (false)
	// leaves section a no-op, so single-role and no-role output stays
	// unchanged (contracts/cli.md §2.4).
	dualRole bool
}

// newDoctor returns a doctor that records and prints its results to w.
func newDoctor(w io.Writer) *doctor {
	return &doctor{w: w}
}

// pass records a passing check and prints its ✓ line.
func (d *doctor) pass(msg string) {
	fmt.Fprintln(d.w, passStyle.Render("  ✓ "+msg))
	d.passCount++
}

// warn records a warning and prints its ⚠ line.
func (d *doctor) warn(msg string) {
	fmt.Fprintln(d.w, warnStyle.Render("  ⚠ "+msg))
	d.warnCount++
}

// fail records a failing check and prints its ✗ line.
func (d *doctor) fail(msg string) {
	fmt.Fprintln(d.w, failStyle.Render("  ✗ "+msg))
	d.failCount++
}

// hint prints an indented remediation line without touching any counter.
func (d *doctor) hint(msg string) {
	fmt.Fprintln(d.w, dimStyle.Render("    → "+msg))
}

// section prints a role's labeled header — `── Collector ──`,
// `── Server ──` — ahead of that role's check suite, so a human reading a
// dual-role run can attribute each pass/warn/fail to the role that produced
// it (contracts/cli.md §2.4 dual-role labeling). Single-role runs omit the
// header for compactness, making this a no-op when dualRole is unset. Like
// hint, it is presentation only: no pass/warn/fail counter is touched and
// formatDoctorSummary behavior is unchanged. Suite callers pass the role
// name as-is ("Collector", "Server"); the title is interpolated verbatim.
func (d *doctor) section(title string) {
	if !d.dualRole {
		return
	}
	fmt.Fprintln(d.w, "── "+title+" ──")
}

// runDoctorChecks is runDoctor's extracted body: the full doctor
// orchestration — banner, settings load with degradation to defaults,
// every check in order, and the summary — minus the os.Exit, so the
// branching the command gained in config-cleanup-v2 (CS-005 settings
// degradation, CC-FR-004 hygiene warning, conditional Ollama check) is
// directly testable. home and goos are parameters rather than
// environment reads so the legacy-service and old-config-dir checks stay
// hermetic under test; an empty home (unresolvable HOME) skips
// legacy-service detection, matching the previous inline guard.
func runDoctorChecks(w io.Writer, home, goos string) *doctor {
	d := newDoctor(w)

	fmt.Fprintln(w, "─────────────────────────────────────────")
	fmt.Fprintln(w, "  get-out doctor")
	fmt.Fprintln(w, "─────────────────────────────────────────")
	fmt.Fprintln(w)

	// Load settings for role detection (T024/FR-007) and the configured
	// Slack workspace URL: pointer presence of the optional collector and
	// server sections decides which suites run below.
	doctorSettingsPath := filepath.Join(configDir, "settings.json")
	doctorSettings, settingsErr := config.LoadSettings(doctorSettingsPath)

	// A hard settings load error (unreadable file, malformed JSON, invalid
	// values) must not crash doctor before its remaining checks run
	// (CS-005): report the failure as a warning and degrade to defaults
	// rather than dereference the nil *LoadResult a failed load returns.
	// The degraded run has neither role section, so only the baseline
	// checks run and the no-role hint below fires — the load failure
	// itself is the first warning the operator sees.
	if settingsErr != nil {
		d.warn("settings.json failed to load: " + settingsErr.Error())
		doctorSettings = &config.LoadResult{Settings: config.DefaultSettings()}
	}

	// Check 1: Config directory (also reports active secret backend)
	d.checkConfigDir(configDir, secretBackend)

	// Orphaned Drive credentials: warn if present, do not fail (DR-FR-004 permit)
	d.checkOrphanedDriveCredentials(configDir, secretStore)

	// Plaintext slackBotToken (CC-FR-004): hygiene warning sourced from the
	// loader's stale-key warnings — warn only, never fail, value never printed.
	// Reuses the LoadResult already obtained for SlackWorkspaceURL so the file
	// is not re-read or re-parsed (D4 single detection mechanism).
	d.checkPlaintextSlackToken(doctorSettings, configDir)

	// T043: orphaned v1 export-index.json — the Drive-era checkpoint that
	// collector-state.json replaced (research.md Decision 1). Same orphan
	// class as the Drive files above: warning only, manual removal.
	d.checkOrphanedExportIndex(configDir)

	// Legacy v1 background service: read-only detection of the stranded hourly
	// scheduler; warns with manual removal commands (DR-FR-008 — no file created).
	if home != "" {
		d.checkLegacyService(home, goos)
	}

	// Check 2: conversations.json
	d.checkConversations(configDir)

	// Check 3: people.json
	d.checkPeople(configDir)

	// T043: collector checkpoint health note — non-blocking by the
	// contracts/collector.md CLI contract; see checkCollectorState.
	d.checkCollectorState(configDir)

	// T024 (FR-007): role detection is pointer presence of the optional
	// sections, never field contents (contracts/cli.md §2.3) — `collector:
	// {}` counts as the collector role with its fields defaulted at load.
	// The three former unconditional checks (Chrome, Slack tab, Ollama) now
	// run only inside the collector suite, so no-role and server-only hosts
	// see baseline counts without them (research.md Decision 3).
	hasCollector := doctorSettings.Collector != nil
	hasServer := doctorSettings.Server != nil

	// T006's section() contract: role labels render only on a dual-role
	// run. Set here after role detection, exactly as the dualRole doc
	// comment pins (the T024 wiring half; the server suite's call sites
	// land with T032).
	d.dualRole = hasCollector && hasServer

	// Collector suite (FR-008): the collector role's checks. A failure
	// inside the suite never suppresses the baseline results above or the
	// checks that follow — counts are additive (FR-007's dual-role edge
	// case: one suite's failure MUST NOT hide another's results).
	if hasCollector {
		d.runCollectorSuite(doctorSettings.Settings)
	}

	// Server suite (FR-009, T032): the server role's four checks. Counts
	// are additive with the collector suite above — one suite's failure
	// MUST NOT hide the other's results (FR-007's dual-role edge case), and
	// the combined failCount drives runDoctor's exit condition.
	if hasServer {
		d.runServerSuite(doctorSettings.Settings)
	}

	// 009 FR-015: the embeddings check runs whenever the embeddings
	// section is present and enabled — its own gate, never a role gate,
	// because its consumers (get-out build's embedding pass, serve's
	// semantic_search) are not role-gated commands either. When the
	// section is absent or disabled, no embeddings pass or fail is
	// counted at all — the same silence the disabled Ollama sensitivity
	// filter gets (FR-010's precedent).
	if doctorSettings.Embeddings != nil && doctorSettings.Embeddings.Enabled {
		d.runEmbeddingsSuite(doctorSettings.Settings)
	}

	// T019: Old directory warning
	oldDir := filepath.Join(home, ".config", "get-out")
	if _, err := os.Stat(oldDir); err == nil {
		if _, err2 := os.Stat(configDir); err2 == nil && oldDir != configDir {
			d.warn("Old config dir ~/.config/get-out/ still exists alongside ~/.get-out/")
			d.hint("Run: rm -rf ~/.config/get-out/")
		}
	}

	// FR-007: neither role section present — the baseline above is the
	// whole battery, so point the operator at init. A hint, never a
	// counted warn or fail: the no-role state alone does not flip the
	// exit code (contracts/cli.md §2.5).
	if !hasCollector && !hasServer {
		d.hint("No role configured — run: get-out init --role collector|server")
	}

	formatDoctorSummary(w, d.passCount, d.warnCount, d.failCount)
	return d
}

// formatDoctorSummary writes the doctor check summary line to w.
func formatDoctorSummary(w io.Writer, pass, warn, fail int) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, "─────────────────────────────────────────")
	summary := fmt.Sprintf("  %d passed · %d warnings · %d failures", pass, warn, fail)
	if fail > 0 {
		fmt.Fprintln(w, failStyle.Render(summary))
	} else if warn > 0 {
		fmt.Fprintln(w, warnStyle.Render(summary))
	} else {
		fmt.Fprintln(w, passStyle.Render(summary))
	}
	fmt.Fprintln(w, "─────────────────────────────────────────")
}

// runCollectorSuite runs the collector role's six checks (FR-008,
// contracts cli.md §2.4): Chrome debug port (C1), Slack tab (C2), token
// validity (C3), Ollama plus model (C4, gated on ollama.enabled per
// FR-010), SSH reachability to the tunnel target (C5), and ingest health
// (C6). settings is the loaded settings whose Collector section is
// non-nil — the caller gates on pointer presence, matching §2.3's
// `collector: {}` rule. Every probe is bounded per FR-008 (Chrome 2s,
// Slack tab and token 5s, Ollama 5s, SSH 2s, ingest 2s); a timed-out
// probe reports its outcome rather than hanging the battery. Check
// failures count additively and never suppress the remaining checks, the
// baseline results, or (once both suites exist) the other suite's results.
func (d *doctor) runCollectorSuite(settings *config.Settings) {
	d.section("Collector")

	// T030 (spec Edge Case 7): traversal guard on collector.stateDir
	// before any state-path probe. LoadSettings already rejects a
	// traversing stateDir — the load failure above degrades to defaults,
	// so the suite never sees one through the normal path — and this
	// re-check consumes the same pkg/config rule at the point of use so a
	// direct suite caller can never probe a path collect would refuse,
	// the same point-of-use pattern the baseline orphan checks follow. A
	// traversing value is a validation-error diagnostic carrying the
	// pkg/config error text; no probe derived from it runs, and the
	// remaining checks do not read stateDir so they still run.
	if err := (&config.CollectorConfig{StateDir: settings.Collector.StateDir}).Validate(); err != nil {
		d.fail(err.Error())
		d.hint(`Use a collector.stateDir without ".." segments`)
	}

	// C1: Chrome debug port. The remaining browser checks depend on it.
	chromeOK := d.checkChrome(chromePort)

	// C2/C3: Slack tab and token validity. Both are skipped as warns —
	// never fails, never passes — when C1 fails, because their probe
	// target (a signed-in Slack tab) cannot exist without Chrome
	// (contracts/cli.md §2.4).
	if chromeOK {
		var slackSpinner *StatusSpinner
		if isTerminal() {
			slackSpinner = NewStatusSpinner()
			slackSpinner.Update("Checking Slack tab...")
			slackSpinner.Start()
		}
		d.checkSlackTab(chromePort, settings.SlackWorkspaceURL)
		if slackSpinner != nil {
			slackSpinner.Update("Checking Slack token...")
		}
		d.checkTokenValid(chromePort)
		if slackSpinner != nil {
			slackSpinner.Stop()
		}
	} else {
		d.warn("Slack tab check skipped (Chrome not reachable)")
		d.warn("Slack token check skipped (Chrome not reachable)")
	}

	// C4: Ollama sensitivity filter. collect refuses to run without an
	// enabled classifier (collect-push-required FR-005), so a collector
	// whose ollama section is absent or disabled is a failure here
	// (FR-009, superseding 007-v2-cli-roles FR-010's silence) — never
	// probed, since there is nothing configured to probe. When enabled,
	// the endpoint and model fall back to their defaults when unset, so
	// `{"ollama": {"enabled": true}}` probes the defaults rather than
	// empty strings.
	if settings.Ollama == nil || !settings.Ollama.Enabled {
		d.fail("Ollama: classifier disabled (ollama.enabled is not true) — get-out collect will refuse to run")
		d.hint("Run: get-out init --role collector (enables ollama), then ollama pull " + config.DefaultOllamaModel)
	} else if settings.Ollama.EffectiveBackend() == config.ClassifierBackendOpenAI {
		d.checkChatClassifier(settings.Ollama)
	} else {
		endpoint := settings.Ollama.Endpoint
		if endpoint == "" {
			endpoint = config.DefaultOllamaEndpoint
		}
		model := settings.Ollama.Model
		if model == "" {
			model = config.DefaultOllamaModel
		}
		d.checkOllama(endpoint, model)
	}

	// C5: SSH reachability to the tunnel target. An unset target falls
	// back to the default allow-listed lap1 (spec Edge Case 6) — the
	// check runs on the default, it never skips on an unset value.
	d.checkSSHReach(settings.Collector.SSHTarget)

	// C6: ingest health against the archive host. An unset endpoint is a
	// warn skip — an unconfigured collector is a setup state, not a fault.
	d.checkIngestHealth(settings.Collector.IngestEndpoint)
}

// runServerSuite runs the server role's four checks (FR-009,
// contracts/cli.md §2.4 S1-S4): data directory writable (S1), ingest
// receiver listening on the loopback bind (S2), slack.db present, fresh,
// and readable (S3), and MCP access config valid (S4, skipped entirely
// when unconfigured per FR-009's gating). settings is the loaded
// settings whose Server section is non-nil — the caller gates on pointer
// presence, matching §2.3's `server: {}` rule, and LoadSettings has
// already applied the DataDir/IngestBind defaults for the section. Every
// probe is bounded per FR-009 (TCP dial 2s, filesystem probes deferred to
// the OS without network round-trips); check failures count additively
// and never suppress the remaining checks, the baseline results, or the
// other suite's results.
func (d *doctor) runServerSuite(settings *config.Settings) {
	d.section("Server")

	// S1: data directory exists and is writable — the archive root the
	// ingest receiver and the SQLite build write into. DataDir is also
	// S3's probe root, but the two checks guard and probe independently:
	// a missing dir fails S1 and warns S3 (no database yet), each stating
	// its own outcome.
	d.checkDataDirWritable(settings.Server.DataDir)

	// S2: ingest receiver listening on the configured loopback bind. A
	// TCP dial suffices — "listening" is the question; an HTTP probe would
	// belong to the receiver's own health endpoint, not this check.
	d.checkIngestListening(settings.Server.IngestBind)

	// S3: slack.db presence, freshness, and readability.
	d.checkSlackDB(settings.Server.DataDir)

	// S4: MCP access config validity. Empty means unconfigured (FR-009
	// gating): no row at all, the same silence the disabled Ollama filter
	// gets.
	d.checkMCPConfig(settings.Server.MCPAccessConfig)
}

// runEmbeddingsSuite runs the embeddings check (009 FR-015, research.md
// §8): when the embeddings section is enabled, Ollama must be reachable
// and the configured embedding model available on the endpoint the build
// embeds through. The probe mirrors the collector suite's Ollama check —
// the same newOllamaClient seam, the same Ping-then-ModelAvailable
// sequence, bounded at 5 seconds — with embeddings-specific labels and
// remediations: the embedding model the build needs, and the rebuild
// that backfills the sidecar's incomplete set once the endpoint is
// healthy (a failed pass left embeddingsIncomplete, which the next
// build re-attempts). The suite's gate is the embeddings section alone,
// never a role section, because get-out build and get-out serve are not
// role-gated commands; when the section is absent or disabled the
// caller runs nothing, so no pass or fail is counted (FR-015's
// no-check rule, the disabled sensitivity filter's precedent).
func (d *doctor) runEmbeddingsSuite(settings *config.Settings) {
	d.section("Embeddings")

	// LoadSettings applies the section defaults for a present section, so
	// these fallbacks cover only the degraded-load path (a failed load
	// reconstructs defaults without the section) and hand-edited files a
	// library caller might bypass validation with — the same defensive
	// shape the collector suite's Ollama check takes.
	endpoint := settings.Embeddings.Endpoint
	if endpoint == "" {
		endpoint = config.DefaultEmbeddingsEndpoint
	}
	model := settings.Embeddings.Model
	if model == "" {
		model = config.DefaultEmbeddingsModel
	}

	client := newOllamaClient(endpoint, model)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.Ping(ctx); err != nil {
		d.fail(fmt.Sprintf("Embeddings: Ollama not reachable at %s", endpoint))
		d.hint("Start Ollama: ollama serve")
		d.hint("Then rebuild to backfill incomplete embeddings: get-out build")
		return
	}
	d.pass(fmt.Sprintf("Embeddings: Ollama OK (%s)", endpoint))

	available, err := client.ModelAvailable(ctx)
	if err != nil {
		d.fail(fmt.Sprintf("Embeddings model: error checking %q — %s", model, err.Error()))
		return
	}
	if !available {
		d.fail(fmt.Sprintf("Embeddings model: %q not found", model))
		d.hint("Pull the model: ollama pull " + model)
		d.hint("Then rebuild to backfill incomplete embeddings: get-out build")
		return
	}
	d.pass(fmt.Sprintf("Embeddings model: OK (%s)", model))
}

// checkConfigDir checks check 1 — config directory existence, permissions, and secret backend.
func (d *doctor) checkConfigDir(dir string, backend secrets.Backend) {
	info, err := os.Stat(dir)
	if err != nil {
		d.fail(fmt.Sprintf("Config directory not found: %s", dir))
		d.hint("Run: get-out init")
		return
	}
	if !info.IsDir() {
		d.fail(fmt.Sprintf("Config path is not a directory: %s", dir))
		return
	}
	d.pass(fmt.Sprintf("Config directory exists (secret storage: %s)", backend))
	if verbose {
		fmt.Fprintln(d.w, dimStyle.Render("    "+dir))
	}
	if info.Mode().Perm()&0077 != 0 {
		d.warn("Config directory permissions are broader than 0700")
		d.hint(fmt.Sprintf("Run: chmod 700 %s", dir))
	}
}

// checkOrphanedDriveCredentials warns about orphaned v1 Drive credentials:
// credentials.json/token.json files left in the config directory and OAuth
// entries left in the secret store. Orphans are warnings only (DR-FR-004
// permit) — the user SHOULD delete them manually; nothing is auto-deleted.
// Extracted from runDoctor so the P0 orphan-warning contract (warn output and
// warnCount increments) is testable without running the full doctor flow.
//
// The file half of the check applies the same boundary the collector's
// loaders do: a --config value containing ".." traversal segments is warned
// on and skipped rather than stat'd, so doctor never reports on files
// outside the root collect would refuse (SC-004 consistency; the secret
// store is not under the config dir and is checked either way).
func (d *doctor) checkOrphanedDriveCredentials(dir string, store secrets.SecretStore) {
	if hasTraversalSegments(dir) {
		d.warn(fmt.Sprintf("Config directory %q contains \"..\" traversal segments — orphaned Drive file check skipped (collect rejects the same value)", dir))
		d.hint(`Use a --config directory without ".." segments`)
	} else {
		for _, orphan := range []string{"credentials.json", "token.json"} {
			if _, err := os.Stat(filepath.Join(dir, orphan)); err == nil {
				d.warn(fmt.Sprintf("Orphaned Drive file present: %s (SHOULD be deleted manually)", orphan))
				d.hint(fmt.Sprintf("Run: rm %s", filepath.Join(dir, orphan)))
			}
		}
	}
	if _, err := store.Get(secrets.KeyOAuthToken); err == nil {
		d.warn("Orphaned OAuth token in secret store (SHOULD be deleted manually)")
		d.hint(fmt.Sprintf("Delete OS keychain entry: security delete-generic-password -s %s (key %s)",
			secrets.ServiceName, secrets.KeyOAuthToken))
	}
	if _, err := store.Get(secrets.KeyClientCredentials); err == nil {
		d.warn("Orphaned OAuth credentials in secret store (SHOULD be deleted manually)")
		d.hint(fmt.Sprintf("Delete OS keychain entry: security delete-generic-password -s %s (key %s)",
			secrets.ServiceName, secrets.KeyClientCredentials))
	}
}

// slackBotTokenKey names the legacy plaintext Slack bot token key in
// settings.json. No code reads the key since the typed field was removed; the
// loader's unknown-key scan reports it as a stale key and doctor turns that
// warning into the CC-FR-004 hygiene warning.
const slackBotTokenKey = "slackBotToken"

// checkPlaintextSlackToken warns when settings.json still carries a plaintext
// slackBotToken. Detection is owned by the loader: the caller (runDoctor)
// passes the already-loaded *config.LoadResult whose Warnings were produced
// by the CC-FR-003 unknown-key scan, so settings.json is never re-read or
// re-parsed here — the loader's scan is the single detection mechanism and
// there is no second, divergent view of the file's bytes. When a warning
// names the key, the hygiene warning below REPLACES the loader's generic
// stale-key wording for that key (CC-FR-004: the user never sees two
// competing warnings naming the same key). The check is warning-only and the
// token value is never printed — loader warnings carry the key name only.
// A nil result (load failed) stays silent; runDoctor's existing settings
// handling already reported the load failure.
func (d *doctor) checkPlaintextSlackToken(result *config.LoadResult, dir string) {
	if result == nil {
		// runDoctor's settings handling already reported the load failure;
		// per CC-FR-004 no token warning is emitted on top of a failed load.
		return
	}
	settingsPath := filepath.Join(dir, "settings.json")
	// Structured detection via UnknownKeys — the loader's CC-FR-003 scan
	// exposes the raw key names so this check does not depend on the
	// rendered warning phrasing or quoting style.
	found := false
	for _, k := range result.UnknownKeys {
		if k == slackBotTokenKey {
			found = true
			break
		}
	}
	// Fallback to warning-text matching for forward compat if a future
	// loader path populates Warnings without UnknownKeys.
	if !found {
		quotedKey := `"` + slackBotTokenKey + `"`
		for _, w := range result.Warnings {
			if strings.Contains(w, quotedKey) {
				found = true
				break
			}
		}
	}
	if found {
		d.warn(fmt.Sprintf("plaintext %s in settings.json — SHOULD be removed (code never reads it)", slackBotTokenKey))
		d.hint(fmt.Sprintf("Run: jq 'del(.%s)' %s (redirect to a temp file, then replace; or edit manually)",
			slackBotTokenKey, settingsPath))
	}
}

// checkLegacyService warns when the v1 background service is still installed.
// v1's `service install` wrote an hourly scheduler whose wrapper runs
// `get-out export --sync --parallel 5`; #19 removed both `export` and
// `service uninstall`, so the job fails every hour with no supported teardown.
// Detection is read-only (os.Stat) and removal is manual — the hints print the
// v1 uninstall commands (DR-FR-004 permit pattern; DR-FR-008: this binary
// creates no launchd/systemd file).
func (d *doctor) checkLegacyService(home, goos string) {
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.jflowers.get-out.plist")
	wrapperPath := filepath.Join(home, ".local", "bin", "get-out-wrapper.sh")

	var paths []string
	switch goos {
	case "darwin":
		paths = []string{plistPath}
	case "linux":
		paths = []string{
			filepath.Join(home, ".config", "systemd", "user", "get-out.service"),
			filepath.Join(home, ".config", "systemd", "user", "get-out.timer"),
		}
	default:
		return
	}
	paths = append(paths, wrapperPath)

	var present []string
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			present = append(present, p)
		}
	}
	if len(present) == 0 {
		return
	}

	d.warn("Legacy v1 background service still installed (its hourly `get-out export` job fails after #19)")
	if goos == "darwin" {
		d.hint(fmt.Sprintf("Run: launchctl bootout gui/%d %s", os.Getuid(), plistPath))
	} else {
		d.hint("Run: systemctl --user disable --now get-out.timer")
	}
	for _, p := range present {
		d.hint(fmt.Sprintf("Run: rm %s", p))
	}
	if goos == "linux" {
		d.hint("Run: systemctl --user daemon-reload")
	}
}

// checkOrphanedExportIndex warns when the v1 Drive-era checkpoint
// export-index.json is still present in the config directory (T043,
// specs/006-collector-incremental-streaming). collector-state.json replaced
// it outright — the v1 index tracked exported doc IDs, not stream cursors, so
// no migration exists (research.md Decision 1) — which makes a leftover file
// an orphan of the removed Drive export, the same DR-FR-004 permit class as
// the credentials.json/token.json orphans above: warning only, the user
// SHOULD delete it manually, and nothing is auto-deleted. Detection is one
// os.Stat; the file is never opened or modified.
//
// The check applies the same boundary the collector's loaders do
// (checkOrphanedDriveCredentials above): a --config value containing ".."
// traversal segments is warned on and skipped rather than stat'd, so doctor
// never reports on files outside the root collect would refuse (SC-004
// consistency).
//
// Like checkOrphanedDriveCredentials and checkLegacyService, the check only
// warns: it cannot contribute a failure, keeping the health note
// non-blocking per the contracts/collector.md CLI contract.
func (d *doctor) checkOrphanedExportIndex(dir string) {
	if hasTraversalSegments(dir) {
		d.warn(fmt.Sprintf("Config directory %q contains \"..\" traversal segments — export-index.json orphan check skipped (collect rejects the same value)", dir))
		d.hint(`Use a --config directory without ".." segments`)
		return
	}
	path := filepath.Join(dir, "export-index.json")
	if _, err := os.Stat(path); err == nil {
		d.warn("Orphaned v1 export-index.json present (Drive-era checkpoint replaced by collector-state.json)")
		d.hint(fmt.Sprintf("Run: rm %s", path))
	}
}

// checkCollectorState reports the health of the collector checkpoint file
// collector-state.json (T043, specs/006-collector-incremental-streaming): a
// missing file is the healthy first-run state (FileStateStore.Load's
// missing-file case), a loadable file passes with its conversation count,
// and a corrupt or unreadable file is detected through the same
// NewFileStateStore + Load the collect command uses — so doctor's verdict
// can never disagree with what collect will actually do.
//
// The contracts/collector.md CLI contract pins this note as non-blocking: it
// deliberately has no fail path and can never flip doctor's exit code,
// because "get-out doctor && get-out collect" scripting must keep working
// when the checkpoint needs attention. The hard gate lives in collect, which
// exits non-zero on a corrupt state file; doctor only diagnoses. Per the
// StateStore contract the corrupt file is never deleted, overwritten, or
// silently repaired on the way out.
func (d *doctor) checkCollectorState(dir string) {
	store, err := collector.NewFileStateStore(dir)
	if err != nil {
		// A --config value the state-store constructor rejects (for example
		// ".." traversal segments) also makes collect refuse to derive the
		// checkpoint path — surfaced here as a warning, not a failure, per
		// the non-blocking contract.
		d.warn(fmt.Sprintf("collector-state.json: %v", err))
		d.hint(`Use a --config directory without ".." segments`)
		return
	}
	if _, err := os.Stat(store.Path); os.IsNotExist(err) {
		d.pass("collector-state.json: no checkpoint yet (first run)")
		if verbose {
			fmt.Fprintln(d.w, dimStyle.Render("    "+store.Path))
		}
		return
	}
	state, err := store.Load()
	if err != nil {
		d.warn("collector-state.json is corrupt or unreadable — get-out collect will fail fast until it is repaired")
		d.hint(err.Error())
		d.hint("Inspect and fix it manually, or remove it to restart collection from scratch")
		return
	}
	d.pass(fmt.Sprintf("collector-state.json: %d conversation checkpoint(s)", len(state.Conversations)))
	if verbose {
		fmt.Fprintln(d.w, dimStyle.Render("    "+store.Path))
	}
}

// checkConversations checks check 6.
func (d *doctor) checkConversations(dir string) {
	path := filepath.Join(dir, "conversations.json")
	cfg, err := config.LoadConversations(path)
	if err != nil {
		d.fail("conversations.json: " + err.Error())
		d.hint("Fix JSON or run: get-out discover")
		return
	}
	if len(cfg.Conversations) == 0 {
		d.warn("conversations.json has no conversations configured")
		d.hint("Run: get-out discover   (or add conversations manually)")
		return
	}
	d.pass(fmt.Sprintf("conversations.json: %d conversation(s) configured", len(cfg.Conversations)))
	if verbose {
		fmt.Fprintln(d.w, dimStyle.Render("    "+path))
	}
}

// checkPeople checks check 7.
func (d *doctor) checkPeople(dir string) {
	path := filepath.Join(dir, "people.json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		d.warn("people.json not found (user mention linking disabled)")
		d.hint("Run: get-out discover")
		return
	}
	d.pass("people.json exists")
	if verbose {
		fmt.Fprintln(d.w, dimStyle.Render("    "+path))
	}
}

// chromeLaunchCmd returns the OS-appropriate command to launch Chrome with remote debugging.
func chromeLaunchCmd(goos string, port int) string {
	if goos == "darwin" {
		return fmt.Sprintf(`open -a "Google Chrome" --args --remote-debugging-port=%d`, port)
	}
	return fmt.Sprintf("google-chrome --remote-debugging-port=%d", port)
}

// checkChrome checks check 8. Returns true if Chrome is reachable.
func (d *doctor) checkChrome(port int) bool {
	url := fmt.Sprintf("http://127.0.0.1:%d/json/version", port)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		d.fail(fmt.Sprintf("Chrome not reachable on port %d", port))
		d.hint(fmt.Sprintf("Open Chrome with: %s", chromeLaunchCmd(runtime.GOOS, port)))
		return false
	}
	resp.Body.Close()
	d.pass(fmt.Sprintf("Chrome reachable on port %d", port))
	return true
}

// checkSlackTab checks check 9.
func (d *doctor) checkSlackTab(port int, slackURL string) {
	cfg := &chrome.Config{DebugPort: port, Timeout: 5 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// T025: dialed through the chromeConnect seam rather than chrome.Connect
	// directly so the collector suite's browser checks are hermetic under
	// test — production wiring is identical (cdpConnector lifts the package
	// function onto the interface with the same call and signature).
	session, err := chromeConnect.Connect(ctx, cfg)
	if err != nil {
		d.warn("Could not connect to Chrome to list tabs")
		return
	}
	defer session.Close()

	targets, err := session.ListTargets(ctx)
	if err != nil {
		d.warn("Could not list Chrome tabs")
		return
	}

	d.evalSlackTargets(targets, slackURL)
}

// countSlackTargets counts Chrome targets whose URL is a Slack URL — the
// shared C2/C3 definition of "a Slack tab is open" (IsSlackURL parses the
// URL and matches slack.com or *.slack.com hosts, so a URL that merely
// contains "slack.com" as a path segment does not count). Extracted from
// evalSlackTargets when checkTokenValid needed the same count to decide
// skip-versus-probe (spec Edge Case 4: the token check is skipped, not
// failed and not passed, when no Slack tab exists).
func countSlackTargets(targets []chrome.TargetInfo) int {
	var count int
	for _, t := range targets {
		if chrome.IsSlackURL(t.URL) {
			count++
		}
	}
	return count
}

// evalSlackTargets evaluates Chrome targets for Slack tabs.
// The slackURL parameter is used in hint text when no Slack tab is found.
// Extracted from checkSlackTab for testability without a real Chrome connection.
func (d *doctor) evalSlackTargets(targets []chrome.TargetInfo, slackURL string) {
	slackCount := countSlackTargets(targets)

	if slackCount == 0 {
		d.warn("No Slack tab found in Chrome")
		d.hint("Open " + slackURL + " in Chrome and log in")
		return
	}
	d.pass(fmt.Sprintf("Slack tab found (%d tab(s))", slackCount))
}

// checkTokenValid checks C3 — the in-browser Chrome session collect would
// actually use (FR-008): attaches to the signed-in Slack tab via
// session.SlackTransport and runs slackapi's auth.test inside Chrome, without
// extracting cookies or tokens into Go memory.
//
// Outcomes: auth ok → pass naming the team; auth error or unsigned-in tab →
// fail with the setup-browser remediation; no Slack tab → a SKIP reported as
// warn, never a pass and never a fail (spec Edge Case 4). Connection and
// listing failures are skips for the same reason C2 treats them as warns.
func (d *doctor) checkTokenValid(port int) {
	cfg := &chrome.Config{DebugPort: port, Timeout: 5 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	session, err := chromeConnect.Connect(ctx, cfg)
	if err != nil {
		d.warn("Slack token check skipped (could not connect to Chrome)")
		return
	}
	defer session.Close()

	targets, err := session.ListTargets(ctx)
	if err != nil {
		d.warn("Slack token check skipped (could not list Chrome tabs)")
		return
	}
	if countSlackTargets(targets) == 0 {
		d.warn("Slack token check skipped (no Slack tab in Chrome)")
		return
	}

	transport, ws, err := session.SlackTransport(ctx)
	if err != nil {
		d.fail("Slack token: browser session unavailable — " + err.Error())
		d.hint("Run: get-out setup-browser")
		return
	}

	auth, err := slackValidateAuth(ctx, transport, ws)
	if err != nil {
		d.fail("Slack token: not valid — " + err.Error())
		d.hint("Run: get-out setup-browser")
		return
	}
	d.pass(fmt.Sprintf("Slack token: valid (team %s, user %s)", auth.Team, auth.User))
}

// checkExportIndex removed in #19 — Drive checkpoint index deleted (DR-FR-009)

// checkOllama checks Ollama reachability and model availability for the
// sensitivity filter. It creates a short-lived client with a 5-second timeout
// to avoid blocking the doctor command on a slow or unresponsive Ollama.
// T025: the client is built through the newOllamaClient seam so the
// collector suite's Ollama rows are hermetic under test; the production
// factory is ollama.NewClient with an identical call.
func (d *doctor) checkOllama(endpoint, model string) {
	client := newOllamaClient(endpoint, model)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.Ping(ctx); err != nil {
		d.fail(fmt.Sprintf("Ollama: not reachable at %s", endpoint))
		d.hint("Start Ollama: ollama serve")
		return
	}
	d.pass(fmt.Sprintf("Ollama: OK (%s)", endpoint))

	available, err := client.ModelAvailable(ctx)
	if err != nil {
		d.fail(fmt.Sprintf("Sensitivity model: error checking %q — %s", model, err.Error()))
		return
	}
	if !available {
		d.fail(fmt.Sprintf("Sensitivity model: %q not found", model))
		d.hint("Pull the model: ollama pull " + model)
		return
	}
	d.pass(fmt.Sprintf("Sensitivity model: OK (%s)", model))
}

// checkChatClassifier checks the openai classifier backend (#268): the API
// key variable is set, and the endpoint answers and lists the model. It
// sends no Slack text and never prints the key.
func (d *doctor) checkChatClassifier(oc *config.OllamaConfig) {
	endpoint, model := effectiveOllamaConfig(oc)
	key, err := classifierAPIKey(oc)
	if err != nil {
		d.fail("Classifier: " + err.Error())
		d.hint("Add the key to the environment collect runs in (agent-env), then rerun get-out doctor")
		return
	}
	d.pass("Classifier: API key set")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	available, err := newChatClient(endpoint, model, key).ModelAvailable(ctx)
	if err != nil {
		d.fail(fmt.Sprintf("Classifier: %s not usable — %s", endpoint, err.Error()))
		d.hint("Check the network (the endpoint may need the corporate VPN) and the API key")
		return
	}
	d.pass(fmt.Sprintf("Classifier: OK (%s)", endpoint))
	if !available {
		d.fail(fmt.Sprintf("Sensitivity model: %q not served at %s", model, endpoint))
		return
	}
	d.pass(fmt.Sprintf("Sensitivity model: OK (%s)", model))
}

// newChatClient builds the openai backend's client for doctor; a var so
// tests can point it at a fake server.
var newChatClient = func(endpoint, model, key string) *ollama.ChatClient {
	return ollama.NewChatClient(endpoint, model, key)
}

// sshEchoTarget renders an SSH target for doctor's diagnostics per
// contracts/cli.md §2.6: any userinfo segment (user@ or user:pass@ —
// everything up to the last @) and any query or fragment are stripped,
// leaving host[:port]. The diagnostic path never assumes validateSSHTarget
// already ran — a value from a hand-edited settings.json is echoed only
// after this strip — so the strip is defensive even though a loaded
// section passed validation.
func sshEchoTarget(target string) string {
	if i := strings.LastIndex(target, "@"); i >= 0 {
		target = target[i+1:]
	}
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		target = target[:i]
	}
	return target
}

// sshAddr maps a [user@]host[:port] SSH target to the host:port pair the
// reachability check dials: the user segment is stripped (a TCP dial has
// no use for it) and a missing port defaults to 22. A trailing colon with
// an empty port counts as absent — net.SplitHostPort accepts it, but the
// SSHTarget allow-list would not have. The mapping exists because the
// allow-list shape is not necessarily net.SplitHostPort-parseable as-is;
// sshAddr must add the :22 default and handle the user@ strip before any
// dial (research.md Open Risks).
func sshAddr(target string) string {
	host := sshEchoTarget(target)
	if h, p, err := net.SplitHostPort(host); err == nil {
		if p != "" {
			return net.JoinHostPort(h, p)
		}
		// A trailing colon with an empty port counts as absent — re-split
		// so the host is handed to JoinHostPort without its stray colon
		// (which would otherwise be mistaken for an IPv6 literal).
		host = h
	}
	return net.JoinHostPort(host, "22")
}

// checkSSHReach checks C5 — TCP reachability of the collector's SSH tunnel
// target (FR-008): the archive host the ingest posts travel through.
// target is the [user@]host[:port] SSHTarget allow-list value; an empty
// target falls back to the default allow-listed lap1 (spec Edge Case 6 —
// the check runs on the default, it does not skip). The 2s dial goes
// through the dialFunc seam (Decision 4) so tests need no SSH host; only
// a hard dial failure is a fail. Diagnostics echo host[:port] only, via
// sshEchoTarget's §2.6 strip — never a user segment, userinfo, query, or
// fragment.
func (d *doctor) checkSSHReach(target string) {
	if target == "" {
		target = config.DefaultCollectorSSHTarget
	}
	echo := sshEchoTarget(target)
	conn, err := dialFunc("tcp", sshAddr(target), 2*time.Second)
	if err != nil {
		d.fail(fmt.Sprintf("SSH: cannot reach %s — %v", echo, err))
		d.hint(fmt.Sprintf("Check SSH config and keys, then verify manually: ssh -T %s", echo))
		return
	}
	conn.Close()
	d.pass(fmt.Sprintf("SSH: %s reachable", echo))
}

// checkIngestHealth checks C6 — the archive host's ingest receiver health
// (FR-008). The health URL is derived from the configured ingestEndpoint
// by parsing it and rebuilding scheme://host/healthz: the configured path,
// query, and fragment are dropped, any userinfo is stripped (§2.6 — the
// echoed URL never carries credentials), and the scheme is kept exactly as
// configured with no downgrade (an https endpoint is probed over https).
// The probe is a plain GET carrying the 2s budget FR-008 pins, through the
// httpClient seam; the production client does not follow redirects (a 3xx
// counts as non-200 and fails). An empty endpoint is a warn skip — the
// collector stays disabled until configured, a setup state, not a fault.
// doctor never POSTs a batch: the archive is never written from a health
// probe (research.md Decision 4 rejected the POST alternative because a
// health check must not pollute raw/).
func (d *doctor) checkIngestHealth(endpoint string) {
	if endpoint == "" {
		// collect refuses to run without an endpoint
		// (collect-push-required FR-001), so this is a failure, not a
		// warning (FR-010).
		d.fail("Ingest: no ingestEndpoint configured — get-out collect will refuse to run")
		d.hint("Run: get-out init --role collector --ingest-endpoint <url>")
		return
	}

	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		// Unparseable or shapeless endpoint: fail without echoing the raw
		// value — §2.6 forbids assuming a prior validation pass, and an
		// unvalidated string could carry userinfo (FR-011: no leak path).
		d.fail("Ingest: collector.ingestEndpoint is not a usable URL — no health probe performed")
		d.hint("Fix collector.ingestEndpoint (an HTTPS URL, e.g. https://lap1:8765)")
		return
	}

	// Rebuilt from parsed parts: path/query/fragment/userinfo dropped by
	// construction, scheme/host/port kept.
	healthURL := u.Scheme + "://" + u.Host + "/healthz"
	resp, err := httpClient.Get(healthURL)
	if err != nil {
		d.fail(fmt.Sprintf("Ingest: health check failed at %s — %v", healthURL, err))
		d.hint("Start get-out ingest on the archive host and check the SSH tunnel")
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		d.fail(fmt.Sprintf("Ingest: health check failed at %s (HTTP %d)", healthURL, resp.StatusCode))
		d.hint("Start get-out ingest on the archive host and check the SSH tunnel")
		return
	}
	d.pass(fmt.Sprintf("Ingest: healthy at %s", healthURL))
}

// expandServerDataDir resolves a server dataDir to a path the filesystem
// probes can use: the configured default is the literal ~/.get-out/data,
// so a leading tilde — bare or as ~/ — expands against the current
// user's home. Any other value is used as-is; doctor never canonicalizes
// beyond the tilde the default itself carries.
func expandServerDataDir(dir string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return dir
	}
	switch {
	case dir == "~":
		return home
	case strings.HasPrefix(dir, "~/"):
		return filepath.Join(home, dir[2:])
	}
	return dir
}

// validateServerDataDir reuses pkg/config's traversal rule for
// server.dataDir at the point of use — the same defense the collector
// suite's stateDir guard provides: LoadSettings already rejects a
// traversing value (the load failure degrades doctor to defaults), so
// this guard exists for direct suite callers, which must never probe a
// path ingest would refuse. The construction carries a valid default
// bind because ServerConfig.Validate checks IngestBind unconditionally;
// only the dataDir rule is exercised.
func validateServerDataDir(dir string) error {
	return (&config.ServerConfig{DataDir: dir, IngestBind: config.DefaultServerIngestBind}).Validate()
}

// checkDataDirWritable checks S1 — the server's data directory exists and
// is writable (FR-009). The write probe creates and removes a temp file
// inside the dir (os.CreateTemp), which exercises the same create+write
// path the ingest receiver's raw/ appends need. An empty dir falls back
// to the default (~/.get-out/data) with its tilde expanded; a traversing
// dir is a validation-error diagnostic with no probe (spec Edge Case on
// server.dataDir). Missing, not-a-directory, and not-writable all fail,
// each with the path and a remediation hint.
func (d *doctor) checkDataDirWritable(dir string) {
	if err := validateServerDataDir(dir); err != nil {
		d.fail(err.Error())
		d.hint(`Use a server.dataDir without ".." segments`)
		return
	}
	path := expandServerDataDir(dir)
	info, err := os.Stat(path)
	if err != nil {
		d.fail(fmt.Sprintf("Data dir: %s missing — %v", path, err))
		d.hint(fmt.Sprintf("Create it: mkdir -p %s", path))
		return
	}
	if !info.IsDir() {
		d.fail(fmt.Sprintf("Data dir: %s is not a directory", path))
		d.hint(fmt.Sprintf("Point server.dataDir at a directory (currently a %s)", fileTypeLabel(info.Mode())))
		return
	}
	probe, err := os.CreateTemp(path, ".doctor-probe-*")
	if err != nil {
		d.fail(fmt.Sprintf("Data dir: %s not writable — %v", path, err))
		d.hint(fmt.Sprintf("Fix permissions: chmod 700 %s", path))
		return
	}
	probe.Close()
	os.Remove(probe.Name())
	d.pass(fmt.Sprintf("Data dir: %s writable", path))
}

// fileTypeLabel renders a non-directory file mode for the not-a-directory
// diagnostic without leaking more than the mode bits already say.
func fileTypeLabel(m os.FileMode) string {
	switch {
	case m&os.ModeSocket != 0:
		return "socket"
	case m&os.ModeNamedPipe != 0:
		return "named pipe"
	case m&os.ModeSymlink != 0:
		return "symlink"
	default:
		return "regular file"
	}
}

// checkIngestListening checks S2 — the ingest receiver is listening on
// the configured loopback bind (FR-009). A plain TCP dial through the
// dialFunc seam (Decision 5) answers "listening"; the 2s budget FR-009
// pins bounds it. An empty bind falls back to the default
// 127.0.0.1:8765, mirroring the collector suite's unset-value pattern:
// the check runs on the default, it never skips. A refused dial is a
// fail naming the bind — the receiver not running is the server role's
// core fault — with the start hint.
func (d *doctor) checkIngestListening(bind string) {
	if bind == "" {
		bind = config.DefaultServerIngestBind
	}
	conn, err := dialFunc("tcp", bind, 2*time.Second)
	if err != nil {
		d.fail(fmt.Sprintf("Ingest receiver: not listening on %s — %v", bind, err))
		d.hint("Start the receiver: get-out ingest")
		return
	}
	conn.Close()
	d.pass(fmt.Sprintf("Ingest receiver: listening on %s", bind))
}

// checkSlackDB checks S3 — the SQLite database built from the raw/
// archive is present, fresh, and readable (FR-009, data-model.md
// ServerDatabase). The probe is deliberately filesystem-only: os.Stat
// for presence and mtime, os.Open for readability. doctor links no SQL
// driver and runs no query — a corrupt database is the SQLite build's
// own failure to report, and keeping doctor driver-free avoids pulling
// CGO or a driver dependency into a diagnostic command (research.md
// Decision 5). Freshness is the 24h collection cadence the Clarifications
// pin: a database older than 24h is stale, named with its age and the
// window. The dataDir traversal guard runs before any probe, the same
// point-of-use rule S1 applies.
func (d *doctor) checkSlackDB(dataDir string) {
	if err := validateServerDataDir(dataDir); err != nil {
		d.fail(err.Error())
		d.hint(`Use a server.dataDir without ".." segments`)
		return
	}
	path := filepath.Join(expandServerDataDir(dataDir), "slack.db")
	info, err := os.Stat(path)
	if err != nil {
		d.warn(fmt.Sprintf("slack.db: no database yet at %s — run the ingest receiver and the SQLite build", path))
		return
	}
	// Readability probe: Open only, no read — an Open that succeeds means
	// the mode bits and the containing directory permit the SQLite build's
	// own reads.
	f, err := os.Open(path)
	if err != nil {
		d.fail(fmt.Sprintf("slack.db: unreadable at %s — %v", path, err))
		d.hint(fmt.Sprintf("Fix permissions so the build user can read it: chmod 600 %s", path))
		return
	}
	f.Close()
	age := time.Since(info.ModTime())
	if age >= 24*time.Hour {
		d.warn(fmt.Sprintf("slack.db: stale at %s (age %.1fh, freshness window 24h)", path, age.Hours()))
		d.hint("Run the SQLite build to refresh the database from the raw/ archive")
		return
	}
	d.pass(fmt.Sprintf("slack.db: present and fresh (age %.1fh)", age.Hours()))
}

// checkMCPConfig checks S4 — the MCP access config file is present and
// parses (FR-009). An empty path means MCP access is unconfigured and
// emits no row at all (spec Edge Case on MCP empty — the same gating the
// disabled Ollama filter gets), so a server without MCP plans sees no
// warning. The parse is deliberately lenient: an JSON object unmarshals
// into a map and passes; the access config's schema belongs to the MCP
// server that consumes it, not doctor. Missing and invalid are warns —
// the archive itself is healthy without MCP — always naming the path so
// the operator can find the file (contracts/cli.md §2.4 S4). The
// traversal guard runs before any probe, the same point-of-use rule S1
// and S3 apply.
func (d *doctor) checkMCPConfig(path string) {
	if path == "" {
		return
	}
	if err := (&config.ServerConfig{MCPAccessConfig: path, IngestBind: config.DefaultServerIngestBind}).Validate(); err != nil {
		d.fail(err.Error())
		d.hint(`Use a server.mcpAccessConfig without ".." segments`)
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			d.warn(fmt.Sprintf("MCP config: %s missing", path))
			return
		}
		d.warn(fmt.Sprintf("MCP config: %s unreadable — %v", path, err))
		return
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil || parsed == nil {
		if err == nil {
			err = fmt.Errorf("not a config object")
		}
		d.warn(fmt.Sprintf("MCP config: %s invalid — %v", path, err))
		d.hint("Fix or remove server.mcpAccessConfig")
		return
	}
	d.pass(fmt.Sprintf("MCP config: %s valid", path))
}

// ---------------------------------------------------------------------------
// T005: injectable seams for hermetic doctor/status tests
// ---------------------------------------------------------------------------

// The declarations in this section are the injectable seams research.md
// Decisions 4-5 call for: dialFunc, httpClient, the chromeConnector
// family, and the ollamaClient factory. They exist so the doctor/status
// checks added in later tasks run hermetically under test — no live
// Chrome, Slack login, SSH host, ingest receiver, or Ollama server —
// while production keeps the real wiring: stdlib net/http plus pkg/chrome
// and pkg/ollama.
//
// CS-007 discourages mutable package-level state; these vars are the
// deliberate, documented exception the research decisions pin, chosen
// over threading an options struct through every (d *doctor) check
// method. Only tests in this package may reassign them, and every test
// that does MUST restore the production default via defer/t.Cleanup and
// skip t.Parallel() — the same -race -count=1 isolation discipline the
// doctor struct's writer injection follows (TC-005/TC-010; the retired
// captureStdout helper was a cross-test hazard for exactly this reason).

// dialFunc is the TCP dialer doctor's reachability checks dial through:
// Decision 4's checkSSHReach (collector, T027) and Decision 5's
// checkIngestListening (server, T034). It aliases net.DialTimeout, so
// the production default is the stdlib dialer and tests substitute a
// fake that records the dialed address and returns a canned net.Conn or
// error. The bounded-probe budget stays with the caller — checks pass
// their 2s timeout per call (Decision 4: "All bounded; no unbounded
// dial"); nothing is defaulted here.
var dialFunc = net.DialTimeout

// httpGetter is the HTTP surface doctor's health probes use. Kept to the
// single Get method (CS-013 -er convention) because the checks it serves
// (Decision 4's checkIngestHealth, T028) issue plain GETs and judge the
// status code; *http.Client satisfies it as-is.
type httpGetter interface {
	Get(url string) (*http.Response, error)
}

// httpClient is the injectable HTTP client behind doctor's health probes
// (Decision 4's checkIngestHealth). The production default is the stdlib
// client carrying the 2s probe budget Decision 4 pins for ingest health —
// the same client shape checkChrome constructs inline — with redirects
// disabled: contracts/cli.md §2.4 C6 counts a 3xx as non-200 and fails, and
// following a redirect would let a misconfigured endpoint report healthy
// from wherever it bounced the probe to. Tests swap in a fake serving
// canned responses, so no ingest receiver or SSH tunnel is required.
var httpClient httpGetter = &http.Client{
	Timeout: 2 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// chromeSession is the subset of *chrome.Session the doctor checks rely
// on: checkSlackTab (ListTargets) and checkTokenValid (SlackTransport).
// The method signatures mirror pkg/chrome's Session methods exactly, so
// *chrome.Session satisfies the interface with no adapter.
type chromeSession interface {
	ListTargets(ctx context.Context) ([]chrome.TargetInfo, error)
	SlackTransport(ctx context.Context) (*chrome.TabTransport, *chrome.WorkspaceInfo, error)
	Close()
}

// chromeConnector connects to a Chrome debug port and yields a session.
// Connect's parameters match chrome.Connect's exactly; only the return
// type widens *chrome.Session to the chromeSession seam, so tests can
// hand back a fake session and need no live Chrome or signed-in Slack
// tab.
type chromeConnector interface {
	Connect(ctx context.Context, cfg *chrome.Config) (chromeSession, error)
}

// cdpConnector is chromeConnector's production wiring. chrome.Connect is
// a package function, not a method, so it cannot satisfy an interface on
// its own; this stateless adapter lifts it onto the chromeConnector
// contract with the identical call and signature.
type cdpConnector struct{}

// Connect establishes a Chrome DevTools Protocol session via pkg/chrome.
func (cdpConnector) Connect(ctx context.Context, cfg *chrome.Config) (chromeSession, error) {
	return chrome.Connect(ctx, cfg)
}

// chromeConnect is the injectable Chrome connection seam doctor's browser
// checks dial through (Decision 4's checkSlackTab and checkTokenValid).
var chromeConnect chromeConnector = cdpConnector{}

// ollamaClient is the subset of *ollama.Client doctor's sensitivity-filter
// check relies on (Decision 4's checkOllama, existing): reachability and
// model availability. The method signatures mirror pkg/ollama's exactly,
// so *ollama.Client satisfies the interface with no adapter.
type ollamaClient interface {
	Ping(ctx context.Context) error
	ModelAvailable(ctx context.Context) (bool, error)
}

// newOllamaClient builds the client doctor's Ollama probes go through.
// Its signature matches ollama.NewClient's — including the variadic
// options — with only the return type widened to the ollamaClient seam.
// A factory var rather than a client var because checkOllama constructs
// a fresh client per run from the configured endpoint and model; tests
// override the factory to hand back a fake, so no Ollama server is
// required.
var newOllamaClient = func(endpoint, model string, opts ...ollama.Option) ollamaClient {
	return ollama.NewClient(endpoint, model, opts...)
}

// slackValidateAuth validates the signed-in Chrome tab session against Slack's
// auth.test through the same in-browser Chrome client construction collect
// uses: slackapi.NewChromeClient over TabTransport with the workspace API base
// URL. Credentials never leave Chrome.
var slackValidateAuth = func(ctx context.Context, transport http.RoundTripper, ws *chrome.WorkspaceInfo) (*slackapi.AuthTestResponse, error) {
	return slackapi.NewChromeClient(transport, slackapi.WithBaseURL(ws.APIBaseURL())).ValidateAuth(ctx)
}

// ---------------------------------------------------------------------------
// Auto-launch Chrome helpers
// ---------------------------------------------------------------------------

// chromeProfilePath returns the path to get-out's dedicated Chrome profile directory.
func chromeProfilePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, ".get-out", "chrome-data"), nil
}

// findChromeBinary locates the Chrome binary on the host system.
// Returns an empty string if Chrome is not found.
func findChromeBinary() string {
	switch runtime.GOOS {
	case "darwin":
		const macChrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
		if _, err := os.Stat(macChrome); err == nil {
			return macChrome
		}
	case "linux":
		for _, bin := range []string{"google-chrome", "google-chrome-stable", "chromium-browser"} {
			if p, err := exec.LookPath(bin); err == nil {
				return p
			}
		}
	}
	return ""
}

// isPortOpen checks whether a TCP port is listening on localhost.
func isPortOpen(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// launchChrome starts Chrome with remote debugging and a dedicated profile.
// The slackURL parameter specifies which Slack URL to open as the initial page.
// It returns the exec.Cmd (process running in background) or an error.
func launchChrome(profilePath string, port int, slackURL string) (*exec.Cmd, error) {
	chromeBin := findChromeBinary()
	if chromeBin == "" {
		return nil, fmt.Errorf("Chrome not found. Install Google Chrome and try again")
	}

	cmd := exec.Command(chromeBin,
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--user-data-dir="+profilePath,
		slackURL,
	)
	cmd.Stdout = nil
	cmd.Stderr = nil

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to launch Chrome: %w", err)
	}
	return cmd, nil
}

// ---------------------------------------------------------------------------
// T028: setup-browser command
// ---------------------------------------------------------------------------

var setupBrowserCmd = &cobra.Command{
	Use:          "setup-browser",
	Short:        "Launch Chrome with the dedicated ~/.get-out/chrome-data profile and verify Slack setup",
	SilenceUsage: true,
	Long: `Run a 5-step wizard to launch Chrome and verify your Slack session is ready for export.

Steps:
  1. Set up a dedicated Chrome profile for get-out
  2. Launch Chrome with remote debugging (or detect existing instance)
  3. Interactive prompt for Slack authentication
  4. Verify Slack tab & workspace (credentials stay inside Chrome)
  5. Validate session against the Slack API inside Chrome`,
	RunE: runSetupBrowser,
}

func init() {
	rootCmd.AddCommand(setupBrowserCmd)
}

func runSetupBrowser(cmd *cobra.Command, args []string) error {
	fmt.Println("─────────────────────────────────────────")
	fmt.Println("  get-out setup-browser")
	fmt.Println("─────────────────────────────────────────")
	fmt.Println()

	// Load settings to get the configured Slack workspace URL.
	settingsPath := filepath.Join(configDir, "settings.json")
	settings, err := config.LoadSettings(settingsPath)
	if err != nil {
		return fmt.Errorf("failed to load settings: %w", err)
	}
	slackURL := settings.SlackWorkspaceURL

	stepFailed := false

	// Step 1: Chrome profile
	fmt.Print("Step 1  Chrome profile ... ")
	profilePath, err := chromeProfilePath()
	if err != nil {
		fmt.Println(failStyle.Render("FAIL"))
		fmt.Println(dimStyle.Render("  " + err.Error()))
		stepFailed = true
	}

	firstRun := false
	if !stepFailed {
		if _, err := os.Stat(profilePath); os.IsNotExist(err) {
			firstRun = true
			if err := os.MkdirAll(profilePath, 0700); err != nil {
				fmt.Println(failStyle.Render("FAIL"))
				fmt.Println(dimStyle.Render("  " + err.Error()))
				stepFailed = true
			} else {
				fmt.Println(passStyle.Render("OK (created)"))
				fmt.Println(dimStyle.Render("  " + profilePath))
			}
		} else if err != nil {
			fmt.Println(failStyle.Render("FAIL"))
			fmt.Println(dimStyle.Render("  " + err.Error()))
			stepFailed = true
		} else {
			fmt.Println(passStyle.Render("OK"))
			fmt.Println(dimStyle.Render("  " + profilePath))
		}
	}

	// Step 2: Launch Chrome with remote debugging
	fmt.Print("Step 2  Launch Chrome with remote debugging ... ")
	if stepFailed {
		fmt.Println(dimStyle.Render("Skipped"))
	} else if isPortOpen(chromePort) {
		fmt.Println(passStyle.Render(fmt.Sprintf("OK (already running on port %d)", chromePort)))
	} else {
		fmt.Println()
		chromeCmd, err := launchChrome(profilePath, chromePort, slackURL)
		if err != nil {
			fmt.Println(failStyle.Render("  FAIL"))
			fmt.Println(dimStyle.Render("  " + err.Error()))
			stepFailed = true
		} else {
			_ = chromeCmd // Process continues in background

			// Poll for port readiness (20 × 500ms = 10s)
			ready := false
			for i := 0; i < 20; i++ {
				time.Sleep(500 * time.Millisecond)
				if isPortOpen(chromePort) {
					ready = true
					break
				}
			}
			if !ready {
				fmt.Println(warnStyle.Render("  Chrome started but port not yet ready"))
			} else {
				pass(fmt.Sprintf("Chrome is running with remote debugging on port %d", chromePort))
			}
		}
	}

	// Step 3: Interactive Slack authentication prompt
	fmt.Println()
	fmt.Println("Step 3  Slack authentication")
	if stepFailed {
		fmt.Println(dimStyle.Render("  Skipped"))
	} else if !isTerminal() {
		warn("Non-interactive terminal — skipping authentication prompt")
	} else {
		if firstRun {
			fmt.Println(boxStyle.Render(
				"  A new Chrome window opened with a fresh profile.\n" +
					"  This profile is dedicated to get-out.\n\n" +
					"  1. Sign in to your Slack workspace at " + slackURL + "\n" +
					"  2. Verify you can see your messages\n\n" +
					"  Press Enter when done..."))
		} else {
			fmt.Println(boxStyle.Render(
				"  Chrome opened with your get-out profile.\n" +
					"  You should already be signed in.\n\n" +
					"  Press Enter to verify..."))
		}
		fmt.Println()

		reader := bufio.NewReader(os.Stdin)
		if _, err := reader.ReadString('\n'); err != nil {
			warn("stdin not available — skipping interactive pause")
		}
	}

	// Step 4: Verify Slack tab & attach in-browser transport
	fmt.Print("Step 4  Verify Slack tab & workspace ... ")
	slackTabFound := false
	var (
		chromeSess *chrome.Session
		transport  *chrome.TabTransport
		workspace  *chrome.WorkspaceInfo
	)
	if stepFailed {
		fmt.Println(dimStyle.Render("Skipped"))
	} else {
		cfg := &chrome.Config{DebugPort: chromePort, Timeout: 5 * time.Second}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		session, err := chrome.Connect(ctx, cfg)
		if err != nil {
			fmt.Println(failStyle.Render("FAIL"))
			fmt.Println(dimStyle.Render("  Could not connect to Chrome: " + err.Error()))
			stepFailed = true
		} else {
			chromeSess = session
			defer chromeSess.Close()

			ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel2()
			targets, err := session.ListTargets(ctx2)
			if err != nil {
				fmt.Println(failStyle.Render("FAIL"))
				fmt.Println(dimStyle.Render("  Could not list tabs: " + err.Error()))
				stepFailed = true
			} else {
				var found int
				var slackURL string
				for _, t := range targets {
					if chrome.IsSlackURL(t.URL) {
						found++
						slackURL = t.URL
					}
				}
				if found == 0 {
					fmt.Println(warnStyle.Render("WARN (no Slack tab found)"))
					fmt.Println(dimStyle.Render("  Open " + slackURL + " in Chrome and log in"))
				} else {
					slackTabFound = true
					msg := fmt.Sprintf("found %d Slack tab(s)", found)
					if verbose {
						msg += "  " + truncateURL(slackURL)
					}
					fmt.Println()
					pass(msg)

					// Attach in-browser transport and inspect non-secret workspace metadata.
					ctx3, cancel3 := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel3()
					tr, ws, err := session.SlackTransport(ctx3)
					if err != nil {
						fail("Slack tab not signed in: " + err.Error())
						stepFailed = true
					} else {
						transport = tr
						workspace = ws
						pass("Slack workspace verified (credentials stay in Chrome)")
						fmt.Println(dimStyle.Render(fmt.Sprintf("    Workspace: %s (%s)", ws.TeamDomain, ws.TeamID)))
					}
				}
			}
		}
	}

	// Step 5: Validate against Slack API inside Chrome
	fmt.Print("Step 5  Validate against Slack API ... ")
	if stepFailed || transport == nil || workspace == nil {
		fmt.Println(dimStyle.Render("Skipped"))
	} else {
		slackClient := slackapi.NewChromeClient(transport, slackapi.WithBaseURL(workspace.APIBaseURL()))
		ctx5, cancel5 := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel5()
		auth, err := slackClient.ValidateAuth(ctx5)
		if err != nil {
			fmt.Println(failStyle.Render("FAIL"))
			fmt.Println(dimStyle.Render("  " + err.Error()))
			stepFailed = true
		} else {
			fmt.Println(passStyle.Render(fmt.Sprintf("OK (%s / %s)", auth.Team, auth.User)))
		}
	}

	// If no Slack tab was found, steps 5 was skipped —
	// mark as failed so the footer correctly reflects incomplete setup.
	if !slackTabFound {
		stepFailed = true
	}

	fmt.Println()
	fmt.Println("─────────────────────────────────────────")
	if !stepFailed {
		fmt.Println(passStyle.Render("  Setup complete. Next: get-out status"))
	} else {
		fmt.Println(failStyle.Render("  Setup incomplete. Fix the failures above and re-run."))
	}
	fmt.Println("─────────────────────────────────────────")

	if stepFailed {
		os.Exit(1)
	}
	return nil
}
