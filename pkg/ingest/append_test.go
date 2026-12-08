package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// validRecord builds the smallest record rawrecord.ValidateBytes accepts —
// a complete top-level message mirroring rawrecord's own fixture shape —
// for the given ts, and returns it with its canonical wire bytes. It is
// the test-goroutine front over validFixtureRecord: a fixture that cannot
// be built is a test bug, so failing fast is correct on the test goroutine.
func validRecord(t *testing.T, ts string) (rawrecord.MessageRecord, json.RawMessage) {
	t.Helper()
	rec, wire, err := validFixtureRecord(ts)
	if err != nil {
		t.Fatalf("validRecord (%s): %v", ts, err)
	}
	return rec, wire
}

// validFixtureRecord is validRecord's *testing.T-free core. It returns the
// error instead of calling t.Fatalf so callers on non-test goroutines can
// use it safely: FailNow must only run on the test goroutine (it Goexits
// only the calling goroutine), while a returned error composes with %w
// wrapping. One fixture definition, two ergonomic fronts.
func validFixtureRecord(ts string) (rawrecord.MessageRecord, json.RawMessage, error) {
	raw := json.RawMessage(fmt.Sprintf(`{"type":"message","user":"U06DDJ2UH2M","ts":%q}`, ts))
	digest, err := rawrecord.ContentHash(raw)
	if err != nil {
		return rawrecord.MessageRecord{}, nil, fmt.Errorf("ContentHash fixture: %w", err)
	}
	rec := rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         "T06DDJ2UH2M",
		ConversationID: "C06DDJ2UH2M",
		TS:             ts,
		User:           ptr("U06DDJ2UH2M"),
		Reactions:      []rawrecord.Reaction{},
		Files:          []rawrecord.File{},
		Attachments:    []rawrecord.Attachment{},
		Redaction: rawrecord.RedactionInfo{
			Categories:   []string{},
			Classifier:   "granite3-guardian:8b",
			ClassifiedAt: "2026-12-03T10:00:00Z",
		},
		CollectedAt:   "2026-12-03T10:00:01Z",
		CollectorHost: "collector-1",
		ContentSHA256: digest,
		Raw:           raw,
	}
	wire, err := json.Marshal(rec)
	if err != nil {
		return rawrecord.MessageRecord{}, nil, fmt.Errorf("Marshal fixture: %w", err)
	}
	if err := rawrecord.ValidateBytes(wire); err != nil {
		return rawrecord.MessageRecord{}, nil, fmt.Errorf("fixture is not a valid record: %w", err)
	}
	return rec, wire, nil
}

func ptr[T any](v T) *T { return &v }

// batchFor resolves one record through the appender so tests share the
// production derivation, returning the day-file path, canonical line,
// and dedup key.
func batchFor(t *testing.T, a *appender, ts string) (string, []byte, string) {
	t.Helper()
	rec, wire := validRecord(t, ts)
	rel, line, err := a.resolveRecord(&rec, wire)
	if err != nil {
		t.Fatalf("resolveRecord: %v", err)
	}
	return rel, line, rawrecord.DedupKey(&rec)
}

// runBatch runs a dedup append and fails the test on any write error.
func runBatch(t *testing.T, a *appender, groups map[string][]recordCandidate) (map[int]recordOutcome, map[string]int) {
	t.Helper()
	outcomes, durable, err := a.appendBatchDedup(context.Background(), groups)
	if err != nil {
		t.Fatalf("appendBatchDedup: %v", err)
	}
	return outcomes, durable
}

func TestResolveRecord_ValidRecord(t *testing.T) {
	a := newAppender(t.TempDir(), &locks{})
	rec, wire := validRecord(t, "1712345678.000100")

	rel, line, err := a.resolveRecord(&rec, wire)
	if err != nil {
		t.Fatalf("resolveRecord: %v", err)
	}
	wantRel := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/04/05.jsonl"
	if rel != wantRel {
		t.Errorf("rel = %q, want %q", rel, wantRel)
	}
	if !strings.HasSuffix(string(line), "\n") {
		t.Errorf("line lacks trailing newline: %q", line)
	}
	if string(line[:len(line)-1]) != string(wire) {
		t.Errorf("line body is not the raw bytes as received:\n got %s\nwant %s", line[:len(line)-1], wire)
	}
}

