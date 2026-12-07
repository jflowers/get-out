package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/jflowers/get-out/pkg/build"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ingest"
)

// ingestFlags holds `get-out ingest`'s flag values (contracts/cli.md).
// The zero value is never used: newIngestCmd binds every flag default.
type ingestFlags struct {
	addr            string
	archiveRoot     string
	build           bool
	buildDebounce   string
	maxRequestBytes int64
	metrics         bool
}

// newIngestCmd builds `get-out ingest` (FR-019, contracts/cli.md): a
// thin cobra command that collects flags, loads settings.json at startup
// (ingest-server-paths FR-002, see loadIngestSettings), and delegates the
// entire serve lifecycle to pkg/ingest.Run — the CLI layer owns argument
// parsing, the settings load, the unified archive-root resolution (see
// resolveIngestPaths), the unified bind resolution (see resolveIngestAddr),
// and signal wiring, the package owns validation, serving, and drain
// (separation of concerns). With --build it
// additionally wires the debounced slack.db trigger (build-trigger FR-002)
// before serving; see wireIngestBuildTrigger.
//
// The command blocks until SIGINT/SIGTERM. signal.NotifyContext maps
// both — and the terminal's Ctrl+C — onto context cancellation, which
// ingest.Run turns into http.Server.Shutdown with a bounded grace
// period (FR-016): in-flight POST /ingest handlers finish their
// lock→append→fsync→unlock sequence, new connections are refused, and
// the process exits 0. A startup settings-load failure — unreadable file,
// invalid JSON, or failed validation (ingest-server-paths FR-002) —
// returns a config/scope ExitError, exit 3; any other startup validation
// failure returns an error, which cobra reports and main turns into
// exit 1.
func newIngestCmd() *cobra.Command {
	flags := &ingestFlags{}

	cmd := &cobra.Command{
		Use:   "ingest",
		Short: "Run the append-only ingest receiver (issue #24)",
		Long: `Run the append-only ingest receiver: an HTTP server, bound to
127.0.0.1 only, that accepts batches of raw records on POST /ingest and
appends them durably to the local archive's raw/ tree (one JSONL line per
record, fsync'd, under a per-day-file lock). The collector reaches the
receiver through an SSH tunnel; no port is exposed on the LAN.

The command blocks until SIGINT/SIGTERM, then drains in-flight requests
before exiting 0.

With --build, every successfully ingested batch notifies a debounced
incremental slack.db build (see --build-debounce; default 30s, minimum
1s) targeting the same archive root ingest writes to.

Examples:
  # Start with defaults (listens 127.0.0.1:8765, archive at ~/.get-out)
  get-out ingest

  # Custom archive root and address
  get-out ingest --archive-root /data/archive --addr 127.0.0.1:9090

  # Larger batches, with metrics
  get-out ingest --max-request-bytes 20971520 --metrics

  # Ingest and rebuild slack.db (debounced) after each batch
  get-out ingest --build --build-debounce 45s`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Fail fast beats a silently ignored misconfiguration:
			// --build-debounce without --build would otherwise be
			// dropped on the floor.
			if flags.buildDebounce != "" && !flags.build {
				return fmt.Errorf("ingest: --build-debounce requires --build")
			}

			// Startup settings load (ingest-server-paths FR-002, task 2.1):
			// one read through the same --config / resolveConfigDir
			// resolution build and serve use, before any trigger wiring or
			// serving. Changed("archive-root") — not the flag's value — is
			// the explicit-pass oracle, so `--archive-root ""` counts as
			// explicit and closes the consultArchiveRoot gate (design
			// Risk 3); the load itself is unconditional, matching build
			// and serve.
			startup, err := loadIngestSettings(cmd.Flags().Changed("archive-root"), configDir)
			if err != nil {
				return err
			}

			// The receiver's own startup resolves through the unified
			// archive-root chain (ingest-server-paths FR-001, design
			// Decision 1) — the same ResolvePaths derivation a standalone
			// `get-out build` performs from the same settings bytes — so
			// the receiver's raw/ writes and the --build trigger's targets
			// cannot diverge. pkg/ingest still enforces its
			// create/symlink-resolve/writability probe on this value in
			// NewServer, before any socket opens (FR-002's
			// non-writable-root clause).
			paths, err := resolveIngestPaths(flags, startup)
			if err != nil {
				return err
			}

			// The listen address resolves through its own unified chain
			// (ingest-server-paths FR-003): explicit --addr flag >
			// settings server.ingestBind > ingest.DefaultAddr. The gate
			// is Changed("addr") — each flag gates its own setting, so
			// an explicit --archive-root does not close the addr
			// consultation and an explicit --addr does not close the
			// archive-root one — and the receiver's existing
			// construction-time loopback validation still applies to
			// whatever the chain resolves (see resolveIngestAddr).
			addr, err := resolveIngestAddr(flags, startup, cmd.Flags().Changed("addr"))
			if err != nil {
				return err
			}

			opts := ingest.Options{
				Addr:            addr,
				ArchiveRoot:     paths.ArchiveRoot,
				MaxRequestBytes: flags.maxRequestBytes,
				EnableMetrics:   flags.metrics,
				Stdout:          os.Stdout,
				Stderr:          os.Stderr,
			}
			if flags.build {
				debouncer, err := wireIngestBuildTrigger(flags, &opts, startup)
				if err != nil {
					return err
				}
				// Deferred so Close drains the queued/in-flight build
				// AFTER server.Run returns (the server no longer
				// accepting), letting the final batch's build complete
				// with no new-batch race.
				defer debouncer.Close()
			}

			// SIGINT/SIGTERM (and Ctrl+C, which the terminal delivers
			// as SIGINT) cancel the context; ingest.Run drains from
			// there (FR-016, research.md §13).
			ctx, stop := signal.NotifyContext(context.Background(),
				syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			// Delegation is the whole command: startup validation
			// (loopback address, archive root resolution), serving,
			// and graceful drain all live in pkg/ingest. An error
			// return means startup validation failed (exit 1); a
			// signal-driven exit returns nil (exit 0).
			return ingest.Run(ctx, opts)
		},
	}

	cmd.Flags().StringVar(&flags.addr, "addr", ingest.DefaultAddr,
		"Listen address (host MUST be 127.0.0.1); overrides settings server.ingestBind, which overrides the built-in default")
	cmd.Flags().StringVar(&flags.archiveRoot, "archive-root", config.DefaultConfigDir(),
		"Archive root directory; the raw/ tree lives beneath it")
	cmd.Flags().Int64Var(&flags.maxRequestBytes, "max-request-bytes", ingest.DefaultMaxRequestBytes,
		"Maximum POST /ingest request body size in bytes")
	cmd.Flags().BoolVar(&flags.metrics, "metrics", false,
		"Expose GET /metrics in Prometheus text format")
	cmd.Flags().BoolVar(&flags.build, "build", false,
		"Run debounced incremental slack.db builds after ingested batches (default debounce 30s, minimum 1s)")
	cmd.Flags().StringVar(&flags.buildDebounce, "build-debounce", "",
		"Post-ingest debounce window as a Go duration string; overrides settings build.debounceInterval (default 30s, minimum 1s)")

	return cmd
}

