package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// Embeddings-section tests for the optional semantic-search config surface
// (data-model.md §3): the section-local Validate rules, the
// Settings.Validate delegation, the cross-field build.lockTimeout floor
// from spec-review iteration-3 finding 3, and the load-time section
// defaults (T003) — an absent section stays nil, a present section gets
// the model/endpoint/dimensions/batchSize defaults, and defaults run
// before validation so an omitted field is checked in its defaulted
// state, never its empty one.

// TestEmbeddingsConfig_Validate covers the section-local rules from
// data-model.md §3: model presence when enabled, endpoint URL/loopback
// shape — including the 127.0.0.0/8 grant that is intentionally broader
// than the ingest-bind literals — and the dimensions/batchSize ranges.
// Zero and empty fields mean "unset" and are valid, mirroring the
// CollectorConfig contract.
func TestEmbeddingsConfig_Validate(t *testing.T) {
	tests := []struct {
		name        string
		cfg         *EmbeddingsConfig
		wantErr     bool
		wantErrPart string
	}{
		{
			name: "enabled fully set is valid",
			cfg: &EmbeddingsConfig{
				Enabled:    true,
				Model:      "granite-embedding:30m",
				Endpoint:   "http://localhost:11434",
				Dimensions: 384,
				BatchSize:  16,
			},
		},
		{
			name: "disabled with every field unset is valid",
			cfg:  &EmbeddingsConfig{},
		},
		{
			name: "enabled with empty endpoint is valid (unset)",
			cfg: &EmbeddingsConfig{
				Enabled: true,
				Model:   "granite-embedding:30m",
			},
		},
		{
			name: "enabled with empty model is rejected",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Endpoint: "http://localhost:11434",
			},
			wantErr:     true,
			wantErrPart: "embeddings.model",
		},
		{
			name: "disabled with empty model is valid",
			cfg:  &EmbeddingsConfig{Endpoint: "http://localhost:11434"},
		},
		{
			name: "https endpoint on localhost is valid",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "https://localhost:11434",
			},
		},
		{
			name: "endpoint on 127.0.0.1 is valid",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "http://127.0.0.1:11434",
			},
		},
		{
			name: "endpoint on 127.0.0.2 is valid (127.0.0.0/8 grant)",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "http://127.0.0.2:11434",
			},
		},
		{
			name: "IPv6 loopback endpoint is valid",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "http://[::1]:11434",
			},
		},
		{
			name: "endpoint without a port is valid",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "http://localhost",
			},
		},
		{
			name: "non-loopback host is rejected naming the host",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "http://example.com:11434",
			},
			wantErr:     true,
			wantErrPart: "example.com",
		},
		{
			name: "unspecified address is rejected naming the host",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "http://0.0.0.0:11434",
			},
			wantErr:     true,
			wantErrPart: "0.0.0.0",
		},
		{
			name: "non-http scheme is rejected",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "ftp://localhost:11434",
			},
			wantErr:     true,
			wantErrPart: "scheme",
		},
		{
			name: "userinfo in endpoint is rejected",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "http://user:pass@localhost:11434",
			},
			wantErr:     true,
			wantErrPart: "userinfo",
		},
		{
			name: "whitespace in endpoint is rejected",
			cfg: &EmbeddingsConfig{
				Enabled:  true,
				Model:    "granite-embedding:30m",
				Endpoint: "http://local host:11434",
			},
			wantErr:     true,
			wantErrPart: "whitespace",
		},
		{
			name: "dimensions at bounds are valid",
			cfg: &EmbeddingsConfig{
				Enabled:    true,
				Model:      "granite-embedding:30m",
				Dimensions: MaxEmbeddingsDimensions,
			},
		},
		{
			name: "dimensions of zero is valid (unset)",
			cfg: &EmbeddingsConfig{
				Enabled:    true,
				Model:      "granite-embedding:30m",
				Dimensions: 0,
			},
		},
		{
			name: "dimensions above the maximum is rejected",
			cfg: &EmbeddingsConfig{
				Enabled:    true,
				Model:      "granite-embedding:30m",
				Dimensions: MaxEmbeddingsDimensions + 1,
			},
			wantErr:     true,
			wantErrPart: "embeddings.dimensions",
		},
		{
			name: "negative dimensions is rejected",
			cfg: &EmbeddingsConfig{
				Enabled:    true,
				Model:      "granite-embedding:30m",
				Dimensions: -1,
			},
			wantErr:     true,
			wantErrPart: "embeddings.dimensions",
		},
		{
			name: "batchSize at bounds are valid",
			cfg: &EmbeddingsConfig{
				Enabled:   true,
				Model:     "granite-embedding:30m",
				BatchSize: MaxEmbeddingsBatchSize,
			},
		},
		{
			name: "batchSize above the maximum is rejected",
			cfg: &EmbeddingsConfig{
				Enabled:   true,
				Model:     "granite-embedding:30m",
				BatchSize: MaxEmbeddingsBatchSize + 1,
			},
			wantErr:     true,
			wantErrPart: "embeddings.batchSize",
		},
		{
			name: "negative batchSize is rejected",
			cfg: &EmbeddingsConfig{
				Enabled:   true,
				Model:     "granite-embedding:30m",
				BatchSize: -1,
			},
			wantErr:     true,
			wantErrPart: "embeddings.batchSize",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("EmbeddingsConfig.Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErrPart != "" && err != nil && !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("EmbeddingsConfig.Validate() error = %q, want to contain %q", err.Error(), tt.wantErrPart)
			}
		})
	}
}

