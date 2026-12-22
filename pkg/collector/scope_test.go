package collector

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// convEntry builds one conversations.json entry for the scope tests. The
// fields mirror what config.LoadConversations produces for a valid file: a
// Slack-shaped ID, a name, a valid conversation type, and an explicit
// export flag.
func convEntry(id, name string, convType models.ConversationType, export bool) config.ConversationConfig {
	return config.ConversationConfig{
		ID:     id,
		Name:   name,
		Type:   convType,
		Export: export,
	}
}

func TestNewCollectionScope_FiltersDeduplicatesAndOrders(t *testing.T) {
	tests := []struct {
		name        string
		convs       []config.ConversationConfig
		wantIDs     []string
		wantEntryID map[string]string // ByID key -> expected entry Name
	}{
		{
			name: "KeepsOnlyExportedEntries",
			convs: []config.ConversationConfig{
				convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
				convEntry("C098ZYX76E", "random", models.ConversationTypeChannel, false),
				convEntry("D056QRS12F", "jane", models.ConversationTypeDM, true),
				convEntry("G034PQRT56", "group", models.ConversationTypeMPIM, false),
			},
			wantIDs: []string{"C012ABC34D", "D056QRS12F"},
			wantEntryID: map[string]string{
				"C012ABC34D": "engineering",
				"D056QRS12F": "jane",
			},
		},
		{
			name: "DuplicateIDsCollapseToFirstOccurrence",
			convs: []config.ConversationConfig{
				convEntry("C098ZYX76E", "first-listing", models.ConversationTypeChannel, true),
				convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
				convEntry("C098ZYX76E", "renamed-later", models.ConversationTypeChannel, true),
			},
			wantIDs: []string{"C012ABC34D", "C098ZYX76E"},
			wantEntryID: map[string]string{
				"C012ABC34D": "engineering",
				"C098ZYX76E": "first-listing",
			},
		},
		{
			// The export filter runs before deduplication (data-model.md
			// CollectionScope load rules), so an unexported listing must
			// not consume a duplicate ID's first-occurrence slot.
			name: "UnexportedDuplicateDoesNotClaimFirstOccurrence",
			convs: []config.ConversationConfig{
				convEntry("C098ZYX76E", "unexported-listing", models.ConversationTypeChannel, false),
				convEntry("C098ZYX76E", "exported-listing", models.ConversationTypeChannel, true),
			},
			wantIDs:     []string{"C098ZYX76E"},
			wantEntryID: map[string]string{"C098ZYX76E": "exported-listing"},
		},
		{
			// Malformed IDs on unexported entries are filtered before
			// validation and must not fail the scope.
			name: "UnexportedMalformedIDIgnored",
			convs: []config.ConversationConfig{
				convEntry("not-an-id", "ignored", models.ConversationTypeChannel, false),
				convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
			},
			wantIDs:     []string{"C012ABC34D"},
			wantEntryID: map[string]string{"C012ABC34D": "engineering"},
		},
		{
			// IDs are canonically sorted, not kept in file order, so runs
			// and RunSummary.Conversations are deterministic (research.md
			// Decision 8).
			name: "IDsAreSortedNotFileOrder",
			convs: []config.ConversationConfig{
				convEntry("D056QRS12F", "dm", models.ConversationTypeDM, true),
				convEntry("C098ZYX76E", "later-channel", models.ConversationTypeChannel, true),
				convEntry("C012ABC34D", "earlier-channel", models.ConversationTypeChannel, true),
				convEntry("G034PQRT56", "group", models.ConversationTypeMPIM, true),
			},
			wantIDs: []string{"C012ABC34D", "C098ZYX76E", "D056QRS12F", "G034PQRT56"},
			wantEntryID: map[string]string{
				"C012ABC34D": "earlier-channel",
				"C098ZYX76E": "later-channel",
				"D056QRS12F": "dm",
				"G034PQRT56": "group",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scope, err := NewCollectionScope(tt.convs)
			if err != nil {
				t.Fatalf("NewCollectionScope() error = %q, want nil", err)
			}
			if scope == nil {
				t.Fatal("NewCollectionScope() = nil scope, want non-nil")
			}
			if len(scope.IDs) != len(tt.wantIDs) {
				t.Fatalf("len(IDs) = %d (%v), want %d (%v)", len(scope.IDs), scope.IDs, len(tt.wantIDs), tt.wantIDs)
			}
			for i, want := range tt.wantIDs {
				if scope.IDs[i] != want {
					t.Errorf("IDs[%d] = %q, want %q", i, scope.IDs[i], want)
				}
			}
			if len(scope.ByID) != len(tt.wantIDs) {
				t.Fatalf("len(ByID) = %d, want %d", len(scope.ByID), len(tt.wantIDs))
			}
			for id, wantName := range tt.wantEntryID {
				entry, ok := scope.ByID[id]
				if !ok {
					t.Errorf("ByID[%q] missing, want entry with name %q", id, wantName)
					continue
				}
				if entry.ID != id {
					t.Errorf("ByID[%q].ID = %q, want %q", id, entry.ID, id)
				}
				if entry.Name != wantName {
					t.Errorf("ByID[%q].Name = %q, want %q", id, entry.Name, wantName)
				}
			}
		})
	}
}

