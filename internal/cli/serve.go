package cli

import (
	"context"
	"fmt"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/mcpserver"
	"github.com/spf13/cobra"
)

// serveFlags holds `get-out serve`'s flag values (mcp-server FR-001 and
// FR-003, task 5.1; mcp-profiles FR-002 for --profile, task 3.1). The
// zero value is never used: newServeCmd binds every flag default.
type serveFlags struct {
	// db is the --db flag: an explicit archive database path that
	// overrides the derived <server.dataDir>/slack.db path.
	db string

	// allowlist is the --allowlist flag: comma-separated conversation
	// IDs that override the access-config file named by
	// server.mcpAccessConfig.
	allowlist string

	// profile is the --profile flag: the profile name whose
	// conversations array, from the profile map the access-config file
	// named by server.mcpAccessConfig declares, becomes the allowlist.
	// Empty means no selection — the precedence falls through to the
	// legacy flat file or the empty fail-closed allowlist — and a
	// non-empty --allowlist overrides it (mcp-profiles FR-002).
	profile string
}

// newServeCmd builds `get-out serve` (mcp-server FR-001 through FR-005,
// task 5.1; the --profile flag from mcp-profiles FR-002, task 3.1): a
// thin cobra command that collects flags, resolves the server
// role's configuration, and delegates the entire serving lifecycle to
// pkg/mcpserver — the CLI layer owns argument parsing, config resolution,
// and the startup signal window; the package owns validation, the
// read-only open, and the FR-005 drain (design decision 1, the same
// separation newIngestCmd applies to pkg/ingest).
//
// The command writes nothing to stdout: stdout is the MCP wire (JSON-RPC
// over stdio, FR-004), so every diagnostic — cobra's error reporting
// included — goes to stderr, and the AP-003 writer-fields pattern does not
// apply (there is no progress output to inject; the serving surface is
// exercised through pkg/mcpserver's own transport suite).
//
// Signal wiring is two-layered, each layer with one job. This command's
// signal.NotifyContext covers the startup window: New loads settings,
// validates, and opens the database, and a Ctrl-C that arrives during it
// cancels the context before Serve's own relay is registered — without
// the post-New check in runServe the signal would be captured (default
// disposition disabled) and then swallowed, leaving a running server
// nobody asked for. Delegation then goes to Serve, not ServeContext,
// because FR-005's second-signal skip — the drain window's escape hatch —
// is implemented only by Serve's two-stage relay; ServeContext's own
// contract points callers wanting the skip at Serve. Both registrations
// coexist harmlessly: os/signal fans each signal out to every registered
// channel, so the first signal reaches Serve's relay (graceful drain) and
// the second closes its skip channel while the NotifyContext registration
// quietly drops its copy.
func newServeCmd() *cobra.Command {
	flags := &serveFlags{}

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the archived Slack workspace to an MCP client over stdio (read-only)",
		Long: `Serve the archived Slack workspace to an MCP client over stdio,
read-only. The command validates its configuration, opens the archive
database (server.dataDir/slack.db, or --db) through the read-only
discipline, and serves six MCP tools — list_conversations,
search_messages, get_thread, get_context, get_user, and
semantic_search — restricted to the allowlisted conversations. The
allowlist resolves once at startup, in this precedence order
(mcp-profiles FR-002):

  1. --allowlist flag (non-empty) — its comma-separated conversation
     IDs are the allowlist, and the access-config file is not read.
  2. --profile <name> — that profile's conversations array, selected
     from the profile map the server.mcpAccessConfig file declares.
  3. Legacy flat file — the conversations array in the same
     access-config file, for a config that predates profiles.
  4. Neither flag nor file — the empty fail-closed allowlist: every
     content tool returns zero rows.

The selected allowlist is immutable for the process's life — no tool
argument can widen it. Message responses carry permalinks built from
the configured slackWorkspaceUrl.

semantic_search is optional: when the settings.json embeddings
section is absent or disabled, the other five tools serve normally
and semantic_search returns a structured error naming the
condition; when embeddings are enabled, the query is embedded
through the configured Ollama endpoint (embeddings.model,
embeddings.endpoint) and ranked against the stored vectors.

stdout is the MCP wire: the command writes nothing else to it, and all
diagnostics go to stderr.

The command blocks until SIGINT/SIGTERM or the client closes stdin, then
drains in-flight tool calls within a 10-second window — a second signal
skips the window — and exits 0. A startup validation failure (missing
database, malformed allowlist entry, credential-bearing settings key,
malformed workspace URL) exits 1.

Examples:
  # Serve the database derived from server.dataDir (~/.get-out/data)
  get-out serve

  # Explicit database path
  get-out serve --db /data/archive/slack.db

  # Override the conversation allowlist
  get-out serve --allowlist C06SERVA,C06SERVB

  # Select a profile from the access-config profile map
  get-out serve --profile researcher`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// SIGINT/SIGTERM (and Ctrl+C, which the terminal
			// delivers as SIGINT) cancel the context; runServe
			// checks it once after startup so a signal that
			// arrives while New runs still produces the FR-005
			// orderly exit. See the command doc above for why
			// serving itself goes through Serve's relay.
			ctx, stop := signal.NotifyContext(context.Background(),
				syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			return runServe(ctx, serveParams{
				configDir: configDir,
				db:        flags.db,
				allowlist: flags.allowlist,
				profile:   flags.profile,
			})
		},
	}

	cmd.Flags().StringVar(&flags.db, "db", "",
		"Path to the archive database (overrides server.dataDir)")
	cmd.Flags().StringVar(&flags.allowlist, "allowlist", "",
		"Comma-separated conversation IDs to serve (overrides server.mcpAccessConfig)")
	cmd.Flags().StringVar(&flags.profile, "profile", "",
		"Profile name selecting the allowlist from the access-config profile map (overrides the legacy flat allowlist; --allowlist overrides both)")

	return cmd
}

