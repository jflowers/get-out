package build

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// evalArchiveRoot returns a symlink-resolved temporary directory for use as
// a fixture archive root, so day-file keys derived from fixture paths are
// stable on platforms whose temp dir is a symlink (macOS /var).
func evalArchiveRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir symlinks: %v", err)
	}
	return root
}

// dayKey derives the sidecar's Files-map key form — the raw-root-relative
// slash path — for a fixture day file path.
func dayKey(t *testing.T, root, dayFile string) string {
	t.Helper()
	if !filepath.IsAbs(dayFile) {
		return filepath.ToSlash(dayFile)
	}
	rel, err := filepath.Rel(root, dayFile)
	if err != nil {
		t.Fatalf("day file %s outside archive root %s: %v", dayFile, root, err)
	}
	return filepath.ToSlash(rel)
}

// seedDayFile creates a fixture over a resolved archive root with one
// message persisted to its day file. It returns the fixture, the day file's
// path, and the day file's sidecar key.
func seedDayFile(t *testing.T) (fx *Fixture, dayFile, key string) {
	t.Helper()
	root := evalArchiveRoot(t)
	fx, err := NewFixture(root, t.TempDir())
	if err != nil {
		t.Fatalf("new fixture: %v", err)
	}
	rec, err := fx.Record(RecordSpec{
		TeamID:         "T01",
		ConversationID: "C03",
		TS:             "1765000000.000100",
		User:           "U01",
		Text:           "first message",
		CollectedAt:    "2025-12-06T12:00:00Z",
	})
	if err != nil {
		t.Fatalf("build first record: %v", err)
	}
	// Record's write behavior is not part of its documented contract;
	// Append guarantees the record is persisted to the day file either way.
	if err := fx.Append(rec); err != nil {
		t.Fatalf("append first record: %v", err)
	}
	dayFile, err = fx.DayFile("T01", "C03", "1765000000.000100")
	if err != nil {
		t.Fatalf("resolve day file: %v", err)
	}
	return fx, dayFile, dayKey(t, root, dayFile)
}

func TestFingerprintFile_RecordsStatAndContentHash(t *testing.T) {
	_, dayFile, _ := seedDayFile(t)

	fp, err := FingerprintFile(dayFile)
	if err != nil {
		t.Fatalf("FingerprintFile(%q): %v", dayFile, err)
	}

	info, err := os.Stat(dayFile)
	if err != nil {
		t.Fatalf("stat day file: %v", err)
	}
	if fp.ModTime != info.ModTime().UnixNano() {
		t.Errorf("ModTime = %d, want %d", fp.ModTime, info.ModTime().UnixNano())
	}
	if fp.Size != info.Size() {
		t.Errorf("Size = %d, want %d", fp.Size, info.Size())
	}

	content, err := os.ReadFile(dayFile)
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	sum := sha256.Sum256(content)
	if want := hex.EncodeToString(sum[:]); fp.Hash != want {
		t.Errorf("Hash = %q, want %q", fp.Hash, want)
	}
}

func TestFingerprintFile_WrapsMissingPathError(t *testing.T) {
	root := evalArchiveRoot(t)
	missing := filepath.Join(root, "T9", "C9", "2026", "12", "06.jsonl")

	_, err := FingerprintFile(missing)
	if err == nil {
		t.Fatalf("FingerprintFile(%q) succeeded, want error", missing)
	}
	if !strings.Contains(err.Error(), missing) {
		t.Errorf("error %q does not mention path %q", err, missing)
	}
}

