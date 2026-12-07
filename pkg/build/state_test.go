package build

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newStateFixture returns an empty fixture for sidecar tests: the state
// layer touches only the database target, so the raw tree stays empty and
// the fixture supplies the canonical DBPath (dbFileName under TargetDir).
func newStateFixture(t *testing.T) *Fixture {
	t.Helper()
	f, err := NewFixture(resolvedTempDir(t), resolvedTempDir(t))
	if err != nil {
		t.Fatalf("new state fixture: %v", err)
	}
	return f
}

// resolvedTempDir returns a fresh symlink-resolved temporary directory: on
// macOS t.TempDir() sits behind the /var → /private/var symlink, so
// expected paths built from the returned root match the filesystem's real
// names.
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir symlinks: %v", err)
	}
	return dir
}

// stateSidecarPath returns the sidecar path build-incremental FR-002 pins
// for the fixture's canonical target: slack.db.build.json beside slack.db.
// The name is spelled out rather than derived from the production helper,
// so a drifted suffix fails this contract instead of silently following it.
func stateSidecarPath(f *Fixture) string {
	return filepath.Join(f.TargetDir, "slack.db.build.json")
}

// stateTestNow is the fixed clock sidecar tests inject: a build completion
// timestamp with nanosecond precision, so round-trips assert exact times
// rather than tolerances, and whose RFC 3339 form has no trailing zeros
// for time's marshaling to trim.
func stateTestNow() time.Time {
	return time.Date(2026, 12, 5, 9, 30, 0, 123456789, time.UTC)
}

// stateTestEmbeddingsUpdatedAt is the fixed embedding-pass completion time
// the embeddings sidecar tests inject — deliberately later than
// stateTestNow so a round-trip cannot pass by confusing the embedding
// pass's timestamp with the build's, and nanosecond-precise so round-trips
// assert exact times rather than tolerances.
func stateTestEmbeddingsUpdatedAt() time.Time {
	return time.Date(2026, 12, 5, 9, 31, 15, 987654321, time.UTC)
}

// stateTestFiles returns a fresh two-entry fingerprint map — distinct
// day-file paths and values — so round-trip assertions pin exact contents
// (TC-009) and no test shares mutable state (CS-007).
func stateTestFiles() map[string]FileFingerprint {
	return map[string]FileFingerprint{
		"T07FIXA/C07FIXA/2026/11/30.jsonl": {
			ModTime: 1796032800000000123,
			Size:    4096,
			Hash:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
		"T07FIXB/C07FIXC/2026/12/02.jsonl": {
			ModTime: 1796202000000000456,
			Size:    8192,
			Hash:    "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		},
	}
}

// writeSidecarBytes plants raw bytes at the sidecar path — the corrupt and
// pre-seeded fixtures of the fallback and replacement tests.
func writeSidecarBytes(t *testing.T, sidecar, content string) {
	t.Helper()
	if err := os.WriteFile(sidecar, []byte(content), FilePerm); err != nil {
		t.Fatalf("write sidecar %s: %v", sidecar, err)
	}
}

// assertStateFiles asserts state.Files equals want key for key.
func assertStateFiles(t *testing.T, state *BuildState, want map[string]FileFingerprint) {
	t.Helper()
	if state == nil {
		t.Fatalf("state is nil; want a present state")
	}
	if len(state.Files) != len(want) {
		t.Fatalf("Files holds %d entries, want %d", len(state.Files), len(want))
	}
	for path, fingerprint := range want {
		if got := state.Files[path]; got != fingerprint {
			t.Errorf("fingerprint %s = %+v, want %+v", path, got, fingerprint)
		}
	}
}

func TestSidecarPath_DerivesFromDatabasePath(t *testing.T) {
	cases := []struct {
		name string
		db   string
		want string
	}{
		{"canonical target", filepath.Join("archive", dbFileName), filepath.Join("archive", "slack.db.build.json")},
		{"custom database name", filepath.Join("data", "custom.db"), filepath.Join("data", "custom.db.build.json")},
		{"bare database name", dbFileName, "slack.db.build.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sidecarPath(tc.db); got != tc.want {
				t.Errorf("sidecarPath(%q) = %q, want %q", tc.db, got, tc.want)
			}
			// The temporary path carries the package's single
			// temp-awaiting-rename marker beside the sidecar.
			if got, want := sidecarTempPath(tc.want), tc.want+buildingSuffix; got != want {
				t.Errorf("sidecarTempPath(%q) = %q, want %q", tc.want, got, want)
			}
		})
	}
}

