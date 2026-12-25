package build

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/store"
)

// incrementalOptions builds the default options for f's tree with warnings
// captured, so the per-file summary assertions see them.
func incrementalOptions(f *Fixture, warn *bytes.Buffer) IncrementalOptions {
	return IncrementalOptions{RawRoot: f.RawRoot, DB: f.DBPath, Warn: warn}
}

// runIncremental runs Incremental and fails the test on any error.
func runIncremental(t *testing.T, opts IncrementalOptions) *IncrementalResult {
	t.Helper()
	result, err := Incremental(opts)
	if err != nil {
		t.Fatalf("Incremental(%s): %v", opts.DB, err)
	}
	return result
}

// seededLiveTexts is the seeded dataset's live message set — the six
// unique-token texts that survive revision resolution (bravo is superseded
// by charlie, foxtrot is tombstoned), as search "the" returns them sorted.
// It is a function, not a package-level var, so every caller gets a fresh
// slice that cannot mutate (or be mutated through) shared state (CS-007).
func seededLiveTexts() []string {
	return []string{
		"alpha: the standup queue is empty",
		"charlie: final take on the rollout plan",
		"delta: the release thread starts here",
		"echo: reply on the release thread",
		"golf: the ops mirror of the rollout",
		"hotel: the second team checks in",
	}
}

func TestIncremental_FallsBackToFullWithoutPriorState(t *testing.T) {
	f := newSeededFixture(t)
	result := runIncremental(t, incrementalOptions(f, &bytes.Buffer{}))

	if !result.Fallback {
		t.Fatalf("first build without prior state: Fallback = false, want true (FR-001)")
	}
	if result.Full == nil {
		t.Fatalf("fallback build: Full result is nil")
	}
	view := openReadView(t, f.DBPath, fixtureAllowlist(f))
	if got := searchTexts(t, view, "the"); !slices.Equal(got, seededLiveTexts()) {
		t.Fatalf("search \"the\" after fallback = %v, want the six seeded live texts", got)
	}
	state, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: nil})
	if err != nil || state == nil {
		t.Fatalf("read sidecar after fallback: state=%v err=%v", state, err)
	}
	if state.Mode != ModeFull {
		t.Fatalf("sidecar mode after fallback = %q, want %q", state.Mode, ModeFull)
	}
	if len(state.Files) != 4 {
		t.Fatalf("sidecar files after fallback = %d, want 4 seeded day files", len(state.Files))
	}
}

func TestIncremental_CorruptSidecarFallsBackToFull(t *testing.T) {
	f := newSeededFixture(t)
	warn := &bytes.Buffer{}
	runIncremental(t, incrementalOptions(f, warn))

	if err := os.WriteFile(sidecarPath(f.DBPath), []byte(`{"version": 1, "files": `), FilePerm); err != nil {
		t.Fatalf("write corrupt sidecar: %v", err)
	}
	warn.Reset()
	result := runIncremental(t, incrementalOptions(f, warn))

	if !result.Fallback {
		t.Fatalf("build with corrupt sidecar: Fallback = false, want true (FR-006)")
	}
	if !strings.Contains(warn.String(), "slack.db.build.json") {
		t.Fatalf("warnings must name the corrupt sidecar, got:\n%s", warn.String())
	}
	view := openReadView(t, f.DBPath, fixtureAllowlist(f))
	if got := searchTexts(t, view, "the"); !slices.Equal(got, seededLiveTexts()) {
		t.Fatalf("search \"the\" after corrupt-sidecar fallback = %v, want the six seeded live texts", got)
	}
	state, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: nil})
	if err != nil || state == nil {
		t.Fatalf("read regenerated sidecar: state=%v err=%v", state, err)
	}
	if state.Mode != ModeFull {
		t.Fatalf("regenerated sidecar mode = %q, want %q", state.Mode, ModeFull)
	}
}

func TestIncremental_MissingDatabaseFallsBackToFull(t *testing.T) {
	f := newSeededFixture(t)
	runIncremental(t, incrementalOptions(f, &bytes.Buffer{}))

	for _, path := range []string{
		f.DBPath,
		sqliteSidecarPath(f.DBPath, "-wal"),
		sqliteSidecarPath(f.DBPath, "-shm"),
	} {
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove %s: %v", path, err)
		}
	}
	result := runIncremental(t, incrementalOptions(f, &bytes.Buffer{}))

	if !result.Fallback {
		t.Fatalf("build with stale sidecar but no database: Fallback = false, want true (FR-001)")
	}
	view := openReadView(t, f.DBPath, fixtureAllowlist(f))
	if got := searchTexts(t, view, "the"); !slices.Equal(got, seededLiveTexts()) {
		t.Fatalf("search \"the\" after missing-database fallback = %v, want the six seeded live texts", got)
	}
}

