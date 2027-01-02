package attachment

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	dpdf "github.com/dslipak/pdf"
	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
	"golang.org/x/text/encoding/simplifiedchinese"
	xunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	pdfSniffTimeout           = 2 * time.Second
	textSniffNULBytes         = 8 * 1024
	maxFilenameBytes          = 255
	maxScannedBitmapRawBytes  = 32 * 1024 * 1024
	maxScannedBitmapDimension = 8192
)

var (
	pngMagic  = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	gif87aMag = []byte("GIF87a")
	gif89aMag = []byte("GIF89a")
	pdfMagic  = []byte("%PDF-")
	zipMagic  = []byte{'P', 'K', 0x03, 0x04}
)

// ParsedAttachment holds the validated lightweight metadata from an uploaded file.
type ParsedAttachment struct {
	Kind                protocol.AttachmentKind
	Filename            string
	MIMEType            string
	SizeBytes           int64
	SHA256              string
	Width               *int
	Height              *int
	PageCount           *int
	ThumbMIMEType       *string
	ThumbData           []byte
	ExtractedText       string
	ExtractedTruncated  bool
	ExtractedTokenCount int
	SummaryPlaceholder  string
	IsScannedPDF        bool
	ScannedPageImages   [][]byte // Retained for backward compatibility; always nil on V2.10 lightweight upload
	ParseWarning        string
	IsEncrypted         bool
	EXIFOriented        bool
	TextEncoding        string
}

// Shared extension maps live in shared/protocol so client preflight and server validation stay 100% aligned.

// SanitizeFilename strips directory prefixes, path separators, control characters, and enforces 255-byte limit.
func SanitizeFilename(raw string) string {
	// Replace backslashes before base extraction so Windows paths are stripped safely.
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
	if len(cleaned) > maxFilenameBytes {
		ext := filepath.Ext(cleaned)
		if len(ext) > 32 {
			ext = ""
		}
		baseBudget := maxFilenameBytes - len(ext)
		if baseBudget < 1 {
			baseBudget = maxFilenameBytes
			ext = ""
		}
		cleaned = truncateUTF8Bytes(strings.TrimSuffix(cleaned, ext), baseBudget) + ext
	}
	return cleaned
}

// ParseUpload validates magic bytes, enforces size/dimension/zip-bomb/timeout limits,
// generates thumbnails for images, and extracts safe text (or scanned page bitmaps) for documents.
// Client-declared Content-Type and extensions are NEVER trusted to allow unsafe formats.
func ParseUpload(ctx context.Context, rawFilename string, declaredContentType string, data []byte) (*ParsedAttachment, error) {
	if len(data) == 0 {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "附件内容为空，请重新选择文件")
	}
	if int64(len(data)) > protocol.MaxDocumentAttachmentBytes {
		return nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "文档附件大小不能超过 20 MB")
	}

	filename := SanitizeFilename(rawFilename)
	ext := strings.ToLower(filepath.Ext(filename))
	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])

	// 1. Sniff real magic bytes first (never trust declared Content-Type).
	if imgMIME, ok := detectImageMagic(data); ok {
		if int64(len(data)) > protocol.MaxImageAttachmentBytes {
			return nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "图片附件大小不能超过 10 MB")
		}
		return parseImageAttachment(filename, imgMIME, shaHex, data)
	}

	// Reject spoofed image uploads (e.g., SVG/HTML/text renamed to .png or declared image/*).
	declLower := strings.ToLower(strings.TrimSpace(declaredContentType))
	if _, isImgExt := protocol.AttachmentImageExtensions[ext]; isImgExt || strings.HasPrefix(declLower, "image/") {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "仅支持有效的 PNG、JPEG、WebP 或 GIF 图片")
	}

	// Explicitly reject dangerous web/executable formats even when renamed.
	if _, blocked := protocol.AttachmentDisallowedExtensions[ext]; blocked {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持该文件类型")
	}
	if looksLikeExecutableBinary(data) {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持可执行程序或二进制文件")
	}

	// 2. PDF branch (%PDF- magic): lightweight metadata sniff only (2s timeout, zero full-text/bitmap extraction).
	if bytes.HasPrefix(data, pdfMagic) {
		return parsePDFAttachment(ctx, filename, shaHex, data)
	}

	// 3. OOXML Office (.docx / .xlsx / .pptx) and V4.5 Skill package (.zip / .skill) branch.
	if bytes.HasPrefix(data, zipMagic) {
		switch ext {
		case ".docx":
			return parseOfficeAttachment(ctx, filename, shaHex, data, protocol.AttachmentMIMEDOCX, []string{"[Content_Types].xml", "word/document.xml"}, "Word (.docx)")
		case ".xlsx":
			return parseOfficeAttachment(ctx, filename, shaHex, data, protocol.AttachmentMIMEXLSX, []string{"[Content_Types].xml", "xl/workbook.xml"}, "Excel (.xlsx)")
		case ".pptx":
			return parseOfficeAttachment(ctx, filename, shaHex, data, protocol.AttachmentMIMEPPTX, []string{"[Content_Types].xml", "ppt/presentation.xml"}, "PowerPoint (.pptx)")
		case ".zip", ".skill":
			return parseSkillArchiveAttachment(ctx, filename, shaHex, data)
		default:
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "仅支持 .docx、.xlsx 或 .pptx 格式的办公文档")
		}
	}

	// Reject mismatched document extensions whose magic bytes don't match.
	switch ext {
	case ".pdf":
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无效的 PDF 文件格式")
	case ".docx":
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无效的 Word (.docx) 文件格式")
	case ".xlsx":
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无效的 Excel (.xlsx) 文件格式")
	case ".pptx":
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无效的 PowerPoint (.pptx) 文件格式")
	}

	// 4. Plain text / Markdown / CSV / structured / code branch (UTF-8 / UTF-16 BOM / GB18030).
	return parseTextDocumentAttachment(filename, ext, shaHex, data)
}

