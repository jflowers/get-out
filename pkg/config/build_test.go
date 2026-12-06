package config

import (
	"strings"
	"testing"
)

// Build-section tests for the build-trigger config surface: Settings.Build
// (absent section stays nil, present sections get defaults, explicit values
// survive), load-time validation of the duration fields, and the unknown-key
// tolerance path carrying a build section.

// TestLoadSettings_BuildSectionAbsent verifies the inert-section contract:
// a settings.json without a build key loads with Settings.Build nil, so the
// build and ingest commands run on their built-in defaults.
func TestLoadSettings_BuildSectionAbsent(t *testing.T) {
	dir := t.TempDir()
	path := writeSettingsFixture(t, dir, "settings.json",
		`{"slackWorkspaceUrl": "https://app.slack.com"}`)

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v, want nil (absent build key is inert)", err)
	}
	if s.Build != nil {
		t.Errorf("Build = %+v, want nil (absent build key leaves the section inert)", s.Build)
	}
}

// TestLoadSettings_BuildDefaults verifies the present-empty-section path:
// `{"build":{}}` loads with the documented defaults applied.
func TestLoadSettings_BuildDefaults(t *testing.T) {
	dir := t.TempDir()
	path := writeSettingsFixture(t, dir, "settings.json",
		`{"slackWorkspaceUrl": "https://app.slack.com", "build": {}}`)

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v, want nil (an empty build section is valid)", err)
	}
	if s.Build == nil {
		t.Fatal("Build = nil, want non-nil for a present build section")
	}
	if s.Build.DebounceInterval != "30s" {
		t.Errorf("Build.DebounceInterval = %q, want default %q", s.Build.DebounceInterval, DefaultBuildDebounceInterval)
	}
	if s.Build.LockTimeout != "5s" {
		t.Errorf("Build.LockTimeout = %q, want default %q", s.Build.LockTimeout, DefaultBuildLockTimeout)
	}
}

// TestLoadSettings_BuildExplicitValuesPreserved verifies that explicitly
// set build fields survive the load with defaults filling only the unset
// one.
func TestLoadSettings_BuildExplicitValuesPreserved(t *testing.T) {
	dir := t.TempDir()
	path := writeSettingsFixture(t, dir, "settings.json",
		`{"build": {"debounceInterval": "45s", "lockTimeout": "250ms"}}`)

	s, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v", err)
	}
	if s.Build == nil {
		t.Fatal("Build = nil, want non-nil for a present build section")
	}
	if s.Build.DebounceInterval != "45s" {
		t.Errorf("Build.DebounceInterval = %q, want the value from the file", s.Build.DebounceInterval)
	}
	if s.Build.LockTimeout != "250ms" {
		t.Errorf("Build.LockTimeout = %q, want the value from the file", s.Build.LockTimeout)
	}
}

// TestLoadSettings_InvalidBuildSections proves the hard-error contract runs
// inside the load path after defaults are applied: an unparseable or
// non-positive duration fails LoadSettings naming the field and the value.
func TestLoadSettings_InvalidBuildSections(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name    string
		data    string
		wantErr []string
	}{
		{
			name:    "unparseable debounceInterval",
			data:    `{"build": {"debounceInterval": "abc"}}`,
			wantErr: []string{"debounceInterval", `"abc"`},
		},
		{
			name:    "zero debounceInterval",
			data:    `{"build": {"debounceInterval": "0s"}}`,
			wantErr: []string{"debounceInterval", `"0s"`, "must be positive"},
		},
		{
			name:    "negative debounceInterval",
			data:    `{"build": {"debounceInterval": "-1s"}}`,
			wantErr: []string{"debounceInterval", `"-1s"`, "must be positive"},
		},
		{
			name:    "unparseable lockTimeout",
			data:    `{"build": {"lockTimeout": "abc"}}`,
			wantErr: []string{"lockTimeout", `"abc"`},
		},
		{
			name:    "zero lockTimeout",
			data:    `{"build": {"lockTimeout": "0s"}}`,
			wantErr: []string{"lockTimeout", `"0s"`, "must be positive"},
		},
		{
			name:    "negative lockTimeout",
			data:    `{"build": {"lockTimeout": "-1s"}}`,
			wantErr: []string{"lockTimeout", `"-1s"`, "must be positive"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSettingsFixture(t, dir, tt.name+".json", tt.data)

			s, err := LoadSettings(path)
			if err == nil {
				t.Fatalf("LoadSettings(%s) = %+v, want error", tt.data, s)
			}
			if !strings.Contains(err.Error(), "invalid settings") {
				t.Errorf("error = %v, want the invalid-settings load-time wrapper", err)
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to contain %q", err, want)
				}
			}
		})
	}
}

// TestLoadSettings_BuildWithUnknownKeyStillWarns verifies the CC-FR-003
// tolerance path is unchanged by a present build section: an unknown
// top-level key still loads with a warning naming it, and the build
// defaults still apply.
func TestLoadSettings_BuildWithUnknownKeyStillWarns(t *testing.T) {
	dir := t.TempDir()
	path := writeSettingsFixture(t, dir, "settings.json",
		`{"build": {}, "staleKey": true}`)

	result, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v, want nil (unknown keys never fail the load)", err)
	}
	if result.Build == nil {
		t.Fatal("Build = nil, want the build section loaded")
	}
	if result.Build.DebounceInterval != DefaultBuildDebounceInterval {
		t.Errorf("Build.DebounceInterval = %q, want default %q", result.Build.DebounceInterval, DefaultBuildDebounceInterval)
	}
	if len(result.UnknownKeys) != 1 || result.UnknownKeys[0] != "staleKey" {
		t.Errorf("UnknownKeys = %v, want [staleKey]", result.UnknownKeys)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "staleKey") {
		t.Errorf("Warnings = %v, want one warning naming staleKey", result.Warnings)
	}
}