func TestCompareFiles_ClassifiesNewFiles(t *testing.T) {
	_, dayFile, key := seedDayFile(t)
	fp, err := FingerprintFile(dayFile)
	if err != nil {
		t.Fatalf("FingerprintFile: %v", err)
	}
	current := map[string]FileFingerprint{key: fp}

	const otherKey = "raw/T9/C9/2026/12/01.jsonl"
	cases := []struct {
		name        string
		prev        *BuildState
		wantDeleted []string
	}{
		{
			name: "no prior build state",
			prev: nil,
		},
		{
			name: "prior state with nil files map",
			prev: &BuildState{Version: 1},
		},
		{
			name: "prior state missing the key",
			prev: &BuildState{Version: 1, Files: map[string]FileFingerprint{
				otherKey: {ModTime: 1, Size: 1, Hash: "deadbeef"},
			}},
			wantDeleted: []string{otherKey},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := CompareFiles(current, tc.prev)
			if got, want := cs.New, []string{key}; !reflect.DeepEqual(got, want) {
				t.Errorf("New = %v, want %v", got, want)
			}
			if len(cs.Changed) != 0 {
				t.Errorf("Changed = %v, want empty", cs.Changed)
			}
			if len(cs.Unchanged) != 0 {
				t.Errorf("Unchanged = %v, want empty", cs.Unchanged)
			}
			// CompareFiles returns non-nil empty slices; normalize the
			// expectation so nil and empty compare equal.
			wantDeleted := tc.wantDeleted
			if wantDeleted == nil {
				wantDeleted = []string{}
			}
			if got, want := cs.Deleted, wantDeleted; !reflect.DeepEqual(got, want) {
				t.Errorf("Deleted = %v, want %v", got, want)
			}
		})
	}
}

func TestCompareFiles_StatFastPathSkipsHash(t *testing.T) {
	const key = "raw/T01/C01/2026/12/01.jsonl"
	cases := []struct {
		name      string
		cur, prev FileFingerprint
	}{
		{
			name: "empty hashes in both",
			cur:  FileFingerprint{ModTime: 1000, Size: 42},
			prev: FileFingerprint{ModTime: 1000, Size: 42},
		},
		{
			// Divergent hashes with identical stat prove the fast path
			// never consults Hash: a hash-comparing implementation would
			// classify this Changed instead of Unchanged.
			name: "divergent hashes ignored when stat matches",
			cur:  FileFingerprint{ModTime: 1000, Size: 42, Hash: "aaaa"},
			prev: FileFingerprint{ModTime: 1000, Size: 42, Hash: "bbbb"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := CompareFiles(
				map[string]FileFingerprint{key: tc.cur},
				&BuildState{Files: map[string]FileFingerprint{key: tc.prev}},
			)
			if got, want := cs.Unchanged, []string{key}; !reflect.DeepEqual(got, want) {
				t.Errorf("Unchanged = %v, want %v", got, want)
			}
			if len(cs.New) != 0 {
				t.Errorf("New = %v, want empty", cs.New)
			}
			if len(cs.Changed) != 0 {
				t.Errorf("Changed = %v, want empty", cs.Changed)
			}
			if len(cs.Deleted) != 0 {
				t.Errorf("Deleted = %v, want empty", cs.Deleted)
			}
		})
	}
}

func TestCompareFiles_HashGateResolvesStatDifferences(t *testing.T) {
	const key = "raw/T01/C01/2026/12/01.jsonl"
	cases := []struct {
		name              string
		cur, prev         FileFingerprint
		wantChangedBucket bool
	}{
		{
			name: "mtime differs and hash matches is jitter",
			cur:  FileFingerprint{ModTime: 2000, Size: 42, Hash: "same"},
			prev: FileFingerprint{ModTime: 1000, Size: 42, Hash: "same"},
		},
		{
			name: "size differs and hash matches is jitter",
			cur:  FileFingerprint{ModTime: 1000, Size: 43, Hash: "same"},
			prev: FileFingerprint{ModTime: 1000, Size: 42, Hash: "same"},
		},
		{
			name:              "mtime and hash differ is changed",
			cur:               FileFingerprint{ModTime: 2000, Size: 42, Hash: "new"},
			prev:              FileFingerprint{ModTime: 1000, Size: 42, Hash: "old"},
			wantChangedBucket: true,
		},
		{
			name:              "size and hash differ is changed",
			cur:               FileFingerprint{ModTime: 1000, Size: 99, Hash: "new"},
			prev:              FileFingerprint{ModTime: 1000, Size: 42, Hash: "old"},
			wantChangedBucket: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := CompareFiles(
				map[string]FileFingerprint{key: tc.cur},
				&BuildState{Files: map[string]FileFingerprint{key: tc.prev}},
			)
			if tc.wantChangedBucket {
				if got, want := cs.Changed, []string{key}; !reflect.DeepEqual(got, want) {
					t.Errorf("Changed = %v, want %v", got, want)
				}
				if len(cs.Unchanged) != 0 {
					t.Errorf("Unchanged = %v, want empty", cs.Unchanged)
				}
			} else {
				if got, want := cs.Unchanged, []string{key}; !reflect.DeepEqual(got, want) {
					t.Errorf("Unchanged = %v, want %v", got, want)
				}
				if len(cs.Changed) != 0 {
					t.Errorf("Changed = %v, want empty", cs.Changed)
				}
			}
			if len(cs.New) != 0 {
				t.Errorf("New = %v, want empty", cs.New)
			}
			if len(cs.Deleted) != 0 {
				t.Errorf("Deleted = %v, want empty", cs.Deleted)
			}
		})
	}
}

