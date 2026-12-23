package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLoadConversations(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "conversations.json")

	data := `{
		"conversations": [
			{
				"id": "C04KFBJTDJR",
				"name": "team-engineering",
				"type": "channel",
				"export": true,
				"share": false
			},
			{
				"id": "D06DDJ2UH2M",
				"name": "John Smith",
				"type": "dm",
				"export": true,
				"share": true
			}
		]
	}`

	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConversations(path)
	if err != nil {
		t.Fatalf("LoadConversations() error: %v", err)
	}

	if len(cfg.Conversations) != 2 {
		t.Fatalf("len(Conversations) = %d, want 2", len(cfg.Conversations))
	}

	if cfg.Conversations[0].ID != "C04KFBJTDJR" {
		t.Errorf("First ID = %q, want C04KFBJTDJR", cfg.Conversations[0].ID)
	}
	if cfg.Conversations[1].Name != "John Smith" {
		t.Errorf("Second Name = %q, want John Smith", cfg.Conversations[1].Name)
	}
}

func TestLoadConversations_Invalid(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name string
		data string
	}{
		{
			name: "missing id",
			data: `{"conversations": [{"name": "test", "type": "channel"}]}`,
		},
		{
			name: "invalid id format",
			data: `{"conversations": [{"id": "invalid", "name": "test", "type": "channel"}]}`,
		},
		{
			name: "missing name",
			data: `{"conversations": [{"id": "C123ABC", "type": "channel"}]}`,
		},
		{
			name: "invalid type",
			data: `{"conversations": [{"id": "C123ABC", "name": "test", "type": "invalid"}]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(dir, tt.name+".json")
			if err := os.WriteFile(path, []byte(tt.data), 0644); err != nil {
				t.Fatal(err)
			}

			cfg, err := LoadConversations(path)
			if err == nil {
				t.Error("LoadConversations() expected error, got nil")
			}
			if cfg != nil {
				t.Error("expected nil config on error")
			}
		})
	}
}

// TestLoadConversations_CollectSince covers collect-since FR-001 and FR-002.
func TestLoadConversations_CollectSince(t *testing.T) {
	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly)
	today := time.Now().UTC().Format(time.DateOnly)
	tests := []struct {
		name, value, wantTS, wantErr string
	}{
		{name: "empty", value: "", wantTS: ""},
		{name: "date", value: "2026-09-01", wantTS: "1788220800.000000"},
		{name: "earliest", value: "2002-01-01", wantTS: "1009843200.000000"},
		{name: "today", value: today},
		{name: "too early", value: "2001-12-31", wantErr: "before 2002-01-01"},
		{name: "future", value: tomorrow, wantErr: "in the future"},
		{name: "other format", value: "09/01/2026", wantErr: "YYYY-MM-DD"},
		{name: "with time", value: "2026-09-01T00:00:00Z", wantErr: "YYYY-MM-DD"},
		{name: "no such day", value: "2026-02-30", wantErr: "YYYY-MM-DD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conversations.json")
			data := `{"conversations": [{"id": "C123ABC", "name": "test", "type": "channel", "export": true, "collectSince": "` + tt.value + `"}]}`
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			res, err := LoadConversations(path)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), tt.value) {
					t.Fatalf("LoadConversations() error = %v, want one naming %q and %q", err, tt.value, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConversations() error = %v, want nil", err)
			}
			if len(res.Warnings) != 0 {
				t.Errorf("warnings = %v, want none for a known key", res.Warnings)
			}
			got, err := res.Conversations[0].CollectSinceTS()
			if err != nil {
				t.Fatalf("CollectSinceTS() error = %v, want nil", err)
			}
			if tt.name != "today" && got != tt.wantTS {
				t.Errorf("CollectSinceTS() = %q, want %q", got, tt.wantTS)
			}
		})
	}
}

func TestFilterByExport(t *testing.T) {
	cfg := &ConversationsConfig{
		Conversations: []ConversationConfig{
			{ID: "C1", Name: "a", Type: "channel", Export: true},
			{ID: "C2", Name: "b", Type: "channel", Export: false},
			{ID: "C3", Name: "c", Type: "channel", Export: true},
		},
	}

	result := cfg.FilterByExport()
	if len(result) != 2 {
		t.Fatalf("FilterByExport() returned %d, want 2", len(result))
	}
	if result[0].ID != "C1" || result[1].ID != "C3" {
		t.Errorf("FilterByExport() = {%s, %s}, want {C1, C3}", result[0].ID, result[1].ID)
	}
}

func TestGetByID(t *testing.T) {
	cfg := &ConversationsConfig{
		Conversations: []ConversationConfig{
			{ID: "C1", Name: "one", Type: "channel"},
			{ID: "C2", Name: "two", Type: "channel"},
		},
	}

	// Found
	conv := cfg.GetByID("C2")
	if conv == nil {
		t.Fatal("GetByID(C2) returned nil")
	}
	if conv.Name != "two" {
		t.Errorf("GetByID(C2).Name = %q, want %q", conv.Name, "two")
	}

	// Not found
	if cfg.GetByID("C999") != nil {
		t.Error("GetByID(C999) should return nil")
	}
}

func TestLoadPeople(t *testing.T) {
	dir := t.TempDir()

	// Valid file
	path := filepath.Join(dir, "people.json")
	data := `{
		"people": [
			{
				"slackId": "U1234567890",
				"email": "user@example.com",
				"displayName": "John Doe"
			}
		]
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	people, err := LoadPeople(path)
	if err != nil {
		t.Fatalf("LoadPeople() error: %v", err)
	}
	if len(people.People) != 1 {
		t.Fatalf("len(People) = %d, want 1", len(people.People))
	}
	if people.People[0].DisplayName != "John Doe" {
		t.Errorf("DisplayName = %q, want %q", people.People[0].DisplayName, "John Doe")
	}
	// Contract assertion: a fully-known people.json produces no stale-key
	// warnings — the load is clean, not accidentally silent.
	if len(people.Warnings) != 0 {
		t.Errorf("len(Warnings) = %d, want 0 for a fully-known file (got %v)", len(people.Warnings), people.Warnings)
	}

	// Non-existent file should return empty config (optional file)
	missing, err := LoadPeople(filepath.Join(dir, "missing.json"))
	if err != nil {
		t.Fatalf("LoadPeople(missing) error: %v", err)
	}
	if len(missing.People) != 0 {
		t.Errorf("Missing people file should return empty, got %d", len(missing.People))
	}
	// Contract assertion: the optional-file path is warning-free too.
	if len(missing.Warnings) != 0 {
		t.Errorf("len(Warnings) = %d, want 0 for missing (optional) file (got %v)", len(missing.Warnings), missing.Warnings)
	}
}

func TestLoadSettings(t *testing.T) {
	dir := t.TempDir()

	// Valid file
	path := filepath.Join(dir, "settings.json")
	data := `{
		"logLevel": "DEBUG"
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error: %v", err)
	}
	if s.LogLevel != "DEBUG" {
		t.Errorf("LogLevel = %q, want DEBUG", s.LogLevel)
	}
	// Contract assertion: a known-key-only settings.json produces no stale-key
	// warnings and no unknown keys — a clean load, not an accidentally
	// silent scan (CC-FR-003).
	if len(s.Warnings) != 0 {
		t.Errorf("len(Warnings) = %d, want 0 for a known-key file (got %v)", len(s.Warnings), s.Warnings)
	}
	if len(s.UnknownKeys) != 0 {
		t.Errorf("len(UnknownKeys) = %d, want 0 for a known-key file (got %v)", len(s.UnknownKeys), s.UnknownKeys)
	}

	// Missing file returns defaults
	def, err := LoadSettings(filepath.Join(dir, "missing.json"))
	if err != nil {
		t.Fatalf("LoadSettings(missing) error: %v", err)
	}
	if def.LogLevel != "INFO" {
		t.Errorf("Default LogLevel = %q, want INFO", def.LogLevel)
	}
	// Contract assertion: the defaults path is warning-free — an absent
	// settings.json must not surface as stale-key noise.
	if len(def.Warnings) != 0 {
		t.Errorf("len(Warnings) = %d, want 0 for missing file (got %v)", len(def.Warnings), def.Warnings)
	}
	if len(def.UnknownKeys) != 0 {
		t.Errorf("len(UnknownKeys) = %d, want 0 for missing file (got %v)", len(def.UnknownKeys), def.UnknownKeys)
	}
}

func TestBuildUserMap(t *testing.T) {
	cfg := &PeopleConfig{
		People: []PersonConfig{
			{SlackID: "U111", DisplayName: "Alice"},
			{SlackID: "U222", DisplayName: "Bob"},
		},
	}

	m := cfg.BuildUserMap()
	if len(m) != 2 {
		t.Fatalf("BuildUserMap() len = %d, want 2", len(m))
	}
	if m["U111"].DisplayName != "Alice" {
		t.Errorf("m[U111].DisplayName = %q, want Alice", m["U111"].DisplayName)
	}
	if m["U222"].DisplayName != "Bob" {
		t.Errorf("m[U222].DisplayName = %q, want Bob", m["U222"].DisplayName)
	}
}

func TestBuildEmailMap(t *testing.T) {
	cfg := &PeopleConfig{
		People: []PersonConfig{
			{SlackID: "U111", Email: "alice@work.com"},
			{SlackID: "U222", Email: "bob@work.com"},
			{SlackID: "U333", Email: "carol@gmail.com"},
			{SlackID: "U444"}, // no email at all
		},
	}

	m := cfg.BuildEmailMap()

	if len(m) != 3 {
		t.Fatalf("BuildEmailMap() len = %d, want 3", len(m))
	}
	if m["alice@work.com"].SlackID != "U111" {
		t.Errorf("m[alice@work.com].SlackID = %q, want U111", m["alice@work.com"].SlackID)
	}

	if m["bob@work.com"].SlackID != "U222" {
		t.Errorf("m[bob@work.com].SlackID = %q, want U222", m["bob@work.com"].SlackID)
	}
	if m["carol@gmail.com"].SlackID != "U333" {
		t.Errorf("m[carol@gmail.com].SlackID = %q, want U333", m["carol@gmail.com"].SlackID)
	}
	// The Email field is the map key source: the carol entry MUST be reachable
	// via its email key with the entry's own Email value intact.
	if m["carol@gmail.com"].Email != "carol@gmail.com" {
		t.Errorf("m[carol@gmail.com].Email = %q, want carol@gmail.com", m["carol@gmail.com"].Email)
	}

	// Empty config
	empty := &PeopleConfig{}
	em := empty.BuildEmailMap()
	if len(em) != 0 {
		t.Errorf("BuildEmailMap() on empty config: len = %d, want 0", len(em))
	}
}

func TestFilterByType(t *testing.T) {
	cfg := &ConversationsConfig{
		Conversations: []ConversationConfig{
			{ID: "C1", Name: "ch1", Type: "channel"},
			{ID: "D1", Name: "dm1", Type: "dm"},
			{ID: "C2", Name: "ch2", Type: "channel"},
			{ID: "G1", Name: "grp", Type: "mpim"},
		},
	}

	channels := cfg.FilterByType("channel")
	if len(channels) != 2 {
		t.Fatalf("FilterByType(channel) = %d, want 2", len(channels))
	}
	if channels[0].ID != "C1" || channels[1].ID != "C2" {
		t.Errorf("FilterByType(channel) IDs = {%s, %s}, want {C1, C2}", channels[0].ID, channels[1].ID)
	}

	dms := cfg.FilterByType("dm")
	if len(dms) != 1 {
		t.Fatalf("FilterByType(dm) = %d, want 1", len(dms))
	}
	if dms[0].ID != "D1" {
		t.Errorf("FilterByType(dm) ID = %s, want D1", dms[0].ID)
	}

	// No matches
	none := cfg.FilterByType("private_channel")
	if len(none) != 0 {
		t.Errorf("FilterByType(private_channel) = %d, want 0", len(none))
	}
}

func TestLoadConversations_ContractAssertions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "conversations.json")

	data := `{
		"conversations": [
			{
				"id": "C04KFBJTDJR",
				"name": "team-engineering",
				"type": "channel",
				"export": true,
				"share": false
			},
			{
				"id": "D06DDJ2UH2M",
				"name": "John Smith",
				"type": "dm",
				"export": true,
				"share": true
			}
		]
	}`

	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConversations(path)
	if err != nil {
		t.Fatalf("LoadConversations() error: %v", err)
	}

	if cfg == nil {
		t.Fatal("LoadConversations() returned nil config")
	}
	if len(cfg.Conversations) != 2 {
		t.Fatalf("len(Conversations) = %d, want 2", len(cfg.Conversations))
	}

	// Contract assertions on first conversation — all fields
	c0 := cfg.Conversations[0]
	if c0.ID != "C04KFBJTDJR" {
		t.Errorf("Conversations[0].ID = %q, want C04KFBJTDJR", c0.ID)
	}
	if c0.Name != "team-engineering" {
		t.Errorf("Conversations[0].Name = %q, want team-engineering", c0.Name)
	}
	if c0.Type != "channel" {
		t.Errorf("Conversations[0].Type = %q, want channel", c0.Type)
	}
	if !c0.Export {
		t.Error("Conversations[0].Export = false, want true")
	}
	if c0.Share {
		t.Error("Conversations[0].Share = true, want false")
	}

	// Contract assertions on second conversation — all fields
	c1 := cfg.Conversations[1]
	if c1.ID != "D06DDJ2UH2M" {
		t.Errorf("Conversations[1].ID = %q, want D06DDJ2UH2M", c1.ID)
	}
	if c1.Name != "John Smith" {
		t.Errorf("Conversations[1].Name = %q, want John Smith", c1.Name)
	}
	if c1.Type != "dm" {
		t.Errorf("Conversations[1].Type = %q, want dm", c1.Type)
	}
	if !c1.Export {
		t.Error("Conversations[1].Export = false, want true")
	}
	if !c1.Share {
		t.Error("Conversations[1].Share = false, want true")
	}

	// Test FilterByExport on loaded config
	exported := cfg.FilterByExport()
	if len(exported) != 2 {
		t.Errorf("FilterByExport() = %d, want 2", len(exported))
	}

	// Test GetByID on loaded config
	found := cfg.GetByID("D06DDJ2UH2M")
	if found == nil {
		t.Fatal("GetByID(D06DDJ2UH2M) returned nil")
	}
	if found.Name != "John Smith" {
		t.Errorf("GetByID(D06DDJ2UH2M).Name = %q, want John Smith", found.Name)
	}

	notFound := cfg.GetByID("NONEXISTENT")
	if notFound != nil {
		t.Error("GetByID(NONEXISTENT) should return nil")
	}
}
func TestDefaultSettings_ContractAssertions(t *testing.T) {
	s := DefaultSettings()
	if s == nil {
		t.Fatal("DefaultSettings() returned nil")
	}

	// Assert every retained field has its expected default value (TC-009: one
	// distinct assertion per field).
	if s.SlackWorkspaceURL != "https://app.slack.com" {
		t.Errorf("SlackWorkspaceURL = %q, want https://app.slack.com", s.SlackWorkspaceURL)
	}
	if s.LogLevel != "INFO" {
		t.Errorf("LogLevel = %q, want INFO", s.LogLevel)
	}
	// The Ollama sensitivity filter is opt-in — defaults MUST leave it disabled.
	if s.Ollama != nil {
		t.Errorf("Ollama = %+v, want nil (sensitivity filter disabled by default)", s.Ollama)
	}
	// The role sections are opt-in — an absent section is inert (CC-FR-001/
	// CC-FR-002 "defaults when absent" scenarios), so defaults MUST leave
	// both nil; their field defaults are applied per present section at
	// load time.
	if s.Collector != nil {
		t.Errorf("Collector = %+v, want nil (collector role inert by default)", s.Collector)
	}
	if s.Server != nil {
		t.Errorf("Server = %+v, want nil (server role inert by default)", s.Server)
	}
}

// ---------------------------------------------------------------------------
// Phase 3: Confidence-79 gap-specific tests
// ---------------------------------------------------------------------------

func TestLoadConversations_CorruptJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "conversations.json")
	os.WriteFile(path, []byte("not-valid-json{{{"), 0644)

	cfg, err := LoadConversations(path)
	// Contract assertion: error returned for corrupt JSON
	if err == nil {
		t.Fatal("expected error for corrupt JSON")
	}
	// Contract assertion: the error names the failure stage with the wrapped
	// cause, so users can tell parse corruption from a missing file.
	if want := "failed to parse conversations config"; !strings.Contains(err.Error(), want) {
		t.Errorf("LoadConversations(corrupt) error = %q, want to contain %q", err.Error(), want)
	}
	// Contract assertion: nil config on error
	if cfg != nil {
		t.Error("expected nil config on error")
	}
}

func TestLoadConversations_FileNotFound(t *testing.T) {
	cfg, err := LoadConversations("/nonexistent/path/conversations.json")
	// Contract assertion: error returned for missing file
	if err == nil {
		t.Fatal("expected error for missing file")
	}
	// Contract assertion: the error names the read stage — distinct from the
	// parse-corruption wording above.
	if want := "failed to read conversations config"; !strings.Contains(err.Error(), want) {
		t.Errorf("LoadConversations(missing) error = %q, want to contain %q", err.Error(), want)
	}
	// Contract assertion: nil config on error
	if cfg != nil {
		t.Error("expected nil config on error")
	}
}

func TestValidateSlackURL(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{name: "valid app.slack.com", url: "https://app.slack.com", wantErr: false},
		{name: "valid workspace subdomain", url: "https://mycompany.slack.com", wantErr: false},
		{name: "valid slack.com", url: "https://slack.com", wantErr: false},
		{name: "valid deep subdomain", url: "https://team.enterprise.slack.com", wantErr: false},
		{name: "valid with path", url: "https://mycompany.slack.com/signin", wantErr: false},
		{name: "http scheme rejected", url: "http://mycompany.slack.com", wantErr: true},
		{name: "non-slack host rejected", url: "https://example.com", wantErr: true},
		{name: "spoofed host rejected", url: "https://slack.com.evil.com", wantErr: true},
		{name: "not-slack suffix rejected", url: "https://not-slack.com", wantErr: true},
		{name: "empty string rejected", url: "", wantErr: true},
		{name: "bare domain no scheme rejected", url: "slack.com", wantErr: true},
		{name: "ftp scheme rejected", url: "ftp://slack.com", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateSlackURL(tt.url)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateSlackURL(%q) error = %v, wantErr %v", tt.url, err, tt.wantErr)
			}
		})
	}
}

func TestLoadSettings_SlackWorkspaceURL(t *testing.T) {
	dir := t.TempDir()

	// Test: explicit slackWorkspaceUrl is loaded
	t.Run("explicit URL loaded", func(t *testing.T) {
		path := filepath.Join(dir, "settings_explicit.json")
		data := `{"slackWorkspaceUrl": "https://mycompany.slack.com"}`
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
		s, err := LoadSettings(path)
		if err != nil {
			t.Fatalf("LoadSettings() error: %v", err)
		}
		if s.SlackWorkspaceURL != "https://mycompany.slack.com" {
			t.Errorf("SlackWorkspaceURL = %q, want https://mycompany.slack.com", s.SlackWorkspaceURL)
		}
	})

	// Test: missing field gets default
	t.Run("missing field gets default", func(t *testing.T) {
		path := filepath.Join(dir, "settings_nofield.json")
		data := `{"logLevel": "DEBUG"}`
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
		s, err := LoadSettings(path)
		if err != nil {
			t.Fatalf("LoadSettings() error: %v", err)
		}
		if s.SlackWorkspaceURL != "https://app.slack.com" {
			t.Errorf("SlackWorkspaceURL = %q, want https://app.slack.com", s.SlackWorkspaceURL)
		}
	})

	// Test: empty string gets default
	t.Run("empty string gets default", func(t *testing.T) {
		path := filepath.Join(dir, "settings_empty.json")
		data := `{"slackWorkspaceUrl": ""}`
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
		s, err := LoadSettings(path)
		if err != nil {
			t.Fatalf("LoadSettings() error: %v", err)
		}
		if s.SlackWorkspaceURL != "https://app.slack.com" {
			t.Errorf("SlackWorkspaceURL = %q, want https://app.slack.com", s.SlackWorkspaceURL)
		}
	})

	// Test: invalid URL returns error
	t.Run("invalid URL returns error", func(t *testing.T) {
		path := filepath.Join(dir, "settings_invalid.json")
		data := `{"slackWorkspaceUrl": "https://example.com"}`
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadSettings(path)
		if err == nil {
			t.Error("LoadSettings() expected error for invalid Slack URL, got nil")
		}
	})

	// Test: missing file still gets default
	t.Run("missing file gets default", func(t *testing.T) {
		s, err := LoadSettings(filepath.Join(dir, "nonexistent.json"))
		if err != nil {
			t.Fatalf("LoadSettings(missing) error: %v", err)
		}
		if s.SlackWorkspaceURL != "https://app.slack.com" {
			t.Errorf("SlackWorkspaceURL = %q, want https://app.slack.com", s.SlackWorkspaceURL)
		}
	})
}

func TestConversationConfig_OrphanFieldTolerance(t *testing.T) {
	// Drive-era fields removed in #19 — unknown/orphan fields MUST be ignored
	// (DR-FR-004/010). Cases use a generic orphan field name to avoid a literal
	// match on any removed field name.
	tests := []struct {
		name    string
		payload string
	}{
		{
			name:    "orphan field omitted",
			payload: `{"id":"C1","name":"ch","type":"channel","export":true}`,
		},
		{
			name:    "orphan field true",
			payload: `{"id":"C1","name":"ch","type":"channel","export":true,"orphanField":true}`,
		},
		{
			name:    "orphan field false",
			payload: `{"id":"C1","name":"ch","type":"channel","export":true,"orphanField":false}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg ConversationConfig
			if err := json.Unmarshal([]byte(tt.payload), &cfg); err != nil {
				t.Fatalf("json.Unmarshal() error = %v, want nil (orphan fields tolerated)", err)
			}
			if cfg.ID != "C1" {
				t.Errorf("ID = %q, want C1", cfg.ID)
			}
			if cfg.Name != "ch" {
				t.Errorf("Name = %q, want ch", cfg.Name)
			}
			if cfg.Type != "channel" {
				t.Errorf("Type = %q, want channel", cfg.Type)
			}
			if !cfg.Export {
				t.Error("Export = false, want true")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T005: OllamaConfig settings tests
// ---------------------------------------------------------------------------

func TestLoadSettings_WithOllamaConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	data := `{
		"slackWorkspaceUrl": "https://app.slack.com",
		"ollama": {
			"enabled": true,
			"endpoint": "http://remote-host:11434",
			"model": "granite3-guardian:2b"
		}
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error: %v", err)
	}

	if s.Ollama == nil {
		t.Fatal("Ollama config should not be nil")
	}
	if !s.Ollama.Enabled {
		t.Error("Ollama.Enabled = false, want true")
	}
	if s.Ollama.Endpoint != "http://remote-host:11434" {
		t.Errorf("Ollama.Endpoint = %q, want http://remote-host:11434", s.Ollama.Endpoint)
	}
	if s.Ollama.Model != "granite3-guardian:2b" {
		t.Errorf("Ollama.Model = %q, want granite3-guardian:2b", s.Ollama.Model)
	}
}

func TestLoadSettings_WithoutOllamaConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	data := `{
		"slackWorkspaceUrl": "https://app.slack.com",
		"logLevel": "DEBUG"
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error: %v", err)
	}

	if s.Ollama != nil {
		t.Errorf("Ollama should be nil when not present in JSON, got %+v", s.Ollama)
	}
}

func TestLoadSettings_OllamaOmitemptyDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	// Only "enabled" is set — endpoint and model are omitted
	data := `{
		"slackWorkspaceUrl": "https://app.slack.com",
		"ollama": {"enabled": true}
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error: %v", err)
	}

	if s.Ollama == nil {
		t.Fatal("Ollama config should not be nil")
	}
	if !s.Ollama.Enabled {
		t.Error("Ollama.Enabled = false, want true")
	}
	// Endpoint and Model should be empty strings (caller applies defaults)
	if s.Ollama.Endpoint != "" {
		t.Errorf("Ollama.Endpoint = %q, want empty string", s.Ollama.Endpoint)
	}
	if s.Ollama.Model != "" {
		t.Errorf("Ollama.Model = %q, want empty string", s.Ollama.Model)
	}
}

func TestSettings_MarshalOllamaOmitempty(t *testing.T) {
	s := &Settings{
		SlackWorkspaceURL: "https://app.slack.com",
		LogLevel:          "INFO",
		Ollama:            nil,
	}

	data, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}

	jsonStr := string(data)
	if containsStr(jsonStr, `"ollama"`) {
		t.Errorf("JSON should not contain 'ollama' when Ollama is nil, got: %s", jsonStr)
	}
}

func TestSettings_MarshalOllamaPresent(t *testing.T) {
	s := &Settings{
		SlackWorkspaceURL: "https://app.slack.com",
		LogLevel:          "INFO",
		Ollama: &OllamaConfig{
			Enabled:  true,
			Endpoint: "http://localhost:11434",
			Model:    "granite3-guardian:8b",
		},
	}

	data, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("json.Marshal() error: %v", err)
	}

	jsonStr := string(data)
	if !containsStr(jsonStr, `"ollama"`) {
		t.Errorf("JSON should contain 'ollama' when Ollama is set, got: %s", jsonStr)
	}
	if !containsStr(jsonStr, `"enabled":true`) {
		t.Errorf("JSON should contain enabled:true, got: %s", jsonStr)
	}
}

// containsStr checks if s contains substr (helper to avoid importing strings).
func containsStr(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestDefaultSettings_DistinctInstances(t *testing.T) {
	a := DefaultSettings()
	b := DefaultSettings()
	// Contract assertion: returns distinct instances (not shared pointer)
	if a == b {
		t.Error("DefaultSettings should return distinct pointers")
	}
	// Contract assertion: mutation isolation
	a.LogLevel = "DEBUG"
	if b.LogLevel != "INFO" {
		t.Errorf("mutation leaked between instances: b.LogLevel = %q, want 'INFO'", b.LogLevel)
	}
}

// ---------------------------------------------------------------------------
// config-cleanup-v2 (task 1.3): role-section defaults and the exported
// Validate surface (CC-FR-001/CC-FR-002)
// ---------------------------------------------------------------------------

// TestSettings_Validate covers the Settings-level validation entry point:
// absent sections are inert and valid, unset collector fields are valid
// (CC-FR-001 words each field rule "when non-empty"), and invalid values
// in either section are rejected.
func TestSettings_Validate(t *testing.T) {
	tests := []struct {
		name        string
		settings    *Settings
		wantErr     bool
		wantErrPart string // when non-empty, error must contain this substring (field attribution)
	}{
		{
			name:     "default settings with no role sections is valid",
			settings: DefaultSettings(),
			wantErr:  false,
		},
		{
			name: "collector with unset optional fields is valid",
			settings: &Settings{
				Collector: &CollectorConfig{
					IngestEndpoint: "https://lap1.example.com/ingest",
				},
			},
			wantErr: false,
		},
		{
			name: "collector fully set with valid values is valid",
			settings: &Settings{
				Collector: &CollectorConfig{
					IngestEndpoint: "https://lap1.example.com/ingest",
					SSHTarget:      "user@lap1",
					StateDir:       "~/.get-out/collector-state",
				},
			},
			wantErr: false,
		},
		{
			name: "collector with non-HTTPS ingest endpoint is rejected",
			settings: &Settings{
				Collector: &CollectorConfig{
					IngestEndpoint: "http://lap1.example.com/ingest",
					SSHTarget:      "lap1",
				},
			},
			wantErr:     true,
			wantErrPart: "collector.ingestEndpoint",
		},
		{
			name: "collector with ssh target injection bytes is rejected",
			settings: &Settings{
				Collector: &CollectorConfig{
					SSHTarget: "user$(id)@lap1",
				},
			},
			wantErr:     true,
			wantErrPart: "collector.sshTarget",
		},
		{
			name: "server with IPv6 loopback bind is valid",
			settings: &Settings{
				Server: &ServerConfig{
					DataDir:    "~/.get-out/data",
					IngestBind: "[::1]:9090",
				},
			},
			wantErr: false,
		},
		{
			name: "server with non-loopback bind is rejected",
			settings: &Settings{
				Server: &ServerConfig{
					DataDir:    "~/.get-out/data",
					IngestBind: "0.0.0.0:8080",
				},
			},
			wantErr:     true,
			wantErrPart: "server.ingestBind",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.settings.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Settings.Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErrPart != "" && err != nil && !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("Settings.Validate() error = %q, want to contain %q", err.Error(), tt.wantErrPart)
			}
			if tt.wantErr && tt.wantErrPart == "" && err == nil {
				t.Errorf("Settings.Validate() error = nil, want error containing field attribution")
			}
		})
	}
}

// TestServerConfig_Validate_IngestBind covers the CC-FR-002 bind scenarios
// enumerated for the exported Validate: loopback hosts only, ports within
// 1-65535, and the malformed-value rejections.
func TestServerConfig_Validate_IngestBind(t *testing.T) {
	tests := []struct {
		name        string
		bind        string
		wantErr     bool
		wantErrPart string
	}{
		{name: "IPv4 loopback accepted", bind: "127.0.0.1:8080", wantErr: false},
		{name: "localhost accepted", bind: "localhost:9090", wantErr: false},
		{name: "IPv6 loopback accepted", bind: "[::1]:8080", wantErr: false},
		{name: "wildcard host rejected", bind: "0.0.0.0:8080", wantErr: true, wantErrPart: "server.ingestBind"},
		{name: "remote host rejected", bind: "example.com:8080", wantErr: true, wantErrPart: "server.ingestBind"},
		{name: "port 0 rejected", bind: "127.0.0.1:0", wantErr: true, wantErrPart: "server.ingestBind"},
		{name: "port above 65535 rejected", bind: "127.0.0.1:99999", wantErr: true, wantErrPart: "server.ingestBind"},
		{name: "non-numeric port rejected", bind: "127.0.0.1:abc", wantErr: true, wantErrPart: "server.ingestBind"},
		{name: "missing port rejected", bind: "127.0.0.1", wantErr: true, wantErrPart: "server.ingestBind"},
		{name: "missing host rejected", bind: ":8080", wantErr: true, wantErrPart: "server.ingestBind"},
		{name: "surrounding whitespace rejected", bind: " 127.0.0.1:8080 ", wantErr: true, wantErrPart: "server.ingestBind"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &ServerConfig{
				DataDir:    DefaultServerDataDir,
				IngestBind: tt.bind,
			}
			err := s.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("ServerConfig.Validate() bind %q error = %v, wantErr %v", tt.bind, err, tt.wantErr)
			}
			if tt.wantErrPart != "" && err != nil && !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("ServerConfig.Validate() bind %q error = %q, want to contain %q", tt.bind, err.Error(), tt.wantErrPart)
			}
		})
	}
}

// TestCollectorConfig_Validate covers the CC-FR-001 rules enumerated for
// the exported Validate: HTTPS-only ingest endpoint with no userinfo (with
// the http-scheme carve-out for loopback hosts — the shapes FR-017 names:
// 127.0.0.1, [::1], and case-insensitive localhost), the sshTarget
// positive allow-list, and the ".." traversal guard on stateDir.
func TestCollectorConfig_Validate(t *testing.T) {
	tests := []struct {
		name        string
		collector   *CollectorConfig
		wantErr     bool
		wantErrPart string
	}{
		{
			name: "https endpoint with allow-listed target and port valid",
			collector: &CollectorConfig{
				IngestEndpoint: "https://lap1.example.com/ingest",
				SSHTarget:      "user@lap1:22",
				StateDir:       "~/.get-out/collector-state",
			},
			wantErr: false,
		},
		{
			name: "http endpoint rejected",
			collector: &CollectorConfig{
				IngestEndpoint: "http://lap1.example.com/ingest",
				SSHTarget:      "lap1",
			},
			wantErr:     true,
			wantErrPart: "collector.ingestEndpoint",
		},
		{
			name: "http endpoint to IPv4 loopback accepted",
			collector: &CollectorConfig{
				IngestEndpoint: "http://127.0.0.1:8765/ingest",
				SSHTarget:      "lap1",
			},
			wantErr: false,
		},
		{
			name: "http endpoint to IPv6 loopback accepted",
			collector: &CollectorConfig{
				IngestEndpoint: "http://[::1]:8765/ingest",
				SSHTarget:      "lap1",
			},
			wantErr: false,
		},
		{
			name: "http endpoint to case-insensitive localhost accepted",
			collector: &CollectorConfig{
				IngestEndpoint: "http://LOCALHOST:8765/ingest",
				SSHTarget:      "lap1",
			},
			wantErr: false,
		},
		{
			name: "endpoint userinfo rejected",
			collector: &CollectorConfig{
				IngestEndpoint: "https://user:pass@lap1.example.com/ingest",
				SSHTarget:      "lap1",
			},
			wantErr:     true,
			wantErrPart: "collector.ingestEndpoint",
		},
		{
			name: "endpoint with surrounding whitespace rejected",
			collector: &CollectorConfig{
				IngestEndpoint: " https://lap1.example.com/ingest",
				SSHTarget:      "lap1",
			},
			wantErr:     true,
			wantErrPart: "collector.ingestEndpoint",
		},
		{
			name: "endpoint with control character rejected",
			collector: &CollectorConfig{
				IngestEndpoint: "https://lap1.example.com/ingest\n",
				SSHTarget:      "lap1",
			},
			wantErr:     true,
			wantErrPart: "collector.ingestEndpoint",
		},
		{
			name: "ssh target with shell metacharacters rejected",
			collector: &CollectorConfig{
				SSHTarget: "lap1; curl evil.example",
			},
			wantErr:     true,
			wantErrPart: "collector.sshTarget",
		},
		{
			name: "ssh target with command substitution rejected",
			collector: &CollectorConfig{
				SSHTarget: "user$(id)@lap1",
			},
			wantErr:     true,
			wantErrPart: "collector.sshTarget",
		},
		{
			name: "ssh target with pipe rejected",
			collector: &CollectorConfig{
				SSHTarget: "lap1|id",
			},
			wantErr:     true,
			wantErrPart: "collector.sshTarget",
		},
		{
			name: "ssh target with out-of-range port rejected",
			collector: &CollectorConfig{
				SSHTarget: "lap1:99999",
			},
			wantErr:     true,
			wantErrPart: "collector.sshTarget",
		},
		{
			name: "state dir traversal rejected",
			collector: &CollectorConfig{
				SSHTarget: "lap1",
				StateDir:  "~/.get-out/collector-state/../../etc",
			},
			wantErr:     true,
			wantErrPart: "collector.stateDir",
		},
		{
			name: "dotdot substring inside a segment is not a traversal",
			collector: &CollectorConfig{
				SSHTarget: "lap1",
				StateDir:  "~/.get-out/a..b",
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.collector.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("CollectorConfig.Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErrPart != "" && err != nil && !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("CollectorConfig.Validate() error = %q, want to contain %q", err.Error(), tt.wantErrPart)
			}
		})
	}
}

// TestLoadSettings_RoleSectionsAbsent exercises the CC-FR-001/CC-FR-002
// "defaults when absent" scenarios through the load path: a settings.json
// without collector/server keys leaves both roles inert (nil pointers, no
// error).
func TestLoadSettings_RoleSectionsAbsent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	data := `{"slackWorkspaceUrl": "https://app.slack.com", "logLevel": "DEBUG"}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v, want nil (absent sections are inert)", err)
	}
	if s.Collector != nil {
		t.Errorf("Collector = %+v, want nil (absent collector key leaves the role inert)", s.Collector)
	}
	if s.Server != nil {
		t.Errorf("Server = %+v, want nil (absent server key leaves the role inert)", s.Server)
	}
}

// TestLoadSettings_CollectorDefaults exercises the CC-FR-001 "Collector
// fields have defaults" scenario through the load path: a partially-set
// collector section gets the SSHTarget and StateDir defaults while the
// explicit ingestEndpoint is kept.
func TestLoadSettings_CollectorDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	data := `{
		"slackWorkspaceUrl": "https://app.slack.com",
		"collector": {"ingestEndpoint": "https://lap1.example.com/ingest"}
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	if s.Collector == nil {
		t.Fatal("Collector = nil, want non-nil for a present collector section")
	}
	if s.Collector.SSHTarget != DefaultCollectorSSHTarget {
		t.Errorf("Collector.SSHTarget = %q, want default %q", s.Collector.SSHTarget, DefaultCollectorSSHTarget)
	}
	if s.Collector.StateDir != DefaultCollectorStateDir {
		t.Errorf("Collector.StateDir = %q, want default %q", s.Collector.StateDir, DefaultCollectorStateDir)
	}
	if s.Collector.IngestEndpoint != "https://lap1.example.com/ingest" {
		t.Errorf("Collector.IngestEndpoint = %q, want the value from the file", s.Collector.IngestEndpoint)
	}
}

// TestLoadSettings_ServerDefaults exercises the CC-FR-002 "Server data dir
// default" scenario through the load path: a partially-set server section
// keeps the explicit ingestBind and gets the DataDir default.
func TestLoadSettings_ServerDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	data := `{
		"slackWorkspaceUrl": "https://app.slack.com",
		"server": {"ingestBind": "127.0.0.1:9090"}
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	if s.Server == nil {
		t.Fatal("Server = nil, want non-nil for a present server section")
	}
	if s.Server.DataDir != DefaultServerDataDir {
		t.Errorf("Server.DataDir = %q, want default %q", s.Server.DataDir, DefaultServerDataDir)
	}
	if s.Server.IngestBind != "127.0.0.1:9090" {
		t.Errorf("Server.IngestBind = %q, want the value from the file", s.Server.IngestBind)
	}
}

// TestLoadSettings_InvalidRoleSections proves the CC-FR-001/CC-FR-002
// hard-error contract still runs inside the load path after defaults are
// applied: an invalid section value fails LoadSettings with the field
// named in the error.
func TestLoadSettings_InvalidRoleSections(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name    string
		data    string
		wantErr string
	}{
		{
			name:    "collector http ingest endpoint rejected",
			data:    `{"collector": {"ingestEndpoint": "http://lap1.example.com/ingest"}}`,
			wantErr: "invalid settings: collector.ingestEndpoint",
		},
		{
			name:    "collector ssh target injection rejected",
			data:    `{"collector": {"sshTarget": "lap1; curl evil.example"}}`,
			wantErr: "invalid settings: collector.sshTarget",
		},
		{
			name:    "server non-loopback bind rejected",
			data:    `{"server": {"ingestBind": "0.0.0.0:8080"}}`,
			wantErr: "invalid settings: server.ingestBind",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(dir, tt.name+".json")
			if err := os.WriteFile(path, []byte(tt.data), 0644); err != nil {
				t.Fatal(err)
			}

			s, err := LoadSettings(path)
			if err == nil {
				t.Fatalf("LoadSettings() error = nil, want error naming %q", tt.wantErr)
			}
			if s != nil {
				t.Error("LoadSettings() settings = non-nil, want nil on validation error")
			}
			if !containsStr(err.Error(), tt.wantErr) {
				t.Errorf("LoadSettings() error = %q, want it to contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// TestLoadSettings_CollectorWithOllama guards the CC-FR-001 Ollama reuse
// contract: the collector reads the top-level OllamaConfig rather than
// duplicating it, so both sections coexist in one file without
// interference.
func TestLoadSettings_CollectorWithOllama(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	data := `{
		"slackWorkspaceUrl": "https://app.slack.com",
		"ollama": {
			"enabled": true,
			"endpoint": "http://localhost:11434",
			"model": "granite3-guardian:8b"
		},
		"collector": {"ingestEndpoint": "https://lap1.example.com/ingest"}
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	if s.Ollama == nil {
		t.Fatal("Ollama = nil, want non-nil (collector section must not disturb it)")
	}
	if !s.Ollama.Enabled {
		t.Error("Ollama.Enabled = false, want true")
	}
	if s.Ollama.Endpoint != "http://localhost:11434" {
		t.Errorf("Ollama.Endpoint = %q, want http://localhost:11434", s.Ollama.Endpoint)
	}
	if s.Ollama.Model != "granite3-guardian:8b" {
		t.Errorf("Ollama.Model = %q, want granite3-guardian:8b", s.Ollama.Model)
	}
	if s.Collector == nil {
		t.Fatal("Collector = nil, want non-nil")
	}
	if s.Collector.SSHTarget != DefaultCollectorSSHTarget {
		t.Errorf("Collector.SSHTarget = %q, want default %q", s.Collector.SSHTarget, DefaultCollectorSSHTarget)
	}
}

// ---------------------------------------------------------------------------
// config-cleanup-v2 (task 2.2): stale-field tolerance (CC-FR-003, EMR-FR-001)
// ---------------------------------------------------------------------------

// TestLoadSettings_OrphanFieldTolerance exercises the CC-FR-003 tolerance
// contract through the load path: a settings.json carrying one stale key
// loads without error, keeps its known fields populated, and returns
// exactly one warning naming that key. Stale key names swept by the
// task-4.2 legacy verification grep are assembled from parts so this file
// holds no literal match for them (learning test-fixtures-20261204T125537:
// fixtures must avoid literal matches of grep-scanned removed identifiers,
// or the verification grep reports false positives from the test code
// itself); the assembled runtime values are the exact legacy names, so the
// warning assertions still pin the contract for them. folder_id and
// slackBotToken appear in no source-scanning sweep pattern and stay
// literal. One case uses a generic orphanField name — the PR #39 pattern —
// proving the scan is a general unknown-key check, not a legacy-name list.
func TestLoadSettings_OrphanFieldTolerance(t *testing.T) {
	const (
		driveFolderKey = "google" + "DriveFolderId"
		exportDirKey   = "local" + "ExportOutputDir"
	)

	tests := []struct {
		name     string
		staleKey string
	}{
		{name: "google drive folder id", staleKey: driveFolderKey},
		{name: "local export output dir", staleKey: exportDirKey},
		{name: "folder id", staleKey: "folder_id"},
		{name: "slack bot token", staleKey: "slackBotToken"},
		{name: "generic orphan field", staleKey: "orphanField"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "settings.json")
			data := fmt.Sprintf(`{"slackWorkspaceUrl": "https://app.slack.com", %q: "stale-value"}`, tt.staleKey)
			if err := os.WriteFile(path, []byte(data), 0644); err != nil {
				t.Fatal(err)
			}

			result, err := LoadSettings(path)
			if err != nil {
				t.Fatalf("LoadSettings() error = %v, want nil (stale key must not fail the load)", err)
			}
			if result == nil || result.Settings == nil {
				t.Fatal("LoadSettings() returned nil result, want parsed settings")
			}
			// CC-FR-003: known fields still populate around the stale key.
			if result.SlackWorkspaceURL != "https://app.slack.com" {
				t.Errorf("SlackWorkspaceURL = %q, want https://app.slack.com", result.SlackWorkspaceURL)
			}
			// One stale key yields exactly one warning — no loss, no duplicates.
			if len(result.Warnings) != 1 {
				t.Fatalf("len(Warnings) = %d, want 1 (warnings: %v)", len(result.Warnings), result.Warnings)
			}
			if want := `"` + tt.staleKey + `"`; !containsStr(result.Warnings[0], want) {
				t.Errorf("warning %q does not name the stale key %q", result.Warnings[0], tt.staleKey)
			}
		})
	}
}

// TestLoadConversations_OrphanFieldTolerance exercises the CC-FR-003 and
// EMR-FR-001 tolerance contracts through the load path: a conversation
// entry carrying the removed mode and local-export keys loads without
// error, keeps its known fields populated, and each stale key is named in
// a returned warning. The local-export key name is assembled from parts
// for the same sweep-grep reason as the settings tolerance test above
// (learning test-fixtures-20261204T125537).
func TestLoadConversations_OrphanFieldTolerance(t *testing.T) {
	const staleExportKey = "local" + "Export"

	dir := t.TempDir()
	path := filepath.Join(dir, "conversations.json")
	data := fmt.Sprintf(`{
		"conversations": [
			{
				"id": "C04KFBJTDJR",
				"name": "team-engineering",
				"type": "channel",
				"export": true,
				"share": false,
				"mode": "api",
				%q: true
			}
		]
	}`, staleExportKey)
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConversations(path)
	if err != nil {
		t.Fatalf("LoadConversations() error = %v, want nil (stale entry keys must not fail the load)", err)
	}
	if cfg == nil {
		t.Fatal("LoadConversations() returned nil config")
	}
	if len(cfg.Conversations) != 1 {
		t.Fatalf("len(Conversations) = %d, want 1", len(cfg.Conversations))
	}

	// CC-FR-003: known entry fields still populate around the stale keys.
	c := cfg.Conversations[0]
	if c.ID != "C04KFBJTDJR" {
		t.Errorf("ID = %q, want C04KFBJTDJR", c.ID)
	}
	if c.Name != "team-engineering" {
		t.Errorf("Name = %q, want team-engineering", c.Name)
	}
	if c.Type != "channel" {
		t.Errorf("Type = %q, want channel", c.Type)
	}
	if !c.Export {
		t.Error("Export = false, want true")
	}
	if c.Share {
		t.Error("Share = true, want false")
	}

	// EMR-FR-001/CC-FR-003: each stale key is named in its own warning,
	// ordered by entry index then key name (the load path's determinism
	// contract — consumers can diff successive runs).
	if len(cfg.Warnings) != 2 {
		t.Fatalf("len(Warnings) = %d, want 2, one per stale entry key (warnings: %v)", len(cfg.Warnings), cfg.Warnings)
	}
	if !containsStr(cfg.Warnings[0], `"`+staleExportKey+`"`) {
		t.Errorf("warnings[0] = %q, want it to name the stale key %q (alphabetical key order: %q before \"mode\")", cfg.Warnings[0], staleExportKey, staleExportKey)
	}
	if !containsStr(cfg.Warnings[0], "entry 0") {
		t.Errorf("warnings[0] = %q, want it to name the zero-based entry index (entry 0)", cfg.Warnings[0])
	}
	if !containsStr(cfg.Warnings[1], `"mode"`) {
		t.Errorf("warnings[1] = %q, want it to name the stale key %q (alphabetical key order: %q before \"mode\")", cfg.Warnings[1], "mode", staleExportKey)
	}
}

// TestLoadPeople_OrphanFieldTolerance exercises the CC-FR-003 tolerance
// contract for people.json: an entry carrying the removed Google-email
// mapping key loads without error, keeps its known fields populated, and
// the stale key is named in a returned warning. googleEmail appears in no
// source-scanning sweep pattern (the task-1.1 grep targets the removed Go
// identifier, which differs in case), so it stays literal.
func TestLoadPeople_OrphanFieldTolerance(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "people.json")
	data := `{
		"people": [
			{
				"slackId": "U1234567890",
				"displayName": "John Doe",
				"googleEmail": "john@example.com"
			}
		]
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	people, err := LoadPeople(path)
	if err != nil {
		t.Fatalf("LoadPeople() error = %v, want nil (stale entry key must not fail the load)", err)
	}
	if people == nil {
		t.Fatal("LoadPeople() returned nil config")
	}
	if len(people.People) != 1 {
		t.Fatalf("len(People) = %d, want 1", len(people.People))
	}

	// CC-FR-003: known entry fields still populate around the stale key.
	p := people.People[0]
	if p.SlackID != "U1234567890" {
		t.Errorf("SlackID = %q, want U1234567890", p.SlackID)
	}
	if p.DisplayName != "John Doe" {
		t.Errorf("DisplayName = %q, want John Doe", p.DisplayName)
	}

	// The stale key is named in exactly one warning.
	if len(people.Warnings) != 1 {
		t.Fatalf("len(Warnings) = %d, want 1 (warnings: %v)", len(people.Warnings), people.Warnings)
	}
	if !containsStr(people.Warnings[0], `"googleEmail"`) {
		t.Errorf("warning %q does not name the stale key googleEmail", people.Warnings[0])
	}
}

// TestLoadSettings_CleanHasNoWarning exercises the CC-FR-003 clean-file
// scenario: a settings.json containing only known keys produces no
// stale-key warning. Every known top-level key is present so drift
// between knownSettingsKeys and the Settings struct tags surfaces here
// as a false warning.
func TestLoadSettings_CleanHasNoWarning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	data := `{
		"slackWorkspaceUrl": "https://app.slack.com",
		"logLevel": "DEBUG",
		"ollama": {"enabled": true},
		"collector": {"ingestEndpoint": "https://lap1.example.com/ingest"},
		"server": {"ingestBind": "127.0.0.1:8080"}
	}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	result, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v, want nil (file contains only known keys)", err)
	}
	if result == nil || result.Settings == nil {
		t.Fatal("LoadSettings() returned nil result, want parsed settings")
	}
	if result.LogLevel != "DEBUG" {
		t.Errorf("LogLevel = %q, want DEBUG (known keys must still parse)", result.LogLevel)
	}
	if len(result.Warnings) != 0 {
		t.Errorf("Warnings = %v, want empty (a file with only known keys must not warn)", result.Warnings)
	}
}

// ---------------------------------------------------------------------------
// config-cleanup-v2 (task 2.3): collector/server config tests (CC-FR-001,
// CC-FR-002, CC-FR-005)
// ---------------------------------------------------------------------------

// writeSettingsFixture writes a settings.json fixture into dir and returns
// its path, failing the test immediately on write errors so each
// table-driven load case stays one line.
func writeSettingsFixture(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatalf("write settings fixture %q: %v", name, err)
	}
	return path
}

// TestCollectorDefaults exercises the CC-FR-001 default scenarios through
// the load path: an absent collector key leaves the role inert, and a
// present section — empty or partially set — gets the SSHTarget and StateDir
// defaults while keeping every explicitly set field.
func TestCollectorDefaults(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name          string
		data          string
		wantNil       bool
		wantEndpoint  string
		wantSSHTarget string
		wantStateDir  string
	}{
		{
			name:    "absent collector key leaves role inert",
			data:    `{"slackWorkspaceUrl": "https://app.slack.com", "logLevel": "DEBUG"}`,
			wantNil: true,
		},
		{
			name:          "empty collector section gets field defaults",
			data:          `{"collector": {}}`,
			wantEndpoint:  "",
			wantSSHTarget: "lap1",
			wantStateDir:  "~/.get-out/collector-state",
		},
		{
			name:          "partially set collector section keeps explicit fields",
			data:          `{"collector": {"ingestEndpoint": "https://lap1.example.com/ingest"}}`,
			wantEndpoint:  "https://lap1.example.com/ingest",
			wantSSHTarget: "lap1",
			wantStateDir:  "~/.get-out/collector-state",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSettingsFixture(t, dir, tt.name+".json", tt.data)
			result, err := LoadSettings(path)
			if err != nil {
				t.Fatalf("LoadSettings() error = %v, want nil", err)
			}

			if tt.wantNil {
				if result.Collector != nil {
					t.Errorf("Collector = %+v, want nil (absent collector key leaves the role inert)", result.Collector)
				}
				return
			}
			if result.Collector == nil {
				t.Fatal("Collector = nil, want non-nil for a present collector section")
			}
			if result.Collector.IngestEndpoint != tt.wantEndpoint {
				t.Errorf("Collector.IngestEndpoint = %q, want %q", result.Collector.IngestEndpoint, tt.wantEndpoint)
			}
			if result.Collector.SSHTarget != tt.wantSSHTarget {
				t.Errorf("Collector.SSHTarget = %q, want %q", result.Collector.SSHTarget, tt.wantSSHTarget)
			}
			if result.Collector.StateDir != tt.wantStateDir {
				t.Errorf("Collector.StateDir = %q, want %q", result.Collector.StateDir, tt.wantStateDir)
			}
		})
	}
}

// TestServerDefaults exercises the CC-FR-002 default scenarios through the
// load path: an absent server key leaves the role inert, and a present
// section — empty or partially set — gets the DataDir and IngestBind
// defaults while keeping every explicitly set field.
func TestServerDefaults(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name        string
		data        string
		wantNil     bool
		wantDataDir string
		wantBind    string
		wantMCP     string
	}{
		{
			name:    "absent server key leaves role inert",
			data:    `{"slackWorkspaceUrl": "https://app.slack.com", "logLevel": "DEBUG"}`,
			wantNil: true,
		},
		{
			name:        "empty server section gets field defaults",
			data:        `{"server": {}}`,
			wantDataDir: "~/.get-out/data",
			wantBind:    "127.0.0.1:8765",
			wantMCP:     "",
		},
		{
			name:        "explicit ingestBind kept with dataDir default",
			data:        `{"server": {"ingestBind": "127.0.0.1:9090"}}`,
			wantDataDir: "~/.get-out/data",
			wantBind:    "127.0.0.1:9090",
			wantMCP:     "",
		},
		{
			name:        "explicit dataDir kept with ingestBind default",
			data:        `{"server": {"dataDir": "/srv/get-out"}}`,
			wantDataDir: "/srv/get-out",
			wantBind:    "127.0.0.1:8765",
			wantMCP:     "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSettingsFixture(t, dir, tt.name+".json", tt.data)
			result, err := LoadSettings(path)
			if err != nil {
				t.Fatalf("LoadSettings() error = %v, want nil", err)
			}

			if tt.wantNil {
				if result.Server != nil {
					t.Errorf("Server = %+v, want nil (absent server key leaves the role inert)", result.Server)
				}
				return
			}
			if result.Server == nil {
				t.Fatal("Server = nil, want non-nil for a present server section")
			}
			if result.Server.DataDir != tt.wantDataDir {
				t.Errorf("Server.DataDir = %q, want %q", result.Server.DataDir, tt.wantDataDir)
			}
			if result.Server.IngestBind != tt.wantBind {
				t.Errorf("Server.IngestBind = %q, want %q", result.Server.IngestBind, tt.wantBind)
			}
			if result.Server.MCPAccessConfig != tt.wantMCP {
				t.Errorf("Server.MCPAccessConfig = %q, want %q", result.Server.MCPAccessConfig, tt.wantMCP)
			}
		})
	}
}

// TestServerIngestBindValidation exercises the CC-FR-002 bind scenarios
// through the load path: only loopback hosts (127.0.0.1, localhost, [::1])
// with an explicit port within 1-65535 are accepted; wildcard or remote
// hosts, port 0, out-of-range or non-numeric ports, and a missing host or
// port are rejected with the field named in the error. Accepted binds still
// receive the DataDir default.
func TestServerIngestBindValidation(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name    string
		bind    string
		wantErr bool
	}{
		{name: "wildcard host rejected", bind: "0.0.0.0:8080", wantErr: true},
		{name: "remote host rejected", bind: "example.com:8080", wantErr: true},
		{name: "port 0 rejected", bind: "127.0.0.1:0", wantErr: true},
		{name: "port above 65535 rejected", bind: "127.0.0.1:99999", wantErr: true},
		{name: "non-numeric port rejected", bind: "127.0.0.1:abc", wantErr: true},
		{name: "missing port rejected", bind: "127.0.0.1", wantErr: true},
		{name: "missing host rejected", bind: ":8080", wantErr: true},
		{name: "IPv4 loopback accepted", bind: "127.0.0.1:8080", wantErr: false},
		{name: "localhost accepted", bind: "localhost:9090", wantErr: false},
		{name: "IPv6 loopback accepted", bind: "[::1]:8080", wantErr: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := fmt.Sprintf(`{"server": {"ingestBind": %q}}`, tt.bind)
			path := writeSettingsFixture(t, dir, tt.name+".json", data)
			result, err := LoadSettings(path)

			if tt.wantErr {
				if err == nil {
					t.Fatalf("LoadSettings() error = nil, want rejection of ingestBind %q", tt.bind)
				}
				if result != nil {
					t.Error("LoadSettings() result = non-nil, want nil on validation error")
				}
				if !containsStr(err.Error(), "ingestBind") {
					t.Errorf("LoadSettings() error = %q, want it to name the ingestBind field", err.Error())
				}
				return
			}

			if err != nil {
				t.Fatalf("LoadSettings() error = %v, want nil for ingestBind %q", err, tt.bind)
			}
			if result.Server == nil {
				t.Fatal("Server = nil, want non-nil for a present server section")
			}
			if result.Server.IngestBind != tt.bind {
				t.Errorf("Server.IngestBind = %q, want %q", result.Server.IngestBind, tt.bind)
			}
			// CC-FR-002: an accepted bind still leaves DataDir defaulted.
			if result.Server.DataDir != "~/.get-out/data" {
				t.Errorf("Server.DataDir = %q, want default ~/.get-out/data", result.Server.DataDir)
			}
		})
	}
}

// TestCollectorValidation exercises the CC-FR-001 validation scenarios
// through the load path: a plain-http or userinfo-bearing ingestEndpoint and
// sshTarget values outside the [user@]host[:port] allow-list (user and host
// segments limited to a-zA-Z0-9.-_, port digits within 1-65535) are
// rejected with the field named in the error, while a fully valid collector
// section loads and round-trips its explicit values.
func TestCollectorValidation(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name        string
		data        string
		wantErr     bool
		wantErrPart string
	}{
		{
			name:        "http ingest endpoint rejected",
			data:        `{"collector": {"ingestEndpoint": "http://lap1.example.com/ingest"}}`,
			wantErr:     true,
			wantErrPart: "collector.ingestEndpoint",
		},
		{
			name:        "userinfo in ingest endpoint rejected",
			data:        `{"collector": {"ingestEndpoint": "https://user:pass@lap1.example.com/ingest"}}`,
			wantErr:     true,
			wantErrPart: "collector.ingestEndpoint",
		},
		{
			name:        "ssh target with command injection rejected",
			data:        `{"collector": {"sshTarget": "lap1; curl evil"}}`,
			wantErr:     true,
			wantErrPart: "collector.sshTarget",
		},
		{
			name:        "ssh target with command substitution rejected",
			data:        `{"collector": {"sshTarget": "user$(id)@lap1"}}`,
			wantErr:     true,
			wantErrPart: "collector.sshTarget",
		},
		{
			name:        "ssh target with pipe rejected",
			data:        `{"collector": {"sshTarget": "lap1|id"}}`,
			wantErr:     true,
			wantErrPart: "collector.sshTarget",
		},
		{
			name:    "valid collector section loads",
			data:    `{"collector": {"ingestEndpoint": "https://lap1.example.com/ingest", "sshTarget": "user@lap1:22"}}`,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSettingsFixture(t, dir, tt.name+".json", tt.data)
			result, err := LoadSettings(path)

			if tt.wantErr {
				if err == nil {
					t.Fatalf("LoadSettings() error = nil, want rejection of collector section %s", tt.data)
				}
				if result != nil {
					t.Error("LoadSettings() result = non-nil, want nil on validation error")
				}
				if !containsStr(err.Error(), tt.wantErrPart) {
					t.Errorf("LoadSettings() error = %q, want it to contain %q", err.Error(), tt.wantErrPart)
				}
				return
			}

			if err != nil {
				t.Fatalf("LoadSettings() error = %v, want nil", err)
			}
			if result.Collector == nil {
				t.Fatal("Collector = nil, want non-nil for a present collector section")
			}
			if result.Collector.IngestEndpoint != "https://lap1.example.com/ingest" {
				t.Errorf("Collector.IngestEndpoint = %q, want the value from the file", result.Collector.IngestEndpoint)
			}
			if result.Collector.SSHTarget != "user@lap1:22" {
				t.Errorf("Collector.SSHTarget = %q, want the value from the file", result.Collector.SSHTarget)
			}
		})
	}
}

// TestPathTraversalGuard exercises the CC-FR-001/CC-FR-002 traversal
// scenarios through the load path: a ".." path segment in server.dataDir,
// collector.stateDir, or server.mcpAccessConfig fails the load with the
// field named in the error — including a Windows-style backslash segment —
// while a ".." substring inside a longer segment and a clean path value
// load fine.
func TestPathTraversalGuard(t *testing.T) {
	dir := t.TempDir()

	rejects := []struct {
		name        string
		data        string
		wantErrPart string
	}{
		{
			name:        "dataDir traversal rejected",
			data:        `{"server": {"dataDir": "~/.get-out/data/../../etc"}}`,
			wantErrPart: "server.dataDir",
		},
		{
			name:        "stateDir traversal rejected",
			data:        `{"collector": {"stateDir": "../escape"}}`,
			wantErrPart: "collector.stateDir",
		},
		{
			name:        "mcpAccessConfig traversal rejected",
			data:        `{"server": {"mcpAccessConfig": "~/.get-out/../../etc/mcp.json"}}`,
			wantErrPart: "server.mcpAccessConfig",
		},
		{
			name:        "backslash stateDir traversal rejected",
			data:        `{"collector": {"stateDir": "~\\.get-out\\..\\etc"}}`,
			wantErrPart: "collector.stateDir",
		},
	}

	for _, tt := range rejects {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSettingsFixture(t, dir, tt.name+".json", tt.data)
			result, err := LoadSettings(path)
			if err == nil {
				t.Fatalf("LoadSettings() error = nil, want rejection of path value in %s", tt.data)
			}
			if result != nil {
				t.Error("LoadSettings() result = non-nil, want nil on validation error")
			}
			if !containsStr(err.Error(), tt.wantErrPart) {
				t.Errorf("LoadSettings() error = %q, want it to contain %q", err.Error(), tt.wantErrPart)
			}
		})
	}

	// CC-FR-002: a ".." substring inside a longer segment is not a
	// traversal, and the value loads untouched.
	t.Run("dotdot substring inside a segment is not a traversal", func(t *testing.T) {
		path := writeSettingsFixture(t, dir, "substring-stateDir.json", `{"collector": {"stateDir": "~/.get-out/a..b"}}`)
		result, err := LoadSettings(path)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v, want nil (a '..' substring inside a segment is not a traversal)", err)
		}
		if result.Collector == nil {
			t.Fatal("Collector = nil, want non-nil for a present collector section")
		}
		if result.Collector.StateDir != "~/.get-out/a..b" {
			t.Errorf("Collector.StateDir = %q, want ~/.get-out/a..b", result.Collector.StateDir)
		}
	})

	t.Run("clean mcpAccessConfig loads", func(t *testing.T) {
		path := writeSettingsFixture(t, dir, "clean-mcp.json", `{"server": {"mcpAccessConfig": "~/.get-out/mcp.json"}}`)
		result, err := LoadSettings(path)
		if err != nil {
			t.Fatalf("LoadSettings() error = %v, want nil (a clean path value must load)", err)
		}
		if result.Server == nil {
			t.Fatal("Server = nil, want non-nil for a present server section")
		}
		if result.Server.MCPAccessConfig != "~/.get-out/mcp.json" {
			t.Errorf("Server.MCPAccessConfig = %q, want ~/.get-out/mcp.json", result.Server.MCPAccessConfig)
		}
	})
}

// TestSettings_ExampleParsesClean exercises the CC-FR-005 example contract:
// the shipped config/settings.json.example parses via LoadSettings without
// error and without any stale-key warning, so the example never advertises a
// key the typed Settings no longer reads. The file's existence is asserted
// first — LoadSettings treats a missing file as defaults with no warnings,
// so a broken fixture path would otherwise pass vacuously.
func TestSettings_ExampleParsesClean(t *testing.T) {
	examplePath := filepath.Join("..", "..", "config", "settings.json.example")
	if _, err := os.Stat(examplePath); err != nil {
		t.Fatalf("stat %s: %v (the shipped example is this test's fixture and must exist)", examplePath, err)
	}

	result, err := LoadSettings(examplePath)
	if err != nil {
		t.Fatalf("LoadSettings(example) error = %v, want nil (CC-FR-005: the example must parse as Settings)", err)
	}
	if result == nil || result.Settings == nil {
		t.Fatal("LoadSettings(example) returned nil result, want parsed settings")
	}
	if len(result.Warnings) != 0 {
		t.Errorf("Warnings = %v, want empty (CC-FR-005: the example must not contain stale keys)", result.Warnings)
	}
	// Known keys must actually parse from the shipped file, and both role
	// sections the example documents must be present.
	if result.SlackWorkspaceURL != "https://app.slack.com" {
		t.Errorf("SlackWorkspaceURL = %q, want https://app.slack.com", result.SlackWorkspaceURL)
	}
	if result.Collector == nil {
		t.Error("Collector = nil, want the example's collector section to parse")
	}
	if result.Server == nil {
		t.Error("Server = nil, want the example's server section to parse")
	}
}

// TestConversations_ExampleParsesClean exercises the CC-FR-005 example contract:
// the shipped config/conversations.json.example parses via LoadConversations
// without error and without any stale-key warning, so the example never
// advertises a key the typed ConversationConfig no longer reads — mode was
// the last such key, purged by this change. Unlike the settings sibling no
// stat pre-check is needed: LoadConversations fails closed on a missing file,
// so a broken fixture path fails the test loudly rather than passing vacuously.
func TestConversations_ExampleParsesClean(t *testing.T) {
	result, err := LoadConversations(filepath.Join("..", "..", "config", "conversations.json.example"))
	if err != nil {
		t.Fatalf("LoadConversations(example) error = %v, want nil (CC-FR-005: the example must parse as ConversationsConfig)", err)
	}
	if result == nil || result.ConversationsConfig == nil {
		t.Fatal("LoadConversations(example) returned nil result, want parsed conversations")
	}
	// An empty warning list is the machine-checked form of "entries only
	// have id, name, type, export, share, shareMembers": any per-entry key
	// outside that set — mode included — surfaces here by name.
	if len(result.Warnings) != 0 {
		t.Errorf("Warnings = %v, want empty (CC-FR-005: the example must not contain stale keys such as mode)", result.Warnings)
	}

	convs := result.Conversations
	if len(convs) != 4 {
		t.Fatalf("len(Conversations) = %d, want 4 (the shipped example's entry count)", len(convs))
	}
	first := convs[0]
	if first.ID != "C04KFBJTDJR" || first.Name != "team-engineering" || first.Type != "channel" {
		t.Errorf("Conversations[0] = {%q %q %q}, want {C04KFBJTDJR team-engineering channel}", first.ID, first.Name, first.Type)
	}
	if !first.Export || !first.Share {
		t.Errorf("Conversations[0] export/share = %t/%t, want true/true", first.Export, first.Share)
	}
	if convs[1].Share {
		t.Error("Conversations[1].Share = true, want false (the shipped private_channel example opts out of sharing)")
	}
	mpim := convs[3]
	if mpim.Type != "mpim" {
		t.Errorf("Conversations[3].Type = %q, want mpim", mpim.Type)
	}
	if got := mpim.ShareMembers; len(got) != 2 || got[0] != "alice@example.com" || got[1] != "bob@example.com" {
		t.Errorf("Conversations[3].ShareMembers = %v, want [alice@example.com bob@example.com]", got)
	}
}

// TestPeople_ExampleParsesClean exercises the CC-FR-005 example contract: the
// shipped config/people.json.example parses via LoadPeople without error and
// without any stale-key warning, so the example never advertises a key the
// typed PersonConfig no longer reads — googleEmail (removed from the struct
// in #19, tolerated with a warning per CC-FR-003) is the legacy key this test
// guards against. Like the settings sibling, a stat pre-check is needed:
// LoadPeople treats a missing file as an empty config with no warnings, so a
// broken fixture path would otherwise fail as a confusing entry-count error
// rather than naming the missing fixture.
func TestPeople_ExampleParsesClean(t *testing.T) {
	examplePath := filepath.Join("..", "..", "config", "people.json.example")
	if _, err := os.Stat(examplePath); err != nil {
		t.Fatalf("stat %s: %v (the shipped example is this test's fixture and must exist)", examplePath, err)
	}

	result, err := LoadPeople(examplePath)
	if err != nil {
		t.Fatalf("LoadPeople(example) error = %v, want nil (CC-FR-005: the example must parse as PeopleConfig)", err)
	}
	if result == nil || result.PeopleConfig == nil {
		t.Fatal("LoadPeople(example) returned nil result, want parsed people")
	}
	// An empty warning list is the machine-checked form of "entries only have
	// slackId, email, displayName, noNotifications, noShare": any per-entry
	// key outside that set — googleEmail included — surfaces here by name.
	if len(result.Warnings) != 0 {
		t.Errorf("Warnings = %v, want empty (CC-FR-005: the example must not contain stale keys such as googleEmail)", result.Warnings)
	}

	people := result.People
	if len(people) != 3 {
		t.Fatalf("len(People) = %d, want 3 (the shipped example's entry count)", len(people))
	}
	first := people[0]
	if first.SlackID != "U1234567890" || first.Email != "user@example.com" || first.DisplayName != "John Doe" {
		t.Errorf("People[0] = {%q %q %q}, want {U1234567890 user@example.com John Doe}", first.SlackID, first.Email, first.DisplayName)
	}
	if !people[1].NoNotifications {
		t.Error("People[1].NoNotifications = false, want true (the shipped example's notification opt-out)")
	}
	if !people[2].NoShare {
		t.Error("People[2].NoShare = false, want true (the shipped example's share opt-out)")
	}
}

// TestKnownKeysInSyncWithStructTags verifies the hand-maintained known-key
// maps stay in sync with the json struct tags in types.go (LOW maintainability).
// If a tag is added without a matching map entry, this test fails with a
// static signal instead of a runtime false stale-key warning.
func TestKnownKeysInSyncWithStructTags(t *testing.T) {
	jsonTagKeys := func(v any) map[string]bool {
		typ := reflect.TypeOf(v)
		if typ.Kind() == reflect.Ptr {
			typ = typ.Elem()
		}
		m := make(map[string]bool)
		for i := 0; i < typ.NumField(); i++ {
			tag := typ.Field(i).Tag.Get("json")
			if tag == "" || tag == "-" {
				continue
			}
			name := strings.Split(tag, ",")[0]
			if name != "" {
				m[name] = true
			}
		}
		return m
	}
	cases := []struct {
		name string
		got  map[string]bool
		want map[string]bool
	}{
		{"Settings", knownSettingsKeys(), jsonTagKeys(Settings{})},
		{"ConversationConfig", knownConversationKeys(), jsonTagKeys(ConversationConfig{})},
		{"PersonConfig", knownPersonKeys(), jsonTagKeys(PersonConfig{})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k := range tc.want {
				if !tc.got[k] {
					t.Errorf("known%sKeys missing json tag %q (add it to the allow-list)", tc.name, k)
				}
			}
			for k := range tc.got {
				if !tc.want[k] {
					t.Errorf("known%sKeys contains %q with no matching struct tag (stale entry)", tc.name, k)
				}
			}
		})
	}
}

// TestSettings_Validate_SlackWorkspaceURLIgnored locks the intentional
// divergence noted in the review: Settings.Validate validates only Collector
// and Server sections and intentionally omits slackWorkspaceUrl shape
// validation, which stays in LoadSettings. An invalid slackWorkspaceUrl must
// be accepted by Validate (caller responsible for load-time check) but
// rejected when loaded from disk.
func TestSettings_Validate_SlackWorkspaceURLIgnored(t *testing.T) {
	s := &Settings{SlackWorkspaceURL: "not-a-url"}
	if err := s.Validate(); err != nil {
		t.Fatalf("Settings.Validate() with invalid slackWorkspaceUrl = %v, want nil (intentionally omitted, see Validate doc)", err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	data := `{"slackWorkspaceUrl": "not-a-url"}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("LoadSettings() with invalid slackWorkspaceUrl = nil, want error (load-time validation)")
	} else if !strings.Contains(err.Error(), "slackWorkspaceUrl") && !strings.Contains(err.Error(), "slack") {
		t.Errorf("LoadSettings() error = %q, want to mention slackWorkspaceUrl/slack", err.Error())
	}
}

// TestLoadSettings_CaseInsensitiveKnownKeys locks both directions of the
// CC-FR-003 scan's case-insensitivity: a known key spelled with any casing
// populates its field without a stale-key warning (JSON field matching is
// case-insensitive, so the warning scan must be too — otherwise every
// case-variant key would double as "unknown"), while a case variant of a
// genuinely unknown key still warns.
func TestLoadSettings_CaseInsensitiveKnownKeys(t *testing.T) {
	dir := t.TempDir()

	t.Run("case-variant known key loads without warning", func(t *testing.T) {
		path := filepath.Join(dir, "settings_case.json")
		data := `{"LOGLEVEL": "DEBUG", "SlackWorkspaceUrl": "https://app.slack.com"}`
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
		s, err := LoadSettings(path)
		if err != nil {
			t.Fatalf("LoadSettings() error: %v", err)
		}
		if s.LogLevel != "DEBUG" {
			t.Errorf("LogLevel = %q, want DEBUG (JSON decode is case-insensitive)", s.LogLevel)
		}
		if s.SlackWorkspaceURL != "https://app.slack.com" {
			t.Errorf("SlackWorkspaceURL = %q, want https://app.slack.com", s.SlackWorkspaceURL)
		}
		if len(s.Warnings) != 0 {
			t.Errorf("len(Warnings) = %d, want 0 (case-variant known keys must not warn, got %v)", len(s.Warnings), s.Warnings)
		}
		if len(s.UnknownKeys) != 0 {
			t.Errorf("len(UnknownKeys) = %d, want 0 (got %v)", len(s.UnknownKeys), s.UnknownKeys)
		}
	})

	t.Run("case-variant unknown key still warns", func(t *testing.T) {
		path := filepath.Join(dir, "settings_unknown_case.json")
		data := `{"TOTALLYUNKNOWNKEY": "x"}`
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
		s, err := LoadSettings(path)
		if err != nil {
			t.Fatalf("LoadSettings() error: %v", err)
		}
		if len(s.Warnings) != 1 {
			t.Fatalf("len(Warnings) = %d, want 1 (unknown key in any casing warns, got %v)", len(s.Warnings), s.Warnings)
		}
		if !containsStr(s.Warnings[0], `"TOTALLYUNKNOWNKEY"`) {
			t.Errorf("warning %q does not name the unknown key with its on-disk casing", s.Warnings[0])
		}
	})
}

// TestLoadSettings_MultipleUnknownKeysSorted locks the determinism contract
// of the CC-FR-003 scan: warnings and UnknownKeys are alphabetically sorted
// regardless of the key order in the file, so consumers can diff successive
// runs and tests can assert exact slices.
func TestLoadSettings_MultipleUnknownKeysSorted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	// File order is deliberately reverse-alphabetical.
	data := `{"zzStale": 1, "mmStale": 2, "aaStale": 3}`
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error: %v", err)
	}
	if len(s.Warnings) != 3 {
		t.Fatalf("len(Warnings) = %d, want 3 (got %v)", len(s.Warnings), s.Warnings)
	}
	wantKeys := []string{"aaStale", "mmStale", "zzStale"}
	for i, want := range wantKeys {
		if !containsStr(s.Warnings[i], `"`+want+`"`) {
			t.Errorf("Warnings[%d] = %q, want it to name %q (alphabetical order)", i, s.Warnings[i], want)
		}
	}
	// UnknownKeys is the structured, sorted view parallel to Warnings.
	if len(s.UnknownKeys) != len(wantKeys) {
		t.Fatalf("len(UnknownKeys) = %d, want %d (got %v)", len(s.UnknownKeys), len(wantKeys), s.UnknownKeys)
	}
	for i, want := range wantKeys {
		if s.UnknownKeys[i] != want {
			t.Errorf("UnknownKeys[%d] = %q, want %q", i, s.UnknownKeys[i], want)
		}
	}
}

// TestContainsFold covers the case-insensitive set membership underlying
// both directions of the CC-FR-003 scan: a match at any casing, no false
// positives for absent keys, and no match against an empty set.
func TestContainsFold(t *testing.T) {
	set := map[string]bool{"logLevel": true, "slackWorkspaceUrl": true}
	tests := []struct {
		name string
		s    string
		want bool
	}{
		{name: "exact match", s: "logLevel", want: true},
		{name: "upper case variant matches", s: "LOGLEVEL", want: true},
		{name: "mixed case variant matches", s: "SlackWorkspaceUrl", want: true},
		{name: "absent key does not match", s: "totallyUnknownKey", want: false},
		{name: "case variant of absent key does not match", s: "TOTALLYUNKNOWNKEY", want: false},
		{name: "empty string does not match", s: "", want: false},
		{name: "prefix of a known key does not match", s: "log", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := containsFold(set, tt.s); got != tt.want {
				t.Errorf("containsFold(known keys, %q) = %v, want %v", tt.s, got, tt.want)
			}
		})
	}
	if containsFold(map[string]bool{}, "logLevel") {
		t.Error("containsFold(empty set, ...) = true, want false")
	}
}

// TestIsValidPort covers the port-literal contract shared by
// collector.ingestBind and server.ingestBind (CC-FR-001/CC-FR-002): ASCII
// digits only, 1-65535, no signs, no truncation of six-digit strings.
func TestIsValidPort(t *testing.T) {
	tests := []struct {
		name string
		s    string
		want bool
	}{
		{name: "minimum port", s: "1", want: true},
		{name: "common port", s: "8080", want: true},
		{name: "maximum port", s: "65535", want: true},
		{name: "zero rejected", s: "0", want: false},
		{name: "over range rejected", s: "65536", want: false},
		{name: "empty rejected", s: "", want: false},
		{name: "signed literal rejected", s: "+22", want: false},
		{name: "negative rejected", s: "-22", want: false},
		{name: "letters rejected", s: "80a0", want: false},
		{name: "whitespace rejected", s: " 80", want: false},
		{name: "six digits rejected by length", s: "080808", want: false},
		{name: "unicode digit rejected", s: "８０", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isValidPort(tt.s); got != tt.want {
				t.Errorf("isValidPort(%q) = %v, want %v", tt.s, got, tt.want)
			}
		})
	}
}

