package build

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWatchConstants_MatchSpecContract pins the watch timer defaults required by build-trigger FR-003.
func TestWatchConstants_MatchSpecContract(t *testing.T) {
	if DefaultWatchInterval != 5*time.Minute {
		t.Errorf("DefaultWatchInterval = %v, want 5m", DefaultWatchInterval)
	}
	if MinWatchInterval != 10*time.Second {
		t.Errorf("MinWatchInterval = %v, want 10s", MinWatchInterval)
	}
	if DefaultShutdownWait != 10*time.Second {
		t.Errorf("DefaultShutdownWait = %v, want 10s", DefaultShutdownWait)
	}
}

// TestRunWatch_RejectsIntervalBelowMinimum verifies sub-floor intervals fail validation naming the value and the 10s minimum, while zero falls back to the default instead of erroring.
func TestRunWatch_RejectsIntervalBelowMinimum(t *testing.T) {
	for _, bad := range []time.Duration{5 * time.Second, time.Second, -time.Second} {
		t.Run("rejects_"+bad.String(), func(t *testing.T) {
			// The context bound only guards a broken floor check: correct
			// validation fails long before the timeout can matter.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			err := RunWatch(ctx, WatchOptions{
				Interval: bad,
				DB:       filepath.Join(t.TempDir(), "watch.db"),
				Build:    recordingSeam(make(chan struct{}, 1)),
			})
			if err == nil {
				t.Fatalf("RunWatch(Interval: %v) = nil, want validation error", bad)
			}
			if !strings.Contains(err.Error(), bad.String()) {
				t.Errorf("error %q does not name the interval value %q", err.Error(), bad.String())
			}
			if !strings.Contains(err.Error(), MinWatchInterval.String()) {
				t.Errorf("error %q does not name the minimum interval %q", err.Error(), MinWatchInterval.String())
			}
		})
	}

	t.Run("zero_interval_uses_default", func(t *testing.T) {
		fired := make(chan struct{}, 1)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := RunWatch(ctx, WatchOptions{
			Interval: 0,
			DB:       filepath.Join(t.TempDir(), "watch.db"),
			Build:    recordingSeam(fired),
		})
		if err != nil {
			t.Fatalf("RunWatch(Interval: 0) = %v, want nil (zero means default, not invalid)", err)
		}
		select {
		case <-fired:
			t.Errorf("build ran despite a pre-cancelled context; RunWatch must return before the first build")
		default:
		}
	})
}

// TestRunWatch_FirstBuildRunsImmediately verifies the first iteration fires without waiting for an interval tick.
func TestRunWatch_FirstBuildRunsImmediately(t *testing.T) {
	fired := make(chan struct{}, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunWatch(ctx, WatchOptions{
			Interval: MinWatchInterval,
			DB:       filepath.Join(t.TempDir(), "watch.db"),
			Build:    recordingSeam(fired),
		})
	}()

	// Immediacy: the first build must start well under the 10s interval floor.
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("first build did not fire within 2s; the first build must run immediately, not on the first tick")
	}

	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("RunWatch returned %v, want nil after cancel", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunWatch did not return within 2s of cancel with nothing in flight")
	}

	select {
	case <-fired:
		t.Errorf("expected exactly one build, got a second")
	default:
	}
}

// TestRunWatch_PeriodicFiringOnInterval verifies the ticker fires a second build one interval after the first; it takes ~10s by design because the interval floor is 10s.
func TestRunWatch_PeriodicFiringOnInterval(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping ~10s interval-floor timing test in short mode")
	}

	db := filepath.Join(t.TempDir(), "watch.db")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := make(chan time.Time, 8)
	count := 0 // touched only by the serialized seam, never by the test goroutine
	seam := func(IncrementalOptions) (*IncrementalResult, error) {
		count++
		calls <- time.Now()
		if count == 2 {
			cancel()
		}
		return &IncrementalResult{}, nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunWatch(ctx, WatchOptions{
			Interval: MinWatchInterval,
			DB:       db,
			Build:    seam,
		})
	}()

	var first, second time.Time
	select {
	case first = <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("first build did not fire within 5s")
	}
	select {
	case second = <-calls:
	case <-time.After(25 * time.Second):
		t.Fatal("second build did not fire within 25s of run start")
	}

	gap := second.Sub(first)
	// Loose bounds keep the assertion stable under the race detector.
	if gap < 8*time.Second {
		t.Errorf("second build fired %v after the first, want roughly one 10s interval", gap)
	}
	if gap > 20*time.Second {
		t.Errorf("second build fired %v after the first, want at most 20s", gap)
	}

	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("RunWatch returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunWatch did not return after the second build cancelled the context")
	}

	select {
	case <-calls:
		t.Errorf("expected exactly two builds, got a third")
	default:
	}
}

