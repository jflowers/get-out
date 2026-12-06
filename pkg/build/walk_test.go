package build

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// walkSink captures one Walk pass: every OnFile emission and every warning
// line, so walk tests assert on exact orders and counts (TC-009).
type walkSink struct {
	files    []string
	records  []rawrecord.MessageRecord
	byFile   map[string][]rawrecord.MessageRecord
	warnings bytes.Buffer
}

// newWalkSink returns an empty sink.
func newWalkSink() *walkSink {
	return &walkSink{byFile: make(map[string][]rawrecord.MessageRecord)}
}

// onFile is the sink's WalkOptions.OnFile.
func (s *walkSink) onFile(path string, records []rawrecord.MessageRecord) error {
	s.files = append(s.files, path)
	s.byFile[path] = records
	s.records = append(s.records, records...)
	return nil
}

// runWalk walks rawRoot through a fresh sink, failing the test when Walk
// errors.
func runWalk(t *testing.T, rawRoot string) (*WalkResult, *walkSink) {
	t.Helper()
	sink := newWalkSink()
	result, err := Walk(WalkOptions{RawRoot: rawRoot, Warn: &sink.warnings, OnFile: sink.onFile})
	if err != nil {
		t.Fatalf("Walk(%s): %v", rawRoot, err)
	}
	return result, sink
}

// seededDayFiles returns the seeded fixture's day files in expected walk
// order: lexicographic by path, with the dataset's month boundary
// (2026/11/30 before 2026/12/01) exercised by construction. The buckets
// derive from the fixture constants' timestamps, which fixture_test.go
// pins.
func seededDayFiles(t *testing.T, f *Fixture) []string {
	t.Helper()
	return []string{
		fmt.Sprintf("%s/%s/2026/11/30.jsonl", f.TeamA, f.ConvA),
		fmt.Sprintf("%s/%s/2026/12/01.jsonl", f.TeamA, f.ConvA),
		fmt.Sprintf("%s/%s/2026/12/01.jsonl", f.TeamA, f.ConvB),
		fmt.Sprintf("%s/%s/2026/12/02.jsonl", f.TeamB, f.ConvC),
	}
}

// marshalRecords renders records as their wire lines for order-sensitive
// comparisons: MessageRecord's MarshalJSON is deterministic, so equal
// records marshal to equal bytes.
func marshalRecords(t *testing.T, records []rawrecord.MessageRecord) []string {
	t.Helper()
	lines := make([]string, len(records))
	for i, record := range records {
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatalf("marshal record %d: %v", i, err)
		}
		lines[i] = string(data)
	}
	return lines
}

// writeDayLines writes lines as a newline-terminated JSONL file at abs,
// creating the directory tree — the fixture's write discipline minus
// validation, because walk tests deliberately seed malformed content.
func writeDayLines(t *testing.T, abs string, lines ...string) {
	t.Helper()
	if len(lines) == 0 {
		t.Fatalf("write day file %s: no lines", abs)
	}
	if err := os.MkdirAll(filepath.Dir(abs), rawrecord.DirPerm); err != nil {
		t.Fatalf("create day directory for %s: %v", abs, err)
	}
	payload := []byte(strings.Join(lines, "\n") + "\n")
	if err := os.WriteFile(abs, payload, rawrecord.FilePerm); err != nil {
		t.Fatalf("write day file %s: %v", abs, err)
	}
}

// appendDayLines appends newline-terminated lines to the existing file at
// abs.
func appendDayLines(t *testing.T, abs string, lines ...string) {
	t.Helper()
	if len(lines) == 0 {
		t.Fatalf("append to day file %s: no lines", abs)
	}
	file, err := os.OpenFile(abs, os.O_APPEND|os.O_WRONLY, rawrecord.FilePerm)
	if err != nil {
		t.Fatalf("open day file %s for append: %v", abs, err)
	}
	payload := []byte(strings.Join(lines, "\n") + "\n")
	if _, err := file.Write(payload); err != nil {
		t.Fatalf("append to day file %s: %v", abs, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close day file %s: %v", abs, err)
	}
}

// mkdirTree creates dir and its parents with the raw layout's permissions.
func mkdirTree(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, rawrecord.DirPerm); err != nil {
		t.Fatalf("create directory %s: %v", dir, err)
	}
}

