package protocol

import "time"

type MemoryScope string

const (
	MemoryScopeGlobal MemoryScope = "global"
	MemoryScopeBot    MemoryScope = "bot"
	MemoryScopeAll    MemoryScope = "all"
)

type MemoryTier string

const (
	MemoryTierHot  MemoryTier = "hot"
	MemoryTierCold MemoryTier = "cold"
)

type MemoryStatus string

const (
	MemoryStatusActive     MemoryStatus = "active"
	MemoryStatusExpired    MemoryStatus = "expired"
	MemoryStatusSuperseded MemoryStatus = "superseded"
	MemoryStatusDeleted    MemoryStatus = "deleted"
)

type MemorySource string

const (
	MemorySourceExplicit MemorySource = "explicit"
	MemorySourceAuto     MemorySource = "auto"
	MemorySourceManual   MemorySource = "manual"
)

type MemoryRevisionAction string

const (
	MemoryActionCreate  MemoryRevisionAction = "create"
	MemoryActionUpdate  MemoryRevisionAction = "update"
	MemoryActionDelete  MemoryRevisionAction = "delete"
	MemoryActionArchive MemoryRevisionAction = "archive"
	MemoryActionRestore MemoryRevisionAction = "restore"
	MemoryActionForget  MemoryRevisionAction = "forget"
	MemoryActionRevert  MemoryRevisionAction = "revert"
)

type MemoryRevisionActor string

const (
	MemoryActorUser          MemoryRevisionActor = "user"
	MemoryActorAssistantTool MemoryRevisionActor = "assistant_tool"
	MemoryActorAsyncWorker   MemoryRevisionActor = "async_worker"
)

type MemoryDTO struct {
	ID              string       `json:"id"`
	UserID          string       `json:"user_id"`
	BotID           *string      `json:"bot_id,omitempty"`
	Scope           MemoryScope  `json:"scope"`
	Tier            MemoryTier   `json:"tier"`
	Status          MemoryStatus `json:"status"`
	Content         string       `json:"content"`
	Source          MemorySource `json:"source"`
	SourceMessageID *string      `json:"source_message_id,omitempty"`
	SourceQuote     string       `json:"source_quote,omitempty"`
	IsPinned        bool         `json:"is_pinned"`
	ExpiresAt       *time.Time   `json:"expires_at,omitempty"`
	Version         int          `json:"version"`
	ContentHash     string       `json:"content_hash"`
	TokenEstimate   int          `json:"token_estimate"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

type MemoryBudgetDTO struct {
	UsedTokens        int     `json:"used_tokens"`
	MaxTokens         int     `json:"max_tokens"`
	SoftMaxTokens     int     `json:"soft_max_tokens"`
	UsedCount         int     `json:"used_count"`
	MaxCount          int     `json:"max_count"`
	SoftMaxCount      int     `json:"soft_max_count"`
	UsageRatio        float64 `json:"usage_ratio"`
	Warning           bool    `json:"warning"`
	InSoftBuffer      bool    `json:"in_soft_buffer"`
	AutoExtractPaused bool    `json:"auto_extract_paused"`
}

type ListMemoriesResponse struct {
	Scope    MemoryScope     `json:"scope"`
	BotID    *string         `json:"bot_id,omitempty"`
	Memories []MemoryDTO     `json:"memories"`
	Budget   MemoryBudgetDTO `json:"budget"`
}

type CreateMemoryRequest struct {
	Scope     MemoryScope `json:"scope"`
	BotID     *string     `json:"bot_id,omitempty"`
	Content   string      `json:"content"`
	IsPinned  bool        `json:"is_pinned,omitempty"`
	ExpiresAt *time.Time  `json:"expires_at,omitempty"`
}

type CreateMemoryResponse struct {
	Memory          MemoryDTO         `json:"memory"`
	Revision        MemoryRevisionDTO `json:"revision"`
	RedactedSecrets bool              `json:"redacted_secrets"`
	SoftLengthWarn  bool              `json:"soft_length_warn"`
}

type UpdateMemoryRequest struct {
	Content     *string     `json:"content,omitempty"`
	IsPinned    *bool       `json:"is_pinned,omitempty"`
	ExpiresAt   *time.Time  `json:"expires_at,omitempty"`
	ClearExpiry bool        `json:"clear_expiry,omitempty"`
	Tier        *MemoryTier `json:"tier,omitempty"`
	Version     int         `json:"version"`
}

type MemoryConflictDetails struct {
	ExpectedVersion int       `json:"expected_version"`
	Latest          MemoryDTO `json:"latest"`
}

type MemoryRevisionDTO struct {
	ID                   string               `json:"id"`
	MemoryID             *string              `json:"memory_id,omitempty"`
	UserID               string               `json:"user_id"`
	BotID                *string              `json:"bot_id,omitempty"`
	Action               MemoryRevisionAction `json:"action"`
	BeforeSnapshot       any                  `json:"before_snapshot,omitempty"`
	AfterSnapshot        any                  `json:"after_snapshot,omitempty"`
	BlocklistIDs         []string             `json:"blocklist_ids,omitempty"`
	Actor                MemoryRevisionActor  `json:"actor"`
	TriggerMessageID     *string              `json:"trigger_message_id,omitempty"`
	RevertedByRevisionID *string              `json:"reverted_by_revision_id,omitempty"`
	CreatedAt            time.Time            `json:"created_at"`
}

type ListMemoryRevisionsResponse struct {
	Revisions []MemoryRevisionDTO `json:"revisions"`
}

type RevertMemoryRevisionResponse struct {
	RevertRevision       MemoryRevisionDTO `json:"revert_revision"`
	RestoredMemoryIDs    []string          `json:"restored_memory_ids,omitempty"`
	DeactivatedBlocklist []string          `json:"deactivated_blocklist_ids,omitempty"`
}

type MemoryBlocklistDTO struct {
	ID                 string      `json:"id"`
	UserID             string      `json:"user_id"`
	BotID              *string     `json:"bot_id,omitempty"`
	Scope              MemoryScope `json:"scope"`
	IntentText         string      `json:"intent_text"`
	NormalizedKeywords []string    `json:"normalized_keywords"`
	SourceMessageID    *string     `json:"source_message_id,omitempty"`
	IsActive           bool        `json:"is_active"`
	CreatedAt          time.Time   `json:"created_at"`
	UpdatedAt          time.Time   `json:"updated_at"`
}

type ListMemoryBlocklistResponse struct {
	Items []MemoryBlocklistDTO `json:"items"`
}