func TestWriteBuildState_RoundTripsThroughRead(t *testing.T) {
	f := newStateFixture(t)
	files := stateTestFiles()

	written, err := WriteBuildState(WriteBuildStateOptions{
		DB:    f.DBPath,
		Mode:  ModeIncremental,
		Files: files,
		Now:   stateTestNow,
	})
	if err != nil {
		t.Fatalf("WriteBuildState(%s): %v", f.DBPath, err)
	}
	// The writer stamps the mechanical fields; the caller's semantic
	// fields pass through untouched.
	if written.Version != BuildStateVersion {
		t.Errorf("written.Version = %d, want %d", written.Version, BuildStateVersion)
	}
	if !written.LastBuildAt.Equal(stateTestNow()) {
		t.Errorf("written.LastBuildAt = %s, want %s", written.LastBuildAt, stateTestNow())
	}
	if written.Mode != ModeIncremental {
		t.Errorf("written.Mode = %q, want %q", written.Mode, ModeIncremental)
	}
	assertStateFiles(t, written, files)

	// The sidecar lands at the FR-002-pinned name beside the database —
	// spelled out here so a drifted derivation fails the contract — with
	// the owner-only mode the durability rule requires, and the swap
	// leaves no temporary residue.
	sidecar := stateSidecarPath(f)
	assertFileMode(t, sidecar, FilePerm)
	assertAbsent(t, sidecarTempPath(sidecar))

	// The persisted document is the exact JSON contract FR-002 pins.
	raw, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatalf("read sidecar %s: %v", sidecar, err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode sidecar document: %v", err)
	}
	if got, want := string(doc["version"]), "1"; got != want {
		t.Errorf("persisted version = %s, want %s", got, want)
	}
	if got, want := string(doc["last_build_at"]), `"2026-12-05T09:30:00.123456789Z"`; got != want {
		t.Errorf("persisted last_build_at = %s, want %s", got, want)
	}
	if got, want := string(doc["mode"]), `"incremental"`; got != want {
		t.Errorf("persisted mode = %s, want %s", got, want)
	}
	var docFiles map[string]FileFingerprint
	if err := json.Unmarshal(doc["files"], &docFiles); err != nil {
		t.Fatalf("decode sidecar files: %v", err)
	}
	if len(docFiles) != len(files) {
		t.Fatalf("persisted files holds %d entries, want %d", len(docFiles), len(files))
	}
	for path, want := range files {
		if got := docFiles[path]; got != want {
			t.Errorf("persisted fingerprint %s = %+v, want %+v", path, got, want)
		}
	}
	if raw[len(raw)-1] != '\n' {
		t.Errorf("sidecar does not end in a newline")
	}

	// Reading a present, valid sidecar returns the same state with no
	// warning.
	var warnings strings.Builder
	read, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: &warnings})
	if err != nil {
		t.Fatalf("ReadBuildState(%s): %v", f.DBPath, err)
	}
	if read.Version != BuildStateVersion {
		t.Errorf("read.Version = %d, want %d", read.Version, BuildStateVersion)
	}
	if !read.LastBuildAt.Equal(stateTestNow()) {
		t.Errorf("read.LastBuildAt = %s, want %s", read.LastBuildAt, stateTestNow())
	}
	if read.Mode != ModeIncremental {
		t.Errorf("read.Mode = %q, want %q", read.Mode, ModeIncremental)
	}
	assertStateFiles(t, read, files)
	if warnings.Len() != 0 {
		t.Errorf("reading a valid sidecar warned: %s", warnings.String())
	}
}

func TestWriteBuildState_NilFilesWritesEmptyObject(t *testing.T) {
	f := newStateFixture(t)

	written, err := WriteBuildState(WriteBuildStateOptions{
		DB:   f.DBPath,
		Mode: ModeFull,
		Now:  stateTestNow,
	})
	if err != nil {
		t.Fatalf("WriteBuildState(%s): %v", f.DBPath, err)
	}
	if len(written.Files) != 0 {
		t.Errorf("written.Files holds %d entries, want 0", len(written.Files))
	}

	// An empty raw tree is a successful rebuild of an empty database
	// (build-full-rebuild FR-010): its sidecar still records a files
	// object — never JSON null — so no reader special-cases a missing
	// map.
	raw, err := os.ReadFile(stateSidecarPath(f))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode sidecar document: %v", err)
	}
	if got := string(doc["files"]); got != "{}" {
		t.Errorf("persisted files = %s, want {}", got)
	}

	read, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: io.Discard})
	if err != nil {
		t.Fatalf("ReadBuildState(%s): %v", f.DBPath, err)
	}
	if read == nil || len(read.Files) != 0 {
		t.Errorf("read state = %+v, want a present state with no files", read)
	}
}

