package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// lockHolderDBEnvVar is the environment variable through which
// TestAcquireLock_KernelReleasesLockAfterHolderDeath tells the re-exec'd
// TestLockHolderHelper which database path to acquire-and-die holding. An
// unset variable means the helper was not spawned, and it returns
// immediately.
const lockHolderDBEnvVar = "GET_OUT_BUILD_LOCK_HOLDER_DB"

// releaseLock releases a held build lock, failing the test on error — the
// lock tests' counterpart of walk's releaseExclusive.
func releaseLock(t *testing.T, lock *Lock) {
	t.Helper()
	if err := lock.Release(); err != nil {
		t.Fatalf("release build lock: %v", err)
	}
}

// statInode returns the inode of the file at path — the identity that pins
// a lock file surviving release and re-acquisition without being unlinked
// and recreated, the acquisition discipline FR-005 forbids violating.
func statInode(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("stat %s: no stat(2) inode on this platform", path)
	}
	return uint64(st.Ino)
}

func TestAcquireLock_CreatesOwnerOnlyFileWithHolderPID(t *testing.T) {
	f := newFixture(t)
	// The lock file's name is spelled out rather than derived from the
	// production helper, so a drifted suffix fails this contract instead of
	// silently following it — the same discipline full_test.go applies to
	// slack.db.building.
	lockPath := filepath.Join(f.TargetDir, "slack.db.lock")

	lock, err := AcquireLock(LockOptions{DB: f.DBPath})
	if err != nil {
		t.Fatalf("AcquireLock(%s): %v", f.DBPath, err)
	}

	// The lock file exists beside the database, owner-only (FR-005), and
	// carries this process's PID as diagnostics.
	assertFileMode(t, lockPath, FilePerm)
	if pid, ok := lockHolderPID(lockPath); !ok || pid != os.Getpid() {
		t.Errorf("lock file PID = %d (found=%v), want this process's %d", pid, ok, os.Getpid())
	}
	inode := statInode(t, lockPath)

	releaseLock(t, lock)

	// Release drops the flock but never removes the file: the last holder's
	// PID remains as stale diagnostics, and the next acquisition must reuse
	// the same inode rather than unlink and recreate it (FR-005).
	if pid, ok := lockHolderPID(lockPath); !ok || pid != os.Getpid() {
		t.Errorf("lock file PID after release = %d (found=%v), want the released holder's %d to remain", pid, ok, os.Getpid())
	}
	second, err := AcquireLock(LockOptions{DB: f.DBPath})
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	releaseLock(t, second)
	if got := statInode(t, lockPath); got != inode {
		t.Errorf("lock file inode changed across release and re-acquire (%d then %d): the lock file was unlinked and recreated, which acquisition MUST NOT do", inode, got)
	}
}

func TestAcquireLock_SecondAcquisitionTimesOutAgainstLiveHolder(t *testing.T) {
	f := newFixture(t)
	// Spelled out rather than derived, mirroring full_test.go's
	// fixtureTempPath discipline.
	lockPath := filepath.Join(f.TargetDir, "slack.db.lock")
	holder, err := AcquireLock(LockOptions{DB: f.DBPath})
	if err != nil {
		t.Fatalf("AcquireLock(%s): %v", f.DBPath, err)
	}

	// assertTimeout runs one contender acquisition against the live holder
	// and asserts FR-005's timeout shape: a failure wrapping errLockTimeout
	// that names the lock file and the holding PID, leaving the holder's
	// lock and diagnostics untouched.
	assertTimeout := func(t *testing.T, timeout time.Duration) {
		t.Helper()
		_, err := AcquireLock(LockOptions{DB: f.DBPath, Timeout: timeout})
		if err == nil {
			t.Fatal("acquire against a live holder: want a timeout error, got nil")
		}
		if !errors.Is(err, errLockTimeout) {
			t.Errorf("acquire against a live holder error = %v, want it to wrap errLockTimeout", err)
		}
		if !strings.Contains(err.Error(), lockPath) {
			t.Errorf("acquire error = %q, want it to name the lock file %s", err, lockPath)
		}
		// The holder is this process, so its PID is discoverable in the
		// lock file and MUST be named (FR-005).
		if !strings.Contains(err.Error(), fmt.Sprintf("held by PID %d", os.Getpid())) {
			t.Errorf("acquire error = %q, want it to name the holding PID %d", err, os.Getpid())
		}
		// The contender wrote no diagnostics and removed nothing: only the
		// holder writes the PID, and no acquisition unlinks the lock file.
		if pid, ok := lockHolderPID(lockPath); !ok || pid != os.Getpid() {
			t.Errorf("lock file PID after the failed acquisition = %d (found=%v), want the holder's %d", pid, ok, os.Getpid())
		}
	}

	t.Run("bounded wait elapses", func(t *testing.T) {
		started := time.Now()
		assertTimeout(t, 150*time.Millisecond)
		if elapsed := time.Since(started); elapsed < 150*time.Millisecond {
			t.Errorf("contender returned after %v, before the 150ms bound elapsed", elapsed)
		}
	})

	t.Run("negative timeout is one non-blocking attempt", func(t *testing.T) {
		started := time.Now()
		assertTimeout(t, -1)
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Errorf("negative-timeout acquisition took %v, want one non-blocking attempt well under the 5s default", elapsed)
		}
	})

	// The failed contenders disturbed nothing: after the holder releases, a
	// fresh acquisition succeeds.
	releaseLock(t, holder)
	second, err := AcquireLock(LockOptions{DB: f.DBPath, Timeout: time.Second})
	if err != nil {
		t.Fatalf("acquire after the holder released: %v", err)
	}
	releaseLock(t, second)
}

