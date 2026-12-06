package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/store"
	"github.com/spf13/cobra"
)

// createServeTestDB creates a valid, closed archive database at path and
// returns the path: store.Open applies the schema and Close checkpoints
// the WAL and persists the empty sidecar pair — the exact state get-out
// build leaves behind — so mcpserver.New's read-only open succeeds.
// pkg/store's write path is exported, so the CLI tests build their
// fixture directly rather than importing pkg/mcpserver's test-internal
// SeedFixtureDB (TC-004: per-test temp storage, no shared rows).
func createServeTestDB(t *testing.T, path string) string {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("create test database %s: %v", path, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close test database %s: %v", path, err)
	}
	return path
}

// TestServeCmd_FlagDefaults pins the flag surface task 5.1 declares
// (mcp-server FR-001 and FR-003): --db and --allowlist, both defaulting to
// empty — derive the database from server.dataDir, fall through to the
// access-config file — and both named in the command's usage.
func TestServeCmd_FlagDefaults(t *testing.T) {
	cmd := newServeCmd()
	flags := cmd.Flags()

	if got, _ := flags.GetString("db"); got != "" {
		t.Errorf("--db default = %q, want empty (derive from server.dataDir)", got)
	}
	if got, _ := flags.GetString("allowlist"); got != "" {
		t.Errorf("--allowlist default = %q, want empty (fall through to server.mcpAccessConfig)", got)
	}
	// The usage line names every flag; a missing flag means a typo in
	// the binding, which the default assertions above would not catch.
	usage := cmd.UsageString()
	for _, name := range []string{"--db", "--allowlist"} {
		if !strings.Contains(usage, name) {
			t.Errorf("usage output is missing %s", name)
		}
	}
}

// TestServeCmd_RegisteredOnRoot pins the task 5.2 wiring: a serve command
// must be registered on rootCmd, or `get-out serve` fails as an unknown
// command. Unlike collectCmd (a package-level variable), serve is
// constructed inside init via newServeCmd, so no test-held reference
// exists; identity is asserted structurally instead — the registered
// command must carry serve's --db and --allowlist flags (mcp-server
// FR-001/FR-003), so a same-named command without them cannot satisfy
// the wiring.
func TestServeCmd_RegisteredOnRoot(t *testing.T) {
	var serve *cobra.Command
	for _, cmd := range rootCmd.Commands() {
		if cmd.Name() == "serve" {
			serve = cmd
			break
		}
	}
	if serve == nil {
		t.Fatal("serve is not registered on rootCmd: `get-out serve` would fail as an unknown command")
	}
	for _, name := range []string{"db", "allowlist"} {
		if serve.Flags().Lookup(name) == nil {
			t.Errorf("the serve command registered on rootCmd has no --%s flag: a same-named command cannot stand in for serve's wiring", name)
		}
	}
}

// TestServeCmd_FlagsReachServerValidation executes the command end to end
// through cobra and asserts the --db flag value reaches
// pkg/mcpserver.New: the named path does not exist, and the startup error
// names exactly that path (FR-001's path-naming discipline) — proving the
// flag plumbing from cobra through serveParams into Options.
func TestServeCmd_FlagsReachServerValidation(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir) // no settings.json: LoadSettings returns defaults

	missing := filepath.Join(dir, "missing.db")
	cmd := newServeCmd()
	cmd.SetArgs([]string{"--db", missing})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	if err := cmd.Execute(); err == nil {
		t.Fatal("serve with a missing --db path succeeded, want the FR-001 startup error")
	} else if !strings.Contains(err.Error(), missing) {
		t.Errorf("error = %v, want it to name the missing database path %s", err, missing)
	}
}

// TestServeCmd_MalformedAllowlistEntryFails pins FR-003's flag validation
// through the command: a --allowlist entry outside the rawrecord-safe
// charset fails startup naming the entry and the flag it came from.
func TestServeCmd_MalformedAllowlistEntryFails(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	db := createServeTestDB(t, filepath.Join(dir, "slack.db"))

	cmd := newServeCmd()
	cmd.SetArgs([]string{"--db", db, "--allowlist", "not-an-id"})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	err := cmd.Execute()
	if err == nil {
		t.Fatal("serve with a malformed --allowlist entry succeeded, want the FR-003 startup error")
	}
	for _, needle := range []string{"allowlist", "not-an-id"} {
		if !strings.Contains(err.Error(), needle) {
			t.Errorf("error = %v, want it to name %q", err, needle)
		}
	}
}

