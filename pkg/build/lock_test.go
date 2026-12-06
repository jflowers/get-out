package build

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