func TestNewCollectionScope_DedupIsIdempotent(t *testing.T) {
	// US-5 duplicate-ID edge case: deduplication is idempotent — a built
	// scope's own entries fed back through the constructor yield the
	// identical scope, so rebuilding a scope (a re-run's reload, or a
	// caller round-tripping scope output) can never re-introduce a
	// duplicate or re-order anything. Feeding the entries back in reverse
	// order also proves the output is a function of the entry set, not
	// input order: the ordering is the constructor's canonical sort
	// (research.md Decision 8), and with duplicates already collapsed,
	// first-occurrence selection has nothing left to decide.
	entries := []config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
		convEntry("C045DEF67E", "platform", models.ConversationTypeChannel, true),
		convEntry("D068GHI90K", "design-team", models.ConversationTypeDM, true),
		convEntry("C045DEF67E", "platform-renamed", models.ConversationTypeChannel, true),
	}
	scope, err := NewCollectionScope(entries)
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	// Positive control: the duplicate collapsed to its first occurrence
	// before the round-trip, so the fixed-point assertion below is about
	// dedup output, not dedup input.
	if len(scope.IDs) != 3 || scope.ByID["C045DEF67E"].Name != "platform" {
		t.Fatalf("NewCollectionScope() = IDs %v, ByID[C045DEF67E] = %+v; want 3 IDs with the duplicate collapsed to its first occurrence", scope.IDs, scope.ByID["C045DEF67E"])
	}

	roundTrip := make([]config.ConversationConfig, 0, len(scope.ByID))
	for i := len(scope.IDs) - 1; i >= 0; i-- {
		roundTrip = append(roundTrip, scope.ByID[scope.IDs[i]])
	}
	rebuilt, err := NewCollectionScope(roundTrip)
	if err != nil {
		t.Fatalf("NewCollectionScope() round-trip error = %v, want nil", err)
	}
	if !slices.Equal(rebuilt.IDs, scope.IDs) {
		t.Errorf("round-trip IDs = %v, want %v (the canonical sort is order-insensitive)", rebuilt.IDs, scope.IDs)
	}
	if !reflect.DeepEqual(rebuilt.ByID, scope.ByID) {
		t.Errorf("round-trip ByID = %+v, want %+v (dedup is idempotent: the same entries survive)", rebuilt.ByID, scope.ByID)
	}
}

func TestNewCollectionScope_EmptyScopeFailsFast(t *testing.T) {
	// A missing or empty scope fails the run fast with an error naming the
	// missing scope (FR-003, US-5 acceptance scenario 3). The nil-scope
	// return makes an invalid state unrepresentable downstream.
	const wantErr = "collection scope is empty: conversations.json contains no conversations with export enabled"
	tests := []struct {
		name  string
		convs []config.ConversationConfig
	}{
		{name: "NilEntries", convs: nil},
		{name: "NoEntries", convs: []config.ConversationConfig{}},
		{
			name: "NoExportedEntries",
			convs: []config.ConversationConfig{
				convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, false),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scope, err := NewCollectionScope(tt.convs)
			if err == nil {
				t.Fatalf("NewCollectionScope() = %+v, want error %q", scope, wantErr)
			}
			if scope != nil {
				t.Errorf("NewCollectionScope() = %+v alongside error, want nil scope", scope)
			}
			if err.Error() != wantErr {
				t.Errorf("NewCollectionScope() error = %q, want %q", err.Error(), wantErr)
			}
		})
	}
}

