package clienttools

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dslipak/pdf"
	_ "golang.org/x/image/webp"
)

const (
	localDocMaxBytes            = 20 * 1024 * 1024 // 20 MiB
	localDocExtractMaxBytes     = 128 * 1024       // 128 KiB extracted UTF-8
	localDocParseTimeout        = 10 * time.Second
	localDocxMaxEntries         = 256
	localDocxMaxSingleEntry     = 8 * 1024 * 1024
	localDocxMaxTotalUncomp     = 16 * 1024 * 1024
	localDocxMaxCompressRatio   = 100
	localDocxRatioCheckMinBytes = 4 * 1024 * 1024
	localPDFMaxDecompStream     = 8 * 1024 * 1024
	localPDFMaxTotalDecomp      = 32 * 1024 * 1024
	localPDFMaxStreams          = 500
	localImageMaxPixels         = 40_000_000
	localImageMaxDim            = 20000
)

var (
	magicPNG   = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	magicGIF87 = []byte("GIF87a")
	magicGIF89 = []byte("GIF89a")
	magicPDF   = []byte("%PDF-")
	magicZIP   = []byte{'P', 'K', 0x03, 0x04}
)

// detectLocalImageMagic identifies PNG, JPEG, WebP, or GIF purely from magic bytes.
func detectLocalImageMagic(data []byte) (string, bool) {
	if len(data) >= len(magicPNG) && bytes.Equal(data[:len(magicPNG)], magicPNG) {
		return "image/png", true
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg", true
	}
	if len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return "image/webp", true
	}
	if len(data) >= 6 && (bytes.Equal(data[:6], magicGIF87) || bytes.Equal(data[:6], magicGIF89)) {
		return "image/gif", true
	}
	return "", false
}

// decodeAndResizeLocalImage decodes PNG/JPEG/WebP/GIF purely in Go, applies EXIF orientation
// correction for JPEGs, scales longest side <= 1024px (within 1600px multimodal cap), and
// encodes JPEG strictly <= 320 KiB while rejecting decompression-bomb dimensions beforehand.
func decodeAndResizeLocalImage(data []byte) ([]byte, int, int, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, ctWrapErr("ct.doc.img_meta_fail", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, 0, 0, errors.New(ctT("ct.doc.img_invalid_size"))
	}
	if cfg.Width > localImageMaxDim || cfg.Height > localImageMaxDim || int64(cfg.Width)*int64(cfg.Height) > localImageMaxPixels {
		return nil, 0, 0, errors.New(ctTf("ct.doc.img_too_large", cfg.Width, cfg.Height))
	}
	img, _, err := DecodeImageUpright(data)
	if err != nil {
		return nil, 0, 0, ctWrapErr("ct.doc.img_decode_fail", err)
	}
	b := img.Bounds()
	jpegBytes, err := EncodeLocalImageJPEG(img, MaxCapturedImageWidth, MaxLocalImageBytes)
	if err != nil {
		return nil, 0, 0, err
	}
	return jpegBytes, b.Dx(), b.Dy(), nil
}

// --- Pure-Go DOCX extraction (zip-bomb safe, zero CGO) ---

