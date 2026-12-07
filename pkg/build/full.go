package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/store"
)

// Full-rebuild file naming and batching (SC-012: named domain values rather
// than raw literals).
const (
	// buildingSuffix is the filename suffix of a full rebuild's temporary
	// database, appended to the target database's base name. For the
	// canonical target name — dbFileName, "slack.db" — the temp file is
	// slack.db.building beside it, the name build-full-rebuild FR-003 pins.
	buildingSuffix = ".building"

	// walSidecarSuffix and shmSidecarSuffix are SQLite's WAL sidecar
	// filename suffixes. pkg/store keeps its own copies unexported, so the
	// build pins the same names here for the swap and the failure cleanup:
	// a writable store.Close leaves the pair beside every temp database it
	// closes (persistSidecarPair), and the swap moves them onto the
	// target's names so the live database keeps the clean, owner-only pair
	// a read-only WAL open requires.
	walSidecarSuffix = "-wal"
	shmSidecarSuffix = "-shm"

	// defaultMessageBatchSize is the records-per-transaction batch size a
	// full rebuild uses when FullOptions.BatchSize is unset: large enough
	// that a normal archive builds with few transactions, small enough
	// that one day file's records never become an unbounded transaction
	// (store-schema FR-004's note that callers with large rebuilds chunk
	// them into repeated calls).
	defaultMessageBatchSize = 1000
)

// MetadataResolver is the seam through which a full rebuild derives the
// conversation and user rows it stores alongside messages
// (build-full-rebuild FR-009; the production implementation is the archive
// sidecar merge in pkg/build/metadata.go, task 2.2). Full calls ObserveRecords
// once per walked day file — with the same records, in the same walk order,
// PutMessages stores — and calls Resolve once after the walk completes,
// storing the returned rows through PutConversations and PutUsers before the
// temp database closes. A nil resolver selects a messages-only rebuild, so
// the populate loop and the metadata policy evolve independently: plugging a
// resolver in changes which rows land, never how the rebuild streams or
// swaps.
//
// Implementations MUST be deterministic across rebuilds of the same raw tree
// — the store's conversation and user upserts are last-write-wins, so row
// order shapes stored state — and MAY retain the record slices handed to
// ObserveRecords (the walker allocates a fresh slice per file).
type MetadataResolver interface {
	// ObserveRecords receives one walked day file's valid records, in walk
	// order — the identical stream PutMessages is about to store — so the
	// resolver can accumulate record-derived conversation and user
	// identities. It is invoked for every discovered day file, including
	// ones that held no valid records. An error aborts the rebuild; Walk
	// wraps it with the day file's path.
	ObserveRecords(records []rawrecord.MessageRecord) error

	// Resolve returns the conversation and user rows the rebuild stores
	// after every message batch has committed. It is called exactly once,
	// after the walk completes and before the temp database closes; an
	// error fails the rebuild before any swap.
	Resolve() (conversations []store.Conversation, users []store.User, err error)
}

