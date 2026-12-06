package build

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/store"
)

// errInjectedApplyFailure is the error Incremental injects at the
// FailAfter test seam: the (FailAfter+1)-th changed file's apply fails with
// it so tests can exercise the partial-failure contract deterministically
// (build-incremental FR-004) without corrupting a real day file.
var errInjectedApplyFailure = errors.New("injected apply failure (test seam)")

// IncrementalOptions configures one incremental build: the fallback-to-full
// and in-place apply paths share it. Its fields mirror FullOptions where the
// two builds agree; callers construct the archive-metadata resolver
// (NewArchiveMetadata) and pass it as Metadata exactly as for a full
// rebuild.
type IncrementalOptions struct {
	// RawRoot is the raw tree root to walk: the directory whose
	// {team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl subtree holds the day
	// files. It MUST be a caller-validated path — the canonical traversal
	// guard and symlink resolution of build-full-rebuild FR-006 live in
	// the path layer (ResolvePaths) and the CLI — exactly as for
	// FullOptions.RawRoot. A raw root that does not exist is an empty
	// build, not an error (FR-010).
	RawRoot string

	// DB is the live database path the incremental build applies into —
	// the same caller-validated path FullOptions.DB swaps onto. The
	// incremental path opens it in place and never renames it
	// (build-incremental FR-007); the fallback path hands it to Full,
	// whose temp-database swap applies.
	DB string

	// LockWait bounds the walker's per-day-file shared-lock wait before
	// the file is skipped for this pass. Zero selects Walk's five-second
	// default; a negative value degrades to one non-blocking attempt. See
	// WalkOptions.LockWait.
	LockWait time.Duration

	// Warn receives the build's warning lines — the walker's warnings and
	// the partial-failure per-file summary of build-incremental FR-004.
	// When nil, os.Stderr applies.
	Warn io.Writer

	// Metadata is the conversation and user metadata seam. When nil the
	// build stores messages only; the archive-sidecar resolver plugs in
	// here exactly as for FullOptions.Metadata. On the incremental path
	// only the changed day files' records are observed; the resolved rows
	// are applied as idempotent upserts after every changed file
	// succeeds, satisfying FR-004's "conversations/users when sidecars
	// changed" conservatively.
	Metadata MetadataResolver

	// FailAfter is a test seam: when greater than zero, the
	// (FailAfter+1)-th changed file's apply fails with
	// errInjectedApplyFailure after FailAfter files have committed,
	// leaving the remaining files not attempted. It exists so
	// partial-failure behavior is testable without sabotaging real files;
	// production callers leave it zero. It is injectable in the same
	// spirit as FullOptions.StatDevice.
	FailAfter int

	// OnApplyFile, when non-nil, is called with each changed day file's
	// relative path immediately before that file's apply transaction —
	// the watch timer's shutdown path uses it to name the in-flight day
	// file in its timeout warning (build-trigger FR-003). Nil by default:
	// zero behavior change. Not invoked on the fallback full-rebuild
	// path, which has no per-file transaction granularity. Distinct from
	// WalkOptions.OnFile, the walker's per-file observe callback.
	OnApplyFile func(string)
}

// IncrementalResult reports one incremental build's outcome.
type IncrementalResult struct {
	// Fallback reports that no live database or no readable build-state
	// sidecar existed, so the build ran a full rebuild (temp-DB and atomic
	// swap) and wrote a fresh ModeFull sidecar — build-incremental
	// FR-001's and FR-006's fallback, which exits 0 through the caller.
	Fallback bool

	// Full carries the fallback full rebuild's result; nil unless Fallback
	// is true.
	Full *FullResult

	// Walk carries the fingerprint pass's walk counts — day files read,
	// records emitted, rejected lines, skipped symbolic links, lock-skipped
	// day files — for the CLI's build-wide summary. On the fallback path
	// the populate walk's counts live in Full.Walk.
	Walk WalkResult

	// ChangeSet carries the fingerprint classification of the current raw
	// tree against the pre-build sidecar (build-incremental FR-003): New
	// and Changed files were applied, Unchanged files cost stat(2) alone,
	// and Deleted files' messages remain stored. Zero value when Fallback
	// is true.
	ChangeSet ChangeSet

	// Conversations is the number of conversation rows stored through the
	// metadata seam; zero when no resolver was configured or the build
	// fell back (the fallback's counts live in Full).
	Conversations int

	// Users is the number of user rows stored through the metadata seam;
	// zero when no resolver was configured or the build fell back.
	Users int
}

