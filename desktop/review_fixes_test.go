package main

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/egoist/mygo/ui/syntax"

	"github.com/eloxt/fairy/shared/protocol"
)

// [D-P1-1] Verify atomic.Bool alive guards across ui_widgets, msg_huge, and markdown_table_overlay
// have zero data race under -race when components unmount concurrently with copy reset timers firing.
func TestReviewFix_D_P1_1_AtomicAliveCopyTimersRaceFree(t *testing.T) {
	sh, bot := setupAuditChatShell(t, nil)
	sh.WriteClipboard = func(string) {}

	origDelay := summaryCopyResetDelay
	summaryCopyResetDelay = 15 * time.Millisecond
	t.Cleanup(func() { summaryCopyResetDelay = origDelay })

	// 1. ui_widgets summary_card copy timer vs concurrent unmount
	mounted := ui.NewSignal(true)
	block := protocol.UIBlockDTO{
		BlockID: "blk-race-1",
		Type:    protocol.UIBlockTypeWidget,
		Widget: &protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetSummaryCard,
			SummaryCard: &protocol.UISummaryCardData{
				Title:   "Race Check",
				Bullets: []string{"item 1"},
				Actions: []protocol.UISummaryAction{
					{Type: "copy", Label: "复制摘要", Payload: "hello"},
				},
			},
		},
	}
	tt := ui.NewTester(func() {
		ui.Show(mounted.Get, func() {
			renderUIWidgetBlock(sh, bot, "m-race-1", block, chatViewBindings{})
		})
	}, 600, 320)
	tt.Advance(20 * time.Millisecond)
	if err := tt.Click("复制摘要"); err != nil {
		t.Fatalf("click 复制摘要: %v", err)
	}
	// Unmount right around when time.AfterFunc fires (tests atomic.Bool alive Load/Store).
	time.Sleep(10 * time.Millisecond)
	mounted.Set(false)
	tt.Advance(30 * time.Millisecond)
	time.Sleep(25 * time.Millisecond)
	tt.Advance(20 * time.Millisecond)

	// 2. msg_huge modal copy timer vs concurrent unmount
	m := newHugeMessageModalState()
	m.Show("Race Modal", "content")
	tt2 := ui.NewTester(func() {
		renderHugeMessageModalWithState(sh, m)
	}, 800, 640)
	tt2.Advance(20 * time.Millisecond)
	if err := tt2.Click("复制全文"); err != nil {
		t.Fatalf("click 复制全文: %v", err)
	}
	m.Close()
	tt2.Advance(30 * time.Millisecond)

	// 3. markdown_table_overlay copy timer vs concurrent unmount
	tblMounted := ui.NewSignal(true)
	tableMD := "| A | B |\n| --- | --- |\n| 1 | 2 |"
	var mdOpts *markdown.Options
	mdOpts = &markdown.Options{
		Theme:              assistantMarkdownTheme,
		PreserveLineBreaks: true,
		Block: func(d *parser.Document, i int) bool {
			return renderMarkdownTableOverlayBlock(sh, d, i, mdOpts)
		},
	}
	tt3 := ui.NewTester(func() {
		ui.Show(tblMounted.Get, func() {
			markdown.View(tableMD, mdOpts)
		})
	}, 600, 300)
	tt3.Advance(20 * time.Millisecond)
	if err := tt3.Click("复制 Markdown"); err != nil {
		t.Fatalf("click 复制 Markdown: %v", err)
	}
	tblMounted.Set(false)
	tt3.Advance(30 * time.Millisecond)
}