func detectImageMagic(data []byte) (string, bool) {
	if len(data) >= len(pngMagic) && bytes.Equal(data[:len(pngMagic)], pngMagic) {
		return "image/png", true
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg", true
	}
	if len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return "image/webp", true
	}
	if len(data) >= 6 && (bytes.Equal(data[:6], gif87aMag) || bytes.Equal(data[:6], gif89aMag)) {
		return "image/gif", true
	}
	return "", false
}

func looksLikeExecutableBinary(data []byte) bool {
	// Executable magic headers: ELF, Mach-O (32/64/fat), PE/MZ with binary bytes.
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

func isWithinAttachmentImageDimensions(w, h int) bool {
	return protocol.IsWithinAttachmentImageDimensions(w, h)
}

func parseImageAttachment(filename, mimeType, shaHex string, data []byte) (*ParsedAttachment, error) {
	img, _, oriented, err := DecodeUprightImage(data)
	if err != nil {
		switch {
		case errors.Is(err, ErrImageDimensionsExceeded):
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "图片分辨率不能超过 8192×8192（总像素不超过 3200 万）")
		case errors.Is(err, ErrImageDecodeFailed):
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "图片解码失败，请上传有效的图片文件")
		default:
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "图片文件已损坏或格式不受支持")
		}
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()

	thumbData, thumbMIME, err := buildThumbnail(img)
	if err != nil {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "生成图片缩略图失败")
	}

	wVal, hVal := w, h
	summary := fmt.Sprintf("[Image: %s (%dx%d)]", filename, w, h)
	return &ParsedAttachment{
		Kind:               protocol.AttachmentKindImage,
		Filename:           filename,
		MIMEType:           mimeType,
		SizeBytes:          int64(len(data)),
		SHA256:             shaHex,
		Width:              &wVal,
		Height:             &hVal,
		ThumbMIMEType:      &thumbMIME,
		ThumbData:          thumbData,
		SummaryPlaceholder: summary,
		EXIFOriented:       oriented,
	}, nil
}

func decodeImageFrame(data []byte, mimeType string) (image.Image, error) {
	r := bytes.NewReader(data)
	switch mimeType {
	case "image/png":
		return png.Decode(r)
	case "image/jpeg":
		return jpeg.Decode(r)
	case "image/webp":
		return webp.Decode(r)
	case "image/gif":
		// Always extract only the first frame for GIFs.
		return gif.Decode(r)
	default:
		return nil, errors.New("unsupported image mime type")
	}
}

