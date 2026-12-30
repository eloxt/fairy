package attachment

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"io/fs"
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
	"golang.org/x/text/encoding/simplifiedchinese"
	xunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	docParseTimeout = 10 * time.Second

	// Five-layer Zip Bomb guardrails for pure-Go Office parsing.
	docZipMaxEntries           = 256
	docZipMaxSingleEntryBytes  = 8 * 1024 * 1024  // 8 MiB per entry
	docZipMaxTotalUncompressed = 16 * 1024 * 1024 // 16 MiB total decompressed
	docZipRatioCheckMinBytes   = 4 * 1024 * 1024  // check compression ratio when > 4 MiB
	docZipMaxCompressionRatio  = 100

	docMaxDOCXHeadingsTOC     = 40
	docScannedPageMinChars    = 40
	docScannedPageMaxEdge     = 1600
	docScannedPageMaxBytes    = 320 * 1024 // 320 KiB JPEG hard cap (PM-219)
	docScannedPageMaxReturned = 2
)

var (
	errDocZipInvalid     = errors.New("文档压缩包格式无效")
	errDocZipBomb        = errors.New("文档触发安全解压护栏（疑似压缩炸弹或非法路径），已拒绝解析")
	errDocParseTimeout   = errors.New("文档解析超时，已安全终止")
	docHeadingStyleRegex = regexp.MustCompile(`(?i)^heading\s*([1-6])$`)
)

// --- Self-contained five-layer Zip Bomb safe reader ---

type safeOfficeZip struct {
	reader            *zip.Reader
	byLowerPath       map[string]*zip.File
	totalUncompressed int64
}

func openSafeOfficeZip(ctx context.Context, data []byte) (*safeOfficeZip, error) {
	if err := ctx.Err(); err != nil {
		return nil, errDocParseTimeout
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errDocZipInvalid
	}
	if len(zr.File) > docZipMaxEntries {
		return nil, fmt.Errorf("%w: 内部条目数超过 %d 上限", errDocZipBomb, docZipMaxEntries)
	}

	byLower := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return nil, errDocParseTimeout
		}
		if err := validateOfficeZipEntryHeader(f); err != nil {
			return nil, err
		}
		norm := normalizeZipPath(f.Name)
		if norm != "" {
			byLower[strings.ToLower(norm)] = f
		}
	}
	return &safeOfficeZip{
		reader:      zr,
		byLowerPath: byLower,
	}, nil
}

func validateOfficeZipEntryHeader(f *zip.File) error {
	name := f.Name
	if name == "" || strings.ContainsRune(name, 0) || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") || strings.ContainsRune(name, '\\') {
		return fmt.Errorf("%w: 非法内部路径", errDocZipBomb)
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: 检测到路径穿越", errDocZipBomb)
		}
	}
	if f.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: 检测到非法符号链接条目", errDocZipBomb)
	}
	if f.UncompressedSize64 > docZipMaxSingleEntryBytes {
		return fmt.Errorf("%w: 单条目解压体积超过 8 MiB", errDocZipBomb)
	}
	if f.UncompressedSize64 > docZipRatioCheckMinBytes {
		if f.CompressedSize64 == 0 || f.UncompressedSize64/f.CompressedSize64 > docZipMaxCompressionRatio {
			return fmt.Errorf("%w: 检测到异常高压缩比", errDocZipBomb)
		}
	}
	return nil
}

func normalizeZipPath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return ""
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == "/" || strings.HasPrefix(cleaned, "..") {
		return ""
	}
	return cleaned
}

func (z *safeOfficeZip) hasEntry(entryPath string) bool {
	if z == nil {
		return false
	}
	norm := normalizeZipPath(entryPath)
	_, ok := z.byLowerPath[strings.ToLower(norm)]
	return ok
}

func (z *safeOfficeZip) readEntry(ctx context.Context, entryPath string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, errDocParseTimeout
	}
	norm := normalizeZipPath(entryPath)
	if norm == "" {
		return nil, osErrNotFound(entryPath)
	}
	f, ok := z.byLowerPath[strings.ToLower(norm)]
	if !ok {
		return nil, osErrNotFound(entryPath)
	}
	return z.readFile(ctx, f)
}

