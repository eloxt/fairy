package model

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image/gif"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
	"github.com/eloxt/fairy/shared/textutil"
)

const (
	FolderDropNotSupportedMessage = "暂不支持上传文件夹，请选择具体图片或文档文件"
	MaxAttachmentsExceededMessage = "单条消息最多附带 5 个附件"
)

// DraftAttachmentStatus tracks an individual pending attachment in a bot's composer queue.
type DraftAttachmentStatus string

const (
	DraftAttachmentUploading DraftAttachmentStatus = "uploading"
	DraftAttachmentReady     DraftAttachmentStatus = "ready"
	DraftAttachmentFailed    DraftAttachmentStatus = "failed"
)

// DraftAttachment represents a file queued above the composer for a specific bot.
type DraftAttachment struct {
	LocalID    string
	BotID      string
	Filename   string
	Kind       protocol.AttachmentKind
	SizeBytes  int64
	LocalBytes []byte
	Status     DraftAttachmentStatus
	Error      string
	DTO        *protocol.AttachmentDTO
}

func cloneDraftAttachment(a DraftAttachment) DraftAttachment {
	cp := a
	if len(a.LocalBytes) > 0 {
		cp.LocalBytes = append([]byte(nil), a.LocalBytes...)
	}
	if a.DTO != nil {
		dtoCopy := *a.DTO
		cp.DTO = &dtoCopy
	}
	return cp
}

func cloneDraftAttachments(list []DraftAttachment) []DraftAttachment {
	if len(list) == 0 {
		return nil
	}
	out := make([]DraftAttachment, len(list))
	for i, item := range list {
		out[i] = cloneDraftAttachment(item)
	}
	return out
}

func draftAttachmentsFromDTOs(botID string, dtos []protocol.AttachmentDTO) []DraftAttachment {
	if len(dtos) == 0 {
		return nil
	}
	out := make([]DraftAttachment, 0, len(dtos))
	for _, d := range dtos {
		if d.ID == "" {
			continue
		}
		dtoCopy := d
		out = append(out, DraftAttachment{
			LocalID:   "restored-" + d.ID,
			BotID:     botID,
			Filename:  d.Filename,
			Kind:      d.Kind,
			SizeBytes: d.SizeBytes,
			Status:    DraftAttachmentReady,
			DTO:       &dtoCopy,
		})
	}
	return out
}

func readyDTOsFromDraftAttachments(items []DraftAttachment) []protocol.AttachmentDTO {
	var out []protocol.AttachmentDTO
	for _, item := range items {
		if item.Status == DraftAttachmentReady && item.DTO != nil && item.DTO.ID != "" {
			out = append(out, *item.DTO)
		}
	}
	return out
}

// DraftNeedsVision reports whether the pending draft queue contains any image attachment
// that strictly requires a vision-capable model. Scanned PDFs are allowed on non-vision models
// and degrade gracefully with a user-visible readability notice.
func DraftNeedsVision(items []DraftAttachment) bool {
	for _, item := range items {
		if item.Kind == protocol.AttachmentKindImage {
			return true
		}
		if item.DTO != nil && item.DTO.Kind == protocol.AttachmentKindImage {
			return true
		}
	}
	return false
}

// DraftHasScannedPDF reports whether the pending draft queue includes any scanned PDF attachment.
func DraftHasScannedPDF(items []DraftAttachment) bool {
	for _, item := range items {
		if item.DTO != nil && item.DTO.IsScannedPDF {
			return true
		}
	}
	return false
}

// DraftHasUploading reports whether any attachment in items is still uploading.
func DraftHasUploading(items []DraftAttachment) bool {
	for _, item := range items {
		if item.Status == DraftAttachmentUploading {
			return true
		}
	}
	return false
}

// DraftHasFailed reports whether any attachment in items failed to upload.
func DraftHasFailed(items []DraftAttachment) bool {
	for _, item := range items {
		if item.Status == DraftAttachmentFailed {
			return true
		}
	}
	return false
}

var (
	attGIF87aMagic = []byte("GIF87a")
	attGIF89aMagic = []byte("GIF89a")
	attPDFMagic    = []byte("%PDF-")
	attZIPMagic    = []byte{'P', 'K', 0x03, 0x04}
)

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// SanitizeAttachmentFilename strips path prefixes and control characters from a filename
// and truncates strictly on UTF-8 rune boundaries within the 255-byte filesystem limit.
func SanitizeAttachmentFilename(raw string) string {
	s := strings.ReplaceAll(raw, "\\", "/")
	s = path.Base(strings.TrimSpace(s))
	if s == "." || s == "/" || s == ".." {
		s = ""
	}
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if r == 0 || r == '/' || r == '\\' || unicode.IsControl(r) || r == '\u202E' || r == '\u202D' {
			continue
		}
		sb.WriteRune(r)
	}
	cleaned := strings.TrimSpace(sb.String())
	cleaned = strings.TrimLeft(cleaned, ".")
	if cleaned == "" {
		return "attachment"
	}
	if len(cleaned) > 255 {
		ext := filepath.Ext(cleaned)
		if len(ext) > 32 {
			ext = ""
		}
		baseBudget := 255 - len(ext)
		if baseBudget < 1 {
			baseBudget = 255
			ext = ""
		}
		base := truncateUTF8Bytes(strings.TrimSuffix(cleaned, ext), baseBudget)
		if base == "" {
			base = "attachment"
		}
		cleaned = base + ext
	}
	return cleaned
}