// FullOptions configures Full (AP-001).
type FullOptions struct {
	// RawRoot is the raw tree root to walk: the directory whose
	// {team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl subtree holds the day
	// files. It MUST be a caller-validated path — the canonical traversal
	// guard and symlink resolution of build-full-rebuild FR-006 live in
	// the path layer (ResolvePaths) and the CLI, not here, exactly as for
	// WalkOptions.RawRoot. A raw root that does not exist is an empty
	// rebuild, not an error (FR-010).
	RawRoot string

	// DB is the target database path the rebuild atomically swaps onto.
	// The canonical target is dbFileName ("slack.db") under the archive
	// root, but any caller-validated path works — the temp database, the
	// swap, and the failure cleanup all derive from this path. Its parent
	// directories are created owner-only (DirPerm) when absent (FR-008),
	// and the path itself is never opened for writing: the swap's rename
	// is the only mutation of the live path (FR-003, FR-004).
	DB string

	// BatchSize is the maximum number of records stored per PutMessages
	// transaction. Batches never reorder the stream — files arrive in walk
	// order and a file's records keep file order across batch boundaries —
	// so equal collected_at tie-breaks reproduce identically at any batch
	// size (FR-002, FR-005). Zero or negative selects
	// defaultMessageBatchSize.
	BatchSize int

	// LockWait bounds the walker's per-day-file shared-lock wait before
	// the file is skipped for this pass. Zero selects Walk's five-second
	// default; a negative value degrades to one non-blocking attempt. See
	// WalkOptions.LockWait.
	LockWait time.Duration

	// Warn receives the rebuild's warning lines — the walker's skipped
	// symbolic links, lock-skipped day files, and rejected-record
	// warnings. When nil, Walk substitutes os.Stderr.
	Warn io.Writer

	// Metadata is the conversation and user metadata seam. When nil the
	// rebuild stores messages only; the archive-sidecar resolver (task
	// 2.2) plugs in here without touching the populate loop.
	Metadata MetadataResolver

	// Embeddings configures the rebuild's optional embedding pass (009
	// FR-002, task T011). Nil or a nil Embedder means the feature is
	// inert: no vectors are written and the sidecar records no embeddings
	// state. When enabled, the pass runs against the temp database after
	// every message batch has committed and before the swap — never
	// inside a messages transaction — so a slow or dead Ollama delays
	// nothing but the swap and never corrupts the live database (009
	// research §3, FR-006).
	Embeddings *EmbeddingsOptions

	// StatDevice reports the stat(2) device holding the file at path, the
	// lookup behind FR-004's same-filesystem verification. It is
	// injectable so tests can drive the device-mismatch rejection; when
	// nil, the real stat(2) device applies. The two directories Full stats
	// are the same path by construction — the temp is created beside the
	// target — so an injection that distinguishes its calls by order, not
	// by path, is what reaches the mismatch branch.
	StatDevice func(path string) (uint64, error)
}

// FullResult reports what one full rebuild stored (AP-001).
type FullResult struct {
	// Walk carries the rebuild's walk counts — day files read, records
	// emitted, rejected lines, skipped symbolic links, lock-skipped day
	// files — for the CLI's build-wide summary (FR-007).
	Walk WalkResult

	// Conversations is the number of conversation rows stored through the
	// metadata seam; zero when no resolver was configured.
	Conversations int

	// Users is the number of user rows stored through the metadata seam;
	// zero when no resolver was configured.
	Users int

	// Embeddings reports the embedding pass's outcome (009 FR-006): the
	// counts, the incomplete flag, and the content-free cause the
	// build-state sidecar records. Nil when no pass ran — embeddings
	// disabled — which is not incomplete: no vectors were attempted, so
	// none are missing.
	Embeddings *EmbedMessagesResult
}