// TestSettings_Validate_EmbeddingsDelegation proves Settings.Validate runs
// the section-local rules whenever the section is present — including for
// a disabled section, whose set fields are still shape-checked, and that
// an enabled, well-formed section paired with a long-enough lock timeout
// validates cleanly end to end.
func TestSettings_Validate_EmbeddingsDelegation(t *testing.T) {
	tests := []struct {
		name        string
		settings    *Settings
		wantErr     bool
		wantErrPart string
	}{
		{
			name: "enabled valid section with long lock timeout is valid",
			settings: &Settings{
				Embeddings: &EmbeddingsConfig{
					Enabled:    true,
					Model:      "granite-embedding:30m",
					Endpoint:   "http://localhost:11434",
					Dimensions: 384,
					BatchSize:  16,
				},
				Build: &BuildConfig{LockTimeout: "90s"},
			},
		},
		{
			name: "enabled section with empty model is rejected via delegation",
			settings: &Settings{
				Embeddings: &EmbeddingsConfig{Enabled: true},
				Build:      &BuildConfig{LockTimeout: "90s"},
			},
			wantErr:     true,
			wantErrPart: "embeddings.model",
		},
		{
			name: "disabled section with out-of-range dimensions is still rejected",
			settings: &Settings{
				Embeddings: &EmbeddingsConfig{Dimensions: MaxEmbeddingsDimensions + 1},
				Build:      &BuildConfig{LockTimeout: "5s"},
			},
			wantErr:     true,
			wantErrPart: "embeddings.dimensions",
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
		})
	}
}

// TestSettings_Validate_EmbeddingsLockFloor covers the cross-field lock
// floor (spec-review iteration-3 finding 3): with embeddings enabled,
// build.lockTimeout must reach the 60 s minimum — twice the 30 s heartbeat
// renewal interval — or validation fails closed. The boundary is
// inclusive: 60 s passes and 59 s does not, per the ">= 60 s" floor stated
// by FR-003, data-model.md §3's validation summary, and plan.md (the
// "reject <= 2x heartbeat" phrasing is the same rule derived from the
// 30 s heartbeat: 2 x 30 s = 60 s). An absent build section means the 5 s
// built-in default applies, which fails the floor.
func TestSettings_Validate_EmbeddingsLockFloor(t *testing.T) {
	enabled := &EmbeddingsConfig{
		Enabled:  true,
		Model:    "granite-embedding:30m",
		Endpoint: "http://localhost:11434",
	}
	disabled := &EmbeddingsConfig{Model: "granite-embedding:30m"}

	tests := []struct {
		name        string
		embeddings  *EmbeddingsConfig
		build       *BuildConfig
		wantErr     bool
		wantErrPart string
	}{
		{
			name:        "enabled with no build section fails on the 5s default",
			embeddings:  enabled,
			build:       nil,
			wantErr:     true,
			wantErrPart: "build.lockTimeout",
		},
		{
			name:        "enabled with default lockTimeout fails",
			embeddings:  enabled,
			build:       &BuildConfig{LockTimeout: DefaultBuildLockTimeout},
			wantErr:     true,
			wantErrPart: "build.lockTimeout",
		},
		{
			name:        "enabled with unset lockTimeout fails on the default",
			embeddings:  enabled,
			build:       &BuildConfig{DebounceInterval: "30s"},
			wantErr:     true,
			wantErrPart: "build.lockTimeout",
		},
		{
			name:        "enabled just below the floor fails",
			embeddings:  enabled,
			build:       &BuildConfig{LockTimeout: "59s"},
			wantErr:     true,
			wantErrPart: "build.lockTimeout",
		},
		{
			name:       "enabled exactly at the 60s floor is valid",
			embeddings: enabled,
			build:      &BuildConfig{LockTimeout: "60s"},
		},
		{
			name:       "enabled with 1m (equivalent to 60s) is valid",
			embeddings: enabled,
			build:      &BuildConfig{LockTimeout: "1m"},
		},
		{
			name:       "enabled above the floor is valid",
			embeddings: enabled,
			build:      &BuildConfig{LockTimeout: "90s"},
		},
		{
			name:       "disabled with default lockTimeout is valid (floor applies only when enabled)",
			embeddings: disabled,
			build:      &BuildConfig{LockTimeout: DefaultBuildLockTimeout},
		},
		{
			name:       "absent section with default lockTimeout is valid",
			embeddings: nil,
			build:      &BuildConfig{LockTimeout: DefaultBuildLockTimeout},
		},
		{
			name:        "enabled with unparseable lockTimeout surfaces the build error first",
			embeddings:  enabled,
			build:       &BuildConfig{LockTimeout: "abc"},
			wantErr:     true,
			wantErrPart: "build: lockTimeout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Settings{Embeddings: tt.embeddings, Build: tt.build}
			err := s.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Settings.Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErrPart != "" && err != nil && !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("Settings.Validate() error = %q, want to contain %q", err.Error(), tt.wantErrPart)
			}
		})
	}
}