// serveParams is runServe's input: the resolved --config directory plus
// the --db, --allowlist, and --profile flag values. The struct is the
// test seam — tests drive runServe with a pre-cancelled context and a
// fixture database instead of wiring signals — and it keeps runServe
// independent of the package-level flag variables (CS-007).
type serveParams struct {
	configDir string
	db        string
	allowlist string
	profile   string
}

// runServe resolves the server role's configuration and hands it to
// pkg/mcpserver.New, then delegates serving to Server.Serve (mcp-server
// FR-001/FR-003/FR-005, task 5.1). Configuration resolution mirrors
// collect's loadPushConfig: settings.json under the resolved --config
// directory, the optional server section read as a value (an absent
// section is inert — an empty DataDir with no --db flag is New's
// documented configuration error), and the loader's unknown-key scan
// passed through so FR-002's credential-key rejection can fail startup
// naming the key. The workspace URL threads from
// Settings.SlackWorkspaceURL into the server's Presenter, turning on
// response permalinks (mcp-presentation FR-003). The --allowlist and
// --profile flag values thread verbatim into mcpserver.Options — New
// owns the mcp-profiles FR-002 precedence that resolves them (flag
// over profile over legacy flat file over empty fail-closed) and pins
// the result for the process's life — so this layer adds no precedence
// logic of its own (design decision 2).
//
// The error paths: a settings load failure, New's startup validation, and
// (after serving has begun) a database-close failure all return as errors
// — cobra reports them on stderr and main maps them to exit 1. An orderly
// shutdown returns nil: exit 0, FR-005's contract. The post-New ctx check
// is that contract's startup half: a signal that arrived while New ran
// has already cancelled ctx — Serve's relay is not registered yet — and
// returning nil here is the orderly-cancellation exit instead of a
// swallowed Ctrl-C.
func runServe(ctx context.Context, p serveParams) error {
	settingsPath := filepath.Join(resolveConfigDir(p.configDir), "settings.json")
	res, err := config.LoadSettings(settingsPath)
	if err != nil {
		return fmt.Errorf("serve: loading settings: %w", err)
	}

	// An absent server section is inert: the zero ServerConfig leaves
	// DataDir empty, which New refuses with its configure-server.dataDir
	// error unless --db names the database directly. IngestBind belongs
	// to the ingest command that shares this section; New ignores it.
	server := config.ServerConfig{}
	if res.Settings.Server != nil {
		server = *res.Settings.Server
	}

	srv, err := mcpserver.New(mcpserver.Options{
		Config:              server,
		DBPath:              p.db,
		AllowlistFlag:       p.allowlist,
		Profile:             p.profile,
		WorkspaceURL:        res.Settings.SlackWorkspaceURL,
		UnknownSettingsKeys: res.UnknownKeys,
		Embeddings:          res.Settings.Embeddings,
	})
	if err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	// Close is idempotent, so the deferred close also guards the early
	// return below, and a Serve that already closed the handle turns it
	// into a no-op.
	defer srv.Close()

	if ctx.Err() != nil {
		return nil
	}
	return srv.Serve()
}