// symlink creates link pointing at target, failing the test on error.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func TestWalk_EmptyTreeYieldsNoDayFiles(t *testing.T) {
	f := newFixture(t)
	result, sink := runWalk(t, f.RawRoot)
	if result.DayFiles != 0 || result.Records != 0 || result.RejectedLines != 0 || result.SkippedSymlinks != 0 {
		t.Errorf("empty tree walk = %+v, want all-zero result", *result)
	}
	if len(sink.files) != 0 {
		t.Errorf("empty tree walk emitted %d files: %v", len(sink.files), sink.files)
	}
	if sink.warnings.Len() != 0 {
		t.Errorf("empty tree walk emitted warnings: %q", sink.warnings.String())
	}
}

func TestWalk_MissingRawRootYieldsEmptyWalk(t *testing.T) {
	f := newFixture(t)
	missing := filepath.Join(f.RawRoot, "never-created")
	// Warn is left nil deliberately: the missing-root path must stay
	// silent (a fresh archive host is normal, FR-010), which also covers
	// the os.Stderr default without asserting on the process's stderr.
	sink := newWalkSink()
	result, err := Walk(WalkOptions{RawRoot: missing, OnFile: sink.onFile})
	if err != nil {
		t.Fatalf("Walk(missing root): %v", err)
	}
	if result.DayFiles != 0 || result.Records != 0 || result.RejectedLines != 0 || result.SkippedSymlinks != 0 {
		t.Errorf("missing root walk = %+v, want all-zero result", *result)
	}
	if len(sink.files) != 0 {
		t.Errorf("missing root walk emitted %d files: %v", len(sink.files), sink.files)
	}
}

func TestWalk_EmptyRawRootOptionIsRejected(t *testing.T) {
	if _, err := Walk(WalkOptions{Warn: io.Discard}); err == nil {
		t.Fatal("Walk with empty RawRoot: want error, got nil")
	} else if !strings.Contains(err.Error(), "raw root is empty") {
		t.Errorf("Walk with empty RawRoot error = %q, want it to name the empty raw root", err)
	}
}

func TestWalk_RawRootNotADirectoryIsStructural(t *testing.T) {
	root := filepath.Join(t.TempDir(), "raw-is-a-file")
	if err := os.WriteFile(root, []byte("not a directory\n"), rawrecord.FilePerm); err != nil {
		t.Fatalf("write raw root file: %v", err)
	}
	sink := newWalkSink()
	_, err := Walk(WalkOptions{RawRoot: root, Warn: io.Discard, OnFile: sink.onFile})
	if err == nil {
		t.Fatal("Walk over a file raw root: want structural error, got nil")
	}
	if !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("raw root error = %q, want it to report the root is not a directory", err)
	}
	if !strings.Contains(err.Error(), root) {
		t.Errorf("raw root error = %q, want it to name the offending path %s", err, root)
	}
	if len(sink.files) != 0 {
		t.Errorf("file raw root walk emitted %d files, want 0", len(sink.files))
	}
}

func TestWalk_SeedsEmitEveryRecordInWalkOrder(t *testing.T) {
	f := newSeededFixture(t)
	result, sink := runWalk(t, f.RawRoot)
	if result.DayFiles != 4 {
		t.Errorf("DayFiles = %d, want 4", result.DayFiles)
	}
	if result.Records != len(f.Records) {
		t.Errorf("Records = %d, want %d", result.Records, len(f.Records))
	}
	if result.RejectedLines != 0 {
		t.Errorf("RejectedLines = %d, want 0", result.RejectedLines)
	}
	if result.SkippedSymlinks != 0 {
		t.Errorf("SkippedSymlinks = %d, want 0", result.SkippedSymlinks)
	}
	if got, want := sink.files, seededDayFiles(t, f); !slices.Equal(got, want) {
		t.Errorf("walk order = %v, want %v", got, want)
	}
	if got, want := marshalRecords(t, sink.records), marshalRecords(t, f.Records); !slices.Equal(got, want) {
		t.Errorf("record order diverges from the fixture ledger")
	}
	if sink.warnings.Len() != 0 {
		t.Errorf("clean walk emitted warnings: %q", sink.warnings.String())
	}
}

func TestWalk_OrderIsDeterministicAcrossWalks(t *testing.T) {
	// Two independently seeded fixtures are byte-identical by contract;
	// their walks must therefore emit identical file and record streams
	// (the groundwork for FR-005's rebuild determinism).
	first, firstSink := walkOnce(t)
	second, secondSink := walkOnce(t)
	_ = first
	_ = second
	if !slices.Equal(firstSink.files, secondSink.files) {
		t.Errorf("file order differs across fixtures:\n%v\n%v", firstSink.files, secondSink.files)
	}
	if got, want := marshalRecords(t, firstSink.records), marshalRecords(t, secondSink.records); !slices.Equal(got, want) {
		t.Error("record stream differs across independently seeded fixtures")
	}
}