func TestIncremental_AppliesOnlyChangedFilesAndRefreshesSidecar(t *testing.T) {
	f := newSeededFixture(t)
	warn := &bytes.Buffer{}
	runIncremental(t, incrementalOptions(f, warn))

	// One record appended to an existing day file (ConvA, 2026-11-30) and
	// one new day file (ConvA, 2026-12-03): the changed set the next build
	// must apply, and only it.
	appended := mustRecord(t, f, RecordSpec{
		TeamID: f.TeamA, ConversationID: f.ConvA, TS: "1796036400.000600",
		User: f.UserAlice, Text: "juliet: the late addition to day one",
		CollectedAt: "2026-11-30T11:00:30Z",
	})
	if err := f.Append(appended); err != nil {
		t.Fatalf("append to day one: %v", err)
	}
	fresh := mustRecord(t, f, RecordSpec{
		TeamID: f.TeamA, ConversationID: f.ConvA, TS: "1796288400.000100",
		User: f.UserBob, Text: "india: the third day arrives",
		CollectedAt: "2026-12-03T09:00:30Z",
	})
	if err := f.Append(fresh); err != nil {
		t.Fatalf("append new day file: %v", err)
	}

	inodeBefore := statInode(t, f.DBPath)
	result := runIncremental(t, incrementalOptions(f, warn))

	if result.Fallback {
		t.Fatalf("second build with prior state: Fallback = true, want false")
	}
	if got := len(result.ChangeSet.Changed); got != 1 {
		t.Fatalf("changed files = %d, want 1 (the appended 2026-11-30 file)", got)
	}
	if got := len(result.ChangeSet.New); got != 1 {
		t.Fatalf("new files = %d, want 1 (the 2026-12-03 file)", got)
	}
	if got := len(result.ChangeSet.Unchanged); got != 3 {
		t.Fatalf("unchanged files = %d, want 3 (the untouched seeded files)", got)
	}
	if inodeAfter := statInode(t, f.DBPath); inodeAfter != inodeBefore {
		t.Fatalf("live database inode changed across the incremental build: %d -> %d (FR-007 forbids the swap)", inodeBefore, inodeAfter)
	}
	view := openReadView(t, f.DBPath, fixtureAllowlist(f))
	want := append(seededLiveTexts(),
		"india: the third day arrives",
		"juliet: the late addition to day one",
	)
	slices.Sort(want)
	if got := searchTexts(t, view, "the"); !slices.Equal(got, want) {
		t.Fatalf("search \"the\" after incremental = %v, want %v", got, want)
	}
	state, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: nil})
	if err != nil || state == nil {
		t.Fatalf("read sidecar after incremental: state=%v err=%v", state, err)
	}
	if state.Mode != ModeIncremental {
		t.Fatalf("sidecar mode after incremental = %q, want %q", state.Mode, ModeIncremental)
	}
	if len(state.Files) != 5 {
		t.Fatalf("sidecar files after incremental = %d, want 5 (4 seeded + 1 new)", len(state.Files))
	}
}

