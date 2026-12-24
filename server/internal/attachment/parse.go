package attachment

import (
	"archive/zip"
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
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	dpdf "github.com/dslipak/pdf"
	"golang.org/x/image/draw"
	"golang.org/x/image/webp"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	maxExtractedTextBytes  = 128 * 1024 // 128 KiB UTF-8
	maxDocSingleTurnTokens = 4000
	maxPDFPagesToScan      = 200
	pdfParseTimeout        = 10 * time.Second
	scannedPDFMinChars     = 40

	docxMaxEntries            = 256
	docxMaxSingleEntryBytes   = 8 * 1024 * 1024
	docxMaxTotalUncompressed  = 16 * 1024 * 1024
	docxMaxCompressionRatio   = 100
	docxRatioCheckMinBytes    = 4 * 1024 * 1024
	docxParseTimeout          = 10 * time.Second
	textSniffNULBytes         = 8 * 1024
	summaryExcerptMaxRunes    = 160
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

// ParsedAttachment holds the validated and extracted metadata from an uploaded file.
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
	ScannedPageImages   [][]byte // Up to 5 JPEG-encoded page images (maxEdge=1568px)
	ParseWarning        string
}

var imageExtensions = map[string]struct{}{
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

var disallowedExtensions = map[string]struct{}{
	".svg":   {},
	".svgz":  {},
	".html":  {},
	".htm":   {},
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

var textCodeExtensions = map[string]string{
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
	if _, isImgExt := imageExtensions[ext]; isImgExt || strings.HasPrefix(declLower, "image/") {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "仅支持有效的 PNG、JPEG、WebP 或 GIF 图片")
	}

	// Explicitly reject dangerous web/executable formats even when renamed.
	if _, blocked := disallowedExtensions[ext]; blocked {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持该文件类型")
	}
	if looksLikeDangerousMarkupOrExecutable(data) {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持包含脚本、HTML、SVG 或可执行程序的文件")
	}

	// 2. PDF branch (%PDF- magic).
	if bytes.HasPrefix(data, pdfMagic) {
		return parsePDFAttachment(ctx, filename, shaHex, data)
	}

	// 3. Word (.docx) branch (ZIP magic with word/document.xml).
	if bytes.HasPrefix(data, zipMagic) {
		if ext != ".docx" {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "仅支持 .docx 格式的 Word 文档")
		}
		return parseDocxAttachment(ctx, filename, shaHex, data)
	}

	// Reject mismatched document extensions whose magic bytes don't match.
	if ext == ".pdf" {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无效的 PDF 文件格式")
	}
	if ext == ".docx" {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无效的 Word (.docx) 文件格式")
	}

	// 4. Plain text / Markdown / structured / code branch.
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

func looksLikeDangerousMarkupOrExecutable(data []byte) bool {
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

	sampleLen := min(len(data), 2048)
	head := strings.ToLower(strings.TrimSpace(string(bytes.TrimPrefix(data[:sampleLen], []byte{0xEF, 0xBB, 0xBF}))))
	if strings.HasPrefix(head, "<svg") ||
		strings.Contains(head, "<svg ") ||
		strings.Contains(head, "<svg>") ||
		strings.HasPrefix(head, "<!doctype html") ||
		strings.HasPrefix(head, "<html") ||
		strings.Contains(head, "<script") {
		return true
	}
	return false
}

func isWithinAttachmentImageDimensions(w, h int) bool {
	return w > 0 && h > 0 &&
		w <= protocol.MaxAttachmentImageDimension &&
		h <= protocol.MaxAttachmentImageDimension &&
		int64(w)*int64(h) <= protocol.MaxAttachmentImagePixels
}

func parseImageAttachment(filename, mimeType, shaHex string, data []byte) (*ParsedAttachment, error) {
	var (
		w, h int
		ok   bool
	)
	switch mimeType {
	case "image/png":
		w, h, ok = parsePNGDimensions(data)
	case "image/jpeg":
		w, h, ok = parseJPEGDimensions(data)
	case "image/webp":
		w, h, ok = parseWebPDimensions(data)
	case "image/gif":
		w, h, ok = parseGIFDimensions(data)
	}
	if !ok {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "图片文件已损坏或格式不受支持")
	}
	if !isWithinAttachmentImageDimensions(w, h) {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "图片分辨率不能超过 4096×4096（总像素不超过 1600 万）")
	}

	img, err := decodeImageFrame(data, mimeType)
	if err != nil {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "图片解码失败，请上传有效的图片文件")
	}
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 || !isWithinAttachmentImageDimensions(bounds.Dx(), bounds.Dy()) {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "图片分辨率超出允许范围")
	}
	w, h = bounds.Dx(), bounds.Dy()

	thumbData, thumbMIME, err := buildThumbnail(img)
	if err != nil {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "生成图片缩略图失败")
	}

	wVal, hVal := w, h
	summary := fmt.Sprintf("[曾发送图片：%s (%d×%d)]", filename, w, h)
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