func parsePNGDimensions(data []byte) (int, int, bool) {
	if len(data) < len(pngMagic) || !bytes.Equal(data[:len(pngMagic)], pngMagic) {
		return 0, 0, false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

func parseJPEGDimensions(data []byte) (int, int, bool) {
	if len(data) < 3 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return 0, 0, false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

func parseGIFDimensions(data []byte) (int, int, bool) {
	if len(data) < 10 || (!bytes.Equal(data[:6], gif87aMag) && !bytes.Equal(data[:6], gif89aMag)) {
		return 0, 0, false
	}
	cfg, err := gif.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

func parseVP8KeyframeDims(payload []byte) (int, int, bool) {
	if len(payload) < 10 {
		return 0, 0, false
	}
	if payload[0]&0x01 != 0 || payload[3] != 0x9D || payload[4] != 0x01 || payload[5] != 0x2A {
		return 0, 0, false
	}
	w := int(binary.LittleEndian.Uint16(payload[6:8]) & 0x3FFF)
	h := int(binary.LittleEndian.Uint16(payload[8:10]) & 0x3FFF)
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func parseVP8LDims(payload []byte) (int, int, bool) {
	if len(payload) < 5 || payload[0] != 0x2F {
		return 0, 0, false
	}
	bits := binary.LittleEndian.Uint32(payload[1:5])
	if (bits >> 29) != 0 {
		return 0, 0, false
	}
	w := int(bits&0x3FFF) + 1
	h := int((bits>>14)&0x3FFF) + 1
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

// parseWebPDimensions validates RIFF/WEBP container and real VP8/VP8L frame chunks,
// strictly rejecting spoofed 30-byte VP8X stubs without an image bitstream.
func parseWebPDimensions(data []byte) (int, int, bool) {
	if len(data) < 20 {
		return 0, 0, false
	}
	if !bytes.Equal(data[0:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
		return 0, 0, false
	}
	riffSize := binary.LittleEndian.Uint32(data[4:8])
	if riffSize < 12 || uint64(riffSize)+8 > uint64(len(data)) {
		return 0, 0, false
	}
	end := int(riffSize) + 8
	chunkTag := string(data[12:16])
	chunkSize := binary.LittleEndian.Uint32(data[16:20])
	if chunkSize == 0 || uint64(20)+uint64(chunkSize) > uint64(end) {
		return 0, 0, false
	}
	payload := data[20 : 20+int(chunkSize)]

	switch chunkTag {
	case "VP8 ":
		return parseVP8KeyframeDims(payload)
	case "VP8L":
		return parseVP8LDims(payload)
	case "VP8X":
		if chunkSize != 10 {
			return 0, 0, false
		}
		if payload[0]&0xC1 != 0 || payload[1] != 0 || payload[2] != 0 || payload[3] != 0 {
			return 0, 0, false
		}
		canvasW := int(uint32(payload[4])|uint32(payload[5])<<8|uint32(payload[6])<<16) + 1
		canvasH := int(uint32(payload[7])|uint32(payload[8])<<8|uint32(payload[9])<<16) + 1
		if canvasW <= 0 || canvasH <= 0 {
			return 0, 0, false
		}
		offset := 20 + int(chunkSize)
		if chunkSize%2 == 1 {
			offset++
		}
		foundImageFrame := false
		for offset+8 <= end {
			tag := string(data[offset : offset+4])
			sz := binary.LittleEndian.Uint32(data[offset+4 : offset+8])
			if uint64(offset+8)+uint64(sz) > uint64(end) {
				return 0, 0, false
			}
			sub := data[offset+8 : offset+8+int(sz)]
			switch tag {
			case "VP8 ":
				fw, fh, ok := parseVP8KeyframeDims(sub)
				if !ok || !isWithinAttachmentImageDimensions(fw, fh) {
					return 0, 0, false
				}
				foundImageFrame = true
			case "VP8L":
				fw, fh, ok := parseVP8LDims(sub)
				if !ok || !isWithinAttachmentImageDimensions(fw, fh) {
					return 0, 0, false
				}
				foundImageFrame = true
			}
			next := offset + 8 + int(sz)
			if sz%2 == 1 {
				next++
			}
			offset = next
		}
		if !foundImageFrame {
			return 0, 0, false
		}
		return canvasW, canvasH, true
	default:
		return 0, 0, false
	}
}

func resizeImageMaxEdge(src image.Image, maxEdge int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || maxEdge <= 0 || (w <= maxEdge && h <= maxEdge) {
		return src
	}
	var dstW, dstH int
	if w >= h {
		dstW = maxEdge
		dstH = int(float64(h) * float64(maxEdge) / float64(w))
	} else {
		dstH = maxEdge
		dstW = int(float64(w) * float64(maxEdge) / float64(h))
	}
	if dstW < 1 {
		dstW = 1
	}
	if dstH < 1 {
		dstH = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	// Fill white background so transparent PNG/WebP/GIF images render cleanly when encoded as JPEG.
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.BiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

func flattenOnWhite(src image.Image) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	return dst
}

func buildThumbnail(src image.Image) ([]byte, string, error) {
	scaled := resizeImageMaxEdge(src, protocol.MaxAttachmentThumbEdge)
	flat := flattenOnWhite(scaled)
	for _, quality := range []int{80, 68, 55, 42} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, flat, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", err
		}
		if buf.Len() <= protocol.MaxAttachmentThumbBytes {
			return buf.Bytes(), "image/jpeg", nil
		}
	}
	// Fallback: shrink edge further if still over 128 KiB.
	smaller := flattenOnWhite(resizeImageMaxEdge(src, 200))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, smaller, &jpeg.Options{Quality: 60}); err != nil {
		return nil, "", err
	}
	if buf.Len() > protocol.MaxAttachmentThumbBytes {
		return nil, "", errors.New("thumbnail exceeds size limit")
	}
	return buf.Bytes(), "image/jpeg", nil
}

// --- Lightweight PDF metadata sniff (2s timeout + panic recovery + /Encrypt detection) ---

type pdfSniffResult struct {
	pageCount    *int
	isEncrypted  bool
	parseWarning string
}

// SniffPDFMetadata performs a fast upload-time PDF inspection (2s timeout + panic guard):
// detects /Encrypt dictionaries outside content streams and reads only r.NumPage() without
// extracting full text or page bitmaps.
func SniffPDFMetadata(ctx context.Context, data []byte) (pageCount *int, isEncrypted bool, parseWarning string) {
	if detectPDFEncrypted(data) {
		return nil, true, "该 PDF 已加密，暂无法直接读取内容"
	}

	sniffCtx, cancel := context.WithTimeout(ctx, pdfSniffTimeout)
	defer cancel()

	resCh := make(chan pdfSniffResult, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				resCh <- pdfSniffResult{
					parseWarning: "PDF 结构较特殊，将在对话中按需读取",
				}
			}
		}()

		r, err := dpdf.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			errLower := strings.ToLower(err.Error())
			if strings.Contains(errLower, "encrypt") || strings.Contains(errLower, "password") {
				resCh <- pdfSniffResult{
					isEncrypted:  true,
					parseWarning: "该 PDF 已加密，暂无法直接读取内容",
				}
				return
			}
			resCh <- pdfSniffResult{
				parseWarning: "PDF 结构较特殊，将在对话中按需读取",
			}
			return
		}

		n := r.NumPage()
		var pc *int
		if n >= 1 {
			v := n
			pc = &v
		}
		resCh <- pdfSniffResult{pageCount: pc}
	}()

	select {
	case res := <-resCh:
		return res.pageCount, res.isEncrypted, sanitizeUserParseWarning(res.parseWarning)
	case <-sniffCtx.Done():
		return nil, false, "PDF 页数嗅探超时，将在对话中按需读取"
	}
}

// detectPDFEncrypted scans PDF dictionary regions outside stream...endstream payloads
// for an /Encrypt key followed by a PDF delimiter.
func detectPDFEncrypted(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	needle := []byte("/Encrypt")
	streamKw := []byte("stream")
	endStreamKw := []byte("endstream")

	pos := 0
	for pos < len(data) {
		encIdx := bytes.Index(data[pos:], needle)
		if encIdx < 0 {
			return false
		}
		streamIdx := bytes.Index(data[pos:], streamKw)
		if streamIdx >= 0 && streamIdx < encIdx {
			sPos := pos + streamIdx
			prevOK := sPos == 0 || isPDFDelimiterOrSpace(data[sPos-1])
			after := sPos + len(streamKw)
			nextOK := after < len(data) && (data[after] == '\n' || (data[after] == '\r' && after+1 < len(data) && data[after+1] == '\n'))
			if prevOK && nextOK {
				endIdx := bytes.Index(data[after:], endStreamKw)
				if endIdx < 0 {
					return false
				}
				pos = after + endIdx + len(endStreamKw)
				continue
			}
			pos = sPos + len(streamKw)
			continue
		}

		hit := pos + encIdx
		afterHit := hit + len(needle)
		if afterHit >= len(data) || isPDFDelimiterOrSpace(data[afterHit]) {
			prevOK := hit == 0 || isPDFDelimiterOrSpace(data[hit-1])
			if prevOK && hasNearbyDictMarker(data, hit) {
				return true
			}
		}
		pos = afterHit
	}
	return false
}

func isPDFDelimiterOrSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '\f', 0x00, '<', '>', '[', ']', '(', ')', '/', '%':
		return true
	default:
		return false
	}
}

