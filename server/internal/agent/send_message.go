package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/eloxt/fairy/server/internal/llm"
)

const (
	ToolNameSendMessage             = "send_message"
	SourceKeyBuiltinSendMessage     = "builtin:send_message"
	MaxSendMessagesPerTurn          = 8
	MaxSendMessageNotificationRunes = 40
)

// ErrNoVisibleReplyDelivered is returned when a TurnExecutor run in SendMessageMode completes
// (including its single automatic nudge retry) without delivering any visible bubble via send_message
// and without matching a SilentIfNoChange no-output sentinel.
var ErrNoVisibleReplyDelivered = errors.New("no visible reply delivered via send_message")

// SendMessageBubbleInput carries a validated, sanitized send_message tool invocation to the host
// chat service for atomic DB persistence and SSE message_bubble emission.
type SendMessageBubbleInput struct {
	CallID              string
	Content             string
	NotificationSummary string
	BubbleIndex         int
	HasMoreToolWork     bool
}

// SendMessageBubbleOutput reports the persisted bubble identity returned by OnSendMessage.
type SendMessageBubbleOutput struct {
	MessageID   string
	BubbleIndex int
}

// SendMessageArgs is the strict JSON payload accepted by the send_message tool.
type SendMessageArgs struct {
	Content             string `json:"content"`
	Final               *bool  `json:"final"`
	NotificationSummary string `json:"notification_summary,omitempty"`
}

// UnmarshalJSON decodes SendMessageArgs while tolerating malformed non-boolean values in
// the "final" field (e.g. "maybe", 1, {}, []) by degrading Final to nil (semantic false)
// so a valid user-visible content payload is never dropped.
func (a *SendMessageArgs) UnmarshalJSON(data []byte) error {
	type rawSendMessageArgs struct {
		Content             string          `json:"content"`
		Final               json.RawMessage `json:"final"`
		NotificationSummary string          `json:"notification_summary,omitempty"`
	}
	var raw rawSendMessageArgs
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	a.Content = raw.Content
	a.NotificationSummary = raw.NotificationSummary
	a.Final = nil

	trimmedFinal := bytes.TrimSpace(raw.Final)
	if len(trimmedFinal) == 0 || bytes.Equal(trimmedFinal, []byte("null")) {
		return nil
	}
	var finalVal bool
	if err := json.Unmarshal(trimmedFinal, &finalVal); err == nil {
		a.Final = &finalVal
	}
	return nil
}

var (
	reHiddenStatusBlock = regexp.MustCompile(`(?is)<\s*fairy_status\s*>.*?<\s*/\s*fairy_status\s*>`)
	reHiddenNotifBlock  = regexp.MustCompile(`(?is)<\s*fairy_notification\s*>.*?<\s*/\s*fairy_notification\s*>`)
	reHiddenNoOutputTag = regexp.MustCompile(`(?i)<\s*fairy_no_output\s*/?\s*>`)
	reHiddenStrayTag    = regexp.MustCompile(`(?i)<\s*/?\s*fairy_(?:status|notification)\s*>`)
	reExcessBlankLines  = regexp.MustCompile(`\n{3,}`)
)