func TestAcquireLock_KernelReleasesLockAfterHolderDeath(t *testing.T) {
	if testing.Short() {
		t.Skip("spawning the holder helper process is slow (TC-011)")
	}
	f := newFixture(t)
	// Spelled out rather than derived, mirroring full_test.go's
	// fixtureTempPath discipline.
	lockPath := filepath.Join(f.TargetDir, "slack.db.lock")

	// The helper is this test binary re-exec'd with only the helper test
	// selected: it acquires the lock through the production AcquireLock and
	// exits holding it — never calling Release — so only the kernel's
	// process-death release can free the lock.
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHolderHelper$")
	cmd.Env = append(os.Environ(), lockHolderDBEnvVar+"="+f.DBPath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("holder helper stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start holder helper: %v", err)
	}
	var signal string
	if _, err := fmt.Fscanln(stdout, &signal); err != nil {
		t.Fatalf("holder helper never signaled acquisition (wait: %v): %v", cmd.Wait(), err)
	}
	if signal != "acquired" {
		t.Fatalf("holder helper signaled %q, want %q", signal, "acquired")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("holder helper exit: %v", err)
	}

	// The dead holder's PID remains in the lock file it created: the next
	// acquisition must proceed on that same file, not remove it (FR-005's
	// crashed-holder scenario).
	if pid, ok := lockHolderPID(lockPath); !ok || pid != cmd.Process.Pid {
		t.Fatalf("lock file after holder death holds PID %d (found=%v), want the dead holder's %d", pid, ok, cmd.Process.Pid)
	}

	started := time.Now()
	lock, err := AcquireLock(LockOptions{DB: f.DBPath})
	if err != nil {
		t.Fatalf("acquire after the holder died: %v (the kernel must have released the dead holder's flock)", err)
	}
	defer releaseLock(t, lock)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("acquire after the holder died took %v, want it immediate — the kernel released the flock on process death", elapsed)
	}
	// The new holder's PID replaced the dead one's in the same file.
	if pid, ok := lockHolderPID(lockPath); !ok || pid != os.Getpid() {
		t.Errorf("lock file PID after re-acquiring = %d (found=%v), want this process's %d", pid, ok, os.Getpid())
	}
}

// TestLockHolderHelper is not a test: it is the re-exec'd helper of
// TestAcquireLock_KernelReleasesLockAfterHolderDeath, selected through
// -test.run and activated by lockHolderDBEnvVar. It acquires the build lock
// of the database path the variable names — through the production
// AcquireLock, so the file it creates and the PID it writes are the real
// holder's — signals acquisition on stdout, and exits immediately without
// releasing: the parent's subsequent acquisition succeeds only if the kernel
// dropped the flock when this process died (build-trigger FR-005). When the
// variable is unset the helper was run as an ordinary test and returns
// without doing anything.
func TestLockHolderHelper(t *testing.T) {
	db := os.Getenv(lockHolderDBEnvVar)
	if db == "" {
		return
	}
	// The held lock is deliberately dropped on the floor: this process exits
	// holding it, never releasing, which is the death scenario the parent
	// asserts the kernel recovers from.
	if _, err := AcquireLock(LockOptions{DB: db}); err != nil {
		fmt.Fprintf(os.Stderr, "holder helper: %v\n", err)
		os.Exit(1)
	}
	// Exit holding the lock: no Release, the descriptor simply dies with the
	// process. os.Stdout writes are unbuffered, so the parent's read observes
	// the signal before this process exits.
	fmt.Fprintln(os.Stdout, "acquired")
	os.Exit(0)
}

func TestAcquireLock_FreedLockIsAcquiredDuringWait(t *testing.T) {
	f := newFixture(t)
	holder, err := AcquireLock(LockOptions{DB: f.DBPath})
	if err != nil {
		t.Fatalf("AcquireLock(%s): %v", f.DBPath, err)
	}

	// The contender runs against a held lock with a wait far longer than the
	// hold: only the bounded retry loop — not a lucky first attempt — can
	// acquire the lock once it is freed mid-wait.
	type outcome struct {
		lock *Lock
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		lock, err := AcquireLock(LockOptions{DB: f.DBPath, Timeout: 5 * time.Second})
		done <- outcome{lock: lock, err: err}
	}()

	time.Sleep(150 * time.Millisecond)
	releaseLock(t, holder)

	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("acquire around a release: %v", out.err)
		}
		releaseLock(t, out.lock)
	case <-time.After(10 * time.Second):
		t.Fatal("acquire did not return within 10s of the holder releasing")
	}
}