// Full rebuilds the target database from the raw tree in one pass: it walks
// every day file under opts.RawRoot through Walk, streams the valid records
// into a temporary database created beside the target, and atomically swaps
// the finished database onto the target path (build-full-rebuild FR-001,
// FR-003, FR-004).
//
// The rebuild never writes the live database. It creates the temporary
// database — the target's base name plus buildingSuffix, slack.db.building
// for the canonical target — in the target's own directory with mode FilePerm
// (0600) through an exclusive O_CREAT|O_EXCL create, so no window exists in
// which the temp database is readable beyond its owner regardless of umask
// (FR-003). Before creating the temp file it verifies, per FR-004, that the
// directory that will hold the temporary database and the directory that
// holds the target path are the same stat(2) device, failing with an error
// naming both paths on mismatch rather than degrading to a non-atomic copy.
// The two directories are the same path by construction — the temp is always
// created beside the target — so the real stat always agrees; the check
// exists so that any change decoupling them fails closed before minutes of
// populate work, instead of rename(2) failing EXDEV at swap time.
//
// The temp database is populated through store.Open and the transactional
// batch API: each walked day file's records flow into PutMessages batches of
// at most opts.BatchSize records, in walk order with file order preserved
// across batch boundaries, so equal collected_at tie-breaks reproduce
// identically (FR-002, FR-005). When a MetadataResolver is configured it
// observes the same record stream, and its resolved rows are stored through
// PutConversations and PutUsers after the walk (FR-009's seam; task 2.2).
// Closing the store runs the WAL checkpoint — store.Close's TRUNCATE
// checkpoint leaves the file self-contained — so a temp database that cannot
// be checkpointed is never swapped (FR-004).
//
// The swap then fsyncs the parent directory, renames the temp database's -shm
// and -wal sidecars and then the database itself onto the target's names, and
// fsyncs the directory again so the rename is durable on crash (FR-003,
// FR-004). The database rename is last, making it the single point at which a
// newly opening reader switches to the new content; the sidecar renames leave
// the target with the same clean, empty, owner-only pair a writable
// store.Close guarantees — SQLite's documented condition for opening a
// WAL-mode database read-only without write access — and clear away any
// sidecars a crashed predecessor left.
//
// Any failure before the swap — option validation, device mismatch, temp
// creation, store open, populate, metadata, checkpoint, or the first
// directory fsync — removes the temp database and its sidecars and leaves the
// live database untouched (FR-003). A failure of the final directory fsync is
// reported after the fact: the swap has already happened, so nothing is
// cleaned up and the error names the durability gap.
//
// A full rebuild is the sole writer of the target path, but Full itself
// acquires no lock: the build-vs-build file lock (FR-008, task 2.4) is
// acquired by the command layer around this call. The exclusive temp create
// is the interim guard — a concurrent rebuild fails fast with an error naming
// the temp file rather than corrupting either build's work. An empty or
// missing raw tree is a successful rebuild of an empty, valid database:
// schema migrated, zero rows (FR-010).
//
// Full also leaves the build-state sidecar (009 T011): a fingerprint pass
// over the raw tree runs before the populate walk — the snapshot-at-or-before
// ordering that keeps a mid-rebuild file change re-detectable — and the
// swapped-in database is described by a fresh ModeFull sidecar carrying those
// fingerprints, so a follow-up incremental over an unchanged tree applies
// nothing. When EmbeddingsOptions enables the embedding pass, it runs against
// the temp database between the populate walk and the close-and-swap, after
// every message batch has committed and never inside a messages transaction
// (009 FR-002, research §3): vectors reach the live database only through
// the swap, and an Ollama outage degrades the pass — warned, recorded
// incomplete in the sidecar, never a failed rebuild (009 FR-006).
func Full(opts FullOptions) (*FullResult, error) {
	if opts.RawRoot == "" {
		return nil, errors.New("full rebuild: raw root is empty")
	}
	if opts.DB == "" {
		return nil, errors.New("full rebuild: database path is empty")
	}
	db := filepath.Clean(opts.DB)
	if hasTraversalSegment(db) {
		return nil, fmt.Errorf("full rebuild: database path %q escapes its base directory", opts.DB)
	}
	// The parent directory must exist before the device verification can
	// stat it, and creating it owner-only is FR-008's directory rule; a
	// directory that cannot be created fails loudly here, naming it
	// (FR-007).
	if err := EnsureParentDir(db); err != nil {
		return nil, fmt.Errorf("full rebuild: %w", err)
	}
	targetDir := filepath.Dir(db)
	temp := tempDBPath(db)
	if err := verifySwapDevice(opts.StatDevice, temp, db); err != nil {
		return nil, fmt.Errorf("full rebuild: %w", err)
	}
	if err := createTempDatabase(temp); err != nil {
		return nil, fmt.Errorf("full rebuild: %w", err)
	}

	// The fingerprint pass runs before the populate walk — the safe
	// ordering direction build-incremental's fallback pinned: the sidecar
	// then describes a snapshot at or before the rebuild's reads, so any
	// file changing after this pass differs from the recorded fingerprint
	// and is re-detected by the next build, never silently skipped. The
	// reverse order could record a newer fingerprint than the content the
	// populate walk actually processed and hide the change. Full writes
	// the sidecar itself (009 T011) so a plain full rebuild leaves the
	// state a follow-up incremental needs to see an unchanged tree.
	warn := opts.Warn
	if warn == nil {
		warn = os.Stderr
	}
	fingerprints, _, err := fingerprintTree(opts.RawRoot, opts.LockWait, warn)
	if err != nil {
		return nil, fullFailure(nil, temp, fmt.Errorf("full rebuild: %w", err))
	}

	// The temp database exists now, so every failure path below must clean
	// up its footprint and leave the live database untouched (FR-003).
	st, err := store.Open(temp)
	if err != nil {
		return nil, fullFailure(nil, temp, fmt.Errorf("open temp database %s: %w", temp, err))
	}
	result, err := populateTemp(st, opts)
	if err != nil {
		return nil, fullFailure(st, temp, err)
	}
	// The embedding pass runs after every message batch has committed and
	// before the close-and-swap, against the temp database a reader has
	// never seen: vectors reach the live database only through the swap,
	// so an Ollama outage delays nothing but this pass and a mid-pass
	// process death leaves the live database untouched (009 FR-002,
	// FR-006, research §3). ctx is Background by the one-shot build's
	// design — the default SIGINT disposition terminates the process
	// mid-pass and the never-swapped temp database is cleaned up as
	// debris; watch iterations thread their own cancellation around the
	// builds they call. The walked files arrive sorted for a
	// deterministic embed order (fingerprint maps do not iterate
	// deterministically).
	if opts.Embeddings.enabled() {
		rels := make([]string, 0, len(fingerprints))
		for rel := range fingerprints {
			rels = append(rels, rel)
		}
		sort.Strings(rels)
		files := make([]embeddingDayFile, 0, len(rels))
		for _, rel := range rels {
			files = append(files, embeddingDayFile{rel: rel})
		}
		// A pass failure here is structural (malformed path, store read
		// or prune failure); the Ollama path degrades through the result
		// and never fails the rebuild (FR-006). A fresh database holds
		// no vector to backfill, so the pass carries no repair work.
		result.Embeddings, err = runEmbeddingPass(context.Background(), st, opts.Embeddings, files, nil, warn)
		if err != nil {
			return nil, fullFailure(st, temp, fmt.Errorf("full rebuild: %w", err))
		}
	}
	// Close runs the WAL checkpoint; a temp database that cannot be
	// checkpointed self-containedly must not be swapped (FR-004).
	if err := st.Close(); err != nil {
		return nil, fullFailure(st, temp, fmt.Errorf("close temp database %s: %w", temp, err))
	}
	// The first directory fsync makes the temp database's creation durable
	// before the swap renames it (FR-003's fsync of the directory entry).
	if err := fsyncDir(targetDir); err != nil {
		return nil, fullFailure(st, temp, err)
	}
	if err := swapDatabase(temp, db); err != nil {
		return nil, fullFailure(st, temp, err)
	}
	// The swap has happened — the live database is the new one — so a
	// failure of this final fsync is a reported durability gap, not a
	// cleaned-up failure: there is no temp footprint left and nothing to
	// roll back (FR-004's crash-durability rule).
	if err := fsyncDir(targetDir); err != nil {
		return nil, fmt.Errorf("full rebuild: %w", err)
	}
	// The ModeFull sidecar records the fingerprints this rebuild applied
	// under and, when a pass ran, its embeddings completeness group —
	// the state the next incremental builds on (009 data-model §4,
	// T011). It is written after the swap, the same position the
	// incremental fallback always wrote it from: a failure here reports
	// a sidecar gap with the database already live, and the next build's
	// missing-sidecar fallback is the recovery.
	sidecar := WriteBuildStateOptions{DB: db, Mode: ModeFull, Files: fingerprints}
	if opts.Embeddings.enabled() {
		applyEmbeddingsState(&sidecar, opts.Embeddings, result.Embeddings, time.Now())
	}
	if _, err := WriteBuildState(sidecar); err != nil {
		return nil, fmt.Errorf("full rebuild: %w", err)
	}
	return result, nil
}