// Incremental performs one incremental build of the Slack archive database
// (build-incremental FR-001): when a live database and a readable
// build-state sidecar exist, it applies only the day files whose content
// changed since the last successful build — determined by fingerprint
// comparison (FR-003) — directly into the live database in place, one
// PutMessages transaction per changed file so a failed file's batch rolls
// back fully while previously applied files stay committed (FR-004), and it
// never renames the live file (FR-007). When no prior database or sidecar
// exists — or the sidecar is missing, unreadable, or invalid, which
// ReadBuildState already warned about — it falls back to a full rebuild via
// Full and writes a fresh ModeFull sidecar.
//
// The sidecar is written only after a fully successful build: a partial
// failure leaves it at its pre-build state, so the next build re-detects —
// and idempotently re-applies, under the store's greatest-collected_at
// revision rule — every file whose fingerprint still differs, the
// already-committed ones included (FR-004).
//
// Callers own the build lock: watch iterations, the debounced hook, and the
// CLI acquire AcquireLock's <db>.lock around Incremental per
// build-trigger's caller-owned locking; Incremental never acquires it
// itself so composition stays possible. Readers are never blocked either
// way — the store's WAL mode is what separates them.
//
// Unlike FullOptions, IncrementalOptions carries no BatchSize: each changed
// file's records apply in a single transaction (PutMessages is the
// transactional unit), which is what makes the failed file's full rollback
// possible; a day file's records fit one transaction by construction.
func Incremental(opts IncrementalOptions) (*IncrementalResult, error) {
	if opts.RawRoot == "" {
		return nil, errors.New("incremental build: raw root is empty")
	}
	if opts.DB == "" {
		return nil, errors.New("incremental build: database path is empty")
	}
	db := filepath.Clean(opts.DB)
	if hasTraversalSegment(db) {
		return nil, fmt.Errorf("incremental build: database path %q escapes its base directory", opts.DB)
	}
	warn := opts.Warn
	if warn == nil {
		warn = os.Stderr
	}
	// ReadBuildState returns (nil, nil) — with its own warning — when the
	// sidecar is missing, unreadable, or invalid: every one of those
	// falls back to full (FR-001, FR-006), never fails the build.
	prev, err := ReadBuildState(ReadBuildStateOptions{DB: db, Warn: warn})
	if err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	if _, statErr := os.Stat(db); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("incremental build: stat database %s: %w", db, statErr)
		}
		// A stale sidecar without its database is no prior state: the
		// rebuild starts from scratch, fingerprinting every file fresh.
		return fullFallback(opts, db, warn)
	}
	if prev == nil {
		return fullFallback(opts, db, warn)
	}
	return applyIncremental(opts, db, warn, prev)
}

// fullFallback runs the fallback path: fingerprint the raw tree first, then
// a full rebuild, then the fresh ModeFull sidecar. Fingerprinting before
// Full's populate walk is the safe ordering direction: the sidecar then
// describes a snapshot at or before the rebuild's reads, so any file
// changing after the fingerprint pass differs from the recorded fingerprint
// and is re-detected — and idempotently re-applied — by the next build,
// never silently skipped. The reverse order could record a newer
// fingerprint than the content Full actually processed and hide the change.
func fullFallback(opts IncrementalOptions, db string, warn io.Writer) (*IncrementalResult, error) {
	// No prior state is trusted here, so every walked file is hashed
	// fresh; the fingerprint pass stays symmetrical with the incremental
	// path's through collectFingerprints's prev parameter.
	fingerprints, walkResult, err := collectFingerprints(opts, warn, nil)
	if err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	fullResult, err := Full(FullOptions{
		RawRoot:  opts.RawRoot,
		DB:       opts.DB,
		LockWait: opts.LockWait,
		Warn:     opts.Warn,
		Metadata: opts.Metadata,
	})
	if err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	if _, err := WriteBuildState(WriteBuildStateOptions{DB: db, Mode: ModeFull, Files: fingerprints}); err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	return &IncrementalResult{Fallback: true, Full: fullResult, Walk: *walkResult}, nil
}

