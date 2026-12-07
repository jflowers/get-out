package build

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// DefaultDebounceWindow is the default post-ingest debounce window
// (30s, build-trigger FR-002).
const DefaultDebounceWindow = 30 * time.Second

// MinDebounceWindow is the debounce floor (1s): windows below it are
// rejected because they would make the debounced build effectively
// synchronous with ingest traffic.
const MinDebounceWindow = time.Second

// debounceMaxWaitFactor bounds starvation: a pending build fires no
// later than this multiple of the window after the first coalesced
// batch (5 minutes at the 30s default), so continuous ingest traffic
// cannot postpone builds indefinitely.
const debounceMaxWaitFactor = 10

// DebouncerOptions configures NewDebouncer (AP-001).
type DebouncerOptions struct {
	// Window is the debounce window: batches arriving within it
	// coalesce into one build that fires after the window elapses
	// since the LAST batch. Zero selects DefaultDebounceWindow; a
	// value below MinDebounceWindow is rejected with an error naming
	// the value and the 1s minimum (FR-002).
	Window time.Duration

	// MaxWait is the starvation bound: a pending build fires no later
	// than MaxWait after the FIRST coalesced batch even when batches
	// keep resetting the window. Zero selects debounceMaxWaitFactor x
	// the effective window. A MaxWait below the effective window is
	// rejected (the bound would fire before the window itself).
	MaxWait time.Duration

	// RawRoot and DB are the incremental build target — the same
	// archive root the ingest wrote to, caller-validated through
	// ResolvePaths before construction.
	RawRoot string
	DB      string

	// LockWait bounds the triggered build's AcquireLock wait. Zero
	// selects the lock's five-second default; a negative value is
	// one non-blocking attempt.
	LockWait time.Duration

	// Warn receives the debouncer's warnings — lock-timeout re-arms
	// and build failures. When nil, os.Stderr applies.
	Warn io.Writer

	// Metadata is the optional conversation/user metadata seam passed
	// through to the incremental build, exactly as for
	// IncrementalOptions.Metadata.
	Metadata MetadataResolver

	// Embeddings is the optional embedding configuration passed through
	// to the incremental build, exactly as for IncrementalOptions.
	// Embeddings (009 FR-014): the debounced trigger builds with the
	// same embedding configuration a manual build would. Nil or a nil
	// Embedder keeps the trigger's builds inert.
	Embeddings *EmbeddingsOptions

	// Build performs one incremental build; nil selects Incremental.
	// Test seam: injected builds let tests count fires without a real
	// database.
	Build func(opts IncrementalOptions) (*IncrementalResult, error)
}