// walkOnce seeds a fresh fixture and walks it once.
func walkOnce(t *testing.T) (*WalkResult, *walkSink) {
	t.Helper()
	f := newSeededFixture(t)
	return runWalk(t, f.RawRoot)
}

func TestWalk_MalformedLinesWarnWithoutAborting(t *testing.T) {
	t.Run("thirteen rejected lines in one file", func(t *testing.T) {
		f := newSeededFixture(t)
		dayFile, err := f.DayFile(f.TeamA, f.ConvA, f.PlainTS)
		if err != nil {
			t.Fatalf("DayFile: %v", err)
		}

		// A valid record appended after the malformed block proves the
		// walk keeps reading past rejections; its ts stays on the seeded
		// day so it lands in the same file, after the three seeded
		// lines.
		appended := mustRecord(t, f, RecordSpec{
			TeamID:         f.TeamA,
			ConversationID: f.ConvA,
			TS:             "1796036400.000900", // 2026-11-30T11:00:00Z
			User:           f.UserAlice,
			Text:           "kilo: valid line appended after malformed ones",
			CollectedAt:    "2026-11-30T11:00:30Z",
		})
		appendedLine := marshalRecords(t, []rawrecord.MessageRecord{appended})[0]

		// Three malformed shapes — garbage carrying a secret marker, a
		// JSON object failing the record schema, and torn JSON — then
		// enough plain garbage to pass the ten-warning cap, then the
		// valid tail line.
		malformed := []string{
			"garbage line one SECRETMARKER",
			`{"schema_version":1}`,
			`{"schema_version":1`,
		}
		for i := 4; i <= 13; i++ {
			malformed = append(malformed, fmt.Sprintf("garbage line %d", i))
		}
		appendDayLines(t, dayFile, append(malformed, appendedLine)...)

		result, sink := runWalk(t, f.RawRoot)
		if result.RejectedLines != 13 {
			t.Errorf("RejectedLines = %d, want 13", result.RejectedLines)
		}
		if result.Records != len(f.Records)+1 {
			t.Errorf("Records = %d, want %d (rejections must not drop the valid tail line)", result.Records, len(f.Records)+1)
		}
		if result.DayFiles != 4 {
			t.Errorf("DayFiles = %d, want 4", result.DayFiles)
		}

		expected := slices.Concat(f.Records[:3], []rawrecord.MessageRecord{appended}, f.Records[3:])
		if got, want := marshalRecords(t, sink.records), marshalRecords(t, expected); !slices.Equal(got, want) {
			t.Error("record order diverges from the seeded-plus-appended expectation")
		}

		warnings := sink.warnings.String()
		if got := strings.Count(warnings, "walk: rejected record line"); got != maxPerFileLineWarnings {
			t.Errorf("individual rejected-line warnings = %d, want %d", got, maxPerFileLineWarnings)
		}
		// The seeded file holds three lines, so the malformed block runs
		// lines 4 through 16: only the first ten are warned alone.
		for line := 4; line <= 13; line++ {
			if !strings.Contains(warnings, fmt.Sprintf(" line=%d ", line)) {
				t.Errorf("warnings lack an individual warning for line %d", line)
			}
		}
		for line := 14; line <= 16; line++ {
			if strings.Contains(warnings, fmt.Sprintf(" line=%d ", line)) {
				t.Errorf("warnings carry an individual warning for line %d beyond the cap", line)
			}
		}
		if !strings.Contains(warnings, "reason=invalid-json") {
			t.Error("warnings lack the invalid-json rejection category")
		}
		if !strings.Contains(warnings, "reason=schema-violation") {
			t.Error("warnings lack the schema-violation rejection category")
		}
		if got := strings.Count(warnings, "walk: file rejected-line summary"); got != 1 {
			t.Errorf("per-file summary lines = %d, want 1", got)
		}
		if !strings.Contains(warnings, "rejected=13") {
			t.Error("per-file summary lacks the file's total rejected count")
		}
		if got := strings.Count(warnings, "walk: build rejected-line summary"); got != 1 {
			t.Errorf("build-wide summary lines = %d, want 1", got)
		}
		if !strings.Contains(warnings, "files=1") {
			t.Error("build-wide summary lacks the files-with-rejections count")
		}
		if strings.Contains(warnings, "SECRETMARKER") {
			t.Error("warnings leak record content (FR-007)")
		}
	})

	t.Run("three rejected lines across two files", func(t *testing.T) {
		f := newSeededFixture(t)
		fileA, err := f.DayFile(f.TeamA, f.ConvA, f.PlainTS)
		if err != nil {
			t.Fatalf("DayFile: %v", err)
		}
		fileB, err := f.DayFile(f.TeamA, f.ConvB, f.ConvBTS)
		if err != nil {
			t.Fatalf("DayFile: %v", err)
		}
		// File A holds three seeded lines, so its rejections are lines 4
		// and 5; file B holds one seeded line, so its rejection is line 2.
		appendDayLines(t, fileA, "garbage alpha", `{"schema_version":1}`)
		appendDayLines(t, fileB, `[]`)

		result, sink := runWalk(t, f.RawRoot)
		if result.RejectedLines != 3 {
			t.Errorf("RejectedLines = %d, want 3", result.RejectedLines)
		}
		if result.Records != len(f.Records) {
			t.Errorf("Records = %d, want %d", result.Records, len(f.Records))
		}

		warnings := sink.warnings.String()
		if got := strings.Count(warnings, "walk: rejected record line"); got != 3 {
			t.Errorf("individual rejected-line warnings = %d, want 3 (below the cap, all are individual)", got)
		}
		for _, line := range []string{" line=4 ", " line=5 ", " line=2 "} {
			if !strings.Contains(warnings, line) {
				t.Errorf("warnings lack individual warning for %s", line)
			}
		}
		if got := strings.Count(warnings, "walk: file rejected-line summary"); got != 2 {
			t.Errorf("per-file summary lines = %d, want 2", got)
		}
		if !strings.Contains(warnings, "rejected=2") || !strings.Contains(warnings, "rejected=1") {
			t.Error("per-file summaries lack their files' rejected totals")
		}
		if !strings.Contains(warnings, "rejected=3") || !strings.Contains(warnings, "files=2") {
			t.Error("build-wide summary lacks the total rejected count and file count")
		}
	})
}