func buildSafeCacheFilename(attID, rawFilename string) string {
	const maxNameBytes = 255
	safeID := SanitizeAttachmentFilename(attID)
	safeName := SanitizeAttachmentFilename(rawFilename)
	prefix := safeID + "_"
	if len(prefix)+len(safeName) <= maxNameBytes {
		return prefix + safeName
	}
	if len(prefix) > 120 {
		prefix = truncateUTF8Bytes(safeID, 119) + "_"
	}
	ext := filepath.Ext(safeName)
	if len(ext) > 32 || len(prefix)+len(ext) >= maxNameBytes {
		ext = ""
	}
	baseBudget := maxNameBytes - len(prefix) - len(ext)
	if baseBudget < 1 {
		return truncateUTF8Bytes(prefix+"file", maxNameBytes)
	}
	base := truncateUTF8Bytes(strings.TrimSuffix(safeName, ext), baseBudget)
	if base == "" {
		base = truncateUTF8Bytes("file", baseBudget)
	}
	return prefix + base + ext
}

// FormatAttachmentSize formats a byte count as a compact human-readable string (e.g. "2.4 MB", "180 KB").
func FormatAttachmentSize(sizeBytes int64) string {
	if sizeBytes < 1024 {
		return fmt.Sprintf("%d B", sizeBytes)
	}
	if sizeBytes < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(sizeBytes)/1024.0)
	}
	return fmt.Sprintf("%.1f MB", float64(sizeBytes)/(1024.0*1024.0))
}

// FolderDropNotSupportedText returns the localized folder drop error message.
func FolderDropNotSupportedText() string { return T("att.folder_not_supported") }

// MaxAttachmentsExceededText returns the localized max-attachments notice.
func MaxAttachmentsExceededText() string { return T("att.max_exceeded") }

// BuildAttachmentPreview produces a compact sidebar/quote preview when a message has attachments and empty text.
func BuildAttachmentPreview(content string, atts []protocol.AttachmentDTO) string {
	trimmed := textutil.StripMarkdownForPreview(content)
	if trimmed != "" {
		runes := []rune(trimmed)
		if len(runes) > 120 {
			return string(runes[:120]) + "…"
		}
		return trimmed
	}
	if len(atts) == 0 {
		return ""
	}
	allImages := true
	for _, a := range atts {
		if a.Kind != protocol.AttachmentKindImage {
			allImages = false
			break
		}
	}
	if allImages {
		if len(atts) == 1 {
			return T("att.preview_image_one")
		}
		return Tf("att.preview_image_many", len(atts))
	}
	if len(atts) == 1 {
		return Tf("att.preview_doc_one", atts[0].Filename)
	}
	return Tf("att.preview_many", len(atts))
}

func detectAttachmentImageMagicAndDims(data []byte) (string, int, int, bool) {
	if len(data) >= len(avatarPNGMagic) && bytes.Equal(data[:len(avatarPNGMagic)], avatarPNGMagic) {
		if w, h, ok := parsePNGDimensions(data); ok {
			return "image/png", w, h, true
		}
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		if w, h, ok := parseJPEGDimensions(data); ok {
			return "image/jpeg", w, h, true
		}
	}
	if len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		if w, h, ok := parseWebPDimensions(data); ok {
			return "image/webp", w, h, true
		}
	}
	if len(data) >= 6 && (bytes.Equal(data[:6], attGIF87aMagic) || bytes.Equal(data[:6], attGIF89aMagic)) {
		if cfg, err := gif.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			return "image/gif", cfg.Width, cfg.Height, true
		}
	}
	return "", 0, 0, false
}

func looksLikeExecutableBinary(data []byte) bool {
	if len(data) >= 4 {
		b0, b1, b2, b3 := data[0], data[1], data[2], data[3]
		if b0 == 0x7F && b1 == 'E' && b2 == 'L' && b3 == 'F' {
			return true
		}
		if (b0 == 0xFE && b1 == 0xED && b2 == 0xFA && (b3 == 0xCE || b3 == 0xCF)) ||
			((b0 == 0xCE || b0 == 0xCF) && b1 == 0xFA && b2 == 0xED && b3 == 0xFE) ||
			(b0 == 0xCA && b1 == 0xFE && b2 == 0xBA && b3 == 0xBE) {
			return true
		}
		if b0 == 'M' && b1 == 'Z' && bytes.IndexByte(data[:min(len(data), 512)], 0) >= 0 {
			return true
		}
	}
	return false
}

func looksLikePrintableText(sample []byte) bool {
	if len(sample) == 0 {
		return false
	}
	var bad, total int
	for _, r := range string(sample) {
		total++
		if r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) {
			bad++
		}
	}
	return total > 0 && bad*20 <= total
}

