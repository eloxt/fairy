package context

import (
	"fmt"
	"strings"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// DefaultImageOffloadThreshold triggers half-threshold batch offloading once active images reach 8.
	// With at=8, batch=(8+1)/2=4:
	//   total 0..7   -> offload 0
	//   total 8..11  -> offload 4 (prefix stays 100% byte-identical across 3 consecutive new images)
	//   total 12..15 -> offload 8
	DefaultImageOffloadThreshold = 8

	// DefaultPDFOffloadThreshold triggers half-batch offloading when active native PDFs reach 4.
	DefaultPDFOffloadThreshold = 4

	// DefaultPDFOffloadMaxPages triggers half-batch offloading when cumulative native PDF pages exceed 40.
	DefaultPDFOffloadMaxPages = 40
)

// ImagePartPos uniquely locates an inline image inside a ChatMessage slice.
// When IsToolResult is false, PartIdx indexes msg.Parts; when true, PartIdx indexes msg.ToolResult.Images.
type ImagePartPos struct {
	MsgIdx       int
	PartIdx      int
	IsToolResult bool
}

// ImagePartMeta carries deterministic attachment metadata used to format offloaded placeholders.
type ImagePartMeta struct {
	AttachmentID string
	Filename     string
	Width        int
	Height       int
}

// ImageOffloadCount computes how many oldest images to offload from the active window
// using Alma's exact half-threshold batch formula (`server-go/internal/turns/imageoffload.go`).
func ImageOffloadCount(total, at int) int {
	if at <= 0 || total < at {
		return 0
	}
	batch := (at + 1) / 2
	return (total - (at - batch)) / batch * batch
}

// FormatOffloadedImagePlaceholder formats a strictly deterministic, timestamp-free placeholder
// for an offloaded image part.
func FormatOffloadedImagePlaceholder(meta ImagePartMeta, fallbackIdx int) string {
	name := strings.TrimSpace(meta.Filename)
	if name == "" {
		name = fmt.Sprintf("image-%d", fallbackIdx)
	}
	shortID := strings.TrimSpace(meta.AttachmentID)
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}

	var details []string
	if meta.Width > 0 && meta.Height > 0 {
		details = append(details, fmt.Sprintf("%dx%d", meta.Width, meta.Height))
	}
	if shortID != "" {
		details = append(details, fmt.Sprintf("attachment_id=%s", shortID))
	}
	if len(details) > 0 {
		return fmt.Sprintf("[Earlier image offloaded to save context: %s (%s)]", name, strings.Join(details, ", "))
	}
	return fmt.Sprintf("[Earlier image offloaded to save context: %s]", name)
}

// OffloadOldestImages scans user message Parts and tool result Images in chronological order
// and replaces the oldest ImageOffloadCount(total, at) images with deterministic text placeholders.
// Never mutates the input slice or nested structs in place.
func OffloadOldestImages(
	messages []llm.ChatMessage,
	at int,
	metaByPos map[ImagePartPos]ImagePartMeta,
) ([]llm.ChatMessage, int) {
	if len(messages) == 0 {
		return messages, 0
	}
	if at <= 0 {
		at = DefaultImageOffloadThreshold
	}

	var positions []ImagePartPos
	for mi, m := range messages {
		for pi, p := range m.Parts {
			if p.Type == llm.ContentPartImage && len(p.Data) > 0 {
				positions = append(positions, ImagePartPos{
					MsgIdx:       mi,
					PartIdx:      pi,
					IsToolResult: false,
				})
			}
		}
		if m.Role == llm.RoleTool && m.ToolResult != nil {
			for pi, p := range m.ToolResult.Images {
				if p.Type == llm.ContentPartImage && len(p.Data) > 0 {
					positions = append(positions, ImagePartPos{
						MsgIdx:       mi,
						PartIdx:      pi,
						IsToolResult: true,
					})
				}
			}
		}
	}

	n := ImageOffloadCount(len(positions), at)
	if n <= 0 {
		return messages, 0
	}

	toOffload := make(map[ImagePartPos]int, n) // pos -> 1-based global image index
	for i := 0; i < n; i++ {
		toOffload[positions[i]] = i + 1
	}

	out := append([]llm.ChatMessage(nil), messages...)
	for mi := range out {
		m := out[mi]

		// 1. Check message Parts.
		if len(m.Parts) > 0 {
			changed := false
			newParts := make([]llm.ContentPart, 0, len(m.Parts))
			remainingBinary := 0
			for pi, p := range m.Parts {
				pos := ImagePartPos{MsgIdx: mi, PartIdx: pi, IsToolResult: false}
				if idx, ok := toOffload[pos]; ok {
					changed = true
					placeholder := FormatOffloadedImagePlaceholder(metaByPos[pos], idx)
					newParts = append(newParts, llm.ContentPart{
						Type: llm.ContentPartText,
						Text: placeholder,
					})
					continue
				}
				if (p.Type == llm.ContentPartImage || p.Type == llm.ContentPartDocument) && len(p.Data) > 0 {
					remainingBinary++
				}
				newParts = append(newParts, p)
			}
			if changed {
				var textSegments []string
				for _, p := range newParts {
					if p.Type == llm.ContentPartText && strings.TrimSpace(p.Text) != "" {
						textSegments = append(textSegments, strings.TrimSpace(p.Text))
					}
				}
				joinedText := strings.Join(textSegments, "\n\n")
				if remainingBinary == 0 {
					m.Parts = nil
					m.Content = joinedText
				} else {
					m.Parts = newParts
					m.Content = joinedText
				}
				out[mi] = m
			}
		}

		// 2. Check ToolResult.Images.
		if m.Role == llm.RoleTool && m.ToolResult != nil && len(m.ToolResult.Images) > 0 {
			changed := false
			var keptImgs []llm.ContentPart
			var placeholders []string
			for pi, p := range m.ToolResult.Images {
				pos := ImagePartPos{MsgIdx: mi, PartIdx: pi, IsToolResult: true}
				if idx, ok := toOffload[pos]; ok {
					changed = true
					placeholders = append(placeholders, FormatOffloadedImagePlaceholder(metaByPos[pos], idx))
					continue
				}
				keptImgs = append(keptImgs, p)
			}
			if changed {
				cp := *m.ToolResult
				cp.Images = keptImgs
				if len(placeholders) > 0 {
					note := strings.Join(placeholders, "\n")
					if strings.TrimSpace(cp.Content) == "" {
						cp.Content = note
					} else {
						cp.Content = cp.Content + "\n" + note
					}
				}
				m.ToolResult = &cp
				out[mi] = m
			}
		}
	}

	return out, n
}