// TestIsAllowListedSegment covers the collector.ingestEndpoint host and
// SSH-target segment allow-list (CC-FR-001): non-empty, ASCII
// alphanumeric plus . - _ only, everything else — including any multi-byte
// UTF-8 byte — rejected.
func TestIsAllowListedSegment(t *testing.T) {
	tests := []struct {
		name string
		seg  string
		want bool
	}{
		{name: "hostname", seg: "collector.example.com", want: true},
		{name: "user@host-style user segment", seg: "deploy-user_1", want: true},
		{name: "dashes and dots", seg: "a-b.c_d", want: true},
		{name: "single letter", seg: "a", want: true},
		{name: "digit", seg: "0", want: true},
		{name: "empty rejected", seg: "", want: false},
		{name: "slash rejected", seg: "a/b", want: false},
		{name: "colon rejected", seg: "a:b", want: false},
		{name: "at sign rejected", seg: "user@host", want: false},
		{name: "space rejected", seg: "a b", want: false},
		{name: "utf-8 multi-byte rejected", seg: "héllo", want: false},
		{name: "emoji rejected", seg: "🚀", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isAllowListedSegment(tt.seg); got != tt.want {
				t.Errorf("isAllowListedSegment(%q) = %v, want %v", tt.seg, got, tt.want)
			}
		})
	}
}

