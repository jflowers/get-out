package collector

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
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
	// An empty or all-unexported conversations.json reaches
	// NewCollectionScope's empty-scope fail-fast unchanged — the loader
	// adds no wrapping, so the message naming conversations.json surfaces
	// verbatim (FR-003, US-5).
	const wantErr = "collection scope is empty: conversations.json contains no conversations with export enabled"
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