// ValidateLocalAttachment checks file format, magic bytes, dimensions, and size limits before uploading to the server,
// staying aligned with shared/protocol and server attachment validation rules.
func ValidateLocalAttachment(rawFilename string, data []byte) (protocol.AttachmentKind, string, error) {
	if len(data) == 0 {
		return "", "", errors.New(T("att.empty_file"))
	}
	filename := SanitizeAttachmentFilename(rawFilename)
	ext := strings.ToLower(filepath.Ext(filename))

	if mimeType, w, h, ok := detectAttachmentImageMagicAndDims(data); ok {
		if int64(len(data)) > protocol.MaxImageAttachmentBytes {
			return "", "", errors.New(T("att.image_too_large"))
		}
		if !protocol.IsWithinAttachmentImageDimensions(w, h) {
			return "", "", errors.New(T("att.image_too_wide"))
		}
		return protocol.AttachmentKindImage, mimeType, nil
	}

	if _, isImgExt := protocol.AttachmentImageExtensions[ext]; isImgExt {
		return "", "", errors.New(T("att.image_invalid_format"))
	}
	if _, blocked := protocol.AttachmentDisallowedExtensions[ext]; blocked {
		return "", "", errors.New(T("att.unsupported_format"))
	}
	if looksLikeExecutableBinary(data) {
		return "", "", errors.New(T("att.binary_not_supported"))
	}
	if int64(len(data)) > protocol.MaxDocumentAttachmentBytes {
		return "", "", errors.New(T("att.doc_too_large"))
	}

	if bytes.HasPrefix(data, attPDFMagic) {
		return protocol.AttachmentKindDocument, protocol.AttachmentMIMEPDF, nil
	}
	if bytes.HasPrefix(data, attZIPMagic) {
		switch ext {
		case ".docx":
			return protocol.AttachmentKindDocument, protocol.AttachmentMIMEDOCX, nil
		case ".xlsx":
			return protocol.AttachmentKindDocument, protocol.AttachmentMIMEXLSX, nil
		case ".pptx":
			return protocol.AttachmentKindDocument, protocol.AttachmentMIMEPPTX, nil
		default:
			return "", "", errors.New(T("att.office_only"))
		}
	}
	if ext == ".pdf" || ext == ".docx" || ext == ".xlsx" || ext == ".pptx" {
		return "", "", errors.New(T("att.content_mismatch"))
	}

	// Plain text / Markdown / CSV / structured / source code preflight (first 8 KiB):
	// supports UTF-8, UTF-16LE/BE BOM, and GBK/GB18030 without requiring extra Go dependencies.
	sniffLen := min(len(data), 8*1024)
	enc, ok := detectLocalTextEncoding(data[:sniffLen], len(data) > sniffLen)
	if !ok {
		return "", "", errors.New(T("att.unsupported_format"))
	}
	mimeType, knownExt := protocol.TextDocumentMIMEForFilename(filename)
	if !knownExt {
		if ext == "" {
			if enc == "utf-8" {
				cleanedBytes := bytes.TrimPrefix(data[:sniffLen], []byte{0xEF, 0xBB, 0xBF})
				if !looksLikePrintableText(cleanedBytes[:min(len(cleanedBytes), 4096)]) {
					return "", "", errors.New(T("att.unsupported_format"))
				}
			}
			mimeType = "text/plain; charset=utf-8"
		} else {
			return "", "", errors.New(T("att.unsupported_format"))
		}
	}
	return protocol.AttachmentKindDocument, mimeType, nil
}

func detectLocalTextEncoding(head []byte, truncated bool) (string, bool) {
	if len(head) == 0 {
		return "", false
	}
	// 1. UTF-8 BOM.
	if len(head) >= 3 && head[0] == 0xEF && head[1] == 0xBB && head[2] == 0xBF {
		rest := head[3:]
		if bytes.IndexByte(rest, 0) >= 0 {
			return "", false
		}
		if validLocalUTF8(rest, truncated) {
			return "utf-8", true
		}
		return "", false
	}
	// 2. UTF-16LE / UTF-16BE BOM.
	if len(head) >= 2 && ((head[0] == 0xFF && head[1] == 0xFE) || (head[0] == 0xFE && head[1] == 0xFF)) {
		encName := "utf-16le"
		var bo binary.ByteOrder = binary.LittleEndian
		if head[0] == 0xFE {
			encName = "utf-16be"
			bo = binary.BigEndian
		}
		rest := head[2:]
		if len(rest) < 2 {
			return "", false
		}
		if len(rest)%2 == 1 {
			if !truncated {
				return "", false
			}
			rest = rest[:len(rest)-1]
		}
		units := make([]uint16, len(rest)/2)
		for i := range units {
			units[i] = bo.Uint16(rest[i*2 : i*2+2])
		}
		runes := utf16.Decode(units)
		if len(runes) == 0 {
			return "", false
		}
		if truncated && len(runes) > 1 && runes[len(runes)-1] == utf8.RuneError {
			runes = runes[:len(runes)-1]
		}
		var printable, total int
		for _, r := range runes {
			if r == 0 || r == utf8.RuneError {
				return "", false
			}
			total++
			if r == '\n' || r == '\r' || r == '\t' || !unicode.IsControl(r) {
				printable++
			}
		}
		if total > 0 && printable*100 >= total*85 {
			return encName, true
		}
		return "", false
	}
	// 3 & 4. No NUL bytes allowed for UTF-8 / GB18030.
	if bytes.IndexByte(head, 0) >= 0 {
		return "", false
	}
	if validLocalUTF8(head, truncated) {
		return "utf-8", true
	}
	if looksLikeGB18030(head, truncated) {
		return "gb18030", true
	}
	return "", false
}

func validLocalUTF8(sample []byte, truncated bool) bool {
	if utf8.Valid(sample) {
		return true
	}
	if !truncated {
		return false
	}
	for trim := 1; trim <= 3 && trim < len(sample); trim++ {
		if utf8.Valid(sample[:len(sample)-trim]) {
			return true
		}
	}
	return false
}