// ingestStartupSettings carries `get-out ingest`'s startup settings-load
// result (ingest-server-paths FR-002, task 2.1): the one settings.json
// read every consumer in the run shares, plus the archive-root
// consultation gate the unified path chain (task 2.2's
// build.ResolvePaths wiring) reads.
type ingestStartupSettings struct {
	// settings is the loaded settings.json — non-nil on success. A missing
	// file falls through to LoadSettings' defaults (no error). Held here so
	// the run function, the --build trigger, the archive-root chain
	// (resolveIngestPaths), and the --addr chain (resolveIngestAddr) all
	// consume one read of the same bytes.
	settings *config.Settings

	// consultArchiveRoot reports whether the settings layer participates
	// in the archive-root resolution chain: false when --archive-root was
	// explicitly passed, true otherwise. Cobra's Changed — not the flag's
	// value — defines "explicitly passed", so an explicit
	// `--archive-root ""` closes the gate rather than falling through to
	// server.dataDir. The gate is consultative, not a file skip: settings
	// are still loaded (the --build trigger's build section and the --addr
	// chain read them); only the root consultation closes.
	consultArchiveRoot bool
}

// loadIngestSettings loads settings.json at ingest startup through the
// same config-directory resolution build and serve use (design Decision 2,
// ingest-server-paths FR-002): resolveConfigDir(cfgDir) — honoring the
// global --config flag — joined with settings.json, then
// config.LoadSettings. Like those commands the load is unconditional: a
// missing file falls through to defaults, while a file that exists but
// cannot be read, contains invalid JSON, or fails Validate fails startup
// non-zero as a config/scope error (ExitConfigScope, collect's
// classification for untrustworthy config) naming the settings path and
// the underlying OS/parse error. Errors never echo file content —
// settings.json on dual-role hosts can carry collector credentials.
// archiveRootExplicit is the RunE-computed
// cmd.Flags().Changed("archive-root"): an explicit --archive-root —
// including an explicit empty value — closes the consultArchiveRoot gate
// so the settings layer is not consulted for the archive root.
func loadIngestSettings(archiveRootExplicit bool, cfgDir string) (*ingestStartupSettings, error) {
	settingsPath := filepath.Join(resolveConfigDir(cfgDir), "settings.json")
	res, err := config.LoadSettings(settingsPath)
	if err != nil {
		// The wrapper names the path — LoadSettings' parse and validate
		// errors do not — while %w passes the OS/parse cause through.
		return nil, &ExitError{Code: ExitConfigScope,
			Err: fmt.Errorf("ingest: loading settings %s: %w", settingsPath, err)}
	}
	return &ingestStartupSettings{
		settings:           res.Settings,
		consultArchiveRoot: !archiveRootExplicit,
	}, nil
}

