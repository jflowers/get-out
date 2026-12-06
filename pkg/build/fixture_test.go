package build

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// newFixture returns an empty fixture rooted at two fresh temporary
// directories (TC-004), failing the test when creation fails.
func newFixture(t *testing.T) *Fixture {
	t.Helper()
	f, err := NewFixture(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatalf("NewFixture: %v", err)
	}
	return f
}

// newSeededFixture returns a fixture seeded with the default dataset,
// failing the test when seeding fails.
func newSeededFixture(t *testing.T) *Fixture {
	t.Helper()
	f, err := NewSeededFixture(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatalf("NewSeededFixture: %v", err)
	}
	return f
}

// mustRecord builds spec through f.Record, failing the test on error.
// Tests that need an invalid record build a valid one here and then
// mutate a field, so the mutation — not the construction — is what the
// assertion exercises.
func mustRecord(t *testing.T, f *Fixture, spec RecordSpec) rawrecord.MessageRecord {
	t.Helper()
	record, err := f.Record(spec)
	if err != nil {
		t.Fatalf("Record(%s): %v", spec.TS, err)
	}
	return record
}

// readDayFile reads the day file at rel — a DayFiles ledger key,
// raw-root-relative — failing the test on error.
func readDayFile(t *testing.T, f *Fixture, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.RawRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read day file %s: %v", rel, err)
	}
	return data
}

// readDayLines returns the lines of the day file at rel, requiring the
// file to be newline-terminated and free of blank lines — the shape a
// JSONL walker assumes.
func readDayLines(t *testing.T, f *Fixture, rel string) []string {
	t.Helper()
	data := readDayFile(t, f, rel)
	if !bytes.HasSuffix(data, []byte("\n")) {
		t.Fatalf("day file %s: last line is not newline-terminated", rel)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for i, line := range lines {
		if line == "" {
			t.Fatalf("day file %s: blank line at index %d", rel, i)
		}
	}
	return lines
}

// unmarshalLine decodes one JSONL line into a MessageRecord, failing the
// test on error.
func unmarshalLine(t *testing.T, rel string, index int, line string) rawrecord.MessageRecord {
	t.Helper()
	var record rawrecord.MessageRecord
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatalf("day file %s: unmarshal line %d: %v", rel, index, err)
	}
	return record
}

// recordsByTS groups a day file's records by ts, in file order.
func recordsByTS(t *testing.T, f *Fixture, rel string) map[string][]rawrecord.MessageRecord {
	t.Helper()
	grouped := make(map[string][]rawrecord.MessageRecord)
	for i, line := range readDayLines(t, f, rel) {
		record := unmarshalLine(t, rel, i, line)
		grouped[record.TS] = append(grouped[record.TS], record)
	}
	return grouped
}

