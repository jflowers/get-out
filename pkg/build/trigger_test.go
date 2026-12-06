package build

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is a concurrency-safe io.Writer: the debouncer's loop
// goroutine writes warnings while the test goroutine polls for them, and a
// plain bytes.Buffer would be a data race under -race.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p under the buffer's mutex.
func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns the buffered text under the buffer's mutex.
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// waitFor polls cond every 20ms until it holds or the timeout elapses, failing
// the test on timeout. Fixed sleeps flake under -race; polling does not.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

// recordingSeam returns a Build seam that signals each call on the returned
// channel and succeeds with an empty result.
func recordingSeam(fired chan struct{}) func(IncrementalOptions) (*IncrementalResult, error) {
	return func(IncrementalOptions) (*IncrementalResult, error) {
		fired <- struct{}{}
		return &IncrementalResult{}, nil
	}
}

// Windows below the 1s floor are rejected with the offending value and the
// minimum named; zero selects the default window instead of erroring.
func TestNewDebouncer_RejectsWindowBelowFloor(t *testing.T) {
	for _, w := range []time.Duration{
		100 * time.Millisecond,
		500 * time.Millisecond,
		999 * time.Millisecond,
	} {
		_, err := NewDebouncer(DebouncerOptions{
			Window: w,
			DB:     filepath.Join(t.TempDir(), "slack.db"),
		})
		if err == nil {
			t.Errorf("Window %v: NewDebouncer succeeded, want error", w)
			continue
		}
		if !strings.Contains(err.Error(), w.String()) {
			t.Errorf("Window %v: error %q does not name the offending value", w, err)
		}
		if !strings.Contains(err.Error(), time.Second.String()) && !strings.Contains(err.Error(), "minimum") {
			t.Errorf("Window %v: error %q does not name the 1s minimum", w, err)
		}
	}

	d, err := NewDebouncer(DebouncerOptions{DB: filepath.Join(t.TempDir(), "slack.db")})
	if err != nil {
		t.Fatalf("Window 0 (default): NewDebouncer error: %v", err)
	}
	d.Close()
}

// MaxWait below the effective window is rejected.
func TestNewDebouncer_RejectsMaxWaitBelowWindow(t *testing.T) {
	_, err := NewDebouncer(DebouncerOptions{
		Window:  2 * time.Second,
		MaxWait: time.Second,
		DB:      filepath.Join(t.TempDir(), "slack.db"),
	})
	if err == nil {
		t.Fatal("NewDebouncer succeeded with MaxWait below Window, want error")
	}
}

// Notifications arriving inside one debounce window coalesce into a single
// build fire. The burst is tight — Notify calls back to back, no fixed
// sleeps between them — and the no-second-fire wait is anchored to the
// last Notify plus a full extra window, so the test observes the
// debouncer's timing rather than the machine's idleness.
func TestDebouncer_BurstCoalescesIntoOneBuild(t *testing.T) {
	fired := make(chan struct{}, 16)
	d, err := NewDebouncer(DebouncerOptions{
		Window: time.Second,
		DB:     filepath.Join(t.TempDir(), "slack.db"),
		Build:  recordingSeam(fired),
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}

	d.Notify()
	d.Notify()
	d.Notify()
	lastNotify := time.Now()

	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("no build fired within 5s of the burst")
	}

	// Every notification of the burst preceded the first fire, so no
	// window can re-arm behind it: one full window past the last Notify
	// must not produce a second fire. The 100ms margin only guarantees
	// that a fire scheduled at the deadline is observable, not still
	// in flight when the check runs.
	time.Sleep(time.Until(lastNotify.Add(2*time.Second + 100*time.Millisecond)))
	select {
	case <-fired:
		t.Fatal("burst coalesced into more than one build")
	default:
	}

	d.Close()
	// One fire was received above; the channel must hold nothing more.
	if got := len(fired); got != 0 {
		t.Errorf("total builds = %d, want 1", got+1)
	}
}

// Continuous Notify keeps re-arming the window, so the max-wait deadline
// fixed by the first Notify of the burst must force a fire.
func TestDebouncer_ContinuousNotifyMaxWaitFires(t *testing.T) {
	fired := make(chan struct{}, 16)
	d, err := NewDebouncer(DebouncerOptions{
		Window:  time.Second,
		MaxWait: 1500 * time.Millisecond,
		DB:      filepath.Join(t.TempDir(), "slack.db"),
		Build:   recordingSeam(fired),
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}

	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				d.Notify()
			}
		}
	}()

	select {
	case <-fired:
	case <-time.After(3 * time.Second):
		t.Fatal("max-wait deadline did not force a build within 3s")
	}

	close(stop)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("notifier goroutine did not stop")
	}
	d.Close()
}