func (z *safeOfficeZip) readFile(ctx context.Context, f *zip.File) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, errDocParseTimeout
	}
	if err := validateOfficeZipEntryHeader(f); err != nil {
		return nil, err
	}

	remainingGlobal := docZipMaxTotalUncompressed - z.totalUncompressed
	if remainingGlobal < 0 {
		return nil, fmt.Errorf("%w: 解压总体积超过 16 MiB", errDocZipBomb)
	}
	maxRead := int64(docZipMaxSingleEntryBytes)
	if remainingGlobal < maxRead {
		maxRead = remainingGlobal
	}

	rc, err := f.Open()
	if err != nil {
		return nil, errDocZipInvalid
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, maxRead+1))
	if err != nil {
		return nil, errDocZipInvalid
	}
	if int64(len(data)) > maxRead {
		return nil, fmt.Errorf("%w: 解压体积超过安全上限", errDocZipBomb)
	}
	if int64(len(data)) > docZipRatioCheckMinBytes {
		if f.CompressedSize64 == 0 || uint64(len(data))/f.CompressedSize64 > docZipMaxCompressionRatio {
			return nil, fmt.Errorf("%w: 实际解压压缩比超限", errDocZipBomb)
		}
	}
	z.totalUncompressed += int64(len(data))
	return data, nil
}

func osErrNotFound(name string) error {
	return fmt.Errorf("zip entry %q not found", name)
}

// --- Format detection and top-level parse dispatcher ---

func detectDocFormat(att *store.Attachment, raw []byte) DocFormat {
	ext := strings.ToLower(filepath.Ext(att.Filename))
	mimeLower := strings.ToLower(strings.TrimSpace(att.MIMEType))

	switch {
	case ext == ".pdf" || mimeLower == protocol.AttachmentMIMEPDF || bytes.HasPrefix(raw, []byte("%PDF-")):
		return DocFormatPDF
	case ext == ".docx" || mimeLower == protocol.AttachmentMIMEDOCX:
		return DocFormatDOCX
	case ext == ".xlsx" || mimeLower == protocol.AttachmentMIMEXLSX:
		return DocFormatXLSX
	case ext == ".pptx" || mimeLower == protocol.AttachmentMIMEPPTX:
		return DocFormatPPTX
	}

	// Sniff Office OpenXML containers if extension/MIME were omitted or generic.
	if bytes.HasPrefix(raw, []byte{'P', 'K', 0x03, 0x04}) {
		if zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw))); err == nil {
			for _, f := range zr.File {
				lower := strings.ToLower(f.Name)
				switch lower {
				case "word/document.xml":
					return DocFormatDOCX
				case "xl/workbook.xml":
					return DocFormatXLSX
				case "ppt/presentation.xml":
					return DocFormatPPTX
				}
			}
		}
	}

	return DocFormatText
}

// parseDocumentSafe parses raw attachment bytes with a hard 10s timeout and panic recovery.
func parseDocumentSafe(ctx context.Context, att *store.Attachment, raw []byte) (doc *ParsedDocument, err error) {
	parseCtx, cancel := context.WithTimeout(ctx, docParseTimeout)
	defer cancel()

	format := detectDocFormat(att, raw)

	type parseOutcome struct {
		doc *ParsedDocument
		err error
	}
	ch := make(chan parseOutcome, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				ch <- parseOutcome{err: fmt.Errorf("文档解析异常中止，请检查文件是否损坏")}
			}
		}()
		var d *ParsedDocument
		var e error
		switch format {
		case DocFormatPDF:
			d, e = parsePDFDocument(parseCtx, att, raw)
		case DocFormatDOCX:
			d, e = parseDOCXDocument(parseCtx, att, raw)
		case DocFormatXLSX:
			d, e = parseXLSXDocument(parseCtx, att, raw)
		case DocFormatPPTX:
			d, e = parsePPTXDocument(parseCtx, att, raw)
		default:
			d, e = parseTextDocument(parseCtx, att, raw)
		}
		if d != nil {
			d.EstimatedBytes = estimateParsedDocBytes(d)
		}
		ch <- parseOutcome{doc: d, err: e}
	}()

	select {
	case out := <-ch:
		return out.doc, out.err
	case <-parseCtx.Done():
		return nil, errDocParseTimeout
	}
}