func TestWriteBuildState_EmbeddingsFieldsRoundTrip(t *testing.T) {
	f := newStateFixture(t)
	files := stateTestFiles()
	updatedAt := stateTestEmbeddingsUpdatedAt()

	// The partial-failure shape of 009 data-model §4: a model, dimension
	// count, and normalization marker were attempted, at least one batch
	// failed (here a lock-renewal failure carrying its content-free
	// cause), and the embedding pass finished at its own timestamp —
	// distinct from the build's completion time.
	written, err := WriteBuildState(WriteBuildStateOptions{
		DB:                      f.DBPath,
		Mode:                    ModeIncremental,
		Files:                   files,
		Now:                     stateTestNow,
		EmbeddingsModel:         "granite-embedding:30m",
		EmbeddingsDimensions:    768,
		EmbeddingsNormalization: "sanitize-v1",
		EmbeddingsIncomplete:    true,
		EmbeddingsError:         "renew build lock: lock expired",
		EmbeddingsUpdatedAt:     &updatedAt,
	})
	if err != nil {
		t.Fatalf("WriteBuildState(%s): %v", f.DBPath, err)
	}
	// The group passes through verbatim; only Version and LastBuildAt
	// are stamped.
	if written.EmbeddingsModel != "granite-embedding:30m" {
		t.Errorf("written.EmbeddingsModel = %q, want %q", written.EmbeddingsModel, "granite-embedding:30m")
	}
	if written.EmbeddingsDimensions != 768 {
		t.Errorf("written.EmbeddingsDimensions = %d, want 768", written.EmbeddingsDimensions)
	}
	if written.EmbeddingsNormalization != "sanitize-v1" {
		t.Errorf("written.EmbeddingsNormalization = %q, want %q", written.EmbeddingsNormalization, "sanitize-v1")
	}
	if !written.EmbeddingsIncomplete {
		t.Error("written.EmbeddingsIncomplete = false, want true")
	}
	if written.EmbeddingsError != "renew build lock: lock expired" {
		t.Errorf("written.EmbeddingsError = %q, want %q", written.EmbeddingsError, "renew build lock: lock expired")
	}
	if written.EmbeddingsUpdatedAt == nil || !written.EmbeddingsUpdatedAt.Equal(updatedAt) {
		t.Errorf("written.EmbeddingsUpdatedAt = %v, want %s", written.EmbeddingsUpdatedAt, updatedAt)
	}

	// The persisted document carries 009 data-model §4's keys. Which keys
	// the failure shape records is the wire contract — the group is
	// all-or-nothing — so it is asserted as presence on the decoded
	// document; the values are asserted through the typed read-back below
	// rather than byte-exact strings, so incidental serialization
	// formatting (key ordering, RFC 3339 precision) cannot break the test
	// (review-council finding 6).
	raw, err := os.ReadFile(stateSidecarPath(f))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode sidecar document: %v", err)
	}
	for _, key := range []string{
		"embeddings_model",
		"embeddings_dimensions",
		"embeddings_normalization",
		"embeddings_incomplete",
		"embeddings_error",
		"embeddings_updated_at",
	} {
		if _, ok := doc[key]; !ok {
			t.Errorf("persisted sidecar lacks %s; want the failure shape to record the whole embeddings group", key)
		}
	}

	// Reading back returns the same group with exact values, and the
	// rest of the sidecar is unaffected by it. The schema version stays
	// 1: the embeddings fields are additive, never a version bump, and a
	// sidecar carrying any other version decodes as unsupported — so a
	// nil read is a failed decode, not a zero group.
	read, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: io.Discard})
	if err != nil {
		t.Fatalf("ReadBuildState(%s): %v", f.DBPath, err)
	}
	if read == nil {
		t.Fatalf("ReadBuildState(%s) returned no state; want the decoded sidecar", f.DBPath)
	}
	if read.Version != BuildStateVersion {
		t.Errorf("read.Version = %d, want %d (the embeddings group is additive, never a version bump)", read.Version, BuildStateVersion)
	}
	if read.EmbeddingsModel != "granite-embedding:30m" {
		t.Errorf("read.EmbeddingsModel = %q, want %q", read.EmbeddingsModel, "granite-embedding:30m")
	}
	if read.EmbeddingsDimensions != 768 {
		t.Errorf("read.EmbeddingsDimensions = %d, want 768", read.EmbeddingsDimensions)
	}
	if read.EmbeddingsNormalization != "sanitize-v1" {
		t.Errorf("read.EmbeddingsNormalization = %q, want %q", read.EmbeddingsNormalization, "sanitize-v1")
	}
	if !read.EmbeddingsIncomplete {
		t.Error("read.EmbeddingsIncomplete = false, want true")
	}
	if read.EmbeddingsError != "renew build lock: lock expired" {
		t.Errorf("read.EmbeddingsError = %q, want %q", read.EmbeddingsError, "renew build lock: lock expired")
	}
	if read.EmbeddingsUpdatedAt == nil || !read.EmbeddingsUpdatedAt.Equal(updatedAt) {
		t.Errorf("read.EmbeddingsUpdatedAt = %v, want %s", read.EmbeddingsUpdatedAt, updatedAt)
	}
	assertStateFiles(t, read, files)
}