func hasNearbyDictMarker(data []byte, hit int) bool {
	start := hit - 512
	if start < 0 {
		start = 0
	}
	end := hit + 512
	if end > len(data) {
		end = len(data)
	}
	return bytes.Contains(data[start:hit], []byte("<<")) || bytes.Contains(data[hit:end], []byte(">>"))
}

func parsePDFAttachment(ctx context.Context, filename, shaHex string, data []byte) (*ParsedAttachment, error) {
	pageCount, isEncrypted, parseWarning := SniffPDFMetadata(ctx, data)
	summary := buildLightSummaryPlaceholder(filename, protocol.AttachmentMIMEPDF, int64(len(data)), pageCount, isEncrypted)
	return &ParsedAttachment{
		Kind:                protocol.AttachmentKindDocument,
		Filename:            filename,
		MIMEType:            protocol.AttachmentMIMEPDF,
		SizeBytes:           int64(len(data)),
		SHA256:              shaHex,
		PageCount:           pageCount,
		ExtractedText:       "",
		ExtractedTruncated:  false,
		ExtractedTokenCount: 0,
		SummaryPlaceholder:  summary,
		IsScannedPDF:        false,
		ScannedPageImages:   nil,
		ParseWarning:        parseWarning,
		IsEncrypted:         isEncrypted,
	}, nil
}

