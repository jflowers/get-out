// Package config handles configuration file loading and validation.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/jflowers/get-out/pkg/models"
)

// DefaultOllamaEndpoint is the default Ollama REST API endpoint.
const DefaultOllamaEndpoint = "http://localhost:11434"

// DefaultOllamaModel is the default model for sensitivity classification.
const DefaultOllamaModel = "granite3-guardian:8b"

// Classifier backends for the ollama section's Backend field (#268).
const (
	// ClassifierBackendOllama classifies through a local Ollama server
	// (the default).
	ClassifierBackendOllama = "ollama"

	// ClassifierBackendOpenAI classifies through an OpenAI-compatible
	// chat completions API serving Granite Guardian 3.3, such as
	// Models.corp. The endpoint is the API base URL, ending in /v1.
	ClassifierBackendOpenAI = "openai"
)

// DefaultOpenAIGuardianModel is the default model for the openai backend:
// Granite Guardian 3.3, which takes the risk definition as
// guardian_config.custom_criteria (#268).
const DefaultOpenAIGuardianModel = "granite-guardian-3-3-8b"

// DefaultClassifierAPIKeyEnv names the environment variable the openai
// backend reads its API key from when APIKeyEnv is unset. The key itself
// never lives in settings.json.
const DefaultClassifierAPIKeyEnv = "MAAS_API_KEY"

// DefaultCollectorSSHTarget is the default SSH tunnel target identifying
// the lap1 host, in the form [user@]host[:port].
const DefaultCollectorSSHTarget = "lap1"

// DefaultCollectorStateDir is the default local directory for collector
// resume state. The leading '~' is expanded at the use site, never stored
// expanded (CC-FR-001).
const DefaultCollectorStateDir = "~/.get-out/collector-state"

// DefaultServerDataDir is the default root directory for server storage,
// containing the raw/ and slack.db subpaths. Config loading alone never
// creates it; creation is owned by the downstream storage contracts
// (#21-#27).
const DefaultServerDataDir = "~/.get-out/data"

// DefaultServerIngestBind is the default bind address for the ingest HTTP
// server, locked to loopback — remote exposure is intentionally out of
// scope (CC-FR-002). The port matches ingest.DefaultAddr and the port the
// collector derives from collector.ingestEndpoint when no explicit port is
// configured, so a fresh collector and server converge on 8765 without
// extra configuration (ingest-server-paths FR-004).
const DefaultServerIngestBind = "127.0.0.1:8765"

// DefaultBuildDebounceInterval is the default post-ingest build debounce
// window, as a Go duration string parsed by time.ParseDuration at the
// use site.
const DefaultBuildDebounceInterval = "30s"

// DefaultBuildLockTimeout is the default time a build waits for the
// build lock when another build holds it, as a Go duration string parsed
// by time.ParseDuration at the use site.
const DefaultBuildLockTimeout = "5s"

// DefaultEmbeddingsModel is the default Ollama model for semantic-search
// embeddings (data-model.md §3). It is deliberately a separate constant
// from DefaultOllamaModel: the sensitivity filter (granite3-guardian) and
// the embedding pipeline (granite-embedding) are independent opt-in
// surfaces — research.md §4 rejects conflating them — so neither default
// can move the other by sharing a name.
const DefaultEmbeddingsModel = "granite-embedding:30m"

// DefaultEmbeddingsEndpoint is the default Ollama REST API base URL for
// embedding requests. The value matches DefaultOllamaEndpoint because both
// target the same loopback Ollama on lap1, but the constants stay separate
// for the same section-independence reason as the models; the embeddings
// endpoint must remain loopback-only per FR-001, and validation rejects
// any non-loopback value.
const DefaultEmbeddingsEndpoint = "http://localhost:11434"

// DefaultEmbeddingsDimensions is the default embedding vector width in
// float32 values — the output width of granite-embedding:30m. The stored
// BLOB is 4*Dimensions bytes (data-model.md §1).
const DefaultEmbeddingsDimensions = 384

// DefaultEmbeddingsBatchSize is the default number of texts embedded per
// Ollama request (data-model.md §3), bounding request size and lock
// heartbeat cadence per completed batch.
const DefaultEmbeddingsBatchSize = 16

// MaxEmbeddingsDimensions is the maximum accepted value of
// EmbeddingsConfig.Dimensions. Data-model.md §1 constrains the stored
// dimensions column to 1..4096 and sizes the vector BLOB at
// 4*dimensions bytes, so anything wider is rejected at the config
// boundary rather than at write time.
const MaxEmbeddingsDimensions = 4096

// MaxEmbeddingsBatchSize is the maximum accepted value of
// EmbeddingsConfig.BatchSize, bounding how many texts a single Ollama
// embed request carries.
const MaxEmbeddingsBatchSize = 128

