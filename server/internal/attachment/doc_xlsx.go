package attachment

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
)

const (
	xlsxMaxSheets        = 64
	xlsxMaxSharedStrings = 200_000
	xlsxMaxRowsPerSheet  = 100_000
	xlsxMaxColsPerRow    = 256
)

type xlsxDateKind uint8

const (
	xlsxDateNone xlsxDateKind = iota
	xlsxDateOnly
	xlsxDateTime
)

type xlsxStyleBook struct {
	cellDateKinds []xlsxDateKind // indexed by xf index (cell "s" attr)
}

func (sb *xlsxStyleBook) dateKindForStyle(styleIdx int) xlsxDateKind {
	if sb == nil || styleIdx < 0 || styleIdx >= len(sb.cellDateKinds) {
		return xlsxDateNone
	}
	return sb.cellDateKinds[styleIdx]
}

// parseXLSXDocument parses an OpenXML .xlsx workbook in pure Go with five-layer Zip Bomb
// protection and sheet/sharedString/row/column safety guardrails.
func parseXLSXDocument(ctx context.Context, att *store.Attachment, raw []byte) (*ParsedDocument, error) {
	sz, err := openSafeOfficeZip(ctx, raw)
	if err != nil {
		return nil, err
	}
	wbXML, err := sz.readEntry(ctx, "xl/workbook.xml")
	if err != nil {
		return nil, errors.New("无效的 Excel (.xlsx) 文档（缺少 xl/workbook.xml）")
	}

	sheetRefs, date1904, err := parseXLSXWorkbookXML(wbXML)
	if err != nil {
		return nil, fmt.Errorf("解析 Excel 工作簿失败：%w", err)
	}

	rels := map[string]string{}
	if relsXML, err := sz.readEntry(ctx, "xl/_rels/workbook.xml.rels"); err == nil {
		rels = parseOOXMLRels(relsXML, "xl")
	}

	var sharedStrings []string
	if ssXML, err := sz.readEntry(ctx, "xl/sharedStrings.xml"); err == nil {
		sharedStrings, err = parseXLSXSharedStrings(ctx, ssXML)
		if err != nil {
			return nil, err
		}
	}

	var styles *xlsxStyleBook
	if stXML, err := sz.readEntry(ctx, "xl/styles.xml"); err == nil {
		styles = parseXLSXStyles(stXML)
	}

	sheets := make([]XLSXSheet, 0, len(sheetRefs))
	for i, ref := range sheetRefs {
		if err := ctx.Err(); err != nil {
			return nil, errDocParseTimeout
		}
		target := ""
		if ref.relID != "" {
			target = rels[ref.relID]
		}
		if target == "" {
			target = fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1)
		}
		sh := XLSXSheet{Name: ref.name}
		if sheetXML, err := sz.readEntry(ctx, target); err == nil {
			rows, maxCols, truncated, pErr := parseXLSXSheetXML(ctx, sheetXML, sharedStrings, styles, date1904)
			if pErr != nil {
				return nil, pErr
			}
			sh.Rows = rows
			sh.NonEmptyRows = len(rows)
			sh.MaxCols = maxCols
			sh.Truncated = truncated
		}
		sheets = append(sheets, sh)
	}

	return &ParsedDocument{
		Format:    DocFormatXLSX,
		Filename:  att.Filename,
		SizeBytes: int64(len(raw)),
		Sheets:    sheets,
	}, nil
}

type xlsxWorkbookSheetRef struct {
	name  string
	relID string
}

func parseXLSXWorkbookXML(rawXML []byte) ([]xlsxWorkbookSheetRef, bool, error) {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false

	var (
		refs     []xlsxWorkbookSheetRef
		date1904 bool
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "workbookPr":
			for _, attr := range se.Attr {
				if attr.Name.Local == "date1904" && (attr.Value == "1" || strings.EqualFold(attr.Value, "true")) {
					date1904 = true
				}
			}
		case "sheet":
			if len(refs) >= xlsxMaxSheets {
				continue
			}
			var name, relID string
			for _, attr := range se.Attr {
				switch attr.Name.Local {
				case "name":
					name = attr.Value
				case "id":
					relID = attr.Value
				}
			}
			if name == "" {
				name = fmt.Sprintf("Sheet%d", len(refs)+1)
			}
			refs = append(refs, xlsxWorkbookSheetRef{name: name, relID: relID})
		}
	}
	return refs, date1904, nil
}

