package build

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/charmbracelet/log"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// Walker-level constants for the raw layout (SC-012: named domain values
// rather than raw literals). rawrecord owns the layout contract — RecordPath
// derives the shape — and the walker matches the same shape from the
// filesystem side.
const (
	// dayFileExt is the filename extension of every day file, matching the
	// layout rawrecord.RecordPath derives. rawrecord keeps its own copy
	// unexported, so the walker pins the extension here to discover by the
	// same contract.
	dayFileExt = ".jsonl"

	// layoutDirLevels is the number of directory levels between the raw
	// root and the day files: team, conversation, year, and month
	// (build-full-rebuild FR-002). Traversal never descends past this
	// depth. The bound is defense-in-depth behind the unconditional
	// symlink skip — the primary cycle guard — so even a regressed walker
	// that followed links could not loop indefinitely.
	layoutDirLevels = 4

	// maxPerFileLineWarnings caps the rejected-line warnings emitted
	// individually per day file: at most the first 10, then one per-file
	// summary line and one build-wide summary carry the counts
	// (build-full-rebuild FR-007).
	maxPerFileLineWarnings = 10
)

// Shared-lock constants for the walker's read side of the raw tree's
// file-level locking protocol (build-full-rebuild FR-002). pkg/ingest
// serializes its own appends with an in-process mutex registry, so the
// walker's shared flock(2) lock on the day file itself is the cross-process
// half: it waits out any holder of the file at the file level — an in-flight
// append in another process — instead of reading a line mid-append.
const (
	// defaultDayFileLockWait bounds how long the walker waits for a day
	// file's shared lock before skipping the file for this pass when
	// WalkOptions.LockWait is unset.
	defaultDayFileLockWait = 5 * time.Second

	// dayFileLockRetryInterval paces the bounded retry loop between
	// non-blocking shared-lock attempts.
	dayFileLockRetryInterval = 10 * time.Millisecond
)

// errDayFileLockWaitElapsed reports that a day file's shared lock could not
// be acquired before the bounded wait elapsed. It is an immutable sentinel,
// not mutable package state (CS-007 governs the latter): readFile maps it to
// the skip path, and every other lock failure is structural.
var errDayFileLockWaitElapsed = errors.New("day file shared lock wait elapsed")

// Rejection categories for malformed-line warnings (build-full-rebuild
// FR-007): a warning names the file, the line, and an error category — never
// record content. rawrecord's own error text can quote characters from the
// offending line, so the walker derives a content-free category itself
// instead of forwarding the message.
const (
	// rejectReasonDecode marks a line that is not one JSON value — garbage
	// text, a torn append, or trailing data after a value.
	rejectReasonDecode = "invalid-json"

	// rejectReasonSchema marks a line that is valid JSON but does not
	// satisfy the version 1 record schema.
	rejectReasonSchema = "schema-violation"
)

// WalkOptions configures Walk (AP-001).
type WalkOptions struct {
	// RawRoot is the raw tree root to walk: the directory whose
	// {team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl subtree holds the day
	// files. It MUST be a caller-validated path — the canonical traversal
	// guard and symlink resolution of build-full-rebuild FR-006 live in
	// the path layer and the CLI, not in the walker. Walk itself bounds
	// traversal to this root, never follows a symbolic link, and never
	// writes.
	RawRoot string

	// LockWait bounds how long the walker waits for each day file's
	// shared lock before skipping the file for this pass
	// (build-full-rebuild FR-002). A file whose wait elapses is skipped
	// with a warning naming it and picked up by the next build, rather
	// than read mid-append and misclassified as a malformed-line
	// rejection. The wait is per day file: a tree of contended files adds
	// at most LockWait per locked file to the walk's duration. Zero — the
	// zero value — selects the default of five seconds; a negative value
	// is clamped to zero, degrading to one non-blocking attempt with an
	// immediate skip decision.
	LockWait time.Duration

	// Warn receives the walk's warning lines: skipped symbolic links,
	// lock-skipped day files, rejected record lines, and the per-file and
	// build-wide rejection summaries (build-full-rebuild FR-007). When
	// nil, Walk substitutes os.Stderr.
	Warn io.Writer

	// OnFile is invoked once per discovered day file, in lexicographic
	// path order, with the file's raw-root-relative slash-separated path
	// and its valid records in file order. It is invoked for every
	// discovered day file even when the file holds no valid records, so
	// callers tracking the walked file set — the build-state sidecar's
	// files map — see empty files too; records is empty in that case. The
	// slice is fresh per file and owned by the callback, which may retain
	// it. An error return aborts the walk and is returned by Walk wrapped
	// with the file's path. When nil, Walk validates and counts without
	// emitting.
	OnFile func(path string, records []rawrecord.MessageRecord) error
}