func TestWriteBuildState_EmbeddingsDisabledOmitsGroup(t *testing.T) {
	f := newStateFixture(t)

	// A build with embeddings disabled records no embeddings state (009
	// data-model §4 state transitions: fields absent, existing vectors
	// untouched): the zero-valued group plus omitempty persists none of
	// the keys, keeping the exact pre-009 field set.
	written, err := WriteBuildState(WriteBuildStateOptions{
		DB: f.DBPath, Mode: ModeFull, Files: stateTestFiles(), Now: stateTestNow,
	})
	if err != nil {
		t.Fatalf("WriteBuildState(%s): %v", f.DBPath, err)
	}
	// The returned state carries the zero-valued group the persisted
	// document omits.
	if written.EmbeddingsModel != "" {
		t.Errorf("written.EmbeddingsModel = %q, want empty", written.EmbeddingsModel)
	}
	if written.EmbeddingsDimensions != 0 {
		t.Errorf("written.EmbeddingsDimensions = %d, want 0", written.EmbeddingsDimensions)
	}
	if written.EmbeddingsNormalization != "" {
		t.Errorf("written.EmbeddingsNormalization = %q, want empty", written.EmbeddingsNormalization)
	}
	if written.EmbeddingsIncomplete {
		t.Error("written.EmbeddingsIncomplete = true, want false")
	}
	if written.EmbeddingsError != "" {
		t.Errorf("written.EmbeddingsError = %q, want empty", written.EmbeddingsError)
	}
	if written.EmbeddingsUpdatedAt != nil {
		t.Errorf("written.EmbeddingsUpdatedAt = %v, want nil", written.EmbeddingsUpdatedAt)
	}
	raw, err := os.ReadFile(stateSidecarPath(f))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode sidecar document: %v", err)
	}
	for _, key := range []string{
		"embeddings_model",
		"embeddings_dimensions",
		"embeddings_normalization",
		"embeddings_incomplete",
		"embeddings_error",
		"embeddings_updated_at",
	} {
		if _, ok := doc[key]; ok {
			t.Errorf("persisted sidecar carries %s; want the key absent for a build that recorded no embeddings state", key)
		}
	}

	// Reading that sidecar back yields the zero-valued group — the same
	// decode a pre-009 sidecar produces.
	read, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: io.Discard})
	if err != nil {
		t.Fatalf("ReadBuildState(%s): %v", f.DBPath, err)
	}
	if read.EmbeddingsModel != "" {
		t.Errorf("read.EmbeddingsModel = %q, want empty", read.EmbeddingsModel)
	}
	if read.EmbeddingsDimensions != 0 {
		t.Errorf("read.EmbeddingsDimensions = %d, want 0", read.EmbeddingsDimensions)
	}
	if read.EmbeddingsNormalization != "" {
		t.Errorf("read.EmbeddingsNormalization = %q, want empty", read.EmbeddingsNormalization)
	}
	if read.EmbeddingsIncomplete {
		t.Error("read.EmbeddingsIncomplete = true, want false")
	}
	if read.EmbeddingsError != "" {
		t.Errorf("read.EmbeddingsError = %q, want empty", read.EmbeddingsError)
	}
	if read.EmbeddingsUpdatedAt != nil {
		t.Errorf("read.EmbeddingsUpdatedAt = %v, want nil", read.EmbeddingsUpdatedAt)
	}
}