// [D-P2-1] Verify diff_highlight degrades lines > 2048 bytes to a single plain-text token
// while preserving syntax highlighting on normal-length lines.
func TestReviewFix_D_P2_1_DiffHighlightLongLineFallback(t *testing.T) {
	longLine := "const payload = \"" + strings.Repeat("a", 4096) + "\""
	raw := []string{
		"@@ -1,2 +1,3 @@",
		"+const ok = 42",
		"+" + longLine,
		"+return ok",
	}
	parsed := parseAndHighlightDiff("bundle.go", raw)
	if len(parsed) != 4 {
		t.Fatalf("expected 4 parsed diff lines, got %d", len(parsed))
	}
	if len(parsed[1].tokens) <= 1 {
		t.Fatalf("expected normal Go line to be syntax-tokenized into multiple spans, got %+v", parsed[1].tokens)
	}
	if len(parsed[2].tokens) != 1 || parsed[2].tokens[0].kind != syntax.TokenText || parsed[2].tokens[0].text != longLine {
		t.Fatalf("expected >2048-byte line degraded to single plain TokenText span, got %d tokens (first kind=%v)",
			len(parsed[2].tokens), parsed[2].tokens[0].kind)
	}
	if len(parsed[3].tokens) == 0 {
		t.Fatalf("expected subsequent normal line to still be tokenized")
	}
}

// [D-P2-2] Verify chart tooltip card enforces MaxWidth(260) and truncates overly long titles & row labels.
func TestReviewFix_D_P2_2_ChartTooltipBoundedAndTruncated(t *testing.T) {
	longTitle := strings.Repeat("超长图表标题", 15)
	longLabel := strings.Repeat("超长数据系列名称", 12)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(320), s.Height(200), s.Position(s.Relative)).Children(func() {
			ui.Box().Style(s.Position(s.Absolute), s.Top(8), s.Right(8)).Children(func() {
				renderChartTooltipCard(nil, longTitle, []chartTooltipRow{
					{Label: longLabel, Value: "12345", Color: s.Palette.Accent},
				})
			})
		})
	}, 320, 200)
	tt.Advance(30 * time.Millisecond)

	rect, ok := tt.Find("图表悬浮提示")
	if !ok {
		t.Fatalf("expected 图表悬浮提示 tooltip element")
	}
	if rect.W > chartTooltipMaxWidth+1 {
		t.Fatalf("expected tooltip width <= %d, got %.1f", chartTooltipMaxWidth, rect.W)
	}
	if rect.X < 0 {
		t.Fatalf("expected tooltip not to overflow left edge (X=%.1f)", rect.X)
	}
	wantTitle := truncateChartAxisLabel(longTitle, chartTooltipMaxTitleRunes)
	wantLabel := truncateChartAxisLabel(longLabel, chartTooltipMaxLabelRunes)
	if !tt.HasText(wantTitle) || !tt.HasText(wantLabel) {
		t.Fatalf("expected truncated title %q and label %q, texts=%v", wantTitle, wantLabel, tt.Texts())
	}
}

type fakeCloseWinHandle struct {
	visible bool
	focused bool
	hidden  int
}

func (f *fakeCloseWinHandle) Hide()           { f.visible = false; f.hidden++ }
func (f *fakeCloseWinHandle) Show()           { f.visible = true }
func (f *fakeCloseWinHandle) Focus()          { f.focused = true }
func (f *fakeCloseWinHandle) IsVisible() bool { return f.visible }
func (f *fakeCloseWinHandle) IsFocused() bool { return f.focused }

// [D-P2-3] Verify HandleMainWindowClose explicitly clears WindowFocused when hiding the main window.
func TestReviewFix_D_P2_3_HandleMainWindowCloseClearsWindowFocused(t *testing.T) {
	sh, _ := setupAuditChatShell(t, nil)
	sh.WindowFocused.Set(true)

	shell := NewDesktopShell(sh)
	shell.SetPlatformOS("darwin")
	win := &fakeCloseWinHandle{visible: true}
	shell.AttachMainWindowHandle(win)

	if intercepted := shell.HandleMainWindowClose(false); !intercepted {
		t.Fatalf("expected macOS non-quit close to be intercepted and hidden")
	}
	if win.visible || win.hidden != 1 {
		t.Fatalf("expected main window hidden once, visible=%v hidden=%d", win.visible, win.hidden)
	}
	if sh.WindowFocused.Peek() {
		t.Fatalf("expected WindowFocused explicitly set to false on hide-window close")
	}
}