func extractDocxTextLocal(ctx context.Context, data []byte) (string, bool, error) {
	parseCtx, cancel := context.WithTimeout(ctx, localDocParseTimeout)
	defer cancel()

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", false, errors.New(ctT("ct.doc.docx_invalid"))
	}
	if len(zr.File) > localDocxMaxEntries {
		return "", false, errors.New(ctT("ct.doc.docx_too_many_entries"))
	}

	var (
		hasDocumentXML bool
		targetEntries  []*zip.File
	)
	for _, f := range zr.File {
		if parseCtx.Err() != nil {
			return "", false, errors.New(ctT("ct.doc.docx_timeout"))
		}
		name := f.Name
		if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") || strings.Contains(name, "..") || strings.ContainsRune(name, '\\') {
			return "", false, errors.New(ctT("ct.doc.docx_bad_path"))
		}
		if f.UncompressedSize64 > localDocxMaxSingleEntry {
			return "", false, errors.New(ctT("ct.doc.docx_too_large"))
		}
		if f.CompressedSize64 > 0 && f.UncompressedSize64 > localDocxRatioCheckMinBytes &&
			f.UncompressedSize64/f.CompressedSize64 > localDocxMaxCompressRatio {
			return "", false, errors.New(ctT("ct.doc.docx_bad_ratio"))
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
		return "", false, errors.New(ctT("ct.doc.docx_missing_body"))
	}

	sort.Slice(targetEntries, func(i, j int) bool {
		return localDocxEntryOrder(targetEntries[i].Name) < localDocxEntryOrder(targetEntries[j].Name)
	})

	var (
		totalUncomp int64
		sb          strings.Builder
		truncated   bool
	)
	for _, f := range targetEntries {
		if parseCtx.Err() != nil {
			return "", false, errors.New(ctT("ct.doc.docx_timeout"))
		}
		rawXML, err := readLocalZipEntrySafe(f, &totalUncomp)
		if err != nil {
			return "", false, err
		}
		part, err := extractLocalWordXMLText(rawXML)
		if err != nil {
			return "", false, errors.New(ctT("ct.doc.docx_xml_fail"))
		}
		if part == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		rem := localDocExtractMaxBytes - sb.Len()
		if rem <= 0 {
			truncated = true
			break
		}
		if len(part) > rem {
			sb.WriteString(truncateUTF8BytesLocal(part, rem))
			truncated = true
			break
		}
		sb.WriteString(part)
	}
	return normalizeLocalDocText(sb.String()), truncated, nil
}

func localDocxEntryOrder(name string) string {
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

func readLocalZipEntrySafe(f *zip.File, totalUncomp *int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, errors.New(ctT("ct.doc.docx_read_entry_fail"))
	}
	defer rc.Close()

	remGlobal := localDocxMaxTotalUncomp - *totalUncomp
	if remGlobal < 0 {
		return nil, errors.New(ctT("ct.doc.docx_total_too_large"))
	}
	maxRead := int64(localDocxMaxSingleEntry)
	if remGlobal < maxRead {
		maxRead = remGlobal
	}
	data, err := io.ReadAll(io.LimitReader(rc, maxRead+1))
	if err != nil {
		return nil, errors.New(ctT("ct.doc.docx_unzip_fail"))
	}
	if int64(len(data)) > maxRead {
		return nil, errors.New(ctT("ct.doc.docx_too_large"))
	}
	if f.CompressedSize64 > 0 && int64(len(data)) > localDocxRatioCheckMinBytes &&
		uint64(len(data))/f.CompressedSize64 > localDocxMaxCompressRatio {
		return nil, errors.New(ctT("ct.doc.docx_bad_ratio"))
	}
	*totalUncomp += int64(len(data))
	return data, nil
}