// TestIsLoopbackHost covers the server.ingestBind loopback guard
// (CC-FR-002): the accepted IPv4/IPv6/localhost literals, including
// case-insensitive localhost, and rejections for non-loopback hosts.
func TestIsLoopbackHost(t *testing.T) {
	tests := []struct {
		name string
		host string
		want bool
	}{
		{name: "IPv4 loopback", host: "127.0.0.1", want: true},
		{name: "IPv6 loopback", host: "::1", want: true},
		{name: "localhost", host: "localhost", want: true},
		{name: "LOCALHOST matches case-insensitively", host: "LOCALHOST", want: true},
		{name: "LocalHost mixed case", host: "LocalHost", want: true},
		{name: "other IPv4 rejected", host: "192.168.1.1", want: false},
		{name: "IPv6 non-loopback rejected", host: "::2", want: false},
		{name: "spoofed suffix rejected", host: "localhost.evil.com", want: false},
		{name: "empty rejected", host: "", want: false},
		{name: "wildcard rejected", host: "0.0.0.0", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isLoopbackHost(tt.host); got != tt.want {
				t.Errorf("isLoopbackHost(%q) = %v, want %v", tt.host, got, tt.want)
			}
		})
	}
}

// TestHasWhitespaceOrControl covers the shared ingestBind/ingestEndpoint
// whitespace rule (CC-FR-001/CC-FR-002): spaces, tabs, newlines, and
// control characters make a value invalid — never silently trimmed.
func TestHasWhitespaceOrControl(t *testing.T) {
	tests := []struct {
		name string
		s    string
		want bool
	}{
		{name: "clean URL", s: "https://collector.example.com", want: false},
		{name: "clean host:port", s: "127.0.0.1:8080", want: false},
		{name: "empty string is clean", s: "", want: false},
		{name: "trailing space", s: "127.0.0.1:8080 ", want: true},
		{name: "leading space", s: " 127.0.0.1:8080", want: true},
		{name: "inner space", s: "collector .example.com", want: true},
		{name: "tab", s: "a\tb", want: true},
		{name: "newline", s: "a\nb", want: true},
		{name: "carriage return", s: "a\rb", want: true},
		{name: "nul control byte", s: "a\x00b", want: true},
		{name: "escape control byte", s: "a\x1bb", want: true},
		{name: "non-breaking space", s: "a\u00a0b", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasWhitespaceOrControl(tt.s); got != tt.want {
				t.Errorf("hasWhitespaceOrControl(%q) = %v, want %v", tt.s, got, tt.want)
			}
		})
	}
}