// PrepareImageForLLM ensures image bytes sent to LLM providers respect maxEdge <= 1568px,
// <= 5 MiB raw bytes, and converts GIF first frames to static PNG/JPEG for universal provider support.
func PrepareImageForLLM(raw []byte, mimeType string) ([]byte, string, error) {
	if len(raw) == 0 {
		return nil, "", errors.New("empty image data")
	}
	img, err := decodeImageFrame(raw, mimeType)
	if err != nil {
		return nil, "", err
	}
	b := img.Bounds()
	needsResize := b.Dx() > protocol.MaxAttachmentLLMImageEdge || b.Dy() > protocol.MaxAttachmentLLMImageEdge
	needsConvert := mimeType == "image/gif" || mimeType == "image/webp" || len(raw) > protocol.MaxAttachmentLLMImageBytes

	if !needsResize && !needsConvert && (mimeType == "image/png" || mimeType == "image/jpeg") {
		return raw, mimeType, nil
	}

	scaled := resizeImageMaxEdge(img, protocol.MaxAttachmentLLMImageEdge)
	if mimeType == "image/png" || mimeType == "image/gif" {
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, scaled); err == nil && pngBuf.Len() <= protocol.MaxAttachmentLLMImageBytes {
			return pngBuf.Bytes(), "image/png", nil
		}
	}

	flat := flattenOnWhite(scaled)
	for _, quality := range []int{85, 75, 65, 50} {
		var jpgBuf bytes.Buffer
		if err := jpeg.Encode(&jpgBuf, flat, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", err
		}
		if jpgBuf.Len() <= protocol.MaxAttachmentLLMImageBytes {
			return jpgBuf.Bytes(), "image/jpeg", nil
		}
	}
	return nil, "", errors.New("image exceeds LLM byte limit after compression")
}

// --- Pure-Go PDF extraction (timeout + panic recovery + scanned PDF bitmap fallback) ---

type pdfExtractResult struct {
	pageCount         int
	text              string
	truncated         bool
	isScanned         bool
	scannedPageImages [][]byte
	parseWarning      string
}

func parsePDFAttachment(ctx context.Context, filename, shaHex string, data []byte) (*ParsedAttachment, error) {
	parseCtx, cancel := context.WithTimeout(ctx, pdfParseTimeout)
	defer cancel()

	resCh := make(chan pdfExtractResult, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				resCh <- pdfExtractResult{
					isScanned:    true,
					parseWarning: protocol.ScannedPDFUnreadableWarning,
				}
			}
		}()
		resCh <- extractPDFSafe(parseCtx, data)
	}()

	var res pdfExtractResult
	select {
	case res = <-resCh:
	case <-parseCtx.Done():
		res = pdfExtractResult{
			isScanned:    true,
			parseWarning: protocol.ScannedPDFUnreadableWarning,
		}
	}

	extracted := normalizeExtractedText(res.text)
	truncated := res.truncated
	if len(extracted) > maxExtractedTextBytes {
		extracted = truncateUTF8Bytes(extracted, maxExtractedTextBytes)
		truncated = true
	}
	tokCount := store.EstimateTokens(extracted)
	if tokCount > maxDocSingleTurnTokens {
		truncated = true
	}

	parseWarning := sanitizeUserParseWarning(res.parseWarning)
	if parseWarning == "" && truncated {
		parseWarning = protocol.DocumentTruncatedNotice
	}

	var pagePtr *int
	if res.pageCount > 0 {
		pc := res.pageCount
		pagePtr = &pc
	}

	summary := buildDocumentSummaryPlaceholder(filename, pagePtr, extracted, res.isScanned, parseWarning)
	return &ParsedAttachment{
		Kind:                protocol.AttachmentKindDocument,
		Filename:            filename,
		MIMEType:            "application/pdf",
		SizeBytes:           int64(len(data)),
		SHA256:              shaHex,
		PageCount:           pagePtr,
		ExtractedText:       extracted,
		ExtractedTruncated:  truncated,
		ExtractedTokenCount: tokCount,
		SummaryPlaceholder:  summary,
		IsScannedPDF:        res.isScanned,
		ScannedPageImages:   res.scannedPageImages,
		ParseWarning:        parseWarning,
	}, nil
}