func extractLocalWordXMLText(rawXML []byte) (string, error) {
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
		inTextNode bool
	)
	flushPara := func() {
		txt := strings.TrimSpace(paraBuf.String())
		paraBuf.Reset()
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
		lines = append(lines, txt)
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
				flushPara()
			case "tc":
				if inCell {
					rowCells = append(rowCells, strings.TrimSpace(cellBuf.String()))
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

// --- Pure-Go zero-CGO PDF text extraction (FlateDecode + uncompressed content streams, page range aware) ---

var (
	rePDFStreamBlock    = regexp.MustCompile(`(?s)<<(.*?)>>\s*stream(?:\r\n|\n|\r)(.*?)(?:\r\n|\n|\r)?endstream`)
	rePDFPageCount      = regexp.MustCompile(`/Type\s*/Page\b`)
	pdfParseSem         = make(chan struct{}, 2)
	dslipakPDFReaderFn  = func(data []byte) (*pdf.Reader, error) { return pdf.NewReader(bytes.NewReader(data), int64(len(data))) }
)

// checkPDFDecompressionBudget pre-screens FlateDecode streams before passing untrusted PDFs to
// dslipak/pdf so decompression bombs or excessive stream counts are caught with bounded memory.
func checkPDFDecompressionBudget(ctx context.Context, data []byte) error {
	matches := rePDFStreamBlock.FindAllSubmatch(data, localPDFMaxStreams+1)
	if len(matches) > localPDFMaxStreams {
		return errors.New("pdf stream count exceeds budget")
	}
	var totalDecomp int64
	for _, m := range matches {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(m) < 3 {
			continue
		}
		if !bytes.Contains(m[1], []byte("/FlateDecode")) {
			continue
		}
		body := m[2]
		zr, err := zlib.NewReader(bytes.NewReader(body))
		if err != nil {
			continue
		}
		n, copyErr := io.Copy(io.Discard, io.LimitReader(zr, localPDFMaxDecompStream+1))
		_ = zr.Close()
		if copyErr != nil && !errors.Is(copyErr, io.EOF) && !errors.Is(copyErr, io.ErrUnexpectedEOF) {
			continue
		}
		if n > localPDFMaxDecompStream {
			return errors.New("pdf single stream decompression exceeds budget")
		}
		if n >= 1<<20 && len(body) > 0 && n/int64(len(body)) > localDocxMaxCompressRatio {
			return errors.New("pdf flate stream compression ratio exceeds budget")
		}
		totalDecomp += n
		if totalDecomp > localPDFMaxTotalDecomp {
			return errors.New("pdf total decompression exceeds budget")
		}
	}
	return nil
}

func extractPDFTextLocal(ctx context.Context, data []byte, pageStart, pageEnd int) (text string, totalPages int, truncated bool, err error) {
	if !bytes.HasPrefix(data, magicPDF) {
		return "", 0, false, errors.New(ctT("ct.doc.pdf_invalid"))
	}
	parseCtx, cancel := context.WithTimeout(ctx, localDocParseTimeout)
	defer cancel()

	select {
	case pdfParseSem <- struct{}{}:
		defer func() { <-pdfParseSem }()
	case <-parseCtx.Done():
		return "", 0, true, errors.New(ctT("ct.doc.pdf_timeout"))
	}

	budgetErr := checkPDFDecompressionBudget(parseCtx, data)

	type pdfRes struct {
		text       string
		totalPages int
		truncated  bool
	}
	ch := make(chan pdfRes, 1)
	go func() {
		defer func() {
			if recover() != nil {
				ch <- pdfRes{}
			}
		}()
		var (
			t     string
			pages int
			trunc bool
			ok    bool
		)
		if budgetErr == nil {
			t, pages, trunc, ok = extractPDFWithDslipak(parseCtx, data, pageStart, pageEnd)
		}
		if !ok {
			// Fallback to bounded raw content-stream scanner for xref-less, synthetic, or over-budget PDFs.
			t, pages, trunc = parsePDFContentStreams(parseCtx, data, pageStart, pageEnd)
			if budgetErr != nil {
				trunc = true
			}
		}
		ch <- pdfRes{text: t, totalPages: pages, truncated: trunc}
	}()

	select {
	case r := <-ch:
		return r.text, r.totalPages, r.truncated, nil
	case <-parseCtx.Done():
		return "", 0, true, errors.New(ctT("ct.doc.pdf_timeout"))
	}
}

func extractPDFWithDslipak(ctx context.Context, data []byte, pageStart, pageEnd int) (text string, totalPages int, truncated bool, ok bool) {
	defer func() {
		if recover() != nil {
			text, totalPages, truncated, ok = "", 0, false, false
		}
	}()
	r, err := dslipakPDFReaderFn(data)
	if err != nil {
		return "", 0, false, false
	}
	numPages := r.NumPage()
	if numPages <= 0 {
		return "", 0, false, false
	}

	startPage := 1
	if pageStart > 1 {
		startPage = pageStart
	}
	if startPage > numPages {
		return "", numPages, false, true
	}
	endPage := numPages
	if pageEnd > 0 && pageEnd < endPage {
		endPage = pageEnd
	}
	if endPage < startPage {
		endPage = startPage
	}

	const maxPagesPerCall = 200
	if endPage-startPage+1 > maxPagesPerCall {
		endPage = startPage + maxPagesPerCall - 1
		truncated = true
	}

	var sb strings.Builder
	for pNum := startPage; pNum <= endPage; pNum++ {
		if ctx.Err() != nil {
			truncated = true
			break
		}
		pageText := extractDslipakPageSafe(r, pNum)
		if pageText == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		chunk := ctTf("ct.doc.pdf_page_header", pNum) + pageText
		rem := localDocExtractMaxBytes - sb.Len()
		if rem <= 0 {
			truncated = true
			break
		}
		if len(chunk) > rem {
			sb.WriteString(truncateUTF8BytesLocal(chunk, rem))
			truncated = true
			break
		}
		sb.WriteString(chunk)
	}

	normalized := normalizeLocalDocText(sb.String())
	if normalized == "" {
		// If dslipak/pdf opened the file but returned 0 chars (e.g. non-standard stream),
		// attempt content-stream fallback before concluding it is scanned/empty.
		fbText, fbPages, fbTrunc := parsePDFContentStreams(ctx, data, pageStart, pageEnd)
		if fbText != "" {
			if fbPages < numPages {
				fbPages = numPages
			}
			return fbText, fbPages, fbTrunc || truncated, true
		}
	}
	return normalized, numPages, truncated, true
}

func extractDslipakPageSafe(r *pdf.Reader, pageNum int) (out string) {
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

func parsePDFContentStreams(ctx context.Context, data []byte, pageStart, pageEnd int) (string, int, bool) {
	streamLimitTruncated := false
	pageTexts := make([]string, 0, 16)
	var totalDecomp int64
	streamCount := 0
	pos := 0

	for pos < len(data) {
		if ctx.Err() != nil {
			break
		}
		loc := rePDFStreamBlock.FindSubmatchIndex(data[pos:])
		if loc == nil {
			break
		}
		if streamCount >= localPDFMaxStreams {
			streamLimitTruncated = true
			break
		}
		streamCount++

		dictStart, dictEnd := pos+loc[2], pos+loc[3]
		bodyStart, bodyEnd := pos+loc[4], pos+loc[5]
		nextPos := pos + loc[1]
		if nextPos <= pos {
			nextPos = pos + 1
		}
		pos = nextPos

		if dictStart < 0 || dictEnd < dictStart || bodyStart < 0 || bodyEnd < bodyStart {
			continue
		}
		dict := data[dictStart:dictEnd]
		streamBody := data[bodyStart:bodyEnd]

		raw := streamBody
		if bytes.Contains(dict, []byte("/FlateDecode")) {
			rem := localPDFMaxTotalDecomp - totalDecomp
			if rem <= 0 {
				streamLimitTruncated = true
				break
			}
			limit := int64(localPDFMaxDecompStream)
			if rem < limit {
				limit = rem
			}
			dec, err := inflatePDFStreamSafe(streamBody, limit)
			if err != nil {
				continue
			}
			totalDecomp += int64(len(dec))
			raw = dec
		}

		// Only extract from content streams that contain PDF text operators (BT ... ET).
		if !bytes.Contains(raw, []byte("BT")) {
			continue
		}
		extracted := extractTextFromPDFStream(raw)
		if extracted != "" {
			pageTexts = append(pageTexts, extracted)
		}
	}

	if ctx.Err() != nil {
		return "", len(pageTexts), true
	}

	totalPages := len(pageTexts)
	if counted := len(rePDFPageCount.FindAllIndex(data, -1)); counted > totalPages {
		totalPages = counted
	}
	if len(pageTexts) == 0 {
		return "", totalPages, streamLimitTruncated
	}

	startIdx := 0
	if pageStart > 1 {
		startIdx = pageStart - 1
	}
	if startIdx >= len(pageTexts) {
		return "", totalPages, streamLimitTruncated
	}
	endIdx := len(pageTexts)
	if pageEnd > 0 && pageEnd < endIdx {
		endIdx = pageEnd
	}
	if endIdx < startIdx {
		endIdx = startIdx
	}

	var sb strings.Builder
	truncated := streamLimitTruncated
	for i := startIdx; i < endIdx; i++ {
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		header := ctTf("ct.doc.pdf_page_header", i+1)
		chunk := header + pageTexts[i]
		rem := localDocExtractMaxBytes - sb.Len()
		if rem <= 0 {
			truncated = true
			break
		}
		if len(chunk) > rem {
			sb.WriteString(truncateUTF8BytesLocal(chunk, rem))
			truncated = true
			break
		}
		sb.WriteString(chunk)
	}
	return normalizeLocalDocText(sb.String()), totalPages, truncated
}

func inflatePDFStreamSafe(compressed []byte, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = localPDFMaxDecompStream
	}
	zr, err := zlib.NewReader(bytes.NewReader(bytes.TrimSpace(compressed)))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxBytes+1))
	if err != nil && len(out) == 0 {
		return nil, err
	}
	if int64(len(out)) > maxBytes {
		return out[:maxBytes], nil
	}
	return out, nil
}

