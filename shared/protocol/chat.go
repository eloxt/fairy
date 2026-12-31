package protocol

import (
	"encoding/json"
	"strings"
	"time"
)

type MessageRole string

const (
	MessageRoleUser        MessageRole = "user"
	MessageRoleAssistant   MessageRole = "assistant"
	MessageRoleSystemEvent MessageRole = "system_event"
)

type SystemEventType string

const (
	SystemEventScheduleChanged        SystemEventType = "schedule_changed"
	SystemEventEmailAutomationChanged SystemEventType = "email_automation_changed"
)

type ScheduleEventAction string

const (
	ScheduleEventCreated ScheduleEventAction = "created"
	ScheduleEventUpdated ScheduleEventAction = "updated"
	ScheduleEventPaused  ScheduleEventAction = "paused"
	ScheduleEventResumed ScheduleEventAction = "resumed"
	ScheduleEventDeleted ScheduleEventAction = "deleted"
)

type SystemEventDTO struct {
	Type         SystemEventType     `json:"type"`
	Action       ScheduleEventAction `json:"action,omitempty"`
	ScheduleID   string              `json:"schedule_id,omitempty"`
	AutomationID string              `json:"automation_id,omitempty"`
	Title        string              `json:"title,omitempty"`
	Reason       string              `json:"reason,omitempty"`
}

// UnmarshalJSON normalizes legacy "email_automation_created" wire values to
// type = email_automation_changed, action = created.
func (s *SystemEventDTO) UnmarshalJSON(data []byte) error {
	type alias SystemEventDTO
	var aux alias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if string(aux.Type) == "email_automation_created" {
		aux.Type = SystemEventEmailAutomationChanged
		if aux.Action == "" {
			aux.Action = ScheduleEventCreated
		}
	}
	*s = SystemEventDTO(aux)
	return nil
}

type MessageStatus string

const (
	MessageStatusStreaming            MessageStatus = "streaming"
	MessageStatusAwaitingApproval     MessageStatus = "awaiting_approval"
	MessageStatusAwaitingQuestion     MessageStatus = "awaiting_question"
	MessageStatusAwaitingBrowserHuman MessageStatus = "awaiting_browser_human"
	MessageStatusCompleted            MessageStatus = "completed"
	MessageStatusStopped          MessageStatus = "stopped"
	MessageStatusFailed           MessageStatus = "failed"
	MessageStatusSuperseded       MessageStatus = "superseded"
)

type RecallSourceType string

const (
	RecallSourceColdMemory     RecallSourceType = "cold_memory"
	RecallSourceTopicSegment   RecallSourceType = "topic_segment"
	RecallSourceHistoryMessage RecallSourceType = "history_message"
	RecallSourceQuotePair      RecallSourceType = "quote_pair"
)

type RecallItemDTO struct {
	SourceType RecallSourceType `json:"source_type"`
	SourceID   string           `json:"source_id"`
	Scope      MemoryScope      `json:"scope,omitempty"`
	Snippet    string           `json:"snippet"`
	Score      float64          `json:"score,omitempty"`
	CreatedAt  *time.Time       `json:"created_at,omitempty"`
}

type RecallMetaDTO struct {
	Summary             string          `json:"summary"`
	ColdMemoryCount     int             `json:"cold_memory_count"`
	HistorySegmentCount int             `json:"history_segment_count"`
	QuotePairAdded      bool            `json:"quote_pair_added"`
	Items               []RecallItemDTO `json:"items,omitempty"`
}

type MemoryEventDTO struct {
	Action       MemoryRevisionAction `json:"action"`
	Scope        MemoryScope          `json:"scope"`
	MemoryID     *string              `json:"memory_id,omitempty"`
	RevisionID   string               `json:"revision_id"`
	Summary      string               `json:"summary"`
	BlocklistIDs []string             `json:"blocklist_ids,omitempty"`
	CanRevert    bool                 `json:"can_revert"`
}

type QuoteReplyPreviewDTO struct {
	MessageID string      `json:"message_id"`
	Seq       int64       `json:"seq"`
	Role      MessageRole `json:"role"`
	Snippet   string      `json:"snippet"`
	CreatedAt time.Time   `json:"created_at"`
}

type CitationDTO struct {
	Index       int    `json:"index"`
	Title       string `json:"title"`
	Domain      string `json:"domain"`
	URL         string `json:"url"`
	PublishedAt string `json:"published_at,omitempty"`
}

type ToolTraceDTO struct {
	CallID          string        `json:"call_id"`
	ToolName        string        `json:"tool_name,omitempty"`
	SourceKey       string        `json:"source_key,omitempty"`
	RiskLevel       string        `json:"risk_level,omitempty"`
	CapsuleMode     string        `json:"capsule_mode,omitempty"`
	RunningLabel    string        `json:"running_label,omitempty"`
	ActionLabel     string        `json:"action_label,omitempty"`
	StepIndex       int           `json:"step_index,omitempty"`
	Succeeded       bool          `json:"succeeded"`
	ErrorCode       string        `json:"error_code,omitempty"`
	Summary         string        `json:"summary,omitempty"`
	DurationMs      int64         `json:"duration_ms,omitempty"`
	ExitCode        *int          `json:"exit_code,omitempty"`
	LinesAdded      int           `json:"lines_added,omitempty"`
	LinesRemoved    int           `json:"lines_removed,omitempty"`
	DiffPreview     string        `json:"diff_preview,omitempty"`
	OutputPreview   string        `json:"output_preview,omitempty"`
	OutputTruncated bool          `json:"output_truncated,omitempty"`
	RevealPath      string        `json:"reveal_path,omitempty"`
	Citations       []CitationDTO `json:"citations,omitempty"`
}