func TestWriteBuildState_EmbeddingsSuccessOmitsFalseAndEmpty(t *testing.T) {
	f := newStateFixture(t)
	updatedAt := stateTestEmbeddingsUpdatedAt()

	// The success shape of 009 data-model §4: model, dimensions,
	// normalization marker, and updated_at are recorded while
	// incomplete:false and error:"" are omitted by omitempty — and their
	// absence decodes back to the explicit false and empty string.
	written, err := WriteBuildState(WriteBuildStateOptions{
		DB:                      f.DBPath,
		Mode:                    ModeFull,
		Files:                   stateTestFiles(),
		Now:                     stateTestNow,
		EmbeddingsModel:         "granite-embedding:30m",
		EmbeddingsDimensions:    768,
		EmbeddingsNormalization: "sanitize-v1",
		EmbeddingsUpdatedAt:     &updatedAt,
	})
	if err != nil {
		t.Fatalf("WriteBuildState(%s): %v", f.DBPath, err)
	}
	if written.EmbeddingsModel != "granite-embedding:30m" {
		t.Errorf("written.EmbeddingsModel = %q, want %q", written.EmbeddingsModel, "granite-embedding:30m")
	}
	if written.EmbeddingsDimensions != 768 {
		t.Errorf("written.EmbeddingsDimensions = %d, want 768", written.EmbeddingsDimensions)
	}
	if written.EmbeddingsNormalization != "sanitize-v1" {
		t.Errorf("written.EmbeddingsNormalization = %q, want %q", written.EmbeddingsNormalization, "sanitize-v1")
	}
	if written.EmbeddingsIncomplete || written.EmbeddingsError != "" {
		t.Errorf("written.EmbeddingsIncomplete = %t, written.EmbeddingsError = %q; want false and empty",
			written.EmbeddingsIncomplete, written.EmbeddingsError)
	}
	if written.EmbeddingsUpdatedAt == nil || !written.EmbeddingsUpdatedAt.Equal(updatedAt) {
		t.Errorf("written.EmbeddingsUpdatedAt = %v, want %s", written.EmbeddingsUpdatedAt, updatedAt)
	}
	raw, err := os.ReadFile(stateSidecarPath(f))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode sidecar document: %v", err)
	}
	for _, key := range []string{
		"embeddings_model",
		"embeddings_dimensions",
		"embeddings_normalization",
		"embeddings_updated_at",
	} {
		if _, ok := doc[key]; !ok {
			t.Errorf("persisted sidecar lacks %s; want the success shape to record it", key)
		}
	}
	for _, key := range []string{"embeddings_incomplete", "embeddings_error"} {
		if _, ok := doc[key]; ok {
			t.Errorf("persisted sidecar carries %s; want omitempty to drop the false and empty values", key)
		}
	}

	read, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: io.Discard})
	if err != nil {
		t.Fatalf("ReadBuildState(%s): %v", f.DBPath, err)
	}
	if read.EmbeddingsIncomplete {
		t.Error("read.EmbeddingsIncomplete = true, want the decoded false")
	}
	if read.EmbeddingsError != "" {
		t.Errorf("read.EmbeddingsError = %q, want the decoded empty string", read.EmbeddingsError)
	}
}