// WalkResult reports what one Walk pass found (AP-001). Every field counts:
// the walker also emits the same figures as warnings where FR-007 requires,
// but the counts are the authoritative record for callers deciding exit
// codes and build behavior.
type WalkResult struct {
	// DayFiles is the number of day files discovered and read, including
	// day files that held no valid records. Day files skipped because
	// their shared lock could not be acquired are excluded — see
	// SkippedLockedFiles.
	DayFiles int

	// SkippedLockedFiles is the number of day files skipped because their
	// shared lock could not be acquired within the bounded wait — files
	// discovered but not read. They are excluded from DayFiles and never
	// emitted to OnFile, so the build-state sidecar never fingerprints
	// them as processed and the next build picks them up.
	SkippedLockedFiles int

	// Records is the number of valid records emitted to OnFile.
	Records int

	// RejectedLines is the number of lines that failed record validation
	// across every walked file.
	RejectedLines int

	// SkippedSymlinks is the number of symbolic links skipped — links at
	// any depth, including the raw root itself.
	SkippedSymlinks int
}

// Walk discovers and reads every day file under opts.RawRoot, emitting each
// file's valid records through opts.OnFile in a deterministic order. It is
// the read half of a build (build-full-rebuild FR-002): pkg/ingest is the
// sole writer of the raw tree, and every build mode — full, incremental,
// hook-triggered, or watch-iterated — composes this same walk.
//
// Discovery follows the rawrecord layout contract,
// raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl — four directory levels
// below the raw root. Entries that do not match the layout — a regular file
// at a directory level, a directory or non-.jsonl file at the day-file
// level — are ignored without a warning: the raw tree is ingest-owned, so
// only paths ingest could derive are meaningful. Traversal is bounded to
// the layout's fixed depth; the walk never descends past the day-file
// level.
//
// The walk uses lstat semantics throughout: a symbolic link encountered
// anywhere — the raw root itself, a team, conversation, year, or month
// directory, or a day file — is skipped unconditionally with a warning
// naming it and counted in WalkResult.SkippedSymlinks. The skip never
// follows the link regardless of its target: a link pointing inside the raw
// root is skipped exactly like one pointing outside, so neither traversal
// beyond the intended scope nor link loops are possible.
//
// Before reading each day file the walker acquires a shared flock(2) lock
// on the file itself, waiting a bounded interval — five seconds by default,
// shorter or longer through WalkOptions.LockWait. pkg/ingest serializes its
// own appends with an in-process mutex registry, so the walker's shared
// lock is the file-level cross-process half of the writer protocol: a
// holder of the file — an in-flight append in another process — is waited
// out rather than read through, which keeps a line mid-append from being
// misclassified as a malformed-line rejection. When the wait elapses the
// file is skipped for this pass with a warning naming it: counted in
// WalkResult.SkippedLockedFiles, never in WalkResult.DayFiles, with OnFile
// never firing for it — so the build-state sidecar never fingerprints it as
// processed — and the walk continues with the remaining files. The next
// build picks the file up.
//
// Each discovered day file is read line by line. Every line is validated
// with rawrecord.ValidateBytes; a line that fails is counted in
// WalkResult.RejectedLines and warned, never fatal — a torn or corrupt line
// cannot fail a build. Warnings are bounded in volume per FR-007: at most
// the first 10 rejected lines per file are warned individually — each
// warning naming the file, the line number, and a content-free error
// category (invalid-json or schema-violation), never record content — a
// file that rejected at least one line gets one summary warning naming its
// rejected total, and the walk ends with one build-wide summary when
// anything was rejected. The file's valid records are emitted to OnFile in
// file order; files are processed in lexicographic path order, so the
// record stream is stable across walks of the same tree and equal
// collected_at tie-breaks reproduce identically.
//
// A raw root that does not exist is an empty walk, not an error — a fresh
// archive host must be able to build an empty database (FR-010) — as is an
// empty tree. A raw root that exists but is not a directory, and any
// filesystem failure while listing, stating, opening, or reading, is a
// structural error returned wrapped with the failing path. Per-line content
// problems never are.
func Walk(opts WalkOptions) (*WalkResult, error) {
	if opts.RawRoot == "" {
		return nil, errors.New("build walk: raw root is empty")
	}
	warnOut := opts.Warn
	if warnOut == nil {
		warnOut = os.Stderr
	}
	// The zero value must carry FR-002's default bounded wait, so an
	// unset LockWait becomes five seconds; a negative value is clamped to
	// a single non-blocking attempt rather than silently re-reading the
	// default.
	lockWait := opts.LockWait
	if lockWait == 0 {
		lockWait = defaultDayFileLockWait
	} else if lockWait < 0 {
		lockWait = 0
	}
	w := &walker{
		root:     filepath.Clean(opts.RawRoot),
		onFile:   opts.OnFile,
		lockWait: lockWait,
		warn:     newBuildWarner(warnOut),
	}
	if err := w.walkRoot(); err != nil {
		return nil, err
	}
	w.warnSummary()
	return &w.result, nil
}

