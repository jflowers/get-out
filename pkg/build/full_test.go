package build

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/store"
)

// fullOptions returns the options of a plain rebuild of f's seeded tree —
// canonical raw root and target, discarded warnings, no metadata seam, no
// device override — the baseline every test in this file mutates from.
func fullOptions(f *Fixture) FullOptions {
	return FullOptions{RawRoot: f.RawRoot, DB: f.DBPath, Warn: io.Discard}
}

// runFull runs Full for opts, failing the test when it errors.
func runFull(t *testing.T, opts FullOptions) *FullResult {
	t.Helper()
	result, err := Full(opts)
	if err != nil {
		t.Fatalf("Full(%s): %v", opts.DB, err)
	}
	return result
}

// fixtureTempPath returns the temporary database path build-full-rebuild
// FR-003 pins for a rebuild of the fixture's canonical target: slack.db.building
// beside slack.db. The name is spelled out rather than derived from the
// production helper, so a drifted suffix fails this contract instead of
// silently following it.
func fixtureTempPath(f *Fixture) string {
	return filepath.Join(f.TargetDir, "slack.db.building")
}

// fixtureAllowlist returns the view allowlist covering every seeded
// conversation, so a read-side view sees the whole dataset.
func fixtureAllowlist(f *Fixture) []string {
	return []string{f.ConvA, f.ConvB, f.ConvC}
}

// openReadView opens the database at path read-only — the post-swap
// consumption mode, which needs no write access (FR-004's checkpoint
// contract) — and returns the view authorized for allowlist, closing the
// store at test end.
func openReadView(t *testing.T, path string, allowlist []string) *store.View {
	t.Helper()
	st, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatalf("open store read-only %s: %v", path, err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close read-only store %s: %v", path, err)
		}
	})
	view, err := st.View(allowlist)
	if err != nil {
		t.Fatalf("view %s: %v", path, err)
	}
	return view
}

// searchTexts returns the post-redaction texts of every live message matching
// query, sorted, so assertions pin the full result set rather than a sample.
func searchTexts(t *testing.T, view *store.View, query string) []string {
	t.Helper()
	messages, err := view.Search(query, store.SearchOptions{})
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	texts := make([]string, 0, len(messages))
	for _, message := range messages {
		if message.Text == nil {
			texts = append(texts, "<nil>")
			continue
		}
		texts = append(texts, *message.Text)
	}
	slices.Sort(texts)
	return texts
}

// assertFileMode asserts path is a regular file with exactly perm — the
// owner-only rule every build-owned file carries (FR-003, FR-008).
func assertFileMode(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file", path)
	}
	if got := info.Mode().Perm(); got != perm {
		t.Errorf("%s mode = %o, want %o", path, got, perm)
	}
}

// assertDirMode asserts path is a directory with exactly perm.
func assertDirMode(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", path)
	}
	if got := info.Mode().Perm(); got != perm {
		t.Errorf("%s mode = %o, want %o", path, got, perm)
	}
}

// assertAbsent asserts path does not exist — FR-003's no-temp-remains rule.
func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s exists or stat failed unexpectedly: %v", path, err)
	}
}

// stubMetadata is the MetadataResolver test double (FR-009's seam): it counts
// and records every ObserveRecords call, runs an optional mid-populate hook,
// and returns the configured rows — or the configured injected error — from
// Resolve.
type stubMetadata struct {
	observeErr error
	resolveErr error
	onObserve  func([]rawrecord.MessageRecord)

	observeCalls    int
	observedRecords []rawrecord.MessageRecord
	resolveCalls    int

	conversations []store.Conversation
	users         []store.User
}

// ObserveRecords implements MetadataResolver.
func (s *stubMetadata) ObserveRecords(records []rawrecord.MessageRecord) error {
	s.observeCalls++
	s.observedRecords = append(s.observedRecords, records...)
	if s.onObserve != nil {
		s.onObserve(records)
	}
	return s.observeErr
}

// Resolve implements MetadataResolver.
func (s *stubMetadata) Resolve() ([]store.Conversation, []store.User, error) {
	s.resolveCalls++
	return s.conversations, s.users, s.resolveErr
}