// holdExclusive opens the day file at abs and holds an exclusive flock on it
// through the returned handle — the stand-in for a writer holding the file
// at the file level, the way an in-flight append in another process would.
// flock locks the open file description, so the walker's own handle
// conflicts with this one even inside the same process. The holder MUST be
// released with releaseExclusive.
func holdExclusive(t *testing.T, abs string) *os.File {
	t.Helper()
	file, err := os.OpenFile(abs, os.O_RDWR, rawrecord.FilePerm)
	if err != nil {
		t.Fatalf("open %s for an exclusive hold: %v", abs, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("hold exclusive lock on %s: %v", abs, err)
	}
	return file
}

// releaseExclusive drops the exclusive hold taken by holdExclusive,
// unlocking before closing so the release is explicit rather than an
// artifact of descriptor teardown.
func releaseExclusive(t *testing.T, file *os.File) {
	t.Helper()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatalf("release exclusive lock: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close exclusive holder: %v", err)
	}
}

func TestWalk_LockedDayFileIsSkippedThenPickedUp(t *testing.T) {
	f := newSeededFixture(t)
	dayFile, err := f.DayFile(f.TeamA, f.ConvA, f.PlainTS)
	if err != nil {
		t.Fatalf("DayFile: %v", err)
	}
	// The locked file is the first in walk order; its records are the
	// day-one trio, whose count the skip assertions derive from the file
	// itself.
	lockedRel := fmt.Sprintf("%s/%s/2026/11/30.jsonl", f.TeamA, f.ConvA)
	lockedRecords := len(readDayLines(t, f, lockedRel))

	holder := holdExclusive(t, dayFile)

	// assertSkipped pins the skip outcome shared by both wait shapes: the
	// file was discovered but not read, so it counts nowhere a read file
	// counts and never reaches OnFile.
	assertSkipped := func(t *testing.T, result *WalkResult, sink *walkSink, waited string) {
		t.Helper()
		if result.SkippedLockedFiles != 1 {
			t.Errorf("SkippedLockedFiles = %d, want 1", result.SkippedLockedFiles)
		}
		if result.DayFiles != 3 {
			t.Errorf("DayFiles = %d, want 3 (a lock-skipped file is not read)", result.DayFiles)
		}
		if result.Records != len(f.Records)-lockedRecords {
			t.Errorf("Records = %d, want %d (the locked file's records are absent)", result.Records, len(f.Records)-lockedRecords)
		}
		if result.RejectedLines != 0 || result.SkippedSymlinks != 0 {
			t.Errorf("RejectedLines = %d, SkippedSymlinks = %d, want 0 and 0", result.RejectedLines, result.SkippedSymlinks)
		}
		wantFiles := seededDayFiles(t, f)[1:]
		if got := sink.files; !slices.Equal(got, wantFiles) {
			t.Errorf("walk order = %v, want %v (OnFile must not fire for the lock-skipped file)", got, wantFiles)
		}
		wantRecords := marshalRecords(t, f.Records[lockedRecords:])
		if got := marshalRecords(t, sink.records); !slices.Equal(got, wantRecords) {
			t.Error("record stream carries the locked file's records or drops another file's")
		}
		warnings := sink.warnings.String()
		if got := strings.Count(warnings, "walk: skipping locked day file"); got != 1 {
			t.Errorf("locked-file skip warnings = %d, want 1", got)
		}
		if !strings.Contains(warnings, "file="+lockedRel) {
			t.Errorf("warnings lack the skipped file's path %s: %q", lockedRel, warnings)
		}
		if !strings.Contains(warnings, "waited="+waited) {
			t.Errorf("warnings lack the elapsed bounded wait waited=%s: %q", waited, warnings)
		}
	}

	// A short bounded wait elapses: the file is skipped with a warning
	// while every other day file is still processed and the walk succeeds.
	sink := newWalkSink()
	result, err := Walk(WalkOptions{
		RawRoot:  f.RawRoot,
		Warn:     &sink.warnings,
		OnFile:   sink.onFile,
		LockWait: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Walk with a locked day file: %v", err)
	}
	assertSkipped(t, result, sink, "100ms")

	// A negative wait is the single-attempt clamp: the same skip outcome,
	// without the default five-second wait silently applying.
	started := time.Now()
	negSink := newWalkSink()
	negResult, err := Walk(WalkOptions{
		RawRoot:  f.RawRoot,
		Warn:     &negSink.warnings,
		OnFile:   negSink.onFile,
		LockWait: -1,
	})
	if err != nil {
		t.Fatalf("Walk with a negative lock wait: %v", err)
	}
	assertSkipped(t, negResult, negSink, "0s")
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("negative LockWait walk took %v, want one non-blocking attempt well under the 5s default", elapsed)
	}

	releaseExclusive(t, holder)

	// After the holder releases, a re-walk picks the file up and emits its
	// records: the skip was for one pass, not forever.
	pickup, pickupSink := runWalk(t, f.RawRoot)
	if pickup.SkippedLockedFiles != 0 {
		t.Errorf("re-walk SkippedLockedFiles = %d, want 0", pickup.SkippedLockedFiles)
	}
	if pickup.DayFiles != 4 {
		t.Errorf("re-walk DayFiles = %d, want 4", pickup.DayFiles)
	}
	if pickup.Records != len(f.Records) {
		t.Errorf("re-walk Records = %d, want %d", pickup.Records, len(f.Records))
	}
	if got, want := pickupSink.files, seededDayFiles(t, f); !slices.Equal(got, want) {
		t.Errorf("re-walk order = %v, want %v", got, want)
	}
	if got, want := marshalRecords(t, pickupSink.records), marshalRecords(t, f.Records); !slices.Equal(got, want) {
		t.Error("re-walk record stream diverges from the fixture ledger")
	}
	if strings.Contains(pickupSink.warnings.String(), "skipping locked day file") {
		t.Errorf("re-walk skipped the released file: %q", pickupSink.warnings.String())
	}
}