// parseOOXMLRels resolves Relationship Id -> normalized archive path relative to baseDir.
func parseOOXMLRels(rawXML []byte, baseDir string) map[string]string {
	out := make(map[string]string)
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Relationship" {
			continue
		}
		var id, target string
		for _, attr := range se.Attr {
			switch attr.Name.Local {
			case "Id":
				id = attr.Value
			case "Target":
				target = attr.Value
			}
		}
		if id == "" || target == "" {
			continue
		}
		out[id] = resolveOOXMLTarget(baseDir, target)
	}
	return out
}

func resolveOOXMLTarget(baseDir, target string) string {
	target = strings.TrimSpace(strings.ReplaceAll(target, "\\", "/"))
	if strings.HasPrefix(target, "/") {
		return normalizeZipPath(target)
	}
	if baseDir == "" {
		return normalizeZipPath(target)
	}
	return normalizeZipPath(path.Join(baseDir, target))
}

func parseXLSXSharedStrings(ctx context.Context, rawXML []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false
	var shared []string
	for {
		if len(shared)%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, errDocParseTimeout
			}
		}
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 Excel sharedStrings 失败：%w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "si" {
			continue
		}
		if len(shared) >= xlsxMaxSharedStrings {
			break
		}
		shared = append(shared, readOOXMLTextUntil(dec, "si"))
	}
	return shared, nil
}

// readOOXMLTextUntil reads all <t> elements inside <si> or <is> (including rich text <r><t>),
// skipping phonetic <rPh> blocks.
func readOOXMLTextUntil(dec *xml.Decoder, endLocal string) string {
	var sb strings.Builder
	inT := false
	for {
		tok, err := dec.Token()
		if err != nil {
			return sb.String()
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inT = true
			case "rPh":
				_ = dec.Skip()
			}
		case xml.EndElement:
			if t.Name.Local == "t" {
				inT = false
			} else if t.Name.Local == endLocal {
				return sb.String()
			}
		case xml.CharData:
			if inT {
				sb.Write(t)
			}
		}
	}
}

func parseXLSXStyles(rawXML []byte) *xlsxStyleBook {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false

	customFmts := make(map[int]string)
	var cellDateKinds []xlsxDateKind
	inCellXfs := false

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "numFmt":
				var id int
				var code string
				for _, attr := range t.Attr {
					switch attr.Name.Local {
					case "numFmtId":
						id, _ = strconv.Atoi(attr.Value)
					case "formatCode":
						code = attr.Value
					}
				}
				if id > 0 && code != "" {
					customFmts[id] = code
				}
			case "cellXfs":
				inCellXfs = true
			case "xf":
				if inCellXfs {
					numFmtID := 0
					for _, attr := range t.Attr {
						if attr.Name.Local == "numFmtId" {
							numFmtID, _ = strconv.Atoi(attr.Value)
						}
					}
					cellDateKinds = append(cellDateKinds, classifyExcelNumFmt(numFmtID, customFmts[numFmtID]))
				}
			}
		case xml.EndElement:
			if t.Name.Local == "cellXfs" {
				inCellXfs = false
			}
		}
	}
	return &xlsxStyleBook{cellDateKinds: cellDateKinds}
}

func classifyExcelNumFmt(numFmtID int, customCode string) xlsxDateKind {
	// Built-in Excel date/time formats 14-22 (and common CJK date formats 27-36, 45-47, 50-58).
	switch {
	case numFmtID >= 14 && numFmtID <= 17:
		return xlsxDateOnly
	case numFmtID >= 18 && numFmtID <= 22:
		return xlsxDateTime
	case (numFmtID >= 27 && numFmtID <= 36) || (numFmtID >= 50 && numFmtID <= 58):
		return xlsxDateOnly
	case numFmtID >= 45 && numFmtID <= 47:
		return xlsxDateTime
	}
	if customCode == "" {
		return xlsxDateNone
	}
	return classifyCustomExcelDateCode(customCode)
}

