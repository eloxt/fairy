package protocol

import "time"

// SSEEventType enumerates chat run Server-Sent Event names.
type SSEEventType string

const (
	// V1 core run streaming events
	SSEEventRecallMeta    SSEEventType = "recall_meta"
	SSEEventStatus        SSEEventType = "status"
	SSEEventDelta         SSEEventType = "delta"
	SSEEventMessageBubble SSEEventType = "message_bubble"
	SSEEventMemoryEvent   SSEEventType = "memory_event"
	SSEEventUsage       SSEEventType = "usage"
	SSEEventDone        SSEEventType = "done"
	SSEEventStopped     SSEEventType = "stopped"
	SSEEventError       SSEEventType = "error"

	// Reserved V2 / V3+ extension events for tool execution and approvals
	SSEEventToolStart        SSEEventType = "tool_start"
	SSEEventToolProgress     SSEEventType = "tool_progress"
	SSEEventToolEnd          SSEEventType = "tool_end"
	SSEEventApprovalRequired SSEEventType = "approval_required"
	SSEEventUIBlockAdded          SSEEventType = "ui_block_added"
	SSEEventTodoUpdated           SSEEventType = "todo_updated"
	SSEEventQuestionRequired      SSEEventType = "question_required"
	SSEEventBrowserHandoffRequired SSEEventType = "browser_handoff_required"
	SSEEventBrowserHandoffUpdated  SSEEventType = "browser_handoff_updated"
)

type SSEEnvelope struct {
	ID        string       `json:"id,omitempty"`
	Event     SSEEventType `json:"event"`
	RunID     string       `json:"run_id"`
	Timestamp time.Time    `json:"timestamp"`
	Data      any          `json:"data"`
}

type SSEDeltaPayload struct {
	Text string `json:"text"`
	Seq  int64  `json:"seq,omitempty"`
}

// SSEMessageBubblePayload carries a completed assistant bubble delivered via the V2.11 send_message tool.
type SSEMessageBubblePayload struct {
	Message             MessageDTO `json:"message"`
	RunID               string     `json:"run_id"`
	ParentUserMessageID string     `json:"parent_user_message_id,omitempty"`
	BubbleIndex         int        `json:"bubble_index"`
	HasMoreToolWork     bool       `json:"has_more_tool_work,omitempty"`
}

// SSEStatusPayload carries a transient natural-language status line for the Bot avatar Shimmer row (V2.4.1).
// An empty Text ("") instructs the client to clear any active Shimmer status immediately.
type SSEStatusPayload struct {
	BotID     string `json:"bot_id"`
	MessageID string `json:"message_id"`
	Text      string `json:"text"`
}

type SSEUsagePayload struct {
	ModelID          *string       `json:"model_id,omitempty"`
	Provider         string        `json:"provider"`
	ModelName        string        `json:"model_name"`
	CallType         UsageCallType `json:"call_type"`
	InputTokens      int64         `json:"input_tokens"`
	CacheWriteTokens int64         `json:"cache_write_tokens"`
	CacheReadTokens  int64         `json:"cache_read_tokens"`
	OutputTokens     int64         `json:"output_tokens"`
	CostUSDMicros    int64         `json:"cost_usd_micros"`
}

type SSEDonePayload struct {
	Message            MessageDTO   `json:"message"`
	Messages           []MessageDTO `json:"messages,omitempty"`
	BubbleCount        int          `json:"bubble_count,omitempty"`
	SuppressedNoOutput bool         `json:"suppressed_no_output,omitempty"`
}

type SSEStoppedPayload struct {
	Message       *MessageDTO `json:"message,omitempty"`
	EmptyCanceled bool        `json:"empty_canceled"`
	BubbleCount   int         `json:"bubble_count,omitempty"`
}

type SSEErrorPayload struct {
	Code                 ErrorCode `json:"code"`
	Message              string    `json:"message"`
	Retryable            bool      `json:"retryable"`
	PreservedBubbleCount int       `json:"preserved_bubble_count,omitempty"`
}