// derefString renders a *string for error messages without panicking on
// nil.
func derefString(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// isSixtyFourLowercaseHex reports whether s is 64 characters of
// [0-9a-f] — the shape the record contract pins for content_sha256.
func isSixtyFourLowercaseHex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// assertWireContract checks the invariants every valid fixture line
// carries beyond schema validation: version 1, non-empty provenance, an
// unredacted redaction block, and a well-formed digest. context names
// the line in failure messages.
func assertWireContract(t *testing.T, record rawrecord.MessageRecord, context string) {
	t.Helper()
	if record.SchemaVersion != rawrecord.SchemaVersion {
		t.Errorf("%s: schema_version = %d, want %d", context, record.SchemaVersion, rawrecord.SchemaVersion)
	}
	if record.CollectorHost == "" {
		t.Errorf("%s: collector_host is empty", context)
	}
	if record.Redaction.Redacted {
		t.Errorf("%s: redacted = true, want false", context)
	}
	if len(record.Redaction.Categories) != 0 {
		t.Errorf("%s: redaction categories = %v, want empty", context, record.Redaction.Categories)
	}
	if record.Redaction.Classifier == "" {
		t.Errorf("%s: redaction classifier is empty", context)
	}
	if !isSixtyFourLowercaseHex(record.ContentSHA256) {
		t.Errorf("%s: content_sha256 = %q, want 64 lowercase hex characters", context, record.ContentSHA256)
	}
	if record.User == nil || *record.User == "" {
		t.Errorf("%s: user = %v, want non-empty", context, record.User)
	}
}

func TestNewFixture_CreatesEmptyTreeAndTargetDir(t *testing.T) {
	f := newFixture(t)

	if want := filepath.Join(f.ArchiveRoot, "raw"); f.RawRoot != want {
		t.Errorf("RawRoot = %q, want %q", f.RawRoot, want)
	}
	if want := filepath.Join(f.TargetDir, "slack.db"); f.DBPath != want {
		t.Errorf("DBPath = %q, want %q", f.DBPath, want)
	}

	rawEntries, err := os.ReadDir(f.RawRoot)
	if err != nil {
		t.Fatalf("read raw root: %v", err)
	}
	if len(rawEntries) != 0 {
		t.Errorf("raw root has %d entries, want 0", len(rawEntries))
	}
	rawInfo, err := os.Stat(f.RawRoot)
	if err != nil {
		t.Fatalf("stat raw root: %v", err)
	}
	if !rawInfo.IsDir() {
		t.Fatal("raw root is not a directory")
	}
	if got := rawInfo.Mode().Perm(); got != rawrecord.DirPerm {
		t.Errorf("raw root mode = %o, want %o", got, rawrecord.DirPerm)
	}

	// The archive root holds exactly the raw tree — nothing else is
	// pre-created beside it.
	archiveEntries, err := os.ReadDir(f.ArchiveRoot)
	if err != nil {
		t.Fatalf("read archive root: %v", err)
	}
	if len(archiveEntries) != 1 || archiveEntries[0].Name() != "raw" {
		names := make([]string, 0, len(archiveEntries))
		for _, entry := range archiveEntries {
			names = append(names, entry.Name())
		}
		t.Errorf("archive root entries = %v, want exactly [raw]", names)
	}

	targetInfo, err := os.Stat(f.TargetDir)
	if err != nil {
		t.Fatalf("stat target directory: %v", err)
	}
	if !targetInfo.IsDir() {
		t.Error("target directory is not a directory")
	}

	if len(f.Records) != 0 || len(f.DayFiles) != 0 {
		t.Errorf("ledgers are not empty: %d records, %d day files", len(f.Records), len(f.DayFiles))
	}
	if f.TeamA != "" || f.PlainTS != "" || f.ConvCText != "" {
		t.Error("anchors are populated on an empty fixture")
	}
}

func TestNewFixture_RejectsInvalidRoots(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(archive, target *string)
	}{
		{"empty archive root", func(a, _ *string) { *a = "" }},
		{"empty database target directory", func(_, target *string) { *target = "" }},
		{"archive root that is a lone parent reference", func(a, _ *string) { *a = ".." }},
		{"archive root that escapes after cleaning", func(a, _ *string) { *a = "a/../../b" }},
		{"database target that is a lone parent reference", func(_, target *string) { *target = ".." }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			archive := filepath.Join(base, "archive")
			target := filepath.Join(base, "target")
			tc.mutate(&archive, &target)

			f, err := NewFixture(archive, target)
			if err == nil {
				t.Fatal("NewFixture succeeded, want rejection")
			}
			if f != nil {
				t.Error("returned fixture is non-nil on error")
			}

			// Rejection happens before anything is created: the base
			// directory stays empty (SC-004).
			entries, err := os.ReadDir(base)
			if err != nil {
				t.Fatalf("read base directory: %v", err)
			}
			if len(entries) != 0 {
				t.Errorf("rejected fixture created %d entries, want none", len(entries))
			}
		})
	}
}

