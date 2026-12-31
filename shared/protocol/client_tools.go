package protocol

import (
	"encoding/json"
	"time"
)

const (
	// HeaderFairyClientInstanceID identifies a specific desktop client device instance
	// across WebSocket connections and chat/question/approval HTTP requests.
	HeaderFairyClientInstanceID = "X-Fairy-Client-Instance-ID"
)

// ClientPermissionMode controls how desktop L2 write tools are gated.
type ClientPermissionMode string

const (
	ClientPermissionTiered   ClientPermissionMode = "tiered"
	ClientPermissionAllowAll ClientPermissionMode = "allow_all"
)

func (m ClientPermissionMode) Normalize() ClientPermissionMode {
	if m == ClientPermissionAllowAll {
		return ClientPermissionAllowAll
	}
	return ClientPermissionTiered
}

// ClientCapabilitiesDTO is the zero-privacy capability manifest reported by a desktop client.
// It strictly omits any absolute filesystem paths; only counts and sanitized top-level aliases are allowed.
type ClientCapabilitiesDTO struct {
	InstanceID           string               `json:"instance_id,omitempty"`
	DeviceName           string               `json:"device_name,omitempty"`
	Platform             string               `json:"platform,omitempty"` // "macos" | "windows" | "linux"
	AppVersion           string               `json:"app_version,omitempty"`
	PermissionMode       ClientPermissionMode `json:"permission_mode,omitempty"`
	ConfirmHighRiskShell bool                 `json:"confirm_high_risk_shell,omitempty"`

	UIRich          bool `json:"ui_rich,omitempty"`
	AskUserQuestion bool `json:"ask_user_question,omitempty"`
	TodoWrite       bool `json:"todo_write,omitempty"`
	ScreenCapture   bool `json:"screen_capture,omitempty"`
	ClipboardRead   bool `json:"clipboard_read,omitempty"`
	ClipboardWrite  bool `json:"clipboard_write,omitempty"`
	OpenResource    bool `json:"open_resource,omitempty"`
	FileRead        bool `json:"file_read,omitempty"`
	FileWrite       bool `json:"file_write,omitempty"`
	ShellExec       bool `json:"shell_exec,omitempty"`

	BrowserAutomation       bool   `json:"browser_automation,omitempty"`
	BrowserEngine           string `json:"browser_engine,omitempty"`
	BrowserMode             string `json:"browser_mode,omitempty"`
	BrowserRuntimeInstalled bool   `json:"browser_runtime_installed,omitempty"`

	AuthorizedDirCount   int      `json:"authorized_dir_count,omitempty"`
	AuthorizedDirAliases []string `json:"authorized_dir_aliases,omitempty"`
}

// ClientDeviceCapabilitiesDTO exposes boolean-only capability flags for an online desktop device.
// It intentionally contains zero filesystem paths or workspace aliases.
type ClientDeviceCapabilitiesDTO struct {
	UIRich          bool `json:"ui_rich,omitempty"`
	AskUserQuestion bool `json:"ask_user_question,omitempty"`
	TodoWrite       bool `json:"todo_write,omitempty"`
	ScreenCapture   bool `json:"screen_capture,omitempty"`
	ClipboardRead   bool `json:"clipboard_read,omitempty"`
	ClipboardWrite  bool `json:"clipboard_write,omitempty"`
	OpenResource    bool `json:"open_resource,omitempty"`
	FileRead        bool `json:"file_read,omitempty"`
	FileWrite       bool `json:"file_write,omitempty"`
	ShellExec       bool `json:"shell_exec,omitempty"`

	BrowserAutomation       bool   `json:"browser_automation,omitempty"`
	BrowserEngine           string `json:"browser_engine,omitempty"`
	BrowserMode             string `json:"browser_mode,omitempty"`
	BrowserRuntimeInstalled bool   `json:"browser_runtime_installed,omitempty"`
}