// [D-P2-4] Verify question card digit shortcuts (1..9) are suppressed while HugeMsgModal or
// confirmation dialogs are open, and resume working once modals are closed.
func TestReviewFix_D_P2_4_QuestionDigitShortcutBlockedByModals(t *testing.T) {
	sh, bot := setupAuditChatShell(t, nil)
	sh.ActiveRoute.Set(RouteChat)

	// 1. Unit-check HasBlockingModalOpen for each modal type.
	if sh.HasBlockingModalOpen() {
		t.Fatalf("expected no blocking modal open initially")
	}
	sh.HugeMsgModal.Open.Set(true)
	if !sh.HasBlockingModalOpen() {
		t.Fatalf("expected HugeMsgModal to report blocking")
	}
	sh.HugeMsgModal.Open.Set(false)

	sh.DeleteBotConfirmOpen.Set(true)
	if !sh.HasBlockingModalOpen() {
		t.Fatalf("expected DeleteBotConfirmOpen to report blocking")
	}
	sh.DeleteBotConfirmOpen.Set(false)

	sh.DeleteSectionConfirmOpen.Set(true)
	if !sh.HasBlockingModalOpen() {
		t.Fatalf("expected DeleteSectionConfirmOpen to report blocking")
	}
	sh.DeleteSectionConfirmOpen.Set(false)

	// 2. Render question card and verify pressing key '1' is blocked while HugeMsgModal is open.
	q := protocol.ToolQuestionDTO{
		ID:     "q-modal-block-1",
		BotID:  bot.ID,
		Status: protocol.ToolQuestionPending,
		Questions: []protocol.ToolQuestionItemDTO{
			{
				ID:     "item-1",
				Prompt: "选择部署环境",
				Options: []protocol.ToolQuestionOptionDTO{
					{ID: "opt-staging", Label: "预发环境"},
					{ID: "opt-prod", Label: "生产环境"},
				},
			},
		},
	}

	qSig := ui.NewSignalFunc([]protocol.ToolQuestionDTO{q}, nil)
	tt := ui.NewTester(func() {
		qMemo := ui.NewMemoFunc(func() []protocol.ToolQuestionDTO { return qSig.Get() }, nil)
		renderToolQuestionsList(sh, bot, qMemo)
	}, 640, 420)
	tt.Advance(30 * time.Millisecond)

	// Open HugeMsgModal and press '1' -> option MUST NOT be selected.
	sh.HugeMsgModal.Open.Set(true)
	tt.Key(0, ui.Key1)
	tt.Advance(30 * time.Millisecond)
	draft := sh.getOrCreateQuestionDraft(q)
	if draft.items[0].selectedIDs.Peek()["opt-staging"] {
		t.Fatalf("expected digit shortcut 1 to be blocked while HugeMsgModal is open")
	}

	// Open DeleteBotConfirmOpen and press '1' -> option MUST NOT be selected.
	sh.HugeMsgModal.Open.Set(false)
	sh.DeleteBotConfirmOpen.Set(true)
	tt.Key(0, ui.Key1)
	tt.Advance(30 * time.Millisecond)
	if draft.items[0].selectedIDs.Peek()["opt-staging"] {
		t.Fatalf("expected digit shortcut 1 to be blocked while DeleteBotConfirmOpen is open")
	}

	// Close all modals and press '1' -> option SHOULD be selected.
	sh.DeleteBotConfirmOpen.Set(false)
	tt.Key(0, ui.Key1)
	tt.Advance(30 * time.Millisecond)
	if !draft.items[0].selectedIDs.Peek()["opt-staging"] {
		t.Fatalf("expected digit shortcut 1 to select opt-staging once modals are closed")
	}
}

