package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/log"
)

// shutdownGrace is the drain window Run grants in-flight handlers after the
// run context is cancelled (FR-016, research.md §13): the CLI layer wraps
// SIGINT/SIGTERM in signal.NotifyContext, and http.Server.Shutdown stops
// accepting new connections while active handlers finish their append,
// fsync, and unlock sequence. Connections still active after the window are
// closed.
const shutdownGrace = 5 * time.Second

// metrics is the receiver's Prometheus counter set (FR-018, T030): one
// atomic per contract counter, incremented on the handler path and
// rendered as Prometheus text by handleMetrics. The counters carry
// counts only — never record content (FR-014) — and are safe for
// concurrent use.
type metrics struct {
	batches   atomic.Int64 // POST /ingest batches processed to a 200
	accepted  atomic.Int64 // records appended and fsync'd
	duplicate atomic.Int64 // records dropped as duplicates (FR-010)
	rejected  atomic.Int64 // records rejected (validation/guard/path)
}

// healthBody is the GET /healthz response body (data-model.md §10, FR-017):
// a fixed status string that exposes no record contents and requires no
// authentication.
type healthBody struct {
	Status string `json:"status"`
}

// Server is the ingest receiver's HTTP server: the validated, normalized
// configuration frozen at construction plus the route table Run serves.
// Every field is set by NewServer and read-only afterwards, so a Server is
// safe to hand to Run; ingestHandler is the one replacement point, and only
// before Run starts.
type Server struct {
	// opts is the normalized Options; Addr, Listener, and the log writers
	// are consumed by Run.
	opts Options

	// archiveRoot is the resolved absolute, symlink-free, writable root
	// computed once at construction (FR-014); every write path the later
	// phases add is derived from it.
	archiveRoot string

	// appender is the sole writer to the archive's day files, bound to
	// archiveRoot and fileLocks (T009). The batch handler drives it.
	appender *appender

	// fileLocks is the per-day-file lock registry serializing same-file
	// writes across requests (FR-009, data-model.md §7).
	fileLocks *locks

	// counters is the optional-metrics counter set, rendered by
	// handleMetrics when EnableMetrics is on (FR-018).
	counters metrics

	// timeouts is opts.Timeouts with every zero field replaced by its
	// FR-020 default via ServerTimeouts.effective — Run never serves with
	// an unbounded connection.
	timeouts ServerTimeouts

	// logger writes the startup log to opts.Stdout at info level (FR-016).
	logger *log.Logger

	// errLogger writes operational warnings to opts.Stderr.
	errLogger *log.Logger

	// mux is the route table Run hands to http.Server.
	mux *http.ServeMux

	// ingestHandler serves POST /ingest. NewServer installs the Phase 2
	// stub; the full batch handler replaces it in Phase 3 (T010), and tests
	// swap it to exercise graceful drain. It MUST NOT be replaced once Run
	// has started.
	ingestHandler http.HandlerFunc
}

// Run is the one-call serve path the CLI delegates to (contracts/cli.md):
// it validates and normalizes opts, builds the Server, and serves until
// ctx is cancelled. A startup validation failure — non-loopback address
// or unusable archive root — returns before any socket is opened, which
// the CLI surfaces as exit 1; a cancelled context drains gracefully and
// returns nil.
func Run(ctx context.Context, opts Options) error {
	s, err := NewServer(opts)
	if err != nil {
		return err
	}
	return s.Run(ctx)
}

// NewServer validates and normalizes opts and returns a Server ready to
// Run. The startup checks run here rather than in Run so a
// misconfiguration — a listen address whose host is not 127.0.0.1 (FR-001,
// FR-015) or an archive root that does not resolve to an absolute,
// symlink-free, writable directory (FR-014, FR-015) — fails before any
// socket is opened. The returned Server carries the effective
// configuration: the normalized Options, the resolved archive root, and
// FR-020-effective timeouts.
func NewServer(opts Options) (*Server, error) {
	opts = opts.normalize()
	if err := validateLoopbackAddr(opts.Addr); err != nil {
		return nil, err
	}
	root, err := resolveArchiveRoot(opts.ArchiveRoot)
	if err != nil {
		return nil, err
	}

	s := &Server{
		opts:        opts,
		archiveRoot: root,
		fileLocks:   &locks{},
		timeouts:    opts.Timeouts.effective(),
		logger:      newLogger(opts.Stdout),
		errLogger:   newLogger(opts.Stderr),
		mux:         http.NewServeMux(),
	}
	s.appender = newAppender(root, s.fileLocks)
	s.ingestHandler = s.handleBatch
	s.mux.HandleFunc("POST /ingest", s.handleIngest)
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	if opts.EnableMetrics {
		s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	}
	return s, nil
}

