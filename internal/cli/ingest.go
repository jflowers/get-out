package cli

import (
	"context"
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
// thin cobra command that collects flags and delegates the entire serve
// lifecycle to pkg/ingest.Run — the CLI layer owns argument parsing and
// signal wiring, the package owns validation, serving, and drain
// (separation of concerns). With --build it additionally wires the
// debounced slack.db trigger (build-trigger FR-002) before serving;
// see wireIngestBuildTrigger.
//
// The command blocks until SIGINT/SIGTERM. signal.NotifyContext maps
// both — and the terminal's Ctrl+C — onto context cancellation, which
// ingest.Run turns into http.Server.Shutdown with a bounded grace
// period (FR-016): in-flight POST /ingest handlers finish their
// lock→append→fsync→unlock sequence, new connections are refused, and
// the process exits 0. A startup validation failure returns an error,
// which cobra reports and main turns into exit 1.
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

			opts := ingest.Options{
				Addr:            flags.addr,
				ArchiveRoot:     flags.archiveRoot,
				MaxRequestBytes: flags.maxRequestBytes,
				EnableMetrics:   flags.metrics,
				Stdout:          os.Stdout,
				Stderr:          os.Stderr,
			}
			if flags.build {
				debouncer, err := wireIngestBuildTrigger(flags, &opts)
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
		"Listen address (host MUST be 127.0.0.1)")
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

// wireIngestBuildTrigger constructs the debounced incremental slack.db
// build trigger for `get-out ingest --build` (build-trigger FR-002):
// settings, paths, and archive metadata resolve here; the trigger
// itself lives in pkg/build. On success opts.OnBatch is set to the
// debouncer's Notify — every successfully ingested batch re-arms the
// debounced build — so the wiring is assertable at this seam without a
// server. The caller owns the debouncer's lifetime and must defer Close
// so the final in-flight build drains after the server stops.
func wireIngestBuildTrigger(flags *ingestFlags, opts *ingest.Options) (*build.Debouncer, error) {
	settingsPath := filepath.Join(resolveConfigDir(configDir), "settings.json")
	res, err := config.LoadSettings(settingsPath)
	if err != nil {
		return nil, fmt.Errorf("ingest: loading settings: %w", err)
	}

	debounce, err := resolveBuildDebounce(flags.buildDebounce, res.Settings)
	if err != nil {
		return nil, err
	}
	lockTimeout, err := resolveBuildLockTimeout(res.Settings)
	if err != nil {
		return nil, err
	}

	// The explicit ArchiveRoot wins over the settings chain so the
	// trigger builds EXACTLY the root ingest writes to (build-trigger
	// FR-002; ingest's --archive-root defaults to ~/.get-out,
	// independently of build's config chain).
	paths, err := build.ResolvePaths(build.PathOptions{
		ArchiveRoot: flags.archiveRoot,
		Settings:    res.Settings,
	})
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

	// NewDebouncer enforces the 1s debounce floor.
	debouncer, err := build.NewDebouncer(build.DebouncerOptions{
		Window:   debounce,
		RawRoot:  paths.RawRoot,
		DB:       paths.DB,
		LockWait: lockTimeout,
		Warn:     opts.Stderr,
		Metadata: metadata,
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
