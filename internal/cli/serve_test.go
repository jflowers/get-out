package cli

import (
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