// Run serves the receiver until ctx is cancelled, then drains gracefully
// (FR-016, research.md §13): http.Server.Shutdown stops accepting new
// connections and waits up to shutdownGrace for in-flight handlers to
// complete before Run returns. The context is expected to come from
// signal.NotifyContext in the CLI layer. Run returns an error only for
// serve-time failures — a listen error, a Serve failure, or draining
// exceeding the grace window; a cancelled context is a normal exit and
// returns nil after the drain.
func (s *Server) Run(ctx context.Context) error {
	ln := s.opts.Listener
	if ln == nil {
		var err error
		ln, err = net.Listen("tcp", s.opts.Addr)
		if err != nil {
			return fmt.Errorf("ingest: listen on %q: %w", s.opts.Addr, err)
		}
		// http.Server.Serve closes the listener it is given (it wraps it in
		// a once-close wrapper), so Run does not close it a second time.
	}

	srv := &http.Server{
		Handler:           s.mux,
		ReadHeaderTimeout: s.timeouts.ReadHeaderTimeout,
		ReadTimeout:       s.timeouts.ReadTimeout,
		WriteTimeout:      s.timeouts.WriteTimeout,
		IdleTimeout:       s.timeouts.IdleTimeout,
	}

	// FR-016: startup log at info level — the actual bound address (an
	// injected :0 listener resolves to a real port) and the resolved
	// archive root.
	s.logger.Info("ingest receiver listening", "addr", ln.Addr().String(), "archive_root", s.archiveRoot)

	serveErr := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		// ErrServerClosed is the normal post-Shutdown exit, not a failure.
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		serveErr <- err
	}()

	select {
	case err := <-serveErr:
		if err != nil {
			return fmt.Errorf("ingest: serve on %q: %w", ln.Addr().String(), err)
		}
		return nil
	case <-ctx.Done():
	}

	// FR-016: the shutdown is an operational event, logged at info like
	// the startup line so the run's log shows both bookends.
	s.logger.Info("shutting down ingest receiver", "grace", shutdownGrace)

	// Derived from Background, not the already-cancelled ctx — the grace
	// window must be the full shutdownGrace, not zero.
	graceCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(graceCtx); err != nil {
		return fmt.Errorf("ingest: graceful shutdown within %s: %w", shutdownGrace, err)
	}
	// Wait for Serve to exit so Run returns with no goroutine left behind.
	return <-serveErr
}

// handleIngest dispatches POST /ingest to the installed ingest handler. The
// dispatch reads the field per request, so a handler installed before Run —
// the batch handler or a test double — is served without re-registering
// the route.
func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	s.ingestHandler(w, r)
}

// handleHealth serves GET /healthz (FR-017): an unauthenticated liveness
// probe with a fixed body. It exposes no record contents and touches no
// state, so it answers as long as the process is serving.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, healthBody{Status: "ok"})
}

// handleMetrics serves GET /metrics when EnableMetrics is on (FR-018):
// the receiver's counters as Prometheus text exposition. The counters
// carry aggregate counts only — never record content (FR-014). When
// EnableMetrics is off the route is never registered, so the mux
// answers 404.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	for _, line := range []string{
		"# HELP getout_ingest_batches_total Batches processed to a 200 response.",
		"# TYPE getout_ingest_batches_total counter",
		fmt.Sprintf("getout_ingest_batches_total %d", s.counters.batches.Load()),
		"# HELP getout_ingest_records_accepted_total Records appended and fsync'd.",
		"# TYPE getout_ingest_records_accepted_total counter",
		fmt.Sprintf("getout_ingest_records_accepted_total %d", s.counters.accepted.Load()),
		"# HELP getout_ingest_records_duplicate_total Records dropped as duplicates.",
		"# TYPE getout_ingest_records_duplicate_total counter",
		fmt.Sprintf("getout_ingest_records_duplicate_total %d", s.counters.duplicate.Load()),
		"# HELP getout_ingest_records_rejected_total Records rejected by validation, guard, or path checks.",
		"# TYPE getout_ingest_records_rejected_total counter",
		fmt.Sprintf("getout_ingest_records_rejected_total %d", s.counters.rejected.Load()),
	} {
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			s.errLogger.Warn("write metrics body", "error", err)
			return
		}
	}
}

// writeJSON writes v as the response body with the given status. A body
// write failure (a client disconnecting mid-response) cannot change the
// already-sent status, so it is logged to the error log and the handler
// returns.
func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.errLogger.Warn("write response body", "error", err)
	}
}

// newLogger returns a charmbracelet logger writing to out at info level
// (CS-008; FR-016 pins the startup log to info).
func newLogger(out io.Writer) *log.Logger {
	logger := log.New(out)
	logger.SetLevel(log.InfoLevel)
	return logger
}