func TestNewSeededFixture_SeedsTheRawTree(t *testing.T) {
	f := newSeededFixture(t)

	// The anchors are the dataset's stable identifiers and calendar.
	// They are literals here rather than references to the fixture's
	// constants, so a drifted constant fails this contract instead of
	// silently following it.
	anchorChecks := []struct{ name, got, want string }{
		{"TeamA", f.TeamA, "T07FIXA"},
		{"TeamB", f.TeamB, "T07FIXB"},
		{"ConvA", f.ConvA, "C07FIXA"},
		{"ConvB", f.ConvB, "C07FIXB"},
		{"ConvC", f.ConvC, "C07FIXC"},
		{"UserAlice", f.UserAlice, "U07ALICE"},
		{"UserBob", f.UserBob, "U07BOB"},
		{"DayOne", f.DayOne, "2026-11-30"},
		{"DayTwo", f.DayTwo, "2026-12-01"},
		{"DayThree", f.DayThree, "2026-12-02"},
		{"PlainTS", f.PlainTS, "1796032800.000100"},
		{"PlainText", f.PlainText, "alpha: the standup queue is empty"},
		{"EditedTS", f.EditedTS, "1796033400.000200"},
		{"EditedFirstText", f.EditedFirstText, "bravo: first take on the rollout plan"},
		{"EditedFinalText", f.EditedFinalText, "charlie: final take on the rollout plan"},
		{"ParentTS", f.ParentTS, "1796115600.000300"},
		{"ParentText", f.ParentText, "delta: the release thread starts here"},
		{"ReplyTS", f.ReplyTS, "1796117400.000400"},
		{"ReplyText", f.ReplyText, "echo: reply on the release thread"},
		{"TombstoneTS", f.TombstoneTS, "1796119200.000500"},
		{"TombstoneText", f.TombstoneText, "foxtrot: deleting this message soon"},
		{"ConvBTS", f.ConvBTS, "1796122800.000100"},
		{"ConvBText", f.ConvBText, "golf: the ops mirror of the rollout"},
		{"ConvCTS", f.ConvCTS, "1796202000.000100"},
		{"ConvCText", f.ConvCText, "hotel: the second team checks in"},
	}
	for _, check := range anchorChecks {
		if check.got != check.want {
			t.Errorf("%s = %q, want %q", check.name, check.got, check.want)
		}
	}

	// The derived layout: four day files across the three-day calendar,
	// raw-root-relative and sorted — the key form the build-state sidecar
	// will use for its files map.
	wantDayFiles := []string{
		"T07FIXA/C07FIXA/2026/11/30.jsonl",
		"T07FIXA/C07FIXA/2026/12/01.jsonl",
		"T07FIXA/C07FIXB/2026/12/01.jsonl",
		"T07FIXB/C07FIXC/2026/12/02.jsonl",
	}
	if !slices.Equal(f.DayFiles, wantDayFiles) {
		t.Errorf("DayFiles = %v, want %v", f.DayFiles, wantDayFiles)
	}

	// Every seeded day file carries the wire contract on each line and
	// the raw layout's permissions on file and directory.
	wantLineCounts := map[string]int{
		"T07FIXA/C07FIXA/2026/11/30.jsonl": 3, // plain, edited revisions
		"T07FIXA/C07FIXA/2026/12/01.jsonl": 4, // parent, reply, tombstone pair
		"T07FIXA/C07FIXB/2026/12/01.jsonl": 1,
		"T07FIXB/C07FIXC/2026/12/02.jsonl": 1,
	}
	for _, rel := range wantDayFiles {
		path := filepath.Join(f.RawRoot, filepath.FromSlash(rel))
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat day file %s: %v", rel, err)
		}
		if got := info.Mode().Perm(); got != rawrecord.FilePerm {
			t.Errorf("day file %s: mode %o, want %o", rel, got, rawrecord.FilePerm)
		}
		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatalf("stat day directory of %s: %v", rel, err)
		}
		if got := dirInfo.Mode().Perm(); got != rawrecord.DirPerm {
			t.Errorf("day directory of %s: mode %o, want %o", rel, got, rawrecord.DirPerm)
		}

		lines := readDayLines(t, f, rel)
		if got := len(lines); got != wantLineCounts[rel] {
			t.Errorf("day file %s: %d lines, want %d", rel, got, wantLineCounts[rel])
		}
		for i, line := range lines {
			if err := rawrecord.ValidateBytes([]byte(line)); err != nil {
				t.Errorf("day file %s: line %d fails validation: %v", rel, i, err)
				continue
			}
			record := unmarshalLine(t, rel, i, line)
			assertWireContract(t, record, fmt.Sprintf("%s line %d", rel, i))
		}
	}
	if len(f.Records) != 9 {
		t.Errorf("Records = %d entries, want 9", len(f.Records))
	}

	// DayOne, ConvA: the plain message plus the edited message's two
	// revisions — superseded text first, winning revision last.
	dayOneByTS := recordsByTS(t, f, "T07FIXA/C07FIXA/2026/11/30.jsonl")
	plain := dayOneByTS["1796032800.000100"]
	if len(plain) != 1 {
		t.Fatalf("plain message: %d records, want 1", len(plain))
	}
	if derefString(plain[0].Text) != "alpha: the standup queue is empty" {
		t.Errorf("plain message text = %q", derefString(plain[0].Text))
	}
	if plain[0].Deleted || plain[0].ThreadTS != nil {
		t.Errorf("plain message carries deleted or thread state: %+v", plain[0])
	}
	if *plain[0].User != "U07ALICE" {
		t.Errorf("plain message user = %q, want U07ALICE", *plain[0].User)
	}
	edited := dayOneByTS["1796033400.000200"]
	if len(edited) != 2 {
		t.Fatalf("edited revisions: %d records, want 2", len(edited))
	}
	first, final := edited[0], edited[1]
	if derefString(first.Text) != "bravo: first take on the rollout plan" || first.CollectedAt != "2026-11-30T10:10:30Z" {
		t.Errorf("superseded revision: text %q, collected_at %q", derefString(first.Text), first.CollectedAt)
	}
	if derefString(final.Text) != "charlie: final take on the rollout plan" || final.CollectedAt != "2026-11-30T10:11:30Z" {
		t.Errorf("winning revision: text %q, collected_at %q", derefString(final.Text), final.CollectedAt)
	}
	if first.CollectedAt >= final.CollectedAt {
		t.Error("winning revision does not carry the greater collected_at")
	}

	// DayTwo, ConvA: the thread pair and the tombstone pair.
	dayTwoByTS := recordsByTS(t, f, "T07FIXA/C07FIXA/2026/12/01.jsonl")
	parent := dayTwoByTS["1796115600.000300"]
	if len(parent) != 1 || parent[0].ThreadTS != nil {
		t.Fatalf("thread parent: %d records, want 1 top-level", len(parent))
	}
	if derefString(parent[0].Text) != "delta: the release thread starts here" || *parent[0].User != "U07ALICE" {
		t.Errorf("thread parent: text %q, user %q", derefString(parent[0].Text), derefString(parent[0].User))
	}
	reply := dayTwoByTS["1796117400.000400"]
	if len(reply) != 1 {
		t.Fatalf("thread reply: %d records, want 1", len(reply))
	}
	if reply[0].ThreadTS == nil || *reply[0].ThreadTS != "1796115600.000300" {
		t.Errorf("thread reply thread_ts = %v, want the parent's ts", reply[0].ThreadTS)
	}
	if derefString(reply[0].Text) != "echo: reply on the release thread" {
		t.Errorf("thread reply text = %q", derefString(reply[0].Text))
	}
	tombstones := dayTwoByTS["1796119200.000500"]
	if len(tombstones) != 2 {
		t.Fatalf("tombstone pair: %d records, want 2", len(tombstones))
	}
	live, tomb := tombstones[0], tombstones[1]
	if live.Deleted || derefString(live.Text) != "foxtrot: deleting this message soon" {
		t.Errorf("tombstone predecessor: deleted %t, text %q", live.Deleted, derefString(live.Text))
	}
	if !tomb.Deleted || derefString(tomb.Text) != "" {
		t.Errorf("tombstone: deleted %t, text %q", tomb.Deleted, derefString(tomb.Text))
	}
	if live.CollectedAt >= tomb.CollectedAt {
		t.Error("tombstone does not carry the greater collected_at")
	}

	// The ledger holds the seed order — the deterministic order later
	// phases replay when streaming records into the store.
	wantLedgerOrder := []string{
		"1796032800.000100", // alpha, plain
		"1796033400.000200", // bravo, superseded revision
		"1796033400.000200", // charlie, winning revision
		"1796115600.000300", // delta, thread parent
		"1796117400.000400", // echo, thread reply
		"1796119200.000500", // foxtrot, live predecessor
		"1796119200.000500", // the tombstone
		"1796122800.000100", // golf, ConvB
		"1796202000.000100", // hotel, ConvC
	}
	if len(f.Records) != len(wantLedgerOrder) {
		t.Fatalf("Records = %d entries, want %d", len(f.Records), len(wantLedgerOrder))
	}
	for i, want := range wantLedgerOrder {
		if got := f.Records[i].TS; got != want {
			t.Errorf("Records[%d].TS = %q, want %q", i, got, want)
		}
	}
	if f.Records[4].ThreadTS == nil || *f.Records[4].ThreadTS != f.ParentTS {
		t.Errorf("Records[4] (reply) thread_ts = %v, want %q", f.Records[4].ThreadTS, f.ParentTS)
	}
	if !f.Records[6].Deleted {
		t.Error("Records[6] (tombstone) deleted = false, want true")
	}
	if f.Records[8].TeamID != f.TeamB || f.Records[8].ConversationID != f.ConvC {
		t.Errorf("Records[8] = %s/%s, want %s/%s", f.Records[8].TeamID, f.Records[8].ConversationID, f.TeamB, f.ConvC)
	}
}