// ClientDeviceDTO is a sanitized online desktop device descriptor for cross-device discovery.
type ClientDeviceDTO struct {
	InstanceID         string                      `json:"instance_id"`
	DeviceName         string                      `json:"device_name"`
	Platform           string                      `json:"platform,omitempty"`
	AppVersion         string                      `json:"app_version,omitempty"`
	PermissionMode     ClientPermissionMode        `json:"permission_mode,omitempty"`
	ConnectedAt        time.Time                   `json:"connected_at"`
	LastSeenAt         time.Time                   `json:"last_seen_at"`
	AuthorizedDirCount int                         `json:"authorized_dir_count,omitempty"`
	Capabilities       ClientDeviceCapabilitiesDTO `json:"capabilities"`
}

// ListClientDevicesResponse is returned by GET /v1/client-tools/devices.
type ListClientDevicesResponse struct {
	Devices []ClientDeviceDTO `json:"devices"`
}

// WSMessageType enumerates application frames over GET /v1/client-tools/ws.
type WSMessageType string

const (
	WSMsgHello              WSMessageType = "hello"
	WSMsgHelloAck           WSMessageType = "hello_ack"
	WSMsgCapabilitiesUpdate WSMessageType = "capabilities_update"
	WSMsgHeartbeat          WSMessageType = "heartbeat"
	WSMsgHeartbeatAck       WSMessageType = "heartbeat_ack"
	WSMsgToolInvoke         WSMessageType = "tool_invoke"
	WSMsgToolProgress       WSMessageType = "tool_progress"
	WSMsgToolResult         WSMessageType = "tool_result"
	WSMsgToolCancel         WSMessageType = "tool_cancel"
	WSMsgBrowserSessionEvent WSMessageType = "browser_session_event"
	WSMsgBrowserQRRequest    WSMessageType = "browser_qr_request"
	WSMsgBrowserQRResponse   WSMessageType = "browser_qr_response"
)

// WSClientEnvelope is the JSON frame exchanged over the cloud-client WebSocket channel.
type WSClientEnvelope struct {
	Type      WSMessageType   `json:"type"`
	CallID    string          `json:"call_id,omitempty"`
	Timestamp *time.Time      `json:"timestamp,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

type WSHelloPayload struct {
	Capabilities ClientCapabilitiesDTO `json:"capabilities"`
}

type WSHelloAckPayload struct {
	InstanceID        string    `json:"instance_id"`
	ServerTime        time.Time `json:"server_time"`
	HeartbeatInterval int       `json:"heartbeat_interval_seconds"`
	PresenceTTL       int       `json:"presence_ttl_seconds"`
}

type WSHeartbeatPayload struct {
	Capabilities *ClientCapabilitiesDTO `json:"capabilities,omitempty"`
}

const (
	WSToolInvokeModeDryRunDiff = "dry_run_diff"
	WSToolInvokeModeCommit     = "commit"
)

type WSToolInvokePayload struct {
	CallID         string               `json:"call_id"`
	ApprovalID     string               `json:"approval_id,omitempty"`
	ApprovalToken  string               `json:"approval_token,omitempty"`
	BotID          string               `json:"bot_id,omitempty"`
	RunID          string               `json:"run_id,omitempty"`
	ToolName       string               `json:"tool_name"`
	Mode           string               `json:"mode,omitempty"` // "" | "dry_run_diff" | "commit"
	ExpectedHash   string               `json:"expected_hash,omitempty"`
	Arguments      json.RawMessage      `json:"arguments,omitempty"`
	TimeoutMs      int                  `json:"timeout_ms,omitempty"`
	PermissionMode ClientPermissionMode `json:"permission_mode,omitempty"`
	SessionEpoch   *int                 `json:"session_epoch,omitempty"`
}

type WSToolProgressPayload struct {
	CallID     string `json:"call_id"`
	ApprovalID string `json:"approval_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	Status     string `json:"status,omitempty"`
	Message    string `json:"message,omitempty"`
	OutputTail string `json:"output_tail,omitempty"`
	ElapsedMs  int64  `json:"elapsed_ms,omitempty"`
	Percent    *int   `json:"percent,omitempty"`
}