func TestCompareFiles_MtimeJitterKeepsFileUnchanged(t *testing.T) {
	_, dayFile, key := seedDayFile(t)

	before, err := FingerprintFile(dayFile)
	if err != nil {
		t.Fatalf("fingerprint before jitter: %v", err)
	}
	// Touch the file: content is untouched, only mtime moves.
	touched := time.Unix(0, before.ModTime).Add(time.Minute)
	if err := os.Chtimes(dayFile, touched, touched); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	after, err := FingerprintFile(dayFile)
	if err != nil {
		t.Fatalf("fingerprint after jitter: %v", err)
	}
	// Preconditions: the touch took effect and content is byte-identical,
	// so an Unchanged classification must come from the hash gate.
	if after.ModTime == before.ModTime {
		t.Fatalf("os.Chtimes did not change mtime; test would be vacuous")
	}
	if after.Hash != before.Hash {
		t.Fatalf("content hash changed from %q to %q; fixture wrote during the touch", before.Hash, after.Hash)
	}

	cs := CompareFiles(
		map[string]FileFingerprint{key: after},
		&BuildState{Files: map[string]FileFingerprint{key: before}},
	)
	if got, want := cs.Unchanged, []string{key}; !reflect.DeepEqual(got, want) {
		t.Errorf("Unchanged = %v, want %v", got, want)
	}
	if len(cs.New) != 0 {
		t.Errorf("New = %v, want empty", cs.New)
	}
	if len(cs.Changed) != 0 {
		t.Errorf("Changed = %v, want empty", cs.Changed)
	}
	if len(cs.Deleted) != 0 {
		t.Errorf("Deleted = %v, want empty", cs.Deleted)
	}
}

func TestCompareFiles_ChangedContentIsChanged(t *testing.T) {
	fx, dayFile, key := seedDayFile(t)

	before, err := FingerprintFile(dayFile)
	if err != nil {
		t.Fatalf("fingerprint before append: %v", err)
	}
	// A second message one second later lands in the same UTC day file.
	second, err := fx.Record(RecordSpec{
		TeamID:         "T01",
		ConversationID: "C03",
		TS:             "1765000001.000200",
		User:           "U02",
		Text:           "second message with different bytes",
		CollectedAt:    "2025-12-06T12:00:01Z",
	})
	if err != nil {
		t.Fatalf("build second record: %v", err)
	}
	if err := fx.Append(second); err != nil {
		t.Fatalf("append second record: %v", err)
	}
	after, err := FingerprintFile(dayFile)
	if err != nil {
		t.Fatalf("fingerprint after append: %v", err)
	}
	// Precondition: the append really changed the content.
	if after.Hash == before.Hash {
		t.Fatalf("content hash unchanged after appending a record; test would be vacuous")
	}

	cs := CompareFiles(
		map[string]FileFingerprint{key: after},
		&BuildState{Files: map[string]FileFingerprint{key: before}},
	)
	if got, want := cs.Changed, []string{key}; !reflect.DeepEqual(got, want) {
		t.Errorf("Changed = %v, want %v", got, want)
	}
	if len(cs.New) != 0 {
		t.Errorf("New = %v, want empty", cs.New)
	}
	if len(cs.Unchanged) != 0 {
		t.Errorf("Unchanged = %v, want empty", cs.Unchanged)
	}
	if len(cs.Deleted) != 0 {
		t.Errorf("Deleted = %v, want empty", cs.Deleted)
	}
}