func TestFull_PopulatesAndSwapsSeededTree(t *testing.T) {
	f := newSeededFixture(t)

	result := runFull(t, fullOptions(f))

	// The walk counts mirror the seeded dataset exactly (FR-001, FR-002):
	// four day files, nine records, nothing rejected or skipped.
	if result.Walk.DayFiles != len(f.DayFiles) {
		t.Errorf("DayFiles = %d, want %d", result.Walk.DayFiles, len(f.DayFiles))
	}
	if result.Walk.Records != len(f.Records) {
		t.Errorf("Records = %d, want %d", result.Walk.Records, len(f.Records))
	}
	if result.Walk.RejectedLines != 0 || result.Walk.SkippedSymlinks != 0 || result.Walk.SkippedLockedFiles != 0 {
		t.Errorf("clean tree reported rejections or skips: %+v", result.Walk)
	}
	// No resolver configured: a messages-only rebuild (FR-009's nil seam).
	if result.Conversations != 0 || result.Users != 0 {
		t.Errorf("metadata counts without a resolver: conversations %d, users %d",
			result.Conversations, result.Users)
	}

	// FR-003: no temp footprint remains beside the swapped target.
	assertAbsent(t, fixtureTempPath(f))
	assertAbsent(t, filepath.Join(f.TargetDir, "slack.db.building-wal"))
	assertAbsent(t, filepath.Join(f.TargetDir, "slack.db.building-shm"))

	// The swapped database and its sidecars are owner-only (FR-003, FR-004).
	assertFileMode(t, f.DBPath, FilePerm)
	assertFileMode(t, filepath.Join(f.TargetDir, "slack.db-wal"), FilePerm)
	assertFileMode(t, filepath.Join(f.TargetDir, "slack.db-shm"), FilePerm)

	view := openReadView(t, f.DBPath, fixtureAllowlist(f))

	// Every live seeded text is searchable exactly once; superseded and
	// tombstoned revisions never surface (FR-001's revision resolution).
	liveTexts := map[string]string{
		"alpha":   f.PlainText,
		"charlie": f.EditedFinalText,
		"delta":   f.ParentText,
		"echo":    f.ReplyText,
		"golf":    f.ConvBText,
		"hotel":   f.ConvCText,
	}
	for token, want := range liveTexts {
		if got := searchTexts(t, view, token); !slices.Equal(got, []string{want}) {
			t.Errorf("search %q = %v, want exactly [%s]", token, got, want)
		}
	}
	for _, token := range []string{"bravo", "foxtrot"} {
		if got := searchTexts(t, view, token); len(got) != 0 {
			t.Errorf("search %q = %v, want no results", token, got)
		}
	}

	// The thread pair survives the rebuild intact.
	thread, err := view.GetThread(f.ConvA, f.ParentTS)
	if err != nil {
		t.Fatalf("get thread %s/%s: %v", f.ConvA, f.ParentTS, err)
	}
	if thread == nil {
		t.Fatalf("thread %s/%s not found", f.ConvA, f.ParentTS)
	}
	if thread.Parent.Text == nil || *thread.Parent.Text != f.ParentText {
		t.Errorf("thread parent text = %v, want %q", thread.Parent.Text, f.ParentText)
	}
	if len(thread.Replies) != 1 || thread.Replies[0].Text == nil || *thread.Replies[0].Text != f.ReplyText {
		t.Errorf("thread replies = %+v, want the single %q reply", thread.Replies, f.ReplyText)
	}
}

