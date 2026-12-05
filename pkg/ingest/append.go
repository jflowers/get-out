package ingest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// Sentinel errors for the symlink-defense walk (data-model.md §6, FR-014,
// SC-007). The batch handler maps them to RecordError codes via errors.Is:
// errPathSymlink → path_symlink, errPathNotDir → path_not_dir. They carry no
// record content (FR-014); the wrapping error names only the derived path,
// whose components are the validated identifiers of the dedup key.
var (
	// errPathSymlink marks an existing path component — directory or day
	// file — that is a symlink. The walk never follows it: opening a
	// symlinked day file with O_APPEND would write outside the archive.
	errPathSymlink = errors.New("path component is a symlink")

	// errPathNotDir marks an existing path component that is neither the
	// expected kind: a non-directory where the tree needs a directory, or
	// a non-regular file (FIFO, device, socket, directory) where the
	// archive needs a day file.
	errPathNotDir = errors.New("path component is not the expected kind")
)

// appender is the sole writer to the raw/ tree's day files: it turns
// validated records into append-only, fsync-durable JSONL lines
// (data-model.md §3, FR-004 through FR-009). It owns the write sequence —
// per-file lock, symlink-defense walk, MkdirAll, O_APPEND open, line
// writes, exactly one fsync per file per request, close — and never
// temp-and-renames or rewrites an existing byte: the archive is
// write-once-read-many, and edits arrive as new records, not file edits.
//
// An appender is bound to one resolved archive root (absolute and
// symlink-free by NewServer's startup check) and one lock registry, and is
// safe for concurrent use.
type appender struct {
	root  string
	locks *locks

	// syncFile, when non-nil, replaces f.Sync as the day-file flush in
	// appendFileDedup. It exists so same-package tests can count flushes
	// and pin FR-008's one-fsync-per-file accounting without a
	// package-level func var (CS-007); production leaves it nil and the
	// flush is a plain f.Sync.
	syncFile func(f *os.File) error
}

// newAppender returns an appender writing under the resolved archive root
// root, serializing same-file writes through l. Both arguments come from
// the Server's startup resolution, so the appender never re-resolves the
// root per request.
func newAppender(root string, l *locks) *appender {
	return &appender{root: root, locks: l}
}

// resolveRecord derives a record's archive-relative day-file path and
// canonical JSONL line. The path comes from rawrecord.RecordPath — pure,
// slash-separated, and validated against the ^[A-Z0-9]+$ identity rule —
// and the line is the record's raw JSON bytes exactly as received plus
// the trailing newline: the bytes were validated, not re-marshaled, so
// what the collector signed off on is what lands on disk (FR-007). An
// identifier that fails the pattern returns an error wrapping
// rawrecord.ErrInvalidID for the handler to count as invalid_id.
func (a *appender) resolveRecord(rec *rawrecord.MessageRecord, raw json.RawMessage) (string, []byte, error) {
	rel, err := rawrecord.RecordPath(rec)
	if err != nil {
		return "", nil, err
	}
	line := make([]byte, 0, len(raw)+1)
	line = append(line, raw...)
	line = append(line, '\n')
	return rel, line, nil
}

// recordCandidate is one accepted-path record awaiting its durable-write
// decision: its array index in the request, its canonical JSONL line, and
// its rawrecord dedup key. The handler resolves and validates records;
// the appender decides accepted-versus-duplicate per candidate inside the
// day file's lock, where the on-disk key set is current (FR-010, US2).
type recordCandidate struct {
	index int
	line  []byte
	key   string
}

// recordOutcome is a candidate's dedup decision.
type recordOutcome int

const (
	// outcomeAccepted marks a candidate appended and fsync'd.
	outcomeAccepted recordOutcome = iota

	// outcomeDuplicate marks a candidate whose dedup key was already
	// stored — on disk or earlier in the same batch — so nothing was
	// written for it (FR-010).
	outcomeDuplicate
)