// TestSettings_Validate_EmbeddingsLockFloorNamesMinimum locks the error
// contract the spec demands: the rejection names the field, the required
// minimum, and the enabled condition. The floor constant itself is pinned
// to 60 s because FR-003 states that exact number.
func TestSettings_Validate_EmbeddingsLockFloorNamesMinimum(t *testing.T) {
	if MinEmbeddingsBuildLockTimeout != 60*1000*1000*1000 {
		t.Errorf("MinEmbeddingsBuildLockTimeout = %s, want 60s (FR-003 pins the floor at 60 s)", MinEmbeddingsBuildLockTimeout)
	}
	s := &Settings{
		Embeddings: &EmbeddingsConfig{
			Enabled:  true,
			Model:    "granite-embedding:30m",
			Endpoint: "http://localhost:11434",
		},
		Build: &BuildConfig{LockTimeout: "45s"},
	}
	err := s.Validate()
	if err == nil {
		t.Fatal("Settings.Validate() = nil, want the lock-floor error")
	}
	for _, want := range []string{"build.lockTimeout", MinEmbeddingsBuildLockTimeout.String(), "embeddings"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Settings.Validate() error = %q, want to contain %q", err.Error(), want)
		}
	}
}

// TestLoadSettings_EmbeddingsSectionParsesAndValidates proves the
// settings-level wiring visible without the section-defaults task: the
// embeddings key is a known settings key (no stale-key warning), a fully
// explicit section unmarshals into Settings.Embeddings, and the build
// lock timeout pairs with it to pass the cross-field floor through the
// load path.
func TestLoadSettings_EmbeddingsSectionParsesAndValidates(t *testing.T) {
	dir := t.TempDir()
	path := writeSettingsFixture(t, dir, "settings.json", `{
		"embeddings": {
			"enabled": true,
			"model": "granite-embedding:30m",
			"endpoint": "http://localhost:11434",
			"dimensions": 384,
			"batchSize": 16
		},
		"build": {"lockTimeout": "90s"}
	}`)

	result, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v, want nil (valid explicit embeddings section)", err)
	}
	if result.Embeddings == nil {
		t.Fatal("Embeddings = nil, want the section loaded")
	}
	if !result.Embeddings.Enabled {
		t.Errorf("Embeddings.Enabled = false, want true")
	}
	if result.Embeddings.Model != "granite-embedding:30m" {
		t.Errorf("Embeddings.Model = %q, want granite-embedding:30m", result.Embeddings.Model)
	}
	if result.Embeddings.Endpoint != "http://localhost:11434" {
		t.Errorf("Embeddings.Endpoint = %q, want http://localhost:11434", result.Embeddings.Endpoint)
	}
	if result.Embeddings.Dimensions != 384 {
		t.Errorf("Embeddings.Dimensions = %d, want 384", result.Embeddings.Dimensions)
	}
	if result.Embeddings.BatchSize != 16 {
		t.Errorf("Embeddings.BatchSize = %d, want 16", result.Embeddings.BatchSize)
	}
	if result.Build == nil || result.Build.LockTimeout != "90s" {
		t.Errorf("Build.LockTimeout = %v, want 90s", result.Build)
	}
	if len(result.Warnings) != 0 || len(result.UnknownKeys) != 0 {
		t.Errorf("Warnings = %v, UnknownKeys = %v, want none (embeddings is a known settings key)", result.Warnings, result.UnknownKeys)
	}
}

