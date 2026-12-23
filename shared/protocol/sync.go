package protocol

import "time"

type SyncEntityType string

const (
	SyncEntityBot       SyncEntityType = "bot"
	SyncEntityMessage   SyncEntityType = "message"
	SyncEntityMemory    SyncEntityType = "memory"
	SyncEntityBlocklist SyncEntityType = "blocklist"
	SyncEntityUserState SyncEntityType = "user_state"
)

type SyncOp string

const (
	SyncOpUpsert SyncOp = "upsert"
	SyncOpDelete SyncOp = "delete"
)

type SyncEventDTO struct {
	ChangeSeq  int64          `json:"change_seq"`
	UserID     string         `json:"user_id"`
	EntityType SyncEntityType `json:"entity_type"`
	EntityID   string         `json:"entity_id"`
	Op         SyncOp         `json:"op"`
	Payload    any            `json:"payload,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
}

type SyncBootstrapResponse struct {
	User           UserDTO     `json:"user"`
	Bots           []BotDTO    `json:"bots"`
	Models         []ModelDTO  `json:"models"`
	GlobalMemories []MemoryDTO `json:"global_memories"`
	ChangeSeq      int64       `json:"change_seq"`
	ServerTime     time.Time   `json:"server_time"`
}

type SyncChangesResponse struct {
	Events      []SyncEventDTO `json:"events"`
	LatestSeq   int64          `json:"latest_seq"`
	HasMore     bool           `json:"has_more"`
	ResetNeeded bool           `json:"reset_needed,omitempty"`
}

// UserEventType enumerates user-level realtime SSE events (/v1/sync/events).
type UserEventType string

const (
	UserEventBotUpdated     UserEventType = "bot_updated"
	UserEventRunStarted     UserEventType = "run_started"
	UserEventRunFinished    UserEventType = "run_finished"
	UserEventMessageCreated UserEventType = "message_created"
	UserEventMemoryChanged  UserEventType = "memory_changed"
	UserEventAccountRevoked UserEventType = "account_revoked"
)

type UserEventEnvelope struct {
	Event     UserEventType `json:"event"`
	UserID    string        `json:"user_id"`
	ChangeSeq int64         `json:"change_seq,omitempty"`
	Timestamp time.Time     `json:"timestamp"`
	Data      any           `json:"data,omitempty"`
}

type BotUpdatedEventData struct {
	BotID   string  `json:"bot_id"`
	Deleted bool    `json:"deleted,omitempty"`
	Bot     *BotDTO `json:"bot,omitempty"`
}

type RunStartedEventData struct {
	BotID              string `json:"bot_id"`
	RunID              string `json:"run_id"`
	AssistantMessageID string `json:"assistant_message_id"`
}

type RunFinishedEventData struct {
	BotID              string        `json:"bot_id"`
	RunID              string        `json:"run_id"`
	AssistantMessageID string        `json:"assistant_message_id,omitempty"`
	Status             MessageStatus `json:"status"`
	Preview            string        `json:"preview,omitempty"`
}

type MessageCreatedEventData struct {
	BotID   string     `json:"bot_id"`
	Message MessageDTO `json:"message"`
}

type MemoryChangedEventData struct {
	Scope      MemoryScope          `json:"scope"`
	BotID      *string              `json:"bot_id,omitempty"`
	Action     MemoryRevisionAction `json:"action"`
	MemoryID   *string              `json:"memory_id,omitempty"`
	RevisionID string               `json:"revision_id,omitempty"`
}

type AccountRevokedEventData struct {
	Reason       string     `json:"reason"`
	Status       UserStatus `json:"status"`
	TokenVersion int        `json:"token_version"`
}