// buildFallbackExtractedDoc builds a text document from legacy ExtractedText when the raw blob is unavailable.
func buildFallbackExtractedDoc(att *store.Attachment) *ParsedDocument {
	lines := splitNormalizedLines(att.ExtractedText)
	doc := &ParsedDocument{
		Format:                DocFormatText,
		Filename:              att.Filename,
		SizeBytes:             att.SizeBytes,
		Encoding:              "utf-8",
		FromExtractedFallback: true,
		Lines:                 lines,
	}
	doc.EstimatedBytes = estimateParsedDocBytes(doc)
	return doc
}

// --- 1. Text / Code / CSV / Log engine (UTF-8 / UTF-16LE / UTF-16BE / GB18030) ---

func parseTextDocument(ctx context.Context, att *store.Attachment, raw []byte) (*ParsedDocument, error) {
	if err := ctx.Err(); err != nil {
		return nil, errDocParseTimeout
	}
	encodingName := strings.ToLower(strings.TrimSpace(att.TextEncoding))
	if encodingName == "" {
		encodingName = sniffDocTextEncoding(raw)
	}
	decoded, actualEnc, err := decodeTextBytes(raw, encodingName)
	if err != nil {
		return nil, fmt.Errorf("文本解码失败：%w", err)
	}
	lines := splitNormalizedLines(decoded)
	return &ParsedDocument{
		Format:    DocFormatText,
		Filename:  att.Filename,
		SizeBytes: int64(len(raw)),
		Encoding:  actualEnc,
		Lines:     lines,
	}, nil
}

func sniffDocTextEncoding(raw []byte) string {
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return "utf-8"
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return "utf-16le"
	}
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return "utf-16be"
	}
	if utf8.Valid(raw) {
		return "utf-8"
	}
	// Check sample for UTF-16 without BOM only if NUL pattern is strong; otherwise GB18030.
	return "gb18030"
}

func decodeTextBytes(raw []byte, enc string) (string, string, error) {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "utf-16le":
		dec := xunicode.UTF16(xunicode.LittleEndian, xunicode.UseBOM).NewDecoder()
		out, _, err := transform.Bytes(dec, raw)
		if err != nil {
			return "", "utf-16le", err
		}
		return strings.TrimPrefix(string(out), "\uFEFF"), "utf-16le", nil
	case "utf-16be":
		dec := xunicode.UTF16(xunicode.BigEndian, xunicode.UseBOM).NewDecoder()
		out, _, err := transform.Bytes(dec, raw)
		if err != nil {
			return "", "utf-16be", err
		}
		return strings.TrimPrefix(string(out), "\uFEFF"), "utf-16be", nil
	case "gb18030", "gbk", "gb2312":
		dec := simplifiedchinese.GB18030.NewDecoder()
		out, _, err := transform.Bytes(dec, raw)
		if err != nil {
			return "", "gb18030", err
		}
		return strings.TrimPrefix(string(out), "\uFEFF"), "gb18030", nil
	default:
		cleaned := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		if utf8.Valid(cleaned) {
			return string(cleaned), "utf-8", nil
		}
		// Fallback gracefully to GB18030 if declared utf-8/empty contained GBK bytes.
		dec := simplifiedchinese.GB18030.NewDecoder()
		if out, _, err := transform.Bytes(dec, raw); err == nil {
			return strings.TrimPrefix(string(out), "\uFEFF"), "gb18030", nil
		}
		return strings.ToValidUTF8(string(cleaned), "\uFFFD"), "utf-8", nil
	}
}

func splitNormalizedLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	// Drop a single trailing empty element produced by a final newline.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// --- 2. PDF engine (dslipak/pdf v0.0.2 + encrypted detection + scanned page vision fallback) ---