// applyIncremental runs the in-place apply path against a live database and
// a readable pre-build sidecar.
func applyIncremental(opts IncrementalOptions, db string, warn io.Writer, prev *BuildState) (*IncrementalResult, error) {
	// One walk both fingerprints the tree and retains the candidate
	// records — only the files whose stat already differs from the
	// sidecar, or that are new, are hashed and retained; a file whose
	// mtime and size match is carried forward at stat(2) cost alone
	// (FR-003's no-content-read rule for unchanged files).
	current := make(map[string]FileFingerprint)
	candidates := make(map[string][]rawrecord.MessageRecord)
	walkResult, err := Walk(WalkOptions{
		RawRoot:  opts.RawRoot,
		LockWait: opts.LockWait,
		Warn:     warn,
		OnFile: func(rel string, records []rawrecord.MessageRecord) error {
			abs := filepath.Join(opts.RawRoot, filepath.FromSlash(rel))
			if prevFP, ok := prev.Files[rel]; ok {
				if fi, statErr := os.Stat(abs); statErr == nil &&
					fi.ModTime().UnixNano() == prevFP.ModTime && fi.Size() == prevFP.Size {
					current[rel] = prevFP
					return nil
				}
			}
			fp, fpErr := FingerprintFile(abs)
			if fpErr != nil {
				return fpErr
			}
			current[rel] = fp
			candidates[rel] = records
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	changeSet := CompareFiles(current, prev)
	// Walk order is lexicographic and CompareFiles sorts its buckets, so
	// the merged, sorted list reproduces the walk's file order (FR-004's
	// apply order).
	changed := append([]string{}, changeSet.New...)
	changed = append(changed, changeSet.Changed...)
	sort.Strings(changed)

	// A build with nothing to apply is still a successful build: refresh
	// the sidecar's timestamp and mode (FR-002) without touching the
	// database.
	if len(changed) == 0 {
		if _, err := WriteBuildState(WriteBuildStateOptions{DB: db, Mode: ModeIncremental, Files: current}); err != nil {
			return nil, fmt.Errorf("incremental build: %w", err)
		}
		return &IncrementalResult{Walk: *walkResult, ChangeSet: changeSet}, nil
	}

	st, err := store.Open(db)
	if err != nil {
		return nil, fmt.Errorf("incremental build: open live database %s: %w", db, err)
	}
	conversations, users, applyErr := applyChangedFiles(st, opts, changed, candidates, warn)
	// Close runs the WAL checkpoint on success and error paths alike
	// (FR-004: the database stays queryable either way); a close failure
	// after an apply failure is reported alongside it, never swallowed.
	closeErr := st.Close()
	switch {
	case applyErr != nil && closeErr != nil:
		return nil, errors.Join(applyErr, closeErr)
	case applyErr != nil:
		return nil, applyErr
	case closeErr != nil:
		return nil, fmt.Errorf("incremental build: close live database %s: %w", db, closeErr)
	}
	// The sidecar is written only now, after every changed file succeeded:
	// a partial failure returned above with the pre-build sidecar intact.
	if _, err := WriteBuildState(WriteBuildStateOptions{DB: db, Mode: ModeIncremental, Files: current}); err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	return &IncrementalResult{
		Walk:          *walkResult,
		ChangeSet:     changeSet,
		Conversations: conversations,
		Users:         users,
	}, nil
}

// applyChangedFiles applies each changed day file's records into the open
// live store — one PutMessages transaction per file, metadata observation
// before each store, and the resolver's rows applied once after every file
// succeeds — and returns the metadata row counts. On any failure it emits
// the per-file outcome summary to warn (committed / failed / not attempted,
// build-incremental FR-004) and returns the wrapped error; the caller
// closes the store through its WAL checkpoint and leaves the sidecar at its
// pre-build state.
func applyChangedFiles(st *store.Store, opts IncrementalOptions, changed []string, candidates map[string][]rawrecord.MessageRecord, warn io.Writer) (conversations, users int, err error) {
	committed := 0
	for i, rel := range changed {
		if opts.FailAfter > 0 && committed == opts.FailAfter {
			applyErr := fmt.Errorf("apply %s: %w", rel, errInjectedApplyFailure)
			writeApplySummary(warn, changed, i, applyErr)
			return 0, 0, applyErr
		}
		// The progress seam fires before the file's transaction begins,
		// so an outside observer tracking OnApplyFile always names the
		// file whose commit-or-rollback is pending (build-trigger FR-003).
		if opts.OnApplyFile != nil {
			opts.OnApplyFile(rel)
		}
		records := candidates[rel]
		if opts.Metadata != nil {
			if err := opts.Metadata.ObserveRecords(records); err != nil {
				applyErr := fmt.Errorf("observe metadata for %s: %w", rel, err)
				writeApplySummary(warn, changed, i, applyErr)
				return 0, 0, applyErr
			}
		}
		if err := st.PutMessages(records); err != nil {
			applyErr := fmt.Errorf("apply %s: %w", rel, err)
			writeApplySummary(warn, changed, i, applyErr)
			return 0, 0, applyErr
		}
		committed++
	}
	if opts.Metadata != nil {
		conversationRows, userRows, resolveErr := opts.Metadata.Resolve()
		if resolveErr != nil {
			applyErr := fmt.Errorf("resolve metadata: %w", resolveErr)
			writeApplySummary(warn, changed, len(changed), applyErr)
			return 0, 0, applyErr
		}
		if err := st.PutConversations(conversationRows); err != nil {
			applyErr := fmt.Errorf("store conversation rows: %w", err)
			writeApplySummary(warn, changed, len(changed), applyErr)
			return 0, 0, applyErr
		}
		if err := st.PutUsers(userRows); err != nil {
			applyErr := fmt.Errorf("store user rows: %w", err)
			writeApplySummary(warn, changed, len(changed), applyErr)
			return 0, 0, applyErr
		}
		return len(conversationRows), len(userRows), nil
	}
	return 0, 0, nil
}

// writeApplySummary emits the per-file outcome summary of a failed
// incremental apply (build-incremental FR-004): each changed file is named
// with its outcome — committed before the failure, the failed file with its
// error, and the files after it not attempted. failedIdx is the index of
// the failed file, or len(changed) when every file committed and the
// failure happened after the apply loop (a metadata failure), in which case
// every line reads committed and the returned error carries the cause.
func writeApplySummary(warn io.Writer, changed []string, failedIdx int, cause error) {
	for i, rel := range changed {
		switch {
		case i < failedIdx:
			fmt.Fprintf(warn, "incremental build: %s: committed\n", rel)
		case i == failedIdx:
			fmt.Fprintf(warn, "incremental build: %s: failed (%v)\n", rel, cause)
		default:
			fmt.Fprintf(warn, "incremental build: %s: not attempted\n", rel)
		}
	}
}

// collectFingerprints walks the raw tree and returns the current
// fingerprint map plus the walk's counts. With prev nil every walked file
// is hashed (a fresh full map, the fallback path's need); with prev
// non-nil a file whose stat matches its recorded fingerprint is carried
// forward without reading content, so unchanged files cost stat(2) alone
// (FR-003). The records themselves are discarded — this pass classifies,
// it never applies.
func collectFingerprints(opts IncrementalOptions, warn io.Writer, prev *BuildState) (map[string]FileFingerprint, *WalkResult, error) {
	current := make(map[string]FileFingerprint)
	walkResult, err := Walk(WalkOptions{
		RawRoot:  opts.RawRoot,
		LockWait: opts.LockWait,
		Warn:     warn,
		OnFile: func(rel string, _ []rawrecord.MessageRecord) error {
			abs := filepath.Join(opts.RawRoot, filepath.FromSlash(rel))
			if prev != nil {
				if prevFP, ok := prev.Files[rel]; ok {
					if fi, statErr := os.Stat(abs); statErr == nil &&
						fi.ModTime().UnixNano() == prevFP.ModTime && fi.Size() == prevFP.Size {
						current[rel] = prevFP
						return nil
					}
				}
			}
			fp, fpErr := FingerprintFile(abs)
			if fpErr != nil {
				return fpErr
			}
			current[rel] = fp
			return nil
		},
	})
	if err != nil {
		return nil, nil, err
	}
	return current, walkResult, nil
}
