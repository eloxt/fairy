package store

import (
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// AdminSystemPromptSettingKey is the system_settings key holding the admin-editable system prompt template config.
const AdminSystemPromptSettingKey = "admin_system_prompt_config"

// AdminSystemPromptConfig represents the persisted JSONB payload for AdminSystemPromptSettingKey.
type AdminSystemPromptConfig struct {
	Template              string     `json:"template"`
	IsDefault             bool       `json:"is_default"`
	Version               int64      `json:"version"`
	ForceEffectiveVersion int64      `json:"force_effective_version"`
	UpdatedBy             string     `json:"updated_by,omitempty"`
	UpdatedByName         string     `json:"updated_by_name,omitempty"`
	UpdatedAt             *time.Time `json:"updated_at,omitempty"`
	SHA256Prefix          string     `json:"sha256_prefix,omitempty"`
}

// AdminSystemPromptUpdate carries an atomic version-checked update to AdminSystemPromptConfig.
type AdminSystemPromptUpdate struct {
	Template         string
	IsDefault        bool
	ApplyImmediately bool
	ExpectedVersion  *int64
	UpdatedBy        string
	UpdatedByName    string
	SHA256Prefix     string
	Now              time.Time
}

// CreateBubbleParams describes an atomic assistant bubble or lazy artifact carrier creation (V2.11).
type CreateBubbleParams struct {
	ID                  string
	UserID              string
	BotID               string
	RunID               string
	ParentUserMessageID string
	TopicSegmentID      *string
	BubbleIndex         int
	IsCarrier           bool
	Content             string
	Status              protocol.MessageStatus
	SentTimezone        string
	TokenCount          int
	Preview             string
	CreatedAt           time.Time
}