func TestNewSeededFixture_IsDeterministicAcrossFixtures(t *testing.T) {
	left := newSeededFixture(t)
	right := newSeededFixture(t)

	if !slices.Equal(left.DayFiles, right.DayFiles) {
		t.Errorf("day-file ledgers differ: %v vs %v", left.DayFiles, right.DayFiles)
	}
	for _, rel := range left.DayFiles {
		leftBytes := readDayFile(t, left, rel)
		rightBytes := readDayFile(t, right, rel)
		if !bytes.Equal(leftBytes, rightBytes) {
			t.Errorf("day file %s differs between independently seeded fixtures", rel)
		}
	}

	if len(left.Records) != len(right.Records) {
		t.Fatalf("record ledgers differ in length: %d vs %d", len(left.Records), len(right.Records))
	}
	for i := range left.Records {
		leftJSON, err := json.Marshal(left.Records[i])
		if err != nil {
			t.Fatalf("marshal record %d: %v", i, err)
		}
		rightJSON, err := json.Marshal(right.Records[i])
		if err != nil {
			t.Fatalf("marshal record %d: %v", i, err)
		}
		if !bytes.Equal(leftJSON, rightJSON) {
			t.Errorf("record %d differs between independently seeded fixtures", i)
		}
	}
}

func TestFixtureRecord_BuildsValidRecords(t *testing.T) {
	f := newFixture(t)
	spec := RecordSpec{
		TeamID:         "T08RECBLD",
		ConversationID: "C08RECBLD",
		TS:             "1796032800.000100",
		User:           "U08ALICE",
		Text:           "india: a record built to order",
		CollectedAt:    "2026-11-30T10:00:30Z",
	}

	t.Run("plain message", func(t *testing.T) {
		record, err := f.Record(spec)
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		assertWireContract(t, record, "plain message")
		if record.TeamID != spec.TeamID || record.ConversationID != spec.ConversationID || record.TS != spec.TS {
			t.Errorf("identity fields drifted: %+v", record)
		}
		if record.ThreadTS != nil {
			t.Errorf("thread_ts = %q, want nil", *record.ThreadTS)
		}
		if record.Deleted {
			t.Error("deleted = true, want false")
		}
		if record.Text == nil || *record.Text != spec.Text {
			t.Errorf("text = %v, want %q", record.Text, spec.Text)
		}
		if record.User == nil || *record.User != spec.User {
			t.Errorf("user = %v, want %q", record.User, spec.User)
		}
		if record.CollectedAt != spec.CollectedAt {
			t.Errorf("collected_at = %q, want %q", record.CollectedAt, spec.CollectedAt)
		}
		if record.Redaction.ClassifiedAt != spec.CollectedAt {
			t.Errorf("classified_at = %q, want %q", record.Redaction.ClassifiedAt, spec.CollectedAt)
		}
	})

	t.Run("raw object mirrors the spec", func(t *testing.T) {
		record, err := f.Record(spec)
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		var raw map[string]string
		if err := json.Unmarshal(record.Raw, &raw); err != nil {
			t.Fatalf("unmarshal raw object: %v", err)
		}
		want := map[string]string{"text": spec.Text, "ts": spec.TS, "type": "message", "user": spec.User}
		if !maps.Equal(raw, want) {
			t.Errorf("raw object = %v, want %v", raw, want)
		}
	})

	t.Run("thread reply", func(t *testing.T) {
		replySpec := spec
		replySpec.TS = "1796117400.000400"
		replySpec.ThreadTS = "1796115600.000300"
		record, err := f.Record(replySpec)
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		if record.ThreadTS == nil || *record.ThreadTS != replySpec.ThreadTS {
			t.Errorf("thread_ts = %v, want %q", record.ThreadTS, replySpec.ThreadTS)
		}
	})

	t.Run("tombstone", func(t *testing.T) {
		tombSpec := spec
		tombSpec.TS = "1796119200.000500"
		tombSpec.Text = ""
		tombSpec.Deleted = true
		record, err := f.Record(tombSpec)
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		if !record.Deleted {
			t.Error("deleted = false, want true")
		}
		if record.Text == nil || *record.Text != "" {
			t.Errorf("text = %v, want non-nil empty string", record.Text)
		}
	})

	t.Run("deterministic for identical specs", func(t *testing.T) {
		first, err := f.Record(spec)
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		second, err := f.Record(spec)
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		firstJSON, err := json.Marshal(first)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		secondJSON, err := json.Marshal(second)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if !bytes.Equal(firstJSON, secondJSON) {
			t.Error("identical specs built different records")
		}
	})

	t.Run("distinct digests for distinct text", func(t *testing.T) {
		other := spec
		other.Text = "juliet: the same identity, different words"
		first, err := f.Record(spec)
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		second, err := f.Record(other)
		if err != nil {
			t.Fatalf("Record: %v", err)
		}
		if first.ContentSHA256 == second.ContentSHA256 {
			t.Error("records with different text share a content digest")
		}
	})
}