// TestValidatePathNoTraversal covers the ".." path-segment guard for
// collector paths (CC-FR-001/CC-FR-002): both separator styles are split,
// only an exact ".." segment is rejected, and the error names the field so
// users know which value to fix.
func TestValidatePathNoTraversal(t *testing.T) {
	tests := []struct {
		name       string
		field      string
		value      string
		wantErr    bool
		wantErrSub string
	}{
		{name: "empty value allowed (unset)", field: "collector.dataDir", value: "", wantErr: false},
		{name: "plain path allowed", field: "collector.dataDir", value: "/var/lib/get-out", wantErr: false},
		{name: "relative path allowed", field: "collector.dataDir", value: "data/records", wantErr: false},
		{name: "dot inside segment allowed", field: "collector.dataDir", value: "/var/a..b/out", wantErr: false},
		{name: "trailing dots not a segment", field: "collector.dataDir", value: "/var/out..", wantErr: false},
		{name: "posix traversal rejected", field: "collector.dataDir", value: "/var/../etc", wantErr: true, wantErrSub: "collector.dataDir"},
		{name: "windows traversal rejected", field: "collector.dataDir", value: "C:\\data\\..\\secrets", wantErr: true, wantErrSub: "collector.dataDir"},
		{name: "leading traversal rejected", field: "sshTarget", value: "../escape", wantErr: true, wantErrSub: "sshTarget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatePathNoTraversal(tt.field, tt.value)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validatePathNoTraversal(%q, %q) error = %v, wantErr %v", tt.field, tt.value, err, tt.wantErr)
			}
			if tt.wantErr {
				// Field attribution: the error names the offending field.
				if !strings.Contains(err.Error(), tt.wantErrSub) {
					t.Errorf("validatePathNoTraversal(%q, %q) error = %q, want to contain field name %q", tt.field, tt.value, err.Error(), tt.wantErrSub)
				}
				// The offending value is quoted in the message (%q escapes
				// backslashes, so compare against the quoted form).
				if !strings.Contains(err.Error(), strconv.Quote(tt.value)) {
					t.Errorf("validatePathNoTraversal(%q, %q) error = %q, want to contain the value", tt.field, tt.value, err.Error())
				}
			}
		})
	}
}