func looksLikeGB18030(sample []byte, truncated bool) bool {
	var printable, total int
	i := 0
	for i < len(sample) {
		b0 := sample[i]
		if b0 < 0x80 {
			if b0 == 0 {
				return false
			}
			total++
			if b0 == '\n' || b0 == '\r' || b0 == '\t' || (b0 >= 0x20 && b0 <= 0x7E) {
				printable++
			}
			i++
			continue
		}
		if b0 < 0x81 || b0 > 0xFE {
			return false
		}
		if i+1 >= len(sample) {
			if truncated {
				break
			}
			return false
		}
		b1 := sample[i+1]
		if (b1 >= 0x40 && b1 <= 0x7E) || (b1 >= 0x80 && b1 <= 0xFE) {
			total++
			printable++
			i += 2
			continue
		}
		if b1 >= 0x30 && b1 <= 0x39 {
			if i+3 >= len(sample) {
				if truncated {
					break
				}
				return false
			}
			b2, b3 := sample[i+2], sample[i+3]
			if b2 >= 0x81 && b2 <= 0xFE && b3 >= 0x30 && b3 <= 0x39 {
				total++
				printable++
				i += 4
				continue
			}
		}
		return false
	}
	return total > 0 && printable*100 >= total*85
}

// ValidateAndReadAttachmentPath stats a local path (rejecting directories and oversized files before reading)
// and validates its contents for V2.1 upload.
func ValidateAndReadAttachmentPath(p string) (filename string, kind protocol.AttachmentKind, data []byte, err error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", "", nil, errors.New(T("att.invalid_path"))
	}
	info, statErr := os.Stat(trimmed)
	if statErr != nil {
		return "", "", nil, errors.New(T("att.cannot_read"))
	}
	if info.IsDir() {
		return "", "", nil, errors.New(FolderDropNotSupportedText())
	}
	filename = SanitizeAttachmentFilename(trimmed)
	ext := strings.ToLower(filepath.Ext(filename))
	if _, isImgExt := protocol.AttachmentImageExtensions[ext]; isImgExt && info.Size() > protocol.MaxImageAttachmentBytes {
		return "", "", nil, errors.New(T("att.image_too_large"))
	}
	if info.Size() > protocol.MaxDocumentAttachmentBytes {
		return "", "", nil, errors.New(T("att.doc_too_large"))
	}
	f, openErr := os.Open(trimmed)
	if openErr != nil {
		return "", "", nil, errors.New(T("att.cannot_open"))
	}
	defer f.Close()
	buf, readErr := io.ReadAll(io.LimitReader(f, protocol.MaxDocumentAttachmentBytes+1))
	if readErr != nil {
		return "", "", nil, errors.New(T("att.read_failed"))
	}
	kind, _, valErr := ValidateLocalAttachment(filename, buf)
	if valErr != nil {
		return "", "", nil, valErr
	}
	return filename, kind, buf, nil
}

// --- AppState Vision Capability & Attachment Methods ---

// SetAttachmentCacheDir sets the local disk temp directory used for downloaded documents ("Open with default app").
// Cleaned automatically on logout, account switch, or bot deletion.
func (s *AppState) SetAttachmentCacheDir(dir string) {
	s.mu.Lock()
	s.attachmentCacheDir = strings.TrimSpace(dir)
	s.mu.Unlock()
}

// CurrentUserID returns the currently authenticated user's ID in a thread-safe manner.
func (s *AppState) CurrentUserID() string {
	return s.currentUserID()
}

// ActiveVisionSupported reports whether the currently enabled main chat model supports vision input.
func (s *AppState) ActiveVisionSupported() bool {
	s.mu.RLock()
	v := s.cachedVisionSupported
	s.mu.RUnlock()
	return v
}

// SetActiveModelSupportsVision updates the cached and reactive vision capability flag.
func (s *AppState) SetActiveModelSupportsVision(supported bool) {
	s.mu.Lock()
	s.cachedVisionSupported = supported
	s.mu.Unlock()
	s.dispatch(func() {
		s.ActiveModelSupportsVision.Set(supported)
	})
}

func deriveActiveModelVision(models []protocol.ModelDTO) bool {
	supported := false
	found := false
	for _, m := range models {
		if m.Provider == protocol.ProviderEmbedding {
			continue
		}
		if m.IsEnabled {
			supported = m.SupportsVision
			found = true
			break
		}
	}
	if !found {
		for _, m := range models {
			if m.Provider != protocol.ProviderEmbedding && m.IsDefault {
				supported = m.SupportsVision
				found = true
				break
			}
		}
	}
	if !found {
		for _, m := range models {
			if m.Provider != protocol.ProviderEmbedding {
				supported = m.SupportsVision
				break
			}
		}
	}
	return supported
}

// SyncActiveModelVisionFromModels derives the active main chat model's SupportsVision capability from models
// without ever exposing model identifiers to normal users.
func (s *AppState) SyncActiveModelVisionFromModels(models []protocol.ModelDTO) bool {
	supported := deriveActiveModelVision(models)
	s.SetActiveModelSupportsVision(supported)
	return supported
}

// SyncActiveModelVisionOnUI updates the cached and reactive vision flag directly on the UI thread
// (must be called inside RunOnUI so it never nests s.dispatch).
func (s *AppState) SyncActiveModelVisionOnUI(models []protocol.ModelDTO) bool {
	supported := deriveActiveModelVision(models)
	s.mu.Lock()
	s.cachedVisionSupported = supported
	s.mu.Unlock()
	s.ActiveModelSupportsVision.Set(supported)
	return supported
}

