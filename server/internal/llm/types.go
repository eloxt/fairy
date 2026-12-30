package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
	// ErrResponsesUnsupported indicates upstream does not support the OpenAI Responses API (/responses).
	ErrResponsesUnsupported = errors.New("upstream does not support OpenAI Responses API")
	// ErrNativePDFUnsupported indicates upstream rejected native PDF document payloads.
	ErrNativePDFUnsupported = errors.New("upstream does not support native PDF input")
)

type RunawayToolArgsError struct {
	CallID         string
	ToolName       string
	Period         int
	RepeatedSample string
}

func (e *RunawayToolArgsError) Error() string {
	if e.RepeatedSample != "" {
		return fmt.Sprintf("%s (tool=%s period=%d sample=%q)", ErrRunawayToolArgs.Error(), e.ToolName, e.Period, e.RepeatedSample)
	}
	return fmt.Sprintf("%s (tool=%s period=%d)", ErrRunawayToolArgs.Error(), e.ToolName, e.Period)
}

func (e *RunawayToolArgsError) Unwrap() error { return ErrRunawayToolArgs }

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

type ResponsesUnsupportedError struct {
	StatusCode int
	Detail     string
}

func (e *ResponsesUnsupportedError) Error() string {
	return fmt.Sprintf("%s (http=%d): %s", ErrResponsesUnsupported.Error(), e.StatusCode, e.Detail)
}

func (e *ResponsesUnsupportedError) Unwrap() error { return ErrResponsesUnsupported }

// NativePDFUnsupportedError signals that an upstream model or relay rejected a native PDF
// document block before any visible output was emitted. Detail is strictly sanitized and
// never contains raw upstream response bodies or credentials.
type NativePDFUnsupportedError struct {
	ModelKey   string
	Provider   string
	StatusCode int
	Detail     string
}

func (e *NativePDFUnsupportedError) Error() string {
	if e == nil {
		return ErrNativePDFUnsupported.Error()
	}
	if e.Detail != "" {
		return fmt.Sprintf("%s (provider=%s http=%d): %s", ErrNativePDFUnsupported.Error(), e.Provider, e.StatusCode, e.Detail)
	}
	return fmt.Sprintf("%s (provider=%s http=%d)", ErrNativePDFUnsupported.Error(), e.Provider, e.StatusCode)
}

func (e *NativePDFUnsupportedError) Unwrap() error { return ErrNativePDFUnsupported }

// ReasoningItem holds an opaque encrypted reasoning item returned by OpenAI Responses API
// for stateless same-turn multi-step passthrough (never serialized to DB or logs).
type ReasoningItem struct {
	ID               string `json:"id,omitempty"`
	EncryptedContent string `json:"encrypted_content,omitempty"`
}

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
	ContentPartText     ContentPartType = "text"
	ContentPartImage    ContentPartType = "image"
	ContentPartDocument ContentPartType = "document"
)

type ContentPart struct {
	Type         ContentPartType `json:"type"`
	Text         string          `json:"text,omitempty"`
	MIMEType     string          `json:"mime_type,omitempty"`
	Filename     string          `json:"filename,omitempty"`
	Data         []byte          `json:"-"`
	AttachmentID string          `json:"-"` // Internal metadata for same-turn fallback; never serialized to upstream LLM
	PageCount    int             `json:"-"` // Internal metadata for same-turn fallback & token estimation; never serialized
	SizeBytes    int64           `json:"-"` // Internal metadata for same-turn fallback; never serialized
}