// resolveIngestPaths resolves `get-out ingest`'s archive root and its
// derived raw/ and slack.db paths through the unified server-role chain
// (ingest-server-paths FR-001, design Decision 1): explicit
// --archive-root flag > settings server.dataDir > GET_OUT_ARCHIVE_ROOT >
// the ~/.get-out default. build.ResolvePaths stays the single owner of
// the chain and its guards — canonicalization, ".."-traversal rejection,
// symlink resolution, and containment — so a root value one server-role
// command rejects, ingest rejects with the same error. This seam only
// decides which layers participate: an explicitly passed flag (Cobra
// Changed semantics, FR-002, so `--archive-root ""` counts as explicit)
// supplies the root verbatim and closes the settings consultation, while
// an absent flag leaves the root unset so ResolvePaths consults
// settings, environment, and default in order — the same inputs a
// standalone `get-out build` resolves from the same settings bytes. Both
// the receiver's startup and wireIngestBuildTrigger resolve through this
// one function, so the receiver's raw/ writes and the trigger's targets
// cannot diverge.
func resolveIngestPaths(flags *ingestFlags, startup *ingestStartupSettings) (*build.PathResult, error) {
	opts := build.PathOptions{Settings: startup.settings}
	if !startup.consultArchiveRoot {
		// The explicit flag value runs through the same absolute-path
		// guard the chain applies to every layer before ResolvePaths
		// sees it: an explicitly empty --archive-root (FR-002) is a
		// rejected path, not an unset flag — ResolvePaths would treat
		// "" as absent and consult the settings/env layers the explicit
		// pass closed. Settings are withheld so the closed gate is
		// structural, not an accident of the flag layer's precedence.
		if _, err := build.CanonicalPath(flags.archiveRoot); err != nil {
			return nil, fmt.Errorf("resolve archive root: %w", err)
		}
		opts = build.PathOptions{ArchiveRoot: flags.archiveRoot}
	}
	return build.ResolvePaths(opts)
}