func parsePDFDocument(ctx context.Context, att *store.Attachment, raw []byte) (*ParsedDocument, error) {
	if err := ctx.Err(); err != nil {
		return nil, errDocParseTimeout
	}
	doc := &ParsedDocument{
		Format:       DocFormatPDF,
		Filename:     att.Filename,
		SizeBytes:    int64(len(raw)),
		PDFEncrypted: att.IsEncrypted || detectPDFEncrypted(raw),
	}
	if att.PageCount != nil && *att.PageCount > 0 {
		doc.PDFTotalPages = *att.PageCount
	}
	if doc.PDFEncrypted {
		return doc, nil
	}

	r, err := dpdf.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "encrypt") || strings.Contains(lower, "password") || strings.Contains(lower, "security") {
			doc.PDFEncrypted = true
			return doc, nil
		}
		doc.PDFParseWarning = "Unable to extract text: the PDF structure is malformed or uses an unsupported encryption or compression format."
		return doc, nil
	}

	numPages := r.NumPage()
	if numPages < 0 {
		numPages = 0
	}
	doc.PDFTotalPages = numPages
	doc.PDFPages = make([]string, numPages)

	scannedSamplePages := min(numPages, 5)
	lowTextPages := 0
	for i := 1; i <= numPages; i++ {
		if err := ctx.Err(); err != nil {
			doc.PDFParseWarning = "Partial text extraction: the PDF has many pages and timed out before all pages finished parsing."
			break
		}
		txt := docExtractPDFPageTextSafe(r, i)
		doc.PDFPages[i-1] = txt
		if i <= scannedSamplePages && docCountNonWhitespaceRunes(txt) < docScannedPageMinChars {
			lowTextPages++
		}
	}
	if scannedSamplePages > 0 && lowTextPages == scannedSamplePages {
		doc.PDFSuspectedScan = true
	}
	return doc, nil
}

func looksLikeEncryptedPDF(raw []byte) bool {
	return detectPDFEncrypted(raw)
}

func docExtractPDFPageTextSafe(r *dpdf.Reader, pageNum int) (out string) {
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
	txt = strings.ReplaceAll(txt, "\r\n", "\n")
	txt = strings.ReplaceAll(txt, "\r", "\n")
	return strings.TrimSpace(txt)
}

// extractScannedPDFPagesForTool extracts at most 2 embedded page bitmaps (offset..offset+1)
// reusing parse.go's extractRawPDFJPEGStreams / extractFlatePageBitmapSafe and enforcing
// strict PM-219 bounds (<= 1600px max edge and <= 320 KiB JPEG per page).
func extractScannedPDFPagesForTool(ctx context.Context, raw []byte, startPage, totalPages int) ([]AttachmentToolImage, []int) {
	if len(raw) == 0 || startPage < 1 {
		return nil, nil
	}
	renderCtx, cancel := context.WithTimeout(ctx, docParseTimeout)
	defer cancel()

	endPage := startPage + docScannedPageMaxReturned - 1
	if totalPages > 0 && endPage > totalPages {
		endPage = totalPages
	}
	if endPage < startPage {
		return nil, nil
	}

	var r *dpdf.Reader
	func() {
		defer func() { _ = recover() }()
		if rd, err := dpdf.NewReader(bytes.NewReader(raw), int64(len(raw))); err == nil {
			r = rd
			if totalPages <= 0 && rd.NumPage() > 0 {
				totalPages = rd.NumPage()
				if endPage > totalPages {
					endPage = totalPages
				}
			}
		}
	}()

	// Strategy 1: reuse parse.go's extractRawPDFJPEGStreams (safe for DCTDecode in dslipak/pdf v0.0.2).
	rawJPEGs := extractRawPDFJPEGStreams(renderCtx, raw, max(endPage, docScannedPageMaxReturned))

	var (
		images   []AttachmentToolImage
		rendered []int
	)
	for p := startPage; p <= endPage && len(images) < docScannedPageMaxReturned; p++ {
		if renderCtx.Err() != nil {
			break
		}
		var pageBytes []byte
		// Prefer per-page FlateDecode extraction when available, or stream-indexed JPEG stream.
		if p-1 < len(rawJPEGs) && len(rawJPEGs[p-1]) > 0 {
			pageBytes = rawJPEGs[p-1]
		}
		if len(pageBytes) == 0 && r != nil {
			pageBytes = extractFlatePageBitmapSafe(r, p)
		}
		if len(pageBytes) == 0 {
			continue
		}
		encoded, err := docEncodeToolScannedPageJPEG(pageBytes)
		if err != nil || len(encoded) == 0 {
			continue
		}
		images = append(images, AttachmentToolImage{
			MIMEType: "image/jpeg",
			Data:     encoded,
		})
		rendered = append(rendered, p)
	}

	// Fallback if PDF had fewer embedded JPEG streams than page index (e.g. single scanned image stream).
	if len(images) == 0 && len(rawJPEGs) > 0 && startPage == 1 {
		for i := 0; i < len(rawJPEGs) && len(images) < docScannedPageMaxReturned; i++ {
			encoded, err := docEncodeToolScannedPageJPEG(rawJPEGs[i])
			if err != nil || len(encoded) == 0 {
				continue
			}
			images = append(images, AttachmentToolImage{
				MIMEType: "image/jpeg",
				Data:     encoded,
			})
			rendered = append(rendered, i+1)
		}
	}

	return images, rendered
}