func extractPDFSafe(ctx context.Context, data []byte) pdfExtractResult {
	r, err := dpdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		// Encrypted or unsupported PDF structure: gracefully degrade with fixed user-facing notice.
		return pdfExtractResult{
			isScanned:    true,
			parseWarning: protocol.ScannedPDFUnreadableWarning,
		}
	}

	numPages := r.NumPage()
	if numPages < 0 {
		numPages = 0
	}

	var sb strings.Builder
	truncated := false
	limitPages := numPages
	if limitPages > maxPDFPagesToScan {
		limitPages = maxPDFPagesToScan
		truncated = true
	}

	for i := 1; i <= limitPages; i++ {
		if ctx.Err() != nil {
			truncated = true
			break
		}
		pageText := extractPDFPageTextSafe(r, i)
		if pageText != "" {
			if sb.Len() > 0 {
				sb.WriteString("\n\n")
			}
			remaining := maxExtractedTextBytes - sb.Len()
			if remaining <= 0 {
				truncated = true
				break
			}
			if len(pageText) > remaining {
				sb.WriteString(truncateUTF8Bytes(pageText, remaining))
				truncated = true
				break
			}
			sb.WriteString(pageText)
		}
	}

	extracted := strings.TrimSpace(sb.String())
	effectiveChars := countNonWhitespaceRunes(extracted)

	if numPages >= 1 && effectiveChars < scannedPDFMinChars {
		// Scanned PDF path: try extracting up to 5 embedded JPEG/Flate page images safely in pure Go.
		pageImages := extractScannedPDFBitmaps(ctx, r, data, numPages)
		warning := ""
		if len(pageImages) == 0 {
			warning = protocol.ScannedPDFUnreadableWarning
		}
		return pdfExtractResult{
			pageCount:         numPages,
			text:              extracted,
			truncated:         truncated,
			isScanned:         true,
			scannedPageImages: pageImages,
			parseWarning:      warning,
		}
	}

	return pdfExtractResult{
		pageCount: numPages,
		text:      extracted,
		truncated: truncated,
	}
}

func extractPDFPageTextSafe(r *dpdf.Reader, pageNum int) (out string) {
	defer func() {
		if recover() != nil {
			out = ""
		}
	}()
	p := r.Page(pageNum)
	if p.V.IsNull() || p.V.Key("Contents").IsNull() {
		return ""
	}
	txt, err := p.GetPlainText(nil)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(txt)
}

