package main

import (
	"fmt"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/eloxt/fairy/desktop/model"
)

const (
	hugeMessageByteThreshold      = 64 * 1024 // 64 KiB inline timeline cap
	hugeMessageChunkBytes         = 4 * 1024  // ~4 KiB virtualized dialog chunks
	hugeMessageSingleLineMaxBytes = 1024      // hard-split cap for newline-free huge lines
)

type hugeMessageChunk struct {
	Key  string
	Text string
}

// hugeMessageModalState holds reactive state for the full-text viewer dialog (P1-3).
type hugeMessageModalState struct {
	Open     *ui.Signal[bool]
	Title    *ui.Signal[string]
	TitleKey *ui.Signal[string]
	FullText *ui.Signal[string]
}

func newHugeMessageModalState() *hugeMessageModalState {
	return &hugeMessageModalState{
		Open:     ui.NewSignal(false),
		Title:    ui.NewSignal(""),
		TitleKey: ui.NewSignal("huge.title"),
		FullText: ui.NewSignal(""),
	}
}

func (m *hugeMessageModalState) Show(title, content string) {
	if m == nil {
		return
	}
	trimmed := strings.TrimSpace(title)
	switch trimmed {
	case "", trLang(model.LangZhHans, "huge.title"), trLang(model.LangEn, "huge.title"):
		m.TitleKey.Set("huge.title")
		m.Title.Set("")
	case trLang(model.LangZhHans, "huge.full_content_title"), trLang(model.LangEn, "huge.full_content_title"):
		m.TitleKey.Set("huge.full_content_title")
		m.Title.Set("")
	default:
		m.TitleKey.Set("")
		m.Title.Set(trimmed)
	}
	m.FullText.Set(content)
	m.Open.Set(true)
}

func (m *hugeMessageModalState) ShowKey(titleKey, content string) {
	if m == nil {
		return
	}
	if strings.TrimSpace(titleKey) == "" {
		titleKey = "huge.title"
	}
	m.TitleKey.Set(titleKey)
	m.Title.Set("")
	m.FullText.Set(content)
	m.Open.Set(true)
}

func (m *hugeMessageModalState) Close() {
	if m == nil {
		return
	}
	m.Open.Set(false)
	m.FullText.Set("")
}

// truncateHugeMessageForTimeline caps a message body at maxBytes (default 64 KiB) on a clean
// UTF-8 and line boundary, closing any open fenced code block so inline markdown stays valid.
func truncateHugeMessageForTimeline(content string, maxBytes int) (preview string, truncated bool, omittedBytes int) {
	if maxBytes <= 0 {
		maxBytes = hugeMessageByteThreshold
	}
	if len(content) <= maxBytes {
		return content, false, 0
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(content[cut]) {
		cut--
	}
	// Prefer breaking on the last newline within the final 4 KiB to avoid mid-line splits.
	if nl := strings.LastIndexByte(content[:cut], '\n'); nl > 0 && cut-nl <= 4096 {
		cut = nl
	}
	head := content[:cut]
	omitted := len(content) - cut

	// If truncation happened inside an open fenced code block, close the fence cleanly.
	if fenceChar, fenceLen, open := detectOpenCodeFence(head); open {
		if !strings.HasSuffix(head, "\n") {
			head += "\n"
		}
		head += strings.Repeat(string(fenceChar), fenceLen)
	}
	return head, true, omitted
}

// detectOpenCodeFence tracks CommonMark/GFM code fences (``` or ~~~) across lines.
func detectOpenCodeFence(text string) (fenceChar byte, fenceLen int, open bool) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) > 3 {
			continue
		}
		if len(trimmed) < 3 {
			continue
		}
		ch := trimmed[0]
		if ch != '`' && ch != '~' {
			continue
		}
		n := 0
		for n < len(trimmed) && trimmed[n] == ch {
			n++
		}
		if n < 3 {
			continue
		}
		if !open {
			// Opening backtick fence must not contain backticks in its info string.
			if ch == '`' && strings.IndexByte(trimmed[n:], '`') >= 0 {
				continue
			}
			fenceChar = ch
			fenceLen = n
			open = true
		} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
			open = false
			fenceChar = 0
			fenceLen = 0
		}
	}
	return fenceChar, fenceLen, open
}

// splitLongLineUTF8 splits a single newline-free line exceeding maxBytes into UTF-8-safe
// segments so huge minified payloads (JSON/base64/logs) never collapse into one giant chunk.
func splitLongLineUTF8(line string, maxBytes int) []string {
	if maxBytes <= 0 {
		maxBytes = hugeMessageSingleLineMaxBytes
	}
	if len(line) <= maxBytes {
		return []string{line}
	}
	parts := make([]string, 0, (len(line)+maxBytes-1)/maxBytes)
	rem := line
	for len(rem) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(rem[cut]) {
			cut--
		}
		if cut == 0 {
			_, size := utf8.DecodeRuneInString(rem)
			if size <= 0 {
				size = 1
			}
			cut = size
		}
		parts = append(parts, rem[:cut])
		rem = rem[cut:]
	}
	if len(rem) > 0 {
		parts = append(parts, rem)
	}
	return parts
}

