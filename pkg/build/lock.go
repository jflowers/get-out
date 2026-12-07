package build

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Build-lock constants (SC-012: named domain values rather than raw
// literals). The build lock is the exclusive half of the archive's
// file-level locking protocol: the walker's shared day-file locks (walk.go)
// serialize builds against in-flight ingest appends, while this lock
// serializes build passes against each other (build-trigger FR-005).
const (
	// lockSuffix is the filename suffix of the build lock file, appended to
	// the target database's base name: <db>.lock — slack.db.lock for the
	// canonical target. Like the SQLite sidecar suffixes, it is part of the
	// base filename, never a path element, so it cannot introduce traversal
	// (SC-003).
	lockSuffix = ".lock"

	// defaultLockTimeout bounds how long AcquireLock retries a contended
	// lock before failing when LockOptions.Timeout is unset
	// (build-trigger FR-005: five seconds, to be configurable as
	// build.lockTimeout through the CLI wiring of a later task).
	defaultLockTimeout = 5 * time.Second

	// lockRetryInterval paces the bounded retry loop between non-blocking
	// exclusive-lock attempts. It mirrors the walker's
	// dayFileLockRetryInterval so both halves of the locking protocol retry
	// on one rhythm; the constant stays file-local because the two concerns
	// live in their own files.
	lockRetryInterval = 10 * time.Millisecond

	// defaultHeartbeatInterval is how long a heartbeat-renewing holder may
	// go between lock renewals (009 FR-003: the lock MUST be renewed at
	// least every 30 seconds while an embedding batch is in flight). It
	// pairs with pkg/config's MinEmbeddingsBuildLockTimeout floor —
	// build.lockTimeout MUST be at least twice this interval when
	// embeddings are enabled — which that package hardcodes because it
	// cannot import this one; changing this constant means changing that
	// floor in lockstep.
	defaultHeartbeatInterval = 30 * time.Second
)

// errLockTimeout reports that the build lock could not be acquired before
// the bounded wait elapsed. It is an immutable sentinel, not mutable package
// state (CS-007 governs the latter), mirroring walk.go's
// errDayFileLockWaitElapsed: AcquireLock's timeout error wraps it, so the
// in-package callers of later tasks — the watch loop and the debounced hook,
// which must log a warning and continue rather than fail — can distinguish
// bounded lock contention from a structural lock failure through errors.Is.
var errLockTimeout = errors.New("build lock wait elapsed")

// LockOptions configures AcquireLock (AP-001).
type LockOptions struct {
	// DB is the target database path whose build lock is acquired: the lock
	// file is <db>.lock — the target's base name plus lockSuffix, beside the
	// database — so every build mode targeting the same database contends on
	// the same lock file (build-trigger FR-005). It MUST be a
	// caller-validated path — the canonical traversal guard of
	// build-full-rebuild FR-006 lives in ResolvePaths and the CLI — but
	// AcquireLock still cleans it and rejects a ".."-surviving form before
	// touching the filesystem, exactly as Full does.
	DB string

	// Timeout bounds how long AcquireLock retries the non-blocking
	// exclusive-lock attempt before failing (build-trigger FR-005). Zero —
	// the zero value — selects the default of five seconds; a negative value
	// is clamped to zero, degrading to one non-blocking attempt with an
	// immediate timeout decision. Mirrors WalkOptions.LockWait.
	Timeout time.Duration
}

// Lock is one held build lock: the exclusive advisory lock at <db>.lock that
// serializes build passes against each other. It is acquired through
// AcquireLock and released through Release, which closes the lock file
// descriptor — the close(2) that drops the flock — so the kernel also
// releases it automatically when the holder process dies: a crashed build
// never blocks the next one (build-trigger FR-005). A Lock MUST NOT be
// copied after acquisition; share it by pointer. Release is idempotent but,
// like Store.Close, not synchronized for concurrent callers — a build
// releases its lock once. Renew — the heartbeat rewrite of 009 FR-003 — is
// the one concurrent-safe method: its racing callers (the embedding pass's
// ticker goroutine and its per-batch beats) serialize on the struct's
// mutex.
type Lock struct {
	// mu serializes Renew's liveness rewrite across the heartbeat's racing
	// callers — the embedding pass renews the same held lock from its
	// batch loop and from the heartbeat's ticker goroutine (009 FR-003).
	// Release takes no share: it runs once per holder, after every
	// renewal caller has been joined (the embedding pass stops its
	// heartbeat before returning), and its own contract already disclaims
	// concurrent callers. The mutex also makes Lock non-copyable, which
	// the share-by-pointer rule below already required.
	mu sync.Mutex

	// file is the open lock-file descriptor. Its open file description holds
	// the flock, so closing it drops the lock and process death drops it
	// too. nil after Release.
	file *os.File

	// path is the lock file's path, carried so Release and Renew can name
	// the lock they failed to act on.
	path string
}

// AcquireLock acquires the exclusive build lock at <db>.lock — the target
// database path of LockOptions.DB with lockSuffix appended — and returns the
// held lock (build-trigger FR-005). Every build pass — full, incremental,
// hook-triggered, or watch-iterated — MUST hold this lock across its
// writes. The lock is build-vs-build only: read-only opens of the database
// (store.OpenReadOnly) never acquire it and are never blocked by it.
//
// Mutual exclusion relies solely on the kernel primitive: flock(2) LOCK_EX,
// acquired non-blocking and retried on a bounded loop — every 10ms until
// Timeout (five seconds by default) elapses, with contention (EWOULDBLOCK)
// and interruption (EINTR) the two retryable outcomes, mirroring the
// walker's shared day-file lock. The kernel releases the lock on close and
// when the holder process dies, so AcquireLock never unlinks the lock file
// to acquire it: a lock left behind by a crashed process is acquired
// immediately, with the file intact.
//
// The lock file is created 0600 (FilePerm) — owner-only, like every
// build-owned file — beside the database, whose parent directory is created
// owner-only when absent (DirPerm through EnsureParentDir), because the lock
// is acquired before any other write of a build, including the first
// build's directory creation. Once the flock is granted the holder writes
// its PID into the file as timeout diagnostics only: the PID is never
// consulted to decide acquisition — the kernel lock is the only arbiter —
// but a contender that times out reads it best-effort and names it in the
// returned error.
//
// On timeout AcquireLock returns an error wrapping errLockTimeout that names
// the lock file, the elapsed wait, and the holding PID when discoverable. On
// any other failure — an unopenable lock file, a filesystem error, a PID
// write that cannot complete — it returns the structural error wrapped with
// the lock path. A failed acquisition closes its descriptor, holding
// nothing.
func AcquireLock(opts LockOptions) (*Lock, error) {
	if opts.DB == "" {
		return nil, errors.New("build lock: database path is empty")
	}
	db := filepath.Clean(opts.DB)
	if hasTraversalSegment(db) {
		return nil, fmt.Errorf("build lock: database path %q escapes its base directory", opts.DB)
	}
	// The zero value must carry FR-005's default bounded wait, so an unset
	// Timeout becomes five seconds; a negative value is clamped to a single
	// non-blocking attempt rather than silently re-reading the default —
	// the resolution Walk applies to LockWait.
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultLockTimeout
	} else if timeout < 0 {
		timeout = 0
	}
	// The lock is acquired before any other write of a build, so the parent
	// directory — the database's own — must exist first; DirPerm keeps it
	// owner-only like everything the build creates.
	if err := EnsureParentDir(db); err != nil {
		return nil, fmt.Errorf("build lock: %w", err)
	}
	lockPath := buildLockPath(db)
	file, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, FilePerm)
	if err != nil {
		return nil, fmt.Errorf("build lock: open lock file %s: %w", lockPath, err)
	}
	if err := flockExclusive(file, timeout); err != nil {
		// Nothing is held — the flock was never granted — and a read-write
		// descriptor's close has no failure mode the caller could act on
		// once the acquisition has already failed, so the close error is
		// discarded and the failure cause is returned alone.
		_ = file.Close()
		if errors.Is(err, errLockTimeout) {
			return nil, lockWaitElapsed(lockPath, timeout)
		}
		return nil, fmt.Errorf("build lock: %w", err)
	}
	if err := writeHolderPID(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("build lock: %w", err)
	}
	return &Lock{file: file, path: lockPath}, nil
}

