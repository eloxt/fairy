package protocol

import (
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	MaxImageAttachmentBytes     = 10 * 1024 * 1024 // 10 MiB
	MaxDocumentAttachmentBytes  = 20 * 1024 * 1024 // 20 MiB
	MaxAttachmentsPerMessage    = 5
	MaxAttachmentImageDimension = 8192
	MaxAttachmentImagePixels    = 32 * 1024 * 1024 // 33,554,432 pixels (supports 5K Retina screenshots)
	MaxAttachmentThumbBytes     = 128 * 1024       // 128 KiB
	MaxAttachmentThumbEdge      = 360
	MaxAttachmentLLMImageEdge   = 1568
	MaxAttachmentLLMImageBytes  = 3_700_000 // ~3.53 MiB raw so Base64 expansion stays strictly < 5 MB (Anthropic limit)
	MaxScannedPDFPages          = 5

	AttachmentMIMEPDF  = "application/pdf"
	AttachmentMIMEDOCX = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	AttachmentMIMEXLSX = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	AttachmentMIMEPPTX = "application/vnd.openxmlformats-officedocument.presentationml.presentation"

	ScannedPDFUnreadableWarning = "这份 PDF 为扫描图片或加密/特殊格式，暂无法提取文字"
	DocumentTruncatedNotice     = "文档较长，已优先读取重点内容"
	VisionUnsupportedMessage    = "当前助手暂不支持看图，可先发送文字或文档，或联系管理员更换支持图片的模型"
)

// Shared attachment extension policy used by both desktop preflight and server upload validation.
var (
	AttachmentImageExtensions = map[string]struct{}{
		".png":  {},
		".jpg":  {},
		".jpeg": {},
		".webp": {},
		".gif":  {},
		".svg":  {},
		".svgz": {},
		".bmp":  {},
		".ico":  {},
		".tif":  {},
		".tiff": {},
		".heic": {},
		".heif": {},
		".avif": {},
	}

	AttachmentDisallowedExtensions = map[string]struct{}{
		".svg":   {},
		".svgz":  {},
		".xhtml": {},
		".mhtml": {},
		".exe":   {},
		".dll":   {},
		".so":    {},
		".dylib": {},
		".dmg":   {},
		".pkg":   {},
		".msi":   {},
		".bat":   {},
		".cmd":   {},
		".com":   {},
		".scr":   {},
		".jar":   {},
		".war":   {},
		".class": {},
		".wasm":  {},
		".bin":   {},
	}

	// AttachmentTextCodeExtensions enumerates allowed UTF-8 text/code/markup document extensions
	// and their safe download MIME types (HTML is strictly forced to text/plain; charset=utf-8).
	AttachmentTextCodeExtensions = map[string]string{
		".txt":        "text/plain; charset=utf-8",
		".md":         "text/markdown; charset=utf-8",
		".markdown":   "text/markdown; charset=utf-8",
		".csv":        "text/csv; charset=utf-8",
		".tsv":        "text/tab-separated-values; charset=utf-8",
		".json":       "application/json; charset=utf-8",
		".jsonl":      "application/x-ndjson; charset=utf-8",
		".yaml":       "text/yaml; charset=utf-8",
		".yml":        "text/yaml; charset=utf-8",
		".toml":       "text/plain; charset=utf-8",
		".ini":        "text/plain; charset=utf-8",
		".conf":       "text/plain; charset=utf-8",
		".cfg":        "text/plain; charset=utf-8",
		".log":        "text/plain; charset=utf-8",
		".xml":        "text/plain; charset=utf-8",
		".html":       "text/plain; charset=utf-8",
		".htm":        "text/plain; charset=utf-8",
		".sql":        "text/plain; charset=utf-8",
		".go":         "text/plain; charset=utf-8",
		".py":         "text/plain; charset=utf-8",
		".js":         "text/plain; charset=utf-8",
		".mjs":        "text/plain; charset=utf-8",
		".cjs":        "text/plain; charset=utf-8",
		".ts":         "text/plain; charset=utf-8",
		".tsx":        "text/plain; charset=utf-8",
		".jsx":        "text/plain; charset=utf-8",
		".java":       "text/plain; charset=utf-8",
		".kt":         "text/plain; charset=utf-8",
		".kts":        "text/plain; charset=utf-8",
		".c":          "text/plain; charset=utf-8",
		".cc":         "text/plain; charset=utf-8",
		".cpp":        "text/plain; charset=utf-8",
		".cxx":        "text/plain; charset=utf-8",
		".h":          "text/plain; charset=utf-8",
		".hpp":        "text/plain; charset=utf-8",
		".rs":         "text/plain; charset=utf-8",
		".rb":         "text/plain; charset=utf-8",
		".php":        "text/plain; charset=utf-8",
		".swift":      "text/plain; charset=utf-8",
		".cs":         "text/plain; charset=utf-8",
		".sh":         "text/plain; charset=utf-8",
		".bash":       "text/plain; charset=utf-8",
		".zsh":        "text/plain; charset=utf-8",
		".ps1":        "text/plain; charset=utf-8",
		".css":        "text/plain; charset=utf-8",
		".scss":       "text/plain; charset=utf-8",
		".less":       "text/plain; charset=utf-8",
		".vue":        "text/plain; charset=utf-8",
		".svelte":     "text/plain; charset=utf-8",
		".proto":      "text/plain; charset=utf-8",
		".graphql":    "text/plain; charset=utf-8",
		".gql":        "text/plain; charset=utf-8",
		".tf":         "text/plain; charset=utf-8",
		".dockerfile": "text/plain; charset=utf-8",
		".makefile":   "text/plain; charset=utf-8",
		".env":        "text/plain; charset=utf-8",
		".gitignore":  "text/plain; charset=utf-8",
		".rst":        "text/plain; charset=utf-8",
		".tex":        "text/plain; charset=utf-8",
	}
)