func TestFixtureRecord_RejectsInvalidSpecs(t *testing.T) {
	f := newFixture(t)
	base := RecordSpec{
		TeamID:         "T08RECRJT",
		ConversationID: "C08RECRJT",
		TS:             "1796032800.000100",
		User:           "U08ALICE",
		Text:           "kilo: a spec that should have been valid",
		CollectedAt:    "2026-11-30T10:00:30Z",
	}
	cases := []struct {
		name   string
		mutate func(*RecordSpec)
	}{
		{"lowercase team id", func(s *RecordSpec) { s.TeamID = "t08recrjt" }},
		{"empty conversation id", func(s *RecordSpec) { s.ConversationID = "" }},
		{"ts without microseconds", func(s *RecordSpec) { s.TS = "1796032800" }},
		{"thread ts without microseconds", func(s *RecordSpec) { s.ThreadTS = "1796115600" }},
		{"empty user", func(s *RecordSpec) { s.User = "" }},
		{"collected_at that is not RFC 3339", func(s *RecordSpec) { s.CollectedAt = "2026-11-30 10:00:30" }},
		{"empty collected_at", func(s *RecordSpec) { s.CollectedAt = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := base
			tc.mutate(&spec)
			record, err := f.Record(spec)
			if err == nil {
				t.Fatal("Record succeeded, want schema rejection")
			}
			if record.SchemaVersion != 0 || record.TS != "" {
				t.Errorf("returned record is not the zero value: %+v", record)
			}
		})
	}
}