// RefreshActiveModelVision refreshes the active main chat model's vision capability via GET /v1/auth/me.
func (s *AppState) RefreshActiveModelVision(ctx context.Context) (bool, error) {
	me, err := s.Client.MeFull(ctx)
	if err != nil {
		return s.ActiveVisionSupported(), err
	}
	s.SetActiveModelSupportsVision(me.ActiveModelSupportsVision)
	return me.ActiveModelSupportsVision, nil
}

// DraftAttachmentsForBot returns a thread-safe copy of the pending draft attachments for botID.
func (s *AppState) DraftAttachmentsForBot(botID string) []DraftAttachment {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneDraftAttachments(s.draftAttachments[botID])
}

func (s *AppState) publishBotDraftAttachments(botID string) {
	if botID == "" || s.peekBotState(botID) == nil {
		return
	}
	s.dispatch(func() {
		if bs := s.peekBotState(botID); bs != nil {
			bs.DraftAttachments.Set(s.DraftAttachmentsForBot(botID))
		}
	})
}

func (s *AppState) setBotAttachmentNotice(botID, msg string) {
	bs := s.peekBotState(botID)
	if bs == nil {
		return
	}
	s.dispatch(func() {
		bs.AttachmentNotice.Set(msg)
	})
}

var draftPersistMu sync.Mutex

func (s *AppState) persistBotDraftAttachments(uid, botID string) {
	if uid == "" || botID == "" || s.Store == nil {
		return
	}
	draftPersistMu.Lock()
	defer draftPersistMu.Unlock()

	if s.currentUserID() != uid {
		return
	}
	latest := s.DraftAttachmentsForBot(botID)
	existing, _ := s.Store.LoadDraft(uid, botID)
	existing.PendingAttachments = readyDTOsFromDraftAttachments(latest)
	existing.UpdatedAt = time.Now().UTC()
	_ = s.Store.SaveDraft(uid, botID, existing)
}

// EnqueueDraftAttachmentBytes validates raw bytes (e.g. clipboard screenshot), appends an uploading item
// to botID's draft queue, and uploads it asynchronously with (userID, botID, draftGen) guards.
func (s *AppState) EnqueueDraftAttachmentBytes(ctx context.Context, botID, filename string, data []byte) (string, error) {
	if botID == "" {
		return "", errors.New(T("att.select_bot_first"))
	}
	if s.isOffline() {
		err := errors.New(T("err.offline_readonly"))
		s.setBotAttachmentNotice(botID, err.Error())
		return "", err
	}
	kind, _, err := ValidateLocalAttachment(filename, data)
	if err != nil {
		s.setBotAttachmentNotice(botID, err.Error())
		return "", err
	}
	if kind == protocol.AttachmentKindImage && !s.ActiveVisionSupported() {
		s.setBotAttachmentNotice(botID, protocol.VisionUnsupportedMessage)
		return "", errors.New(protocol.VisionUnsupportedMessage)
	}

	// Ensure shared BotChatState exists before updating signals.
	_ = s.BotState(botID)

	cleanName := SanitizeAttachmentFilename(filename)
	localID := "draft-" + uuid.NewString()
	bytesCopy := append([]byte(nil), data...)

	s.mu.Lock()
	if len(s.draftAttachments[botID]) >= protocol.MaxAttachmentsPerMessage {
		s.mu.Unlock()
		s.setBotAttachmentNotice(botID, MaxAttachmentsExceededText())
		return "", errors.New(MaxAttachmentsExceededText())
	}
	startUserID := s.cachedUserID
	if s.draftGen == nil {
		s.draftGen = make(map[string]uint64)
	}
	gen := s.draftGen[botID]
	entry := DraftAttachment{
		LocalID:    localID,
		BotID:      botID,
		Filename:   cleanName,
		Kind:       kind,
		SizeBytes:  int64(len(bytesCopy)),
		LocalBytes: bytesCopy,
		Status:     DraftAttachmentUploading,
	}
	s.draftAttachments[botID] = append(s.draftAttachments[botID], entry)
	bgCtx := s.bgCtx
	s.mu.Unlock()

	s.setBotAttachmentNotice(botID, "")
	s.publishBotDraftAttachments(botID)

	uploadCtx := ctx
	if uploadCtx == nil {
		uploadCtx = bgCtx
	}
	if uploadCtx == nil {
		uploadCtx = context.Background()
	}

	go s.runDraftAttachmentUpload(uploadCtx, startUserID, botID, gen, localID, cleanName, bytesCopy)
	return localID, nil
}

// EnqueueDraftAttachmentPaths reads and enqueues one or more local file paths (from picker, drag-drop, or clipboard files).
// Rejects directories without recursing and returns the count added plus the first user-friendly warning if any.
func (s *AppState) EnqueueDraftAttachmentPaths(ctx context.Context, botID string, paths []string) (int, string) {
	if botID == "" || len(paths) == 0 {
		return 0, ""
	}
	added := 0
	firstWarn := ""
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		filename, _, data, err := ValidateAndReadAttachmentPath(p)
		if err != nil {
			if firstWarn == "" {
				firstWarn = err.Error()
			}
			continue
		}
		if _, err := s.EnqueueDraftAttachmentBytes(ctx, botID, filename, data); err != nil {
			if firstWarn == "" {
				firstWarn = err.Error()
			}
			continue
		}
		added++
	}
	if firstWarn != "" {
		s.setBotAttachmentNotice(botID, firstWarn)
	}
	return added, firstWarn
}

