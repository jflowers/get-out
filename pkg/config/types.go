// Package config handles configuration file loading and validation.
package config

import "github.com/jflowers/get-out/pkg/models"

// DefaultOllamaEndpoint is the default Ollama REST API endpoint.
const DefaultOllamaEndpoint = "http://localhost:11434"

// DefaultOllamaModel is the default model for sensitivity classification.
const DefaultOllamaModel = "granite-guardian:8b"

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

	// Model is the Ollama model to use for classification.
	// Default: "granite-guardian:8b"
	Model string `json:"model,omitempty"`
}

// Settings is the root structure for settings.json.
// It contains application-wide configuration options.
type Settings struct {
	// FolderID is the Google Drive folder ID used by default for exports.
	// Deprecated: Drive removed in #19, retained for migration warning only.
	FolderID string `json:"folder_id,omitempty"`

	// Slack configuration
	SlackWorkspaceURL string `json:"slackWorkspaceUrl,omitempty"`

	// Logging
	LogLevel string `json:"logLevel,omitempty"`

	// Ollama configuration for sensitivity filtering (optional).
	// When nil or Enabled is false, sensitivity filtering is disabled.
	Ollama *OllamaConfig `json:"ollama,omitempty"`
}

// DefaultSettings returns settings with default values.
func DefaultSettings() *Settings {
	return &Settings{
		SlackWorkspaceURL: "https://app.slack.com",
		LogLevel:          "INFO",
	}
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