func TestFull_TempDatabaseLivesBesideTarget(t *testing.T) {
	f := newSeededFixture(t)
	runFull(t, fullOptions(f)) // establish the live database

	liveBefore, err := os.ReadFile(f.DBPath)
	if err != nil {
		t.Fatalf("read live database: %v", err)
	}

	// Mid-populate, observed from inside the metadata seam: the temp
	// database exists beside the live one, owner-only, while the live
	// database's bytes are untouched — the rebuild never writes the live
	// path (FR-003).
	stub := &stubMetadata{
		onObserve: func([]rawrecord.MessageRecord) {
			assertFileMode(t, fixtureTempPath(f), FilePerm)
			liveDuring, err := os.ReadFile(f.DBPath)
			if err != nil {
				t.Errorf("read live database mid-populate: %v", err)
				return
			}
			if !bytes.Equal(liveBefore, liveDuring) {
				t.Error("live database changed while the temp database populated")
			}
		},
	}
	opts := fullOptions(f)
	opts.Metadata = stub
	runFull(t, opts)

	if stub.observeCalls == 0 {
		t.Fatal("onObserve never fired; the mid-populate assertions did not run")
	}
	// The swap frees the temp name for the next rebuild.
	assertAbsent(t, fixtureTempPath(f))
}

func TestFull_PopulateFailureRemovesTempAndLeavesLiveDB(t *testing.T) {
	f := newSeededFixture(t)
	runFull(t, fullOptions(f)) // establish the live database

	liveBefore, err := os.ReadFile(f.DBPath)
	if err != nil {
		t.Fatalf("read live database: %v", err)
	}

	injected := errors.New("injected metadata failure")
	cases := []struct {
		name      string
		stub      *stubMetadata
		wantInErr string
	}{
		// The walk error names the day file being emitted when
		// ObserveRecords fails (FR-009), aborting the file before any of
		// its records store.
		{"observe failure", &stubMetadata{observeErr: injected}, f.DayFiles[0]},
		// Resolve runs after the walk, so its failure is reported by the
		// populate step itself, after every message batch committed.
		{"resolve failure", &stubMetadata{resolveErr: injected}, "resolve metadata"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := fullOptions(f)
			opts.Metadata = tc.stub

			result, err := Full(opts)
			if err == nil {
				t.Fatal("Full succeeded, want failure")
			}
			if result != nil {
				t.Error("result is non-nil on failure")
			}
			if !errors.Is(err, injected) {
				t.Errorf("error chain loses the injected error: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Errorf("error %q does not name %q", err, tc.wantInErr)
			}

			// FR-003: the live database is byte-identical and its sidecar
			// pair untouched...
			liveAfter, err := os.ReadFile(f.DBPath)
			if err != nil {
				t.Fatalf("read live database: %v", err)
			}
			if !bytes.Equal(liveBefore, liveAfter) {
				t.Error("live database changed on a failed rebuild")
			}
			assertFileMode(t, filepath.Join(f.TargetDir, "slack.db-wal"), FilePerm)
			assertFileMode(t, filepath.Join(f.TargetDir, "slack.db-shm"), FilePerm)
			// ...and the temp footprint — the database and both sidecars,
			// the pair the doomed store's close persists — is fully removed.
			assertAbsent(t, fixtureTempPath(f))
			assertAbsent(t, filepath.Join(f.TargetDir, "slack.db.building-wal"))
			assertAbsent(t, filepath.Join(f.TargetDir, "slack.db.building-shm"))
		})
	}
}

func TestFull_EmptyTreeBuildsValidEmptyDatabase(t *testing.T) {
	cases := []struct {
		name    string
		rawRoot func(f *Fixture) string
	}{
		// A raw root that exists but holds nothing.
		{"empty raw root", func(f *Fixture) string { return f.RawRoot }},
		// A raw root that was never created: a fresh archive host runs
		// build before any ingest has landed (FR-010).
		{"missing raw root", func(f *Fixture) string { return filepath.Join(f.RawRoot, "never-created") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			opts := fullOptions(f)
			opts.RawRoot = tc.rawRoot(f)

			result := runFull(t, opts)

			if result.Walk != (WalkResult{}) {
				t.Errorf("walk counts = %+v, want zero", result.Walk)
			}
			if result.Conversations != 0 || result.Users != 0 {
				t.Errorf("metadata counts = %d conversations, %d users, want zero",
					result.Conversations, result.Users)
			}

			// The empty rebuild is still a valid database: schema
			// migrated, openable read-only, zero rows (FR-010).
			view := openReadView(t, f.DBPath, []string{fixtureConvA, fixtureConvB, fixtureConvC})
			if got := searchTexts(t, view, "alpha"); len(got) != 0 {
				t.Errorf("empty rebuild search = %v, want no results", got)
			}
			conversations, err := view.ListConversations()
			if err != nil {
				t.Fatalf("list conversations: %v", err)
			}
			if len(conversations) != 0 {
				t.Errorf("empty rebuild conversations = %+v, want none", conversations)
			}
		})
	}
}