func extractScannedPDFBitmaps(ctx context.Context, r *dpdf.Reader, rawPDF []byte, numPages int) [][]byte {
	var out [][]byte

	// Strategy 1: safely scan raw PDF for embedded JPEG (DCTDecode) image streams without invoking dslipak/pdf's
	// Reader() on DCTDecode (which panics in dslipak/pdf@v0.0.2).
	if jpgs := extractRawPDFJPEGStreams(ctx, rawPDF, protocol.MaxScannedPDFPages); len(jpgs) > 0 {
		out = append(out, jpgs...)
	}

	// Strategy 2: if still under page cap, inspect page XObjects for FlateDecode RGB/Grayscale bitmaps.
	if len(out) < protocol.MaxScannedPDFPages && r != nil {
		scanPages := min(numPages, protocol.MaxScannedPDFPages)
		for pIdx := 1; pIdx <= scanPages && len(out) < protocol.MaxScannedPDFPages; pIdx++ {
			if ctx.Err() != nil {
				break
			}
			if encoded := extractFlatePageBitmapSafe(r, pIdx); len(encoded) > 0 {
				out = append(out, encoded)
			}
		}
	}
	return out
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
		if len(streamData) < 3 || streamData[0] != 0xFF || streamData[1] != 0xD8 || streamData[2] != 0xFF {
			continue
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(streamData))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxScannedBitmapDimension || cfg.Height > maxScannedBitmapDimension {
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

// --- Pure-Go .docx extraction with strict Zip Bomb defenses ---

func parseDocxAttachment(ctx context.Context, filename, shaHex string, data []byte) (*ParsedAttachment, error) {
	parseCtx, cancel := context.WithTimeout(ctx, docxParseTimeout)
	defer cancel()

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无效的 Word (.docx) 压缩包")
	}
	if len(zr.File) > docxMaxEntries {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "Word 文档包含过多内部条目，已拒绝解析")
	}

	var (
		hasDocumentXML bool
		targetEntries  []*zip.File
	)
	for _, f := range zr.File {
		if err := parseCtx.Err(); err != nil {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "Word 文档解析超时")
		}
		name := f.Name
		if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") || strings.Contains(name, "..") || strings.ContainsRune(name, '\\') {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "Word 文档包含非法内部路径，已拒绝")
		}
		if f.UncompressedSize64 > docxMaxSingleEntryBytes {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "Word 文档解压体积超限，已拒绝")
		}
		if f.CompressedSize64 > 0 && f.UncompressedSize64 > docxRatioCheckMinBytes &&
			f.UncompressedSize64/f.CompressedSize64 > docxMaxCompressionRatio {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "检测到异常压缩率，已拒绝解析该文档")
		}

		lower := strings.ToLower(name)
		if lower == "word/document.xml" {
			hasDocumentXML = true
			targetEntries = append(targetEntries, f)
		} else if (strings.HasPrefix(lower, "word/header") || strings.HasPrefix(lower, "word/footer")) && strings.HasSuffix(lower, ".xml") {
			targetEntries = append(targetEntries, f)
		}
	}

	if !hasDocumentXML {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无效的 Word (.docx) 文档（缺少正文内容）")
	}

	// Deterministic ordering: headers -> document.xml -> footers.
	sort.Slice(targetEntries, func(i, j int) bool {
		return docxEntryOrder(targetEntries[i].Name) < docxEntryOrder(targetEntries[j].Name)
	})

	var (
		totalUncompressed int64
		textBuilder       strings.Builder
		truncated         bool
	)
	for _, f := range targetEntries {
		if err := parseCtx.Err(); err != nil {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "Word 文档解析超时")
		}
		rawXML, err := readZipEntrySafe(f, &totalUncompressed)
		if err != nil {
			return nil, err
		}
		extractedPart, err := extractWordXMLText(rawXML)
		if err != nil {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "Word 文档 XML 解析失败")
		}
		if extractedPart == "" {
			continue
		}
		if textBuilder.Len() > 0 {
			textBuilder.WriteString("\n\n")
		}
		remaining := maxExtractedTextBytes - textBuilder.Len()
		if remaining <= 0 {
			truncated = true
			break
		}
		if len(extractedPart) > remaining {
			textBuilder.WriteString(truncateUTF8Bytes(extractedPart, remaining))
			truncated = true
			break
		}
		textBuilder.WriteString(extractedPart)
	}

	extracted := normalizeExtractedText(textBuilder.String())
	if len(extracted) > maxExtractedTextBytes {
		extracted = truncateUTF8Bytes(extracted, maxExtractedTextBytes)
		truncated = true
	}
	tokCount := store.EstimateTokens(extracted)
	if tokCount > maxDocSingleTurnTokens {
		truncated = true
	}
	parseWarning := ""
	if truncated {
		parseWarning = protocol.DocumentTruncatedNotice
	}
	summary := buildDocumentSummaryPlaceholder(filename, nil, extracted, false, parseWarning)
	return &ParsedAttachment{
		Kind:                protocol.AttachmentKindDocument,
		Filename:            filename,
		MIMEType:            "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		SizeBytes:           int64(len(data)),
		SHA256:              shaHex,
		ExtractedText:       extracted,
		ExtractedTruncated:  truncated,
		ExtractedTokenCount: tokCount,
		SummaryPlaceholder:  summary,
		ParseWarning:        parseWarning,
	}, nil
}

func docxEntryOrder(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(lower, "word/header"):
		return "0_" + lower
	case lower == "word/document.xml":
		return "1_" + lower
	default:
		return "2_" + lower
	}
}