func extractRawPDFJPEGStreams(ctx context.Context, rawPDF []byte, maxImages int) [][]byte {
	var out [][]byte
	offset := 0
	for len(out) < maxImages && offset < len(rawPDF) {
		if ctx.Err() != nil {
			break
		}
		idx := bytes.Index(rawPDF[offset:], []byte("stream"))
		if idx < 0 {
			break
		}
		streamPos := offset + idx
		// Inspect up to 512 bytes before "stream" for image dictionary cues.
		dictStart := streamPos - 512
		if dictStart < 0 {
			dictStart = 0
		}
		dictSlice := rawPDF[dictStart:streamPos]
		dataStart := streamPos + len("stream")
		if dataStart < len(rawPDF) && rawPDF[dataStart] == '\r' {
			dataStart++
		}
		if dataStart < len(rawPDF) && rawPDF[dataStart] == '\n' {
			dataStart++
		}
		endIdx := bytes.Index(rawPDF[dataStart:], []byte("endstream"))
		if endIdx < 0 {
			break
		}
		streamData := bytes.TrimSpace(rawPDF[dataStart : dataStart+endIdx])
		offset = dataStart + endIdx + len("endstream")

		if !bytes.Contains(dictSlice, []byte("/Image")) || !bytes.Contains(dictSlice, []byte("DCTDecode")) {
			continue
		}
		if len(streamData) < 3 || len(streamData) > protocol.MaxImageAttachmentBytes || streamData[0] != 0xFF || streamData[1] != 0xD8 || streamData[2] != 0xFF {
			continue
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(streamData))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxScannedBitmapDimension || cfg.Height > maxScannedBitmapDimension {
			continue
		}
		pixels := int64(cfg.Width) * int64(cfg.Height)
		if pixels <= 0 || pixels > protocol.MaxAttachmentImagePixels || pixels*3 > maxScannedBitmapRawBytes {
			continue
		}
		img, err := jpeg.Decode(bytes.NewReader(streamData))
		if err != nil {
			continue
		}
		if encoded, err := encodeScannedPageJPEG(img); err == nil {
			out = append(out, encoded)
		}
	}
	return out
}