// appendBatchDedup writes every candidate group under its day file's
// per-file lock with the dedup check inside the lock (T020: the lock
// spans scan → check → append → fsync, so two concurrent POSTs cannot
// both pass the scan and double-write the same key), in deterministic
// (sorted) path order, and reports each candidate's outcome plus the
// per-file durable progress of this request's records (data-model.md
// §2). The durable map carries an entry for every file in groups —
// fsync'd files count their records, failed or unreached files count
// zero — which is exactly the files[] a 500 body reports.
//
// A cancelled context aborts before opening the next file
// (data-model.md §9): outcomes already decided stand, files already
// fsync'd stay durable, and the error is returned so the handler
// answers 500 with the durable map rather than acknowledging an
// unfinished batch.
func (a *appender) appendBatchDedup(ctx context.Context, groups map[string][]recordCandidate) (map[int]recordOutcome, map[string]int, error) {
	outcomes := make(map[int]recordOutcome, len(groups))
	durable := make(map[string]int, len(groups))
	for rel := range groups {
		durable[rel] = 0
	}

	// Sorted order keeps a multi-file failure deterministic: the same
	// batch replayed after a 500 re-attempts the same files in the same
	// order, which the integration tests rely on and the audit trail
	// benefits from.
	rels := make([]string, 0, len(groups))
	for rel := range groups {
		rels = append(rels, rel)
	}
	sort.Strings(rels)

	for _, rel := range rels {
		if err := ctx.Err(); err != nil {
			return outcomes, durable, fmt.Errorf("ingest: append batch: %w", err)
		}
		fileOutcomes, n, err := a.appendFileDedup(rel, groups[rel])
		for index, outcome := range fileOutcomes {
			outcomes[index] = outcome
		}
		if err != nil {
			return outcomes, durable, err
		}
		durable[rel] = n
	}
	return outcomes, durable, nil
}

// appendFileDedup performs one day file's dedup-and-write sequence under
// its per-file lock (FR-009, T020): symlink-defense walk, scan of the
// existing file's dedup keys (skipping a torn final line), MkdirAll of
// missing directories, open with O_APPEND|O_CREATE|O_WRONLY, then per
// candidate in request order — a key already seen (on disk or in this
// batch) counts as a duplicate and writes nothing, a new key appends its
// line and joins the seen set — exactly one Sync after the request's
// last appended line for this file (FR-008), then Close. A failure at
// any step leaves the file un-fsynced — its durable count stays zero —
// and returns the wrapped error; earlier files are not rolled back,
// because an append-only store never un-writes.
func (a *appender) appendFileDedup(rel string, cands []recordCandidate) (map[int]recordOutcome, int, error) {
	mu := a.locks.get(rel)
	mu.Lock()
	defer mu.Unlock()

	abs := filepath.Join(a.root, filepath.FromSlash(rel))
	if err := a.checkPath(rel); err != nil {
		return nil, 0, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), rawrecord.DirPerm); err != nil {
		return nil, 0, fmt.Errorf("ingest: create day directory %s: %w", rel, err)
	}

	// The seen set starts as the file's stored keys so both on-disk and
	// within-batch duplicates resolve against one set (T018); every
	// appended line's key joins it as it is written.
	seen, err := scanDedupKeys(abs)
	if err != nil {
		return nil, 0, err
	}

	f, err := os.OpenFile(abs, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rawrecord.FilePerm)
	if err != nil {
		return nil, 0, fmt.Errorf("ingest: open day file %s: %w", rel, err)
	}

	outcomes := make(map[int]recordOutcome, len(cands))
	appended := 0
	for _, cand := range cands {
		if _, dup := seen[cand.key]; dup {
			outcomes[cand.index] = outcomeDuplicate
			continue
		}
		if _, err := f.Write(cand.line); err != nil {
			_ = f.Close()
			return outcomes, 0, fmt.Errorf("ingest: append record to %s: %w", rel, err)
		}
		seen[cand.key] = struct{}{}
		outcomes[cand.index] = outcomeAccepted
		appended++
	}

	// One fsync per file per request (FR-008): the batch's new lines for
	// this file become durable together, and a batch touching many files
	// costs one Sync each rather than one per record. A fully duplicate
	// batch writes nothing and syncs nothing — the file is untouched
	// (FR-010's "replay writes nothing the second time").
	if appended > 0 {
		var err error
		if a.syncFile != nil {
			err = a.syncFile(f)
		} else {
			err = f.Sync()
		}
		if err != nil {
			_ = f.Close()
			return outcomes, 0, fmt.Errorf("ingest: fsync day file %s: %w", rel, err)
		}
	}
	if err := f.Close(); err != nil {
		return outcomes, 0, fmt.Errorf("ingest: close day file %s: %w", rel, err)
	}
	return outcomes, appended, nil
}