// PDFPartPos uniquely locates an inline native PDF ContentPartDocument inside a ChatMessage slice.
type PDFPartPos struct {
	MsgIdx  int
	PartIdx int
}

// PDFOffloadCount computes how many oldest native PDFs should be batch-offloaded.
// Triggers when total >= threshold (default 4) OR cumulative pages > maxPages (default 40),
// returning the oldest half-batch: (total + 1) / 2.
func PDFOffloadCount(total int, pages []int, threshold int, maxPages int) int {
	if total <= 0 {
		return 0
	}
	if threshold <= 0 {
		threshold = DefaultPDFOffloadThreshold
	}
	if maxPages <= 0 {
		maxPages = DefaultPDFOffloadMaxPages
	}
	totalPages := 0
	for i := 0; i < total; i++ {
		p := 0
		if i < len(pages) {
			p = pages[i]
		}
		if p < 1 {
			p = 1
		}
		totalPages += p
	}
	if total < threshold && totalPages <= maxPages {
		return 0
	}
	return (total + 1) / 2
}

// OffloadOldestPDFs scans ChatMessage.Parts in chronological order and replaces the oldest
// half-batch of native ContentPartDocument blocks with `<attached_file ... status="offloaded" />`
// text handles whenever count >= threshold (default 4) or cumulative pages > maxPages (default 40).
// Never mutates the input slice or nested Parts in place.
func OffloadOldestPDFs(messages []llm.ChatMessage, threshold int, maxPages int) ([]llm.ChatMessage, int) {
	if len(messages) == 0 {
		return messages, 0
	}
	if threshold <= 0 {
		threshold = DefaultPDFOffloadThreshold
	}
	if maxPages <= 0 {
		maxPages = DefaultPDFOffloadMaxPages
	}

	var (
		positions []PDFPartPos
		pages     []int
	)
	for mi, m := range messages {
		for pi, p := range m.Parts {
			if p.Type == llm.ContentPartDocument && len(p.Data) > 0 {
				positions = append(positions, PDFPartPos{MsgIdx: mi, PartIdx: pi})
				pages = append(pages, p.PageCount)
			}
		}
	}

	n := PDFOffloadCount(len(positions), pages, threshold, maxPages)
	if n <= 0 {
		return messages, 0
	}

	toOffload := make(map[PDFPartPos]struct{}, n)
	for i := 0; i < n; i++ {
		toOffload[positions[i]] = struct{}{}
	}

	out := append([]llm.ChatMessage(nil), messages...)
	for mi := range out {
		m := out[mi]
		if len(m.Parts) == 0 {
			continue
		}
		changed := false
		newParts := make([]llm.ContentPart, 0, len(m.Parts))
		remainingBinary := 0
		for pi, p := range m.Parts {
			pos := PDFPartPos{MsgIdx: mi, PartIdx: pi}
			if _, ok := toOffload[pos]; ok {
				changed = true
				var pagePtr *int
				if p.PageCount > 0 {
					pc := p.PageCount
					pagePtr = &pc
				}
				sizeBytes := p.SizeBytes
				if sizeBytes <= 0 {
					sizeBytes = int64(len(p.Data))
				}
				mt := strings.TrimSpace(p.MIMEType)
				if mt == "" {
					mt = protocol.AttachmentMIMEPDF
				}
				att := store.Attachment{
					ID:        p.AttachmentID,
					Kind:      protocol.AttachmentKindDocument,
					Filename:  p.Filename,
					MIMEType:  mt,
					SizeBytes: sizeBytes,
					PageCount: pagePtr,
				}
				newParts = append(newParts, llm.ContentPart{
					Type: llm.ContentPartText,
					Text: FormatAttachedFileHandle(att, true),
				})
				continue
			}
			if (p.Type == llm.ContentPartImage || p.Type == llm.ContentPartDocument) && len(p.Data) > 0 {
				remainingBinary++
			}
			newParts = append(newParts, p)
		}
		if changed {
			var textSegments []string
			for _, p := range newParts {
				if p.Type == llm.ContentPartText && strings.TrimSpace(p.Text) != "" {
					textSegments = append(textSegments, strings.TrimSpace(p.Text))
				}
			}
			joinedText := strings.Join(textSegments, "\n\n")
			if remainingBinary == 0 {
				m.Parts = nil
				m.Content = joinedText
			} else {
				m.Parts = newParts
				m.Content = joinedText
			}
			out[mi] = m
		}
	}

	return out, n
}