// populateTemp streams one rebuild's records into the open temp store: every
// walked day file's records flow through the metadata seam and into
// PutMessages batches — walk order, file order preserved across batch
// boundaries — and the resolver's rows, when one is configured, are stored
// through PutConversations and PutUsers once the walk completes (FR-009's
// seam). It returns the counts the CLI reports; a non-nil error fails the
// rebuild before any close or swap.
func populateTemp(st *store.Store, opts FullOptions) (*FullResult, error) {
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = defaultMessageBatchSize
	}
	resolver := opts.Metadata
	walkResult, err := Walk(WalkOptions{
		RawRoot:  opts.RawRoot,
		LockWait: opts.LockWait,
		Warn:     opts.Warn,
		OnFile: func(_ string, records []rawrecord.MessageRecord) error {
			// The seam observes before this file's messages commit, so a
			// metadata failure aborts the file as a whole; the temp
			// database is discarded on any failure regardless.
			if resolver != nil {
				if err := resolver.ObserveRecords(records); err != nil {
					return fmt.Errorf("observe metadata: %w", err)
				}
			}
			return putMessageBatches(st, records, batchSize)
		},
	})
	if err != nil {
		return nil, err
	}
	result := &FullResult{Walk: *walkResult}
	if resolver == nil {
		return result, nil
	}
	conversations, users, err := resolver.Resolve()
	if err != nil {
		return nil, fmt.Errorf("resolve metadata: %w", err)
	}
	if err := st.PutConversations(conversations); err != nil {
		return nil, fmt.Errorf("store conversations: %w", err)
	}
	if err := st.PutUsers(users); err != nil {
		return nil, fmt.Errorf("store users: %w", err)
	}
	result.Conversations = len(conversations)
	result.Users = len(users)
	return result, nil
}