func TestAcquireLock_ReadOnlyReadersAreNotBlocked(t *testing.T) {
	f := newSeededFixture(t)
	runFull(t, fullOptions(f))

	// Hold the build lock the way a build pass does, then exercise serve's
	// entire read path — store.OpenReadOnly plus a query — under it: the
	// lock is build-vs-build only, so readers MUST proceed (build-trigger
	// FR-006).
	lock, err := AcquireLock(LockOptions{DB: f.DBPath})
	if err != nil {
		t.Fatalf("AcquireLock(%s): %v", f.DBPath, err)
	}
	defer releaseLock(t, lock)

	view := openReadView(t, f.DBPath, fixtureAllowlist(f))
	// "alpha" is the plain seeded message's unique token: exactly one row,
	// whose text the assertion pins (TC-009).
	texts := searchTexts(t, view, "alpha")
	if want := []string{f.PlainText}; !slices.Equal(texts, want) {
		t.Errorf("search %q while the build lock is held = %q, want [%q]", "alpha", texts, f.PlainText)
	}
}

func TestAcquireLock_DefaultTimeoutIsFiveSeconds(t *testing.T) {
	// build-trigger FR-005 pins the default acquisition timeout at five
	// seconds; the literal here fails the contract if the constant drifts.
	if defaultLockTimeout != 5*time.Second {
		t.Errorf("defaultLockTimeout = %v, want 5s (build-trigger FR-005)", defaultLockTimeout)
	}
}

func TestAcquireLock_InvalidDatabasePathIsRejected(t *testing.T) {
	cases := []struct {
		name    string
		db      string
		wantErr string
	}{
		{name: "empty database path", db: "", wantErr: "database path is empty"},
		{name: "traversal database path", db: "../outside.db", wantErr: "escapes its base directory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lock, err := AcquireLock(LockOptions{DB: tc.db})
			if err == nil {
				releaseLock(t, lock)
				t.Fatalf("AcquireLock(%q): want error, got nil", tc.db)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("AcquireLock(%q) error = %q, want it to contain %q", tc.db, err, tc.wantErr)
			}
		})
	}
}

// TestAcquireLock_ReturnsHeldLock pins AcquireLock's results: the lock it
// returns names the lock file and holds its descriptor, and a failure to
// create the lock file returns no lock.
func TestAcquireLock_ReturnsHeldLock(t *testing.T) {
	f := newFixture(t)
	lock, err := AcquireLock(LockOptions{DB: f.DBPath})
	if err != nil {
		t.Fatalf("AcquireLock(%s): %v", f.DBPath, err)
	}
	if want := filepath.Join(f.TargetDir, "slack.db.lock"); lock.path != want {
		t.Errorf("lock path = %q, want %q", lock.path, want)
	}
	if lock.file == nil {
		t.Errorf("lock holds no descriptor")
	}
	releaseLock(t, lock)

	// A directory where the lock file belongs cannot be opened for writing.
	blocked := filepath.Join(f.TargetDir, "other.db")
	if err := os.Mkdir(blocked+".lock", 0o700); err != nil {
		t.Fatalf("create a directory at the lock path: %v", err)
	}
	lock, err = AcquireLock(LockOptions{DB: blocked})
	if err == nil || !strings.Contains(err.Error(), "open lock file") {
		t.Errorf("AcquireLock over a directory = %v, want an open error", err)
	}
	if lock != nil {
		t.Errorf("AcquireLock returned a lock with its error")
	}
}

// TestLockRenew_ReturnsWriteFailure pins Renew's error contract: nil on a
// held lock, nil on a nil or released one, and an error naming the lock when
// the liveness content cannot be written.
func TestLockRenew_ReturnsWriteFailure(t *testing.T) {
	f := newFixture(t)
	lock, err := AcquireLock(LockOptions{DB: f.DBPath})
	if err != nil {
		t.Fatalf("AcquireLock(%s): %v", f.DBPath, err)
	}
	if err := lock.Renew(); err != nil {
		t.Errorf("Renew on a held lock = %v, want nil", err)
	}
	if _, ok := lockHeartbeatNanos(lock.path); !ok {
		t.Errorf("Renew wrote no heartbeat to %s", lock.path)
	}

	// Closing the descriptor underneath the lock makes the write fail.
	if err := lock.file.Close(); err != nil {
		t.Fatalf("close the lock descriptor: %v", err)
	}
	if err := lock.Renew(); !errors.Is(err, os.ErrClosed) || !strings.Contains(err.Error(), lock.path) {
		t.Errorf("Renew on a closed descriptor = %v, want os.ErrClosed naming %s", err, lock.path)
	}

	lock.file = nil // as Release leaves it
	if err := lock.Renew(); err != nil {
		t.Errorf("Renew on a released lock = %v, want nil", err)
	}
	var none *Lock
	if err := none.Renew(); err != nil {
		t.Errorf("Renew on a nil lock = %v, want nil", err)
	}
}