func TestResolveRecord_InvalidIDWrapsSentinel(t *testing.T) {
	a := newAppender(t.TempDir(), &locks{})
	rec, wire := validRecord(t, "1712345678.000100")
	rec.TeamID = "t06ddj2uh2m" // lowercase fails ^[A-Z0-9]+$

	_, _, err := a.resolveRecord(&rec, wire)
	if err == nil {
		t.Fatal("resolveRecord accepted a lowercase team_id")
	}
	if !errors.Is(err, rawrecord.ErrInvalidID) {
		t.Errorf("error does not wrap rawrecord.ErrInvalidID: %v", err)
	}
}

func TestAppendBatch_WritesLinesAndDurableCounts(t *testing.T) {
	root := t.TempDir()
	a := newAppender(root, &locks{})

	rel1, line1, key1 := batchFor(t, a, "1712345678.000100")
	_, line2, key2 := batchFor(t, a, "1712345678.000200")
	other, otherLine, otherKey := batchFor(t, a, "1735689600.000100")
	if other == rel1 {
		t.Fatalf("fixtures unexpectedly share a day file: %s", rel1)
	}

	outcomes, durable := runBatch(t, a, map[string][]recordCandidate{
		rel1:  {{index: 0, line: line1, key: key1}, {index: 1, line: line2, key: key2}},
		other: {{index: 2, line: otherLine, key: otherKey}},
	})
	if durable[rel1] != 2 || durable[other] != 1 {
		t.Errorf("durable = %v, want rel1=2 other=1", durable)
	}
	for _, i := range []int{0, 1, 2} {
		if outcomes[i] != outcomeAccepted {
			t.Errorf("outcomes[%d] = %v, want accepted", i, outcomes[i])
		}
	}

	for rel, want := range map[string]string{
		rel1:  string(line1) + string(line2),
		other: string(otherLine),
	} {
		data, err := a.readFileBytes(rel)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if string(data) != want {
			t.Errorf("%s content = %q, want %q", rel, data, want)
		}
	}

	// Permissions: day files 0600, every directory 0700 (FR-012).
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel1)))
	if err != nil {
		t.Fatalf("stat day file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != rawrecord.FilePerm {
		t.Errorf("day file perm = %o, want %o", perm, rawrecord.FilePerm)
	}
	dir := root
	for _, seg := range strings.Split(filepath.FromSlash(filepath.Dir(rel1)), string(filepath.Separator)) {
		dir = filepath.Join(dir, seg)
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if !info.IsDir() {
			t.Errorf("%s is not a directory", dir)
		}
		if perm := info.Mode().Perm(); perm != rawrecord.DirPerm {
			t.Errorf("dir %s perm = %o, want %o", dir, perm, rawrecord.DirPerm)
		}
	}
}

func TestAppendBatch_AppendOnlyGrowth(t *testing.T) {
	root := t.TempDir()
	a := newAppender(root, &locks{})
	rel, line1, key1 := batchFor(t, a, "1712345678.000100")
	_, line2, key2 := batchFor(t, a, "1712345678.000200")

	runBatch(t, a, map[string][]recordCandidate{rel: {{index: 0, line: line1, key: key1}}})
	first, err := a.readFileBytes(rel)
	if err != nil {
		t.Fatalf("read after first batch: %v", err)
	}

	runBatch(t, a, map[string][]recordCandidate{rel: {{index: 0, line: line2, key: key2}}})
	second, err := a.readFileBytes(rel)
	if err != nil {
		t.Fatalf("read after second batch: %v", err)
	}

	// Existing lines are never modified: the first batch's bytes are a
	// strict prefix of the file's bytes after the second batch (SC-005).
	if len(second) <= len(first) {
		t.Fatalf("file did not grow: %d then %d bytes", len(first), len(second))
	}
	if string(second[:len(first)]) != string(first) {
		t.Errorf("existing lines were modified:\nfirst  %q\nsecond %q", first, second)
	}
}