func TestWriteBuildState_ReplacesExistingSidecar(t *testing.T) {
	f := newStateFixture(t)
	first := stateTestFiles()
	if _, err := WriteBuildState(WriteBuildStateOptions{
		DB: f.DBPath, Mode: ModeFull, Files: first, Now: stateTestNow,
	}); err != nil {
		t.Fatalf("first WriteBuildState(%s): %v", f.DBPath, err)
	}

	// The second build's state differs in every dimension: a different
	// mode, a later completion time, and a disjoint fingerprint set
	// sharing one path with new content.
	second := map[string]FileFingerprint{
		"T07FIXA/C07FIXA/2026/11/30.jsonl": {
			ModTime: 1796032800000009999,
			Size:    5120,
			Hash:    "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		},
		"T07FIXA/C07FIXB/2026/12/01.jsonl": {
			ModTime: 1796115600000000421,
			Size:    2048,
			Hash:    "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
		},
	}
	later := func() time.Time { return stateTestNow().Add(time.Hour) }
	if _, err := WriteBuildState(WriteBuildStateOptions{
		DB: f.DBPath, Mode: ModeIncremental, Files: second, Now: later,
	}); err != nil {
		t.Fatalf("second WriteBuildState(%s): %v", f.DBPath, err)
	}

	read, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: io.Discard})
	if err != nil {
		t.Fatalf("ReadBuildState(%s): %v", f.DBPath, err)
	}
	if read.Mode != ModeIncremental {
		t.Errorf("read.Mode = %q, want %q", read.Mode, ModeIncremental)
	}
	if !read.LastBuildAt.Equal(later()) {
		t.Errorf("read.LastBuildAt = %s, want %s", read.LastBuildAt, later())
	}
	assertStateFiles(t, read, second)
	// The first build's exclusive entry is gone: the sidecar reflects
	// exactly the second build's fingerprint set.
	if _, ok := read.Files["T07FIXB/C07FIXC/2026/12/02.jsonl"]; ok {
		t.Errorf("first build's exclusive day file survived replacement")
	}
	// The atomic replace leaves no temporary residue beside the target.
	assertAbsent(t, sidecarTempPath(stateSidecarPath(f)))
}

func TestWriteBuildState_StaleTempFailsClosed(t *testing.T) {
	f := newStateFixture(t)
	first := stateTestFiles()
	if _, err := WriteBuildState(WriteBuildStateOptions{
		DB: f.DBPath, Mode: ModeFull, Files: first, Now: stateTestNow,
	}); err != nil {
		t.Fatalf("first WriteBuildState(%s): %v", f.DBPath, err)
	}

	// A crashed sidecar write's residue sits at the temp path. The
	// exclusive create must fail closed rather than overwrite it.
	stale := []byte("stale temporary sidecar residue\n")
	temp := sidecarTempPath(stateSidecarPath(f))
	if err := os.WriteFile(temp, stale, FilePerm); err != nil {
		t.Fatalf("plant stale temp %s: %v", temp, err)
	}

	_, err := WriteBuildState(WriteBuildStateOptions{
		DB: f.DBPath, Mode: ModeIncremental, Files: stateTestFiles(), Now: stateTestNow,
	})
	if err == nil {
		t.Fatalf("WriteBuildState over a stale temp succeeded; want fail-closed")
	}
	if !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), temp) {
		t.Errorf("error does not name the stale temp: %v", err)
	}

	// The existing sidecar is untouched and the stale temp survives for
	// the operator — the write failed before any mutation.
	read, readErr := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: io.Discard})
	if readErr != nil {
		t.Fatalf("ReadBuildState(%s): %v", f.DBPath, readErr)
	}
	if read.Mode != ModeFull || !read.LastBuildAt.Equal(stateTestNow()) {
		t.Errorf("sidecar changed by a failed write: %+v", read)
	}
	assertStateFiles(t, read, first)
	got, readErr := os.ReadFile(temp)
	if readErr != nil || !bytes.Equal(got, stale) {
		t.Errorf("stale temp was modified: read error %v, bytes %q", readErr, got)
	}
}

func TestWriteBuildState_RenameFailureCleansTemp(t *testing.T) {
	f := newStateFixture(t)

	// A directory squatting on the sidecar path makes the final rename
	// fail — the one portable mid-sequence failure after the temp file
	// is written — so the failure path's cleanup is observable.
	sidecar := stateSidecarPath(f)
	if err := os.Mkdir(sidecar, DirPerm); err != nil {
		t.Fatalf("block sidecar path %s: %v", sidecar, err)
	}

	_, err := WriteBuildState(WriteBuildStateOptions{
		DB: f.DBPath, Mode: ModeFull, Files: stateTestFiles(), Now: stateTestNow,
	})
	if err == nil {
		t.Fatalf("WriteBuildState onto a blocked sidecar path succeeded; want rename failure")
	}
	if !strings.Contains(err.Error(), "rename sidecar onto") {
		t.Errorf("error does not name the rename: %v", err)
	}
	// The failed attempt removes its temp file — no residue blocks the
	// next build — and never clobbers the blocker.
	assertAbsent(t, sidecarTempPath(sidecar))
	if info, statErr := os.Stat(sidecar); statErr != nil || !info.IsDir() {
		t.Errorf("blocking directory did not survive: stat error %v, info %+v", statErr, info)
	}
}