// StripHiddenProtocolTags defensively strips internal Fairy protocol tags (<fairy_status>,
// <fairy_notification>, <fairy_no_output/>) from a send_message content payload while preserving
// normal Markdown and HTML content.
func StripHiddenProtocolTags(raw string) string {
	if raw == "" {
		return ""
	}
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = reHiddenStatusBlock.ReplaceAllString(s, "")
	s = reHiddenNotifBlock.ReplaceAllString(s, "")
	s = reHiddenNoOutputTag.ReplaceAllString(s, "")
	s = reHiddenStrayTag.ReplaceAllString(s, "")
	s = reExcessBlankLines.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// SanitizeSendMessageNotificationSummary cleans an optional notification_summary passed to
// send_message and enforces the <= 40 rune bound without Markdown, URLs, secrets, or filler.
func SanitizeSendMessageNotificationSummary(raw string) string {
	cleaned := SanitizeNotificationSummary(raw)
	if cleaned == "" {
		return ""
	}
	return truncateStatusRunes(cleaned, MaxSendMessageNotificationRunes)
}

// SendMessageToolDefinition returns the canonical V2.11.1 send_message tool JSON schema.
func SendMessageToolDefinition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        ToolNameSendMessage,
		Description: "向用户发送一条可见的聊天回复气泡（支持 Markdown）。这是用户唯一能看到的回复通道；支持单轮多次调用拆分自然回复，普通输出区文本不会展示给用户。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"content": map[string]any{
					"type":        "string",
					"description": "要发送给用户的回复正文（支持 Markdown）。这是用户唯一能看到的回复内容；不要把给用户看的正文留在普通文本区。",
				},
				"final": map[string]any{
					"type":        "boolean",
					"description": "必填。标识本条消息是否为当前轮次的最后一条回复：true 表示本轮已向用户交付完整可见答复且无需后续读取外部结果或继续推理，服务端将在安全校验通过后直接结束本轮不再发起下一轮模型请求；false 表示后续仍需调用工具、等待结果、发起提问或继续发送消息。",
				},
				"notification_summary": map[string]any{
					"type":        "string",
					"description": "可选。当用户未聚焦窗口或定时提醒推送时的纯文本通知摘要（不超过 40 字，禁止 Markdown 符号、URL、密钥或寒暄开场白）。",
				},
			},
			"required":             []string{"content", "final"},
			"additionalProperties": false,
		},
	}
}

// SendMessageToolDescriptor returns the always-loaded, L0_SAFE, hidden-capsule descriptor
// for send_message so it occupies canonical slot 0 without evicting existing core tools.
func SendMessageToolDescriptor() ToolDescriptor {
	return ToolDescriptor{
		ID:               ToolNameSendMessage,
		Source:           ToolSourceBuiltinServer,
		SourceKey:        SourceKeyBuiltinSendMessage,
		Target:           ExecutionTargetServer,
		Category:         ToolCategoryCore,
		RiskLevel:        RiskL0Safe,
		AlwaysLoaded:     true,
		RequiresApproval: false,
		SilentStatus:     true,
		CapsuleMode:      CapsuleModeHidden,
		DomainGroup:      "核心工具",
		DisplayLabel:     "发送回复",
		Definition:       SendMessageToolDefinition(),
		ProviderName:     "send_message",
	}
}

// SendMessageProvider registers the V2.11 send_message tool for models that support tool calling.
// Non-FC models (Model.SupportsTools == false) never receive the send_message schema.
type SendMessageProvider struct{}

func NewSendMessageProvider() *SendMessageProvider {
	return &SendMessageProvider{}
}

func (p *SendMessageProvider) Name() string {
	return "send_message"
}

func (p *SendMessageProvider) Definitions(_ context.Context, execCtx ExecutionContext) []llm.ToolDefinition {
	if !execCtx.Model.SupportsTools {
		return nil
	}
	return []llm.ToolDefinition{SendMessageToolDefinition()}
}

func (p *SendMessageProvider) Descriptors(_ context.Context, execCtx ExecutionContext) []ToolDescriptor {
	if !execCtx.Model.SupportsTools {
		return nil
	}
	return []ToolDescriptor{SendMessageToolDescriptor()}
}

func (p *SendMessageProvider) InspectTool(_ context.Context, _ ExecutionContext, call llm.ToolCall) ToolCallInspection {
	if call.Name != ToolNameSendMessage {
		return ToolCallInspection{}
	}
	return ToolCallInspection{
		Found:            true,
		SourceKey:        SourceKeyBuiltinSendMessage,
		CapsuleMode:      CapsuleModeHidden,
		RequiresApproval: false,
		ExecutionTarget:  string(ExecutionTargetServer),
	}
}

func (p *SendMessageProvider) Execute(_ context.Context, _ ExecutionContext, _ llm.ToolCall) (ToolExecutionResult, error) {
	return ToolExecutionResult{
		Content: `{"ok":false,"error":"send_message_unavailable","message":"当前会话未启用 send_message 工具模式。"}`,
		IsError: true,
	}, nil
}