// The heartbeat tests of spec 009 task T038 (FR-003): an enabled embedding
// pass renews the held build lock after every completed batch and at least
// every HeartbeatInterval while a batch is in flight; its first renewal
// failure fails soft — no further vectors, message tables intact,
// embeddingsIncomplete with the cause; and a watch iteration racing an
// incremental backfill on one data dir serializes on the lock, leaving
// message_embeddings exactly one ordered execution's state. Every test
// acquires a real Lock and wires RenewLock to its Renew the way the three
// production acquisition sites do (internal/cli's runBuildOnce, watch's
// runWatchIteration, trigger's fire), with HeartbeatInterval injected to
// milliseconds — the options struct's test seam, never a configuration
// surface.

// slowEmbedder is the heartbeat tests' slow-Ollama stand-in: it delays each
// EmbedBatch by a fixed, bounded duration before delegating to a real
// fakeEmbedder, so a batch is deterministically in flight long enough for
// the heartbeat's ticker to renew underneath it — FR-003's "at least every
// HeartbeatInterval while a batch is in flight" clause. probe, when
// non-nil, runs after the delay with the batch still in flight: the
// mid-pass sampling point a test reads the lock file from. EmbedBatch only
// ever runs with the build lock held, so the delay and probe need no
// synchronization of their own; the inner fake stays concurrency-safe
// regardless.
type slowEmbedder struct {
	inner *fakeEmbedder
	delay time.Duration
	probe func()
}

// EmbedBatch implements Embedder: sleep the fixed delay, run the probe with
// the batch still in flight, then delegate to the inner deterministic fake.
func (s *slowEmbedder) EmbedBatch(ctx context.Context, inputs []string) ([][]float32, error) {
	time.Sleep(s.delay)
	if s.probe != nil {
		s.probe()
	}
	return s.inner.EmbedBatch(ctx, inputs)
}

// minPlausibleUnixNano is the floor a parsed lock-file liveness timestamp
// must clear to count as one: Unix-nano values are ~1.8e18 in 2026, so a
// smaller parse is a torn read of the PID-plus-timestamp content — a
// renewal's Truncate(0)+WriteAt caught between the two calls — which the
// sampler retries rather than trusts.
const minPlausibleUnixNano = int64(1_000_000_000_000_000_000)

// lockHeartbeatNanos reads the liveness timestamp the lock file at path
// carries — the second line a Lock.Renew writes after the holder's PID —
// best-effort, mirroring lockHolderPID's tolerance: a file that cannot be
// read, or whose second line is not one plausible integer, reports no
// timestamp. Acquisition writes the PID line alone, so a reported timestamp
// is always a renewal's: the observable a heartbeat leaves behind.
func lockHeartbeatNanos(path string) (int64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 {
		return 0, false
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(lines[1]), 10, 64)
	if err != nil || ts < minPlausibleUnixNano {
		return 0, false
	}
	return ts, true
}

// waitForLockHeartbeatNanos samples the lock file until a renewal's
// liveness timestamp is readable, bounded by a fixed retry budget: a
// renewal rewrites the file as Truncate(0) plus WriteAt, so a sample can
// land in the microscopic gap between them and read an empty file — the
// retry, not the caller, absorbs that. The heartbeat intervals under test
// are milliseconds, so the budget dwarfs one interval while staying far
// from anything a test would wait on. Failing the test when the budget
// elapses is the point: a pass under a wired heartbeat that never renewed
// is exactly the failure FR-003 forbids.
func waitForLockHeartbeatNanos(t *testing.T, path string) int64 {
	t.Helper()
	const (
		attempts = 50
		step     = 5 * time.Millisecond
	)
	for i := 0; i < attempts; i++ {
		if ts, ok := lockHeartbeatNanos(path); ok {
			return ts
		}
		time.Sleep(step)
	}
	t.Fatalf("lock file %s: no readable heartbeat timestamp after %d×%v; the embedding pass renewed nothing", path, attempts, step)
	return 0
}