func TestFixtureAppend_WritesValidatedLinesAndUpdatesLedger(t *testing.T) {
	f := newFixture(t)

	first := mustRecord(t, f, RecordSpec{
		TeamID: "T08APPND", ConversationID: "C08APPND",
		TS: "1796032800.000100", User: "U08ALICE",
		Text: "india: the first appended line", CollectedAt: "2026-11-30T10:00:30Z",
	})
	if err := f.Append(first); err != nil {
		t.Fatalf("Append first: %v", err)
	}
	rel := "T08APPND/C08APPND/2026/11/30.jsonl"
	if want := []string{rel}; !slices.Equal(f.DayFiles, want) {
		t.Errorf("DayFiles = %v, want %v", f.DayFiles, want)
	}
	if len(f.Records) != 1 || f.Records[0].TS != first.TS {
		t.Errorf("Records = %d entries, want the appended record", len(f.Records))
	}
	lines := readDayLines(t, f, rel)
	if len(lines) != 1 {
		t.Fatalf("day file holds %d lines, want 1", len(lines))
	}
	if err := rawrecord.ValidateBytes([]byte(lines[0])); err != nil {
		t.Errorf("appended line fails validation: %v", err)
	}

	// A second record on the same day grows the same file without
	// duplicating the ledger entry.
	second := mustRecord(t, f, RecordSpec{
		TeamID: "T08APPND", ConversationID: "C08APPND",
		TS: "1796036400.000200", User: "U08BOB",
		Text: "juliet: the second line of the same day", CollectedAt: "2026-11-30T11:00:30Z",
	})
	if err := f.Append(second); err != nil {
		t.Fatalf("Append second: %v", err)
	}
	if want := []string{rel}; !slices.Equal(f.DayFiles, want) {
		t.Errorf("DayFiles = %v, want %v", f.DayFiles, want)
	}
	if len(f.Records) != 2 {
		t.Errorf("Records = %d entries, want 2", len(f.Records))
	}
	if got := len(readDayLines(t, f, rel)); got != 2 {
		t.Errorf("day file holds %d lines, want 2", got)
	}

	// A record on a later day adds a second, sorted ledger entry.
	third := mustRecord(t, f, RecordSpec{
		TeamID: "T08APPND", ConversationID: "C08APPND",
		TS: "1796119200.000300", User: "U08ALICE",
		Text: "kilo: the next calendar day", CollectedAt: "2026-12-01T10:00:30Z",
	})
	if err := f.Append(third); err != nil {
		t.Fatalf("Append third: %v", err)
	}
	wantDayFiles := []string{
		"T08APPND/C08APPND/2026/11/30.jsonl",
		"T08APPND/C08APPND/2026/12/01.jsonl",
	}
	if !slices.Equal(f.DayFiles, wantDayFiles) {
		t.Errorf("DayFiles = %v, want %v", f.DayFiles, wantDayFiles)
	}

	// An invalid record aborts the append, leaves the day file's bytes
	// unchanged, and adds nothing to either ledger.
	nextDayRel := "T08APPND/C08APPND/2026/12/01.jsonl"
	before := readDayFile(t, f, nextDayRel)
	bad := mustRecord(t, f, RecordSpec{
		TeamID: "T08APPND", ConversationID: "C08APPND",
		TS: "1796119200.000900", User: "U08ALICE",
		Text: "lima: never lands", CollectedAt: "2026-12-01T10:01:30Z",
	})
	bad.TeamID = "t08appnd" // violates the identity charset; the schema gate rejects it
	if err := f.Append(bad); err == nil {
		t.Fatal("Append of an invalid record succeeded, want rejection")
	}
	if after := readDayFile(t, f, nextDayRel); !bytes.Equal(before, after) {
		t.Error("rejected append modified the day file")
	}
	if len(f.Records) != 3 || len(f.DayFiles) != 2 {
		t.Errorf("rejected append changed the ledgers: %d records, %d day files", len(f.Records), len(f.DayFiles))
	}

	// Records earlier in a multi-record call stay durable when a later
	// record fails: the fixture is a seeding helper, not a transaction.
	good := mustRecord(t, f, RecordSpec{
		TeamID: "T08APPND", ConversationID: "C08APPND",
		TS: "1796119200.000600", User: "U08ALICE",
		Text: "mike: lands before the failure", CollectedAt: "2026-12-01T10:02:30Z",
	})
	worse := mustRecord(t, f, RecordSpec{
		TeamID: "T08APPND", ConversationID: "C08APPND",
		TS: "1796119200.000700", User: "U08ALICE",
		Text: "november: never lands either", CollectedAt: "2026-12-01T10:03:30Z",
	})
	worse.ConversationID = "c08appnd"
	if err := f.Append(good, worse); err == nil {
		t.Fatal("Append with a trailing invalid record succeeded, want rejection")
	}
	if len(f.Records) != 4 || f.Records[3].TS != good.TS {
		t.Errorf("Records = %d entries, want the pre-failure record last", len(f.Records))
	}
	if got := len(readDayLines(t, f, nextDayRel)); got != 2 {
		t.Errorf("day file holds %d lines, want 2 (third and good)", got)
	}
}

