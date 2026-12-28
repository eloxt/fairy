package attachment

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/eloxt/fairy/server/internal/store"
)

const (
	pptxMaxSlides = 300
)

// parsePPTXDocument parses an OpenXML .pptx presentation in pure Go with five-layer Zip Bomb
// protection, respecting the true playback order defined by ppt/presentation.xml p:sldIdLst
// and extracting slide titles, body paragraphs, tables, and speaker notes.
func parsePPTXDocument(ctx context.Context, att *store.Attachment, raw []byte) (*ParsedDocument, error) {
	sz, err := openSafeOfficeZip(ctx, raw)
	if err != nil {
		return nil, err
	}
	presXML, err := sz.readEntry(ctx, "ppt/presentation.xml")
	if err != nil {
		return nil, errors.New("无效的 PowerPoint (.pptx) 文档（缺少 ppt/presentation.xml）")
	}

	slideRelIDs, err := parsePPTXSlideIDOrder(presXML)
	if err != nil {
		return nil, fmt.Errorf("解析 PPT 播放顺序失败：%w", err)
	}

	presRels := map[string]string{}
	if relsXML, err := sz.readEntry(ctx, "ppt/_rels/presentation.xml.rels"); err == nil {
		presRels = parseOOXMLRels(relsXML, "ppt")
	}

	slides := make([]PPTXSlide, 0, len(slideRelIDs))
	for i, rID := range slideRelIDs {
		if err := ctx.Err(); err != nil {
			return nil, errDocParseTimeout
		}
		if i >= pptxMaxSlides {
			break
		}
		target := presRels[rID]
		if target == "" {
			continue
		}
		slideXML, err := sz.readEntry(ctx, target)
		if err != nil {
			continue
		}
		title, bodyLines := parsePPTXSlideXML(slideXML)

		// Resolve speaker notes from ppt/slides/_rels/<slideBase>.rels.
		var notesLines []string
		slideDir := path.Dir(target)
		slideBase := path.Base(target)
		slideRelsPath := path.Join(slideDir, "_rels", slideBase+".rels")
		if slideRelsXML, err := sz.readEntry(ctx, slideRelsPath); err == nil {
			if notesTarget := findPPTXNotesTarget(slideRelsXML, slideDir); notesTarget != "" {
				if notesXML, err := sz.readEntry(ctx, notesTarget); err == nil {
					notesLines = parsePPTXNotesXML(notesXML)
				}
			}
		}

		slides = append(slides, PPTXSlide{
			Number:     len(slides) + 1,
			Title:      title,
			BodyLines:  bodyLines,
			NotesLines: notesLines,
		})
	}

	return &ParsedDocument{
		Format:    DocFormatPPTX,
		Filename:  att.Filename,
		SizeBytes: int64(len(raw)),
		Slides:    slides,
	}, nil
}

// parsePPTXSlideIDOrder reads <p:sldIdLst><p:sldId r:id="..."/></p:sldIdLst> in exact playback order.
func parsePPTXSlideIDOrder(rawXML []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false

	var (
		inSldIdLst bool
		relIDs     []string
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "sldIdLst":
				inSldIdLst = true
			case "sldId":
				if !inSldIdLst || len(relIDs) >= pptxMaxSlides {
					continue
				}
				var rID string
				for _, attr := range t.Attr {
					// Match r:id (relationship namespace) rather than numeric slide id="256".
					if attr.Name.Local == "id" && attr.Name.Space != "" {
						rID = attr.Value
						break
					}
				}
				if rID == "" {
					// Fallback if namespace stripped: look for value starting with "rId".
					for _, attr := range t.Attr {
						if attr.Name.Local == "id" && strings.HasPrefix(attr.Value, "rId") {
							rID = attr.Value
							break
						}
					}
				}
				if rID != "" {
					relIDs = append(relIDs, rID)
				}
			}
		case xml.EndElement:
			if t.Name.Local == "sldIdLst" {
				inSldIdLst = false
			}
		}
	}
	return relIDs, nil
}