// TestLockRenew_HeartbeatAdvancesLockFileThroughSlowEmbeddingPass pins
// FR-003's liveness half: a full rebuild whose embedder is slow — batches in
// flight far longer than the injected heartbeat interval — completes with
// embeddings COMPLETE, lands every vector, and leaves the lock file's
// heartbeat timestamp advanced during the pass. The timestamp is sampled
// from inside the first in-flight batch, where no per-completed-batch beat
// has run yet (EmbedMessages checks before issuing and beats only after a
// batch commits), so what the sample observes is the ticker's in-flight
// renewal; the file is read again after the pass for the final state. The
// lock is acquired and RenewLock wired exactly as internal/cli's
// runBuildOnce does, the production one-shot path.
func TestLockRenew_HeartbeatAdvancesLockFileThroughSlowEmbeddingPass(t *testing.T) {
	f := newSeededFixture(t)
	// Spelled out rather than derived, mirroring the acquisition tests'
	// fixtureTempPath discipline.
	lockPath := filepath.Join(f.TargetDir, "slack.db.lock")

	lock, err := AcquireLock(LockOptions{DB: f.DBPath})
	if err != nil {
		t.Fatalf("AcquireLock(%s): %v", f.DBPath, err)
	}
	defer releaseLock(t, lock)

	started := time.Now()
	// The probe records the first timestamp readable while the FIRST batch
	// is in flight — before any per-batch beat — so only the ticker can
	// have written it. Later batches' probes no-op.
	var midPassTS int64
	slow := &slowEmbedder{
		inner: newFakeEmbedder(fakeEmbedDims),
		delay: 60 * time.Millisecond,
		probe: func() {
			if midPassTS == 0 {
				midPassTS = waitForLockHeartbeatNanos(t, lockPath)
			}
		},
	}
	result := fullBuildWithEmbeddings(t, f, &EmbeddingsOptions{
		Embedder:   slow,
		Model:      fakeEmbedModel,
		Dimensions: fakeEmbedDims,
		// BatchSize 4 over the 6 live messages fixes the batch plan — one
		// in-loop batch of 4, then the trailing flush of 2 — so the pass
		// beats twice and the ticker covers both in-flight windows.
		BatchSize: 4,
		// The production wiring's shape: the held lock's own Renew is the
		// heartbeat.
		RenewLock: lock.Renew,
		// TEST SEAM: 10ms of heartbeat against 60ms batches — six ticker
		// windows per in-flight batch, never a real 30s wait.
		HeartbeatInterval: 10 * time.Millisecond,
	})

	// The pass completed under the heartbeat: every message embedded,
	// nothing incomplete — a slow embedder degrades nothing while the
	// heart keeps beating.
	if result.Embeddings == nil {
		t.Fatalf("embedding pass: no result for an enabled pass")
	}
	if result.Embeddings.Embedded != 6 {
		t.Errorf("embedded = %d, want 6 (the seeded live messages)", result.Embeddings.Embedded)
	}
	if result.Embeddings.Incomplete {
		t.Errorf("incomplete = true under a healthy heartbeat (error %q)", result.Embeddings.Error)
	}
	if calls, texts := slow.inner.stats(); calls != 2 || texts != 6 {
		t.Errorf("embed budget under the heartbeat: %d calls, %d texts, want 2 calls and 6 texts (the pass ran to completion)", calls, texts)
	}

	// The heartbeat renewed during the pass — observed from inside the
	// first in-flight batch, where only the ticker writes — and the
	// timestamp left behind is this pass's, not a stale predecessor's
	// (acquisition writes the PID line alone).
	if midPassTS < started.UnixNano() {
		t.Errorf("mid-pass heartbeat timestamp = %d, want at least the pass start %d (the ticker renewed while the first batch was in flight)", midPassTS, started.UnixNano())
	}
	finalTS, ok := lockHeartbeatNanos(lockPath)
	if !ok {
		t.Fatal("lock file carries no heartbeat timestamp after the pass: the holder renewed nothing")
	}
	if finalTS < started.UnixNano() {
		t.Errorf("final heartbeat timestamp = %d, want at least the pass start %d", finalTS, started.UnixNano())
	}
	// Renewal rewrites liveness content, never identity: the holder's PID
	// survives every beat (FR-005's diagnostics).
	if pid, found := lockHolderPID(lockPath); !found || pid != os.Getpid() {
		t.Errorf("lock file PID after the pass = %d (found=%v), want this process's %d", pid, found, os.Getpid())
	}

	// Vectors landed and the sidecar records a complete pass.
	st, emb := openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 6 {
		t.Errorf("stored vectors = %d, want 6", got)
	}
	assertVectorMatches(t, emb, dayRowID(t, st, f.ConvA, f.DayOne, f.PlainTS), f.PlainText)
	state := readSidecar(t, f)
	if state.EmbeddingsIncomplete {
		t.Errorf("sidecar embeddings incomplete = true, want false (error %q)", state.EmbeddingsError)
	}
	if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims {
		t.Errorf("sidecar embeddings group = (%q, %d), want (%q, %d)", state.EmbeddingsModel, state.EmbeddingsDimensions, fakeEmbedModel, fakeEmbedDims)
	}
}