func TestWriteBuildState_CreatesOwnerOnlySidecarAndParentDirs(t *testing.T) {
	f := newStateFixture(t)

	// A target below directories that do not exist yet: the sidecar
	// write creates them owner-only, exactly as Full does for the
	// database (build-full-rebuild FR-008).
	db := filepath.Join(f.TargetDir, "nested", "deeper", dbFileName)
	if _, err := WriteBuildState(WriteBuildStateOptions{
		DB: db, Mode: ModeFull, Now: stateTestNow,
	}); err != nil {
		t.Fatalf("WriteBuildState(%s): %v", db, err)
	}
	want := filepath.Join(f.TargetDir, "nested", "deeper", "slack.db.build.json")
	assertFileMode(t, want, FilePerm)
	assertDirMode(t, filepath.Join(f.TargetDir, "nested"), DirPerm)
	assertDirMode(t, filepath.Join(f.TargetDir, "nested", "deeper"), DirPerm)
}

func TestWriteBuildState_RejectsInvalidOptions(t *testing.T) {
	f := newStateFixture(t)
	cases := []struct {
		name    string
		opts    WriteBuildStateOptions
		wantErr string
	}{
		{
			name:    "empty database path",
			opts:    WriteBuildStateOptions{Mode: ModeFull},
			wantErr: "database path is empty",
		},
		{
			name:    "unknown mode",
			opts:    WriteBuildStateOptions{DB: f.DBPath, Mode: "nightly"},
			wantErr: `mode "nightly" must be "full" or "incremental"`,
		},
		{
			name:    "empty mode",
			opts:    WriteBuildStateOptions{DB: f.DBPath},
			wantErr: `must be "full" or "incremental"`,
		},
		{
			name:    "traversal path",
			opts:    WriteBuildStateOptions{DB: filepath.Join("..", "escaped", dbFileName), Mode: ModeFull},
			wantErr: "escapes its base directory",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, err := WriteBuildState(tc.opts)
			if err == nil {
				t.Fatalf("WriteBuildState(%+v) succeeded; want %q", tc.opts, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want containing %q", err, tc.wantErr)
			}
			if state != nil {
				t.Errorf("failed write returned a state: %+v", state)
			}
		})
	}
	// Nothing was written beside the fixture's target.
	assertAbsent(t, stateSidecarPath(f))
}

func TestReadBuildState_ToleratesPreEmbeddingsSidecar(t *testing.T) {
	f := newStateFixture(t)

	// A sidecar written before spec 009 added the embeddings group: the
	// exact pre-009 version-1 shape, no embeddings keys. It decodes
	// successfully — no fallback, no warning — with the embeddings group
	// zero-valued, because the fields are optional with omitempty and
	// the version is unchanged (009 data-model §4; research.md §5's
	// verification).
	sidecar := stateSidecarPath(f)
	writeSidecarBytes(t, sidecar, `{"version":1,"last_build_at":"2026-12-05T09:30:00.123456789Z","mode":"full","files":{"T07OLD/C07OLD/2026/11/29.jsonl":{"mtime":1795946400000000123,"size":2048,"hash":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}}}`)

	var warnings strings.Builder
	read, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: &warnings})
	if err != nil {
		t.Fatalf("ReadBuildState over a pre-embeddings sidecar: %v", err)
	}
	if read == nil {
		t.Fatalf("ReadBuildState over a pre-embeddings sidecar returned nil; want the decoded state")
	}
	if warnings.Len() != 0 {
		t.Errorf("reading a pre-embeddings sidecar warned: %s", warnings.String())
	}
	if read.Version != BuildStateVersion {
		t.Errorf("read.Version = %d, want %d", read.Version, BuildStateVersion)
	}
	if read.Mode != ModeFull {
		t.Errorf("read.Mode = %q, want %q", read.Mode, ModeFull)
	}
	assertStateFiles(t, read, map[string]FileFingerprint{
		"T07OLD/C07OLD/2026/11/29.jsonl": {
			ModTime: 1795946400000000123,
			Size:    2048,
			Hash:    "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		},
	})
	// The absent embeddings keys decode as the zero-valued group, which
	// consumers interpret — never this layer.
	if read.EmbeddingsModel != "" {
		t.Errorf("read.EmbeddingsModel = %q, want the zero value", read.EmbeddingsModel)
	}
	if read.EmbeddingsDimensions != 0 {
		t.Errorf("read.EmbeddingsDimensions = %d, want 0", read.EmbeddingsDimensions)
	}
	if read.EmbeddingsNormalization != "" {
		t.Errorf("read.EmbeddingsNormalization = %q, want empty", read.EmbeddingsNormalization)
	}
	if read.EmbeddingsIncomplete {
		t.Error("read.EmbeddingsIncomplete = true, want the zero value")
	}
	if read.EmbeddingsError != "" {
		t.Errorf("read.EmbeddingsError = %q, want empty", read.EmbeddingsError)
	}
	if read.EmbeddingsUpdatedAt != nil {
		t.Errorf("read.EmbeddingsUpdatedAt = %v, want nil", read.EmbeddingsUpdatedAt)
	}
}