func (s *AppState) runDraftAttachmentUpload(ctx context.Context, startUserID, botID string, gen uint64, localID, filename string, data []byte) {
	dto, err := s.Client.UploadAttachment(ctx, botID, filename, data)

	s.mu.Lock()
	sameUser := s.cachedUserID == startUserID
	stale := !sameUser || s.draftGen[botID] != gen || s.deletedBots[botID]
	if stale {
		s.mu.Unlock()
		// Clean up orphan remote pending attachment if upload succeeded after draft was cleared/bot deleted/account switched.
		if err == nil && dto.ID != "" && sameUser {
			go func(attID string) {
				_ = s.Client.DeleteAttachment(context.Background(), attID)
			}(dto.ID)
		}
		return
	}

	list := s.draftAttachments[botID]
	idx := -1
	for i := range list {
		if list[i].LocalID == localID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		if err == nil && dto.ID != "" {
			go func(attID string) {
				_ = s.Client.DeleteAttachment(context.Background(), attID)
			}(dto.ID)
		}
		return
	}

	if err != nil {
		list[idx].Status = DraftAttachmentFailed
		list[idx].Error = friendlyAttachmentError(err)
		s.draftAttachments[botID] = list
		s.mu.Unlock()
		s.publishBotDraftAttachments(botID)
		return
	}

	dtoCopy := dto
	list[idx].Status = DraftAttachmentReady
	list[idx].Error = ""
	if dto.Kind != "" {
		list[idx].Kind = dto.Kind
	}
	if dto.Filename != "" {
		list[idx].Filename = dto.Filename
	}
	if dto.SizeBytes > 0 {
		list[idx].SizeBytes = dto.SizeBytes
	}
	list[idx].DTO = &dtoCopy
	// Release local bytes for non-image documents; for images keep compact thumbnail or release raw once thumb cached.
	if dto.Kind != protocol.AttachmentKindImage {
		list[idx].LocalBytes = nil
	}
	s.draftAttachments[botID] = list
	s.mu.Unlock()

	s.publishBotDraftAttachments(botID)
	s.persistBotDraftAttachments(startUserID, botID)
}

// RetryDraftAttachment retries uploading a previously failed attachment in botID's draft queue.
func (s *AppState) RetryDraftAttachment(ctx context.Context, botID, localID string) error {
	if s.isOffline() {
		return errors.New(T("err.offline_readonly"))
	}
	s.mu.Lock()
	list := s.draftAttachments[botID]
	idx := -1
	for i := range list {
		if list[i].LocalID == localID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return errors.New(T("att.not_found"))
	}
	if list[idx].Status != DraftAttachmentFailed || len(list[idx].LocalBytes) == 0 {
		s.mu.Unlock()
		return errors.New(T("att.cannot_retry"))
	}
	if list[idx].Kind == protocol.AttachmentKindImage && !s.cachedVisionSupported {
		s.mu.Unlock()
		s.setBotAttachmentNotice(botID, protocol.VisionUnsupportedMessage)
		return errors.New(protocol.VisionUnsupportedMessage)
	}
	list[idx].Status = DraftAttachmentUploading
	list[idx].Error = ""
	startUserID := s.cachedUserID
	gen := s.draftGen[botID]
	filename := list[idx].Filename
	bytesCopy := append([]byte(nil), list[idx].LocalBytes...)
	s.draftAttachments[botID] = list
	bgCtx := s.bgCtx
	s.mu.Unlock()

	s.publishBotDraftAttachments(botID)
	uploadCtx := ctx
	if uploadCtx == nil {
		uploadCtx = bgCtx
	}
	if uploadCtx == nil {
		uploadCtx = context.Background()
	}
	go s.runDraftAttachmentUpload(uploadCtx, startUserID, botID, gen, localID, filename, bytesCopy)
	return nil
}

// RemoveDraftAttachment removes a single pending attachment from botID's draft queue and deletes
// any unattached pending remote blob in the background.
func (s *AppState) RemoveDraftAttachment(ctx context.Context, botID, localID string) {
	s.mu.Lock()
	list := s.draftAttachments[botID]
	next := make([]DraftAttachment, 0, len(list))
	var remoteDeleteID string
	for _, item := range list {
		if item.LocalID == localID {
			if item.DTO != nil && item.DTO.ID != "" && item.DTO.Status == protocol.AttachmentStatusPending {
				remoteDeleteID = item.DTO.ID
			}
			continue
		}
		next = append(next, item)
	}
	s.draftAttachments[botID] = next
	uid := s.cachedUserID
	empty := len(next) == 0
	s.mu.Unlock()

	s.publishBotDraftAttachments(botID)
	if empty {
		s.setBotAttachmentNotice(botID, "")
	}
	s.persistBotDraftAttachments(uid, botID)

	if remoteDeleteID != "" {
		delCtx := ctx
		if delCtx == nil {
			delCtx = context.Background()
		}
		go func(id string) {
			_ = s.Client.DeleteAttachment(delCtx, id)
		}(remoteDeleteID)
	}
}