func extractFlatePageBitmapSafe(r *dpdf.Reader, pageNum int) (out []byte) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	p := r.Page(pageNum)
	if p.V.IsNull() {
		return nil
	}
	res := p.Resources()
	if res.IsNull() {
		return nil
	}
	xobjs := res.Key("XObject")
	if xobjs.IsNull() || xobjs.Kind() != dpdf.Dict {
		return nil
	}
	for _, key := range xobjs.Keys() {
		obj := xobjs.Key(key)
		if obj.Kind() != dpdf.Stream {
			continue
		}
		if obj.Key("Subtype").Name() != "Image" {
			continue
		}
		filter := obj.Key("Filter")
		if filter.Kind() != dpdf.Name || filter.Name() != "FlateDecode" {
			continue
		}
		w := int(obj.Key("Width").Int64())
		h := int(obj.Key("Height").Int64())
		bpc := int(obj.Key("BitsPerComponent").Int64())
		cs := obj.Key("ColorSpace").Name()
		if w <= 0 || h <= 0 || w > maxScannedBitmapDimension || h > maxScannedBitmapDimension || bpc != 8 {
			continue
		}
		var channels int
		switch cs {
		case "DeviceRGB":
			channels = 3
		case "DeviceGray":
			channels = 1
		default:
			continue
		}
		expected := int64(w) * int64(h) * int64(channels)
		if expected <= 0 || expected > maxScannedBitmapRawBytes {
			continue
		}
		rc := obj.Reader()
		if rc == nil {
			continue
		}
		pixels, err := io.ReadAll(io.LimitReader(rc, expected+1))
		_ = rc.Close()
		if err != nil || int64(len(pixels)) < expected {
			continue
		}
		rgba := image.NewRGBA(image.Rect(0, 0, w, h))
		if channels == 3 {
			idx := 0
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					rgba.SetRGBA(x, y, color.RGBA{R: pixels[idx], G: pixels[idx+1], B: pixels[idx+2], A: 255})
					idx += 3
				}
			}
		} else {
			idx := 0
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					v := pixels[idx]
					rgba.SetRGBA(x, y, color.RGBA{R: v, G: v, B: v, A: 255})
					idx++
				}
			}
		}
		if encoded, err := encodeScannedPageJPEG(rgba); err == nil {
			return encoded
		}
	}
	return nil
}

func encodeScannedPageJPEG(img image.Image) ([]byte, error) {
	scaled := flattenOnWhite(resizeImageMaxEdge(img, protocol.MaxAttachmentLLMImageEdge))
	for _, quality := range []int{82, 70, 58} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: quality}); err != nil {
			return nil, err
		}
		if buf.Len() <= protocol.MaxAttachmentLLMImageBytes {
			return buf.Bytes(), nil
		}
	}
	return nil, errors.New("scanned page image exceeds budget")
}

// --- Lightweight OOXML (.docx / .xlsx / .pptx) upload audit ---

func parseOfficeAttachment(ctx context.Context, filename, shaHex string, data []byte, mimeType string, requiredEntries []string, formatLabel string) (*ParsedAttachment, error) {
	if err := auditOfficeZip(ctx, data, requiredEntries, formatLabel); err != nil {
		return nil, err
	}
	summary := buildLightSummaryPlaceholder(filename, mimeType, int64(len(data)), nil, false)
	return &ParsedAttachment{
		Kind:                protocol.AttachmentKindDocument,
		Filename:            filename,
		MIMEType:            mimeType,
		SizeBytes:           int64(len(data)),
		SHA256:              shaHex,
		ExtractedText:       "",
		ExtractedTruncated:  false,
		ExtractedTokenCount: 0,
		SummaryPlaceholder:  summary,
	}, nil
}

func extractWordXMLText(rawXML []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false

	var (
		lines      []string
		inTable    bool
		inRow      bool
		inCell     bool
		rowCells   []string
		cellBuf    strings.Builder
		paraBuf    strings.Builder
		paraStyle  string
		inTextNode bool
	)

	flushParagraph := func() {
		txt := strings.TrimSpace(paraBuf.String())
		paraBuf.Reset()
		style := paraStyle
		paraStyle = ""
		if txt == "" {
			return
		}
		if inCell {
			if cellBuf.Len() > 0 {
				cellBuf.WriteByte(' ')
			}
			cellBuf.WriteString(txt)
			return
		}
		if prefix := headingPrefixFromWordStyle(style); prefix != "" {
			lines = append(lines, prefix+txt)
		} else {
			lines = append(lines, txt)
		}
	}

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tbl":
				inTable = true
			case "tr":
				if inTable {
					inRow = true
					rowCells = rowCells[:0]
				}
			case "tc":
				if inRow {
					inCell = true
					cellBuf.Reset()
				}
			case "p":
				paraBuf.Reset()
				paraStyle = ""
			case "pStyle":
				for _, attr := range t.Attr {
					if attr.Name.Local == "val" {
						paraStyle = attr.Value
					}
				}
			case "t":
				inTextNode = true
			case "tab":
				paraBuf.WriteByte('\t')
			case "br", "cr":
				paraBuf.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inTextNode = false
			case "p":
				flushParagraph()
			case "tc":
				if inCell {
					cellText := strings.ReplaceAll(strings.TrimSpace(cellBuf.String()), "|", "\\|")
					rowCells = append(rowCells, cellText)
					cellBuf.Reset()
					inCell = false
				}
			case "tr":
				if inRow {
					if len(rowCells) > 0 {
						lines = append(lines, "| "+strings.Join(rowCells, " | ")+" |")
					}
					rowCells = rowCells[:0]
					inRow = false
				}
			case "tbl":
				inTable = false
			}
		case xml.CharData:
			if inTextNode {
				paraBuf.Write(t)
			}
		}
	}
	return strings.Join(lines, "\n"), nil
}