// TestServeCmd_MissingDatabaseConfigurationIsConfigError pins the config
// resolution: with no server section in settings.json and no --db flag,
// startup fails naming server.dataDir, and the error maps to the generic
// non-zero exit (FR-005: non-zero on startup validation failure) rather
// than an ExitError class.
func TestServeCmd_MissingDatabaseConfigurationIsConfigError(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir) // no settings.json → defaults, server section nil

	cmd := newServeCmd()
	cmd.SetArgs([]string{})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	err := cmd.Execute()
	if err == nil {
		t.Fatal("serve with no database configuration succeeded, want the config error")
	}
	if !strings.Contains(err.Error(), "server.dataDir") {
		t.Errorf("error = %v, want it to name server.dataDir", err)
	}
	if code := ExitCode(err); code != ExitUnexpected {
		t.Errorf("ExitCode(err) = %d, want ExitUnexpected (%d): startup validation failures exit non-zero (FR-005)", code, ExitUnexpected)
	}
}

// TestServeCmd_CredentialSettingsKeyRejected pins FR-002's stricter serve
// rule through the command: an unknown settings key naming a credential
// class — the legacy slackBotToken — fails startup naming the key, where
// the loader itself only warns.
func TestServeCmd_CredentialSettingsKeyRejected(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	settings := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settings, []byte(`{"slackBotToken": "xoxc-legacy"}`), 0o600); err != nil {
		t.Fatalf("write settings fixture: %v", err)
	}
	db := createServeTestDB(t, filepath.Join(dir, "slack.db"))

	cmd := newServeCmd()
	cmd.SetArgs([]string{"--db", db})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	err := cmd.Execute()
	if err == nil {
		t.Fatal("serve with a credential-bearing settings key succeeded, want the FR-002 startup error")
	}
	for _, needle := range []string{"slackBotToken", "credential"} {
		if !strings.Contains(err.Error(), needle) {
			t.Errorf("error = %v, want it to name %q", err, needle)
		}
	}
}

// TestServeCmd_InvalidWorkspaceURLFailsTheLoad pins mcp-presentation
// FR-003's startup validation as the command surfaces it: LoadSettings
// rejects a malformed slackWorkspaceUrl — a non-slack.com host — and
// serve wraps the failure naming its own stage.
func TestServeCmd_InvalidWorkspaceURLFailsTheLoad(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	settings := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settings, []byte(`{"slackWorkspaceUrl": "https://example.com"}`), 0o600); err != nil {
		t.Fatalf("write settings fixture: %v", err)
	}
	db := createServeTestDB(t, filepath.Join(dir, "slack.db"))

	cmd := newServeCmd()
	cmd.SetArgs([]string{"--db", db})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	err := cmd.Execute()
	if err == nil {
		t.Fatal("serve with a malformed slackWorkspaceUrl succeeded, want the settings load failure")
	}
	for _, needle := range []string{"serve: loading settings", "slackWorkspaceUrl"} {
		if !strings.Contains(err.Error(), needle) {
			t.Errorf("error = %v, want it to name %q", err, needle)
		}
	}
}