// scanDedupKeys reads an existing day file's dedup keys for the append
// path's seen-set (T017). Every line is validated with
// rawrecord.ValidateBytes before its key is extracted: a torn final
// write — the only invalid line the append-only contract permits — is
// skipped, as is any other invalid line, defensively, so a corrupt line
// can at worst cause a duplicate append, never a lost record. The file
// is opened read-only; a missing file is an empty key set.
func scanDedupKeys(abs string) (map[string]struct{}, error) {
	f, err := os.Open(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]struct{}{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ingest: scan day file: %w", err)
	}
	defer f.Close()

	keys := make(map[string]struct{})
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			// A final line without its newline is the canonical torn
			// write; ValidateBytes also rejects it, so the same skip
			// applies as for any invalid line.
			trimmed := line
			if trimmed[len(trimmed)-1] == '\n' {
				trimmed = trimmed[:len(trimmed)-1]
			}
			if rawrecord.ValidateBytes(trimmed) == nil {
				var rec rawrecord.MessageRecord
				if json.Unmarshal(trimmed, &rec) == nil {
					keys[rawrecord.DedupKey(&rec)] = struct{}{}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return keys, nil
			}
			return nil, fmt.Errorf("ingest: scan day file: %w", err)
		}
	}
}

// readFileBytes returns the day file's current bytes. It exists for the
// append-only invariant tests (T019), which compare a request's
// before-and-after bytes to assert the file only ever grows by
// appending — never rewrites, truncates, or compacts prior lines
// (SC-004, FR-012).
func (a *appender) readFileBytes(rel string) ([]byte, error) {
	return os.ReadFile(filepath.Join(a.root, filepath.FromSlash(rel)))
}

// checkPath is the symlink defense of data-model.md §6 (FR-014, SC-007):
// before any directory is created or file opened, every existing
// component of the derived path under the resolved archive root is
// examined with os.Lstat — which does not follow symlinks — and the walk
// rejects a symlink component (never following it, never deleting it)
// and a component of the wrong kind. The walk stops at the first
// non-existent component: everything below it will be created by
// MkdirAll with the archive's own permissions, so no existing symlink
// can be reached below that point.
//
// TOCTOU note (data-model.md §6): the check-to-open window is closed for
// ingest-internal writers by the per-file lock taken before the walk, and
// the resolved root's 0700 owner-controlled permissions mitigate
// out-of-process writers; a hostile process with the archive owner's
// identity planting a symlink between Lstat and OpenFile is outside the
// threat model.
func (a *appender) checkPath(rel string) error {
	segs := strings.Split(path.Clean("/"+rel), "/")
	// segs[0] is "" from the leading slash; directory components are all
	// but the file's base name.
	dir := a.root
	for _, seg := range segs[1 : len(segs)-1] {
		dir = filepath.Join(dir, seg)
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			// First missing component: the remainder of the tree is
			// created by MkdirAll, so no existing component below can
			// be a symlink. The day file cannot exist either when its
			// parent does not.
			return nil
		}
		if err != nil {
			return fmt.Errorf("ingest: stat path component %s: %w", rel, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("ingest: %s: %w", rel, errPathSymlink)
		}
		if !info.IsDir() {
			return fmt.Errorf("ingest: %s: %w", rel, errPathNotDir)
		}
	}

	file := filepath.Join(a.root, filepath.FromSlash(rel))
	info, err := os.Lstat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("ingest: stat day file %s: %w", rel, err)
	}
	// An existing day file must be a regular file: a symlink would
	// redirect O_APPEND writes outside the archive, and a FIFO, device,
	// socket, or directory is not a JSONL day file.
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("ingest: day file %s: %w", rel, errPathSymlink)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("ingest: day file %s: %w", rel, errPathNotDir)
	}
	return nil
}