type WSToolResultPayload struct {
	CallID          string         `json:"call_id"`
	ApprovalID      string         `json:"approval_id,omitempty"`
	ToolName        string         `json:"tool_name,omitempty"`
	OK              bool           `json:"ok"`
	ErrorCode       string         `json:"error_code,omitempty"`
	ErrorMessage    string         `json:"error_message,omitempty"`
	Summary         string         `json:"summary,omitempty"`
	Content         string         `json:"content,omitempty"`
	MediaType       string         `json:"media_type,omitempty"`
	ImageBase64     string         `json:"image_base64,omitempty"`
	RegionActual    string         `json:"region_actual,omitempty"`
	FallbackNote    string         `json:"fallback_note,omitempty"`
	OperationKind   string         `json:"operation_kind,omitempty"` // "create" | "edit" | "overwrite"
	TargetRelPath   string         `json:"target_rel_path,omitempty"`
	LinesAdded      int            `json:"lines_added,omitempty"`
	LinesRemoved    int            `json:"lines_removed,omitempty"`
	DiffTotalLines  int            `json:"diff_total_lines,omitempty"`
	DiffPreview     string         `json:"diff_preview,omitempty"`
	ExpectedHash    string         `json:"expected_hash,omitempty"`
	ExitCode        *int           `json:"exit_code,omitempty"`
	SessionID       string         `json:"session_id,omitempty"`
	ShellRiskTier   string         `json:"shell_risk_tier,omitempty"`
	OutputPreview   string         `json:"output_preview,omitempty"`
	OutputTruncated bool           `json:"output_truncated,omitempty"`
	RevealPath      string         `json:"reveal_path,omitempty"`
	UIMeta          map[string]any `json:"ui_meta,omitempty"`
	DurationMs      int64          `json:"duration_ms,omitempty"`
}

