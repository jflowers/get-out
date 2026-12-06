package build

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
)

// mustNewArchiveMetadata builds the production resolver over f's archive
// root, failing the test when the sidecars fail validation.
func mustNewArchiveMetadata(t *testing.T, archiveRoot string) *ArchiveMetadata {
	t.Helper()
	m, err := NewArchiveMetadata(archiveRoot)
	if err != nil {
		t.Fatalf("NewArchiveMetadata(%s): %v", archiveRoot, err)
	}
	return m
}

// writeSidecar writes one archive-root sidecar with the given content and
// returns its path, so tests assert errors against the path the operator
// would see.
func writeSidecar(t *testing.T, f *Fixture, name, content string) string {
	t.Helper()
	path := filepath.Join(f.ArchiveRoot, name)
	if err := os.WriteFile(path, []byte(content), FilePerm); err != nil {
		t.Fatalf("write sidecar %s: %v", path, err)
	}
	return path
}

func TestNewArchiveMetadata_AbsentSidecarsLoadNoOverrides(t *testing.T) {
	f := newSeededFixture(t)

	m := mustNewArchiveMetadata(t, f.ArchiveRoot)

	// FR-009: a sidecar's absence never fails the build, and absent means
	// no overrides at all — not empty maps, not partial state.
	if m.conversationNames != nil || m.userNames != nil {
		t.Errorf("absent sidecars loaded overrides: conversations %v, users %v",
			m.conversationNames, m.userNames)
	}
}

func TestNewArchiveMetadata_RejectsEmptyArchiveRoot(t *testing.T) {
	m, err := NewArchiveMetadata("")
	if err == nil {
		t.Fatal("NewArchiveMetadata succeeded, want rejection")
	}
	if m != nil {
		t.Error("resolver is non-nil on rejection")
	}
	if !strings.Contains(err.Error(), "archive root is empty") {
		t.Errorf("error %q does not name the empty archive root", err)
	}
}

func TestNewArchiveMetadata_LoadsSidecarOverrides(t *testing.T) {
	f := newSeededFixture(t)
	writeSidecar(t, f, conversationsSidecarName, `{"`+f.ConvA+`":"#general"}`)
	writeSidecar(t, f, usersSidecarName, `{"`+f.UserAlice+`":"alice"}`)

	m := mustNewArchiveMetadata(t, f.ArchiveRoot)

	if got := m.conversationNames[f.ConvA]; got != "#general" {
		t.Errorf("conversation override for %s = %q, want %q", f.ConvA, got, "#general")
	}
	if len(m.conversationNames) != 1 {
		t.Errorf("conversation overrides = %v, want exactly the one entry", m.conversationNames)
	}
	if got := m.userNames[f.UserAlice]; got != "alice" {
		t.Errorf("user override for %s = %q, want %q", f.UserAlice, got, "alice")
	}
	if len(m.userNames) != 1 {
		t.Errorf("user overrides = %v, want exactly the one entry", m.userNames)
	}
}

func TestNewArchiveMetadata_AcceptsSidecarAtSizeCap(t *testing.T) {
	f := newSeededFixture(t)

	// A valid JSON object padded to exactly the cap: FR-009's rule is
	// MUST NOT exceed 1 MiB, so a file at exactly the cap is
	// present-and-valid, and the boundary must not drift by a byte.
	prefix := `{"` + f.ConvA + `":"`
	suffix := `"}`
	pad := strings.Repeat("a", maxMetadataSidecarBytes-len(prefix)-len(suffix))
	content := prefix + pad + suffix
	if len(content) != maxMetadataSidecarBytes {
		t.Fatalf("padded sidecar is %d bytes, want exactly %d", len(content), maxMetadataSidecarBytes)
	}
	writeSidecar(t, f, conversationsSidecarName, content)

	m := mustNewArchiveMetadata(t, f.ArchiveRoot)

	if got := m.conversationNames[f.ConvA]; got != pad {
		t.Errorf("at-cap override = %d bytes, want the full %d-byte padding", len(got), len(pad))
	}
}