// walker carries one Walk pass's state: the resolved root, the callback,
// the warning logger, and the running counts. Walk creates one per call and
// nothing shares it, so it needs no synchronization (CS-007: instance
// state, never package-level state).
type walker struct {
	// root is the cleaned raw root every discovered path is joined to and
	// relativized against.
	root string

	// lockWait is WalkOptions.LockWait resolved to its effective
	// non-negative value: the default five seconds when unset, zero — one
	// non-blocking attempt — when negative.
	lockWait time.Duration

	// onFile is WalkOptions.OnFile, nil when the walk only validates.
	onFile func(path string, records []rawrecord.MessageRecord) error

	// warn writes the walk's warnings (CS-008).
	warn *log.Logger

	// result accumulates the pass's counts and is returned by Walk.
	result WalkResult

	// filesRejected counts day files that rejected at least one line —
	// the files figure of the build-wide summary.
	filesRejected int
}

// walkRoot drives one walk: it resolves the raw root's own status, discovers
// every day file beneath it, and reads them in lexicographic order.
func (w *walker) walkRoot() error {
	info, err := os.Lstat(w.root)
	if errors.Is(err, os.ErrNotExist) {
		// A missing raw root is an empty walk, not an error: a fresh
		// archive host runs build before any ingest has landed (FR-010).
		return nil
	}
	if err != nil {
		return fmt.Errorf("build walk: stat raw root %s: %w", w.root, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		// The unconditional skip covers the root itself: following it
		// would read outside the caller's intended scope exactly like
		// any in-tree link (FR-002). The CLI's canonical resolution
		// (FR-006) never hands Walk a symlinked root, so this branch is
		// defense-in-depth for direct library use.
		w.skipSymlink(w.root)
		return nil
	}
	if !info.IsDir() {
		return fmt.Errorf("build walk: raw root %s is not a directory", w.root)
	}
	var files []string
	if err := w.discover(w.root, 0, &files); err != nil {
		return err
	}
	// ReadDir returns entries sorted by name, so discovery already yields
	// component-sorted paths; the explicit sort pins byte-wise
	// lexicographic path order regardless of the layout charset.
	slices.Sort(files)
	for _, rel := range files {
		if err := w.readFile(rel); err != nil {
			return err
		}
	}
	return nil
}

// discover collects the raw-root-relative paths of every day file under
// dir, which sits depth levels below the raw root. Depths 0 through
// layoutDirLevels-1 are directory levels (team, conversation, year, month);
// depth layoutDirLevels is the day-file level, where traversal stops. Every
// entry is stated with lstat semantics: a symbolic link at any depth is
// skipped unconditionally, and entries that do not match the layout's shape
// at their depth are ignored.
func (w *walker) discover(dir string, depth int, files *[]string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("build walk: read directory %s: %w", w.relPath(dir), err)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("build walk: stat %s: %w", w.relPath(path), err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			w.skipSymlink(w.relPath(path))
			continue
		}
		if depth < layoutDirLevels {
			if !info.IsDir() {
				continue
			}
			if err := w.discover(path, depth+1, files); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() || !isDayFileName(entry.Name()) {
			continue
		}
		*files = append(*files, w.relPath(path))
	}
	return nil
}

// readFile reads the day file at rel — a raw-root-relative slash-separated
// day-file path — and emits its valid records through the walk's OnFile
// callback. Before any read it acquires a shared flock(2) lock on the file,
// waiting at most the walk's bounded interval (FR-002): pkg/ingest
// serializes its own appends with an in-process mutex registry, so the
// shared lock on the day file itself is the file-level cross-process
// protocol, and waiting out a holder keeps a line mid-append from being
// misclassified as a malformed-line rejection. When the wait elapses the
// file is skipped for this pass: the skip is counted in
// WalkResult.SkippedLockedFiles and warned about by name, and the walk
// continues with the remaining files — the next build picks the file up. A
// lock-skipped file was discovered but not read, so it MUST NOT count in
// WalkResult.DayFiles and OnFile MUST NOT fire for it; that is what keeps
// the build-state sidecar from ever fingerprinting it as processed. A
// failure to open the file, or to acquire the lock for a reason other than
// the wait elapsing, is structural. Per-line validation failures are
// counted and warned, never fatal (FR-002). The file is counted and emitted
// even when it holds no valid records, so callers tracking the walked file
// set see empty files too.
func (w *walker) readFile(rel string) error {
	file, err := os.Open(filepath.Join(w.root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("build walk: open day file %s: %w", rel, err)
	}
	// Closing drops the handle — and releases the shared lock — on every
	// exit path, the lock-skip path included. A read-only descriptor's
	// close has no failure mode the caller could act on, so its error is
	// discarded as this reader's callers have always done.
	defer file.Close()
	if err := lockDayFile(file, w.lockWait); err != nil {
		if errors.Is(err, errDayFileLockWaitElapsed) {
			w.result.SkippedLockedFiles++
			w.warn.Warn("walk: skipping locked day file", "file", rel, "waited", w.lockWait)
			return nil
		}
		return fmt.Errorf("build walk: lock day file %s: %w", rel, err)
	}
	w.result.DayFiles++
	records, err := w.readDayFile(file, rel)
	if err != nil {
		return err
	}
	if w.onFile == nil {
		return nil
	}
	if err := w.onFile(rel, records); err != nil {
		return fmt.Errorf("build walk: emit day file %s: %w", rel, err)
	}
	return nil
}

// lockDayFile acquires a shared flock(2) lock on the open day file,
// retrying non-blocking attempts until the lock is granted or wait elapses.
// It returns errDayFileLockWaitElapsed when the wait elapses — the caller's
// signal to skip the file for this pass — and wraps any other failure;
// contention (EWOULDBLOCK) and interruption (EINTR) are the two retryable
// outcomes. A wait of zero performs a single attempt: the deadline has
// already passed.
func lockDayFile(file *os.File, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("flock shared non-blocking: %w", err)
		}
		if !time.Now().Before(deadline) {
			return errDayFileLockWaitElapsed
		}
		time.Sleep(dayFileLockRetryInterval)
	}
}

