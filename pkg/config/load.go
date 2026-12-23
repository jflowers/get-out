package config

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// LoadResult is the Go pack AP-001 result shape for LoadSettings: the parsed
// settings plus the stale-key warnings collected by the lenient unknown-key
// scan (CC-FR-003). Warnings are data, never a stderr side effect, so
// callers such as tests and doctor can assert or surface them
// deterministically. On success the embedded Settings is non-nil; on error
// the result is nil.
type LoadResult struct {
	*Settings

	// Warnings carries one stale-key warning per unknown settings.json key,
	// sorted alphabetically. It is empty when the file contains only known
	// keys or when the file does not exist.
	Warnings []string

	// UnknownKeys carries the raw unknown key names in sorted order, parallel
	// to Warnings. It is the structured view of the CC-FR-003 scan so callers
	// such as doctor can detect specific stale keys without string-matching
	// the rendered warning text.
	UnknownKeys []string
}

// ConversationsResult is the Go pack AP-001 result shape for
// LoadConversations: the parsed config plus stale-key warnings for unknown
// per-entry keys (CC-FR-003, EMR-FR-001). On success the embedded
// ConversationsConfig is non-nil; on error the result is nil.
type ConversationsResult struct {
	*ConversationsConfig

	// Warnings carries one stale-key warning per unknown conversations.json
	// entry key, ordered by entry index then key name.
	Warnings []string
}

// PeopleResult is the Go pack AP-001 result shape for LoadPeople: the parsed
// config plus stale-key warnings for unknown per-entry keys (CC-FR-003). On
// success the embedded PeopleConfig is non-nil; on error the result is nil.
type PeopleResult struct {
	*PeopleConfig

	// Warnings carries one stale-key warning per unknown people.json entry
	// key, ordered by entry index then key name.
	Warnings []string
}

// knownSettingsKeys returns the set of top-level settings.json keys the
// Settings struct understands. It MUST stay in sync with the json struct
// tags in types.go: a tag added there without a matching key here would make
// every valid file produce a false stale-key warning. The set is constructed
// fresh on each call and is never shared mutable state (CS-007).
func knownSettingsKeys() map[string]bool {
	return map[string]bool{
		"slackWorkspaceUrl": true,
		"logLevel":          true,
		"ollama":            true,
		"collector":         true,
		"server":            true,
		"build":             true,
		"embeddings":        true,
	}
}

// knownConversationKeys returns the set of per-entry conversations.json keys
// the ConversationConfig struct understands. It MUST stay in sync with the
// json struct tags in types.go.
func knownConversationKeys() map[string]bool {
	return map[string]bool{
		"id":           true,
		"name":         true,
		"type":         true,
		"export":       true,
		"share":        true,
		"shareMembers": true,
		"collectSince": true,
	}
}

// knownPersonKeys returns the set of per-entry people.json keys the
// PersonConfig struct understands. It MUST stay in sync with the json
// struct tags in types.go.
func knownPersonKeys() map[string]bool {
	return map[string]bool{
		"slackId":         true,
		"email":           true,
		"displayName":     true,
		"noNotifications": true,
		"noShare":         true,
	}
}

// collectUnknownKeys returns the keys present in rawMap but not in knownSet,
// sorted alphabetically so warning order is deterministic. A key that
// differs from a known key only in letter case counts as known:
// encoding/json matches struct fields case-insensitively, so such a key is
// read into the typed config and a "code never reads it" warning for it
// would be false.
func collectUnknownKeys(rawMap map[string]json.RawMessage, knownSet map[string]bool) []string {
	var unknown []string
	for key := range rawMap {
		if knownSet[key] || containsFold(knownSet, key) {
			continue
		}
		unknown = append(unknown, key)
	}
	sort.Strings(unknown)
	return unknown
}

// containsFold reports whether any key of set equals s case-insensitively.
func containsFold(set map[string]bool, s string) bool {
	for known := range set {
		if strings.EqualFold(known, s) {
			return true
		}
	}
	return false
}

// unknownEntryKeyWarnings returns one stale-key warning per unknown key on
// each raw entry, ordered by entry index then key name. fileName names the
// config file for the warning text; entry indices are zero-based positions
// in the file's entries array.
func unknownEntryKeyWarnings(fileName string, rawEntries []map[string]json.RawMessage, knownSet map[string]bool) []string {
	var warnings []string
	for i, entry := range rawEntries {
		for _, key := range collectUnknownKeys(entry, knownSet) {
			warnings = append(warnings, fmt.Sprintf(
				"unknown %s key %q at entry %d — code never reads it, SHOULD be removed",
				fileName, key, i))
		}
	}
	return warnings
}