// TestRunServe_ServerDataDirConfiguresTheDerivedPath pins the config
// resolution from the server section and the startup-cancellation seam:
// settings.json's server.dataDir drives the derived <DataDir>/slack.db
// open (no --db flag), and a context cancelled before serving makes
// runServe return nil — the FR-005 orderly exit — so the test exercises
// the whole resolve → validate → open path without wiring signals or
// blocking on stdio.
func TestRunServe_ServerDataDirConfiguresTheDerivedPath(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	createServeTestDB(t, filepath.Join(dataDir, "slack.db"))
	settings := filepath.Join(dir, "settings.json")
	body := fmt.Sprintf(`{"server": {"dataDir": %q}}`, dataDir)
	if err := os.WriteFile(settings, []byte(body), 0o600); err != nil {
		t.Fatalf("write settings fixture: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := runServe(ctx, serveParams{configDir: dir}); err != nil {
		t.Fatalf("runServe with a cancelled context error = %v, want nil (orderly startup cancellation, FR-005 exit-0)", err)
	}
}

// serveProfileMap is the two-profile access-config fixture the --profile
// tests share: herdr authorizes C06ALPHA, researcher authorizes C06BRAVO —
// the same profile names and distribution pkg/mcpserver's server tests use,
// so a CLI-layer failure and its package-level counterpart read as the same
// scenario.
const serveProfileMap = `{"profiles": {"herdr": {"conversations": ["C06ALPHA"]}, "researcher": {"conversations": ["C06BRAVO"]}}}`

// writeServeAccessConfig writes an access-config fixture into dir with
// owner-only permissions and returns its path. The 0o600 mode is required,
// not stylistic: the loader's owner-only gate (mcp-profiles FR-001) rejects
// a fixture carrying group or other permission bits, and umask can only
// clear bits, never set them, so the mode survives file creation under any
// umask — the same discipline pkg/mcpserver's fixture helper applies. The
// CLI tests build their own fixture rather than importing that package's
// test-internal helper (TC-004: per-test storage, no shared state).
func writeServeAccessConfig(t *testing.T, dir string, content []byte) string {
	t.Helper()
	path := filepath.Join(dir, "mcp-access.json")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write access config fixture: %v", err)
	}
	return path
}

// serveProfileFixture builds the profile-selection fixture the --profile
// tests share: a config dir holding settings.json (server.mcpAccessConfig
// naming the two-profile map) and a valid archive database, returned as the
// serveParams pair runServe and the command both consume.
func serveProfileFixture(t *testing.T) (configDir, db string) {
	t.Helper()
	dir := t.TempDir()
	access := writeServeAccessConfig(t, dir, []byte(serveProfileMap))
	settings := filepath.Join(dir, "settings.json")
	body := fmt.Sprintf(`{"server": {"mcpAccessConfig": %q}}`, access)
	if err := os.WriteFile(settings, []byte(body), 0o600); err != nil {
		t.Fatalf("write settings fixture: %v", err)
	}
	return dir, createServeTestDB(t, filepath.Join(dir, "slack.db"))
}

// TestServeCmd_ProfileFlagDefaults pins the --profile flag surface task 3.1
// declares (mcp-profiles FR-002): default empty — no selection, the
// precedence falls through to the access-config file or the empty
// fail-closed allowlist — and named in the command's usage alongside --db
// and --allowlist.
func TestServeCmd_ProfileFlagDefaults(t *testing.T) {
	cmd := newServeCmd()
	flags := cmd.Flags()

	if got, _ := flags.GetString("profile"); got != "" {
		t.Errorf("--profile default = %q, want empty (no selection: fall through to the access-config file)", got)
	}
	// The usage line names every flag; a missing flag means a typo in the
	// binding, which the default assertion above would not catch.
	if usage := cmd.UsageString(); !strings.Contains(usage, "--profile") {
		t.Errorf("usage output is missing --profile")
	}
}

// TestServeCmd_ProfileFlagReachesResolution executes the command end to end
// through cobra and asserts the parsed --profile value reaches
// mcpserver.New's profile branch (task 3.2): with no server.mcpAccessConfig
// configured, a --profile selection fails startup naming the selected name
// and the missing setting — proving the plumbing from cobra through
// serveParams into Options.Profile, the --profile counterpart of
// TestServeCmd_FlagsReachServerValidation's --db proof.
func TestServeCmd_ProfileFlagReachesResolution(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir) // no settings.json: no server.mcpAccessConfig
	db := createServeTestDB(t, filepath.Join(dir, "slack.db"))

	cmd := newServeCmd()
	cmd.SetArgs([]string{"--db", db, "--profile", "herdr"})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	err := cmd.Execute()
	if err == nil {
		t.Fatal("serve with --profile and no access config succeeded, want the profile-selection error")
	}
	for _, needle := range []string{"herdr", "server.mcpAccessConfig"} {
		if !strings.Contains(err.Error(), needle) {
			t.Errorf("error = %v, want it to name %q", err, needle)
		}
	}
}