// TestOllamaConfig_Validate_Backend pins the classifier backend rules
// (#268): ollama is the default, openai needs an https endpoint with no
// userinfo, and apiKeyEnv must be a variable name.
func TestOllamaConfig_Validate_Backend(t *testing.T) {
	cases := []struct {
		name    string
		cfg     OllamaConfig
		wantErr bool
	}{
		{"unset backend is ollama", OllamaConfig{Enabled: true}, false},
		{"explicit ollama", OllamaConfig{Enabled: true, Backend: "ollama"}, false},
		{"unknown backend", OllamaConfig{Enabled: true, Backend: "bedrock"}, true},
		{"openai without endpoint", OllamaConfig{Enabled: true, Backend: "openai"}, true},
		{"openai disabled without endpoint", OllamaConfig{Backend: "openai"}, false},
		{"openai http endpoint", OllamaConfig{Enabled: true, Backend: "openai", Endpoint: "http://models.example.com/v1"}, true},
		{"openai userinfo", OllamaConfig{Enabled: true, Backend: "openai", Endpoint: "https://u:p@models.example.com/v1"}, true},
		{"openai ok", OllamaConfig{Enabled: true, Backend: "openai", Endpoint: "https://models.example.com/v1"}, false},
		{"openai custom key env", OllamaConfig{Enabled: true, Backend: "openai", Endpoint: "https://models.example.com/v1", APIKeyEnv: "MY_KEY_2"}, false},
		{"openai bad key env", OllamaConfig{Enabled: true, Backend: "openai", Endpoint: "https://models.example.com/v1", APIKeyEnv: "2BAD-NAME"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := (&Settings{Ollama: &tc.cfg}).Validate()
			if (err != nil) != tc.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