// extractTextFromPDFStream parses PDF BT..ET text blocks and extracts literal (...) and hex <...> strings
// passed to Tj, TJ, ', and " operators.
func extractTextFromPDFStream(stream []byte) string {
	var out strings.Builder
	n := len(stream)
	inBT := false

	for i := 0; i < n; {
		// Skip whitespace
		if isPDFSpace(stream[i]) {
			i++
			continue
		}
		// Skip comments
		if stream[i] == '%' {
			for i < n && stream[i] != '\n' && stream[i] != '\r' {
				i++
			}
			continue
		}
		if !inBT {
			if i+2 <= n && stream[i] == 'B' && stream[i+1] == 'T' &&
				(i == 0 || isPDFDelimOrSpace(stream[i-1])) &&
				(i+2 == n || isPDFDelimOrSpace(stream[i+2])) {
				inBT = true
				i += 2
				continue
			}
			i++
			continue
		}

		// Inside BT..ET
		if i+2 <= n && stream[i] == 'E' && stream[i+1] == 'T' &&
			(i == 0 || isPDFDelimOrSpace(stream[i-1])) &&
			(i+2 == n || isPDFDelimOrSpace(stream[i+2])) {
			inBT = false
			if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
				out.WriteByte('\n')
			}
			i += 2
			continue
		}

		switch stream[i] {
		case '(':
			decoded, nextIdx := readPDFLiteralString(stream, i)
			if decoded != "" {
				out.WriteString(decoded)
			}
			i = nextIdx
		case '<':
			if i+1 < n && stream[i+1] == '<' {
				i += 2
				continue
			}
			decoded, nextIdx := readPDFHexString(stream, i)
			if decoded != "" {
				out.WriteString(decoded)
			}
			i = nextIdx
		case '[':
			// TJ array: contains literal strings, hex strings, and kerning numbers
			i++
			for i < n && stream[i] != ']' {
				if stream[i] == '(' {
					decoded, nextIdx := readPDFLiteralString(stream, i)
					out.WriteString(decoded)
					i = nextIdx
				} else if stream[i] == '<' && (i+1 >= n || stream[i+1] != '<') {
					decoded, nextIdx := readPDFHexString(stream, i)
					out.WriteString(decoded)
					i = nextIdx
				} else if stream[i] == '-' || (stream[i] >= '0' && stream[i] <= '9') {
					start := i
					i++
					for i < n && ((stream[i] >= '0' && stream[i] <= '9') || stream[i] == '.') {
						i++
					}
					if num, err := strconv.ParseFloat(string(stream[start:i]), 64); err == nil && num <= -180 {
						out.WriteByte(' ')
					}
				} else {
					i++
				}
			}
			if i < n && stream[i] == ']' {
				i++
			}
		default:
			start := i
			for i < n && !isPDFDelimOrSpace(stream[i]) {
				i++
			}
			if i == start {
				i++
				continue
			}
			tok := string(stream[start:i])
			if tok == "T*" || tok == "TD" || tok == "Td" || tok == "'" || tok == `"` {
				if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
					out.WriteByte('\n')
				}
			}
		}
	}
	return strings.TrimSpace(out.String())
}