var headingNumRe = regexp.MustCompile(`(?i)^heading\s*([1-6])$`)

func headingPrefixFromWordStyle(style string) string {
	style = strings.TrimSpace(style)
	if style == "" {
		return ""
	}
	if m := headingNumRe.FindStringSubmatch(style); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 1 && n <= 6 {
			return strings.Repeat("#", n) + " "
		}
	}
	if strings.EqualFold(style, "title") {
		return "# "
	}
	return ""
}

// --- Plain text / Markdown / CSV / structured / code files (UTF-8 / UTF-16 BOM / GB18030) ---

// DetectTextEncoding inspects up to the first 8 KiB of a file and identifies whether it is
// valid UTF-8, UTF-16LE/BE (with BOM), or GB18030/GBK text. Binary payloads return ("", false).
func DetectTextEncoding(head []byte) (encoding string, ok bool) {
	if len(head) == 0 {
		return "", false
	}
	maybeTruncated := len(head) >= textSniffNULBytes
	sample := head
	if len(sample) > textSniffNULBytes {
		sample = sample[:textSniffNULBytes]
	}

	// 1. UTF-8 BOM (EF BB BF).
	if len(sample) >= 3 && sample[0] == 0xEF && sample[1] == 0xBB && sample[2] == 0xBF {
		rest := sample[3:]
		if bytes.IndexByte(rest, 0) >= 0 {
			return "", false
		}
		if isValidUTF8Sample(rest, maybeTruncated) {
			return "utf-8", true
		}
		return "", false
	}

	// 2. UTF-16LE (FF FE) or UTF-16BE (FE FF) BOM.
	if len(sample) >= 2 && ((sample[0] == 0xFF && sample[1] == 0xFE) || (sample[0] == 0xFE && sample[1] == 0xFF)) {
		encName := "utf-16le"
		endian := xunicode.LittleEndian
		if sample[0] == 0xFE {
			encName = "utf-16be"
			endian = xunicode.BigEndian
		}
		rest := sample[2:]
		if len(rest) < 2 {
			return "", false
		}
		if len(rest)%2 == 1 {
			if !maybeTruncated {
				return "", false
			}
			rest = rest[:len(rest)-1]
		}
		decoded, _, err := transform.Bytes(xunicode.UTF16(endian, xunicode.IgnoreBOM).NewDecoder(), rest)
		if err != nil || len(decoded) == 0 || bytes.IndexByte(decoded, 0) >= 0 {
			return "", false
		}
		if !isCleanDecodedText(string(decoded), maybeTruncated) {
			return "", false
		}
		return encName, true
	}

	// 3 & 4. No NUL byte allowed for un-BOM'd UTF-8 / GB18030.
	if bytes.IndexByte(sample, 0) >= 0 {
		return "", false
	}

	// 3. Plain UTF-8 (with trailing <=3-byte rune boundary tolerance when truncated at 8 KiB).
	if isValidUTF8Sample(sample, maybeTruncated) {
		return "utf-8", true
	}

	// 4. GB18030 / GBK (decodes cleanly with >=85% printable runes and zero replacement errors).
	var decoded []byte
	var decErr error
	maxTrim := 0
	if maybeTruncated {
		maxTrim = 3
	}
	for trim := 0; trim <= maxTrim && trim < len(sample); trim++ {
		decoded, _, decErr = transform.Bytes(simplifiedchinese.GB18030.NewDecoder(), sample[:len(sample)-trim])
		if decErr == nil {
			break
		}
		if !errors.Is(decErr, transform.ErrShortSrc) {
			return "", false
		}
	}
	if decErr != nil || len(decoded) == 0 {
		return "", false
	}
	if !isCleanDecodedText(string(decoded), false) {
		return "", false
	}
	return "gb18030", true
}

func isValidUTF8Sample(sample []byte, maybeTruncated bool) bool {
	if utf8.Valid(sample) {
		return true
	}
	if !maybeTruncated {
		return false
	}
	for trim := 1; trim <= 3 && trim < len(sample); trim++ {
		if utf8.Valid(sample[:len(sample)-trim]) {
			return true
		}
	}
	return false
}