func findPPTXNotesTarget(relsXML []byte, slideDir string) string {
	dec := xml.NewDecoder(bytes.NewReader(relsXML))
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
		var relType, target string
		for _, attr := range se.Attr {
			switch attr.Name.Local {
			case "Type":
				relType = attr.Value
			case "Target":
				target = attr.Value
			}
		}
		if target == "" {
			continue
		}
		if strings.HasSuffix(strings.ToLower(relType), "/notesslide") ||
			strings.Contains(strings.ToLower(target), "notesslides/notesslide") {
			return resolveOOXMLTarget(slideDir, target)
		}
	}
	return ""
}

func parsePPTXSlideXML(rawXML []byte) (title string, bodyLines []string) {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false

	var (
		inSp      bool
		isTitleSp bool
		spLines   []string

		inTable   bool
		tableRows int
		inRow     bool
		inCell    bool
		rowCells  []string
		cellBuf   strings.Builder

		inPara    bool
		inText    bool
		inField   bool
		skipField bool
		paraBuf   strings.Builder
	)

	flushPara := func() {
		txt := strings.TrimSpace(paraBuf.String())
		paraBuf.Reset()
		inPara = false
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
		if inSp {
			spLines = append(spLines, txt)
		} else {
			bodyLines = append(bodyLines, txt)
		}
	}

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "sp":
				inSp = true
				isTitleSp = false
				spLines = spLines[:0]
			case "ph":
				if inSp {
					for _, attr := range t.Attr {
						if attr.Name.Local == "type" {
							v := strings.ToLower(attr.Value)
							if v == "title" || v == "ctrtitle" {
								isTitleSp = true
							}
						}
					}
				}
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
				inPara = true
				paraBuf.Reset()
			case "fld":
				inField = true
				skipField = false
				for _, attr := range t.Attr {
					if attr.Name.Local == "type" && strings.EqualFold(attr.Value, "slidenum") {
						skipField = true
					}
				}
			case "t":
				if inPara && !(inField && skipField) {
					inText = true
				}
			case "br":
				if inPara {
					paraBuf.WriteByte(' ')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "fld":
				inField = false
				skipField = false
			case "p":
				if inPara {
					flushPara()
				}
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
						bodyLines = append(bodyLines, "| "+strings.Join(rowCells, " | ")+" |")
						tableRows++
						if tableRows == 1 {
							seps := make([]string, len(rowCells))
							for i := range seps {
								seps[i] = "---"
							}
							bodyLines = append(bodyLines, "| "+strings.Join(seps, " | ")+" |")
						}
					}
					rowCells = rowCells[:0]
					inRow = false
				}
			case "tbl":
				inTable = false
				tableRows = 0
			case "sp":
				if inSp {
					if isTitleSp && title == "" && len(spLines) > 0 {
						title = strings.Join(spLines, " ")
					} else {
						bodyLines = append(bodyLines, spLines...)
					}
					spLines = spLines[:0]
					inSp = false
					isTitleSp = false
				}
			}
		case xml.CharData:
			if inText {
				paraBuf.Write(t)
			}
		}
	}

	// Fallback title: if no explicit title placeholder was set, use first short body line if helpful.
	if title == "" && len(bodyLines) > 0 && !strings.HasPrefix(bodyLines[0], "| ") {
		title = bodyLines[0]
		bodyLines = bodyLines[1:]
	}
	return title, bodyLines
}

func parsePPTXNotesXML(rawXML []byte) []string {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	dec.Strict = false

	var (
		lines     []string
		inPara    bool
		inText    bool
		inField   bool
		skipField bool
		paraBuf   strings.Builder
	)

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				inPara = true
				paraBuf.Reset()
			case "fld":
				inField = true
				skipField = false
				for _, attr := range t.Attr {
					if attr.Name.Local == "type" && strings.EqualFold(attr.Value, "slidenum") {
						skipField = true
					}
				}
			case "t":
				if inPara && !(inField && skipField) {
					inText = true
				}
			case "br":
				if inPara {
					paraBuf.WriteByte(' ')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "fld":
				inField = false
				skipField = false
			case "p":
				if inPara {
					txt := strings.TrimSpace(paraBuf.String())
					paraBuf.Reset()
					inPara = false
					if txt != "" {
						lines = append(lines, txt)
					}
				}
			}
		case xml.CharData:
			if inText {
				paraBuf.Write(t)
			}
		}
	}
	return lines
}