// ClearDraftAttachments clears botID's draft attachment queue, invalidating in-flight uploads via draftGen.
func (s *AppState) ClearDraftAttachments(botID string, deleteRemote bool) {
	s.mu.Lock()
	if s.draftGen == nil {
		s.draftGen = make(map[string]uint64)
	}
	s.draftGen[botID]++
	prev := s.draftAttachments[botID]
	delete(s.draftAttachments, botID)
	uid := s.cachedUserID
	s.mu.Unlock()

	s.publishBotDraftAttachments(botID)
	s.setBotAttachmentNotice(botID, "")
	s.persistBotDraftAttachments(uid, botID)

	if deleteRemote {
		for _, item := range prev {
			if item.DTO != nil && item.DTO.ID != "" && item.DTO.Status == protocol.AttachmentStatusPending {
				id := item.DTO.ID
				go func(attID string) {
					_ = s.Client.DeleteAttachment(context.Background(), attID)
				}(id)
			}
		}
	}
}

// SendComposerMessage validates and sends text + ready draft attachments for botID.
// Preserves already-uploaded draft attachments if the send request fails so the user can retry without re-uploading.
func (s *AppState) SendComposerMessage(ctx context.Context, botID, content string, replyToID *string) (protocol.SendMessageResponse, error) {
	drafts := s.DraftAttachmentsForBot(botID)
	if DraftHasUploading(drafts) {
		return protocol.SendMessageResponse{}, errors.New(T("att.uploading_wait"))
	}
	if DraftHasFailed(drafts) {
		return protocol.SendMessageResponse{}, errors.New(T("att.has_failed"))
	}
	if len(drafts) > protocol.MaxAttachmentsPerMessage {
		return protocol.SendMessageResponse{}, errors.New(MaxAttachmentsExceededText())
	}
	if !s.ActiveVisionSupported() && DraftNeedsVision(drafts) {
		msg := LocalizeAPIError(s.ResolvedLang.Peek(), protocol.ErrVisionNotSupported, http.StatusBadRequest, "")
		s.setBotAttachmentNotice(botID, msg)
		return protocol.SendMessageResponse{}, &APIError{
			StatusCode: http.StatusBadRequest,
			Code:       protocol.ErrVisionNotSupported,
			Message:    msg,
		}
	}

	attIDs := make([]string, 0, len(drafts))
	for _, item := range drafts {
		if item.Status == DraftAttachmentReady && item.DTO != nil && item.DTO.ID != "" {
			attIDs = append(attIDs, item.DTO.ID)
		}
	}
	resp, err := s.SendMessageWithAttachments(ctx, botID, content, replyToID, attIDs)
	if err != nil {
		return protocol.SendMessageResponse{}, err
	}
	// Clear draft attachment queue only after server accepted and bound attachments to the message.
	s.ClearDraftAttachments(botID, false)
	return resp, nil
}

// --- Thumbnail & Content Caching (with strict cachedUserID isolation) ---