// readDayFile reads and validates the open, shared-locked day file at rel
// line by line, returning its valid records in file order. The shared lock
// is held for the whole read; the caller releases it by closing the file
// once this pass through the records is complete. The first
// maxPerFileLineWarnings rejected lines are warned individually with their
// line numbers; a file that rejected at least one line gets one summary
// warning naming its rejected total (FR-007). A final line without its
// newline is read like any other — validation decides whether it is a
// complete record or a torn write.
func (w *walker) readDayFile(file *os.File, rel string) ([]rawrecord.MessageRecord, error) {
	var (
		records  []rawrecord.MessageRecord
		rejected int
		warned   int
		lineNo   int
	)
	reader := bufio.NewReader(file)
	for {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, fmt.Errorf("build walk: read day file %s: %w", rel, readErr)
		}
		if len(line) > 0 {
			lineNo++
			if err := rawrecord.ValidateBytes(line); err != nil {
				rejected++
				w.result.RejectedLines++
				if warned < maxPerFileLineWarnings {
					warned++
					w.warn.Warn("walk: rejected record line",
						"file", rel, "line", lineNo, "reason", rejectReason(line))
				}
			} else {
				var record rawrecord.MessageRecord
				if err := json.Unmarshal(line, &record); err != nil {
					// Unreachable for a line that passed ValidateBytes:
					// the schema admits only shapes encoding/json
					// decodes. Failing loudly here reports contract
					// drift instead of silently dropping records.
					return nil, fmt.Errorf("build walk: day file %s line %d: decode validated record: %w", rel, lineNo, err)
				}
				records = append(records, record)
				w.result.Records++
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	if rejected > 0 {
		w.filesRejected++
		w.warn.Warn("walk: file rejected-line summary", "file", rel, "rejected", rejected)
	}
	return records, nil
}

// skipSymlink records one unconditionally skipped symbolic link: the skip
// never follows the link regardless of its target (FR-002), so path is
// purely a name for the warning, never a path to resolve.
func (w *walker) skipSymlink(path string) {
	w.result.SkippedSymlinks++
	w.warn.Warn("walk: skipping symbolic link", "path", path)
}

// warnSummary emits the one build-wide rejected-line summary (FR-007) when
// any line was rejected; a clean walk emits no summary.
func (w *walker) warnSummary() {
	if w.result.RejectedLines == 0 {
		return
	}
	w.warn.Warn("walk: build rejected-line summary",
		"rejected", w.result.RejectedLines, "files", w.filesRejected)
}

// relPath renders path — a path under the raw root — as the walk's display
// and callback form: a slash-separated path relative to the root, the same
// key form the build-state sidecar's files map uses. A path that cannot be
// relativized (only the root itself) falls back to its cleaned input.
func (w *walker) relPath(path string) string {
	rel, err := filepath.Rel(w.root, path)
	if err != nil {
		return filepath.ToSlash(filepath.Clean(path))
	}
	return filepath.ToSlash(rel)
}

// rejectReason derives the content-free rejection category of line: a line
// that is not one JSON value — garbage, a torn append, trailing data — is a
// decode rejection; a valid JSON value that fails the record schema is a
// schema rejection. json.Valid accepts the same leading and trailing
// whitespace ValidateBytes does, so the two never disagree on a line the
// schema rejected.
func rejectReason(line []byte) string {
	if json.Valid(line) {
		return rejectReasonSchema
	}
	return rejectReasonDecode
}

// isDayFileName reports whether name is a day-file filename: a non-empty
// stem plus the .jsonl extension. The stem check keeps the hidden file
// ".jsonl" — whose filepath.Ext is the whole name — from counting.
func isDayFileName(name string) bool {
	return len(name) > len(dayFileExt) && filepath.Ext(name) == dayFileExt
}

// newBuildWarner returns the charmbracelet logger the build package's
// warnings flow through (CS-008), mirroring pkg/ingest's newLogger seam:
// warnings go to the caller-injected writer — os.Stderr by default — so
// tests capture them without subprocesses. Walk and ReadBuildState both
// emit through it, keeping one warning format across the package.
func newBuildWarner(out io.Writer) *log.Logger {
	logger := log.New(out)
	logger.SetLevel(log.InfoLevel)
	return logger
}