// [D-P2-5] Verify closing HugeMsgModal via m.Open.Set(false) (Esc/backdrop path) clears FullText
// and splitHugeMessageIntoChunks hard-splits newline-free huge lines on valid UTF-8 boundaries.
func TestReviewFix_D_P2_5_HugeMsgEscClearsFullTextAndSingleLineSplit(t *testing.T) {
	// 1. Newline-free 20 KiB CJK+ASCII single line must split into multiple UTF-8-valid bounded chunks.
	hugeSingleLine := strings.Repeat("你好世界ABCD1234", 1200) // ~24 KiB, zero '\n'
	chunks := splitHugeMessageIntoChunks(hugeSingleLine, hugeMessageChunkBytes)
	if len(chunks) < 5 {
		t.Fatalf("expected newline-free 24KiB line to split into >=5 chunks, got %d", len(chunks))
	}
	var rebuilt strings.Builder
	for i, ch := range chunks {
		if !utf8.ValidString(ch.Text) {
			t.Fatalf("chunk %d contains invalid UTF-8", i)
		}
		if len(ch.Text) > hugeMessageChunkBytes+hugeMessageSingleLineMaxBytes {
			t.Fatalf("chunk %d unexpectedly large: %d bytes", i, len(ch.Text))
		}
		rebuilt.WriteString(strings.ReplaceAll(ch.Text, "\n", ""))
	}
	if rebuilt.String() != hugeSingleLine {
		t.Fatalf("expected round-trip content preserved across single-line splits (got %d vs want %d bytes)",
			rebuilt.Len(), len(hugeSingleLine))
	}

	// 2. Closing HugeMsgModal via m.Open.Set(false) (same mutation as Esc / backdrop click) clears FullText.
	sh, _ := setupAuditChatShell(t, nil)
	m := newHugeMessageModalState()
	m.Show("巨型消息", hugeSingleLine)

	tt := ui.NewTester(func() {
		renderHugeMessageModalWithState(sh, m)
	}, 800, 640)
	tt.Advance(30 * time.Millisecond)
	if m.FullText.Peek() == "" {
		t.Fatalf("expected FullText populated while modal is open")
	}

	// Simulate ui.Dialog closing via Esc or backdrop click (flips m.Open directly without calling m.Close()).
	m.Open.Set(false)
	tt.Advance(30 * time.Millisecond)
	if got := m.FullText.Peek(); got != "" {
		t.Fatalf("expected FullText cleared on Esc/backdrop close, still holds %d bytes", len(got))
	}
}

// [D-P2-6] Verify extractMarkdownTableCSV uses RFC 4180 CRLF line endings and unescapes \| to |.
func TestReviewFix_D_P2_6_MarkdownTableCSVCRLFAndEscapedPipe(t *testing.T) {
	tableMD := strings.TrimSpace(`
| Key | Expression |
| --- | --- |
| or_op | a \| b |
| quote | "hello", world |
`)
	doc := parser.Parse(tableMD)
	var csvOut string
	for i := 1; i < doc.Len(); i++ {
		if doc.Block(i).Kind == parser.Table {
			csvOut = extractMarkdownTableCSV(doc, i)
			break
		}
	}
	if !strings.HasPrefix(csvOut, "\xEF\xBB\xBF") {
		t.Fatalf("expected UTF-8 BOM prefix, got %q", csvOut)
	}
	if !strings.Contains(csvOut, "\r\n") {
		t.Fatalf("expected RFC 4180 CRLF line endings, got %q", csvOut)
	}
	if !strings.Contains(csvOut, "or_op,a | b\r\n") {
		t.Fatalf("expected escaped pipe unescaped to 'a | b', got %q", csvOut)
	}
	if strings.Contains(csvOut, `\|`) {
		t.Fatalf("expected no leftover backslash-pipe in CSV output, got %q", csvOut)
	}
}
