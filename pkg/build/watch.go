package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// DefaultWatchInterval is the default watch interval (5m, build-trigger
// FR-003): long enough that a quiet archive spends nothing on re-walks,
// short enough that a freshly ingested day file reaches the database
// without a manual build.
const DefaultWatchInterval = 5 * time.Minute

// MinWatchInterval is the watch-interval floor (10s): intervals below it
// are rejected because a watch spinning faster would contend with the very
// builds it triggers — each iteration holds the build lock, so an
// interval shorter than a build's own lock wait starves every other
// trigger (FR-005).
const MinWatchInterval = 10 * time.Second

// DefaultShutdownWait bounds how long a SIGINT/SIGTERM cancellation awaits
// an in-flight build iteration before forcing cleanup (10s,
// build-trigger FR-003): the bound exists so signal handling never hangs
// on a stuck SQLite transaction or blocked I/O.
const DefaultShutdownWait = 10 * time.Second

// WatchOptions configures RunWatch (AP-001).
type WatchOptions struct {
	// Interval is the fixed interval between incremental builds. Zero
	// selects DefaultWatchInterval; a value below MinWatchInterval is
	// rejected with an error naming the value and the 10s minimum
	// (FR-003 — the same floor the CLI's --watch-interval enforces, so
	// the package, not just the flag layer, refuses a spinning watch).
	Interval time.Duration

	// RawRoot is the raw tree root to walk: the directory whose
	// {team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl subtree holds the day
	// files. It MUST be a caller-validated path — the canonical traversal
	// guard of build-full-rebuild FR-006 lives in ResolvePaths and the
	// CLI, exactly as for IncrementalOptions.RawRoot.
	RawRoot string

	// DB is the live database path each watch iteration applies into —
	// the same caller-validated path IncrementalOptions.DB targets.
	DB string

	// LockWait bounds each iteration's AcquireLock wait. Zero selects the
	// lock's five-second default; a negative value is one non-blocking
	// attempt. An iteration whose lock wait elapses is a skipped build,
	// never a watch failure (FR-005).
	LockWait time.Duration

	// Warn receives the watch's warnings — lock-contention skips and the
	// shutdown timeout. When nil, os.Stderr applies.
	Warn io.Writer

	// Metadata is the optional conversation/user metadata seam passed
	// through to each incremental build, exactly as for
	// IncrementalOptions.Metadata.
	Metadata MetadataResolver

	// Embeddings is the optional embedding configuration passed through
	// to each incremental build, exactly as for IncrementalOptions.
	// Embeddings (009 FR-002, FR-014): a watch over an
	// embeddings-enabled archive embeds what each iteration's changed day
	// files carry. Nil or a nil Embedder keeps every iteration inert.
	Embeddings *EmbeddingsOptions

	// Build performs one incremental build; nil selects Incremental.
	// Test seam: an injected build lets tests count iterations and block
	// mid-iteration without a real database.
	Build func(opts IncrementalOptions) (*IncrementalResult, error)

	// ShutdownWait bounds the cancellation await of an in-flight
	// iteration. Zero selects DefaultShutdownWait.
	ShutdownWait time.Duration
}

// watchIteration is the mutex-guarded state one in-flight iteration
// publishes for RunWatch's cancellation path: the build lock it holds —
// so a timed-out shutdown can force its release — and the day file whose
// apply transaction is currently in flight, reported through
// IncrementalOptions.OnApplyFile — so the timeout warning can name it
// (FR-003). The iteration goroutine is the only writer; the cancellation
// path is the only reader of the snapshot.
type watchIteration struct {
	mu   sync.Mutex
	lock *Lock
	file string
}

// setLock records the lock this iteration acquired.
func (it *watchIteration) setLock(lock *Lock) {
	it.mu.Lock()
	defer it.mu.Unlock()
	it.lock = lock
}

// setFile records the day file whose apply transaction is starting. It is
// the OnApplyFile callback RunWatch wires into the iteration's
// IncrementalOptions.
func (it *watchIteration) setFile(file string) {
	it.mu.Lock()
	defer it.mu.Unlock()
	it.file = file
}

// snapshot returns the iteration's current lock and in-flight day file.
func (it *watchIteration) snapshot() (lock *Lock, file string) {
	it.mu.Lock()
	defer it.mu.Unlock()
	return it.lock, it.file
}