// docEncodeToolScannedPageJPEG enforces <= 1600px max edge and <= 320 KiB JPEG (PM-219).
func docEncodeToolScannedPageJPEG(rawImg []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(rawImg))
	if err != nil {
		return nil, err
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, errors.New("invalid scanned page image dimensions")
	}

	// Fast path: if already JPEG, within 1600px, and <= 320 KiB, return as-is.
	if len(rawImg) >= 3 && rawImg[0] == 0xFF && rawImg[1] == 0xD8 && rawImg[2] == 0xFF &&
		w <= docScannedPageMaxEdge && h <= docScannedPageMaxEdge && len(rawImg) <= docScannedPageMaxBytes {
		return rawImg, nil
	}

	maxEdge := docScannedPageMaxEdge
	for step := 0; step < 5; step++ {
		scaled := docFlattenOnWhite(docResizeImageMaxEdge(img, maxEdge))
		for _, quality := range []int{80, 70, 60, 50, 40, 30} {
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: quality}); err != nil {
				return nil, err
			}
			if buf.Len() <= docScannedPageMaxBytes {
				return buf.Bytes(), nil
			}
		}
		maxEdge = int(float64(maxEdge) * 0.75)
		if maxEdge < 320 {
			maxEdge = 320
		}
	}
	return nil, errors.New("scanned page exceeds 320 KiB budget")
}