// A lock timeout warns naming the lock path and re-arms the window so the
// next fire succeeds once the holder releases.
func TestDebouncer_LockTimeoutWarnsAndRearms(t *testing.T) {
	db := filepath.Join(t.TempDir(), "slack.db")
	held, err := AcquireLock(LockOptions{DB: db})
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}

	warnings := &lockedBuffer{}
	fired := make(chan struct{}, 16)
	d, err := NewDebouncer(DebouncerOptions{
		Window:   time.Second,
		LockWait: 100 * time.Millisecond,
		DB:       db,
		Warn:     warnings,
		Build:    recordingSeam(fired),
	})
	if err != nil {
		held.Release()
		t.Fatalf("NewDebouncer: %v", err)
	}

	d.Notify()

	// First fire: window elapses, lock acquisition times out, warning written
	// naming the database whose lock could not be taken.
	waitFor(t, 5*time.Second, func() bool {
		return strings.Contains(warnings.String(), db)
	})

	// Release mid-test; the re-armed window must fire the build.
	held.Release()
	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("re-armed window never fired after the lock was released")
	}

	// Exactly one fire, and the warning named the locked database.
	select {
	case <-fired:
		t.Fatal("build fired more than once")
	default:
	}
	d.Close()
	if got := len(fired); got != 0 {
		t.Errorf("total builds = %d, want 1", got+1)
	}
	if !strings.Contains(warnings.String(), db) {
		t.Errorf("warning %q does not name the locked database %s", warnings.String(), db)
	}
}

// A build failure warns and drops pending notifications instead of retrying.
func TestDebouncer_BuildFailureWarnsAndDropsPending(t *testing.T) {
	db := filepath.Join(t.TempDir(), "slack.db")
	warnings := &lockedBuffer{}
	attempts := make(chan struct{}, 16)
	d, err := NewDebouncer(DebouncerOptions{
		Window: time.Second,
		DB:     db,
		Warn:   warnings,
		Build: func(IncrementalOptions) (*IncrementalResult, error) {
			attempts <- struct{}{}
			return nil, errors.New("boom")
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}

	d.Notify()
	waitFor(t, 3*time.Second, func() bool {
		return strings.Contains(warnings.String(), "boom")
	})

	// The failed build's pending notifications are dropped: no retry fires
	// without a fresh Notify, even past a full window.
	time.Sleep(1500 * time.Millisecond)
	if got := len(attempts); got != 1 {
		t.Errorf("build attempts = %d, want 1 (failure must not retry)", got)
	}

	d.Close()
}

// Close stops the loop goroutine but waits for an in-flight build to finish.
func TestDebouncer_CloseStopsLoopAndWaitsForInFlightBuild(t *testing.T) {
	db := filepath.Join(t.TempDir(), "slack.db")
	started := make(chan struct{})
	release := make(chan struct{})
	d, err := NewDebouncer(DebouncerOptions{
		Window: time.Second,
		DB:     db,
		Build: func(IncrementalOptions) (*IncrementalResult, error) {
			close(started)
			<-release
			return &IncrementalResult{}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}

	d.Notify()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("build never started")
	}

	closed := make(chan struct{})
	go func() {
		d.Close()
		close(closed)
	}()

	// Close must not return while the build is in flight.
	select {
	case <-closed:
		t.Fatal("Close returned while a build was still in flight")
	case <-time.After(200 * time.Millisecond):
	}

	close(release)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return within 2s after the build finished")
	}
}

// The production composition — Build left nil, exactly as the ingest hook
// constructs it — must run the real incremental pipeline against the
// seeded archive and leave a complete, queryable database behind. The
// seam-based tests above count fires; only this one guards that the nil
// default still resolves to a working build end to end.
func TestDebouncer_DefaultCompositionBuildsRealDatabase(t *testing.T) {
	f := newSeededFixture(t)
	d, err := NewDebouncer(DebouncerOptions{
		Window:  time.Second,
		RawRoot: f.RawRoot,
		DB:      f.DBPath,
		Warn:    &lockedBuffer{},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}

	d.Notify()
	// The target database appears only through the fallback full
	// rebuild's atomic swap, so existence means the build completed.
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(f.DBPath)
		return err == nil
	})
	d.Close()

	view := openReadView(t, f.DBPath, fixtureAllowlist(f))
	if got := searchTexts(t, view, "the"); !slices.Equal(got, seededLiveTexts()) {
		t.Fatalf("search \"the\" after the default-composition build = %v, want the six seeded live texts", got)
	}
}