// splitHugeMessageIntoChunks splits content into ~targetBytes chunks on line boundaries while
// preserving fenced code blocks (closing and reopening fences across chunk boundaries if needed).
// Newline-free lines longer than hugeMessageSingleLineMaxBytes (or targetBytes) are hard-split
// on UTF-8 rune boundaries so virtualized list rows remain bounded.
func splitHugeMessageIntoChunks(content string, targetBytes int) []hugeMessageChunk {
	if targetBytes <= 0 {
		targetBytes = hugeMessageChunkBytes
	}
	if content == "" {
		return nil
	}
	lineCap := hugeMessageSingleLineMaxBytes
	if targetBytes < lineCap {
		lineCap = targetBytes
	}
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	rawLines := strings.Split(norm, "\n")
	lines := make([]string, 0, len(rawLines))
	for _, rawLine := range rawLines {
		if len(rawLine) > lineCap {
			lines = append(lines, splitLongLineUTF8(rawLine, lineCap)...)
		} else {
			lines = append(lines, rawLine)
		}
	}

	var (
		chunks     []hugeMessageChunk
		cur        strings.Builder
		openFence  bool
		fenceChar  byte
		fenceLen   int
		fenceInfo  string
		chunkIndex int
	)

	flush := func(reopenAfter bool) {
		txt := cur.String()
		if txt == "" {
			return
		}
		if reopenAfter && openFence {
			if !strings.HasSuffix(txt, "\n") {
				txt += "\n"
			}
			txt += strings.Repeat(string(fenceChar), fenceLen)
		}
		chunks = append(chunks, hugeMessageChunk{
			Key:  fmt.Sprintf("chunk_%d", chunkIndex),
			Text: txt,
		})
		chunkIndex++
		cur.Reset()
		if reopenAfter && openFence {
			cur.WriteString(strings.Repeat(string(fenceChar), fenceLen))
			cur.WriteString(fenceInfo)
			cur.WriteByte('\n')
		}
	}

	for i, line := range lines {
		// Check fence state transition on this line.
		nextOpen := openFence
		nextChar := fenceChar
		nextLen := fenceLen
		nextInfo := fenceInfo

		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) <= 3 && len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if n >= 3 {
				if !openFence {
					if !(ch == '`' && strings.IndexByte(trimmed[n:], '`') >= 0) {
						nextOpen = true
						nextChar = ch
						nextLen = n
						nextInfo = trimmed[n:]
					}
				} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
					nextOpen = false
					nextChar = 0
					nextLen = 0
					nextInfo = ""
				}
			}
		}

		// Split cleanly before a new line if chunk exceeds targetBytes:
		// prefer splitting outside code fences, or force split at 2*targetBytes with safe fence close/reopen.
		if cur.Len() > 0 && cur.Len()+len(line)+1 > targetBytes {
			if !openFence {
				flush(false)
			} else if cur.Len() >= targetBytes*2 {
				flush(true)
			}
		}

		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)

		openFence = nextOpen
		fenceChar = nextChar
		fenceLen = nextLen
		fenceInfo = nextInfo

		if i == len(lines)-1 {
			flush(false)
		}
	}
	return chunks
}

func formatByteSizeHuman(n int) string {
	if n >= 1024*1024 {
		return fmt.Sprintf("%.1f MiB", float64(n)/(1024*1024))
	}
	if n >= 1024 {
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	}
	return fmt.Sprintf("%d B", n)
}

func renderHugeMessageTruncatedBar(sh *ShellUI, fullContent string, omittedBytes int) {
	var modal *hugeMessageModalState
	if sh != nil {
		modal = sh.HugeMsgModal
	}
	renderHugeMessageTruncatedBarWithModal(sh, modal, fullContent, omittedBytes, false)
}