type MessageDTO struct {
	ID                  string                `json:"id"`
	BotID               string                `json:"bot_id"`
	UserID              string                `json:"user_id"`
	Seq                 int64                 `json:"seq"`
	ClientMsgID         *string               `json:"client_msg_id,omitempty"`
	Role                MessageRole           `json:"role"`
	Content             string                `json:"content"`
	Status              MessageStatus         `json:"status"`
	ReplyToMessageID    *string               `json:"reply_to_message_id,omitempty"`
	ReplyToPreview      *QuoteReplyPreviewDTO `json:"reply_to_preview,omitempty"`
	ParentUserMessageID *string               `json:"parent_user_message_id,omitempty"`
	TopicSegmentID      *string               `json:"topic_segment_id,omitempty"`
	RunID               *string               `json:"run_id,omitempty"`
	BubbleIndex         int                   `json:"bubble_index,omitempty"`
	IsCarrier           bool                  `json:"is_carrier,omitempty"`
	RecallMeta          *RecallMetaDTO        `json:"recall_meta,omitempty"`
	MemoryEvents        []MemoryEventDTO      `json:"memory_events,omitempty"`
	ToolTraces          []ToolTraceDTO        `json:"tool_traces,omitempty"`
	Citations           []CitationDTO         `json:"citations,omitempty"`
	UIBlocks            []UIBlockDTO          `json:"ui_blocks,omitempty"`
	TodoItems           []TodoItemDTO         `json:"todo_items,omitempty"`
	Attachments         []AttachmentDTO       `json:"attachments,omitempty"`
	Approvals           []ToolApprovalDTO     `json:"approvals,omitempty"`
	Questions           []ToolQuestionDTO     `json:"questions,omitempty"`
	BrowserHandoffs     []BrowserHandoffDTO   `json:"browser_handoffs,omitempty"`
	SystemEvent         *SystemEventDTO       `json:"system_event,omitempty"`
	TokenCount          int                   `json:"token_count"`
	CreatedAt           time.Time             `json:"created_at"`
	UpdatedAt           time.Time             `json:"updated_at"`
}

const (
	MaxEphemeralAppNameRunes      = 80
	MaxEphemeralWindowTitleRunes  = 200
	MaxEphemeralBrowserURLRunes   = 512
	MaxEphemeralSelectedTextRunes = 4000
	MaxEphemeralScreenshotBytes   = 2 << 20 // 2 MiB raw JPEG/PNG
)

// EphemeralContextDTO carries single-turn QuickChat desktop context.
// It is strictly memory-only for the current inference turn and NEVER persisted
// to messages, attachments, sync_events, or memories.
type EphemeralContextDTO struct {
	AppName            string `json:"app_name,omitempty"`             // <= 80 runes
	WindowTitle        string `json:"window_title,omitempty"`         // <= 200 runes
	BrowserURL         string `json:"browser_url,omitempty"`          // <= 512 runes
	SelectedText       string `json:"selected_text,omitempty"`        // <= 4000 runes
	ScreenshotBase64   string `json:"screenshot_base64,omitempty"`    // <= 2 MiB raw JPEG/PNG
	ScreenshotMimeType string `json:"screenshot_mime_type,omitempty"` // "image/jpeg" | "image/png"
}

type SendMessageRequest struct {
	ClientMsgID            string               `json:"client_msg_id"`
	Content                string               `json:"content"`
	ReplyToMessageID       *string              `json:"reply_to_message_id,omitempty"`
	AttachmentIDs          []string             `json:"attachment_ids,omitempty"`
	ClientInstanceID       string               `json:"client_instance_id,omitempty"`
	TargetClientInstanceID string               `json:"target_client_instance_id,omitempty"`
	EphemeralContext       *EphemeralContextDTO `json:"ephemeral_context,omitempty"`
}

type SendMessageResponse struct {
	UserMessage              MessageDTO `json:"user_message"`
	AssistantMessage         MessageDTO `json:"assistant_message,omitzero"`
	RunID                    string     `json:"run_id"`
	SupersededMessageIDs     []string   `json:"superseded_message_ids,omitempty"`
	DesktopSelectionRequired bool       `json:"desktop_selection_required,omitempty"`
	OnlineDesktopCount       int        `json:"online_desktop_count,omitempty"`
}

// HasAssistantMessage reports whether AssistantMessage carries a real persisted message.
// In V2.11 send_message mode, SendMessage no longer pre-creates an empty placeholder so
// AssistantMessage is zero-valued (omitted on the wire via omitzero).
func (r SendMessageResponse) HasAssistantMessage() bool {
	return strings.TrimSpace(r.AssistantMessage.ID) != ""
}

// AssistantMessageID returns the trimmed AssistantMessage ID or empty string when omitted.
func (r SendMessageResponse) AssistantMessageID() string {
	return strings.TrimSpace(r.AssistantMessage.ID)
}

type ListMessagesResponse struct {
	Messages      []MessageDTO `json:"messages"`
	HasMoreBefore bool         `json:"has_more_before"`
	HasMoreAfter  bool         `json:"has_more_after"`
}

type StopRunResponse struct {
	RunID         string        `json:"run_id"`
	Status        MessageStatus `json:"status"`
	EmptyCanceled bool          `json:"empty_canceled"`
}

type SearchMessageHitDTO struct {
	Message MessageDTO `json:"message"`
	BotName string     `json:"bot_name"`
	Snippet string     `json:"snippet"`
}

type SearchMessagesResponse struct {
	Query string                `json:"query"`
	Hits  []SearchMessageHitDTO `json:"hits"`
}