func TestWalk_LockReleasedDuringWaitIsAcquired(t *testing.T) {
	f := newSeededFixture(t)
	dayFile, err := f.DayFile(f.TeamA, f.ConvA, f.PlainTS)
	if err != nil {
		t.Fatalf("DayFile: %v", err)
	}
	holder := holdExclusive(t, dayFile)

	// The walker runs against a held first file with a wait far longer
	// than the hold: only the bounded retry loop — not a lucky first
	// attempt — can acquire the lock once it is freed mid-wait.
	type walkOutcome struct {
		result *WalkResult
		err    error
	}
	sink := newWalkSink()
	done := make(chan walkOutcome, 1)
	go func() {
		result, err := Walk(WalkOptions{
			RawRoot:  f.RawRoot,
			Warn:     &sink.warnings,
			OnFile:   sink.onFile,
			LockWait: 5 * time.Second,
		})
		done <- walkOutcome{result: result, err: err}
	}()

	// Release while the walker is inside its bounded wait.
	time.Sleep(250 * time.Millisecond)
	releaseExclusive(t, holder)

	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("Walk around a released lock: %v", out.err)
		}
		if out.result.SkippedLockedFiles != 0 {
			t.Errorf("SkippedLockedFiles = %d, want 0 (the retry loop must acquire the freed lock)", out.result.SkippedLockedFiles)
		}
		if out.result.DayFiles != 4 {
			t.Errorf("DayFiles = %d, want 4", out.result.DayFiles)
		}
		if out.result.Records != len(f.Records) {
			t.Errorf("Records = %d, want %d", out.result.Records, len(f.Records))
		}
		if got, want := sink.files, seededDayFiles(t, f); !slices.Equal(got, want) {
			t.Errorf("walk order = %v, want %v", got, want)
		}
		if got, want := marshalRecords(t, sink.records), marshalRecords(t, f.Records); !slices.Equal(got, want) {
			t.Error("record stream diverges from the fixture ledger")
		}
		if sink.warnings.Len() != 0 {
			t.Errorf("walk after the lock was released emitted warnings: %q", sink.warnings.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Walk did not return within 10s of the holder releasing the lock")
	}
}