// Debouncer coalesces bursty ingest batches into single incremental
// builds (build-trigger FR-002). Each batch that changed raw/ calls
// Notify; the build fires when Window elapses since the last Notify,
// and no later than MaxWait after the first Notify of a burst, so
// continuous ingest traffic cannot starve builds. All mutable state
// lives on the Debouncer (CS-007), owned by one loop goroutine, so
// Notify is safe from any goroutine and never blocks. A Debouncer
// must be Closed when done: Close stops the loop and waits for an
// in-flight build to settle.
type Debouncer struct {
	window     time.Duration
	maxWait    time.Duration
	rawRoot    string
	db         string
	lockWait   time.Duration
	warn       io.Writer
	metadata   MetadataResolver
	embeddings *EmbeddingsOptions
	build      func(IncrementalOptions) (*IncrementalResult, error)

	// notify carries pending batch signals. Capacity one plus a
	// non-blocking send coalesces a burst into a single pending
	// signal without ever blocking an ingest handler goroutine: the
	// loop's drain happens at or after every Notify of the burst, so
	// the re-armed window still expires after the latest batch.
	notify chan struct{}

	// stop closes to end the loop goroutine; done closes once the
	// loop — including any in-flight build — has settled.
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// NewDebouncer validates opts and starts the debounce loop goroutine.
// Window and MaxWait are normalized (zero selects their defaults) and
// rejected when out of bounds — a window below MinDebounceWindow or a
// MaxWait below the effective window are configuration errors, not
// runtime ones, so they fail before any goroutine starts. Warn and
// Build are defaulted (os.Stderr, Incremental) when nil.
func NewDebouncer(opts DebouncerOptions) (*Debouncer, error) {
	window := opts.Window
	if window == 0 {
		window = DefaultDebounceWindow
	}
	if window < MinDebounceWindow {
		return nil, fmt.Errorf("build: debounce window %s is below the %s minimum", window, MinDebounceWindow)
	}
	maxWait := opts.MaxWait
	if maxWait == 0 {
		maxWait = debounceMaxWaitFactor * window
	}
	if maxWait < window {
		return nil, fmt.Errorf("build: max wait %s is below the effective debounce window %s", maxWait, window)
	}
	warn := opts.Warn
	if warn == nil {
		warn = os.Stderr
	}
	buildFn := opts.Build
	if buildFn == nil {
		buildFn = Incremental
	}
	d := &Debouncer{
		window:     window,
		maxWait:    maxWait,
		rawRoot:    opts.RawRoot,
		db:         opts.DB,
		lockWait:   opts.LockWait,
		warn:       warn,
		metadata:   opts.Metadata,
		embeddings: opts.Embeddings,
		build:      buildFn,
		notify:     make(chan struct{}, 1),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
	}
	go d.loop()
	return d, nil
}

// Notify records one ingest batch: non-blocking, never fails. It
// (re)arms the window timer; the first Notify of a burst also fixes
// the max-wait deadline. Safe for concurrent use — ingest handlers
// run on multiple goroutines.
func (d *Debouncer) Notify() {
	select {
	case d.notify <- struct{}{}:
	default:
		// A signal is already pending: the loop re-arms the window
		// when it drains it, which is at least as late as this
		// Notify, so coalescing loses nothing.
	}
}

// Close stops the debouncer and waits for an in-flight build to
// settle. An in-flight per-file transaction commits or rolls back as
// a whole (Incremental's per-file transaction guarantee); Close does
// not interrupt it. Close is idempotent.
func (d *Debouncer) Close() {
	d.closeOnce.Do(func() {
		close(d.stop)
	})
	<-d.done
}

// loop is the debounce goroutine: it owns the window timer and the
// max-wait deadline, and runs each fired build synchronously so at
// most one build is in flight at a time. It exits when stop closes,
// after any in-flight build settles, so Close never abandons a build
// mid-transaction.
func (d *Debouncer) loop() {
	defer close(d.done)
	var (
		timer    *time.Timer
		deadline time.Time
	)
	for {
		// A nil fired channel never becomes ready: with no pending
		// build the select parks on notify and stop only.
		var fired <-chan time.Time
		if timer != nil {
			fired = timer.C
		}
		select {
		case <-d.stop:
			if timer != nil {
				timer.Stop()
			}
			return
		case <-d.notify:
			// The first batch of a burst fixes the starvation
			// deadline; later batches only re-arm the window.
			if deadline.IsZero() {
				deadline = time.Now().Add(d.maxWait)
			}
			// Arm for the window, or less when the deadline is
			// nearer: batches may keep resetting the window, but
			// the build still fires by the deadline.
			delay := d.window
			if until := time.Until(deadline); until < delay {
				delay = until
			}
			if timer != nil {
				timer.Stop()
			}
			timer = time.NewTimer(delay)
		case <-fired:
			timer = nil
			deadline = time.Time{}
			if !d.fire() {
				continue
			}
			// Lock timeout: the pending build stays pending. Re-arm
			// the window for the retry, with a fresh deadline so
			// continuous traffic cannot starve the retry either
			// (FR-005: fingerprint change detection re-detects
			// every changed file on the retry).
			deadline = time.Now().Add(d.maxWait)
			timer = time.NewTimer(d.window)
		}
	}
}

// fire runs one build under the archive lock and reports whether the
// pending build should be re-armed for a retry — true only for a lock
// timeout, where the next window retries and fingerprint change
// detection re-detects every changed file (FR-005). No failure is ever
// propagated to a caller: the debouncer is a side channel of ingest,
// and a build failure must never fail the ingest process, so every
// other error is warned about and dropped.
func (d *Debouncer) fire() bool {
	lock, err := AcquireLock(LockOptions{DB: d.db, Timeout: d.lockWait})
	if err != nil {
		if errors.Is(err, errLockTimeout) {
			fmt.Fprintf(d.warn, "build: lock wait elapsed for %s; re-arming debounce window to retry the pending build\n", d.db)
			return true
		}
		fmt.Fprintf(d.warn, "build: acquire lock for %s: %v; dropping pending build\n", d.db, err)
		return false
	}
	// Each fired build holds its own lock, so the embedding pass's
	// heartbeat (009 FR-003) renews through a per-fire options copy: the
	// Debouncer's shared embeddings pointer is never mutated across fires.
	embeddings := d.embeddings
	if embeddings != nil {
		fireEmb := *embeddings
		fireEmb.RenewLock = lock.Renew
		embeddings = &fireEmb
	}
	_, buildErr := d.build(IncrementalOptions{
		RawRoot:    d.rawRoot,
		DB:         d.db,
		LockWait:   d.lockWait,
		Warn:       d.warn,
		Metadata:   d.metadata,
		Embeddings: embeddings,
	})
	releaseErr := lock.Release()
	if buildErr != nil {
		if errors.Is(buildErr, errLockTimeout) {
			// The build itself hit the lock wait (a wrap of the same
			// sentinel): retry on the next window like an acquire
			// timeout.
			fmt.Fprintf(d.warn, "build: lock wait elapsed for %s: %v; re-arming debounce window to retry the pending build\n", d.db, buildErr)
			return true
		}
		fmt.Fprintf(d.warn, "build: incremental build of %s: %v; dropping pending build\n", d.db, buildErr)
		return false
	}
	if releaseErr != nil {
		// The build already committed, so the pending state clears;
		// a failed release only risks a stale lock file, which the
		// next AcquireLock wait rides out.
		fmt.Fprintf(d.warn, "build: release lock for %s: %v\n", d.db, releaseErr)
	}
	return false
}