// TestLoadSettings_EmbeddingsLockFloorEnforcedOnLoad proves the floor
// fails the load itself, not just direct Validate calls: enabling
// embeddings without a long-enough build.lockTimeout is a hard
// load-time error naming the field.
func TestLoadSettings_EmbeddingsLockFloorEnforcedOnLoad(t *testing.T) {
	dir := t.TempDir()
	path := writeSettingsFixture(t, dir, "settings.json",
		`{"embeddings": {"enabled": true, "model": "granite-embedding:30m"}}`)

	_, err := LoadSettings(path)
	if err == nil {
		t.Fatal("LoadSettings() = nil error, want the lock-floor failure")
	}
	for _, want := range []string{"invalid settings", "build.lockTimeout"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LoadSettings() error = %q, want to contain %q", err.Error(), want)
		}
	}
}

// TestLoadSettings_EmbeddingsDefaults exercises the data-model.md §3
// default table through the load path: an absent embeddings key leaves the
// section nil (research.md §4 verification), and a present section —
// empty, disabled, or partially set — gets the model, endpoint,
// dimensions, and batchSize defaults while keeping every explicitly set
// field. Defaults key on section presence, not on enabled: a disabled
// section still carries its defaults, and the lock floor does not apply
// to it.
func TestLoadSettings_EmbeddingsDefaults(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name           string
		data           string
		wantNil        bool
		wantEnabled    bool
		wantModel      string
		wantEndpoint   string
		wantDimensions int
		wantBatchSize  int
	}{
		{
			name:    "absent embeddings key leaves feature inert",
			data:    `{"slackWorkspaceUrl": "https://app.slack.com"}`,
			wantNil: true,
		},
		{
			name:           "empty embeddings section gets field defaults",
			data:           `{"embeddings": {}}`,
			wantModel:      DefaultEmbeddingsModel,
			wantEndpoint:   DefaultEmbeddingsEndpoint,
			wantDimensions: DefaultEmbeddingsDimensions,
			wantBatchSize:  DefaultEmbeddingsBatchSize,
		},
		{
			name:           "disabled embeddings section still gets defaults",
			data:           `{"embeddings": {"enabled": false}}`,
			wantModel:      DefaultEmbeddingsModel,
			wantEndpoint:   DefaultEmbeddingsEndpoint,
			wantDimensions: DefaultEmbeddingsDimensions,
			wantBatchSize:  DefaultEmbeddingsBatchSize,
		},
		{
			name:           "partially set enabled section keeps explicit fields",
			data:           `{"embeddings": {"enabled": true, "model": "nomic-embed-text:v1.5", "dimensions": 1024, "batchSize": 32}, "build": {"lockTimeout": "90s"}}`,
			wantEnabled:    true,
			wantModel:      "nomic-embed-text:v1.5",
			wantEndpoint:   DefaultEmbeddingsEndpoint,
			wantDimensions: 1024,
			wantBatchSize:  32,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSettingsFixture(t, dir, tt.name+".json", tt.data)

			result, err := LoadSettings(path)
			if err != nil {
				t.Fatalf("LoadSettings() error = %v, want nil (defaults must satisfy validation)", err)
			}
			if tt.wantNil {
				if result.Embeddings != nil {
					t.Fatalf("Embeddings = %+v, want nil (absent embeddings key leaves the section inert)", result.Embeddings)
				}
				return
			}
			if result.Embeddings == nil {
				t.Fatal("Embeddings = nil, want the section loaded")
			}
			if result.Embeddings.Enabled != tt.wantEnabled {
				t.Errorf("Enabled = %v, want %v", result.Embeddings.Enabled, tt.wantEnabled)
			}
			if result.Embeddings.Model != tt.wantModel {
				t.Errorf("Model = %q, want %q", result.Embeddings.Model, tt.wantModel)
			}
			if result.Embeddings.Endpoint != tt.wantEndpoint {
				t.Errorf("Endpoint = %q, want %q", result.Embeddings.Endpoint, tt.wantEndpoint)
			}
			if result.Embeddings.Dimensions != tt.wantDimensions {
				t.Errorf("Dimensions = %d, want %d", result.Embeddings.Dimensions, tt.wantDimensions)
			}
			if result.Embeddings.BatchSize != tt.wantBatchSize {
				t.Errorf("BatchSize = %d, want %d", result.Embeddings.BatchSize, tt.wantBatchSize)
			}
			if len(result.Warnings) != 0 || len(result.UnknownKeys) != 0 {
				t.Errorf("Warnings = %v, UnknownKeys = %v, want none (embeddings keys are known)", result.Warnings, result.UnknownKeys)
			}
		})
	}
}