func TestWalk_DefaultLockWaitIsFiveSeconds(t *testing.T) {
	// FR-002 pins the default bounded wait at five seconds; the literal
	// here fails the contract if the constant drifts.
	if defaultDayFileLockWait != 5*time.Second {
		t.Errorf("defaultDayFileLockWait = %v, want 5s (build-full-rebuild FR-002)", defaultDayFileLockWait)
	}
}

func TestWalk_SymlinksAreSkippedUnconditionally(t *testing.T) {
	// outsideRecord builds a valid record for a tree outside the raw
	// root, so a followed escaping link would surface its data.
	outsideRecord := func(t *testing.T, f *Fixture) rawrecord.MessageRecord {
		t.Helper()
		return mustRecord(t, f, RecordSpec{
			TeamID:         "T07OUT",
			ConversationID: "C07OUT",
			TS:             "1796205800.000100",
			User:           f.UserAlice,
			Text:           "oscar: lives outside the raw root",
			CollectedAt:    "2026-12-02T09:30:30Z",
		})
	}

	cases := []struct {
		name        string
		setup       func(t *testing.T, f *Fixture) string
		wantSkipped int
	}{
		{
			name: "day file link escaping the raw root",
			setup: func(t *testing.T, f *Fixture) string {
				outside := filepath.Join(t.TempDir(), "outside.jsonl")
				writeDayLines(t, outside, marshalRecords(t, []rawrecord.MessageRecord{outsideRecord(t, f)})[0])
				linkDir := filepath.Join(f.RawRoot, "T07LNK", "C07LNK", "2026", "12")
				mkdirTree(t, linkDir)
				link := filepath.Join(linkDir, "05.jsonl")
				symlink(t, outside, link)
				return "T07LNK/C07LNK/2026/12/05.jsonl"
			},
			wantSkipped: 1,
		},
		{
			name: "day file link inside the raw root",
			setup: func(t *testing.T, f *Fixture) string {
				target, err := f.DayFile(f.TeamA, f.ConvA, f.PlainTS)
				if err != nil {
					t.Fatalf("DayFile: %v", err)
				}
				linkDir := filepath.Join(f.RawRoot, f.TeamA, "C07LNK", "2026", "11")
				mkdirTree(t, linkDir)
				link := filepath.Join(linkDir, "30.jsonl")
				symlink(t, target, link)
				return fmt.Sprintf("%s/C07LNK/2026/11/30.jsonl", f.TeamA)
			},
			wantSkipped: 1,
		},
		{
			name: "day file link with a dangling target",
			setup: func(t *testing.T, f *Fixture) string {
				linkDir := filepath.Join(f.RawRoot, "T07LNK", "C07LNK", "2026", "12")
				mkdirTree(t, linkDir)
				link := filepath.Join(linkDir, "05.jsonl")
				symlink(t, filepath.Join(f.RawRoot, "does", "not", "exist.jsonl"), link)
				return "T07LNK/C07LNK/2026/12/05.jsonl"
			},
			wantSkipped: 1,
		},
		{
			name: "team directory link escaping the raw root",
			setup: func(t *testing.T, f *Fixture) string {
				outsideRoot := t.TempDir()
				outsideDay := filepath.Join(outsideRoot, "T07OUT", "C07OUT", "2026", "12", "05.jsonl")
				writeDayLines(t, outsideDay, marshalRecords(t, []rawrecord.MessageRecord{outsideRecord(t, f)})[0])
				link := filepath.Join(f.RawRoot, "T07ESCLNK")
				symlink(t, outsideRoot, link)
				return "T07ESCLNK"
			},
			wantSkipped: 1,
		},
		{
			name: "team directory link inside the raw root",
			setup: func(t *testing.T, f *Fixture) string {
				link := filepath.Join(f.RawRoot, "T07INTLNK")
				symlink(t, filepath.Join(f.RawRoot, f.TeamA), link)
				return "T07INTLNK"
			},
			wantSkipped: 1,
		},
		{
			name: "month directory link inside the raw root",
			setup: func(t *testing.T, f *Fixture) string {
				yearDir := filepath.Join(f.RawRoot, f.TeamA, f.ConvA, "2026")
				link := filepath.Join(yearDir, "12LNK")
				symlink(t, filepath.Join(yearDir, "12"), link)
				return fmt.Sprintf("%s/%s/2026/12LNK", f.TeamA, f.ConvA)
			},
			wantSkipped: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSeededFixture(t)
			linkRel := tc.setup(t, f)

			result, sink := runWalk(t, f.RawRoot)
			if result.SkippedSymlinks != tc.wantSkipped {
				t.Errorf("SkippedSymlinks = %d, want %d", result.SkippedSymlinks, tc.wantSkipped)
			}
			// The seeded files keep flowing: a skipped link never fails
			// the walk and never duplicates or drops the real data.
			if result.DayFiles != 4 {
				t.Errorf("DayFiles = %d, want 4", result.DayFiles)
			}
			if result.Records != len(f.Records) {
				t.Errorf("Records = %d, want %d", result.Records, len(f.Records))
			}
			if got, want := sink.files, seededDayFiles(t, f); !slices.Equal(got, want) {
				t.Errorf("walk order = %v, want %v (the link leaked or shadowed real files)", got, want)
			}

			warnings := sink.warnings.String()
			if got := strings.Count(warnings, "walk: skipping symbolic link"); got != tc.wantSkipped {
				t.Errorf("symlink warnings = %d, want %d", got, tc.wantSkipped)
			}
			if !strings.Contains(warnings, "path="+linkRel) {
				t.Errorf("warnings lack the skipped link's path %s", linkRel)
			}
			if strings.Contains(warnings, "oscar") {
				t.Error("warnings or emissions leak data from outside the raw root")
			}
			if slices.ContainsFunc(sink.records, func(r rawrecord.MessageRecord) bool { return r.TeamID == "T07OUT" }) {
				t.Error("walk read a record through a symbolic link")
			}
		})
	}
}