// MinEmbeddingsBuildLockTimeout is the minimum build.lockTimeout required
// when embeddings are enabled: twice the 30-second interval at which
// pkg/build heartbeat-renews the build lock while embedding batches are
// in flight, so the lock outlasts a missed renewal (FR-003). The floor is
// inclusive — every statement of the concrete number in the spec pins the
// minimum at 60 s, with "exceeds twice the heartbeat interval" as the
// derivation from the 30 s heartbeat. pkg/config cannot import pkg/build
// (import cycle), so the floor is stated here as a duration while the
// heartbeat itself lives in pkg/build.
const MinEmbeddingsBuildLockTimeout = 60 * time.Second

// OllamaConfig holds configuration for the Ollama-based sensitivity classifier.
// When present and Enabled is true, sensitivity filtering is active for local
// markdown exports.
type OllamaConfig struct {
	// Enabled controls whether sensitivity filtering is active.
	// Default: false (feature must be explicitly opted into).
	Enabled bool `json:"enabled"`

	// Endpoint is the Ollama REST API base URL.
	// Default: "http://localhost:11434"
	Endpoint string `json:"endpoint,omitempty"`

	// Model is the model to use for classification.
	// Default: "granite3-guardian:8b" (ollama backend) or
	// "granite-guardian-3-3-8b" (openai backend).
	Model string `json:"model,omitempty"`

	// Backend selects the classifier transport: "ollama" (default) or
	// "openai" (#268). The section keeps its "ollama" name for
	// compatibility with existing settings files.
	Backend string `json:"backend,omitempty"`

	// APIKeyEnv names the environment variable holding the openai
	// backend's bearer token. Default: "MAAS_API_KEY". Ignored by the
	// ollama backend. The key itself is never stored in settings.json.
	APIKeyEnv string `json:"apiKeyEnv,omitempty"`
}

// EffectiveBackend returns the configured backend, or "ollama" when unset.
func (o *OllamaConfig) EffectiveBackend() string {
	if o == nil || o.Backend == "" {
		return ClassifierBackendOllama
	}
	return o.Backend
}

// Validate checks the backend and, for the openai backend, that an
// endpoint is set: it has no safe default, since the endpoint receives
// the Slack text being classified.
func (o *OllamaConfig) Validate() error {
	switch o.EffectiveBackend() {
	case ClassifierBackendOllama:
		return nil
	case ClassifierBackendOpenAI:
		if !o.Enabled {
			return nil
		}
		if o.Endpoint == "" {
			return errors.New("ollama: backend \"openai\" requires endpoint (the API base URL, e.g. https://models.example.com/v1)")
		}
		u, err := url.Parse(o.Endpoint)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return errors.New("ollama: backend \"openai\" endpoint must be an https URL with a host and no userinfo")
		}
		if o.APIKeyEnv != "" && !validEnvName(o.APIKeyEnv) {
			return fmt.Errorf("ollama: apiKeyEnv %q is not a valid environment variable name", o.APIKeyEnv)
		}
		return nil
	default:
		return fmt.Errorf("ollama: backend %q is not one of \"ollama\", \"openai\"", o.Backend)
	}
}