func classifyCustomExcelDateCode(code string) xlsxDateKind {
	// Inspect first format section before ';' (positive/general section).
	if idx := strings.IndexByte(code, ';'); idx >= 0 {
		code = code[:idx]
	}
	// Strip quoted strings, bracketed tags ([Red], [$-409]), and escaped characters.
	var cleaned strings.Builder
	inQuote := false
	inBracket := false
	escaped := false
	for i := 0; i < len(code); i++ {
		ch := code[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && !inQuote {
			escaped = true
			continue
		}
		if ch == '"' {
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		if ch == '[' {
			inBracket = true
			continue
		}
		if ch == ']' {
			inBracket = false
			continue
		}
		if inBracket {
			continue
		}
		cleaned.WriteByte(ch)
	}
	s := strings.ToLower(cleaned.String())
	hasDate := strings.ContainsAny(s, "yd")
	hasTime := strings.ContainsAny(s, "hs") || strings.Contains(s, "am/pm") || strings.Contains(s, "a/p")
	hasMonth := strings.Contains(s, "m")
	if !hasDate && !hasTime && !hasMonth {
		return xlsxDateNone
	}
	// Purely numeric format codes (0, #, ?) without date/time tokens are not dates.
	if hasDate && hasTime {
		return xlsxDateTime
	}
	if hasDate {
		return xlsxDateOnly
	}
	if hasTime {
		return xlsxDateTime
	}
	// Month token alone with slashes/hyphens (e.g. mm/yy or m-d).
	if hasMonth && strings.ContainsAny(s, "-/") {
		return xlsxDateOnly
	}
	return xlsxDateNone
}

func formatExcelSerialDate(serial float64, kind xlsxDateKind, date1904 bool) (string, bool) {
	if math.IsNaN(serial) || math.IsInf(serial, 0) || serial < 0 || serial > 2958465 {
		return "", false
	}
	wholeDays := math.Floor(serial)
	frac := serial - wholeDays
	days := int(wholeDays)

	var base time.Time
	if date1904 {
		base = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	} else {
		// Excel 1900 leap-year bug: serial 60 is the non-existent 1900-02-29.
		// Serial 1 = 1900-01-01, serial 59 = 1900-02-28, serial 61 = 1900-03-01.
		if days >= 60 {
			base = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
		} else {
			base = time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
		}
	}
	dt := base.AddDate(0, 0, days)
	secs := int(math.Round(frac * 86400))
	if secs >= 86400 {
		dt = dt.AddDate(0, 0, 1)
		secs = 0
	}
	dt = dt.Add(time.Duration(secs) * time.Second)

	if kind == xlsxDateTime || secs > 0 {
		return dt.Format("2006-01-02 15:04:05"), true
	}
	return dt.Format("2006-01-02"), true
}

func parseXLSXCellRef(ref string) (col, row int, ok bool) {
	i := 0
	for i < len(ref) {
		ch := ref[i]
		if ch >= 'a' && ch <= 'z' {
			ch -= 'a' - 'A'
		}
		if ch < 'A' || ch > 'Z' {
			break
		}
		col = col*26 + int(ch-'A'+1)
		i++
	}
	if i == 0 || i == len(ref) {
		return 0, 0, false
	}
	r, err := strconv.Atoi(ref[i:])
	if err != nil || r < 1 {
		return 0, 0, false
	}
	return col - 1, r - 1, true
}

func parseXLSXSheetXML(
	ctx context.Context,
	rawXML []byte,
	shared []string,
	styles *xlsxStyleBook,
	date1904 bool,
) ([]XLSXRow, int, bool, error) {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false

	var (
		rows         []XLSXRow
		maxCols      int
		truncated    bool
		currentRow   int
		currentCol   int
		rowCells     []string
		rowHasValues bool
		inRow        bool
		tokenCount   int
	)

	flushRow := func() {
		if !inRow {
			return
		}
		inRow = false
		if !rowHasValues {
			rowCells = nil
			return
		}
		// Trim trailing empty cells.
		lastNonEmpty := len(rowCells) - 1
		for lastNonEmpty >= 0 && rowCells[lastNonEmpty] == "" {
			lastNonEmpty--
		}
		if lastNonEmpty < 0 {
			rowCells = nil
			return
		}
		trimmed := make([]string, lastNonEmpty+1)
		copy(trimmed, rowCells[:lastNonEmpty+1])
		if len(trimmed) > maxCols {
			maxCols = len(trimmed)
		}
		rows = append(rows, XLSXRow{
			RowNum: currentRow,
			Cells:  trimmed,
		})
		rowCells = nil
	}

	for {
		tokenCount++
		if tokenCount%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, 0, false, errDocParseTimeout
			}
		}
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, false, fmt.Errorf("解析 Excel 工作表失败：%w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				if len(rows) >= xlsxMaxRowsPerSheet {
					truncated = true
					_ = dec.Skip()
					continue
				}
				currentRow++
				for _, attr := range t.Attr {
					if attr.Name.Local == "r" {
						if n, err := strconv.Atoi(attr.Value); err == nil && n > 0 {
							currentRow = n
						}
					}
				}
				if currentRow > xlsxMaxRowsPerSheet {
					truncated = true
					_ = dec.Skip()
					continue
				}
				inRow = true
				currentCol = -1
				rowCells = nil
				rowHasValues = false
			case "c":
				if !inRow {
					continue
				}
				currentCol++
				var cellType, cellRef string
				styleIdx := -1
				for _, attr := range t.Attr {
					switch attr.Name.Local {
					case "t":
						cellType = attr.Value
					case "r":
						cellRef = attr.Value
					case "s":
						if n, err := strconv.Atoi(attr.Value); err == nil {
							styleIdx = n
						}
					}
				}
				colIdx := currentCol
				if cc, rr, ok := parseXLSXCellRef(cellRef); ok {
					colIdx = cc
					currentCol = cc
					if rr+1 > 0 && rr+1 <= xlsxMaxRowsPerSheet {
						currentRow = rr + 1
					}
				}
				if colIdx < 0 || colIdx >= xlsxMaxColsPerRow {
					truncated = true
					_ = dec.Skip()
					continue
				}

				val, hasVal := readXLSXCellValue(dec, cellType, styleIdx, shared, styles, date1904)
				if !hasVal || val == "" {
					continue
				}
				if colIdx >= len(rowCells) {
					grown := make([]string, colIdx+1)
					copy(grown, rowCells)
					rowCells = grown
				}
				rowCells[colIdx] = val
				rowHasValues = true
			}
		case xml.EndElement:
			if t.Name.Local == "row" {
				flushRow()
			}
		}
	}
	flushRow()
	return rows, maxCols, truncated, nil
}