// RunWatch runs incremental builds on a fixed interval until ctx is
// cancelled or a structural failure occurs (build-trigger FR-003): the
// first build starts immediately — no initial wait — then one iteration
// fires per Interval tick. Each iteration holds the build lock across its
// writes; an iteration whose lock wait elapses is a skipped build — a
// warning is logged and the loop continues to the next interval, because
// lock contention between the watch and the debounced hook must fail
// neither trigger (FR-005). Any other lock or build error is structural:
// RunWatch returns it wrapped and the CLI exits non-zero.
//
// On ctx cancellation — SIGINT/SIGTERM at the CLI — RunWatch exits nil.
// With no iteration in flight that return is immediate. With an iteration
// in flight, the cancellation awaits it bounded by ShutdownWait (ten
// seconds by default): a settling iteration finishes its current per-file
// transaction — which commits or rolls back as a whole, Incremental's
// guarantee — closes the store through its checkpoint path, and releases
// the lock itself. When the bound elapses, RunWatch emits a warning
// naming the in-flight day file when one was reported (the fallback
// full-rebuild path reports none), force-releases the iteration's lock,
// and still exits nil — signal handling never hangs.
func RunWatch(ctx context.Context, opts WatchOptions) error {
	interval := opts.Interval
	if interval == 0 {
		interval = DefaultWatchInterval
	}
	if interval < MinWatchInterval {
		return fmt.Errorf("watch: interval %s below minimum %s", interval, MinWatchInterval)
	}
	shutdownWait := opts.ShutdownWait
	if shutdownWait == 0 {
		shutdownWait = DefaultShutdownWait
	}
	warn := opts.Warn
	if warn == nil {
		warn = os.Stderr
	}
	build := opts.Build
	if build == nil {
		build = Incremental
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		// A signal that arrived between iterations exits before starting
		// new work: nothing is in flight, so there is nothing to await
		// (FR-003's exit 0).
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		it := &watchIteration{}
		done := make(chan error, 1)
		go func() {
			done <- runWatchIteration(opts, build, warn, it)
		}()

		select {
		case err := <-done:
			if err != nil && !errors.Is(err, errLockTimeout) {
				return err
			}
			if err != nil {
				// Lock contention is a skipped build, not a watch
				// failure: warn and let the next interval retry — the
				// fingerprint-based change detection re-detects every
				// changed file, so nothing is lost by the skip (FR-005).
				fmt.Fprintf(warn, "watch: skipping this interval: %v\n", err)
			}
		case <-ctx.Done():
			// A signal during an iteration awaits the in-flight per-file
			// transaction bounded, then exits 0 either way (FR-003).
			select {
			case <-done:
				return nil
			case <-time.After(shutdownWait):
				lock, file := it.snapshot()
				subject := "in-flight build"
				if file != "" {
					subject = "in-flight apply of " + file
				}
				fmt.Fprintf(warn, "watch: %s did not settle within %s; forcing rollback and releasing the build lock\n",
					subject, shutdownWait)
				if lock != nil {
					// The forced Release drops the flock while the
					// abandoned iteration may still be inside SQLite.
					// Build-vs-build mutual exclusion is briefly
					// violated, but SQLite's own write locking still
					// serializes the actual writes, and the process
					// exits immediately after RunWatch returns (the
					// CLI exits 0) — the kernel then drops any
					// remaining flock and SQLite crash recovery rolls
					// back the abandoned, uncommitted transaction.
					// Holding the lock until an unbounded stuck
					// transaction settles is exactly what the
					// ShutdownWait bound exists to prevent.
					if err := lock.Release(); err != nil {
						fmt.Fprintf(warn, "watch: release build lock after timeout: %v\n", err)
					}
				}
				return nil
			}
		}

		// Wait out the interval before the next iteration, or exit on a
		// signal with nothing in flight.
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return nil
		}
	}
}

// runWatchIteration performs one watch iteration: acquire the build lock,
// run one incremental build under it, release. A lock wait that elapses
// returns an errLockTimeout-wrapping error so RunWatch treats it as a
// skipped build rather than a failure (FR-005); every other error is
// structural and fails the watch. The iteration publishes its lock and
// its in-flight day file to it as they change, so the cancellation path
// can force the former and name the latter.
func runWatchIteration(opts WatchOptions, build func(IncrementalOptions) (*IncrementalResult, error), warn io.Writer, it *watchIteration) error {
	lock, err := AcquireLock(LockOptions{DB: opts.DB, Timeout: opts.LockWait})
	if err != nil {
		return fmt.Errorf("watch: acquire build lock: %w", err)
	}
	it.setLock(lock)
	defer func() {
		if err := lock.Release(); err != nil {
			fmt.Fprintf(warn, "watch: release build lock: %v\n", err)
		}
	}()
	// Each iteration holds its own lock, so the embedding pass's heartbeat
	// (009 FR-003) renews through a per-iteration options copy: the shared
	// WatchOptions.Embeddings pointer is never mutated across iterations.
	embeddings := opts.Embeddings
	if embeddings != nil {
		iterEmb := *embeddings
		iterEmb.RenewLock = lock.Renew
		embeddings = &iterEmb
	}
	if _, err := build(IncrementalOptions{
		RawRoot:     opts.RawRoot,
		DB:          opts.DB,
		LockWait:    opts.LockWait,
		Warn:        warn,
		Metadata:    opts.Metadata,
		OnApplyFile: it.setFile,
		Embeddings:  embeddings,
	}); err != nil {
		return fmt.Errorf("watch: incremental build: %w", err)
	}
	return nil
}
