package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ingest"
	"github.com/spf13/cobra"
)

// ingestFlags holds `get-out ingest`'s flag values (contracts/cli.md).
// The zero value is never used: newIngestCmd binds every flag default.
type ingestFlags struct {
	addr            string
	archiveRoot     string
	maxRequestBytes int64
	metrics         bool
}

// newIngestCmd builds `get-out ingest` (FR-019, contracts/cli.md): a
// thin cobra command that collects flags and delegates the entire serve
// lifecycle to pkg/ingest.Run — the CLI layer owns argument parsing and
// signal wiring, the package owns validation, serving, and drain
// (separation of concerns; the command adds no behavior of its own).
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

Examples:
  # Start with defaults (listens 127.0.0.1:8765, archive at ~/.get-out)
  get-out ingest

  # Custom archive root and address
  get-out ingest --archive-root /data/archive --addr 127.0.0.1:9090

  # Larger batches, with metrics
  get-out ingest --max-request-bytes 20971520 --metrics`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// SIGINT/SIGTERM (and Ctrl+C, which the terminal delivers
			// as SIGINT) cancel the context; ingest.Run drains from
			// there (FR-016, research.md §13).
			ctx, stop := signal.NotifyContext(context.Background(),
				syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			opts := ingest.Options{
				Addr:            flags.addr,
				ArchiveRoot:     flags.archiveRoot,
				MaxRequestBytes: flags.maxRequestBytes,
				EnableMetrics:   flags.metrics,
				Stdout:          os.Stdout,
				Stderr:          os.Stderr,
			}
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

	return cmd
}