func TestIncremental_PartialFailureLeavesSidecarAtPreBuild(t *testing.T) {
	f := newSeededFixture(t)
	warn := &bytes.Buffer{}
	runIncremental(t, incrementalOptions(f, warn))
	before, err := os.ReadFile(sidecarPath(f.DBPath))
	if err != nil {
		t.Fatalf("read sidecar before partial failure: %v", err)
	}

	// Three new day files: the first commits, the second fails at the
	// FailAfter seam, the third is never attempted (FR-004's summary
	// contract).
	newDays := []RecordSpec{
		{TeamID: f.TeamA, ConversationID: f.ConvA, TS: "1796288400.000100",
			User: f.UserAlice, Text: "india: the third day arrives", CollectedAt: "2026-12-03T09:00:30Z"},
		{TeamID: f.TeamA, ConversationID: f.ConvA, TS: "1796374800.000100",
			User: f.UserAlice, Text: "juliet: the fourth day follows", CollectedAt: "2026-12-04T09:00:30Z"},
		{TeamID: f.TeamA, ConversationID: f.ConvA, TS: "1796461200.000100",
			User: f.UserAlice, Text: "kilo: the fifth day closes", CollectedAt: "2026-12-05T09:00:30Z"},
	}
	for _, spec := range newDays {
		if err := f.Append(mustRecord(t, f, spec)); err != nil {
			t.Fatalf("append %s: %v", spec.TS, err)
		}
	}

	opts := incrementalOptions(f, warn)
	opts.FailAfter = 1
	result, err := Incremental(opts)
	if err == nil {
		t.Fatalf("partial failure: Incremental succeeded, want error")
	}
	if !errors.Is(err, errInjectedApplyFailure) {
		t.Fatalf("partial failure error = %v, want the injected apply failure", err)
	}
	if result != nil {
		t.Fatalf("partial failure result = %+v, want nil", result)
	}
	summary := warn.String()
	for _, want := range []string{"committed", "failed (apply ", "not attempted"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("per-file summary missing %q, got:\n%s", want, summary)
		}
	}
	after, err := os.ReadFile(sidecarPath(f.DBPath))
	if err != nil {
		t.Fatalf("read sidecar after partial failure: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("sidecar changed across the partial failure; it must retain its pre-build state (FR-004)")
	}

	// The database stays queryable mid-failure: the committed file's
	// message is stored, the failed and not-attempted files' are not.
	view := openReadView(t, f.DBPath, fixtureAllowlist(f))
	if got := searchTexts(t, view, "india"); len(got) != 1 {
		t.Fatalf("committed file's message count = %d, want 1", len(got))
	}
	if got := searchTexts(t, view, "juliet"); len(got) != 0 {
		t.Fatalf("failed file's message count = %d, want 0", len(got))
	}
	if got := searchTexts(t, view, "kilo"); len(got) != 0 {
		t.Fatalf("not-attempted file's message count = %d, want 0", len(got))
	}

	// Recovery: the next build re-detects every changed file — the
	// committed one included, re-applied idempotently under the
	// revision-resolving upsert rule — and completes.
	recovered := runIncremental(t, incrementalOptions(f, warn))
	if recovered.Fallback {
		t.Fatalf("recovery build: Fallback = true, want false")
	}
	view = openReadView(t, f.DBPath, fixtureAllowlist(f))
	for _, token := range []string{"india", "juliet", "kilo"} {
		if got := searchTexts(t, view, token); len(got) != 1 {
			t.Fatalf("search %q after recovery = %v, want exactly one message (idempotent re-apply)", token, got)
		}
	}
	state, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: nil})
	if err != nil || state == nil {
		t.Fatalf("read sidecar after recovery: state=%v err=%v", state, err)
	}
	if state.Mode != ModeIncremental {
		t.Fatalf("sidecar mode after recovery = %q, want %q", state.Mode, ModeIncremental)
	}
	if len(state.Files) != 7 {
		t.Fatalf("sidecar files after recovery = %d, want 7 (4 seeded + 3 new)", len(state.Files))
	}
}

// TestIncremental_ApplyFailureNamesStepAndKeepsSidecar pins FR-004 for the
// failures after the FailAfter seam: whichever step fails, the error names
// it, the summary reports the changed file's outcome, and the sidecar keeps
// its pre-build state so the next build retries.
func TestIncremental_ApplyFailureNamesStepAndKeepsSidecar(t *testing.T) {
	errStub := errors.New("stub failure")
	tests := []struct {
		name        string
		metadata    *stubMetadata
		wantErr     string
		wantIs      error
		wantSummary string
	}{
		{"observe fails", &stubMetadata{observeErr: errStub}, "observe metadata for ", errStub, ": failed ("},
		{"resolve fails", &stubMetadata{resolveErr: errStub}, "resolve metadata", errStub, ": committed"},
		{"invalid conversation row", &stubMetadata{conversations: []store.Conversation{{ID: "not valid"}}},
			"store conversation rows", nil, ": committed"},
		{"invalid user row", &stubMetadata{users: []store.User{{ID: "not valid"}}},
			"store user rows", nil, ": committed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newSeededFixture(t)
			warn := &bytes.Buffer{}
			runIncremental(t, incrementalOptions(f, warn))
			before, err := os.ReadFile(sidecarPath(f.DBPath))
			if err != nil {
				t.Fatalf("read sidecar before the failure: %v", err)
			}
			if err := f.Append(mustRecord(t, f, RecordSpec{
				TeamID: f.TeamA, ConversationID: f.ConvA, TS: "1796288400.000100",
				User: f.UserAlice, Text: "india: the third day arrives", CollectedAt: "2026-12-03T09:00:30Z",
			})); err != nil {
				t.Fatalf("append the changed day: %v", err)
			}

			warn.Reset()
			opts := incrementalOptions(f, warn)
			opts.Metadata = tt.metadata
			result, err := Incremental(opts)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Incremental error = %v, want it to contain %q", err, tt.wantErr)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("Incremental error = %v, want it to wrap the cause", err)
			}
			if result != nil {
				t.Errorf("Incremental result = %+v, want nil", result)
			}
			if !strings.Contains(warn.String(), tt.wantSummary) {
				t.Errorf("summary = %q, want it to contain %q", warn.String(), tt.wantSummary)
			}
			after, err := os.ReadFile(sidecarPath(f.DBPath))
			if err != nil {
				t.Fatalf("read sidecar after the failure: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("sidecar changed across the failure; it must keep its pre-build state")
			}
		})
	}
}