// TestServeCmd_UnknownProfileExitsOneNamingAvailable pins mcp-server
// FR-008's unknown-profile scenario through the command: a --profile name
// the access-config map does not declare fails startup naming the name and
// the available profile names, and the failure maps to exit 1 (the generic
// non-zero exit every startup validation failure takes) — never a silent
// fallback to a different profile or an empty allowlist.
func TestServeCmd_UnknownProfileExitsOneNamingAvailable(t *testing.T) {
	dir, db := serveProfileFixture(t)
	withConfigDir(t, dir)

	cmd := newServeCmd()
	cmd.SetArgs([]string{"--db", db, "--profile", "missing"})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	err := cmd.Execute()
	if err == nil {
		t.Fatal("serve with an unknown --profile succeeded, want the selection refused (no fallback)")
	}
	for _, needle := range []string{"missing", "herdr", "researcher", "available profiles"} {
		if !strings.Contains(err.Error(), needle) {
			t.Errorf("error = %v, want it to name %q", err, needle)
		}
	}
	if code := ExitCode(err); code != ExitUnexpected {
		t.Errorf("ExitCode(err) = %d, want ExitUnexpected (%d): the unknown-profile startup failure exits 1 (FR-005 non-zero on startup validation failure)", code, ExitUnexpected)
	}
}

// TestRunServe_PrecedenceComposedAtCommandLayer pins mcp-profiles FR-002's
// precedence as the command layer composes it (task 3.2): runServe threads
// both flag values verbatim into mcpserver.Options and New owns the
// resolution (design decision 2), so these tests drive the same serveParams
// the RunE builds through the pre-cancelled-context seam
// TestRunServe_ServerDataDirConfiguresTheDerivedPath established — resolve →
// validate → open runs to completion without wiring signals or blocking on
// stdio. The subtests pin the two composition facts this layer owns: a
// non-empty --allowlist overrides even an unresolvable --profile (startup
// succeeds where inverted precedence would surface the selection error),
// and a --profile alone resolves its allowlist from the configured map.
func TestRunServe_PrecedenceComposedAtCommandLayer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("allowlist flag overrides an unknown profile", func(t *testing.T) {
		dir, db := serveProfileFixture(t)

		// "missing" is not in the map: if this layer's composition let the
		// profile resolve first, New would refuse the selection and runServe
		// would return that error. The flag winning means New succeeds and
		// the cancelled context returns the FR-005 orderly nil.
		err := runServe(ctx, serveParams{configDir: dir, db: db, allowlist: "C06ALPHA", profile: "missing"})
		if err != nil {
			t.Fatalf("runServe with --allowlist over an unknown --profile error = %v, want nil (the flag wins the FR-002 precedence)", err)
		}
	})

	t.Run("profile alone resolves its allowlist", func(t *testing.T) {
		dir, db := serveProfileFixture(t)

		if err := runServe(ctx, serveParams{configDir: dir, db: db, profile: "herdr"}); err != nil {
			t.Fatalf("runServe with --profile herdr error = %v, want nil (the selection resolves; the cancelled context exits orderly)", err)
		}
	})
}

// TestServeCmd_HelpDocumentsPrecedenceChain pins task 3.1's documentation
// contract: --help renders the Long text, and that text carries the
// mcp-profiles FR-002 precedence chain — --allowlist flag over --profile
// over the legacy flat file over the empty fail-closed allowlist — so an
// operator choosing between the flags reads the resolution order before
// running the command. The chain is asserted positionally, not just by
// presence: reordering the steps fails the test. Help renders into the
// injected writer, so nothing touches stdout — the MCP wire — and the
// server never starts.
func TestServeCmd_HelpDocumentsPrecedenceChain(t *testing.T) {
	cmd := newServeCmd()
	var help bytes.Buffer
	cmd.SetOut(&help)
	cmd.SetArgs([]string{"--help"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("serve --help error = %v, want nil (help never starts the server)", err)
	}
	text := help.String()
	if !strings.Contains(text, "precedence order") {
		t.Errorf("--help output does not introduce the precedence order:\n%s", text)
	}
	chain := []string{
		"--allowlist flag (non-empty)",
		"--profile <name>",
		"Legacy flat file",
		"empty fail-closed allowlist",
	}
	last := 0
	for _, step := range chain {
		idx := strings.Index(text, step)
		if idx < 0 {
			t.Errorf("--help output is missing precedence step %q", step)
			continue
		}
		if idx < last {
			t.Errorf("--help output has %q before the preceding precedence step (the chain order drifted)", step)
		}
		last = idx
	}
}