// TestRunWatch_SIGINTDuringBuildExitsCleanly verifies a shutdown during an in-flight build (SIGINT modeled as context cancellation) waits for the build to settle, exits nil, and leaves the lock free.
func TestRunWatch_SIGINTDuringBuildExitsCleanly(t *testing.T) {
	db := filepath.Join(t.TempDir(), "watch.db")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{}, 8)
	release := make(chan struct{})
	finished := make(chan struct{}, 8)
	seam := func(IncrementalOptions) (*IncrementalResult, error) {
		started <- struct{}{}
		<-release
		finished <- struct{}{}
		return &IncrementalResult{}, nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunWatch(ctx, WatchOptions{
			Interval:     MinWatchInterval,
			DB:           db,
			ShutdownWait: 5 * time.Second,
			Build:        seam,
		})
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight build did not start within 5s")
	}

	cancel()
	close(release)

	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("RunWatch returned %v, want nil after the in-flight build settled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunWatch did not return within 3s of cancel despite the build settling immediately")
	}

	// The iteration finished whole: its build function ran to completion first.
	select {
	case <-finished:
	default:
		t.Errorf("RunWatch returned before the in-flight build completed")
	}

	// The iteration's lock was released on the way out.
	lock, err := AcquireLock(LockOptions{DB: db, Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("lock is not free after RunWatch returned: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Errorf("releasing probe lock: %v", err)
	}
}

// TestRunWatch_StuckTransactionTimeoutForcesRollback verifies the ShutdownWait bound: a stuck in-flight apply forces a warning naming the day file, a lock release, and a clean nil exit.
func TestRunWatch_StuckTransactionTimeoutForcesRollback(t *testing.T) {
	db := filepath.Join(t.TempDir(), "watch.db")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const dayFile = "T06/C06/2024/04/05.jsonl"
	warn := &lockedBuffer{}
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	finished := make(chan struct{}, 8)
	seam := func(opts IncrementalOptions) (*IncrementalResult, error) {
		started <- struct{}{}
		if opts.OnApplyFile != nil {
			opts.OnApplyFile(dayFile)
		}
		<-release
		finished <- struct{}{}
		return &IncrementalResult{}, nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunWatch(ctx, WatchOptions{
			Interval:     MinWatchInterval,
			DB:           db,
			Warn:         warn,
			ShutdownWait: 200 * time.Millisecond,
			Build:        seam,
		})
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight build did not start within 5s")
	}

	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("RunWatch returned %v, want nil despite the stuck build (bounded shutdown)", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunWatch did not return within 2s despite a 200ms ShutdownWait bound")
	}

	warning := warn.String()
	lower := strings.ToLower(warning)
	if !strings.Contains(lower, strings.ToLower(dayFile)) {
		t.Errorf("warning %q does not name the in-flight day file %q", warning, dayFile)
	}
	if !strings.Contains(lower, "roll") && !strings.Contains(lower, "lock") {
		t.Errorf("warning %q does not mention a rollback or lock release", warning)
	}

	// The bound-elapsed path force-released the iteration's lock.
	lock, err := AcquireLock(LockOptions{DB: db, Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("lock is not free after the forced rollback: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Errorf("releasing probe lock: %v", err)
	}

	// The abandoned iteration must finish without panicking once unblocked.
	close(release)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("abandoned build did not finish after release")
	}
}

// TestRunWatch_StuckFallbackNamesInFlightBuild verifies the no-file
// fallback of the shutdown warning: when the stuck iteration never
// reported an in-flight day file through OnApplyFile, the timeout warning
// names the generic "in-flight build" subject — never a day-file path —
// and the bound still forces the lock release with a clean nil exit.
func TestRunWatch_StuckFallbackNamesInFlightBuild(t *testing.T) {
	db := filepath.Join(t.TempDir(), "watch.db")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	warn := &lockedBuffer{}
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	finished := make(chan struct{}, 8)
	// Unlike the stuck-transaction test, the seam never reports a day
	// file through OnApplyFile, so the warning must fall back to the
	// generic in-flight-build subject.
	seam := func(IncrementalOptions) (*IncrementalResult, error) {
		started <- struct{}{}
		<-release
		finished <- struct{}{}
		return &IncrementalResult{}, nil
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunWatch(ctx, WatchOptions{
			Interval:     MinWatchInterval,
			DB:           db,
			Warn:         warn,
			ShutdownWait: 200 * time.Millisecond,
			Build:        seam,
		})
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight build did not start within 5s")
	}

	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("RunWatch returned %v, want nil despite the stuck build (bounded shutdown)", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunWatch did not return within 2s despite a 200ms ShutdownWait bound")
	}

	warning := warn.String()
	if !strings.Contains(warning, "in-flight build") {
		t.Errorf("warning %q does not name the generic in-flight build subject", warning)
	}
	if strings.Contains(warning, ".jsonl") {
		t.Errorf("warning %q names a day file though none was reported", warning)
	}
	if !strings.Contains(warning, "lock") {
		t.Errorf("warning %q does not mention the lock release", warning)
	}

	// The bound-elapsed path force-released the iteration's lock.
	lock, err := AcquireLock(LockOptions{DB: db, Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("lock is not free after the forced rollback: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Errorf("releasing probe lock: %v", err)
	}

	// The abandoned iteration must finish without panicking once unblocked.
	close(release)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("abandoned build did not finish after release")
	}
}

// TestRunWatch_LockContentionWarnsAndContinues verifies a lock timeout warns and skips the iteration (exit stays 0 per FR-005) instead of failing the watcher.
func TestRunWatch_LockContentionWarnsAndContinues(t *testing.T) {
	db := filepath.Join(t.TempDir(), "watch.db")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	warn := &lockedBuffer{}
	fired := make(chan struct{}, 8)

	hold, err := AcquireLock(LockOptions{DB: db, Timeout: 0})
	if err != nil {
		t.Fatalf("pre-acquiring the DB lock: %v", err)
	}
	defer func() {
		if err := hold.Release(); err != nil {
			t.Errorf("releasing held lock: %v", err)
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunWatch(ctx, WatchOptions{
			Interval: MinWatchInterval,
			DB:       db,
			LockWait: 100 * time.Millisecond,
			Warn:     warn,
			Build:    recordingSeam(fired),
		})
	}()

	// The first iteration's lock attempt times out against our held lock and warns.
	waitFor(t, 3*time.Second, func() bool {
		lower := strings.ToLower(warn.String())
		return strings.Contains(lower, "lock") || strings.Contains(lower, "skip")
	})
	lower := strings.ToLower(warn.String())
	if !strings.Contains(lower, "lock") && !strings.Contains(lower, "skip") {
		t.Fatalf("no lock/skip warning within 3s, got %q", warn.String())
	}

	// Contention is a skip, not an exit: RunWatch must still be running.
	select {
	case err := <-errCh:
		t.Fatalf("RunWatch exited with %v on lock contention; it must warn and continue", err)
	case <-time.After(500 * time.Millisecond):
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("RunWatch returned %v, want nil after contention (exit 0)", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunWatch did not return within 3s of cancel")
	}

	// No build may run while another holder owns the lock.
	select {
	case <-fired:
		t.Errorf("a build ran while another holder owned the lock")
	default:
	}
}