func isCleanDecodedText(s string, allowTrailingReplacement bool) bool {
	if s == "" {
		return false
	}
	runes := []rune(s)
	if allowTrailingReplacement && len(runes) > 1 && runes[len(runes)-1] == utf8.RuneError {
		runes = runes[:len(runes)-1]
	}
	var printable, total int
	for _, r := range runes {
		if r == utf8.RuneError || r == 0 {
			return false
		}
		total++
		if r == '\n' || r == '\r' || r == '\t' || !unicode.IsControl(r) {
			printable++
		}
	}
	return total > 0 && printable*100 >= total*85
}

func parseTextDocumentAttachment(filename, ext, shaHex string, data []byte) (*ParsedAttachment, error) {
	sniffLen := min(len(data), textSniffNULBytes)
	enc, ok := DetectTextEncoding(data[:sniffLen])
	if !ok {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "仅支持 UTF-8、UTF-16 或 GBK/GB18030 编码的纯文本或代码文档")
	}

	mimeType, knownExt := protocol.TextDocumentMIMEForFilename(filename)
	if !knownExt {
		if ext == "" {
			if enc == "utf-8" {
				cleaned := bytes.TrimPrefix(data[:sniffLen], []byte{0xEF, 0xBB, 0xBF})
				if !looksLikePrintableText(cleaned[:min(len(cleaned), 4096)]) {
					return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持的文件格式")
				}
			}
			mimeType = "text/plain; charset=utf-8"
		} else {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("不支持 %s 格式的文件", ext))
		}
	}

	summary := buildLightSummaryPlaceholder(filename, mimeType, int64(len(data)), nil, false)
	return &ParsedAttachment{
		Kind:                protocol.AttachmentKindDocument,
		Filename:            filename,
		MIMEType:            mimeType,
		SizeBytes:           int64(len(data)),
		SHA256:              shaHex,
		ExtractedText:       "",
		ExtractedTruncated:  false,
		ExtractedTokenCount: 0,
		SummaryPlaceholder:  summary,
		ParseWarning:        "",
		TextEncoding:        enc,
	}, nil
}

func formatAttachmentSize(sizeBytes int64) string {
	switch {
	case sizeBytes >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(sizeBytes)/(1024*1024))
	case sizeBytes >= 1024:
		return fmt.Sprintf("%.1f KB", float64(sizeBytes)/1024)
	default:
		return fmt.Sprintf("%d B", sizeBytes)
	}
}

func buildLightSummaryPlaceholder(filename, mimeType string, sizeBytes int64, pageCount *int, isEncrypted bool) string {
	sizeStr := formatAttachmentSize(sizeBytes)
	switch mimeType {
	case protocol.AttachmentMIMEPDF:
		if pageCount != nil && *pageCount > 0 {
			return fmt.Sprintf("[Document: %s (%d pages, %s)]", filename, *pageCount, sizeStr)
		}
		if isEncrypted {
			return fmt.Sprintf("[Document: %s (encrypted, %s)]", filename, sizeStr)
		}
		return fmt.Sprintf("[Document: %s (%s)]", filename, sizeStr)
	case protocol.AttachmentMIMEXLSX:
		return fmt.Sprintf("[Spreadsheet: %s (%s)]", filename, sizeStr)
	case protocol.AttachmentMIMEPPTX:
		return fmt.Sprintf("[Presentation: %s (%s)]", filename, sizeStr)
	case protocol.AttachmentMIMEDOCX:
		return fmt.Sprintf("[Document: %s (%s)]", filename, sizeStr)
	default:
		return fmt.Sprintf("[Text: %s (%s)]", filename, sizeStr)
	}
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

func sanitizeUserParseWarning(w string) string {
	w = strings.TrimSpace(w)
	if w == "" {
		return ""
	}
	lower := strings.ToLower(w)
	for _, forbidden := range []string{"jbig2", "dctdecode", "flatedecode", "ccittfax", "jpxdecode", "lzwdecode"} {
		if strings.Contains(lower, forbidden) {
			return protocol.ScannedPDFUnreadableWarning
		}
	}
	return w
}

// MatchETag compares an HTTP If-None-Match header against a quoted ETag.
func MatchETag(ifNoneMatch, etag string) bool {
	header := strings.TrimSpace(ifNoneMatch)
	if header == "" || etag == "" {
		return false
	}
	if header == "*" {
		return true
	}
	normTarget := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for _, candidate := range strings.Split(header, ",") {
		c := strings.TrimPrefix(strings.TrimSpace(candidate), "W/")
		if c == normTarget {
			return true
		}
	}
	return false
}