func TestNewCollectionScope_RejectsMalformedConversationID(t *testing.T) {
	// In-scope IDs flow into Slack requests and RecordPath's conversation
	// path segment, so a malformed ID is rejected at construction with an
	// error naming the offending value. Validation walks the sorted IDs,
	// so a given input always fails identically.
	tests := []struct {
		name    string
		convs   []config.ConversationConfig
		wantErr string
	}{
		{
			name:    "LowercaseID",
			convs:   []config.ConversationConfig{convEntry("c012abc34d", "engineering", models.ConversationTypeChannel, true)},
			wantErr: `conversation id "c012abc34d" must match ^[CDGW][A-Z0-9]+$`,
		},
		{
			name:    "TraversalSegments",
			convs:   []config.ConversationConfig{convEntry("../raw", "escape", models.ConversationTypeChannel, true)},
			wantErr: `conversation id "../raw" must match ^[CDGW][A-Z0-9]+$`,
		},
		{
			name:    "EmptyID",
			convs:   []config.ConversationConfig{convEntry("", "unnamed", models.ConversationTypeChannel, true)},
			wantErr: `conversation id "" must match ^[CDGW][A-Z0-9]+$`,
		},
		{
			name: "FirstSortedMalformedIDReported",
			convs: []config.ConversationConfig{
				convEntry("zzz", "late-malformed", models.ConversationTypeChannel, true),
				convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
				convEntry("aaa", "early-malformed", models.ConversationTypeChannel, true),
			},
			wantErr: `conversation id "aaa" must match ^[CDGW][A-Z0-9]+$`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scope, err := NewCollectionScope(tt.convs)
			if err == nil {
				t.Fatalf("NewCollectionScope() = %+v, want error %q", scope, tt.wantErr)
			}
			if scope != nil {
				t.Errorf("NewCollectionScope() = %+v alongside error, want nil scope", scope)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("NewCollectionScope() error = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// writeScopeFile writes content to <dir>/conversations.json, so loader
// tests exercise the real file boundary — config.LoadConversations's read,
// parse, and entry validation — rather than the in-memory constructor.
func writeScopeFile(t *testing.T, dir, content string) {
	t.Helper()
	path := filepath.Join(dir, ConversationsFileName)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("writing scope file %s: %v", path, err)
	}
}

func TestLoadCollectionScope_ReadsFileAndAppliesScopeRules(t *testing.T) {
	// The loader is the file-reading half of the scope surface: it must
	// read <configDir>/conversations.json through config.LoadConversations
	// and delegate to NewCollectionScope, which filters export:false
	// entries, collapses duplicate IDs to the first surviving occurrence,
	// and sorts the IDs (FR-003, US-5).
	dir := t.TempDir()
	writeScopeFile(t, dir, `{
		"conversations": [
			{"id": "D056QRS12F", "name": "jane", "type": "dm", "export": true},
			{"id": "C098ZYX76E", "name": "unexported", "type": "channel", "export": false},
			{"id": "C098ZYX76E", "name": "later-duplicate", "type": "channel", "export": true},
			{"id": "C012ABC34D", "name": "engineering", "type": "channel", "export": true}
		]
	}`)
	scope, err := LoadCollectionScope(dir)
	if err != nil {
		t.Fatalf("LoadCollectionScope() error = %q, want nil", err)
	}
	if scope == nil {
		t.Fatal("LoadCollectionScope() = nil scope, want non-nil")
	}
	wantIDs := []string{"C012ABC34D", "C098ZYX76E", "D056QRS12F"}
	if len(scope.IDs) != len(wantIDs) {
		t.Fatalf("len(IDs) = %d (%v), want %d (%v)", len(scope.IDs), scope.IDs, len(wantIDs), wantIDs)
	}
	for i, want := range wantIDs {
		if scope.IDs[i] != want {
			t.Errorf("IDs[%d] = %q, want %q", i, scope.IDs[i], want)
		}
	}
	// The export filter runs before deduplication, so the unexported
	// listing must not claim the duplicate ID's first occurrence.
	wantEntryNames := map[string]string{
		"C012ABC34D": "engineering",
		"C098ZYX76E": "later-duplicate",
		"D056QRS12F": "jane",
	}
	if len(scope.ByID) != len(wantEntryNames) {
		t.Fatalf("len(ByID) = %d, want %d", len(scope.ByID), len(wantEntryNames))
	}
	for id, wantName := range wantEntryNames {
		entry, ok := scope.ByID[id]
		if !ok {
			t.Errorf("ByID[%q] missing, want entry with name %q", id, wantName)
			continue
		}
		if entry.Name != wantName {
			t.Errorf("ByID[%q].Name = %q, want %q", id, entry.Name, wantName)
		}
	}
}

func TestLoadCollectionScope_NeverAdmitsUnlistedIDs(t *testing.T) {
	// data-model.md CollectionScope load rule 4 (FR-003, US-5 acceptance
	// scenario 2): never emit for an unlisted ID even if observed via a
	// future API surface. The loader's half of that guarantee is
	// structural: the scope it returns admits only the file's export:true
	// IDs, through both of its surfaces, so a consumer driving collection
	// off the scope cannot reach an unlisted conversation to fetch or emit
	// it — membership is decided by conversations.json alone.
	dir := t.TempDir()
	writeScopeFile(t, dir, `{
		"conversations": [
			{"id": "C012ABC34D", "name": "engineering", "type": "channel", "export": true},
			{"id": "C098ZYX76E", "name": "lurker", "type": "channel", "export": false},
			{"id": "D056QRS12F", "name": "jane", "type": "dm", "export": true}
		]
	}`)
	scope, err := LoadCollectionScope(dir)
	if err != nil {
		t.Fatalf("LoadCollectionScope() error = %q, want nil", err)
	}
	if scope == nil {
		t.Fatal("LoadCollectionScope() = nil scope, want non-nil")
	}

	// Each probe is an ID an observer could surface through any other
	// channel — a workspace listing, a mention, a future API surface. The
	// two in-scope rows are the positive control: the scope must hold
	// exactly the file's export:true entries, which is what makes the
	// misses below meaningful rather than vacuous.
	probes := []struct {
		id       string
		inScope  bool
		wantName string // expected ByID entry Name when inScope
	}{
		{id: "C012ABC34D", inScope: true, wantName: "engineering"},
		{id: "D056QRS12F", inScope: true, wantName: "jane"},
		{id: "C098ZYX76E", inScope: false}, // listed, but export:false
		{id: "C012ABC34E", inScope: false}, // near-miss of C012ABC34D; never listed
		{id: "G077UNSEEN", inScope: false}, // never listed
	}
	for _, p := range probes {
		entry, ok := scope.ByID[p.id]
		if ok != p.inScope {
			t.Errorf("ByID[%q] lookup ok = %t, want %t", p.id, ok, p.inScope)
		}
		if p.inScope && ok {
			if entry.ID != p.id {
				t.Errorf("ByID[%q].ID = %q, want %q", p.id, entry.ID, p.id)
			}
			if entry.Name != p.wantName {
				t.Errorf("ByID[%q].Name = %q, want %q", p.id, entry.Name, p.wantName)
			}
		}
		var inIDs bool
		for _, id := range scope.IDs {
			if id == p.id {
				inIDs = true
				break
			}
		}
		if inIDs != p.inScope {
			t.Errorf("scope.IDs contains %q = %t, want %t", p.id, inIDs, p.inScope)
		}
	}

	// The closed-surface invariant scope.go documents — ByID's keys are
	// exactly the elements of IDs — leaves no third path: no ByID entry
	// without an IDs slot, no IDs slot without its metadata entry, so both
	// surfaces admit the same file-listed, export:true set and nothing
	// else reaches a consumer.
	idSet := make(map[string]bool, len(scope.IDs))
	for _, id := range scope.IDs {
		idSet[id] = true
		if _, ok := scope.ByID[id]; !ok {
			t.Errorf("IDs lists %q but ByID has no entry for it; ByID keys must be exactly the elements of IDs", id)
		}
	}
	for id := range scope.ByID {
		if !idSet[id] {
			t.Errorf("ByID has an entry for %q but IDs does not list it; ByID keys must be exactly the elements of IDs", id)
		}
	}
}

func TestLoadCollectionScope_MissingFileFailsFastNamingScope(t *testing.T) {
	// A missing conversations.json fails fast with an error naming the
	// missing scope (FR-003, US-5 acceptance scenario 3) — distinct from a
	// generic read error, so the operator knows which file to create.
	dir := t.TempDir()
	path := filepath.Join(dir, ConversationsFileName)
	wantErr := "no conversations in scope: " + path + " is missing"
	scope, err := LoadCollectionScope(dir)
	if err == nil {
		t.Fatalf("LoadCollectionScope() = %+v, want error %q", scope, wantErr)
	}
	if scope != nil {
		t.Errorf("LoadCollectionScope() = %+v alongside error, want nil scope", scope)
	}
	if err.Error() != wantErr {
		t.Errorf("LoadCollectionScope() error = %q, want %q", err.Error(), wantErr)
	}
}

func TestLoadCollectionScope_EmptyOrUnexportedScopeFailsFast(t *testing.T) {
	// An empty or all-unexported conversations.json is the second US-5
	// scenario-3 fail-fast case, and the loader names the missing scope by
	// its path exactly as the missing-file case does — the same
	// "no conversations in scope: <path>" shape — so the operator learns
	// which file to fix rather than the constructor's scope-agnostic
	// empty-scope story (FR-003, US-5).
	tests := []struct {
		name    string
		content string
	}{
		{name: "NoEntries", content: `{"conversations": []}`},
		{
			name:    "NoExportedEntries",
			content: `{"conversations": [{"id": "C012ABC34D", "name": "engineering", "type": "channel", "export": false}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeScopeFile(t, dir, tt.content)
			path := filepath.Join(dir, ConversationsFileName)
			wantErr := "no conversations in scope: " + path + " contains no conversations with export enabled"
			scope, err := LoadCollectionScope(dir)
			if err == nil {
				t.Fatalf("LoadCollectionScope() = %+v, want error %q", scope, wantErr)
			}
			if scope != nil {
				t.Errorf("LoadCollectionScope() = %+v alongside error, want nil scope", scope)
			}
			if err.Error() != wantErr {
				t.Errorf("LoadCollectionScope() error = %q, want %q", err.Error(), wantErr)
			}
		})
	}
}

func TestLoadCollectionScope_InvalidFileFailsWithPathContext(t *testing.T) {
	// Read, parse, and entry-validation failures surface
	// config.LoadConversations's error wrapped with the scope path,
	// mirroring FileStateStore.Load's "loading collector state <path>"
	// context (data-model.md, CollectionScope load rules).
	tests := []struct {
		name      string
		setup     func(t *testing.T, dir string)
		wantInErr []string
	}{
		{
			name:  "CorruptJSON",
			setup: func(t *testing.T, dir string) { writeScopeFile(t, dir, "{not json") },
			wantInErr: []string{
				"failed to parse conversations config",
			},
		},
		{
			name: "InvalidEntry",
			setup: func(t *testing.T, dir string) {
				writeScopeFile(t, dir, `{"conversations": [{"id": "not-an-id", "name": "x", "type": "channel", "export": true}]}`)
			},
			wantInErr: []string{
				"invalid conversation config at index 0",
				"invalid conversation id format: not-an-id",
			},
		},
		{
			// A directory where the file belongs makes ReadFile fail with
			// a non-NotExist error, proving the read-failure wrap path is
			// reachable without depending on file permissions (which root
			// would defeat).
			name: "UnreadablePath",
			setup: func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(dir, ConversationsFileName), 0o755); err != nil {
					t.Fatalf("creating directory in place of scope file: %v", err)
				}
			},
			wantInErr: []string{
				"failed to read conversations config",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tt.setup(t, dir)
			path := filepath.Join(dir, ConversationsFileName)
			wantPrefix := "loading collection scope " + path + ": "
			scope, err := LoadCollectionScope(dir)
			if err == nil {
				t.Fatalf("LoadCollectionScope() = %+v, want an error starting %q", scope, wantPrefix)
			}
			if scope != nil {
				t.Errorf("LoadCollectionScope() = %+v alongside error, want nil scope", scope)
			}
			if !strings.HasPrefix(err.Error(), wantPrefix) {
				t.Errorf("LoadCollectionScope() error = %q, want prefix %q", err.Error(), wantPrefix)
			}
			for _, frag := range tt.wantInErr {
				if !strings.Contains(err.Error(), frag) {
					t.Errorf("LoadCollectionScope() error = %q, want it to contain %q", err.Error(), frag)
				}
			}
		})
	}
}

func TestLoadCollectionScope_RejectsTraversalConfigDir(t *testing.T) {
	// The configDir used to resolve conversations.json must pass the same
	// canonicalization as the state path: a --config value containing ".."
	// traversal segments is rejected at load time rather than cleaned into
	// a different root (data-model.md, CollectionScope load rules).
	tests := []struct {
		name      string
		configDir string
	}{
		{name: "RelativeParentEscape", configDir: "../elsewhere"},
		{name: "InteriorTraversal", configDir: "foo/../bar"},
		{name: "AbsoluteWithTraversal", configDir: "/tmp/x/../../y"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantErr := fmt.Sprintf(`config dir %q contains ".." traversal segments`, tt.configDir)
			scope, err := LoadCollectionScope(tt.configDir)
			if err == nil {
				t.Fatalf("LoadCollectionScope(%q) = %+v, want error %q", tt.configDir, scope, wantErr)
			}
			if scope != nil {
				t.Errorf("LoadCollectionScope(%q) = %+v alongside error, want nil scope", tt.configDir, scope)
			}
			if err.Error() != wantErr {
				t.Errorf("LoadCollectionScope(%q) error = %q, want %q", tt.configDir, err.Error(), wantErr)
			}
		})
	}
}

func TestLoadCollectionScope_EmptyConfigDirUsesDefault(t *testing.T) {
	// An empty configDir is the no-override case: the loader resolves the
	// scope from config.DefaultConfigDir() — HOME/.get-out — the same
	// defaulting NewFileStateStore applies, so --config is honored
	// uniformly for the scope and the state file (FR-012 pattern).
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := filepath.Join(home, ".get-out")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("creating default config dir %s: %v", configDir, err)
	}
	writeScopeFile(t, configDir, `{"conversations": [{"id": "C012ABC34D", "name": "engineering", "type": "channel", "export": true}]}`)
	scope, err := LoadCollectionScope("")
	if err != nil {
		t.Fatalf(`LoadCollectionScope("") error = %q, want nil`, err)
	}
	if scope == nil {
		t.Fatal(`LoadCollectionScope("") = nil scope, want non-nil`)
	}
	wantIDs := []string{"C012ABC34D"}
	if len(scope.IDs) != len(wantIDs) {
		t.Fatalf(`len(LoadCollectionScope("").IDs) = %d (%v), want %d (%v)`, len(scope.IDs), scope.IDs, len(wantIDs), wantIDs)
	}
	for i, want := range wantIDs {
		if scope.IDs[i] != want {
			t.Errorf(`LoadCollectionScope("").IDs[%d] = %q, want %q`, i, scope.IDs[i], want)
		}
	}
}

// newCollectorOverScopeFile mirrors the scope wiring the collect command
// will use (T041): it loads the scope from <dir>/conversations.json and
// constructs the collector New validates from it, so the US-5 scope
// enforcement tests below drive the whole chain — file, loader,
// constructor — rather than a hand-built lookalike scope. The load error
// propagates unwrapped: a missing or empty scope is the fail-fast under
// test, and the caller must see the loader's path-naming error, not one
// this helper invented.
func newCollectorOverScopeFile(t *testing.T, dir string, client *FakeSlackClient, emitter *FakeRecordEmitter) (*Collector, error) {
	t.Helper()
	scope, err := LoadCollectionScope(dir)
	if err != nil {
		return nil, err
	}
	return New(Options{
		Client:  client,
		Scope:   *scope,
		Emitter: emitter,
		TeamID:  "T012ABCD9",
	})
}

// runCollectorOverScopeFile runs one collection pass over the scope
// <dir>/conversations.json curates, with store injected through the
// unexported field the way runCollectorWithStore does — the file-driven
// face of that helper. It returns the summary and error Run produced (or
// the loader's fail-fast error, propagated by newCollectorOverScopeFile)
// so each test asserts the outcome that matters to it: the happy-path
// tests fail on any error, while the fail-fast test asserts the error
// itself.
func runCollectorOverScopeFile(t *testing.T, dir string, client *FakeSlackClient, emitter *FakeRecordEmitter, store StateStore) (*RunSummary, error) {
	t.Helper()
	c, err := newCollectorOverScopeFile(t, dir, client, emitter)
	if err != nil {
		return nil, err
	}
	c.store = store
	return c.Run(context.Background())
}

func TestRun_ScopeEnforcement_TwoIDScopeCollectsOnlyThoseTwoIDs(t *testing.T) {
	// US-5 acceptance scenario 1 as the spec's independent test states it:
	// a conversations.json listing two IDs, a fake Slack client seeded with
	// three conversations, one run — only the two listed IDs are
	// collected. collector_test.go proves the same boundary with an
	// in-memory scope (TestRun_ScopeBoundary_OnlyInScopeConversations-
	// AreFetched); this test drives the whole chain the collect command
	// will — file, LoadCollectionScope, New, Run — so the scope
	// authorizing the run is provably the one conversations.json curated.
	// The file lists the DM before the channel so the run's visiting
	// order is visibly the scope's canonical sorted order, not the file's.
	dir := t.TempDir()
	writeScopeFile(t, dir, `{
		"conversations": [
			{"id": "D056QRS12F", "name": "jane", "type": "dm", "export": true},
			{"id": "C012ABC34D", "name": "engineering", "type": "channel", "export": true}
		]
	}`)
	const unlisted = "C034PQRT56X"
	client := NewFakeSlackClient()
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345678.000100", "engineering message")}, false, ""),
	}
	client.History["D056QRS12F"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345679.000200", "dm message")}, false, ""),
	}
	// The third conversation exists on the workspace side — the fake
	// serves it — but conversations.json never lists it. Its page is
	// seeded so a boundary violation surfaces as a recorded call or an
	// emission rather than the fake's loud unseeded-page error.
	client.History[unlisted] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345680.000300", "never listed, never collected")}, false, ""),
	}
	client.Users[cannedUser().ID] = cannedUser()
	emitter := &FakeRecordEmitter{}

	summary, err := runCollectorOverScopeFile(t, dir, client, emitter, &MemoryStateStore{})
	if err != nil {
		t.Fatalf("run over the two-ID scope file error = %v, want nil", err)
	}
	if summary.Err != nil {
		t.Fatalf("summary.Err = %v, want nil (a clean two-conversation run)", summary.Err)
	}

	// Exactly the two listed IDs, in the scope's sorted order — the file
	// listed the DM first, and the run still visited channel-then-DM.
	wantIDs := []string{"C012ABC34D", "D056QRS12F"}
	if len(summary.Conversations) != len(wantIDs) {
		t.Fatalf("len(summary.Conversations) = %d, want %d — the run covers exactly the scope", len(summary.Conversations), len(wantIDs))
	}
	for i, want := range wantIDs {
		if summary.Conversations[i].ConversationID != want {
			t.Errorf("summary.Conversations[%d].ConversationID = %q, want %q", i, summary.Conversations[i].ConversationID, want)
		}
		// Positive control: the listed conversations were actually
		// collected, so the zero-activity assertions below cannot pass
		// vacuously.
		if summary.Conversations[i].MessagesEmitted == 0 {
			t.Errorf("conversation %q emitted no records; the two listed conversations are the positive control", want)
		}
	}

	// No fetch of any kind named the never-listed conversation, and the
	// run issued exactly one history call per listed conversation — the
	// user refresh adds users.info calls, never history calls.
	for _, call := range client.HistoryCalls {
		if call.ChannelID == unlisted {
			t.Errorf("GetConversationHistory was called for unlisted conversation %q; the scope is the only source of conversation IDs (FR-003, US-5)", call.ChannelID)
		}
	}
	for _, call := range client.RepliesCalls {
		if call.ChannelID == unlisted {
			t.Errorf("GetConversationReplies was called for unlisted conversation %q; the scope is the only source of conversation IDs (FR-003, US-5)", call.ChannelID)
		}
	}
	if got, want := len(client.HistoryCalls), len(wantIDs); got != want {
		t.Errorf("len(client.HistoryCalls) = %d, want %d (one page per listed conversation, no other fetches)", got, want)
	}

	// Every emission belongs to a listed conversation — checked per
	// record so a stray emission cannot hide behind a missing one.
	for _, r := range emitter.Records {
		if r.ConversationID != "C012ABC34D" && r.ConversationID != "D056QRS12F" {
			t.Errorf("a record was emitted for unlisted conversation %q (ts %s); messages from unlisted conversations are never emitted (FR-003, US-5)", r.ConversationID, r.TS)
		}
	}
	if got, want := len(emitter.Records), len(wantIDs); got != want {
		t.Errorf("len(emitter.Records) = %d, want %d (one per listed conversation)", got, want)
	}
}

func TestRun_ScopeEnforcement_UnlistedIDNotEmittedEvenIfObserved(t *testing.T) {
	// US-5 acceptance scenario 2 with the file's strongest unlisted case:
	// C098ZYX76E appears in conversations.json — an operator curating the
	// file and any workspace-aware surface can observe it — but its
	// export flag is false, so the loaded scope does not authorize it.
	// The fake serves its messages, so a missing boundary would fetch and
	// emit them visibly. Both levels are exercised on one collector built
	// from the file: the run must never request or emit the unlisted ID,
	// and when the walk itself is handed the ID — the way a future API
	// surface would surface a conversation Run's scope iteration never
	// names, the same simulation collector_test.go's
	// TestCollect_ScopeBoundary_* tests drive with an in-memory scope —
	// the file-loaded scope must de-drop it there too. Together that is
	// what "even if observed" promises: however the ID arrives, it
	// collects nothing.
	const unlisted = "C098ZYX76E"
	dir := t.TempDir()
	writeScopeFile(t, dir, `{
		"conversations": [
			{"id": "C012ABC34D", "name": "engineering", "type": "channel", "export": true},
			{"id": "C098ZYX76E", "name": "lurker", "type": "channel", "export": false}
		]
	}`)
	client := NewFakeSlackClient()
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345678.000100", "engineering message")}, false, ""),
	}
	// The unlisted conversation's messages are observable: seeded and
	// served, waiting behind the boundary.
	client.History[unlisted] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345679.000200", "observable but unauthorized")}, false, ""),
	}
	client.Users[cannedUser().ID] = cannedUser()
	emitter := &FakeRecordEmitter{}

	c, err := newCollectorOverScopeFile(t, dir, client, emitter)
	if err != nil {
		t.Fatalf("newCollectorOverScopeFile() error = %v, want nil", err)
	}
	c.store = &MemoryStateStore{}
	summary, err := c.Run(context.Background())
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if summary.Err != nil {
		t.Fatalf("summary.Err = %v, want nil (a clean one-conversation run)", summary.Err)
	}
	// Run level: the export:false entry never reached the run — the
	// loaded scope holds only the authorized conversation.
	if len(summary.Conversations) != 1 || summary.Conversations[0].ConversationID != "C012ABC34D" {
		t.Fatalf("summary.Conversations = %+v, want exactly [C012ABC34D] — the export:false entry is not in scope", summary.Conversations)
	}

	// Walk level, the "even if observed" half: hand the walk the
	// unlisted ID directly. collectConversation takes state as a
	// parameter, so the run's loaded checkpoint does not interfere.
	encountered := make(map[string]struct{})
	result := c.collectConversation(context.Background(), unlisted, &CollectorState{}, time.Now().UTC(), "scope-enforcement-test", encountered, noSaveBackfill)

	if result.Err != nil {
		t.Errorf("collectConversation(unlisted) Err = %v, want nil — an unlisted conversation is de-dropped, not failed", result.Err)
	}
	if result.MessagesEmitted != 0 || result.PagesStreamed != 0 || result.ThreadsFetched != 0 {
		t.Errorf("collectConversation(unlisted) counters = emitted %d, pages %d, threads %d; want all zero — nothing was fetched or emitted", result.MessagesEmitted, result.PagesStreamed, result.ThreadsFetched)
	}
	if result.NewLastSeenTS != "" {
		t.Errorf("collectConversation(unlisted) NewLastSeenTS = %q, want empty — a de-dropped walk reports no advancement", result.NewLastSeenTS)
	}
	if len(encountered) != 0 {
		t.Errorf("len(encountered) = %d, want 0 — a de-dropped walk observes no authors", len(encountered))
	}

	// Cumulative boundary across run and probe: no call or emission ever
	// named the unlisted conversation, and the one authorized
	// conversation's message is the only record — the positive control
	// that makes the zero-activity assertions meaningful.
	for _, call := range client.HistoryCalls {
		if call.ChannelID == unlisted {
			t.Errorf("GetConversationHistory was called for unlisted conversation %q (run or probe); the walk de-drops before fetching", call.ChannelID)
		}
	}
	for _, call := range client.RepliesCalls {
		if call.ChannelID == unlisted {
			t.Errorf("GetConversationReplies was called for unlisted conversation %q (run or probe)", call.ChannelID)
		}
	}
	for _, r := range emitter.Records {
		if r.ConversationID == unlisted {
			t.Errorf("a record was emitted for unlisted conversation %q (ts %s, run or probe); messages from unlisted conversations are never emitted (FR-003, US-5)", r.ConversationID, r.TS)
		}
	}
	if got, want := len(emitter.Records), 1; got != want {
		t.Errorf("len(emitter.Records) = %d, want %d (only the authorized conversation's message)", got, want)
	}
}

func TestRun_ScopeEnforcement_DuplicateIDsCollapseToOneCollectionPass(t *testing.T) {
	// US-5's duplicate-ID edge case at the collection level: a
	// conversations.json listing the same ID twice authorizes ONE
	// collection pass, not two. The loader's dedup is proven structurally
	// in TestLoadCollectionScope_ReadsFileAndAppliesScopeRules; this test
	// proves the run-level consequence — the duplicated conversation is
	// fetched through its full page chain, emitted, and checkpointed
	// exactly once. The duplicate entries bracket the second conversation
	// so the collapse is non-adjacent, and the fake's serving model makes
	// a second pass loud: pages are consumed in order from a
	// per-conversation queue, so re-collecting C012ABC34D would exhaust
	// its two-page seed and fail. The positive assertions below — one
	// result entry per distinct ID, the full page chain fetched exactly
	// once, each message emitted exactly once — name the collapse
	// directly rather than relying on that loud failure.
	dir := t.TempDir()
	writeScopeFile(t, dir, `{
		"conversations": [
			{"id": "C012ABC34D", "name": "engineering", "type": "channel", "export": true},
			{"id": "C045DEF67E", "name": "platform", "type": "channel", "export": true},
			{"id": "C012ABC34D", "name": "engineering-renamed-later", "type": "channel", "export": true}
		]
	}`)
	client := NewFakeSlackClient()
	// The duplicated conversation carries a two-page cursor chain: one
	// complete pass consumes both pages in order.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345678.000100", "first page message")}, true, "cursor-1"),
		historyPage([]slackapi.Message{pageMessage("1712345679.000200", "second page message")}, false, ""),
	}
	client.History["C045DEF67E"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345680.000300", "platform message")}, false, ""),
	}
	client.Users[cannedUser().ID] = cannedUser()
	emitter := &FakeRecordEmitter{}
	store := &MemoryStateStore{}

	summary, err := runCollectorOverScopeFile(t, dir, client, emitter, store)
	if err != nil {
		t.Fatalf("run over the duplicate-ID scope file error = %v, want nil", err)
	}
	if summary.Err != nil {
		t.Fatalf("summary.Err = %v, want nil (a clean two-conversation run)", summary.Err)
	}

	// The duplicate collapsed before the run: two distinct conversations,
	// not three, one result entry per distinct ID in sorted order.
	wantIDs := []string{"C012ABC34D", "C045DEF67E"}
	if len(summary.Conversations) != len(wantIDs) {
		t.Fatalf("len(summary.Conversations) = %d, want %d — the duplicated ID collapsed to one entry", len(summary.Conversations), len(wantIDs))
	}
	for i, want := range wantIDs {
		if summary.Conversations[i].ConversationID != want {
			t.Errorf("summary.Conversations[%d].ConversationID = %q, want %q", i, summary.Conversations[i].ConversationID, want)
		}
	}

	// One collection pass: the duplicated conversation's full two-page
	// chain was fetched exactly once — a second pass would need a third
	// and fourth page — and the other conversation once.
	historyCalls := map[string]int{}
	for _, call := range client.HistoryCalls {
		historyCalls[call.ChannelID]++
	}
	if got, want := historyCalls["C012ABC34D"], 2; got != want {
		t.Errorf("history calls for the duplicated C012ABC34D = %d, want %d (its full page chain, once)", got, want)
	}
	if got, want := historyCalls["C045DEF67E"], 1; got != want {
		t.Errorf("history calls for C045DEF67E = %d, want %d", got, want)
	}
	if got, want := len(client.HistoryCalls), 3; got != want {
		t.Errorf("len(client.HistoryCalls) = %d, want %d (no fetch beyond the two distinct conversations' pages)", got, want)
	}

	// Each message emitted exactly once: two for the duplicated
	// conversation (one per page), one for the other — a second pass
	// would double them.
	emitted := map[string]int{}
	for _, r := range emitter.Records {
		emitted[r.ConversationID]++
	}
	if got, want := emitted["C012ABC34D"], 2; got != want {
		t.Errorf("records emitted for the duplicated C012ABC34D = %d, want %d (each message once)", got, want)
	}
	if got, want := emitted["C045DEF67E"], 1; got != want {
		t.Errorf("records emitted for C045DEF67E = %d, want %d", got, want)
	}

	// The duplicated conversation saves after its first page, again when
	// its second page turns out to be newer (the fixture serves pages
	// oldest-first, so the saved range is dropped), and as it completes.
	// The other conversation saves once. A second pass would add more.
	if got, want := store.Writes, 4; got != want {
		t.Errorf("store.Writes = %d, want %d", got, want)
	}

	// The duplicated conversation was checkpointed once: its stored
	// last_seen_ts is the greatest ts of its single pass.
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the run error = %v, want nil", err)
	}
	if cs := loaded.Conversations["C012ABC34D"]; cs == nil || cs.LastSeenTS != "1712345679.000200" {
		t.Errorf("stored checkpoint for the duplicated C012ABC34D = %+v, want LastSeenTS %q (the greatest ts of its one pass)", cs, "1712345679.000200")
	}
	if cs := loaded.Conversations["C045DEF67E"]; cs == nil || cs.LastSeenTS != "1712345680.000300" {
		t.Errorf("stored checkpoint for C045DEF67E = %+v, want LastSeenTS %q", cs, "1712345680.000300")
	}
}

func TestRun_ScopeEnforcement_MissingOrEmptyScopeFailsFastNamingScope(t *testing.T) {
	// US-5 acceptance scenario 3 at the enforcement-chain level: a
	// missing or empty scope fails the run fast — before any fetch —
	// with an error naming the missing scope by its path. The loader
	// tests prove that error in isolation
	// (TestLoadCollectionScope_MissingFileFailsFastNamingScope,
	// TestLoadCollectionScope_EmptyOrUnexportedScopeFailsFast); this
	// test proves the wiring half: the collect command's load-then-run
	// order (T041's contract, mirrored by runCollectorOverScopeFile)
	// surfaces the loader's path-naming error verbatim — not New's
	// empty-scope story — and the fail-fast precedes every fetch, so the
	// seeded fake records nothing. A wiring bug that swallowed the load
	// error and handed New an empty scope would fail the error assertion
	// with the constructor's message instead.
	tests := []struct {
		name       string
		content    string // scope-file content; empty means no file at all
		wantSuffix string // the fail-fast error's suffix after "no conversations in scope: <path> "
	}{
		{
			name:       "MissingFile",
			content:    "",
			wantSuffix: "is missing",
		},
		{
			name:       "NoEntries",
			content:    `{"conversations": []}`,
			wantSuffix: "contains no conversations with export enabled",
		},
		{
			name:       "NoExportedEntries",
			content:    `{"conversations": [{"id": "C012ABC34D", "name": "engineering", "type": "channel", "export": false}]}`,
			wantSuffix: "contains no conversations with export enabled",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.content != "" {
				writeScopeFile(t, dir, tt.content)
			}
			path := filepath.Join(dir, ConversationsFileName)
			wantErr := "no conversations in scope: " + path + " " + tt.wantSuffix

			// The fake is seeded — and handed to the wiring — so a run
			// that did start would leave calls behind; zero calls after
			// the failed load is the fail-fast made visible.
			client := NewFakeSlackClient()
			client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{pageMessage("1712345678.000100", "must never be fetched")}, false, ""),
			}
			client.Users[cannedUser().ID] = cannedUser()
			emitter := &FakeRecordEmitter{}

			summary, err := runCollectorOverScopeFile(t, dir, client, emitter, &MemoryStateStore{})
			if err == nil {
				t.Fatalf("run over the %s scope = %+v, want the fail-fast error %q", tt.name, summary, wantErr)
			}
			if summary != nil {
				t.Errorf("run over the %s scope = %+v alongside error, want nil summary — no run happened", tt.name, summary)
			}
			if err.Error() != wantErr {
				t.Errorf("run over the %s scope error = %q, want %q (the loader's path-naming fail-fast, propagated verbatim)", tt.name, err.Error(), wantErr)
			}
			if len(client.HistoryCalls) != 0 {
				t.Errorf("len(client.HistoryCalls) = %d, want 0 — the fail-fast precedes every fetch", len(client.HistoryCalls))
			}
			if len(client.UserCalls) != 0 {
				t.Errorf("len(client.UserCalls) = %d, want 0 — the fail-fast precedes the user refresh too", len(client.UserCalls))
			}
			if len(emitter.Records) != 0 {
				t.Errorf("len(emitter.Records) = %d, want 0 — nothing was emitted", len(emitter.Records))
			}
		})
	}
}