// TestLockRenew_FirstFailureFailsSoftAsEmbeddingsIncomplete pins FR-003's
// fail-soft half: the first renewal failure — the pass can no longer prove
// it holds the lock — stops the embedding pass from issuing further
// batches, writes no further vectors, leaves the message tables exactly a
// healthy build's, and marks the sidecar's embeddings group incomplete with
// a cause naming the renewal and the lock. The build itself succeeds —
// graceful degradation is FR-006's exit-0 discipline, pinned here by
// fullBuildWithEmbeddingsWarn failing the test on any build error, the same
// assertion TestFullEmbeddings_OllamaDownDegradesGracefully rests on. The
// failure is injected through RenewLock after a chosen number of successful
// real renewals, with Lock.Renew's own error shape ("renew build lock
// <path>: <cause>"), and HeartbeatInterval is set to an hour so the ticker
// never beats: the renewal sequence is then exactly the per-completed-batch
// beats, whose count the batch plan fixes, making the injection point — and
// the embed budget — deterministic.
func TestLockRenew_FirstFailureFailsSoftAsEmbeddingsIncomplete(t *testing.T) {
	cases := []struct {
		name string
		// succeedFirstN is the number of renewals that run the real
		// Lock.Renew before the injected failure takes over.
		succeedFirstN int
		// wantRenewals pins the total renewal attempts: with the ticker
		// silent, only the per-completed-batch beats call RenewLock.
		wantRenewals int
		// wantCalls and wantTexts pin the embed budget — no embed call
		// may follow the failing renewal.
		wantCalls int
		wantTexts int
		// wantEmbedded and wantVectors pin how much of the pass landed.
		wantEmbedded int
		wantVectors  int
		// wantTrailingVectors: whether the trailing batch's two messages
		// (golf, hotel) carry vectors afterward.
		wantTrailingVectors bool
		// wantTimestampLine: whether the lock file carries a renewal's
		// liveness timestamp — only a successful real renewal writes one.
		wantTimestampLine bool
	}{
		{
			// The first beat — immediately after the in-loop batch of 4
			// commits — fails: the trailing flush of 2 never issues.
			name:                "failure on the first beat stops the pass mid-stream",
			succeedFirstN:       0,
			wantRenewals:        1,
			wantCalls:           1,
			wantTexts:           4,
			wantEmbedded:        4,
			wantVectors:         4,
			wantTrailingVectors: false,
			wantTimestampLine:   false,
		},
		{
			// The first beat renews for real; the trailing batch embeds and
			// commits; its beat — the pass's last — fails, and finished work
			// is still marked incomplete with the cause.
			name:                "failure on the final beat marks finished work incomplete",
			succeedFirstN:       1,
			wantRenewals:        2,
			wantCalls:           2,
			wantTexts:           6,
			wantEmbedded:        6,
			wantVectors:         6,
			wantTrailingVectors: true,
			wantTimestampLine:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSeededFixture(t)
			// Spelled out rather than derived, mirroring the acquisition
			// tests' fixtureTempPath discipline.
			lockPath := filepath.Join(f.TargetDir, "slack.db.lock")

			lock, err := AcquireLock(LockOptions{DB: f.DBPath})
			if err != nil {
				t.Fatalf("AcquireLock(%s): %v", f.DBPath, err)
			}
			defer releaseLock(t, lock)

			// The injected failure carries Lock.Renew's own wrapping —
			// "renew build lock <path>: <cause>" — so the recorded cause
			// names the renewal and the lock exactly as a real
			// truncate/write failure would.
			cause := fmt.Errorf("renew build lock %s: %w", lockPath, errors.New("simulated renewal failure (test injection)"))
			var mu sync.Mutex
			renewals := 0
			fake := newFakeEmbedder(fakeEmbedDims)
			embOpts := &EmbeddingsOptions{
				Embedder:   fake,
				Model:      fakeEmbedModel,
				Dimensions: fakeEmbedDims,
				BatchSize:  4,
				RenewLock: func() error {
					mu.Lock()
					defer mu.Unlock()
					renewals++
					if renewals > tc.succeedFirstN {
						return cause
					}
					return lock.Renew()
				},
				// An hour keeps the ticker silent for the millisecond
				// pass: the beats are then only the per-completed-batch
				// ones, whose count the batch plan fixes.
				HeartbeatInterval: time.Hour,
			}

			var warn bytes.Buffer
			result := fullBuildWithEmbeddingsWarn(t, f, embOpts, &warn)

			if result.Embeddings == nil {
				t.Fatalf("embedding pass: no result for an enabled pass")
			}
			if result.Embeddings.Embedded != tc.wantEmbedded {
				t.Errorf("embedded = %d, want %d", result.Embeddings.Embedded, tc.wantEmbedded)
			}
			if !result.Embeddings.Incomplete {
				t.Error("incomplete = false, want true (the pass's first renewal failure)")
			}
			for _, want := range []string{"renew build lock", lockPath, "simulated renewal failure"} {
				if !strings.Contains(result.Embeddings.Error, want) {
					t.Errorf("recorded cause = %q, want it to name %q", result.Embeddings.Error, want)
				}
			}
			mu.Lock()
			gotRenewals := renewals
			mu.Unlock()
			if gotRenewals != tc.wantRenewals {
				t.Errorf("renewal attempts = %d, want %d (only the per-completed-batch beats)", gotRenewals, tc.wantRenewals)
			}
			if calls, texts := fake.stats(); calls != tc.wantCalls || texts != tc.wantTexts {
				t.Errorf("embed budget after the renewal failure: %d calls, %d texts, want %d and %d (no embed call may follow the failure)", calls, texts, tc.wantCalls, tc.wantTexts)
			}

			// The lock file tells the same story: only a successful real
			// renewal leaves a timestamp, and the holder's PID survives
			// every path (the failed calls are injected before Renew).
			_, hasTS := lockHeartbeatNanos(lockPath)
			if hasTS != tc.wantTimestampLine {
				t.Errorf("lock file heartbeat timestamp present = %v, want %v", hasTS, tc.wantTimestampLine)
			}
			if pid, found := lockHolderPID(lockPath); !found || pid != os.Getpid() {
				t.Errorf("lock file PID = %d (found=%v), want this process's %d", pid, found, os.Getpid())
			}

			// FR-003's fail-soft rule: the non-embedding tables are
			// exactly a healthy build's.
			assertSeededMessagesIntact(t, f)

			// The degradation warning names the renewal failure; FR-006's
			// no-content rule keeps it content-free.
			warning := warn.String()
			if !strings.Contains(warning, "build lock renewal failed") {
				t.Errorf("warning %q does not name the build lock renewal failure", warning)
			}
			if !strings.Contains(warning, "simulated renewal failure") {
				t.Errorf("warning %q does not carry the content-free cause", warning)
			}

			// The in-loop batch's four messages always carry their vectors;
			// the trailing pair only when their batch issued.
			st, emb := openBuiltEmbeddings(t, f)
			if got := embeddingsCount(t, emb); got != tc.wantVectors {
				t.Errorf("stored vectors = %d, want %d", got, tc.wantVectors)
			}
			for _, seeded := range []struct{ conversation, day, ts, text string }{
				{f.ConvA, f.DayOne, f.PlainTS, f.PlainText},
				{f.ConvA, f.DayOne, f.EditedTS, f.EditedFinalText},
				{f.ConvA, f.DayTwo, f.ParentTS, f.ParentText},
				{f.ConvA, f.DayTwo, f.ReplyTS, f.ReplyText},
			} {
				assertVectorMatches(t, emb, dayRowID(t, st, seeded.conversation, seeded.day, seeded.ts), seeded.text)
			}
			for _, trailing := range []struct{ conversation, day, ts, text string }{
				{f.ConvB, f.DayTwo, f.ConvBTS, f.ConvBText},
				{f.ConvC, f.DayThree, f.ConvCTS, f.ConvCText},
			} {
				id := dayRowID(t, st, trailing.conversation, trailing.day, trailing.ts)
				if tc.wantTrailingVectors {
					assertVectorMatches(t, emb, id, trailing.text)
				} else {
					assertVectorAbsent(t, emb, id, "the never-issued trailing batch's message")
				}
			}

			// The sidecar's embeddings group carries the incomplete stamp
			// and the cause, alongside the model and dimensions the next
			// build's backfill needs.
			state := readSidecar(t, f)
			if !state.EmbeddingsIncomplete {
				t.Error("sidecar embeddings incomplete = false, want true")
			}
			if !strings.Contains(state.EmbeddingsError, "renew build lock") || !strings.Contains(state.EmbeddingsError, lockPath) {
				t.Errorf("sidecar embeddings error = %q, want it to name the renewal of %s", state.EmbeddingsError, lockPath)
			}
			if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims {
				t.Errorf("sidecar embeddings group = (%q, %d), want (%q, %d)", state.EmbeddingsModel, state.EmbeddingsDimensions, fakeEmbedModel, fakeEmbedDims)
			}
			if state.EmbeddingsUpdatedAt == nil {
				t.Error("sidecar embeddings updated_at is nil, want the degraded pass's stamp")
			}
		})
	}
}