// Release releases the lock: it closes the lock file descriptor, which drops
// the flock — the close(2) release path FR-005 names — and leaves the lock
// file on disk with the holder's PID as stale diagnostics for the next
// holder to overwrite. The lock file is never unlinked on release: the next
// acquisition, and a contender already inside its bounded retry, acquire the
// same inode the released flock was held on. Release is idempotent — a
// second call is a no-op.
func (l *Lock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	if err := file.Close(); err != nil {
		return fmt.Errorf("release build lock %s: %w", l.path, err)
	}
	return nil
}

// Renew renews the lock: it rewrites the lock file's liveness content —
// the holder's PID plus a current Unix-nano timestamp line — leaving the
// flock untouched. Renewal is the FR-003 heartbeat an enabled embedding
// pass performs after every completed batch and at least every
// defaultHeartbeatInterval while a batch is in flight, so a holder
// grinding through a slow embedder is provably alive and its lock file
// never goes stale past the lockTimeout a contending build waits. The
// rewrite is Truncate(0) plus WriteAt at offset zero on the held
// descriptor, exactly how acquisition writes the PID: only the flock
// holder ever writes this file, so the sequence needs no stronger
// atomicity, and the struct's mutex serializes it against the heartbeat's
// other caller (the ticker goroutine races the batch-completion beats).
// Like Release, Renew is a no-op returning nil on a nil or released Lock:
// the kernel dropped the lock with the descriptor, so there is no
// liveness left to prove. Errors are wrapped with the lock path.
func (l *Lock) Renew() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	file := l.file
	if file == nil {
		return nil
	}
	content := strconv.Itoa(os.Getpid()) + "\n" +
		strconv.FormatInt(time.Now().UnixNano(), 10) + "\n"
	if err := file.Truncate(0); err != nil {
		return fmt.Errorf("renew build lock %s: truncate lock file: %w", l.path, err)
	}
	if _, err := file.WriteAt([]byte(content), 0); err != nil {
		return fmt.Errorf("renew build lock %s: write liveness content: %w", l.path, err)
	}
	return nil
}