func readPDFLiteralString(buf []byte, start int) (string, int) {
	n := len(buf)
	if start >= n || buf[start] != '(' {
		return "", start + 1
	}
	var raw []byte
	depth := 1
	i := start + 1
	for i < n && depth > 0 {
		c := buf[i]
		if c == '\\' && i+1 < n {
			i++
			esc := buf[i]
			switch esc {
			case 'n':
				raw = append(raw, '\n')
			case 'r':
				raw = append(raw, '\r')
			case 't':
				raw = append(raw, '\t')
			case 'b':
				raw = append(raw, '\b')
			case 'f':
				raw = append(raw, '\f')
			case '(', ')', '\\':
				raw = append(raw, esc)
			case '\r':
				if i+1 < n && buf[i+1] == '\n' {
					i++
				}
			case '\n':
				// line continuation
			default:
				if esc >= '0' && esc <= '7' {
					oct := int(esc - '0')
					for k := 0; k < 2 && i+1 < n && buf[i+1] >= '0' && buf[i+1] <= '7'; k++ {
						i++
						oct = oct*8 + int(buf[i]-'0')
					}
					raw = append(raw, byte(oct&0xFF))
				} else {
					raw = append(raw, esc)
				}
			}
			i++
			continue
		}
		if c == '(' {
			depth++
			raw = append(raw, c)
		} else if c == ')' {
			depth--
			if depth > 0 {
				raw = append(raw, c)
			}
		} else {
			raw = append(raw, c)
		}
		i++
	}
	return decodePDFStringBytes(raw), i
}