func TestAppendBatch_DedupOnDiskAndWithinBatch(t *testing.T) {
	root := t.TempDir()
	a := newAppender(root, &locks{})
	rel, line, key := batchFor(t, a, "1712345678.000100")

	// Within-batch: the same key twice in one request → one accepted,
	// one duplicate, one line on disk.
	outcomes, durable := runBatch(t, a, map[string][]recordCandidate{
		rel: {{index: 0, line: line, key: key}, {index: 1, line: line, key: key}},
	})
	if outcomes[0] != outcomeAccepted || outcomes[1] != outcomeDuplicate {
		t.Errorf("within-batch outcomes = %v, want accepted then duplicate", outcomes)
	}
	if durable[rel] != 1 {
		t.Errorf("durable = %d, want 1", durable[rel])
	}

	// On-disk: replaying the same record in a later request writes
	// nothing — the file is byte-identical (FR-010).
	before, err := a.readFileBytes(rel)
	if err != nil {
		t.Fatalf("read before replay: %v", err)
	}
	outcomes, durable = runBatch(t, a, map[string][]recordCandidate{
		rel: {{index: 0, line: line, key: key}},
	})
	if outcomes[0] != outcomeDuplicate {
		t.Errorf("on-disk outcome = %v, want duplicate", outcomes[0])
	}
	if durable[rel] != 0 {
		t.Errorf("durable after replay = %d, want 0 (replay writes nothing)", durable[rel])
	}
	after, err := a.readFileBytes(rel)
	if err != nil {
		t.Fatalf("read after replay: %v", err)
	}
	if string(before) != string(after) {
		t.Errorf("replay changed the file:\nbefore %q\nafter  %q", before, after)
	}

	// A torn final line contributes no keys: cutting the last line mid-
	// JSON simulates a torn write (fails ValidateBytes), so the same
	// record re-appends — the torn line cannot mask a duplicate
	// (data-model.md §7 torn-write footnote).
	torn := append([]byte{}, after[:len(after)/2]...)
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), torn, rawrecord.FilePerm); err != nil {
		t.Fatalf("plant torn file: %v", err)
	}
	if rawrecord.ValidateBytes(torn) == nil {
		t.Fatal("torn fixture unexpectedly passes validation")
	}
	outcomes, _ = runBatch(t, a, map[string][]recordCandidate{
		rel: {{index: 0, line: line, key: key}},
	})
	if outcomes[0] != outcomeAccepted {
		t.Errorf("outcome after torn final line = %v, want accepted", outcomes[0])
	}
}

func TestAppendBatch_SymlinkDirRejected(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "escape.txt")
	if err := os.WriteFile(target, []byte("outside\n"), 0o600); err != nil {
		t.Fatalf("plant target: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "raw")); err != nil {
		t.Fatalf("plant symlink: %v", err)
	}

	a := newAppender(root, &locks{})
	rel, line, key := batchFor(t, a, "1712345678.000100")
	_, durable, err := a.appendBatchDedup(context.Background(), map[string][]recordCandidate{
		rel: {{index: 0, line: line, key: key}},
	})
	if !errors.Is(err, errPathSymlink) {
		t.Fatalf("err = %v, want errPathSymlink", err)
	}
	if durable[rel] != 0 {
		t.Errorf("durable[%s] = %d, want 0", rel, durable[rel])
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(data) != "outside\n" {
		t.Errorf("bytes were written through the symlink: %q", data)
	}
}

func TestAppendBatch_SymlinkDayFileRejected(t *testing.T) {
	root := t.TempDir()
	a := newAppender(root, &locks{})
	rel, line, key := batchFor(t, a, "1712345678.000100")

	dayFile := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dayFile), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	outside := t.TempDir()
	target := filepath.Join(outside, "day.jsonl")
	if err := os.WriteFile(target, []byte("outside\n"), 0o600); err != nil {
		t.Fatalf("plant target: %v", err)
	}
	if err := os.Symlink(target, dayFile); err != nil {
		t.Fatalf("plant day-file symlink: %v", err)
	}

	_, durable, err := a.appendBatchDedup(context.Background(), map[string][]recordCandidate{
		rel: {{index: 0, line: line, key: key}},
	})
	if !errors.Is(err, errPathSymlink) {
		t.Fatalf("err = %v, want errPathSymlink", err)
	}
	if durable[rel] != 0 {
		t.Errorf("durable[%s] = %d, want 0", rel, durable[rel])
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(data) != "outside\n" {
		t.Errorf("bytes were written through the day-file symlink: %q", data)
	}
}

func TestAppendBatch_FileWhereDirNeededRejected(t *testing.T) {
	root := t.TempDir()
	a := newAppender(root, &locks{})
	rel, line, key := batchFor(t, a, "1712345678.000100")

	// Plant a regular file where the tree needs the "raw" directory.
	if err := os.WriteFile(filepath.Join(root, "raw"), []byte("x"), 0o600); err != nil {
		t.Fatalf("plant file: %v", err)
	}

	_, _, err := a.appendBatchDedup(context.Background(), map[string][]recordCandidate{
		rel: {{index: 0, line: line, key: key}},
	})
	if !errors.Is(err, errPathNotDir) {
		t.Fatalf("err = %v, want errPathNotDir", err)
	}
}

func TestAppendBatch_ContextCancelledAbortsBeforeNextFile(t *testing.T) {
	root := t.TempDir()
	a := newAppender(root, &locks{})
	rel1, line1, key1 := batchFor(t, a, "1712345678.000100")
	other, otherLine, otherKey := batchFor(t, a, "1735689600.000100")
	if other == rel1 {
		t.Fatal("fixtures share a day file")
	}

	ctx, cancel := context.WithCancel(context.Background())
	// Cancel before the first file: nothing is written and the durable
	// map still reports every batched file as zero, so a 500 body built
	// from it is complete.
	cancel()
	_, durable, err := a.appendBatchDedup(ctx, map[string][]recordCandidate{
		rel1:  {{index: 0, line: line1, key: key1}},
		other: {{index: 1, line: otherLine, key: otherKey}},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if durable[rel1] != 0 || durable[other] != 0 {
		t.Errorf("durable = %v, want all zero", durable)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel1))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("cancelled batch wrote %s", rel1)
	}
}

func TestAppendBatch_ConcurrentSameFileNoInterleave(t *testing.T) {
	root := t.TempDir()
	a := newAppender(root, &locks{})
	rel, _, _ := batchFor(t, a, "1712345678.000100")

	const goroutines, perGoroutine = 4, 10
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			// Each goroutine writes its own uniquely-ts'd records to
			// the same day file; uniqueness makes any torn or lost line
			// detectable below.
			cands := make([]recordCandidate, perGoroutine)
			for i := range cands {
				rec, wire := validRecord(t, fmt.Sprintf("1712345678.%06d", g*perGoroutine+i+1))
				r, l, err := a.resolveRecord(&rec, wire)
				if err != nil || r != rel {
					t.Errorf("resolveRecord: %v %s", err, r)
					return
				}
				cands[i] = recordCandidate{
					index: g*perGoroutine + i,
					line:  l,
					key:   rawrecord.DedupKey(&rec),
				}
			}
			if _, _, err := a.appendBatchDedup(context.Background(), map[string][]recordCandidate{rel: cands}); err != nil {
				t.Errorf("appendBatchDedup: %v", err)
			}
		}(g)
	}
	wg.Wait()

	data, err := a.readFileBytes(rel)
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != goroutines*perGoroutine {
		t.Fatalf("line count = %d, want %d", len(lines), goroutines*perGoroutine)
	}
	seen := make(map[string]bool, len(lines))
	for i, ln := range lines {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal([]byte(ln), &doc); err != nil {
			t.Fatalf("line %d is not intact JSON (torn write): %q", i, ln)
		}
		if seen[ln] {
			t.Errorf("line %d duplicates an earlier line", i)
		}
		seen[ln] = true
	}
}

