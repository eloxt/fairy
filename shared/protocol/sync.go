package protocol

import "time"

type SyncEntityType string

const (
	SyncEntityBot        SyncEntityType = "bot"
	SyncEntityBotSection SyncEntityType = "bot_section"
	SyncEntityMessage    SyncEntityType = "message"
	SyncEntityMemory     SyncEntityType = "memory"
	SyncEntityBlocklist  SyncEntityType = "blocklist"
	SyncEntityUserState  SyncEntityType = "user_state"
	SyncEntityConnection SyncEntityType = "connection"
	SyncEntityApproval   SyncEntityType = "approval"
	SyncEntityQuestion        SyncEntityType = "question"
	SyncEntitySchedule        SyncEntityType = "schedule"
	SyncEntityEmailAutomation SyncEntityType = "email_automation"
	SyncEntityBrowserHandoff  SyncEntityType = "browser_handoff"
	SyncEntitySkill           SyncEntityType = "skill"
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
	User           UserDTO         `json:"user"`
	Bots           []BotDTO        `json:"bots"`
	BotSections    []BotSectionDTO `json:"bot_sections"`
	Models         []ModelDTO      `json:"models"`
	GlobalMemories []MemoryDTO     `json:"global_memories"`
	ChangeSeq      int64           `json:"change_seq"`
	ServerTime     time.Time       `json:"server_time"`
}

type SyncChangesResponse struct {
	Events      []SyncEventDTO `json:"events"`
	LatestSeq   int64          `json:"latest_seq"`
	HasMore     bool           `json:"has_more"`
	ResetNeeded bool           `json:"reset_needed,omitempty"`
}

const (
	// HeaderFairyClientPlatform identifies the client platform on realtime SSE streams
	// ("ios" | "android" | "macos" | "windows" | "linux").
	HeaderFairyClientPlatform = "X-Fairy-Client-Platform"
)

// UserEventType enumerates user-level realtime SSE events (/v1/sync/events).
type UserEventType string

const (
	UserEventBotUpdated            UserEventType = "bot_updated"
	UserEventBotSectionUpdated     UserEventType = "bot_section_updated"
	UserEventRunStarted            UserEventType = "run_started"
	UserEventRunFinished           UserEventType = "run_finished"
	UserEventMessageCreated        UserEventType = "message_created"
	UserEventMemoryChanged         UserEventType = "memory_changed"
	UserEventUserUpdated           UserEventType = "user_updated"
	UserEventAccountRevoked        UserEventType = "account_revoked"
	UserEventConnectionUpdated     UserEventType = "connection_updated"
	UserEventApprovalUpdated       UserEventType = "approval_updated"
	UserEventApprovalProgress      UserEventType = "approval_progress"
	UserEventQuestionUpdated       UserEventType = "question_updated"
	UserEventScheduleUpdated        UserEventType = "schedule_updated"
	UserEventScheduleTriggered      UserEventType = "schedule_triggered"
	UserEventEmailAutomationUpdated UserEventType = "email_automation_updated"
	UserEventDesktopDevicesChanged  UserEventType = "desktop_devices_changed"
	UserEventBrowserHandoffUpdated  UserEventType = "browser_handoff_updated"
	UserEventBotSkillsUpdated       UserEventType = "bot_skills_updated"
)

type UserEventEnvelope struct {
	Event     UserEventType `json:"event"`
	UserID    string        `json:"user_id"`
	ChangeSeq int64         `json:"change_seq,omitempty"`
	Timestamp time.Time     `json:"timestamp"`
	Data      any           `json:"data,omitempty"`
}

type BotUpdatedEventData struct {
	BotID     string   `json:"bot_id,omitempty"`
	Deleted   bool     `json:"deleted,omitempty"`
	Reordered bool     `json:"reordered,omitempty"`
	Bot       *BotDTO  `json:"bot,omitempty"`
	Bots      []BotDTO `json:"bots,omitempty"`
}

type BotSectionUpdatedEventData struct {
	SectionID string          `json:"section_id,omitempty"`
	Deleted   bool            `json:"deleted,omitempty"`
	Reordered bool            `json:"reordered,omitempty"`
	Section   *BotSectionDTO  `json:"section,omitempty"`
	Sections  []BotSectionDTO `json:"sections,omitempty"`
}