func TestFull_BatchChunkingPreservesFileOrderTieBreaks(t *testing.T) {
	f := newSeededFixture(t)

	// Two revisions of one message sharing ts and collected_at: the raw
	// contract breaks equal-collected_at ties by file order, so the second
	// line wins revision resolution. BatchSize 1 stores each revision in
	// its own transaction, so the winner must come from stream order, not
	// from any same-transaction grouping (FR-002, FR-005).
	first := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             "1796212800.000700",
		User:           f.UserAlice,
		Text:           "juliet: first tie-break take",
		CollectedAt:    "2026-12-02T12:00:30Z",
	})
	second := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             "1796212800.000700",
		User:           f.UserBob,
		Text:           "kilo: second tie-break take",
		CollectedAt:    "2026-12-02T12:00:30Z",
	})
	if err := f.Append(first, second); err != nil {
		t.Fatalf("append tie-break pair: %v", err)
	}

	opts := fullOptions(f)
	opts.BatchSize = 1
	result := runFull(t, opts)

	if result.Walk.Records != len(f.Records) {
		t.Errorf("Records = %d, want %d", result.Walk.Records, len(f.Records))
	}
	if result.Walk.DayFiles != len(f.DayFiles) {
		t.Errorf("DayFiles = %d, want %d", result.Walk.DayFiles, len(f.DayFiles))
	}

	view := openReadView(t, f.DBPath, fixtureAllowlist(f))
	if got := searchTexts(t, view, "juliet"); len(got) != 0 {
		t.Errorf("superseded tie-break revision surfaced: %v", got)
	}
	if got := searchTexts(t, view, "kilo"); !slices.Equal(got, []string{"kilo: second tie-break take"}) {
		t.Errorf("search kilo = %v, want the second tie-break take", got)
	}
}