// flockExclusive acquires an exclusive flock(2) lock on the open lock file,
// retrying non-blocking attempts until the lock is granted or wait elapses.
// It returns errLockTimeout when the wait elapses — AcquireLock renders the
// caller-facing timeout error from it — and wraps any other failure;
// contention (EWOULDBLOCK) and interruption (EINTR) are the two retryable
// outcomes, exactly as the walker's shared day-file lock classifies them. A
// wait of zero performs a single attempt: the deadline has already passed.
func flockExclusive(file *os.File, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("flock exclusive non-blocking: %w", err)
		}
		if !time.Now().Before(deadline) {
			return errLockTimeout
		}
		time.Sleep(lockRetryInterval)
	}
}

// lockWaitElapsed renders the bounded-timeout error of a failed acquisition
// of the lock file at path after waiting wait: it names the lock file and,
// best-effort, the holding PID read from the file — the diagnostics the
// holder wrote on acquisition — wrapping errLockTimeout so callers route on
// the timeout through errors.Is. A PID that cannot be read or parsed is
// omitted, never guessed: the kernel lock, not the file's content, decides
// acquisition (build-trigger FR-005).
func lockWaitElapsed(path string, wait time.Duration) error {
	if pid, ok := lockHolderPID(path); ok {
		return fmt.Errorf("acquire build lock %s: waited %s, held by PID %d: %w",
			path, wait, pid, errLockTimeout)
	}
	return fmt.Errorf("acquire build lock %s: waited %s: %w", path, wait, errLockTimeout)
}

// writeHolderPID records this process's PID in the freshly acquired lock
// file — the diagnostics FR-005 requires the holder to write. Truncating
// clears the previous holder's stale PID, and WriteAt pins the offset at
// zero explicitly, leaving no dependence on the descriptor's cursor. The
// PID is the file's only content, and it is never used to decide
// acquisition.
func writeHolderPID(file *os.File) error {
	if err := file.Truncate(0); err != nil {
		return fmt.Errorf("truncate lock file: %w", err)
	}
	if _, err := file.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		return fmt.Errorf("write holder PID: %w", err)
	}
	return nil
}

// lockHolderPID reads the PID the current holder wrote into the lock file
// at path, best-effort: a file that cannot be read, or a first line that
// is not one positive integer after trimming whitespace, reports no PID
// rather than an error, because the value is timeout diagnostics, never an
// acquisition input (build-trigger FR-005). The PID is the file's first
// line — acquisition writes it alone, and a heartbeat renewal (009 FR-003)
// appends a liveness timestamp line after it — so a contender that times
// out against a renewing holder still names the holder.
func lockHolderPID(path string) (int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	line, _, _ := strings.Cut(string(data), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// buildLockPath returns the build lock file path of the database at db: the
// target's own directory joined with its base name plus lockSuffix (SC-003 —
// construction through filepath.Join, the suffix appended to the base name
// so no path separator is ever concatenated). For the canonical target name
// — dbFileName, "slack.db" — the lock file is slack.db.lock beside it, the
// name build-trigger FR-005 pins; deriving from the target keeps every build
// mode contending on one lock per database, whatever --db names.
func buildLockPath(db string) string {
	return filepath.Join(filepath.Dir(db), filepath.Base(db)+lockSuffix)
}
