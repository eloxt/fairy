package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

var (
	// ErrRunawayToolArgs indicates a streaming tool call's arguments entered a repetitive generation loop.
	ErrRunawayToolArgs = errors.New("tool call arguments runaway repetition detected")
	// ErrCutoffToolCall indicates the stream ended mid-tool-call (EOF or max_tokens truncation).
	ErrCutoffToolCall = errors.New("tool call stream cut off before completion")
	// ErrCacheControlUnsupported indicates upstream rejected prompt caching cache_control fields.
	ErrCacheControlUnsupported = errors.New("upstream rejected cache_control")
)

type CutoffToolCallError struct {
	CallID     string
	ToolName   string
	StopReason string
	RawArgs    string
}

func (e *CutoffToolCallError) Error() string {
	return fmt.Sprintf("%s (tool=%s stop_reason=%s)", ErrCutoffToolCall.Error(), e.ToolName, e.StopReason)
}

func (e *CutoffToolCallError) Unwrap() error { return ErrCutoffToolCall }

type CacheControlUnsupportedError struct {
	StatusCode int
	Detail     string
}

func (e *CacheControlUnsupportedError) Error() string {
	return fmt.Sprintf("%s (http=%d): %s", ErrCacheControlUnsupported.Error(), e.StatusCode, e.Detail)
}

func (e *CacheControlUnsupportedError) Unwrap() error { return ErrCacheControlUnsupported }

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type ToolResult struct {
	CallID  string        `json:"call_id"`
	Name    string        `json:"name"`
	Content string        `json:"content"`
	IsError bool          `json:"is_error,omitempty"`
	Images  []ContentPart `json:"-"` // Multimodal image payloads (e.g. screen_capture); never serialized to JSON logs/DB
}

type ContentPartType string

const (
	ContentPartText  ContentPartType = "text"
	ContentPartImage ContentPartType = "image"
)

type ContentPart struct {
	Type     ContentPartType `json:"type"`
	Text     string          `json:"text,omitempty"`
	MIMEType string          `json:"mime_type,omitempty"`
	Data     []byte          `json:"-"`
}

type ChatMessage struct {
	Role       Role          `json:"role"`
	Content    string        `json:"content"`
	Parts      []ContentPart `json:"parts,omitempty"`
	ToolCalls  []ToolCall    `json:"tool_calls,omitempty"`
	ToolResult *ToolResult   `json:"tool_result,omitempty"`
}

// HasImageParts reports whether the message carries at least one non-empty image part.
func (m ChatMessage) HasImageParts() bool {
	for _, p := range m.Parts {
		if p.Type == ContentPartImage && len(p.Data) > 0 {
			return true
		}
	}
	return false
}

// CombinedText returns the concatenated text content of Parts (falling back to Content).
func (m ChatMessage) CombinedText() string {
	if len(m.Parts) == 0 {
		return m.Content
	}
	var sb strings.Builder
	for _, p := range m.Parts {
		if p.Type == ContentPartText && p.Text != "" {
			if sb.Len() > 0 {
				sb.WriteString("\n\n")
			}
			sb.WriteString(p.Text)
		}
	}
	if sb.Len() == 0 {
		return m.Content
	}
	return sb.String()
}

// TokenUsage captures 4-dimensional token usage for exact micro-USD billing and cache-hit reporting.
type TokenUsage struct {
	InputTokens      int64 `json:"input_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
}

func (u TokenUsage) IsZero() bool {
	return u.InputTokens == 0 && u.CacheWriteTokens == 0 && u.CacheReadTokens == 0 && u.OutputTokens == 0
}

type StreamRequest struct {
	Model               store.Model
	SystemPrefix        string
	Tools               []ToolDefinition
	Messages            []ChatMessage
	MaxTokens           int
	Temperature         *float64
	DisableThinking     bool // Background auxiliary calls always set true
	DisableCacheControl bool // Relay compatibility downgrade switch
}

type StreamChunk struct {
	Delta      string
	ToolCall   *ToolCall
	Usage      *TokenUsage
	StopReason string
	Done       bool
	Err        error
}

// Provider streams completion tokens and tool calls from a backing LLM API.
type Provider interface {
	Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error)
}

type EmbedRequest struct {
	Texts  []string
	Config protocol.EmbeddingModelConfig
}

type EmbedResponse struct {
	Vectors     [][]float32
	InputTokens int64
	Provider    string
	ModelName   string
}

// Embedder computes dense vector embeddings for hybrid recall, topic segmentation, and blocklist gating.
type Embedder interface {
	Embed(ctx context.Context, req EmbedRequest) (EmbedResponse, error)
}

// ResolveAPIKey resolves api_key_ref using explicit "ENV:VAR_NAME" prefix or literal fallback.
// Plain env var names without the explicit "ENV:" prefix are intentionally never resolved to prevent host env leakage.
func ResolveAPIKey(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if strings.HasPrefix(ref, "ENV:") {
		return strings.TrimSpace(os.Getenv(strings.TrimPrefix(ref, "ENV:")))
	}
	return ref
}