func renderHugeMessageTruncatedBarWithModal(sh *ShellUI, modal *hugeMessageModalState, fullContent string, omittedBytes int, onDarkBubble bool) {
	if modal == nil && sh != nil {
		modal = sh.HugeMsgModal
	}
	barBg := insetGroupBgColor()
	barBorder := insetGroupBorderColor()
	descCol := s.Palette.TextMuted
	btnBg := elevatedSurfaceColor()
	btnBorder := btnBorderColor()
	btnHover := hoverSurfaceColor()
	btnTextCol := s.Palette.Accent
	if onDarkBubble {
		barBg = s.RGBA(255, 255, 255, 0.12)
		barBorder = s.RGBA(255, 255, 255, 0.20)
		descCol = s.RGBA(255, 255, 255, 0.84)
		btnBg = s.RGBA(255, 255, 255, 0.16)
		btnBorder = s.RGBA(255, 255, 255, 0.28)
		btnHover = s.RGBA(255, 255, 255, 0.24)
		btnTextCol = s.Hex("#FFFFFF")
	}
	ui.Row().
		Label(trFn(sh, "huge.folded_a11y")).
		Style(
			s.Width(s.Fill),
			s.MarginTop(4),
			s.Padding(7, 10),
			s.Radius(10),
			s.Background(barBg),
			s.BorderWidth(1),
			s.BorderColor(barBorder),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
		).
		Children(func() {
			ui.Text(trfFn(sh, "huge.folded_summary", formatByteSizeHuman(omittedBytes), formatByteSizeHuman(len(fullContent)))).Style(
				s.Grow(1),
				s.MinWidth(0),
				s.FontSize(12),
				s.TextColor(descCol),
				tnumAttr(),
			)
			ui.ButtonBase().
				Label(trFn(sh, "huge.view_full")).
				Style(
					s.MinHeight(26),
					s.Padding(4, 10),
					s.Radius(7),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(btnBg),
					s.BorderWidth(0.5),
					s.BorderColor(btnBorder),
					s.Hover(s.Background(btnHover)),
					pressScaleAttr(),
					s.NoShrink(true),
					ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: animPress120}),
				).
				OnClick(func() {
					if modal != nil {
						modal.ShowKey("huge.full_content_title", fullContent)
					}
				}).
				Children(func() {
					ui.Text(trFn(sh, "huge.view_full")).Style(
						s.FontSize(12),
						s.FontWeight(s.Medium),
						s.TextColor(btnTextCol),
					)
				})
		})
}

// renderHugeMessageModal mounts the virtualized full-text viewer dialog (P1-3).
func renderHugeMessageModal(sh *ShellUI) {
	if sh == nil || sh.HugeMsgModal == nil {
		return
	}
	renderHugeMessageModalWithState(sh, sh.HugeMsgModal)
}

func renderHugeMessageModalWithState(sh *ShellUI, m *hugeMessageModalState) {
	if sh == nil || m == nil {
		return
	}
	// Release full-text backing string even when the dialog closes via Esc or backdrop click.
	ui.Watch(m.Open.Get, func(open, prev bool) {
		if !open && prev && m.FullText.Peek() != "" {
			m.FullText.Set("")
		}
	})

	chunksMemo := ui.NewMemoFunc(func() []hugeMessageChunk {
		if !m.Open.Get() {
			return nil
		}
		return splitHugeMessageIntoChunks(m.FullText.Get(), hugeMessageChunkBytes)
	}, nil)

	// A-15: V6.1 XL 680 Full-Text Viewer (removes hardcoded 740x580, 0.5dip list border, in-place green copy)
	fairyModal(sh, ModalSpec{
		Open: m.Open,
		Size: ModalSizeXL,
		Title: func() string {
			lang := activeUILang(sh)
			if k := m.TitleKey.Get(); k != "" {
				return trLang(lang, k)
			}
			if t := strings.TrimSpace(m.Title.Get()); t != "" {
				return t
			}
			return trLang(lang, "huge.title")
		},
		A11yLabel: func() string {
			return trLang(activeUILang(sh), "huge.modal_a11y")
		},
		NoBodyPadding: true,
		Subtitle: func() string {
			lang := activeUILang(sh)
			full := m.FullText.Get()
			nChunks := len(chunksMemo.Get())
			return trCountLang(lang, nChunks, "huge.subtitle_one", "huge.subtitle", formatByteSizeHuman(len(full)), nChunks)
		},
		OnClose: func() {
			m.Close()
		},
		PanelStyle: []s.Attr{
			s.Dynamic(func() s.Attr {
				ctx := ui.Current()
				h := modalViewportMaxHeight(ctx, 640)
				return s.Height(h)
			}),
		},
		Body: func(_ ui.Element) {
			hairlineDivider()
			chunkOpts := &markdown.Options{
				Theme:              assistantMarkdownTheme,
				PreserveLineBreaks: true,
				OnLink: func(dest string) bool {
					openExternalMarkdownLink(sh, dest)
					return true
				},
			}
			ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0), s.Padding(14, 20)).Children(func() {
				listEl := ui.List(chunksMemo, func(ch hugeMessageChunk) string { return ch.Key }, func(ch hugeMessageChunk, _ ui.ListRow) {
					ui.Box().Style(s.Width(s.Fill), s.Padding(4, 2)).Children(func() {
						markdown.View(ch.Text, chunkOpts)
					})
				})
				listEl.EstimatedRowHeight(180).Style(
					s.Grow(1),
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.MinHeight(0),
					s.Radius(10),
					s.Background(modalWellBgColor()),
					s.BorderWidth(0.5),
					s.BorderColor(modalWellBorderColor()),
					s.Padding(10, 14),
				)
			})
		},
		CustomFooter: func() {
			ui.Dynamic(func() {
				lang := activeUILang(sh)
				fairyModalFooter(sh, true,
					func() {
						modalCopyButton(sh, trLang(lang, "huge.copy_full"), func() string { return m.FullText.Peek() }, false)
					},
					func() {
						ghostActionBtn(sh, trLang(lang, "common.close"), func() { m.Close() })
					},
					nil,
				)
			})
		},
	})
}