// resolveIngestAddr resolves `get-out ingest`'s listen address through the
// unified bind chain (ingest-server-paths FR-003): explicit --addr flag >
// settings server.ingestBind > ingest.DefaultAddr. The chain lives in this
// CLI seam — not in pkg/ingest, whose Options deliberately carries a plain
// addr string so the receiver never imports pkg/config — so the command
// layer owns which settings layer, if any, supplies the value. addrExplicit
// is the RunE-computed cmd.Flags().Changed("addr"): Cobra's Changed — not
// the flag's value — defines "explicitly passed" (FR-002), so an explicitly
// empty --addr is an explicit pass, rejected here rather than allowed to
// fall through — pkg/ingest's normalize would silently substitute
// DefaultAddr for an empty Options.Addr, and no layer may rescue an
// explicitly passed empty value. Each flag gates its own setting: the addr
// consultation is closed only by --addr, never by --archive-root. The
// settings layer participates only when the flag was not passed and the
// loaded settings carry a server section with a non-empty ingestBind —
// LoadSettings already validated such a value (ServerConfig.Validate), and
// a section without ingestBind falls through to ingest.DefaultAddr, the
// same 127.0.0.1:8765 the loader's DefaultServerIngestBind fills (FR-004).
// Whatever resolves keeps flowing through the receiver's existing
// construction-time loopback validation (ingest.NewServer); this seam adds
// no rule and weakens none.
func resolveIngestAddr(flags *ingestFlags, startup *ingestStartupSettings, addrExplicit bool) (string, error) {
	if addrExplicit {
		// FR-002 Changed semantics: an explicitly empty value is an
		// explicit pass — no layer may rescue it, and handing "" to
		// Options would let normalize silently swap in DefaultAddr.
		if flags.addr == "" {
			return "", errors.New("ingest: --addr must not be empty when explicitly passed (want host:port with host 127.0.0.1)")
		}
		return flags.addr, nil
	}
	// Settings layer: a server section straight from LoadSettings always
	// carries an ingestBind (applyDefaults), so the empty check guards
	// directly constructed Settings — whose empty bind must fall through
	// here rather than rely on normalize's downstream substitution.
	if s := startup.settings; s != nil && s.Server != nil && s.Server.IngestBind != "" {
		return s.Server.IngestBind, nil
	}
	return ingest.DefaultAddr, nil
}

// wireIngestBuildTrigger constructs the debounced incremental slack.db
// build trigger for `get-out ingest --build` (build-trigger FR-002):
// paths and archive metadata resolve here; the trigger itself lives in
// pkg/build. startup is the startup load's result (see
// loadIngestSettings) and MUST be non-nil — the trigger shares the run's
// single read, so build.debounceInterval and build.lockTimeout resolve
// from the same bytes the startup path already validated, and its path
// resolution goes through the same resolveIngestPaths call the
// receiver's startup made, so the trigger builds exactly the root the
// receiver writes to (ingest-server-paths FR-001; the two cannot
// diverge). On success opts.OnBatch is set to the debouncer's Notify —
// every successfully ingested batch re-arms the debounced build — so the
// wiring is assertable at this seam without a server. The caller owns
// the debouncer's lifetime and must defer Close so the final in-flight
// build drains after the server stops.
func wireIngestBuildTrigger(flags *ingestFlags, opts *ingest.Options, startup *ingestStartupSettings) (*build.Debouncer, error) {
	debounce, err := resolveBuildDebounce(flags.buildDebounce, startup.settings)
	if err != nil {
		return nil, err
	}
	lockTimeout, err := resolveBuildLockTimeout(startup.settings)
	if err != nil {
		return nil, err
	}

	paths, err := resolveIngestPaths(flags, startup)
	if err != nil {
		return nil, err
	}

	metadata, err := build.NewArchiveMetadata(paths.ArchiveRoot)
	if err != nil {
		return nil, fmt.Errorf("ingest: %w", err)
	}

	// Route the trigger's output through the ingest Options writer seams
	// (AP-003) so in-process tests can capture the startup line and the
	// debouncer's runtime warnings; normalize substitutes the real
	// streams, but direct construction (tests) may leave them nil.
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}

	// NewDebouncer enforces the 1s debounce floor. The embedding options
	// ride along so a trigger-built database matches a manually built one
	// vector for vector (009 FR-014, T013).
	debouncer, err := build.NewDebouncer(build.DebouncerOptions{
		Window:     debounce,
		RawRoot:    paths.RawRoot,
		DB:         paths.DB,
		LockWait:   lockTimeout,
		Warn:       opts.Stderr,
		Metadata:   metadata,
		Embeddings: resolveEmbeddingsOptions(startup.settings),
	})
	if err != nil {
		return nil, fmt.Errorf("ingest: %w", err)
	}

	// One startup line so the operator sees what the trigger will build.
	fmt.Fprintf(opts.Stdout, "ingest: build trigger enabled: debounce %s, db %s, raw root %s\n",
		debounce, paths.DB, paths.RawRoot)

	// Wire the batch hook here rather than in the command's RunE closure
	// so the OnBatch connection is assertable at this seam (FR-002).
	opts.OnBatch = debouncer.Notify

	return debouncer, nil
}