// validEnvName reports whether name is a portable environment variable
// name: a letter or underscore, then letters, digits or underscores.
func validEnvName(name string) bool {
	for i, r := range name {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return name != ""
}

// CollectorConfig holds configuration for the M1 workstation collector
// role: pulling from Slack and posting to a lap1 ingest endpoint. The
// section is optional — when the collector key is absent from
// settings.json the role is inert. Ollama endpoint and model settings are
// reused from the top-level OllamaConfig, not duplicated here (CC-FR-001).
type CollectorConfig struct {
	// IngestEndpoint is the HTTPS URL of the lap1 ingest endpoint.
	// Default: "" (collector disabled until configured). When non-empty it
	// MUST be an HTTPS URL with a non-empty host and no userinfo.
	IngestEndpoint string `json:"ingestEndpoint,omitempty"`

	// SSHTarget is the SSH tunnel target identifying the lap1 host, in the
	// form [user@]host[:port]. Default: "lap1". User and host segments
	// allow only a-zA-Z0-9.-_ and the port MUST be within 1-65535; the
	// value is later used to build SSH commands, so injection safety is
	// enforced at this boundary via a positive allow-list.
	SSHTarget string `json:"sshTarget,omitempty"`

	// StateDir is the local directory for collector resume state.
	// Default: "~/.get-out/collector-state" (the '~' is expanded at the
	// use site, not stored expanded). The value MUST NOT contain a ".."
	// path segment.
	StateDir string `json:"stateDir,omitempty"`
}

// ServerConfig holds configuration for the lap1 server role: storing raw
// JSONL/SQLite archives and serving MCP. The section is optional — when
// the server key is absent from settings.json the role is inert
// (CC-FR-002).
type ServerConfig struct {
	// DataDir is the root directory for server storage, containing the
	// raw/ and slack.db subpaths (not created by config loading alone).
	// Default: "~/.get-out/data". The value MUST NOT contain a ".." path
	// segment.
	DataDir string `json:"dataDir,omitempty"`

	// IngestBind is the bind address for the ingest HTTP server.
	// Default: "127.0.0.1:8765". The host MUST be loopback (127.0.0.1,
	// localhost, or [::1]) and the port MUST be within 1-65535; the
	// ingest server is intentionally never bound off-host.
	IngestBind string `json:"ingestBind,omitempty"`

	// MCPAccessConfig is the path to the MCP access config file.
	// Default: "" (MCP access not configured). The value MUST NOT contain
	// a ".." path segment.
	MCPAccessConfig string `json:"mcpAccessConfig,omitempty"`
}

// BuildConfig holds configuration for the build role: rebuilding slack.db
// from the raw archive after ingest. The section is optional — when the
// build key is absent from settings.json the section is inert, and the
// build and ingest commands run on their built-in defaults.
type BuildConfig struct {
	// DebounceInterval is the post-ingest build debounce window as a Go
	// duration string (e.g. "30s"). Default: "30s". The value MUST parse
	// as a positive duration; the 1s minimum floor is enforced by
	// pkg/build's NewDebouncer at the use site (pkg/config cannot import
	// pkg/build without an import cycle).
	DebounceInterval string `json:"debounceInterval,omitempty"`

	// LockTimeout is how long a build waits for the build lock when
	// another build holds it, as a Go duration string. Default: "5s".
	// The value MUST parse as a positive duration.
	LockTimeout string `json:"lockTimeout,omitempty"`
}

// EmbeddingsConfig holds configuration for the optional semantic-search
// embedding pipeline (data-model.md §3). The section is optional — when
// the embeddings key is absent from settings.json the feature is inert:
// builds embed nothing, doctor runs no embeddings check, and
// semantic_search reports unavailable (FR-001). It mirrors the
// CollectorConfig/ServerConfig/BuildConfig pattern: LoadSettings applies
// the section defaults when the key is present, and Settings.Validate
// delegates to Validate only then.
type EmbeddingsConfig struct {
	// Enabled controls whether builds embed messages and serve exposes
	// semantic_search. Default: false (the feature must be explicitly
	// opted into).
	Enabled bool `json:"enabled"`

	// Model is the Ollama embedding model name. It MUST be non-empty
	// when Enabled is true; the section default (applied by LoadSettings
	// for a present section) is "granite-embedding:30m".
	Model string `json:"model,omitempty"`

	// Endpoint is the Ollama REST API base URL for embedding requests.
	// When non-empty it MUST be an http or https URL whose host is
	// loopback (localhost, any 127.0.0.0/8 address, or ::1) with no
	// userinfo and no whitespace; sanitized Slack text is POSTed to this
	// endpoint, so FR-001 rejects any non-loopback host with an error
	// naming it. The section default is "http://localhost:11434".
	Endpoint string `json:"endpoint,omitempty"`

	// Dimensions is the embedding vector width in float32 values (the
	// stored BLOB is 4*Dimensions bytes). Set values MUST fall within
	// 1..4096; 0 means unset, and the section default of 384 applies at
	// load time.
	Dimensions int `json:"dimensions,omitempty"`

	// BatchSize is the number of texts embedded per Ollama request. Set
	// values MUST fall within 1..128; 0 means unset, and the section
	// default of 16 applies at load time.
	BatchSize int `json:"batchSize,omitempty"`
}

// Settings is the root structure for settings.json.
// It contains application-wide configuration options.
type Settings struct {
	// Slack configuration
	SlackWorkspaceURL string `json:"slackWorkspaceUrl,omitempty"`

	// Logging
	LogLevel string `json:"logLevel,omitempty"`

	// Ollama configuration for sensitivity filtering (optional).
	// When nil or Enabled is false, sensitivity filtering is disabled.
	Ollama *OllamaConfig `json:"ollama,omitempty"`

	// Collector configuration for the M1 workstation role (optional).
	// When nil, the collector role is inert.
	Collector *CollectorConfig `json:"collector,omitempty"`

	// Server configuration for the lap1 role (optional).
	// When nil, the server role is inert.
	Server *ServerConfig `json:"server,omitempty"`

	// Build configuration for the slack.db build role (optional).
	// When nil, the section is inert; the build and ingest commands
	// still run on their built-in defaults.
	Build *BuildConfig `json:"build,omitempty"`

	// Embeddings configuration for the optional semantic-search pipeline
	// (optional). When nil or Enabled is false, embeddings are inert.
	Embeddings *EmbeddingsConfig `json:"embeddings,omitempty"`
}

// DefaultSettings returns settings with default values.
//
// The optional role sections (Collector, Server, Build, Embeddings) and
// the Ollama filter are intentionally nil. LoadSettings unmarshals into
// this value, so a pre-populated section would survive a settings.json
// that omits the key — breaking the CC-FR-001/CC-FR-002 contract that an
// absent section leaves the role inert. Section field defaults (SSHTarget,
// StateDir, DataDir, IngestBind, DebounceInterval, LockTimeout, and the
// embeddings Model/Endpoint/Dimensions/BatchSize) are applied per present
// section at load time by the applyDefaults helpers from the Default*
// constants; Ollama and Embeddings stay nil because both features are
// opt-in.
func DefaultSettings() *Settings {
	return &Settings{
		SlackWorkspaceURL: "https://app.slack.com",
		LogLevel:          "INFO",
	}
}

// Validate checks the optional role sections against their load-time
// rules: the collector section (CC-FR-001) for ingestEndpoint HTTPS
// shape, sshTarget allow-list, and stateDir traversal, the server
// section (CC-FR-002) for ingestBind loopback/port shape plus dataDir
// and mcpAccessConfig traversal, the build section for parseable,
// positive debounceInterval and lockTimeout durations, and the
// embeddings section for its data-model.md §3 shape. Absent sections
// are inert and valid. When embeddings are enabled, Validate also
// enforces the cross-field build.lockTimeout floor (>= 60 s, FR-003,
// spec-review iteration-3 finding 3). It does not fill defaults —
// sections straight from LoadSettings carry them — and the top-level
// slackWorkspaceUrl shape check stays in LoadSettings rather than being
// duplicated here.
func (s *Settings) Validate() error {
	if s.Ollama != nil {
		if err := s.Ollama.Validate(); err != nil {
			return err
		}
	}
	if s.Collector != nil {
		if err := s.Collector.Validate(); err != nil {
			return err
		}
	}
	if s.Server != nil {
		if err := s.Server.Validate(); err != nil {
			return err
		}
	}
	if s.Build != nil {
		if err := s.Build.Validate(); err != nil {
			return fmt.Errorf("build: %w", err)
		}
	}
	if s.Embeddings != nil {
		if err := s.Embeddings.Validate(); err != nil {
			return err
		}
		// The lock floor reads the sibling build section, so it runs
		// here rather than inside EmbeddingsConfig.Validate — and only
		// when the feature is actually on (data-model.md §3).
		if s.Embeddings.Enabled {
			if err := s.validateEmbeddingsLockFloor(); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateEmbeddingsLockFloor enforces the cross-field lock floor from
// spec-review iteration-3 finding 3 (FR-003): when embeddings are
// enabled, build.lockTimeout must be at least MinEmbeddingsBuildLockTimeout
// — twice the 30 s interval at which pkg/build heartbeat-renews the
// build lock while embedding batches are in flight — so the lock
// outlasts a missed renewal and a contending build never takes it
// mid-write. The floor is inclusive: the concrete minimum is stated as
// ">= 60 s" everywhere the spec pins a number (FR-003, data-model.md §3
// and its validation summary, plan.md), with "exceeds twice the
// heartbeat interval" as the derivation from the 30 s heartbeat. The
// check lives on Settings, not EmbeddingsConfig, because only Settings
// sees the sibling build section; and because pkg/config cannot import
// pkg/build (import cycle), the floor is a duration constant here while
// the heartbeat itself lives in pkg/build. An absent build section (or
// an unset lockTimeout) means the 5 s built-in default applies, which
// fails the floor — enabling embeddings requires an explicit,
// long-enough build.lockTimeout.
func (s *Settings) validateEmbeddingsLockFloor() error {
	timeout := DefaultBuildLockTimeout
	if s.Build != nil && s.Build.LockTimeout != "" {
		timeout = s.Build.LockTimeout
	}
	d, err := time.ParseDuration(timeout)
	if err != nil {
		// Unreachable from LoadSettings — BuildConfig.Validate rejects
		// unparseable durations first — but fail closed regardless.
		return fmt.Errorf("build.lockTimeout %q: %w", timeout, err)
	}
	if d < MinEmbeddingsBuildLockTimeout {
		return fmt.Errorf("build.lockTimeout %s is below the %s minimum required when embeddings are enabled (twice the 30 s heartbeat renewal interval per FR-003)", d, MinEmbeddingsBuildLockTimeout)
	}
	return nil
}

// applyDefaults fills unset CollectorConfig fields with their defaults
// (CC-FR-001): SSHTarget and StateDir. It is called by LoadSettings when
// a collector section is present and is idempotent. Validation is a
// separate step — LoadSettings calls Settings.Validate after defaults
// are applied, so an omitted field is checked in its defaulted state,
// never its empty one.
func (c *CollectorConfig) applyDefaults() {
	if c.SSHTarget == "" {
		c.SSHTarget = DefaultCollectorSSHTarget
	}
	if c.StateDir == "" {
		c.StateDir = DefaultCollectorStateDir
	}
	// IngestEndpoint defaults to "" — the collector stays disabled until
	// configured.
}

// Validate checks a CollectorConfig against the CC-FR-001 rules: a
// non-empty IngestEndpoint MUST be an HTTPS URL with a non-empty host
// and no userinfo, a non-empty SSHTarget MUST match the
// [user@]host[:port] allow-list, and a non-empty StateDir MUST NOT
// contain a ".." path segment. Empty fields are valid — CC-FR-001 words
// each rule "when non-empty", and an unset field means the default
// applies (LoadSettings fills defaults before validating).
func (c *CollectorConfig) Validate() error {
	if c.IngestEndpoint != "" {
		if err := validateIngestEndpoint(c.IngestEndpoint); err != nil {
			return fmt.Errorf("collector.ingestEndpoint: %w", err)
		}
	}
	if c.SSHTarget != "" {
		if err := validateSSHTarget(c.SSHTarget); err != nil {
			return fmt.Errorf("collector.sshTarget: %w", err)
		}
	}
	return validatePathNoTraversal("collector.stateDir", c.StateDir)
}

// applyDefaults fills unset ServerConfig fields with their defaults
// (CC-FR-002): DataDir and IngestBind. It is called by LoadSettings when
// a server section is present and is idempotent. Validation is a
// separate step — LoadSettings calls Settings.Validate after defaults
// are applied, so an omitted field is checked in its defaulted state,
// never its empty one.
func (s *ServerConfig) applyDefaults() {
	if s.DataDir == "" {
		s.DataDir = DefaultServerDataDir
	}
	if s.IngestBind == "" {
		s.IngestBind = DefaultServerIngestBind
	}
	// MCPAccessConfig defaults to "" — MCP access stays unconfigured.
}

// Validate checks a ServerConfig against the CC-FR-002 rules: IngestBind
// MUST parse as host:port with a loopback host (127.0.0.1, localhost,
// or [::1]) and a port within 1-65535, and non-empty DataDir and
// MCPAccessConfig values MUST NOT contain a ".." path segment. Unlike
// the collector fields, IngestBind is checked unconditionally — CC-FR-002
// gives it no when-non-empty carve-out, so an empty bind is a missing
// address, not an unset option.
func (s *ServerConfig) Validate() error {
	if err := validatePathNoTraversal("server.dataDir", s.DataDir); err != nil {
		return err
	}
	if err := validateIngestBind(s.IngestBind); err != nil {
		return fmt.Errorf("server.ingestBind: %w", err)
	}
	return validatePathNoTraversal("server.mcpAccessConfig", s.MCPAccessConfig)
}

// applyDefaults fills unset BuildConfig fields with their defaults:
// DebounceInterval and LockTimeout. It is called by LoadSettings when a
// build section is present and is idempotent. Validation is a separate
// step — LoadSettings calls Settings.Validate after defaults are
// applied, so an omitted field is checked in its defaulted state,
// never its empty one.
func (b *BuildConfig) applyDefaults() {
	if b.DebounceInterval == "" {
		b.DebounceInterval = DefaultBuildDebounceInterval
	}
	if b.LockTimeout == "" {
		b.LockTimeout = DefaultBuildLockTimeout
	}
}

// Validate checks a BuildConfig: each set field MUST parse as a Go
// duration via time.ParseDuration and be greater than zero. Fields
// straight from LoadSettings carry defaults, so validation sees them in
// their defaulted state; the 1s minimum floor for DebounceInterval is
// enforced at the use site by pkg/build's NewDebouncer, because
// pkg/config cannot import pkg/build without an import cycle.
func (b *BuildConfig) Validate() error {
	if b.DebounceInterval != "" {
		d, err := time.ParseDuration(b.DebounceInterval)
		if err != nil {
			return fmt.Errorf("debounceInterval %q: %w", b.DebounceInterval, err)
		}
		if d <= 0 {
			return fmt.Errorf("debounceInterval %q: duration must be positive, got %s", b.DebounceInterval, d)
		}
	}
	if b.LockTimeout != "" {
		d, err := time.ParseDuration(b.LockTimeout)
		if err != nil {
			return fmt.Errorf("lockTimeout %q: %w", b.LockTimeout, err)
		}
		if d <= 0 {
			return fmt.Errorf("lockTimeout %q: duration must be positive, got %s", b.LockTimeout, d)
		}
	}
	return nil
}

// applyDefaults fills unset EmbeddingsConfig fields with their defaults
// (data-model.md §3): Model, Endpoint, Dimensions, and BatchSize. It is
// called by LoadSettings when an embeddings section is present and is
// idempotent. Defaults key on section presence, not on Enabled — an
// absent section is the inert state, while a present-but-disabled section
// still carries its defaults so flipping enabled later needs no re-load.
// Validation is a separate step — LoadSettings calls Settings.Validate
// after defaults are applied, so an omitted field is checked in its
// defaulted state, never its empty one. Zero Dimensions/BatchSize and
// empty strings mean unset and take the defaults; explicitly invalid
// values (negative, oversized, non-loopback) are never defaulted over and
// fail validation unchanged.
func (e *EmbeddingsConfig) applyDefaults() {
	if e.Model == "" {
		e.Model = DefaultEmbeddingsModel
	}
	if e.Endpoint == "" {
		e.Endpoint = DefaultEmbeddingsEndpoint
	}
	if e.Dimensions == 0 {
		e.Dimensions = DefaultEmbeddingsDimensions
	}
	if e.BatchSize == 0 {
		e.BatchSize = DefaultEmbeddingsBatchSize
	}
}

// Validate checks an EmbeddingsConfig against the section-local rules
// from data-model.md §3: Model MUST be non-empty when Enabled is true;
// a non-empty Endpoint MUST be an http or https URL with a loopback
// host (localhost, any 127.0.0.0/8 address, or ::1), no userinfo, and
// no whitespace; and set Dimensions and BatchSize values MUST fall
// within 1..4096 and 1..128 respectively. Empty and zero fields are
// otherwise valid — they mean "unset", and LoadSettings applies the
// section defaults before validating, mirroring the CollectorConfig
// contract. The cross-field build.lockTimeout floor that also applies
// when embeddings are enabled lives in Settings.Validate, which can see
// the sibling build section; this method keeps the section-local rules.
func (e *EmbeddingsConfig) Validate() error {
	if e.Enabled && e.Model == "" {
		return fmt.Errorf("embeddings.model must not be empty when embeddings are enabled")
	}
	if e.Endpoint != "" {
		if err := validateEmbeddingsEndpoint(e.Endpoint); err != nil {
			return fmt.Errorf("embeddings.endpoint: %w", err)
		}
	}
	if e.Dimensions < 0 || e.Dimensions > MaxEmbeddingsDimensions {
		return fmt.Errorf("embeddings.dimensions %d is out of range (want 1..%d)", e.Dimensions, MaxEmbeddingsDimensions)
	}
	if e.BatchSize < 0 || e.BatchSize > MaxEmbeddingsBatchSize {
		return fmt.Errorf("embeddings.batchSize %d is out of range (want 1..%d)", e.BatchSize, MaxEmbeddingsBatchSize)
	}
	return nil
}

// validateIngestEndpoint enforces the CC-FR-001 endpoint rule: the value
// MUST be an HTTPS URL with a non-empty host and no userinfo, and MUST
// NOT contain whitespace or control characters — values are rejected
// without silent trimming. One carve-out: an http scheme is accepted for
// loopback hosts only, so tests and local single-host setups behind an SSH
// forward can target 127.0.0.1 without TLS; every non-loopback host must
// use https. Production deployments should use https even on loopback:
// cleartext http is observable by other local users or processes on a
// shared host.
func validateIngestEndpoint(endpoint string) error {
	if hasWhitespaceOrControl(endpoint) {
		return fmt.Errorf("ingest endpoint %q contains whitespace or control characters", endpoint)
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("invalid ingest endpoint %q: %w", endpoint, err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("ingest endpoint must use the https or http scheme, got %q", u.Scheme)
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return fmt.Errorf("ingest endpoint http scheme is only allowed for loopback hosts (for tests), got non-loopback host %q: use https", u.Hostname())
	}
	if u.User != nil {
		return fmt.Errorf("ingest endpoint must not contain userinfo (user:pass@)")
	}
	if u.Hostname() == "" {
		return fmt.Errorf("ingest endpoint has no host")
	}
	return nil
}

// validateSSHTarget enforces the CC-FR-001 positive allow-list: the value
// MUST match [user@]host[:port], where the optional user segment and the
// host segment allow only a-zA-Z0-9.-_ (no '@' inside a segment) and the
// optional port is 1-5 digits within 1-65535. Every other byte is
// rejected — the value is later used to build SSH commands, so injection
// safety is enforced at this boundary via an allow-list, never a
// metacharacter deny-list.
func validateSSHTarget(target string) error {
	// Split the optional user at the first '@'. A present-but-empty user
	// (for example "@lap1") does not match [user@]host and is rejected by
	// the allow-list check below.
	user := ""
	hostPart := target
	hasUser := false
	if at := strings.IndexByte(target, '@'); at >= 0 {
		hasUser = true
		user = target[:at]
		hostPart = target[at+1:]
	}

	// Split the optional port at the last ':' of the host part. A further
	// ':' inside the host (for example "lap1:22:22") is rejected by the
	// host allow-list check below.
	host := hostPart
	if colon := strings.LastIndexByte(hostPart, ':'); colon >= 0 {
		host = hostPart[:colon]
		if !isValidPort(hostPart[colon+1:]) {
			return fmt.Errorf("ssh target %q does not match the allowed [user@]host[:port] shape: invalid port (want 1-5 digits within 1-65535)", target)
		}
	}

	if hasUser && !isAllowListedSegment(user) {
		return fmt.Errorf("ssh target %q does not match the allowed [user@]host[:port] shape: invalid user segment (allow-list a-zA-Z0-9.-_)", target)
	}
	if !isAllowListedSegment(host) {
		return fmt.Errorf("ssh target %q does not match the allowed [user@]host[:port] shape: invalid or missing host segment (allow-list a-zA-Z0-9.-_)", target)
	}
	return nil
}

// validateIngestBind enforces the CC-FR-002 bind rule: the value MUST
// parse as host:port with net.SplitHostPort semantics, the host MUST be
// loopback (127.0.0.1, localhost case-insensitive, or ::1 written as
// [::1]:port), and the port MUST be within 1-65535. A missing host, a
// missing port, a non-numeric or out-of-range port, and any whitespace or
// control character are rejected — the ingest server is intentionally
// never bound off-host.
func validateIngestBind(bind string) error {
	if hasWhitespaceOrControl(bind) {
		return fmt.Errorf("ingest bind %q contains whitespace or control characters", bind)
	}
	host, port, err := net.SplitHostPort(bind)
	if err != nil {
		return fmt.Errorf("invalid ingest bind %q: %w", bind, err)
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("ingest bind host must be loopback (127.0.0.1, localhost, or [::1]), got %q", host)
	}
	if !isValidPort(port) {
		return fmt.Errorf("ingest bind port %q is invalid (want 1-5 digits within 1-65535)", port)
	}
	return nil
}

// validateEmbeddingsEndpoint enforces the FR-001 endpoint rule: the
// value MUST be an http or https URL with a non-empty loopback host
// (localhost, any 127.0.0.0/8 address, or ::1), no userinfo, and no
// whitespace or control characters — values are rejected without silent
// trimming. Unlike the collector ingest endpoint there is no
// https-for-non-loopback carve-out: the host must be loopback, period,
// because sanitized Slack text is POSTed to this endpoint for embedding
// and FR-001 rejects any non-loopback destination with an error naming
// the offending host.
func validateEmbeddingsEndpoint(endpoint string) error {
	if hasWhitespaceOrControl(endpoint) {
		return fmt.Errorf("embeddings endpoint %q contains whitespace or control characters", endpoint)
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("invalid embeddings endpoint %q: %w", endpoint, err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("embeddings endpoint must use the http or https scheme, got %q", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("embeddings endpoint must not contain userinfo (user:pass@)")
	}
	if u.Hostname() == "" {
		return fmt.Errorf("embeddings endpoint has no host")
	}
	if !isEmbeddingsLoopbackHost(u.Hostname()) {
		return fmt.Errorf("embeddings endpoint host must be loopback (localhost, 127.0.0.0/8, or ::1), got %q", u.Hostname())
	}
	return nil
}

// validatePathNoTraversal rejects path values containing a ".." path
// segment (CC-FR-001/CC-FR-002). The value is split on both '/' and '\'
// and any segment exactly equal to ".." is rejected; a ".." substring
// inside a longer segment (for example "a..b") is not a traversal and
// passes. Existence, writability, and canonicalization stay deferred to
// the downstream storage and ingest contracts (#21-#27), which own the
// canonicalized, directory-constrained checks that close SC-003. An empty
// value is allowed (field unset).
func validatePathNoTraversal(field, value string) error {
	if value == "" {
		return nil
	}
	for _, seg := range strings.FieldsFunc(value, isPathSeparator) {
		if seg == ".." {
			return fmt.Errorf("%s %q contains a \"..\" path segment", field, value)
		}
	}
	return nil
}

// isPathSeparator reports whether r is a path separator for the traversal
// check. Both '/' and '\' are treated as separators so Windows-style
// traversal strings cannot smuggle a ".." segment past the guard.
func isPathSeparator(r rune) bool {
	return r == '/' || r == '\\'
}

// isLoopbackHost reports whether host — as returned by net.SplitHostPort,
// with IPv6 brackets stripped — is one of the accepted loopback literals.
func isLoopbackHost(host string) bool {
	if host == "127.0.0.1" || host == "::1" {
		return true
	}
	return strings.EqualFold(host, "localhost")
}

// isEmbeddingsLoopbackHost reports whether host — as returned by
// url.URL.Hostname, with IPv6 brackets stripped — is loopback under the
// broader embeddings rule: the literal name localhost
// (case-insensitive) or any loopback IP, which net.IP.IsLoopback
// defines as the whole 127.0.0.0/8 range plus ::1. It deliberately does
// not reuse isLoopbackHost: that helper's three literals are the
// narrower ingest-bind contract, and widening the shared helper would
// loosen collector and server validation, so each rule keeps its own
// set (data-model.md §3 grants the /8 range to the embeddings endpoint
// only).
func isEmbeddingsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isAllowListedSegment reports whether seg is non-empty and every byte in
// it is within the a-zA-Z0-9.-_ allow-list. The check is deliberately
// byte-wise: any other byte, including every byte of a multi-byte UTF-8
// character, is rejected.
func isAllowListedSegment(seg string) bool {
	if seg == "" {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}

// isValidPort reports whether s is a port literal: one to five ASCII
// digits whose numeric value is within 1-65535. Signs and any other
// non-digit byte are rejected (strconv.Atoi alone would accept a signed
// literal such as "+22").
func isValidPort(s string) bool {
	if len(s) < 1 || len(s) > 5 {
		return false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return n >= 1 && n <= 65535
}

// hasWhitespaceOrControl reports whether s contains any whitespace or
// control character. ingestBind and ingestEndpoint values are rejected —
// never silently trimmed — when this is true; both fields share the same
// whitespace rule (CC-FR-001/CC-FR-002).
func hasWhitespaceOrControl(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ConversationsConfig is the root structure for conversations.json.
type ConversationsConfig struct {
	Conversations []ConversationConfig `json:"conversations"`
}

// ConversationConfig defines a single conversation to export.
type ConversationConfig struct {
	ID           string                  `json:"id"`
	Name         string                  `json:"name"`
	Type         models.ConversationType `json:"type"`
	Export       bool                    `json:"export"`
	Share        bool                    `json:"share"`
	ShareMembers []string                `json:"shareMembers,omitempty"`

	// CollectSince is the first day collect reads, as YYYY-MM-DD in UTC.
	// Empty means the whole history (collect-since FR-001).
	CollectSince string `json:"collectSince,omitempty"`
}

// earliestCollectSince keeps every accepted date at ten-digit Unix seconds,
// so its ts compares with Slack's as a string.
var earliestCollectSince = time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC)

// CollectSinceTS returns CollectSince as the Slack ts of 00:00 UTC on that
// day, or "" when it is unset. A value that is not a YYYY-MM-DD date, is in
// the future, or is before 2002 is an error (collect-since FR-002).
func (c ConversationConfig) CollectSinceTS() (string, error) {
	if c.CollectSince == "" {
		return "", nil
	}
	since, err := time.Parse(time.DateOnly, c.CollectSince)
	if err != nil {
		return "", fmt.Errorf("invalid collectSince %q: must be a YYYY-MM-DD date: %w", c.CollectSince, err)
	}
	if since.Before(earliestCollectSince) {
		return "", fmt.Errorf("invalid collectSince %q: before %s", c.CollectSince, earliestCollectSince.Format(time.DateOnly))
	}
	if since.After(time.Now()) {
		return "", fmt.Errorf("invalid collectSince %q: in the future (dates are UTC)", c.CollectSince)
	}
	return fmt.Sprintf("%d.000000", since.Unix()), nil
}

// PeopleConfig is the root structure for people.json.
type PeopleConfig struct {
	People []PersonConfig `json:"people"`
}

// PersonConfig defines a person's Slack mapping.
type PersonConfig struct {
	SlackID         string `json:"slackId"`
	Email           string `json:"email,omitempty"`
	DisplayName     string `json:"displayName,omitempty"`
	NoNotifications bool   `json:"noNotifications,omitempty"`
	NoShare         bool   `json:"noShare,omitempty"`
}