// putMessageBatches stores records in PutMessages transactions of at most
// batchSize records, preserving order: batch boundaries never reorder the
// stream, so the store's revision upsert — greatest collected_at wins, file
// order breaking equal ties — resolves identically at any batch size
// (build-full-rebuild FR-002, FR-005). An empty records slice is a no-op.
func putMessageBatches(st *store.Store, records []rawrecord.MessageRecord, batchSize int) error {
	for start := 0; start < len(records); start += batchSize {
		end := min(start+batchSize, len(records))
		if err := st.PutMessages(records[start:end]); err != nil {
			return fmt.Errorf("store records %d through %d: %w", start, end-1, err)
		}
	}
	return nil
}

// tempDBPath returns the temporary database path of a full rebuild targeting
// db: the target's own directory joined with its base name plus
// buildingSuffix (SC-003 — construction through filepath.Join, the suffix
// appended to the base name so no path separator is ever concatenated). For
// the canonical target name — dbFileName, "slack.db" — the temp file is
// slack.db.building beside it, the name build-full-rebuild FR-003 pins;
// deriving from the target keeps the temp beside whatever --db names, so the
// swap rename is always same-directory and per-target unique.
func tempDBPath(db string) string {
	return filepath.Join(filepath.Dir(db), filepath.Base(db)+buildingSuffix)
}

// sqliteSidecarPath returns the path of one of the database at path's WAL
// sidecars, mirroring pkg/store's own derivation: the fixed suffix is part of
// the base filename, never a path element, so it cannot introduce traversal
// (SC-003).
func sqliteSidecarPath(path, suffix string) string {
	return filepath.Join(filepath.Dir(path), filepath.Base(path)+suffix)
}

// verifySwapDevice enforces build-full-rebuild FR-004's same-filesystem
// precondition before the temp database is created: the directory that will
// hold the temporary database and the directory that holds the target path
// must be the same stat(2) device, or the swap's rename(2) would fail EXDEV
// — after the entire populate — or silently degrade to a non-atomic copy.
// Full derives the temp path beside the target, so the two directories are
// the same path by construction and the real stat always agrees; the check
// exists so that any change decoupling them fails closed here, naming both
// paths and devices, before any populate work. statDevice overrides the
// stat(2) device lookup — the injectable seam the device-mismatch test
// drives; nil selects the real one.
func verifySwapDevice(statDevice func(string) (uint64, error), temp, target string) error {
	stat := statDevice
	if stat == nil {
		stat = statDeviceOf
	}
	tempDir := filepath.Dir(temp)
	targetDir := filepath.Dir(target)
	tempDev, err := stat(tempDir)
	if err != nil {
		return fmt.Errorf("stat temporary database directory %s: %w", tempDir, err)
	}
	targetDev, err := stat(targetDir)
	if err != nil {
		return fmt.Errorf("stat target database directory %s: %w", targetDir, err)
	}
	if tempDev != targetDev {
		return fmt.Errorf(
			"temporary database directory %s is on device %d, but target database directory %s is on device %d: the swap rename cannot be atomic across filesystems",
			tempDir, tempDev, targetDir, targetDev)
	}
	return nil
}

// statDeviceOf reports the stat(2) device holding path — the real-filesystem
// default of FullOptions.StatDevice. A path that cannot be stated, or a
// platform whose FileInfo carries no *syscall.Stat_t, is an error rather than
// a silently passing device check.
func statDeviceOf(path string) (uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("stat %s: no stat(2) device on this platform", path)
	}
	return uint64(st.Dev), nil
}