// GetCachedThumbnail returns cached thumbnail bytes for attachmentID if owned by the active user.
func (s *AppState) GetCachedThumbnail(attachmentID string) ([]byte, bool) {
	if attachmentID == "" {
		return nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.thumbCacheUserID != "" && s.thumbCacheUserID != s.cachedUserID {
		return nil, false
	}
	raw, ok := s.thumbBytes[attachmentID]
	if !ok || len(raw) == 0 {
		return nil, false
	}
	return append([]byte(nil), raw...), true
}

// EnsureThumbnailLoaded lazily hydrates an image attachment thumbnail from SQLite and/or server (with ETag 304),
// guarded by active userID & cache generation so cross-account or post-logout callbacks never pollute memory.
func (s *AppState) EnsureThumbnailLoaded(botID string, att protocol.AttachmentDTO) {
	if att.ID == "" || att.Kind != protocol.AttachmentKindImage {
		return
	}
	s.mu.Lock()
	uid := s.cachedUserID
	if uid == "" {
		s.mu.Unlock()
		return
	}
	if s.thumbCacheUserID != "" && s.thumbCacheUserID != uid {
		s.clearAttachmentCachesLocked()
	}
	s.thumbCacheUserID = uid
	if len(s.thumbBytes[att.ID]) > 0 {
		s.mu.Unlock()
		return
	}
	if s.thumbInFlight[att.ID] {
		s.mu.Unlock()
		return
	}
	s.thumbInFlight[att.ID] = true
	gen := s.attCacheGen
	bgCtx := s.bgCtx
	s.mu.Unlock()

	if bgCtx == nil {
		bgCtx = context.Background()
	}

	go func(startUID, bID string, a protocol.AttachmentDTO, cacheGen uint64) {
		defer func() {
			s.mu.Lock()
			if s.attCacheGen == cacheGen {
				delete(s.thumbInFlight, a.ID)
			}
			s.mu.Unlock()
		}()

		var cachedETag string
		if s.Store != nil {
			if etag, data, err := s.Store.LoadAttachmentThumb(startUID, a.ID); err == nil && len(data) > 0 {
				cachedETag = etag
				if s.storeThumbInMemory(startUID, bID, a.ID, etag, data, cacheGen) {
					s.bumpAttachmentThumbVersion()
				}
				if a.ETag != "" && etag == a.ETag {
					return
				}
			}
		}

		if s.isOffline() {
			return
		}

		data, _, etag, notModified, err := s.Client.GetAttachmentThumbnail(bgCtx, a.ID, cachedETag)
		if err != nil {
			return
		}
		if notModified {
			if etag != "" {
				s.mu.Lock()
				if s.cachedUserID == startUID && s.attCacheGen == cacheGen {
					s.thumbETags[a.ID] = etag
				}
				s.mu.Unlock()
			}
			return
		}
		if len(data) == 0 {
			return
		}
		if s.storeThumbInMemory(startUID, bID, a.ID, etag, data, cacheGen) {
			if s.Store != nil {
				_ = s.Store.SaveAttachmentThumb(startUID, bID, a.ID, etag, data)
			}
			s.bumpAttachmentThumbVersion()
		}
	}(uid, botID, att, gen)
}

func (s *AppState) storeThumbInMemory(startUID, botID, attID, etag string, data []byte, cacheGen uint64) bool {
	cp := append([]byte(nil), data...)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cachedUserID != startUID || s.attCacheGen != cacheGen || (botID != "" && s.deletedBots[botID]) {
		return false
	}
	if s.thumbBytes == nil {
		s.thumbBytes = make(map[string][]byte)
	}
	if s.thumbETags == nil {
		s.thumbETags = make(map[string]string)
	}
	if s.thumbBotIDs == nil {
		s.thumbBotIDs = make(map[string]string)
	}
	s.thumbCacheUserID = startUID
	s.thumbBytes[attID] = cp
	s.thumbETags[attID] = etag
	s.thumbBotIDs[attID] = botID
	return true
}

func (s *AppState) bumpAttachmentThumbVersion() {
	s.dispatch(func() {
		s.AttachmentThumbVersion.Set(s.AttachmentThumbVersion.Peek() + 1)
	})
}

// FetchAttachmentContent downloads the full original bytes of an attachment (with auth & ownership check).
func (s *AppState) FetchAttachmentContent(ctx context.Context, att protocol.AttachmentDTO) ([]byte, string, error) {
	if att.ID == "" {
		return nil, "", errors.New(T("att.invalid_id"))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	data, ct, _, _, err := s.Client.GetAttachmentContent(ctx, att.ID, "")
	if err != nil {
		return nil, "", err
	}
	return data, ct, nil
}

func (s *AppState) resolvedAttachmentCacheDir() string {
	s.mu.RLock()
	baseDir := s.attachmentCacheDir
	s.mu.RUnlock()
	if baseDir == "" {
		baseDir = filepath.Join(os.TempDir(), "fairy-desktop-attachments")
	}
	return baseDir
}

// DownloadAttachmentToCacheFile fetches an attachment's raw content and writes it atomically (mode 0600)
// into a per-user/per-bot app cache directory for opening with the OS default application.
func (s *AppState) DownloadAttachmentToCacheFile(ctx context.Context, att protocol.AttachmentDTO) (string, error) {
	data, _, err := s.FetchAttachmentContent(ctx, att)
	if err != nil {
		return "", err
	}
	uid := s.currentUserID()
	if uid == "" {
		uid = "anon"
	}
	botID := att.BotID
	if botID == "" {
		botID = "shared"
	}
	baseDir := s.resolvedAttachmentCacheDir()
	targetDir := filepath.Join(baseDir, SanitizeAttachmentFilename(uid), SanitizeAttachmentFilename(botID))
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		return "", fmt.Errorf("create attachment cache dir: %w", err)
	}
	dst := filepath.Join(targetDir, buildSafeCacheFilename(att.ID, att.Filename))
	tmp, err := os.CreateTemp(targetDir, ".dl-*")
	if err != nil {
		return "", fmt.Errorf("create temp attachment file: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	_ = os.Chmod(tmpPath, 0o600)
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return dst, nil
}

// clearAttachmentCachesLocked clears all in-memory attachment caches and draft queues. Caller MUST hold s.mu.
func (s *AppState) clearAttachmentCachesLocked() string {
	prevUser := s.thumbCacheUserID
	if prevUser == "" {
		prevUser = s.cachedUserID
	}
	s.attCacheGen++
	s.thumbCacheUserID = ""
	s.thumbBytes = make(map[string][]byte)
	s.thumbETags = make(map[string]string)
	s.thumbBotIDs = make(map[string]string)
	s.thumbInFlight = make(map[string]bool)
	s.draftAttachments = make(map[string][]DraftAttachment)
	s.draftGen = make(map[string]uint64)
	return prevUser
}

func (s *AppState) removeAttachmentDiskCache(userID, botID string) {
	baseDir := s.resolvedAttachmentCacheDir()
	if baseDir == "" || strings.TrimSpace(userID) == "" {
		return
	}
	if strings.TrimSpace(botID) != "" {
		_ = os.RemoveAll(filepath.Join(baseDir, SanitizeAttachmentFilename(userID), SanitizeAttachmentFilename(botID)))
		return
	}
	_ = os.RemoveAll(filepath.Join(baseDir, SanitizeAttachmentFilename(userID)))
}

func (s *AppState) clearBotAttachmentCacheLocked(botID string) {
	if botID == "" {
		return
	}
	if s.draftGen == nil {
		s.draftGen = make(map[string]uint64)
	}
	s.draftGen[botID]++
	delete(s.draftAttachments, botID)
	for attID, bID := range s.thumbBotIDs {
		if bID == botID {
			delete(s.thumbBytes, attID)
			delete(s.thumbETags, attID)
			delete(s.thumbBotIDs, attID)
			delete(s.thumbInFlight, attID)
		}
	}
}

func friendlyAttachmentError(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && strings.TrimSpace(apiErr.Message) != "" {
		return strings.TrimSpace(apiErr.Message)
	}
	return err.Error()
}