func TestFull_MetadataSeamStoresConversationAndUserRows(t *testing.T) {
	f := newSeededFixture(t)

	stub := &stubMetadata{
		conversations: []store.Conversation{
			{
				ID:      f.ConvA,
				Name:    "general",
				Type:    models.ConversationTypeChannel,
				Members: []string{f.UserAlice, f.UserBob},
			},
			{
				ID:      f.ConvB,
				Name:    "ops",
				Type:    models.ConversationTypePrivateChannel,
				Members: []string{f.UserBob},
			},
		},
		users: []store.User{
			{ID: f.UserAlice, DisplayName: "alice", RealName: "Alice Archer"},
			{ID: f.UserBob, DisplayName: "bob", RealName: "Bob Baker", IsBot: true},
		},
	}
	opts := fullOptions(f)
	opts.Metadata = stub
	result := runFull(t, opts)

	if result.Conversations != 2 || result.Users != 2 {
		t.Errorf("metadata counts = %d conversations, %d users, want 2 and 2",
			result.Conversations, result.Users)
	}

	// The seam saw every walked file's records — the identical stream
	// PutMessages stored, in walk order (FR-009) — and Resolve ran exactly
	// once, after the walk.
	if stub.observeCalls != len(f.DayFiles) {
		t.Errorf("ObserveRecords calls = %d, want %d", stub.observeCalls, len(f.DayFiles))
	}
	if got, want := marshalRecords(t, stub.observedRecords), marshalRecords(t, f.Records); !slices.Equal(got, want) {
		t.Error("observed record stream diverges from the fixture ledger order")
	}
	if stub.resolveCalls != 1 {
		t.Errorf("Resolve calls = %d, want 1", stub.resolveCalls)
	}

	view := openReadView(t, f.DBPath, fixtureAllowlist(f))

	// Messages and metadata coexist: plugging the seam in changes which
	// rows land, never the message stream's outcome.
	if got := searchTexts(t, view, "alpha"); !slices.Equal(got, []string{f.PlainText}) {
		t.Errorf("search alpha = %v, want exactly the plain text", got)
	}

	// Conversations list ordered by name then id: general before ops.
	conversations, err := view.ListConversations()
	if err != nil {
		t.Fatalf("list conversations: %v", err)
	}
	if len(conversations) != 2 {
		t.Fatalf("conversations = %d, want 2", len(conversations))
	}
	general, ops := conversations[0], conversations[1]
	if general.ID != f.ConvA || general.Name != "general" || general.Type != models.ConversationTypeChannel {
		t.Errorf("general = %+v", general)
	}
	if !slices.Equal(general.Members, []string{f.UserAlice, f.UserBob}) {
		t.Errorf("general members = %v, want the seeded pair", general.Members)
	}
	if ops.ID != f.ConvB || ops.Name != "ops" || ops.Type != models.ConversationTypePrivateChannel {
		t.Errorf("ops = %+v", ops)
	}
	if !slices.Equal(ops.Members, []string{f.UserBob}) {
		t.Errorf("ops members = %v", ops.Members)
	}

	// Users resolve with every stored field intact.
	alice, err := view.GetUser(f.UserAlice)
	if err != nil {
		t.Fatalf("get user %s: %v", f.UserAlice, err)
	}
	if alice == nil || alice.DisplayName != "alice" || alice.RealName != "Alice Archer" || alice.Deleted || alice.IsBot {
		t.Errorf("alice = %+v", alice)
	}
	bob, err := view.GetUser(f.UserBob)
	if err != nil {
		t.Fatalf("get user %s: %v", f.UserBob, err)
	}
	if bob == nil || !bob.IsBot {
		t.Errorf("bob = %+v, want a bot", bob)
	}
}

func TestFull_DeviceMismatchIsRejected(t *testing.T) {
	f := newFixture(t)

	// The two directories Full stats are the same path by construction, so
	// an injection that distinguishes its calls by order — not by path — is
	// what reaches the mismatch branch.
	calls := 0
	opts := fullOptions(f)
	opts.StatDevice = func(_ string) (uint64, error) {
		calls++
		return uint64(1000 + calls), nil
	}

	result, err := Full(opts)
	if err == nil {
		t.Fatal("Full succeeded, want device-mismatch rejection")
	}
	if result != nil {
		t.Error("result is non-nil on failure")
	}
	if !strings.Contains(err.Error(), "device") {
		t.Errorf("error does not name the device mismatch: %v", err)
	}
	// Both sides of the mismatch are the target directory, so the error
	// names it exactly twice.
	if got := strings.Count(err.Error(), f.TargetDir); got != 2 {
		t.Errorf("error names the target directory %d times, want 2: %v", got, err)
	}
	if calls != 2 {
		t.Errorf("StatDevice calls = %d, want 2", calls)
	}
	// The rejection fires before the temp database is created (FR-004's
	// fail-closed-before-populate ordering).
	assertAbsent(t, fixtureTempPath(f))
}