func readZipEntrySafe(f *zip.File, totalUncompressed *int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "读取 Word 文档条目失败")
	}
	defer rc.Close()

	remainingGlobal := docxMaxTotalUncompressed - *totalUncompressed
	if remainingGlobal < 0 {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "Word 文档解压总体积超限，已拒绝")
	}
	maxRead := int64(docxMaxSingleEntryBytes)
	if remainingGlobal < maxRead {
		maxRead = remainingGlobal
	}

	data, err := io.ReadAll(io.LimitReader(rc, maxRead+1))
	if err != nil {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "解压 Word 文档失败")
	}
	if int64(len(data)) > maxRead {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "Word 文档解压体积超限，已拒绝")
	}
	if f.CompressedSize64 > 0 && int64(len(data)) > docxRatioCheckMinBytes &&
		uint64(len(data))/f.CompressedSize64 > docxMaxCompressionRatio {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "检测到异常压缩率，已拒绝解析该文档")
	}
	*totalUncompressed += int64(len(data))
	return data, nil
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

// --- Plain text / Markdown / structured / code files ---

func parseTextDocumentAttachment(filename, ext, shaHex string, data []byte) (*ParsedAttachment, error) {
	// Reject NUL bytes in first 8 KiB.
	sniffLen := min(len(data), textSniffNULBytes)
	if bytes.IndexByte(data[:sniffLen], 0) >= 0 {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持二进制文件或包含空字节的文件")
	}

	// Strip UTF-8 BOM if present, then strictly validate UTF-8.
	cleanedBytes := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(cleanedBytes) {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "仅支持 UTF-8 编码的纯文本或代码文档")
	}

	mimeType, knownExt := textCodeExtensions[ext]
	if !knownExt {
		baseLower := strings.ToLower(filename)
		if baseLower == "dockerfile" || baseLower == "makefile" || baseLower == "readme" || baseLower == "license" {
			mimeType = "text/plain; charset=utf-8"
		} else if ext == "" {
			// Extensionless pure UTF-8 text is allowed if it contains mostly printable characters.
			if !looksLikePrintableText(cleanedBytes[:min(len(cleanedBytes), 4096)]) {
				return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持的文件格式")
			}
			mimeType = "text/plain; charset=utf-8"
		} else {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("不支持 %s 格式的文件", ext))
		}
	}

	truncated := false
	rawText := string(cleanedBytes)
	if len(rawText) > maxExtractedTextBytes {
		rawText = truncateUTF8Bytes(rawText, maxExtractedTextBytes)
		truncated = true
	}
	extracted := normalizeExtractedText(rawText)
	tokCount := store.EstimateTokens(extracted)
	if tokCount > maxDocSingleTurnTokens {
		truncated = true
	}
	parseWarning := ""
	if truncated {
		parseWarning = protocol.DocumentTruncatedNotice
	}
	summary := buildDocumentSummaryPlaceholder(filename, nil, extracted, false, parseWarning)

	return &ParsedAttachment{
		Kind:                protocol.AttachmentKindDocument,
		Filename:            filename,
		MIMEType:            mimeType,
		SizeBytes:           int64(len(data)),
		SHA256:              shaHex,
		ExtractedText:       extracted,
		ExtractedTruncated:  truncated,
		ExtractedTokenCount: tokCount,
		SummaryPlaceholder:  summary,
		ParseWarning:        parseWarning,
	}, nil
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

func normalizeExtractedText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func countNonWhitespaceRunes(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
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

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "..."
}

func buildDocumentSummaryPlaceholder(filename string, pageCount *int, extracted string, isScanned bool, parseWarning string) string {
	var metaParts []string
	if pageCount != nil && *pageCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d 页", *pageCount))
	}
	charCount := countNonWhitespaceRunes(extracted)
	if charCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf("约 %d 字", charCount))
	} else if isScanned {
		metaParts = append(metaParts, "扫描版 PDF")
	}

	meta := ""
	if len(metaParts) > 0 {
		meta = "（" + strings.Join(metaParts, "/") + "）"
	}

	excerpt := strings.Join(strings.Fields(extracted), " ")
	if excerpt != "" {
		excerpt = truncateRunes(excerpt, summaryExcerptMaxRunes)
		return fmt.Sprintf("[曾发送文档：%s%s — 摘录：%s]", filename, meta, excerpt)
	}
	if parseWarning != "" {
		return fmt.Sprintf("[曾发送文档：%s%s — %s]", filename, meta, parseWarning)
	}
	return fmt.Sprintf("[曾发送文档：%s%s]", filename, meta)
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