// TestLockRenew_ConcurrentBackfillAndWatchSerializeWithoutCorruption pins
// the spec's watch-plus-backfill edge case: two build iterations racing on
// one data dir — one goroutine running an incremental backfill exactly as
// the CLI's one-shot path wires it (acquire, RenewLock-wired build,
// release), the other running watch's own runWatchIteration — serialize on
// the build lock while the holder's heartbeat renews underneath the
// contender's bounded wait. After both settle, message_embeddings is
// exactly the state one ordered execution would have produced: one vector
// per live message, none for the tombstone, no partial or duplicate
// vectors, and a coherent complete sidecar. The slow embedder holds the
// winner's lock long enough for the loser to be genuinely waiting on it;
// whichever iteration loses the race sees the winner's sidecar and embeds
// nothing, so the outcome is deterministic even though the interleaving is
// not.
func TestLockRenew_ConcurrentBackfillAndWatchSerializeWithoutCorruption(t *testing.T) {
	f := newSeededFixture(t)
	// The seeded baseline: a complete full build with embeddings, so the
	// race below is over one grown day file's backfill, not a cold start.
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(newFakeEmbedder(fakeEmbedDims)))

	// The grown day file (US4 scenario 1's shape): one new message appended
	// to DayTwo's ConvA file, so the winning iteration embeds exactly it.
	const (
		grownTS        = "1796126400.000600"
		grownText      = "kilo: grown onto the second day"
		grownCollected = "2026-12-01T12:00:30Z"
	)
	record := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             grownTS,
		User:           f.UserBob,
		Text:           grownText,
		CollectedAt:    grownCollected,
	})
	if err := f.Append(record); err != nil {
		t.Fatalf("append the grown message: %v", err)
	}

	// Both iterations run under one shared options value — the discipline
	// runWatchIteration enforces with its per-iteration copy — over one
	// slow embedder whose delay holds the lock long enough for the
	// contender to be genuinely inside its bounded wait.
	slow := &slowEmbedder{inner: newFakeEmbedder(fakeEmbedDims), delay: 40 * time.Millisecond}
	base := &EmbeddingsOptions{
		Embedder:   slow,
		Model:      fakeEmbedModel,
		Dimensions: fakeEmbedDims,
		BatchSize:  4,
		// The holder renews while the contender waits, exactly the
		// overlap FR-003's heartbeat exists for.
		HeartbeatInterval: 10 * time.Millisecond,
	}
	const lockWait = 5 * time.Second

	type outcome struct {
		label  string
		result *IncrementalResult
		err    error
	}
	outcomes := make(chan outcome, 2)

	// The watch side runs the production iteration itself: acquire, copy
	// the shared options with RenewLock wired to this iteration's lock,
	// build, release.
	go func() {
		err := runWatchIteration(WatchOptions{
			RawRoot:    f.RawRoot,
			DB:         f.DBPath,
			LockWait:   lockWait,
			Embeddings: base,
		}, Incremental, io.Discard, &watchIteration{})
		outcomes <- outcome{label: "watch iteration", err: err}
	}()
	// The backfill side mirrors internal/cli's runBuildOnce wiring.
	go func() {
		lock, err := AcquireLock(LockOptions{DB: f.DBPath, Timeout: lockWait})
		if err != nil {
			outcomes <- outcome{label: "backfill build", err: fmt.Errorf("acquire build lock: %w", err)}
			return
		}
		iterEmb := *base // per-iteration copy; the shared value is never mutated
		iterEmb.RenewLock = lock.Renew
		result, err := Incremental(IncrementalOptions{
			RawRoot:    f.RawRoot,
			DB:         f.DBPath,
			LockWait:   lockWait,
			Warn:       io.Discard,
			Embeddings: &iterEmb,
		})
		if relErr := lock.Release(); relErr != nil && err == nil {
			err = fmt.Errorf("release build lock: %w", relErr)
		}
		outcomes <- outcome{label: "backfill build", result: result, err: err}
	}()

	var backfill *IncrementalResult
	for i := 0; i < 2; i++ {
		select {
		case out := <-outcomes:
			if out.err != nil {
				t.Fatalf("%s: %v", out.label, out.err)
			}
			if out.result != nil {
				backfill = out.result
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the racing iterations did not both settle within 30s")
		}
	}

	// The backfill iteration's own outcome is clean on either side of the
	// race: the winner ran a pass over the grown message, and the loser's
	// no-change build runs no pass at all — a nil Embeddings result is the
	// unchanged tree's designed shape (the NoChangeMakesZeroEmbedCalls test
	// pins it), not an omission.
	if backfill == nil {
		t.Fatal("backfill build returned no result")
	}
	if backfill.Fallback {
		t.Error("backfill build fell back to a full rebuild, want the incremental path over a valid sidecar")
	}
	if backfill.Embeddings != nil && backfill.Embeddings.Incomplete {
		t.Errorf("backfill build incomplete = true (error %q), want a complete pass on either side of the race", backfill.Embeddings.Error)
	}

	// Exactly one embed of the grown message across both iterations: the
	// loser's no-change pass embeds nothing, and nothing embeds twice —
	// the no-duplicate guarantee the store's id upsert would otherwise
	// hide.
	if calls, texts := slow.inner.stats(); calls != 1 || texts != 1 {
		t.Errorf("embed budget across the race: %d calls, %d texts, want 1 and 1 (the grown message exactly once, the loser's pass nothing)", calls, texts)
	}

	// message_embeddings is exactly the consistent state: one vector per
	// live row — the six seeded live messages plus the grown one — none
	// for the tombstone, every vector the deterministic fake's own.
	st, emb := openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 7 {
		t.Errorf("stored vectors = %d, want 7 (6 seeded live + the grown message, no partial or duplicate rows)", got)
	}
	rows, live := 0, 0
	for _, bucket := range fixtureDayBuckets(t, f) {
		dayRows, err := st.MessagesInDay(bucket[0], bucket[1])
		if err != nil {
			t.Fatalf("messages in day %s/%s: %v", bucket[0], bucket[1], err)
		}
		for _, row := range dayRows {
			rows++
			if row.Deleted {
				assertVectorAbsent(t, emb, idOfRow(row), "the tombstoned row")
				continue
			}
			live++
			assertVectorMatches(t, emb, idOfRow(row), row.Text)
		}
	}
	if rows != 8 || live != 7 {
		t.Errorf("message tables after the race: %d rows, %d live, want 8 rows and 7 live", rows, live)
	}

	// The sidecar the last iteration left is coherent: every day file
	// fingerprinted — the grown one re-fingerprinted — and the embeddings
	// group complete.
	state := readSidecar(t, f)
	if len(state.Files) != len(f.DayFiles) {
		t.Errorf("sidecar fingerprints = %d entries, want %d (every day file, the grown one re-fingerprinted)", len(state.Files), len(f.DayFiles))
	}
	if state.EmbeddingsIncomplete {
		t.Errorf("sidecar embeddings incomplete = true (error %q)", state.EmbeddingsError)
	}
	if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims {
		t.Errorf("sidecar embeddings group = (%q, %d), want (%q, %d)", state.EmbeddingsModel, state.EmbeddingsDimensions, fakeEmbedModel, fakeEmbedDims)
	}
}