func TestReadBuildState_FallsBackToAbsent(t *testing.T) {
	cases := []struct {
		name    string
		seed    func(t *testing.T, sidecar string)
		wantSub string
	}{
		{
			name:    "missing sidecar",
			seed:    nil,
			wantSub: "reason=missing",
		},
		{
			name: "unreadable sidecar",
			seed: func(t *testing.T, sidecar string) {
				if os.Geteuid() == 0 {
					t.Skip("root reads through mode 0000; unreadability is not observable")
				}
				writeSidecarBytes(t, sidecar, `{"version":1}`)
				if err := os.Chmod(sidecar, 0); err != nil {
					t.Fatalf("chmod sidecar unreadable: %v", err)
				}
			},
			wantSub: "reason=unreadable",
		},
		{
			name: "sidecar path is a directory",
			seed: func(t *testing.T, sidecar string) {
				if err := os.Mkdir(sidecar, DirPerm); err != nil {
					t.Fatalf("mkdir sidecar path: %v", err)
				}
			},
			wantSub: "reason=unreadable",
		},
		{
			name: "truncated JSON",
			seed: func(t *testing.T, sidecar string) {
				writeSidecarBytes(t, sidecar, `{"version":1,`)
			},
			wantSub: "reason=invalid-json",
		},
		{
			name: "garbage bytes",
			seed: func(t *testing.T, sidecar string) {
				writeSidecarBytes(t, sidecar, "not json at all")
			},
			wantSub: "reason=invalid-json",
		},
		{
			name: "wrong field types",
			seed: func(t *testing.T, sidecar string) {
				writeSidecarBytes(t, sidecar, `{"version":"one"}`)
			},
			wantSub: "reason=invalid-json",
		},
		{
			name: "future version",
			seed: func(t *testing.T, sidecar string) {
				writeSidecarBytes(t, sidecar,
					`{"version":2,"last_build_at":"2026-12-05T09:30:00Z","mode":"full","files":{}}`)
			},
			wantSub: "version=2",
		},
		{
			name: "absent version",
			seed: func(t *testing.T, sidecar string) {
				writeSidecarBytes(t, sidecar, `{}`)
			},
			wantSub: "reason=unsupported-version",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newStateFixture(t)
			sidecar := stateSidecarPath(f)
			if tc.seed != nil {
				tc.seed(t, sidecar)
			}
			var warnings strings.Builder
			state, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: &warnings})
			if err != nil {
				t.Fatalf("ReadBuildState over a %s errored: %v", tc.name, err)
			}
			if state != nil {
				t.Fatalf("ReadBuildState over a %s returned %+v; want nil", tc.name, state)
			}
			warned := warnings.String()
			if !strings.Contains(warned, "build state: treating sidecar as absent") {
				t.Errorf("warning does not name the fallback: %s", warned)
			}
			if !strings.Contains(warned, tc.wantSub) {
				t.Errorf("warning does not carry %q: %s", tc.wantSub, warned)
			}
			if !strings.Contains(warned, sidecar) {
				t.Errorf("warning does not name the sidecar path: %s", warned)
			}
		})
	}
}

func TestReadBuildState_RejectsEmptyDatabasePath(t *testing.T) {
	_, err := ReadBuildState(ReadBuildStateOptions{Warn: io.Discard})
	if err == nil {
		t.Fatalf("ReadBuildState with an empty database path succeeded; want an error")
	}
	if !strings.Contains(err.Error(), "database path is empty") {
		t.Errorf("error = %v, want containing %q", err, "database path is empty")
	}
}