func TestCompareFiles_DeletedFilesAreRetainedNotPurged(t *testing.T) {
	_, dayFile, key := seedDayFile(t)

	before, err := FingerprintFile(dayFile)
	if err != nil {
		t.Fatalf("fingerprint before delete: %v", err)
	}
	if err := os.Remove(dayFile); err != nil {
		t.Fatalf("remove day file: %v", err)
	}

	// The walk no longer emits the file, so the current map is empty.
	cs := CompareFiles(map[string]FileFingerprint{}, &BuildState{Files: map[string]FileFingerprint{key: before}})
	if got, want := cs.Deleted, []string{key}; !reflect.DeepEqual(got, want) {
		t.Errorf("Deleted = %v, want %v", got, want)
	}
	if len(cs.New) != 0 {
		t.Errorf("New = %v, want empty", cs.New)
	}
	if len(cs.Changed) != 0 {
		t.Errorf("Changed = %v, want empty", cs.Changed)
	}
	if len(cs.Unchanged) != 0 {
		t.Errorf("Unchanged = %v, want empty", cs.Unchanged)
	}

	// Message retention is structural in this API (FR-003: deleted files
	// MUST NOT remove messages). Deleted only names paths absent from the
	// walk; ChangeSet carries exclusively path lists — no database handle,
	// callback, or error channel exists through which CompareFiles could
	// remove stored messages. Deletions are represented by tombstone
	// records (deleted: true), never by a missing day file.
	typ := reflect.TypeOf(ChangeSet{})
	if got, want := typ.NumField(), 4; got != want {
		t.Fatalf("ChangeSet has %d fields, want %d", got, want)
	}
	for _, field := range reflect.VisibleFields(typ) {
		if field.Type.Kind() != reflect.Slice || field.Type.Elem().Kind() != reflect.String {
			t.Errorf("ChangeSet field %s is %s, want a []string path list", field.Name, field.Type)
		}
	}
}

func TestCompareFiles_MixedTreeFillsAllBuckets(t *testing.T) {
	newKey := "raw/T01/C01/2026/12/01.jsonl"
	sameKey := "raw/T01/C01/2026/12/02.jsonl"   // stat fast path
	jitterKey := "raw/T01/C02/2026/12/03.jsonl" // hash gate resolves jitter
	changedKey := "raw/T02/C01/2026/12/04.jsonl"
	goneKey := "raw/T03/C01/2026/12/05.jsonl"

	current := map[string]FileFingerprint{
		newKey:     {ModTime: 1, Size: 10, Hash: "hash-new"},
		sameKey:    {ModTime: 5, Size: 20, Hash: "hash-same"},
		jitterKey:  {ModTime: 6, Size: 30, Hash: "hash-jitter"},
		changedKey: {ModTime: 7, Size: 40, Hash: "hash-changed-now"},
	}
	prev := &BuildState{Files: map[string]FileFingerprint{
		sameKey:    {ModTime: 5, Size: 20, Hash: "hash-same"},
		jitterKey:  {ModTime: 60, Size: 30, Hash: "hash-jitter"},
		changedKey: {ModTime: 7, Size: 41, Hash: "hash-changed-before"},
		goneKey:    {ModTime: 9, Size: 50, Hash: "hash-gone"},
	}}

	cs := CompareFiles(current, prev)

	if got, want := cs.New, []string{newKey}; !reflect.DeepEqual(got, want) {
		t.Errorf("New = %v, want %v", got, want)
	}
	if got, want := cs.Unchanged, []string{sameKey, jitterKey}; !reflect.DeepEqual(got, want) {
		t.Errorf("Unchanged = %v, want %v in lexical order", got, want)
	}
	if got, want := cs.Changed, []string{changedKey}; !reflect.DeepEqual(got, want) {
		t.Errorf("Changed = %v, want %v", got, want)
	}
	if got, want := cs.Deleted, []string{goneKey}; !reflect.DeepEqual(got, want) {
		t.Errorf("Deleted = %v, want %v", got, want)
	}
}