// createTempDatabase creates the empty temporary database at path with an
// exclusive O_CREAT|O_EXCL create at FilePerm (0600), so no window exists in
// which the temp database is readable beyond its owner regardless of umask
// (build-full-rebuild FR-003). The descriptor exists only to pin the mode —
// store.Open opens the file itself — so it is closed immediately, exactly as
// pkg/store's prepareDatabaseFile does. A path that already exists is an
// error naming it: without the build lock (task 2.4) Full cannot know whether
// a concurrent rebuild is populating it or a crashed one left it behind, so
// the safe move is to fail fast and let the operator remove it.
func createTempDatabase(path string) error {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, FilePerm)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf(
				"temporary database %s already exists; a prior build left it behind or a concurrent build holds it — remove it and build again: %w",
				path, err)
		}
		return fmt.Errorf("create temporary database %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close new temporary database %s: %w", path, err)
	}
	return nil
}

// fsyncDir fsyncs the directory at path so changes to its entries — the temp
// database's creation, the swap's renames — are durable across a crash
// (build-full-rebuild FR-003, FR-004). Only the directory's entry table is
// synced here; file contents are the store's own checkpoint-time syncs.
func fsyncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open directory %s: %w", path, err)
	}
	if err := dir.Sync(); err != nil {
		// A read-only descriptor's close has no failure mode worth
		// reporting once the sync has already failed; the sync error is
		// the cause.
		_ = dir.Close()
		return fmt.Errorf("fsync directory %s: %w", path, err)
	}
	if err := dir.Close(); err != nil {
		return fmt.Errorf("close directory %s: %w", path, err)
	}
	return nil
}

// swapDatabase atomically replaces the target database with the fully
// populated, checkpointed temp database (build-full-rebuild FR-004). The
// renames are ordered sidecars first, database last: the database rename is
// the single point at which a newly opening reader switches to the new
// content, and a reader opening in the small window before it sees the old,
// self-contained database under the new empty sidecars — a consistent
// pre-build snapshot. The sidecar renames also leave the target with the
// clean, empty, owner-only -wal/-shm pair a writable store.Close guarantees —
// which SQLite requires to open a WAL-mode database read-only without write
// access — and replace any sidecars a crashed predecessor left. A failure
// before the final rename leaves the live database file untouched; the caller
// removes the temp footprint on that path.
func swapDatabase(temp, target string) error {
	if err := os.Rename(
		sqliteSidecarPath(temp, shmSidecarSuffix),
		sqliteSidecarPath(target, shmSidecarSuffix)); err != nil {
		return fmt.Errorf("swap shared-memory sidecar onto %s: %w",
			sqliteSidecarPath(target, shmSidecarSuffix), err)
	}
	if err := os.Rename(
		sqliteSidecarPath(temp, walSidecarSuffix),
		sqliteSidecarPath(target, walSidecarSuffix)); err != nil {
		return fmt.Errorf("swap write-ahead log sidecar onto %s: %w",
			sqliteSidecarPath(target, walSidecarSuffix), err)
	}
	if err := os.Rename(temp, target); err != nil {
		return fmt.Errorf("swap database onto %s: %w", target, err)
	}
	return nil
}

// removeTempDatabase removes a failed rebuild's footprint: the temp database
// and its -wal/-shm sidecars, the pair store.Close's sidecar persistence
// leaves beside every temp database it closes. A file that is already gone —
// renamed away by a partially completed swap, or never created — is not an
// error; a file that cannot be removed is, because FR-003's
// no-temp-remains guarantee would otherwise fail silently.
func removeTempDatabase(temp string) error {
	var errs []error
	for _, path := range []string{
		temp,
		sqliteSidecarPath(temp, walSidecarSuffix),
		sqliteSidecarPath(temp, shmSidecarSuffix),
	} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

// fullFailure cleans up a failed rebuild and renders its error: it closes the
// temp store — its sidecar persistence would re-create the -wal/-shm pair a
// bare remove leaves behind, and Close is idempotent, so a store that already
// closed (or never opened; Close is nil-safe) is a no-op — removes the temp
// database and its sidecars, and wraps err with the full-rebuild context,
// joining any cleanup failure so a temp file that could not be removed is
// reported rather than silently left (FR-003).
func fullFailure(st *store.Store, temp string, err error) error {
	// The close error is discarded advisedly: the failure being reported
	// is the cause, and the temp footprint is removed regardless of how
	// the doomed store closed.
	_ = st.Close()
	if rmErr := removeTempDatabase(temp); rmErr != nil {
		return fmt.Errorf("full rebuild: %w", errors.Join(err, rmErr))
	}
	return fmt.Errorf("full rebuild: %w", err)
}