// Reserved V2 / V3+ tool & sandbox approval payloads.

type SSEToolStartPayload struct {
	CallID        string         `json:"call_id"`
	ToolName      string         `json:"tool_name"`
	Provider      string         `json:"provider,omitempty"`
	SourceKey     string         `json:"source_key,omitempty"`
	DisplayStatus string         `json:"display_status,omitempty"`
	RiskLevel     string         `json:"risk_level,omitempty"`
	CapsuleMode   string         `json:"capsule_mode,omitempty"`
	RunningLabel  string         `json:"running_label,omitempty"`
	ActionLabel   string         `json:"action_label,omitempty"`
	StepIndex     int            `json:"step_index,omitempty"`
	Input         map[string]any `json:"input,omitempty"`
}

type SSEToolProgressPayload struct {
	CallID     string `json:"call_id"`
	ApprovalID string `json:"approval_id,omitempty"`
	ToolName   string `json:"tool_name"`
	Status     string `json:"status"`
	Message    string `json:"message,omitempty"`
	OutputTail string `json:"output_tail,omitempty"`
	ElapsedMs  int64  `json:"elapsed_ms,omitempty"`
	Percent    *int   `json:"percent,omitempty"`
}

type SSEToolEndPayload struct {
	CallID          string        `json:"call_id"`
	ToolName        string        `json:"tool_name"`
	SourceKey       string        `json:"source_key,omitempty"`
	RiskLevel       string        `json:"risk_level,omitempty"`
	CapsuleMode     string        `json:"capsule_mode,omitempty"`
	RunningLabel    string        `json:"running_label,omitempty"`
	ActionLabel     string        `json:"action_label,omitempty"`
	StepIndex       int           `json:"step_index,omitempty"`
	Succeeded       bool          `json:"succeeded"`
	ErrorCode       string        `json:"error_code,omitempty"`
	Summary         string        `json:"summary,omitempty"`
	Output          any           `json:"output,omitempty"`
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

type SSEApprovalRequiredPayload struct {
	ApprovalID string           `json:"approval_id"`
	CallID     string           `json:"call_id"`
	ToolName   string           `json:"tool_name"`
	Action     string           `json:"action"`
	RiskLevel  string           `json:"risk_level,omitempty"`
	Details    map[string]any   `json:"details,omitempty"`
	ExpiresAt  *time.Time       `json:"expires_at,omitempty"`
	MessageID  string           `json:"message_id,omitempty"`
	Approval   *ToolApprovalDTO `json:"approval,omitempty"`
}

type SSEUIBlockAddedPayload struct {
	MessageID string     `json:"message_id,omitempty"`
	Block     UIBlockDTO `json:"block"`
}

type SSETodoUpdatedPayload struct {
	MessageID string        `json:"message_id,omitempty"`
	Items     []TodoItemDTO `json:"items"`
}

type SSEQuestionRequiredPayload struct {
	QuestionID string           `json:"question_id"`
	CallID     string           `json:"call_id"`
	MessageID  string           `json:"message_id,omitempty"`
	ExpiresAt  *time.Time       `json:"expires_at,omitempty"`
	Question   *ToolQuestionDTO `json:"question,omitempty"`
}

type SSEBrowserHandoffRequiredPayload struct {
	HandoffID    string             `json:"handoff_id"`
	CallID       string             `json:"call_id"`
	MessageID    string             `json:"message_id,omitempty"`
	Kind         BrowserHandoffKind `json:"kind"`
	Reason       string             `json:"reason,omitempty"`
	URLAtPause   string             `json:"url_at_pause,omitempty"`
	SessionEpoch int                `json:"session_epoch"`
	ExpiresAt    *time.Time         `json:"expires_at,omitempty"`
	Handoff      *BrowserHandoffDTO `json:"handoff,omitempty"`
}
