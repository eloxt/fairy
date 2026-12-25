package protocol

import "time"

// SSEEventType enumerates chat run Server-Sent Event names.
type SSEEventType string

const (
	// V1 core run streaming events
	SSEEventRecallMeta  SSEEventType = "recall_meta"
	SSEEventDelta       SSEEventType = "delta"
	SSEEventMemoryEvent SSEEventType = "memory_event"
	SSEEventUsage       SSEEventType = "usage"
	SSEEventDone        SSEEventType = "done"
	SSEEventStopped     SSEEventType = "stopped"
	SSEEventError       SSEEventType = "error"

	// Reserved V2 / V3+ extension events for tool execution and approvals
	SSEEventToolStart        SSEEventType = "tool_start"
	SSEEventToolProgress     SSEEventType = "tool_progress"
	SSEEventToolEnd          SSEEventType = "tool_end"
	SSEEventApprovalRequired SSEEventType = "approval_required"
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
	Message MessageDTO `json:"message"`
}

type SSEStoppedPayload struct {
	Message       *MessageDTO `json:"message,omitempty"`
	EmptyCanceled bool        `json:"empty_canceled"`
}

type SSEErrorPayload struct {
	Code      ErrorCode `json:"code"`
	Message   string    `json:"message"`
	Retryable bool      `json:"retryable"`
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
	CallID   string `json:"call_id"`
	ToolName string `json:"tool_name"`
	Status   string `json:"status"`
	Message  string `json:"message,omitempty"`
	Percent  *int   `json:"percent,omitempty"`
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
	Summary         string        `json:"summary,omitempty"`
	Output          any           `json:"output,omitempty"`
	DurationMs      int64         `json:"duration_ms,omitempty"`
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