func TestNewArchiveMetadata_RejectsInvalidSidecars(t *testing.T) {
	cases := []struct {
		name      string
		sidecar   string
		seed      func(t *testing.T, f *Fixture, path string)
		wantInErr []string
	}{
		{
			// FR-009: a symlinked sidecar is rejected regardless of its
			// target — this one points outside the archive root.
			"symlink escaping the archive root",
			conversationsSidecarName,
			func(t *testing.T, _ *Fixture, path string) {
				outside := filepath.Join(t.TempDir(), "outside-meta.json")
				if err := os.WriteFile(outside, []byte(`{"C07FIXA":"#general"}`), FilePerm); err != nil {
					t.Fatalf("write link target: %v", err)
				}
				if err := os.Symlink(outside, path); err != nil {
					t.Fatalf("symlink sidecar: %v", err)
				}
			},
			[]string{"symbolic link"},
		},
		{
			// ...and one pointing inside the root is skipped exactly like
			// one pointing outside: the not-a-link rule is unconditional.
			"symlink pointing inside the archive root",
			usersSidecarName,
			func(t *testing.T, f *Fixture, path string) {
				inside := writeSidecar(t, f, "real-meta.json", `{"U07ALICE":"alice"}`)
				if err := os.Symlink(inside, path); err != nil {
					t.Fatalf("symlink sidecar: %v", err)
				}
			},
			[]string{"symbolic link"},
		},
		{
			// Valid JSON shape padded one byte past the cap, so size is
			// the only defect.
			"oversized sidecar",
			conversationsSidecarName,
			func(t *testing.T, f *Fixture, path string) {
				prefix := `{"` + f.ConvA + `":"`
				suffix := `"}`
				content := prefix + strings.Repeat("a", maxMetadataSidecarBytes-len(prefix)-len(suffix)+1) + suffix
				if err := os.WriteFile(path, []byte(content), FilePerm); err != nil {
					t.Fatalf("write oversized sidecar: %v", err)
				}
			},
			[]string{"exceeding the"},
		},
		{
			"truncated JSON",
			usersSidecarName,
			func(t *testing.T, f *Fixture, path string) {
				if err := os.WriteFile(path, []byte(`{"`+f.UserAlice+`": `), FilePerm); err != nil {
					t.Fatalf("write truncated sidecar: %v", err)
				}
			},
			[]string{"parse JSON"},
		},
		{
			"empty sidecar file",
			conversationsSidecarName,
			func(t *testing.T, _ *Fixture, path string) {
				if err := os.WriteFile(path, nil, FilePerm); err != nil {
					t.Fatalf("write empty sidecar: %v", err)
				}
			},
			[]string{"parse JSON"},
		},
		{
			"JSON array instead of an object",
			conversationsSidecarName,
			func(t *testing.T, _ *Fixture, path string) {
				if err := os.WriteFile(path, []byte(`["C07FIXA"]`), FilePerm); err != nil {
					t.Fatalf("write array sidecar: %v", err)
				}
			},
			[]string{"not a JSON object"},
		},
		{
			"JSON null instead of an object",
			usersSidecarName,
			func(t *testing.T, _ *Fixture, path string) {
				if err := os.WriteFile(path, []byte(`null`), FilePerm); err != nil {
					t.Fatalf("write null sidecar: %v", err)
				}
			},
			[]string{"not a JSON object"},
		},
		{
			"numeric display name",
			conversationsSidecarName,
			func(t *testing.T, f *Fixture, path string) {
				if err := os.WriteFile(path, []byte(`{"`+f.ConvA+`":5}`), FilePerm); err != nil {
					t.Fatalf("write numeric-value sidecar: %v", err)
				}
			},
			[]string{"not a JSON string"},
		},
		{
			"nested object display name",
			usersSidecarName,
			func(t *testing.T, f *Fixture, path string) {
				if err := os.WriteFile(path, []byte(`{"`+f.UserAlice+`":{"name":"alice"}}`), FilePerm); err != nil {
					t.Fatalf("write nested-value sidecar: %v", err)
				}
			},
			[]string{"not a JSON string"},
		},
		{
			"directory in place of the sidecar",
			conversationsSidecarName,
			func(t *testing.T, _ *Fixture, path string) {
				if err := os.Mkdir(path, DirPerm); err != nil {
					t.Fatalf("mkdir sidecar: %v", err)
				}
			},
			[]string{"not a regular file"},
		},
		{
			// One valid sidecar never masks another file's invalidity:
			// the users sidecar fails even though conversations loaded.
			"invalid users sidecar beside a valid conversations sidecar",
			usersSidecarName,
			func(t *testing.T, f *Fixture, path string) {
				writeSidecar(t, f, conversationsSidecarName, `{"`+f.ConvA+`":"#general"}`)
				if err := os.WriteFile(path, []byte(`{"`+f.UserAlice+`": `), FilePerm); err != nil {
					t.Fatalf("write malformed users sidecar: %v", err)
				}
			},
			[]string{"parse JSON"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSeededFixture(t)
			path := filepath.Join(f.ArchiveRoot, tc.sidecar)
			tc.seed(t, f, path)

			m, err := NewArchiveMetadata(f.ArchiveRoot)
			if err == nil {
				t.Fatal("NewArchiveMetadata succeeded, want rejection")
			}
			if m != nil {
				t.Error("resolver is non-nil on rejection")
			}
			// FR-009: the failure names the offending file and its
			// validation category.
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name the sidecar %q", err, path)
			}
			for _, want := range tc.wantInErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestArchiveMetadata_ResolvesRowsFromRecordsWithSidecarOverrides(t *testing.T) {
	f := newSeededFixture(t)
	// The sidecars override one seeded conversation and one seeded user,
	// and also name ids no record observes — entries that must add no
	// rows (FR-009's override framing).
	writeSidecar(t, f, conversationsSidecarName, `{"`+f.ConvA+`":"#general","C07NOSUCH":"#ghost"}`)
	writeSidecar(t, f, usersSidecarName, `{"`+f.UserAlice+`":"alice","U07NOSUCH":"ghost"}`)
	m := mustNewArchiveMetadata(t, f.ArchiveRoot)

	// The seam observes one slice per walked day file, including files
	// that held no valid records; feeding the seeded ledger in three
	// batches — one empty, two carrying the records — exercises
	// accumulation across calls.
	half := len(f.Records) / 2
	for _, batch := range [][]rawrecord.MessageRecord{
		nil,
		f.Records[:half],
		f.Records[half:],
	} {
		if err := m.ObserveRecords(batch); err != nil {
			t.Fatalf("ObserveRecords: %v", err)
		}
	}

	conversations, users, err := m.Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	// Rows are sorted by id — the deterministic order the resolver
	// contract requires — and contain exactly the record-derived
	// identities: the sidecar's unknown-id entries add nothing.
	conversationIDs := make([]string, len(conversations))
	for i, row := range conversations {
		conversationIDs[i] = row.ID
	}
	if want := []string{f.ConvA, f.ConvB, f.ConvC}; !slices.Equal(conversationIDs, want) {
		t.Errorf("conversation ids = %v, want %v", conversationIDs, want)
	}
	userIDs := make([]string, len(users))
	for i, row := range users {
		userIDs[i] = row.ID
	}
	if want := []string{f.UserAlice, f.UserBob}; !slices.Equal(userIDs, want) {
		t.Errorf("user ids = %v, want %v", userIDs, want)
	}

	for _, row := range conversations {
		if row.Type != models.ConversationTypeChannel {
			t.Errorf("conversation %s type = %q, want %q", row.ID, row.Type, models.ConversationTypeChannel)
		}
		var wantName string
		var wantMembers []string
		switch row.ID {
		case f.ConvA:
			wantName = "#general" // the sidecar override wins over the record-derived row
			wantMembers = []string{f.UserAlice, f.UserBob}
		case f.ConvB:
			wantMembers = []string{f.UserBob}
		case f.ConvC:
			wantMembers = []string{f.UserAlice}
		}
		if row.Name != wantName {
			t.Errorf("conversation %s name = %q, want %q", row.ID, row.Name, wantName)
		}
		if !slices.Equal(row.Members, wantMembers) {
			t.Errorf("conversation %s members = %v, want %v", row.ID, row.Members, wantMembers)
		}
	}

	if len(users) != 2 {
		t.Fatalf("users = %d rows, want 2", len(users))
	}
	alice, bob := users[0], users[1]
	if alice.DisplayName != "alice" {
		t.Errorf("user %s display name = %q, want %q", alice.ID, alice.DisplayName, "alice")
	}
	if bob.DisplayName != "" {
		t.Errorf("user %s display name = %q, want the empty record-derived default", bob.ID, bob.DisplayName)
	}
	for _, row := range users {
		if row.RealName != "" || row.Deleted || row.IsBot {
			t.Errorf("user %s carries metadata no source derives: %+v", row.ID, row)
		}
	}
}

func TestFull_ArchiveMetadataWithoutSidecarsPopulatesRecordDerivedRows(t *testing.T) {
	f := newSeededFixture(t)

	// FR-009's first scenario: no sidecar files, so the rebuild succeeds
	// on record-derived identities alone — the build never requires a
	// sidecar.
	opts := fullOptions(f)
	opts.Metadata = mustNewArchiveMetadata(t, f.ArchiveRoot)
	result := runFull(t, opts)

	if result.Conversations != 3 || result.Users != 2 {
		t.Errorf("metadata counts = %d conversations, %d users, want 3 and 2",
			result.Conversations, result.Users)
	}

	view := openReadView(t, f.DBPath, fixtureAllowlist(f))

	// Messages and metadata coexist: plugging the real resolver in
	// changes which rows land, never the message stream's outcome.
	if got := searchTexts(t, view, "alpha"); !slices.Equal(got, []string{f.PlainText}) {
		t.Errorf("search alpha = %v, want exactly the plain text", got)
	}

	conversations, err := view.ListConversations()
	if err != nil {
		t.Fatalf("list conversations: %v", err)
	}
	if len(conversations) != 3 {
		t.Fatalf("conversations = %d rows, want 3", len(conversations))
	}
	wantMembers := map[string][]string{
		f.ConvA: {f.UserAlice, f.UserBob},
		f.ConvB: {f.UserBob},
		f.ConvC: {f.UserAlice},
	}
	for _, row := range conversations {
		if row.Name != "" {
			t.Errorf("conversation %s name = %q, want the empty record-derived default", row.ID, row.Name)
		}
		if row.Type != models.ConversationTypeChannel {
			t.Errorf("conversation %s type = %q, want %q", row.ID, row.Type, models.ConversationTypeChannel)
		}
		if !slices.Equal(row.Members, wantMembers[row.ID]) {
			t.Errorf("conversation %s members = %v, want %v", row.ID, row.Members, wantMembers[row.ID])
		}
	}

	for _, userID := range []string{f.UserAlice, f.UserBob} {
		user, err := view.GetUser(userID)
		if err != nil {
			t.Fatalf("get user %s: %v", userID, err)
		}
		if user == nil {
			t.Fatalf("user %s not found", userID)
		}
		if user.DisplayName != "" || user.RealName != "" || user.Deleted || user.IsBot {
			t.Errorf("user %s carries metadata no source derives: %+v", userID, user)
		}
	}
}

func TestFull_ArchiveMetadataSidecarOverridesRecordDerivedRows(t *testing.T) {
	f := newSeededFixture(t)

	// FR-009's second scenario: a conversations.meta.json naming the
	// conversation as #general — f.ConvA stands in for the scenario's
	// C01 — wins over the record-derived row, and a users.meta.json does
	// the same for a user's display name.
	writeSidecar(t, f, conversationsSidecarName, `{"`+f.ConvA+`":"#general"}`)
	writeSidecar(t, f, usersSidecarName, `{"`+f.UserAlice+`":"alice"}`)

	opts := fullOptions(f)
	opts.Metadata = mustNewArchiveMetadata(t, f.ArchiveRoot)
	result := runFull(t, opts)

	// Overrides refine the record-derived rows; they add none.
	if result.Conversations != 3 || result.Users != 2 {
		t.Errorf("metadata counts = %d conversations, %d users, want 3 and 2",
			result.Conversations, result.Users)
	}

	view := openReadView(t, f.DBPath, fixtureAllowlist(f))

	conversations, err := view.ListConversations()
	if err != nil {
		t.Fatalf("list conversations: %v", err)
	}
	if len(conversations) != 3 {
		t.Fatalf("conversations = %d rows, want 3", len(conversations))
	}
	for _, row := range conversations {
		wantName := ""
		if row.ID == f.ConvA {
			wantName = "#general"
		}
		if row.Name != wantName {
			t.Errorf("conversation %s name = %q, want %q", row.ID, row.Name, wantName)
		}
	}

	alice, err := view.GetUser(f.UserAlice)
	if err != nil {
		t.Fatalf("get user %s: %v", f.UserAlice, err)
	}
	if alice == nil || alice.DisplayName != "alice" {
		t.Errorf("user %s = %+v, want display name %q", f.UserAlice, alice, "alice")
	}
	bob, err := view.GetUser(f.UserBob)
	if err != nil {
		t.Fatalf("get user %s: %v", f.UserBob, err)
	}
	if bob == nil || bob.DisplayName != "" {
		t.Errorf("user %s = %+v, want the empty record-derived display name", f.UserBob, bob)
	}

	// The override changes metadata rows only; messages are untouched.
	if got := searchTexts(t, view, "alpha"); !slices.Equal(got, []string{f.PlainText}) {
		t.Errorf("search alpha = %v, want exactly the plain text", got)
	}
}