func TestWalk_RawRootSymlinkIsNotFollowed(t *testing.T) {
	f := newSeededFixture(t)
	linkRoot := filepath.Join(t.TempDir(), "raw-link")
	symlink(t, f.RawRoot, linkRoot)

	sink := newWalkSink()
	result, err := Walk(WalkOptions{RawRoot: linkRoot, Warn: &sink.warnings, OnFile: sink.onFile})
	if err != nil {
		t.Fatalf("Walk(symlinked root): %v", err)
	}
	if result.DayFiles != 0 || result.Records != 0 {
		t.Errorf("symlinked root was followed: %+v", *result)
	}
	if result.SkippedSymlinks != 1 {
		t.Errorf("SkippedSymlinks = %d, want 1", result.SkippedSymlinks)
	}
	warnings := sink.warnings.String()
	if !strings.Contains(warnings, "walk: skipping symbolic link") {
		t.Errorf("warnings lack the symlink skip: %q", warnings)
	}
	if !strings.Contains(warnings, linkRoot) {
		t.Errorf("warnings do not name the symlinked root %s", linkRoot)
	}
}

func TestWalk_NonLayoutEntriesAreIgnored(t *testing.T) {
	f := newSeededFixture(t)

	// A regular file where a directory level belongs, .jsonl or not.
	for _, stray := range []string{"stray.txt", "stray.jsonl"} {
		if err := os.WriteFile(filepath.Join(f.RawRoot, stray), []byte("stray\n"), rawrecord.FilePerm); err != nil {
			t.Fatalf("write %s: %v", stray, err)
		}
	}
	// A valid record one level past the layout's day-file depth: if the
	// walker ever descended into the "06" directory, its record would
	// surface and DayFiles would grow.
	nested := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             "1796122801.000100", // 2026-12-01, same month as the seeded day
		User:           f.UserBob,
		Text:           "lima: nested beyond the layout depth",
		CollectedAt:    "2026-12-01T11:00:40Z",
	})
	nestedDay := filepath.Join(f.RawRoot, f.TeamA, f.ConvA, "2026", "12", "06", "nested.jsonl")
	writeDayLines(t, nestedDay, marshalRecords(t, []rawrecord.MessageRecord{nested})[0])
	// A non-.jsonl file and the hidden file ".jsonl" at the day-file
	// level, plus an empty day file that must be discovered and emitted
	// with zero records.
	dayLevel := filepath.Join(f.RawRoot, f.TeamA, f.ConvA, "2026", "12")
	for _, name := range []string{"07.txt", ".jsonl"} {
		if err := os.WriteFile(filepath.Join(dayLevel, name), []byte("ignored\n"), rawrecord.FilePerm); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	emptyDay := filepath.Join(dayLevel, "07.jsonl")
	if err := os.WriteFile(emptyDay, nil, rawrecord.FilePerm); err != nil {
		t.Fatalf("write empty day file: %v", err)
	}

	result, sink := runWalk(t, f.RawRoot)
	emptyRel := fmt.Sprintf("%s/%s/2026/12/07.jsonl", f.TeamA, f.ConvA)
	want := []string{
		fmt.Sprintf("%s/%s/2026/11/30.jsonl", f.TeamA, f.ConvA),
		fmt.Sprintf("%s/%s/2026/12/01.jsonl", f.TeamA, f.ConvA),
		emptyRel,
		fmt.Sprintf("%s/%s/2026/12/01.jsonl", f.TeamA, f.ConvB),
		fmt.Sprintf("%s/%s/2026/12/02.jsonl", f.TeamB, f.ConvC),
	}
	if got := sink.files; !slices.Equal(got, want) {
		t.Errorf("walk order = %v, want %v", got, want)
	}
	if result.DayFiles != len(want) {
		t.Errorf("DayFiles = %d, want %d", result.DayFiles, len(want))
	}
	if result.Records != len(f.Records) {
		t.Errorf("Records = %d, want %d (non-layout entries must not be read)", result.Records, len(f.Records))
	}
	if result.RejectedLines != 0 || result.SkippedSymlinks != 0 {
		t.Errorf("RejectedLines = %d, SkippedSymlinks = %d, want 0 and 0", result.RejectedLines, result.SkippedSymlinks)
	}
	if records, ok := sink.byFile[emptyRel]; !ok {
		t.Errorf("empty day file %s was not emitted to OnFile", emptyRel)
	} else if len(records) != 0 {
		t.Errorf("empty day file %s emitted %d records, want 0", emptyRel, len(records))
	}
	if sink.warnings.Len() != 0 {
		t.Errorf("ignored entries produced warnings: %q", sink.warnings.String())
	}
}