type WSToolCancelPayload struct {
	CallID     string `json:"call_id"`
	ApprovalID string `json:"approval_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// --- Native UI Blocks (ui_chart / ui_widget) ---

type UIBlockType string

const (
	UIBlockTypeChart  UIBlockType = "chart"
	UIBlockTypeWidget UIBlockType = "widget"
)

type UIChartType string

const (
	UIChartTypeBar  UIChartType = "bar"
	UIChartTypeLine UIChartType = "line"
	UIChartTypePie  UIChartType = "pie"
)

// ValidChartSemanticTones defines the V5.1 6-color semantic chart palette.
var ValidChartSemanticTones = []string{
	"emerald",
	"cobalt",
	"amber",
	"violet",
	"cyan",
	"rose",
}

type UIChartSeries struct {
	Name         string    `json:"name"`
	Values       []float64 `json:"values"`
	SemanticTone string    `json:"semantic_tone,omitempty"`
}

type UIChartSpec struct {
	ChartType   UIChartType     `json:"chart_type"`
	Title       string          `json:"title"`
	Subtitle    string          `json:"subtitle,omitempty"`
	Unit        string          `json:"unit,omitempty"`
	Labels      []string        `json:"labels"`
	Series      []UIChartSeries `json:"series"`
	Donut       *bool           `json:"donut,omitempty"`
	CenterLabel string          `json:"center_label,omitempty"`
	CenterValue string          `json:"center_value,omitempty"`
	ShowArea    bool            `json:"show_area,omitempty"`
	Stacked     bool            `json:"stacked,omitempty"`
}

type UIWidgetType string

const (
	UIWidgetMetrics     UIWidgetType = "metrics"
	UIWidgetComparison  UIWidgetType = "comparison"
	UIWidgetSummaryCard UIWidgetType = "summary_card"
	UIWidgetChecklist   UIWidgetType = "checklist"
)

type UIMetricItem struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Delta string `json:"delta,omitempty"`
	Trend string `json:"trend,omitempty"` // "up" | "down" | "neutral" | ""
	Hint  string `json:"hint,omitempty"`
}

type UIComparisonOption struct {
	Name        string   `json:"name"`
	Values      []string `json:"values"`
	Recommended bool     `json:"recommended,omitempty"`
	Badge       string   `json:"badge,omitempty"`
}

type UIComparisonData struct {
	Dimensions []string             `json:"dimensions"`
	Options    []UIComparisonOption `json:"options"`
}

type UISummaryAction struct {
	Type    string `json:"type"` // "copy" | "open_url"
	Label   string `json:"label"`
	Payload string `json:"payload"`
}

type UISummaryCardData struct {
	IconID   string            `json:"icon_id"`
	Title    string            `json:"title"`
	Subtitle string            `json:"subtitle,omitempty"`
	Tags     []string          `json:"tags,omitempty"`
	Bullets  []string          `json:"bullets"`
	Actions  []UISummaryAction `json:"actions,omitempty"`
}

type UIChecklistItem struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	Checked bool   `json:"checked,omitempty"`
	Note    string `json:"note,omitempty"`
}

type UIChecklistData struct {
	Title         string            `json:"title"`
	Items         []UIChecklistItem `json:"items"`
	AllowSyncBack bool              `json:"allow_sync_back,omitempty"`
}

type UIWidgetSpec struct {
	WidgetType  UIWidgetType       `json:"widget_type"`
	Title       string             `json:"title,omitempty"`
	Metrics     []UIMetricItem     `json:"metrics,omitempty"`
	Comparison  *UIComparisonData  `json:"comparison,omitempty"`
	SummaryCard *UISummaryCardData `json:"summary_card,omitempty"`
	Checklist   *UIChecklistData   `json:"checklist,omitempty"`
}

// UIBlockDTO is a server-validated native chart or widget block persisted on messages.ui_blocks.
type UIBlockDTO struct {
	BlockID   string        `json:"block_id"`
	Type      UIBlockType   `json:"type"`
	Title     string        `json:"title,omitempty"`
	Chart     *UIChartSpec  `json:"chart,omitempty"`
	Widget    *UIWidgetSpec `json:"widget,omitempty"`
	CreatedAt time.Time     `json:"created_at,omitempty"`
}

// --- Todo Progress Strip (todo_write) ---

type TodoItemStatus string

const (
	TodoStatusPending    TodoItemStatus = "pending"
	TodoStatusInProgress TodoItemStatus = "in_progress"
	TodoStatusCompleted  TodoItemStatus = "completed"
)

type TodoItemDTO struct {
	ID         string         `json:"id"`
	Title      string         `json:"title"`
	Status     TodoItemStatus `json:"status"`
	ActiveForm string         `json:"active_form,omitempty"`
}

// --- Structured Clarification Questionnaire (ask_user_question) ---

type ToolQuestionStatus string

const (
	ToolQuestionPending           ToolQuestionStatus = "pending"
	ToolQuestionAnswered          ToolQuestionStatus = "answered"
	ToolQuestionAnsweredByMessage ToolQuestionStatus = "answered_by_message"
	ToolQuestionCanceled          ToolQuestionStatus = "canceled"
	ToolQuestionExpired           ToolQuestionStatus = "expired"
)

type ToolQuestionOptionDTO struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

type ToolQuestionItemDTO struct {
	ID          string                  `json:"id"`
	Prompt      string                  `json:"prompt"`
	MultiSelect bool                    `json:"multi_select,omitempty"`
	Options     []ToolQuestionOptionDTO `json:"options"`
}

type ToolQuestionAnswerDTO struct {
	QuestionID        string   `json:"question_id"`
	SelectedOptionIDs []string `json:"selected_option_ids,omitempty"`
	OtherText         string   `json:"other_text,omitempty"`
}

type ToolQuestionDTO struct {
	ID                  string                  `json:"id"`
	BotID               string                  `json:"bot_id"`
	MessageID           string                  `json:"message_id"`
	RunID               *string                 `json:"run_id,omitempty"`
	ToolCallID          string                  `json:"tool_call_id"`
	Questions           []ToolQuestionItemDTO   `json:"questions"`
	Answers             []ToolQuestionAnswerDTO `json:"answers,omitempty"`
	Status              ToolQuestionStatus      `json:"status"`
	AnsweredByMessageID *string                 `json:"answered_by_message_id,omitempty"`
	AnsweredAt          *time.Time              `json:"answered_at,omitempty"`
	ExpiresAt           time.Time               `json:"expires_at"`
	CreatedAt           time.Time               `json:"created_at"`
	UpdatedAt           time.Time               `json:"updated_at"`
}

type AnswerToolQuestionRequest struct {
	Answers          []ToolQuestionAnswerDTO `json:"answers"`
	ClientInstanceID string                  `json:"client_instance_id,omitempty"`
}

type QuestionDecisionResponse struct {
	Question ToolQuestionDTO `json:"question"`
	RunID    string          `json:"run_id,omitempty"`
}