type RunStartedEventData struct {
	BotID              string `json:"bot_id"`
	RunID              string `json:"run_id"`
	UserMessageID      string `json:"user_message_id,omitempty"`
	AssistantMessageID string `json:"assistant_message_id,omitempty"`
}

// RunFinishedReason distinguishes genuine turn completion from defensive state resets.
type RunFinishedReason string

const (
	RunFinishedReasonCompleted RunFinishedReason = "completed"
	RunFinishedReasonStopped   RunFinishedReason = "stopped"
	RunFinishedReasonFailed    RunFinishedReason = "failed"
	RunFinishedReasonReset     RunFinishedReason = "reset"
)

type RunFinishedEventData struct {
	BotID               string            `json:"bot_id"`
	RunID               string            `json:"run_id"`
	AssistantMessageID  string            `json:"assistant_message_id,omitempty"`
	Status              MessageStatus     `json:"status"`
	Reason              RunFinishedReason `json:"reason,omitempty"`
	Preview             string            `json:"preview,omitempty"`
	BubbleCount         int               `json:"bubble_count,omitempty"`
	NotificationSummary string            `json:"notification_summary,omitempty"`
	SuppressedNoOutput  bool              `json:"suppressed_no_output,omitempty"`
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

type UserUpdatedEventData struct {
	User UserDTO `json:"user"`
}

type AccountRevokedEventData struct {
	Reason          string     `json:"reason"`
	Status          UserStatus `json:"status"`
	TokenVersion    int        `json:"token_version"`
	TargetSessionID string     `json:"target_session_id,omitempty"`
	ExceptSessionID string     `json:"except_session_id,omitempty"`
}

type ConnectionUpdatedEventData struct {
	Kind           string `json:"kind"` // "oauth" | "mcp_global" | "mcp_user" | "bot_override" | "policy" | "email"
	SourceKey      string `json:"source_key,omitempty"`
	AppID          string `json:"app_id,omitempty"`
	MCPServerID    string `json:"mcp_server_id,omitempty"`
	EmailAccountID string `json:"email_account_id,omitempty"`
	BotID          string `json:"bot_id,omitempty"`
	Status         string `json:"status,omitempty"`
}

type ApprovalUpdatedEventData struct {
	BotID     string          `json:"bot_id"`
	MessageID string          `json:"message_id"`
	Approval  ToolApprovalDTO `json:"approval"`
}

type ApprovalProgressEventData struct {
	BotID      string `json:"bot_id"`
	MessageID  string `json:"message_id"`
	ApprovalID string `json:"approval_id"`
	CallID     string `json:"call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	Status     string `json:"status"`
	Message    string `json:"message,omitempty"`
	OutputTail string `json:"output_tail,omitempty"`
	ElapsedMs  int64  `json:"elapsed_ms,omitempty"`
	Percent    *int   `json:"percent,omitempty"`
}

type QuestionUpdatedEventData struct {
	BotID     string          `json:"bot_id"`
	MessageID string          `json:"message_id"`
	Question  ToolQuestionDTO `json:"question"`
}

type ScheduleUpdatedEventData struct {
	ScheduleID string       `json:"schedule_id"`
	BotID      string       `json:"bot_id"`
	Deleted    bool         `json:"deleted,omitempty"`
	Schedule   *ScheduleDTO `json:"schedule,omitempty"`
}

type ScheduleTriggeredEventData struct {
	BotID         string  `json:"bot_id"`
	BotName       string  `json:"bot_name"`
	ScheduleID    string  `json:"schedule_id"`
	ScheduleTitle string  `json:"schedule_title,omitempty"`
	ScheduleRunID string  `json:"schedule_run_id"`
	MessageID     string  `json:"message_id,omitempty"`
	ApprovalID    *string `json:"approval_id,omitempty"`
	Preview       string  `json:"preview"`
	LateNoticed   bool    `json:"late_noticed,omitempty"`
}

type DesktopDevicesChangedEventData struct {
	Devices []ClientDeviceDTO `json:"devices"`
}

type BrowserHandoffUpdatedEventData struct {
	BotID     string            `json:"bot_id"`
	MessageID string            `json:"message_id"`
	Handoff   BrowserHandoffDTO `json:"handoff"`
}
