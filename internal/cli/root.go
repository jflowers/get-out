// Package cli implements the command-line interface for get-out.
package cli

import (
	"fmt"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/secrets"
	"github.com/spf13/cobra"
)

var (
	// Global flags
	debugMode  bool
	chromePort int
	configDir  string
	verbose    bool
	noKeyring  bool

	// secretStore is the active SecretStore, initialized by PersistentPreRunE.
	secretStore secrets.SecretStore
	// secretBackend is the active backend, set alongside secretStore.
	secretBackend secrets.Backend

	// Build info (set via SetVersion)
	buildVersion = "dev"
	buildCommit  = "none"
	buildDate    = "unknown"
)

// SetVersion sets the build version info from main.go ldflags.
func SetVersion(version, commit, date string) {
	buildVersion = version
	buildCommit = commit
	buildDate = date
	rootCmd.Version = fmt.Sprintf("%s (commit: %s, built: %s)", version, commit, date)
}

// rootCmd is the base command when called without any subcommands.
var rootCmd = &cobra.Command{
	Use:   "get-out",
	Short: "Export Slack messages to local archive (Drive removal Phase 0)",
	Long: `get-out is a tool to export Slack DMs, groups, and channels to a local archive.

It supports browser-based authentication (for DMs and group messages)
and API-based authentication (for channels where a bot is installed).

Prerequisites:
  1. Chrome/Chromium running with remote debugging enabled (for browser mode)
  2. Slack workspace with active browser session

Quick Start:
  # Initialize configuration
  get-out init

  # Verify Chrome + Slack setup
  get-out setup-browser

  # Run one incremental collection pass into the local archive
  get-out collect

  # Show collector checkpoint status (read-only, always exits 0)
  get-out status

Collect:
  get-out collect runs one incremental collection pass over every
  conversation conversations.json marks export enabled. It streams
  message history, thread replies, and user profiles through the
  existing browser session, appends raw records under
  <configDir>/raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl, prints a
  per-conversation summary to stdout (failures to stderr), and advances
  the <configDir>/collector-state.json checkpoint atomically only when
  something was collected — a re-run with no new activity emits nothing
  and leaves the checkpoint byte-equal.

  The global --config <dir> flag overrides the config directory
  (default ~/.get-out/) for every command; collect resolves its scope
  (conversations.json), checkpoint (collector-state.json), and raw/
  archive under that directory.

  Exit codes for collect: 0 on success or partial success (at least one
  conversation succeeded); non-zero when the scope is missing, the state
  file is corrupt, the run aborted on an authentication failure, the
  checkpoint could not be saved, or every conversation failed.`,
	SilenceUsage: true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		secretStore, secretBackend = secrets.NewStore(noKeyring, configDir)
		return nil
	},
}

// Execute runs the root command.
func Execute() error {
	return rootCmd.Execute()
}

func init() {
	// Subcommands
	rootCmd.AddCommand(newIngestCmd())
	// Task 4.3: register the build command (defined in build.go).
	rootCmd.AddCommand(newBuildCmd())

	// Global flags
	rootCmd.PersistentFlags().BoolVar(&debugMode, "debug", false, "Enable debug output")
	rootCmd.PersistentFlags().IntVar(&chromePort, "chrome-port", 9222, "Chrome DevTools Protocol port")
	rootCmd.PersistentFlags().StringVar(&configDir, "config", defaultConfigDir(), "Config directory path")
	rootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "Verbose output")
	rootCmd.PersistentFlags().BoolVar(&noKeyring, "no-keyring", false, "Disable OS keychain; store secrets in plaintext files (0600)")

	// T042 (specs/006-collector-incremental-streaming): register the
	// collect command (defined in collect.go) so `get-out collect` is
	// reachable from the binary; the root help above names it.
	rootCmd.AddCommand(collectCmd)

	// Task 5.2 (openspec/changes/pkg-mcpserver-get-out-serve-read-only-mc):
	// register the serve command (defined in serve.go) so `get-out serve`
	// is reachable from the binary — the read-only MCP server surface
	// agents on the archive host launch over stdio.
	rootCmd.AddCommand(newServeCmd())

	// Flag-parse errors deliver the documented exit 2 (FR-015): without a
	// FlagErrorFunc, cobra returns the raw parse error and main's
	// os.Exit(ExitCode(err)) would map it to the generic 1. The function
	// set on the root is inherited by every subcommand.
	rootCmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return &ExitError{Code: ExitBadArgs, Err: err}
	})
}

func defaultConfigDir() string {
	return config.DefaultConfigDir()
}
