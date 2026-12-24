package protocol

import "time"

type MessageRole string

const (
	MessageRoleUser      MessageRole = "user"
	MessageRoleAssistant MessageRole = "assistant"
)

type MessageStatus string

const (
	MessageStatusStreaming        MessageStatus = "streaming"
	MessageStatusAwaitingApproval MessageStatus = "awaiting_approval"
	MessageStatusCompleted        MessageStatus = "completed"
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
	RecallMeta          *RecallMetaDTO        `json:"recall_meta,omitempty"`
	MemoryEvents        []MemoryEventDTO      `json:"memory_events,omitempty"`
	Attachments         []AttachmentDTO       `json:"attachments,omitempty"`
	Approvals           []ToolApprovalDTO     `json:"approvals,omitempty"`
	TokenCount          int                   `json:"token_count"`
	CreatedAt           time.Time             `json:"created_at"`
	UpdatedAt           time.Time             `json:"updated_at"`
}

type SendMessageRequest struct {
	ClientMsgID      string   `json:"client_msg_id"`
	Content          string   `json:"content"`
	ReplyToMessageID *string  `json:"reply_to_message_id,omitempty"`
	AttachmentIDs    []string `json:"attachment_ids,omitempty"`
}

type SendMessageResponse struct {
	UserMessage      MessageDTO `json:"user_message"`
	AssistantMessage MessageDTO `json:"assistant_message"`
	RunID            string     `json:"run_id"`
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