func docResizeImageMaxEdge(src image.Image, maxEdge int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || maxEdge <= 0 || (w <= maxEdge && h <= maxEdge) {
		return src
	}
	var dstW, dstH int
	if w >= h {
		dstW = maxEdge
		dstH = max(1, int(float64(h)*float64(maxEdge)/float64(w)))
	} else {
		dstH = maxEdge
		dstW = max(1, int(float64(w)*float64(maxEdge)/float64(h)))
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.BiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

func docFlattenOnWhite(src image.Image) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	return dst
}

// --- 3. DOCX engine (headers, H1-H3 TOC, paragraphs, Markdown tables, footers) ---

func parseDOCXDocument(ctx context.Context, att *store.Attachment, raw []byte) (*ParsedDocument, error) {
	sz, err := openSafeOfficeZip(ctx, raw)
	if err != nil {
		return nil, err
	}
	if !sz.hasEntry("word/document.xml") {
		return nil, errors.New("无效的 Word (.docx) 文档（缺少 word/document.xml）")
	}

	var targetEntries []*zip.File
	for _, f := range sz.reader.File {
		lower := strings.ToLower(normalizeZipPath(f.Name))
		if lower == "word/document.xml" ||
			((strings.HasPrefix(lower, "word/header") || strings.HasPrefix(lower, "word/footer")) && strings.HasSuffix(lower, ".xml")) {
			targetEntries = append(targetEntries, f)
		}
	}
	sort.Slice(targetEntries, func(i, j int) bool {
		return docDOCXEntryOrder(targetEntries[i].Name) < docDOCXEntryOrder(targetEntries[j].Name)
	})

	var (
		allLines []string
		headings []DocHeading
	)
	for _, f := range targetEntries {
		if err := ctx.Err(); err != nil {
			return nil, errDocParseTimeout
		}
		rawXML, err := sz.readFile(ctx, f)
		if err != nil {
			return nil, err
		}
		lines, partHeadings, err := extractDOCXXMLStructured(rawXML, len(allLines))
		if err != nil {
			return nil, fmt.Errorf("Word 文档 XML 解析失败：%w", err)
		}
		allLines = append(allLines, lines...)
		for _, h := range partHeadings {
			if len(headings) < docMaxDOCXHeadingsTOC {
				headings = append(headings, h)
			}
		}
	}

	return &ParsedDocument{
		Format:    DocFormatDOCX,
		Filename:  att.Filename,
		SizeBytes: int64(len(raw)),
		Lines:     allLines,
		Headings:  headings,
	}, nil
}

func docDOCXEntryOrder(name string) string {
	lower := strings.ToLower(normalizeZipPath(name))
	switch {
	case strings.HasPrefix(lower, "word/header"):
		return "0_" + lower
	case lower == "word/document.xml":
		return "1_" + lower
	default:
		return "2_" + lower
	}
}

func extractDOCXXMLStructured(rawXML []byte, lineOffset int) ([]string, []DocHeading, error) {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false

	var (
		lines      []string
		headings   []DocHeading
		inTable    bool
		tableRows  int
		inRow      bool
		inCell     bool
		rowCells   []string
		cellBuf    strings.Builder
		paraBuf    strings.Builder
		paraStyle  string
		inTextNode bool
	)

	flushParagraph := func() {
		rawText := strings.ReplaceAll(paraBuf.String(), "\r\n", "\n")
		rawText = strings.ReplaceAll(rawText, "\r", "\n")
		txt := strings.TrimSpace(rawText)
		paraBuf.Reset()
		style := paraStyle
		paraStyle = ""
		if txt == "" {
			return
		}
		if inCell {
			cleaned := strings.Join(strings.Fields(txt), " ")
			if cellBuf.Len() > 0 {
				cellBuf.WriteByte(' ')
			}
			cellBuf.WriteString(cleaned)
			return
		}
		level := docHeadingLevelFromWordStyle(style)
		parts := strings.Split(txt, "\n")
		for idx, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if idx == 0 && level >= 1 && level <= 6 {
				lines = append(lines, strings.Repeat("#", level)+" "+part)
				if level <= 3 {
					headings = append(headings, DocHeading{
						Level: level,
						Title: part,
						Line:  lineOffset + len(lines),
					})
				}
			} else {
				lines = append(lines, part)
			}
		}
	}

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tbl":
				inTable = true
				tableRows = 0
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
						tableRows++
						if tableRows == 1 {
							seps := make([]string, len(rowCells))
							for i := range seps {
								seps[i] = "---"
							}
							lines = append(lines, "| "+strings.Join(seps, " | ")+" |")
						}
					}
					rowCells = rowCells[:0]
					inRow = false
				}
			case "tbl":
				inTable = false
				tableRows = 0
			}
		case xml.CharData:
			if inTextNode {
				paraBuf.Write(t)
			}
		}
	}
	return lines, headings, nil
}

func docHeadingLevelFromWordStyle(style string) int {
	style = strings.TrimSpace(style)
	if style == "" {
		return 0
	}
	if m := docHeadingStyleRegex.FindStringSubmatch(style); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 1 && n <= 6 {
			return n
		}
	}
	if strings.EqualFold(style, "title") {
		return 1
	}
	// Support Chinese Word styles ("标题 1", "标题1", etc.).
	if strings.HasPrefix(style, "标题") {
		rest := strings.TrimSpace(strings.TrimPrefix(style, "标题"))
		if n, err := strconv.Atoi(rest); err == nil && n >= 1 && n <= 6 {
			return n
		}
	}
	return 0
}

// --- Shared UTF-8 / text utility helpers ---

func docCountNonWhitespaceRunes(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

func docTruncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func docTruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func docFormatSizeHuman(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024.0)
	default:
		return fmt.Sprintf("%.2f MiB", float64(n)/(1024.0*1024.0))
	}
}