// IsWithinAttachmentImageDimensions verifies attachment image dimensions against the shared 8192x8192 / 32M pixel limit.
func IsWithinAttachmentImageDimensions(w, h int) bool {
	return w > 0 && h > 0 &&
		w <= MaxAttachmentImageDimension &&
		h <= MaxAttachmentImageDimension &&
		int64(w)*int64(h) <= MaxAttachmentImagePixels
}

// TextDocumentMIMEForFilename returns the safe MIME type for a whitelisted text/code filename.
func TextDocumentMIMEForFilename(filename string) (string, bool) {
	ext := strings.ToLower(filepath.Ext(filename))
	if mimeType, ok := AttachmentTextCodeExtensions[ext]; ok {
		return mimeType, true
	}
	baseLower := strings.ToLower(filepath.Base(filename))
	switch baseLower {
	case "dockerfile", "makefile", "readme", "license":
		return "text/plain; charset=utf-8", true
	}
	return "", false
}

// AllowedAttachmentPickerExtensions returns sorted extension names (without leading dots) for native OS file dialogs.
func AllowedAttachmentPickerExtensions() []string {
	seen := map[string]struct{}{
		"png": {}, "jpg": {}, "jpeg": {}, "webp": {}, "gif": {},
		"pdf": {}, "docx": {}, "xlsx": {}, "pptx": {},
	}
	for ext := range AttachmentTextCodeExtensions {
		trimmed := strings.TrimPrefix(strings.ToLower(ext), ".")
		if trimmed != "" {
			seen[trimmed] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for ext := range seen {
		out = append(out, ext)
	}
	sort.Strings(out)
	return out
}

type AttachmentKind string

const (
	AttachmentKindImage    AttachmentKind = "image"
	AttachmentKindDocument AttachmentKind = "document"
)

type AttachmentStatus string

const (
	AttachmentStatusPending  AttachmentStatus = "pending"
	AttachmentStatusAttached AttachmentStatus = "attached"
	AttachmentStatusDeleting AttachmentStatus = "deleting"
)

type AttachmentDTO struct {
	ID                 string           `json:"id"`
	BotID              string           `json:"bot_id"`
	MessageID          *string          `json:"message_id,omitempty"`
	Kind               AttachmentKind   `json:"kind"`
	Filename           string           `json:"filename"`
	MIMEType           string           `json:"mime_type"`
	SizeBytes          int64            `json:"size_bytes"`
	Width              *int             `json:"width,omitempty"`
	Height             *int             `json:"height,omitempty"`
	PageCount          *int             `json:"page_count,omitempty"`
	ThumbnailURL       string           `json:"thumbnail_url,omitempty"`
	ContentURL         string           `json:"content_url"`
	ETag               string           `json:"etag,omitempty"`
	SummaryPlaceholder string           `json:"summary_placeholder,omitempty"`
	ExtractedTruncated bool             `json:"extracted_truncated"`
	IsScannedPDF       bool             `json:"is_scanned_pdf"`
	ParseWarning       string           `json:"parse_warning,omitempty"`
	Status             AttachmentStatus `json:"status"`
	CreatedAt          time.Time        `json:"created_at"`
}
