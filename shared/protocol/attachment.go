package protocol

import "time"

const (
	MaxImageAttachmentBytes     = 10 * 1024 * 1024 // 10 MiB
	MaxDocumentAttachmentBytes  = 20 * 1024 * 1024 // 20 MiB
	MaxAttachmentsPerMessage    = 5
	MaxAttachmentImageDimension = 4096
	MaxAttachmentImagePixels    = 16 * 1024 * 1024 // 16,777,216 pixels
	MaxAttachmentThumbBytes     = 128 * 1024       // 128 KiB
	MaxAttachmentThumbEdge      = 360
	MaxAttachmentLLMImageEdge   = 1568
	MaxAttachmentLLMImageBytes  = 5 * 1024 * 1024 // 5 MiB
	MaxScannedPDFPages          = 5

	ScannedPDFUnreadableWarning = "这份 PDF 为扫描图片或加密/特殊格式，暂无法提取文字"
	DocumentTruncatedNotice     = "文档较长，已优先读取重点内容"
	VisionUnsupportedMessage    = "当前助手暂不支持看图，可先发送文字或文档，或联系管理员更换支持图片的模型"
)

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
