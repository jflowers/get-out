package build

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// FingerprintFile computes the change-detection fingerprint of the file at
// path: the mtime in Unix nanoseconds and the size in bytes from stat(2),
// plus the hex-encoded SHA-256 of the file's content, streamed so day files
// of any size fingerprint in constant memory. Fingerprinting a whole tree
// costs one content read per file; CompareFiles' stat fast path avoids that
// read entirely for files whose mtime and size already match the sidecar.
func FingerprintFile(path string) (FileFingerprint, error) {
	info, err := os.Stat(path)
	if err != nil {
		return FileFingerprint{}, fmt.Errorf("fingerprint stat %s: %w", path, err)
	}
	h := sha256.New()
	f, err := os.Open(path)
	if err != nil {
		return FileFingerprint{}, fmt.Errorf("fingerprint open %s: %w", path, err)
	}
	// Read-only close: io.Copy has already consumed the content, so a
	// close failure cannot affect the computed fingerprint.
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return FileFingerprint{}, fmt.Errorf("fingerprint hash %s: %w", path, err)
	}
	return FileFingerprint{
		ModTime: info.ModTime().UnixNano(),
		Size:    info.Size(),
		Hash:    hex.EncodeToString(h.Sum(nil)),
	}, nil
}

// ChangeSet is the disjoint classification of raw-root-relative day file
// paths that CompareFiles derives by comparing the current raw/ tree's
// fingerprints against the previous build state's sidecar map. Every path
// appears in exactly one of the four slices, and each slice is sorted
// lexically so equal inputs always produce equal outputs.
type ChangeSet struct {
	// New lists paths present in the current tree but absent from the
	// previous build state. New files are treated as changed: their
	// records have never been applied to the database.
	New []string

	// Changed lists paths whose recorded mtime or size differs from the
	// sidecar and whose content hash differs too. The records of these
	// files must be re-applied.
	Changed []string

	// Unchanged lists paths that need no reprocessing: either mtime and
	// size both match the sidecar (the stat fast path — no content read),
	// or the stat differs but the content hash matches (mtime jitter).
	Unchanged []string

	// Deleted lists paths recorded in the previous build state but absent
	// from the current tree. Deleted is sidecar bookkeeping only: it marks
	// entries that are not carried into the next fingerprint set. It MUST
	// NOT trigger message removal from the database — raw records are
	// additive, and message deletion is represented by tombstone records
	// (deleted: true), never by a missing day file.
	Deleted []string
}

// CompareFiles classifies the current raw/ tree's day file fingerprints
// against the previous build state prev, returning the disjoint ChangeSet:
//
//   - prev is nil or has a nil Files map (no prior build): every current
//     path is New.
//   - A current path absent from prev.Files is New.
//   - A path whose mtime and size both match prev is Unchanged without any
//     content read — the comparison MUST NOT read file content for
//     unchanged files beyond stat(2).
//   - A path whose mtime or size differs is a change candidate: it is
//     Unchanged when its content hash equals the sidecar's hash (mtime
//     jitter) and Changed otherwise.
//   - A prev.Files path absent from current is Deleted. Deleted paths only
//     drop out of the next sidecar; messages previously applied from them
//     are retained.
//
// CompareFiles performs no I/O and never mutates its inputs.
func CompareFiles(current map[string]FileFingerprint, prev *BuildState) ChangeSet {
	cs := ChangeSet{
		New:       []string{},
		Changed:   []string{},
		Unchanged: []string{},
		Deleted:   []string{},
	}
	var prevFiles map[string]FileFingerprint
	if prev != nil {
		prevFiles = prev.Files
	}
	for path, cur := range current {
		pf, ok := prevFiles[path]
		if !ok {
			cs.New = append(cs.New, path)
			continue
		}
		if cur.ModTime == pf.ModTime && cur.Size == pf.Size {
			// Stat fast path: mtime and size match, so the content is
			// assumed identical and the hash is never consulted.
			cs.Unchanged = append(cs.Unchanged, path)
			continue
		}
		// Hash gate: stat differs, so the content hash decides whether
		// the stat difference is jitter (e.g. a touch) or a real change.
		if cur.Hash == pf.Hash {
			cs.Unchanged = append(cs.Unchanged, path)
		} else {
			cs.Changed = append(cs.Changed, path)
		}
	}
	for path := range prevFiles {
		if _, ok := current[path]; !ok {
			cs.Deleted = append(cs.Deleted, path)
		}
	}
	sort.Strings(cs.New)
	sort.Strings(cs.Changed)
	sort.Strings(cs.Unchanged)
	sort.Strings(cs.Deleted)
	return cs
}

// fingerprintTree walks the raw tree and returns every day file's current
// fingerprint plus the walk's counts — the cold pass a full rebuild runs
// before its populate walk (build-incremental FR-001's fallback ordering:
// the sidecar Full writes then describes a snapshot at or before the
// rebuild's reads, so a file changing between this pass and the populate
// walk differs from the recorded fingerprint and is re-detected by the
// next build, never silently skipped). The records themselves are
// discarded — this pass classifies, it never applies. A file skipped
// because its shared lock could not be acquired stays out of the map, so
// the sidecar never records it as processed and the next build picks it
// up.
func fingerprintTree(rawRoot string, lockWait time.Duration, warn io.Writer) (map[string]FileFingerprint, *WalkResult, error) {
	current := make(map[string]FileFingerprint)
	walkResult, err := Walk(WalkOptions{
		RawRoot:  rawRoot,
		LockWait: lockWait,
		Warn:     warn,
		OnFile: func(rel string, _ []rawrecord.MessageRecord) error {
			abs := filepath.Join(rawRoot, filepath.FromSlash(rel))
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