func TestWalk_NilOnFileValidatesOnly(t *testing.T) {
	f := newSeededFixture(t)
	dayFile, err := f.DayFile(f.TeamA, f.ConvA, f.PlainTS)
	if err != nil {
		t.Fatalf("DayFile: %v", err)
	}
	appendDayLines(t, dayFile, "not json")

	var warnings bytes.Buffer
	result, err := Walk(WalkOptions{RawRoot: f.RawRoot, Warn: &warnings})
	if err != nil {
		t.Fatalf("Walk with nil OnFile: %v", err)
	}
	if result.DayFiles != 4 {
		t.Errorf("DayFiles = %d, want 4", result.DayFiles)
	}
	if result.Records != len(f.Records) {
		t.Errorf("Records = %d, want %d", result.Records, len(f.Records))
	}
	if result.RejectedLines != 1 {
		t.Errorf("RejectedLines = %d, want 1", result.RejectedLines)
	}
	if !strings.Contains(warnings.String(), "rejected=1") {
		t.Errorf("warnings lack the rejected count: %q", warnings.String())
	}
}

func TestWalk_OnFileErrorAbortsTheWalk(t *testing.T) {
	f := newSeededFixture(t)
	sentinel := errors.New("stop walking")
	var calls int
	_, err := Walk(WalkOptions{
		RawRoot: f.RawRoot,
		Warn:    io.Discard,
		OnFile: func(path string, records []rawrecord.MessageRecord) error {
			calls++
			return sentinel
		},
	})
	if err == nil {
		t.Fatal("Walk with failing OnFile: want error, got nil")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("Walk error = %v, want it to wrap the callback error", err)
	}
	if !strings.Contains(err.Error(), seededDayFiles(t, f)[0]) {
		t.Errorf("Walk error = %q, want it to name the file whose emission failed", err)
	}
	if calls != 1 {
		t.Errorf("OnFile calls = %d, want 1 (the walk must stop at the first callback error)", calls)
	}
}
