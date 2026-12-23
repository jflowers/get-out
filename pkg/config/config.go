package config

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/jflowers/get-out/pkg/models"
)

// DefaultConfigDir returns the default configuration directory (~/.get-out/).
func DefaultConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".get-out"
	}
	return home + "/.get-out"
}

var (
	// Slack ID patterns
	conversationIDPattern = regexp.MustCompile(`^[CDGW][A-Z0-9]+$`)
	userIDPattern         = regexp.MustCompile(`^U[A-Z0-9]+$`)
	emailPattern          = regexp.MustCompile(`^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}$`)
)

// ValidateSlackURL checks that a URL has an https scheme and belongs to
// slack.com or a *.slack.com subdomain. It returns a descriptive error if
// the URL is invalid.
func ValidateSlackURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("slack workspace URL must use https scheme, got %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("slack workspace URL has no host")
	}
	if host != "slack.com" && !strings.HasSuffix(host, ".slack.com") {
		return fmt.Errorf("slack workspace URL must be slack.com or *.slack.com, got %q", host)
	}
	return nil
}

// validateConversationConfig validates a single conversation config entry.
func validateConversationConfig(c *ConversationConfig) error {
	if c.ID == "" {
		return fmt.Errorf("id is required")
	}
	if !conversationIDPattern.MatchString(c.ID) {
		return fmt.Errorf("invalid conversation id format: %s", c.ID)
	}
	if c.Name == "" {
		return fmt.Errorf("name is required")
	}
	if !isValidConversationType(c.Type) {
		return fmt.Errorf("invalid type: %s", c.Type)
	}
	if _, err := c.CollectSinceTS(); err != nil {
		return err
	}
	return nil
}

// validatePersonConfig validates a single person config entry.
func validatePersonConfig(p *PersonConfig) error {
	if p.SlackID == "" {
		return fmt.Errorf("slackId is required")
	}
	if !userIDPattern.MatchString(p.SlackID) {
		return fmt.Errorf("invalid slackId format: %s", p.SlackID)
	}
	if p.Email != "" && !emailPattern.MatchString(p.Email) {
		return fmt.Errorf("invalid email format: %s", p.Email)
	}

	return nil
}

func isValidConversationType(t models.ConversationType) bool {
	switch t {
	case models.ConversationTypeDM,
		models.ConversationTypeMPIM,
		models.ConversationTypeChannel,
		models.ConversationTypePrivateChannel:
		return true
	}
	return false
}

// FilterByExport returns only conversations where export=true.
func (c *ConversationsConfig) FilterByExport() []ConversationConfig {
	var result []ConversationConfig
	for _, conv := range c.Conversations {
		if conv.Export {
			result = append(result, conv)
		}
	}
	return result
}

// FilterByType returns only conversations of the specified type.
func (c *ConversationsConfig) FilterByType(convType models.ConversationType) []ConversationConfig {
	var result []ConversationConfig
	for _, conv := range c.Conversations {
		if conv.Type == convType {
			result = append(result, conv)
		}
	}
	return result
}

// GetByID returns a conversation config by ID, or nil if not found.
func (c *ConversationsConfig) GetByID(id string) *ConversationConfig {
	for i := range c.Conversations {
		if c.Conversations[i].ID == id {
			return &c.Conversations[i]
		}
	}
	return nil
}

// BuildUserMap creates a map from Slack ID to PersonConfig for quick lookups.
func (p *PeopleConfig) BuildUserMap() map[string]*PersonConfig {
	m := make(map[string]*PersonConfig, len(p.People))
	for i := range p.People {
		m[p.People[i].SlackID] = &p.People[i]
	}
	return m
}

// BuildEmailMap creates a map from email to PersonConfig for sharing lookups.
func (p *PeopleConfig) BuildEmailMap() map[string]*PersonConfig {
	m := make(map[string]*PersonConfig)
	for i := range p.People {
		if p.People[i].Email != "" {
			m[p.People[i].Email] = &p.People[i]
		}

	}
	return m
}