// A StatDevice error — unlike a device mismatch — must fail the rebuild
// with the injected cause wrapped and the failed stat's directory named,
// leaving no temp or live database behind (FR-004's
// fail-closed-before-populate ordering).
func TestFull_StatDeviceErrorFailsNamingPaths(t *testing.T) {
	errInjectedStat := errors.New("injected stat failure (test seam)")
	// The two directories Full stats are the same path by construction,
	// so the injection distinguishes its calls by order — the first stat
	// covers the temporary database's directory, the second the target's.
	cases := []struct {
		name      string
		stat      func(calls int) (uint64, error)
		wantInErr string
		wantCalls int
	}{
		{
			name: "temp directory stat fails",
			stat: func(int) (uint64, error) {
				return 0, errInjectedStat
			},
			wantInErr: "stat temporary database directory",
			wantCalls: 1,
		},
		{
			name: "target directory stat fails",
			stat: func(calls int) (uint64, error) {
				if calls == 1 {
					return 7, nil
				}
				return 0, errInjectedStat
			},
			wantInErr: "stat target database directory",
			wantCalls: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			calls := 0
			opts := fullOptions(f)
			opts.StatDevice = func(_ string) (uint64, error) {
				calls++
				return tc.stat(calls)
			}

			result, err := Full(opts)
			if err == nil {
				t.Fatal("Full succeeded, want stat-failure rejection")
			}
			if result != nil {
				t.Error("result is non-nil on failure")
			}
			if !errors.Is(err, errInjectedStat) {
				t.Errorf("error does not wrap the injected stat failure: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Errorf("error does not name the failed stat's directory: %v", err)
			}
			// The temp database lives beside the target, so both stats
			// target the target directory and the error must name it.
			if !strings.Contains(err.Error(), f.TargetDir) {
				t.Errorf("error does not name the target directory %s: %v", f.TargetDir, err)
			}
			if calls != tc.wantCalls {
				t.Errorf("StatDevice calls = %d, want %d", calls, tc.wantCalls)
			}
			assertAbsent(t, fixtureTempPath(f))
			assertAbsent(t, f.DBPath)
		})
	}
}

func TestFull_StaleTempDatabaseIsRejected(t *testing.T) {
	f := newFixture(t)

	stale := []byte("stale temporary database\n")
	if err := os.WriteFile(fixtureTempPath(f), stale, FilePerm); err != nil {
		t.Fatalf("seed stale temp database: %v", err)
	}

	result, err := Full(fullOptions(f))
	if err == nil {
		t.Fatal("Full succeeded, want stale-temp rejection")
	}
	if result != nil {
		t.Error("result is non-nil on failure")
	}
	if !strings.Contains(err.Error(), fixtureTempPath(f)) {
		t.Errorf("error does not name the stale temp path: %v", err)
	}

	// Without the build lock (task 2.4), Full cannot know whether a
	// concurrent rebuild holds the temp or a crashed one left it, so the
	// safe move is to fail fast and leave removal to the operator: the
	// stale file is untouched and no live database was created.
	got, err := os.ReadFile(fixtureTempPath(f))
	if err != nil {
		t.Fatalf("read stale temp database: %v", err)
	}
	if !bytes.Equal(got, stale) {
		t.Error("stale temp database was modified by the rejected build")
	}
	assertAbsent(t, f.DBPath)
}

func TestFull_InvalidOptionsAreRejected(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name      string
		mutate    func(*FullOptions)
		wantInErr string
	}{
		{"empty raw root", func(o *FullOptions) { o.RawRoot = "" }, "raw root is empty"},
		{"empty database path", func(o *FullOptions) { o.DB = "" }, "database path is empty"},
		{
			"database path that escapes after cleaning",
			func(o *FullOptions) { o.DB = filepath.Join("..", "escaped", dbFileName) },
			"escapes its base directory",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := fullOptions(f)
			tc.mutate(&opts)

			result, err := Full(opts)
			if err == nil {
				t.Fatal("Full succeeded, want rejection")
			}
			if result != nil {
				t.Error("result is non-nil on rejection")
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Errorf("error %q does not contain %q", err, tc.wantInErr)
			}
		})
	}
}

func TestFull_CreatesMissingParentDirectories(t *testing.T) {
	f := newFixture(t)

	opts := fullOptions(f)
	opts.DB = filepath.Join(f.TargetDir, "nested", "deeper", dbFileName)
	runFull(t, opts)

	// FR-008: the target's missing parent directories are created, and
	// every created directory is owner-only.
	assertFileMode(t, opts.DB, FilePerm)
	assertDirMode(t, filepath.Join(f.TargetDir, "nested"), DirPerm)
	assertDirMode(t, filepath.Join(f.TargetDir, "nested", "deeper"), DirPerm)

	// The nested build is a complete, valid database.
	view := openReadView(t, opts.DB, []string{fixtureConvA})
	if got := searchTexts(t, view, "alpha"); len(got) != 0 {
		t.Errorf("empty tree yielded search results: %v", got)
	}
}