type ChatMessage struct {
	Role           Role            `json:"role"`
	Content        string          `json:"content"`
	Parts          []ContentPart   `json:"parts,omitempty"`
	ToolCalls      []ToolCall      `json:"tool_calls,omitempty"`
	ToolResult     *ToolResult     `json:"tool_result,omitempty"`
	ReasoningItems []ReasoningItem `json:"-"` // Stateless OpenAI Responses encrypted reasoning passthrough; never serialized to DB/logs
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

// HasDocumentParts reports whether the message carries at least one non-empty document part.
func (m ChatMessage) HasDocumentParts() bool {
	for _, p := range m.Parts {
		if p.Type == ContentPartDocument && len(p.Data) > 0 {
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
	Model                store.Model
	SystemPrefix         string
	SystemDynamic        string // Dynamic system block (e.g. [可用能力概览]); kept outside cached SystemPrefix block 0
	CacheKey             string // Anonymized prompt cache routing key (e.g. fairy_<sha256(user:bot)[:24]>)
	PromptCacheRetention string // Optional OpenAI prompt_cache_retention value (e.g. "24h")
	ToolChoice           string // Optional tool_choice override ("", "auto", "none")
	SupportsCaching      bool   // Optional request-level prompt caching override (providers also inspect Model.SupportsCaching)
	Tools                []ToolDefinition
	Messages             []ChatMessage
	MaxTokens            int
	Temperature          *float64
	DisableThinking      bool                 // Background auxiliary calls always set true
	DisableCacheControl  bool                 // Relay compatibility downgrade switch
	RefusedParams        map[CompatParam]bool // Per-(baseURL, model) downgraded optional parameters
}

func (r StreamRequest) isParamRefused(p CompatParam) bool {
	if r.RefusedParams != nil && r.RefusedParams[p] {
		return true
	}
	if p == ParamCacheControl && r.DisableCacheControl {
		return true
	}
	return false
}

func (r StreamRequest) effectiveSupportsCaching() bool {
	return r.Model.SupportsCaching || r.SupportsCaching
}

// CombineSystemPrompt joins SystemPrefix and SystemDynamic for providers that accept a single system text block.
func CombineSystemPrompt(prefix, dynamic string) string {
	p := strings.TrimSpace(prefix)
	d := strings.TrimSpace(dynamic)
	switch {
	case p == "":
		return d
	case d == "":
		return p
	default:
		return p + "\n\n" + d
	}
}

// HasImageInput reports whether any message or tool result carries inline image data.
func HasImageInput(messages []ChatMessage) bool {
	for _, m := range messages {
		if m.HasImageParts() {
			return true
		}
		if m.ToolResult != nil {
			for _, img := range m.ToolResult.Images {
				if img.Type == ContentPartImage && len(img.Data) > 0 {
					return true
				}
			}
		}
	}
	return false
}

// HasDocumentInput reports whether any message carries at least one non-empty inline document part.
func HasDocumentInput(messages []ChatMessage) bool {
	for _, m := range messages {
		if m.HasDocumentParts() {
			return true
		}
	}
	return false
}

// normalizePDFFilename ensures a non-empty PDF filename with a .pdf suffix for upstream wire formats.
func normalizePDFFilename(name string) string {
	clean := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(name))
	if clean == "" {
		return "document.pdf"
	}
	if !strings.HasSuffix(strings.ToLower(clean), ".pdf") {
		return clean + ".pdf"
	}
	return clean
}

// EstimatePDFTokens estimates token consumption for a native Track A PDF:
// clamp(pageCount * 1200, 1600, 24000).
func EstimatePDFTokens(pageCount int) int {
	const (
		tokensPerPage = 1200
		minTokens     = 1600
		maxTokens     = 24000
	)
	if pageCount <= 0 {
		return minTokens
	}
	est := pageCount * tokensPerPage
	if est < minTokens {
		return minTokens
	}
	if est > maxTokens {
		return maxTokens
	}
	return est
}

// FormatAttachedFileHandle formats a compact, single-line, XML-escaped lightweight handle
// for Track B attachments, same-turn PDF fallbacks, and offloaded PDFs.
func FormatAttachedFileHandle(att store.Attachment, offloaded bool) string {
	var sb strings.Builder
	sb.WriteString(`<attached_file id="`)
	sb.WriteString(xmlEscapeAttr(strings.TrimSpace(att.ID)))
	sb.WriteString(`" name="`)
	name := strings.TrimSpace(att.Filename)
	if name == "" {
		name = "attachment"
	}
	sb.WriteString(xmlEscapeAttr(name))
	sb.WriteString(`" type="`)
	sb.WriteString(xmlEscapeAttr(classifyAttachedFileType(att)))
	sb.WriteString(`" size="`)
	sb.WriteString(xmlEscapeAttr(formatAttachedFileSize(att.SizeBytes)))
	sb.WriteString(`"`)
	if att.PageCount != nil && *att.PageCount > 0 {
		sb.WriteString(` pages="`)
		sb.WriteString(strconv.Itoa(*att.PageCount))
		sb.WriteString(`"`)
	}
	if att.IsEncrypted {
		sb.WriteString(` encrypted="true"`)
	}
	if offloaded {
		sb.WriteString(` status="offloaded"`)
	}
	sb.WriteString(` />`)
	return sb.String()
}

func xmlEscapeAttr(s string) string {
	clean := strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	return strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	).Replace(clean)
}

func classifyAttachedFileType(att store.Attachment) string {
	mime := strings.ToLower(strings.TrimSpace(att.MIMEType))
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(att.Filename)))

	if mime == protocol.AttachmentMIMEPDF || ext == ".pdf" {
		return "pdf"
	}
	switch ext {
	case ".xlsx", ".xls", ".ods", ".csv", ".tsv":
		return "spreadsheet"
	case ".pptx", ".ppt", ".odp":
		return "presentation"
	case ".docx", ".doc", ".odt", ".rtf", ".md", ".markdown":
		return "document"
	case ".go", ".py", ".js", ".jsx", ".ts", ".tsx", ".rs", ".java", ".kt", ".swift",
		".c", ".h", ".cpp", ".cc", ".hpp", ".cs", ".rb", ".php", ".scala", ".sh",
		".bash", ".zsh", ".sql", ".json", ".yaml", ".yml", ".toml", ".xml",
		".html", ".htm", ".css", ".scss", ".less", ".vue", ".svelte", ".proto", ".tf", ".ini":
		return "code"
	}
	switch {
	case mime == protocol.AttachmentMIMEXLSX || strings.Contains(mime, "spreadsheet") || mime == "text/csv" || mime == "text/tab-separated-values":
		return "spreadsheet"
	case mime == protocol.AttachmentMIMEPPTX || strings.Contains(mime, "presentation"):
		return "presentation"
	case mime == protocol.AttachmentMIMEDOCX || strings.Contains(mime, "wordprocessing") || mime == "text/markdown":
		return "document"
	case mime == "application/json" || mime == "application/xml" || mime == "text/xml" ||
		mime == "application/javascript" || mime == "text/javascript" || strings.HasPrefix(mime, "text/x-"):
		return "code"
	}
	if att.Kind == protocol.AttachmentKindImage {
		return "image"
	}
	return "text"
}