func readXLSXCellValue(
	dec *xml.Decoder,
	cellType string,
	styleIdx int,
	shared []string,
	styles *xlsxStyleBook,
	date1904 bool,
) (string, bool) {
	var v, is string
	hasV := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		if ee, ok := tok.(xml.EndElement); ok && ee.Name.Local == "c" {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "v":
			var raw string
			_ = dec.DecodeElement(&raw, &se)
			v = raw
			hasV = true
		case "is":
			is = readOOXMLTextUntil(dec, "is")
			hasV = true
		default:
			_ = dec.Skip()
		}
	}
	if !hasV {
		return "", false
	}

	switch cellType {
	case "s":
		idx, err := strconv.Atoi(strings.TrimSpace(v))
		if err == nil && idx >= 0 && idx < len(shared) {
			return shared[idx], true
		}
		return "", false
	case "inlineStr":
		return is, true
	case "b":
		if strings.TrimSpace(v) == "1" {
			return "TRUE", true
		}
		return "FALSE", true
	case "str", "e":
		return v, true
	default:
		trimmed := strings.TrimSpace(v)
		f, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return trimmed, true
		}
		if kind := styles.dateKindForStyle(styleIdx); kind != xlsxDateNone {
			if formatted, ok := formatExcelSerialDate(f, kind, date1904); ok {
				return formatted, true
			}
		}
		return strconv.FormatFloat(f, 'f', -1, 64), true
	}
}