func TestAppendBatch_MidnightBoundaryBucketsDays(t *testing.T) {
	root := t.TempDir()
	a := newAppender(root, &locks{})

	// Two records one millisecond apart across a UTC midnight: DayBucket
	// buckets by UTC calendar day, so they land in different day files
	// (T013, FR-006).
	before := time.Date(2026, 12, 4, 23, 59, 59, 900000000, time.UTC)
	after := time.Date(2026, 12, 5, 0, 0, 0, 100000000, time.UTC)
	recBefore, wireBefore := validRecord(t, fmt.Sprintf("%d.%09d", before.Unix(), 900000000))
	recAfter, wireAfter := validRecord(t, fmt.Sprintf("%d.%09d", after.Unix(), 100000000))

	relBefore, lineBefore, err := a.resolveRecord(&recBefore, wireBefore)
	if err != nil {
		t.Fatalf("resolveRecord before-midnight: %v", err)
	}
	relAfter, lineAfter, err := a.resolveRecord(&recAfter, wireAfter)
	if err != nil {
		t.Fatalf("resolveRecord after-midnight: %v", err)
	}
	if relBefore == relAfter {
		t.Fatalf("records across UTC midnight share a day file: %s", relBefore)
	}
	if !strings.HasSuffix(relBefore, "/2026/12/04.jsonl") {
		t.Errorf("before-midnight rel = %q, want .../2026/12/04.jsonl", relBefore)
	}
	if !strings.HasSuffix(relAfter, "/2026/12/05.jsonl") {
		t.Errorf("after-midnight rel = %q, want .../2026/12/05.jsonl", relAfter)
	}

	_, durable := runBatch(t, a, map[string][]recordCandidate{
		relBefore: {{index: 0, line: lineBefore, key: rawrecord.DedupKey(&recBefore)}},
		relAfter:  {{index: 1, line: lineAfter, key: rawrecord.DedupKey(&recAfter)}},
	})
	if durable[relBefore] != 1 || durable[relAfter] != 1 {
		t.Errorf("durable = %v, want one record per day file", durable)
	}
}