func formatAttachedFileSize(n int64) string {
	if n < 0 {
		n = 0
	}
	const (
		kb = 1024
		mb = 1024 * 1024
	)
	switch {
	case n < kb:
		return fmt.Sprintf("%d B", n)
	case n < mb:
		val := float64(n) / float64(kb)
		if n%kb == 0 {
			return fmt.Sprintf("%d KB", n/kb)
		}
		return fmt.Sprintf("%.1f KB", val)
	default:
		val := float64(n) / float64(mb)
		if n%mb == 0 {
			return fmt.Sprintf("%d MB", n/mb)
		}
		return fmt.Sprintf("%.1f MB", val)
	}
}

// StripImagesFromMessages returns a deep-enough copy of messages with all inline images removed,
// used for single-shot fallback when an upstream model/relay rejects image payloads.
func StripImagesFromMessages(messages []ChatMessage) []ChatMessage {
	out := make([]ChatMessage, len(messages))
	for i, m := range messages {
		cp := m
		if len(m.Parts) > 0 {
			filtered := make([]ContentPart, 0, len(m.Parts))
			removed := 0
			for _, part := range m.Parts {
				if part.Type == ContentPartImage && len(part.Data) > 0 {
					removed++
					continue
				}
				filtered = append(filtered, part)
			}
			if removed > 0 {
				filtered = append(filtered, ContentPart{
					Type: ContentPartText,
					Text: "[Image omitted: current upstream model rejected image input. Continue based on text only or explain clearly to the user.]",
				})
			}
			cp.Parts = filtered
		}
		if m.ToolResult != nil {
			tr := *m.ToolResult
			if len(tr.Images) > 0 {
				tr.Images = nil
				if !strings.Contains(tr.Content, "图片已省略") && !strings.Contains(tr.Content, "Image omitted:") {
					tr.Content = strings.TrimSpace(tr.Content + "\n[Image omitted: current upstream model rejected image input]")
				}
			}
			cp.ToolResult = &tr
		}
		out[i] = cp
	}
	return out
}

// IsTokenLimitError reports whether an upstream LLM error indicates prompt/context token overflow.
func IsTokenLimitError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	indicators := []string{
		"context_length_exceeded",
		"maximum context length",
		"prompt is too long",
		"input is too long",
		"input_too_long",
		"exceeds the maximum number of tokens",
		"exceeds the context window",
		"too many tokens",
		"request entity too large",
		"api error 413",
		"token limit",
		"max_prompt_tokens",
	}
	for _, needle := range indicators {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// IsImageInputRejectionError reports whether an upstream LLM error indicates the model/relay rejected image parts.
func IsImageInputRejectionError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	hasMediaCue := strings.Contains(lower, "image") ||
		strings.Contains(lower, "vision") ||
		strings.Contains(lower, "multimodal") ||
		strings.Contains(lower, "image_url")
	if !hasMediaCue {
		return false
	}
	rejectCues := []string{
		"not support",
		"unsupported",
		"does not support",
		"cannot process",
		"cannot read",
		"not allowed",
		"invalid_image",
		"no vision",
		"not a vision",
		"only supports text",
	}
	for _, cue := range rejectCues {
		if strings.Contains(lower, cue) {
			return true
		}
	}
	return false
}

type StreamChunk struct {
	Delta         string
	ToolCall      *ToolCall
	ReasoningItem *ReasoningItem
	Usage         *TokenUsage
	StopReason    string
	Done          bool
	Err           error
}

// Provider streams completion tokens and tool calls from a backing LLM API.
type Provider interface {
	Stream(ctx context.Context, req StreamRequest) (<-chan StreamChunk, error)
}

const maxEmbedRespBytes int64 = 4 << 20 // 4 MiB safety cap for embedding HTTP responses

type EmbedRequest struct {
	Texts         []string
	Config        protocol.EmbeddingModelConfig
	LiteralAPIKey bool // When true, treat Config.APIKeyRef as a literal key and NEVER resolve "ENV:" prefixes.
}

func (r EmbedRequest) effectiveAPIKey() string {
	if r.LiteralAPIKey {
		return strings.TrimSpace(r.Config.APIKeyRef)
	}
	return ResolveAPIKey(r.Config.APIKeyRef)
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