func TestFixtureAppend_ConcurrentAppendsAreLineAtomic(t *testing.T) {
	f := newFixture(t)
	const writers = 8

	var wg sync.WaitGroup
	errs := make(chan error, 2*writers)
	for i := 0; i < writers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			record, err := f.Record(RecordSpec{
				TeamID: "T09RACEY", ConversationID: "C09RACEY",
				TS: fmt.Sprintf("1796032800.%06d", 100+i), User: "U09ALICE",
				Text: fmt.Sprintf("oscar: writer %d lands whole", i), CollectedAt: "2026-11-30T10:00:30Z",
			})
			if err != nil {
				errs <- err
				return
			}
			errs <- f.Append(record)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent append: %v", err)
		}
	}

	rel := "T09RACEY/C09RACEY/2026/11/30.jsonl"
	if want := []string{rel}; !slices.Equal(f.DayFiles, want) {
		t.Errorf("DayFiles = %v, want %v", f.DayFiles, want)
	}
	lines := readDayLines(t, f, rel)
	if len(lines) != writers {
		t.Fatalf("day file holds %d lines, want %d", len(lines), writers)
	}
	seenTS := make(map[string]bool)
	for i, line := range lines {
		if err := rawrecord.ValidateBytes([]byte(line)); err != nil {
			t.Fatalf("line %d is torn or invalid: %v", i, err)
		}
		record := unmarshalLine(t, rel, i, line)
		if seenTS[record.TS] {
			t.Errorf("ts %q appears more than once", record.TS)
		}
		seenTS[record.TS] = true
	}
	if len(f.Records) != writers {
		t.Errorf("Records = %d entries, want %d", len(f.Records), writers)
	}
}