// LoadSettings loads settings.json from the config directory, returning a
// LoadResult that carries the parsed settings and any stale-key warnings
// (CC-FR-003). It returns default settings with no warnings when the file
// does not exist. Unknown JSON keys never fail the load; each is reported in
// LoadResult.Warnings with its exact name. Hard errors — read failures,
// malformed JSON, and every load-time validation failure — return a nil
// result and a wrapped error.
func LoadSettings(path string) (*LoadResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// settings.json is optional, return defaults
			return &LoadResult{Settings: DefaultSettings()}, nil
		}
		return nil, fmt.Errorf("failed to read settings: %w", err)
	}

	// Stale-key scan (CC-FR-003): the bytes read once above are unmarshaled
	// into a raw key map to collect unknown keys and then into the typed
	// struct. A single read keeps the scan and the decode on identical bytes
	// (no TOCTOU divergence between the two views).
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse settings: %w", err)
	}
	unknownKeys := collectUnknownKeys(raw, knownSettingsKeys())
	var warnings []string
	for _, key := range unknownKeys {
		warnings = append(warnings, fmt.Sprintf(
			"unknown settings.json key %q — code never reads it, SHOULD be removed", key))
	}

	settings := DefaultSettings()
	if err := json.Unmarshal(data, settings); err != nil {
		return nil, fmt.Errorf("failed to parse settings: %w", err)
	}

	// Apply default for empty SlackWorkspaceURL (json:"omitempty" means
	// an explicit "" in the file clears the default set by DefaultSettings).
	if settings.SlackWorkspaceURL == "" {
		settings.SlackWorkspaceURL = "https://app.slack.com"
	}

	// Validate the Slack workspace URL
	if err := ValidateSlackURL(settings.SlackWorkspaceURL); err != nil {
		return nil, fmt.Errorf("invalid slackWorkspaceUrl in settings: %w", err)
	}

	// Apply defaults for the optional role sections (CC-FR-001/CC-FR-002),
	// the build section, and the embeddings section (data-model.md §3). An
	// absent section stays nil — inert — and is never defaulted or
	// validated.
	if settings.Collector != nil {
		settings.Collector.applyDefaults()
	}
	if settings.Server != nil {
		settings.Server.applyDefaults()
	}
	if settings.Build != nil {
		settings.Build.applyDefaults()
	}
	if settings.Embeddings != nil {
		settings.Embeddings.applyDefaults()
	}
	if err := settings.Validate(); err != nil {
		return nil, fmt.Errorf("invalid settings: %w", err)
	}

	return &LoadResult{Settings: settings, Warnings: warnings, UnknownKeys: unknownKeys}, nil
}

// LoadConversations loads and validates conversations.json from the given
// path, returning a ConversationsResult that carries the parsed config and
// any stale-key warnings (CC-FR-003, EMR-FR-001). Unknown per-entry keys
// never fail the load; each is reported in ConversationsResult.Warnings with
// its exact name and entry index.
// It returns a non-nil config on success with all conversation
// entries validated and defaults applied.
// It returns (nil, error) if the file cannot be read, the JSON is malformed,
// or any conversation entry fails validation. Errors are wrapped with context
// describing the failure stage (read, parse, or validation at a specific index).
// The file is read exactly once; the raw-key scan and the typed decode share
// the same bytes.
func LoadConversations(path string) (*ConversationsResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read conversations config: %w", err)
	}

	// Stale-key scan (CC-FR-003) over the same bytes: per-entry unknown keys
	// from removed config fields surface as warnings, never errors.
	var raw struct {
		Conversations []map[string]json.RawMessage `json:"conversations"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse conversations config: %w", err)
	}
	warnings := unknownEntryKeyWarnings("conversations.json", raw.Conversations, knownConversationKeys())

	var cfg ConversationsConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse conversations config: %w", err)
	}

	// Set defaults and validate
	for i := range cfg.Conversations {
		conv := &cfg.Conversations[i]

		// Default export to true if not specified
		// Note: Go's zero value for bool is false, so we can't distinguish
		// between explicitly set false and not set. The JSON should always include it.

		if err := validateConversationConfig(conv); err != nil {
			return nil, fmt.Errorf("invalid conversation config at index %d: %w", i, err)
		}
	}

	return &ConversationsResult{ConversationsConfig: &cfg, Warnings: warnings}, nil
}

// LoadPeople loads and validates people.json, returning a PeopleResult that
// carries the parsed config and any stale-key warnings (CC-FR-003).
// people.json is optional: a missing file returns an empty config with no
// warnings. Unknown per-entry keys never fail the load; each is reported in
// PeopleResult.Warnings with its exact name and entry index. It returns
// (nil, error) on read failures other than a missing file, on malformed
// JSON, and on entry validation failures. The file is read exactly once; the
// raw-key scan and the typed decode share the same bytes.
func LoadPeople(path string) (*PeopleResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		// people.json is optional
		if os.IsNotExist(err) {
			return &PeopleResult{PeopleConfig: &PeopleConfig{}}, nil
		}
		return nil, fmt.Errorf("failed to read people config: %w", err)
	}

	// Stale-key scan (CC-FR-003) over the same bytes: per-entry unknown keys
	// from removed config fields surface as warnings, never errors.
	var raw struct {
		People []map[string]json.RawMessage `json:"people"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse people config: %w", err)
	}
	warnings := unknownEntryKeyWarnings("people.json", raw.People, knownPersonKeys())

	var cfg PeopleConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse people config: %w", err)
	}

	for i := range cfg.People {
		person := &cfg.People[i]
		if err := validatePersonConfig(person); err != nil {
			return nil, fmt.Errorf("invalid person config at index %d: %w", i, err)
		}
	}

	return &PeopleResult{PeopleConfig: &cfg, Warnings: warnings}, nil
}