func readPDFHexString(buf []byte, start int) (string, int) {
	n := len(buf)
	if start >= n || buf[start] != '<' {
		return "", start + 1
	}
	var hexChars []byte
	i := start + 1
	for i < n && buf[i] != '>' {
		if !isPDFSpace(buf[i]) {
			hexChars = append(hexChars, buf[i])
		}
		i++
	}
	if i < n && buf[i] == '>' {
		i++
	}
	if len(hexChars)%2 == 1 {
		hexChars = append(hexChars, '0')
	}
	decoded, err := hex.DecodeString(string(hexChars))
	if err != nil {
		return "", i
	}
	return decodePDFStringBytes(decoded), i
}

func decodePDFStringBytes(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	// UTF-16BE with BOM
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		u16 := make([]uint16, 0, (len(raw)-2)/2)
		for i := 2; i+1 < len(raw); i += 2 {
			u16 = append(u16, uint16(raw[i])<<8|uint16(raw[i+1]))
		}
		return string(utf16.Decode(u16))
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	// Fallback Latin-1 / PDFDocEncoding
	var sb strings.Builder
	sb.Grow(len(raw))
	for _, b := range raw {
		if b >= 0x20 || b == '\n' || b == '\r' || b == '\t' {
			sb.WriteRune(rune(b))
		}
	}
	return sb.String()
}

func isPDFSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\f' || b == 0
}

func isPDFDelimOrSpace(b byte) bool {
	if isPDFSpace(b) {
		return true
	}
	switch b {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	default:
		return false
	}
}

func normalizeLocalDocText(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blankRun := 0
	for _, line := range lines {
		trimmed := strings.TrimRight(line, " \t")
		if trimmed == "" {
			blankRun++
			if blankRun <= 2 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0
		out = append(out, trimmed)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func truncateUTF8BytesLocal(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