// TestLoadSettings_EmbeddingsDefaultsSatisfyValidation proves defaults run
// before validation in the load path: an enabled section with every field
// omitted loads cleanly because the defaulted model satisfies the
// enabled-requires-model rule and the defaulted loopback endpoint passes
// FR-001 — without the load-time defaults this exact file fails on the
// empty model.
func TestLoadSettings_EmbeddingsDefaultsSatisfyValidation(t *testing.T) {
	dir := t.TempDir()
	path := writeSettingsFixture(t, dir, "settings.json",
		`{"embeddings": {"enabled": true}, "build": {"lockTimeout": "90s"}}`)

	result, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings() error = %v, want nil (defaults must satisfy the enabled-section rules)", err)
	}
	if result.Embeddings == nil || !result.Embeddings.Enabled {
		t.Fatal("Embeddings.Enabled = false, want true")
	}
	if result.Embeddings.Model != DefaultEmbeddingsModel {
		t.Errorf("Model = %q, want defaulted %q", result.Embeddings.Model, DefaultEmbeddingsModel)
	}
	if result.Embeddings.Endpoint != DefaultEmbeddingsEndpoint {
		t.Errorf("Endpoint = %q, want defaulted %q", result.Embeddings.Endpoint, DefaultEmbeddingsEndpoint)
	}
	if result.Embeddings.Dimensions != DefaultEmbeddingsDimensions {
		t.Errorf("Dimensions = %d, want defaulted %d", result.Embeddings.Dimensions, DefaultEmbeddingsDimensions)
	}
	if result.Embeddings.BatchSize != DefaultEmbeddingsBatchSize {
		t.Errorf("BatchSize = %d, want defaulted %d", result.Embeddings.BatchSize, DefaultEmbeddingsBatchSize)
	}
}

// TestLoadSettings_EmbeddingsInvalidExplicitValuesNotDefaulted proves
// applyDefaults fills only unset fields: explicitly invalid values reach
// validation unchanged and fail the load naming the field, so an operator
// typo can never be silently papered over by a default.
func TestLoadSettings_EmbeddingsInvalidExplicitValuesNotDefaulted(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name        string
		data        string
		wantErrPart string
	}{
		{
			name:        "non-loopback endpoint is not rescued by the default",
			data:        `{"embeddings": {"enabled": true, "endpoint": "http://example.com:11434"}, "build": {"lockTimeout": "90s"}}`,
			wantErrPart: "example.com",
		},
		{
			name:        "negative dimensions is not rescued by the default",
			data:        `{"embeddings": {"dimensions": -1}}`,
			wantErrPart: "embeddings.dimensions",
		},
		{
			name:        "oversized batchSize is not rescued by the default",
			data:        `{"embeddings": {"batchSize": 999}}`,
			wantErrPart: "embeddings.batchSize",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSettingsFixture(t, dir, tt.name+".json", tt.data)

			_, err := LoadSettings(path)
			if err == nil {
				t.Fatalf("LoadSettings(%s) = nil error, want the invalid-value failure", tt.data)
			}
			if !strings.Contains(err.Error(), "invalid settings") {
				t.Errorf("error = %v, want the invalid-settings load-time wrapper", err)
			}
			if !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("error = %v, want it to contain %q", err, tt.wantErrPart)
			}
		})
	}
}

// TestSettings_MarshalEmbeddingsOmitempty pins the absent-or-present JSON
// contract (FR-001): a nil section marshals to no embeddings key, and a
// present section marshals its key.
func TestSettings_MarshalEmbeddingsOmitempty(t *testing.T) {
	b, err := json.Marshal(&Settings{})
	if err != nil {
		t.Fatalf("json.Marshal(empty Settings) error = %v", err)
	}
	if strings.Contains(string(b), "embeddings") {
		t.Errorf("marshaled Settings = %s, want no embeddings key for a nil section", b)
	}

	b, err = json.Marshal(&Settings{Embeddings: &EmbeddingsConfig{}})
	if err != nil {
		t.Fatalf("json.Marshal(Settings with embeddings) error = %v", err)
	}
	if !strings.Contains(string(b), `"embeddings"`) {
		t.Errorf("marshaled Settings = %s, want the embeddings key for a present section", b)
	}
}