func TestFixtureDayFile_DerivesLayoutPaths(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name string
		team string
		conv string
		ts   string
		want string
	}{
		{"day one of the dataset calendar", "T07FIXA", "C07FIXA", "1796032800.000100", "raw/T07FIXA/C07FIXA/2026/11/30.jsonl"},
		{"across the month boundary", "T07FIXA", "C07FIXA", "1796119200.000500", "raw/T07FIXA/C07FIXA/2026/12/01.jsonl"},
		{"the second team's conversation", "T07FIXB", "C07FIXC", "1796202000.000100", "raw/T07FIXB/C07FIXC/2026/12/02.jsonl"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.DayFile(tc.team, tc.conv, tc.ts)
			if err != nil {
				t.Fatalf("DayFile: %v", err)
			}
			want := filepath.Join(f.ArchiveRoot, filepath.FromSlash(tc.want))
			if got != want {
				t.Errorf("DayFile = %q, want %q", got, want)
			}
			// DayFile derives paths; it never creates the file.
			if _, err := os.Stat(got); !os.IsNotExist(err) {
				t.Errorf("day file exists or stat failed unexpectedly: %v", err)
			}
		})
	}

	t.Run("rejects invalid identities", func(t *testing.T) {
		invalid := []struct{ name, team, conv, ts string }{
			{"lowercase team", "t07fixa", "C07FIXA", "1796032800.000100"},
			{"empty conversation", "T07FIXA", "", "1796032800.000100"},
			{"malformed ts", "T07FIXA", "C07FIXA", "not-a-ts"},
		}
		for _, tc := range invalid {
			got, err := f.DayFile(tc.team, tc.conv, tc.ts)
			if err == nil {
				t.Errorf("%s: DayFile succeeded, want rejection", tc.name)
			}
			if got != "" {
				t.Errorf("%s: DayFile = %q, want empty", tc.name, got)
			}
		}
	})
}
