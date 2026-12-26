package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func setupAuditChatShell(t *testing.T, srv *httptest.Server) (*ShellUI, protocol.BotDTO) {
	t.Helper()
	var sh *ShellUI
	if srv != nil {
		store, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		secrets := model.NewMemorySecretStore()
		client := model.NewClient(srv.URL, "dev-audit-ui", secrets, srv.Client())
		app := model.NewAppState(store, client, secrets)
		t.Cleanup(func() { app.Shutdown() })
		sh = NewShellUI(app)
	} else {
		sh = newTestShell(t)
	}
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID:       "u-audit",
		Email:    "audit@fairy.test",
		Nickname: "Audit",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	bot := protocol.BotDTO{
		ID:          "bot-audit",
		Name:        "Fairy",
		AvatarIcon:  "sparkles",
		AvatarColor: "emerald",
	}
	sh.App.Bots.Set([]protocol.BotDTO{bot})
	sh.App.SelectedBotID.Set(bot.ID)
	sh.App.SetGate(model.GateReady)
	return sh, bot
}

// P0-1: Streaming 100 tokens into liveRun.Text triggers 0 rebuilds of the non-inlined UIBlock container.
func TestAudit_StreamingTextZeroUIBlockRebuilds(t *testing.T) {
	holdStream := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			b, _ := json.Marshal(protocol.SSEEnvelope{
				ID:    "1",
				Event: protocol.SSEEventDelta,
				RunID: "run-p01",
				Data:  protocol.SSEDeltaPayload{Text: "开始输出："},
			})
			_, _ = fmt.Fprintf(w, "id: 1\nevent: delta\ndata: %s\n\n", b)
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-holdStream:
			case <-r.Context().Done():
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer func() {
		close(holdStream)
		srv.Close()
	}()

	sh, bot := setupAuditChatShell(t, srv)
	now := time.Now()
	msg := protocol.MessageDTO{
		ID:        "asst-stream-1",
		BotID:     bot.ID,
		Seq:       2,
		Role:      protocol.MessageRoleAssistant,
		Content:   "",
		Status:    protocol.MessageStatusStreaming,
		CreatedAt: now,
		UIBlocks: []protocol.UIBlockDTO{
			{
				BlockID: "blk-chart-1",
				Type:    protocol.UIBlockTypeChart,
				Title:   "季度营收",
				Chart: &protocol.UIChartSpec{
					ChartType: protocol.UIChartTypeBar,
					Title:     "季度营收",
					Labels:    []string{"Q1", "Q2"},
					Series:    []protocol.UIChartSeries{{Name: "营收", Values: []float64{10, 20}}},
				},
			},
		},
	}
	sh.App.Messages.Set([]protocol.MessageDTO{msg})
	sh.App.BotState(bot.ID).Messages.Set([]protocol.MessageDTO{msg})

	var rebuilds atomic.Int32
	prevHook := onNonInlinedUIBlocksRebuildHook
	onNonInlinedUIBlocksRebuildHook = func(id string) {
		if id == msg.ID {
			rebuilds.Add(1)
		}
	}
	t.Cleanup(func() { onNonInlinedUIBlocksRebuildHook = prevHook })

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderChatArea(sh)
	}, 1000, 800)
	tt.Advance(40 * time.Millisecond)

	sh.App.AttachRunStream(bot.ID, "run-p01", "u-1", msg.ID)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(20 * time.Millisecond)
		if lr := sh.App.ActiveRunForBot(bot.ID); lr != nil && strings.Contains(lr.Text.Peek(), "开始输出") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	liveRun := sh.App.ActiveRunForBot(bot.ID)
	if liveRun == nil {
		t.Fatalf("expected active liveRun")
	}

	baseline := rebuilds.Load()
	if baseline < 1 {
		t.Fatalf("expected initial non-inlined UIBlock render, got %d", baseline)
	}

	for i := 0; i < 100; i++ {
		liveRun.Text.Set(liveRun.Text.Peek() + fmt.Sprintf(" token_%d", i))
		tt.Advance(10 * time.Millisecond)
	}

	if got := rebuilds.Load(); got != baseline {
		t.Fatalf("expected 0 UIBlock container rebuilds during 100 streaming tokens, got %d extra rebuilds", got-baseline)
	}
	assertV24BZeroReactiveDiag(t, tt, "P0-1 StreamingTextZeroUIBlockRebuilds")
}

// P0-2: Shimmer pauses cleanly when WindowFocused is false and resumes on focus with zero diagnostics.
func TestAudit_ShimmerPausesWhenWindowBlurred(t *testing.T) {
	sh, bot := setupAuditChatShell(t, nil)
	focused := ui.NewSignal(true)

	tt := ui.NewTester(func() {
		renderBotShimmerStatusRow(sh, bot, "正在检索资料…", focused)
	}, 520, 80)
	tt.Advance(80 * time.Millisecond)
	if !tt.HasText("正在检索资料…") {
		t.Fatalf("expected shimmer status text")
	}

	focused.Set(false)
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("正在检索资料…") {
		t.Fatalf("expected static shimmer text while blurred")
	}

	focused.Set(true)
	tt.Advance(80 * time.Millisecond)
	assertV24BZeroReactiveDiag(t, tt, "P0-2 ShimmerWindowFocus")
}

// P0-4 & P1-5: Question draft persists across unmount/remount, supports 1..9 shortcut, collapse, and CancelToolQuestion.
func TestAudit_QuestionDraftPersistenceShortcutsCancelCollapse(t *testing.T) {
	var cancelCalled atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/v1/questions/tq-1/cancel") {
			cancelCalled.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.QuestionDecisionResponse{
				Question: protocol.ToolQuestionDTO{
					ID:     "tq-1",
					Status: protocol.ToolQuestionCanceled,
				},
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	sh, bot := setupAuditChatShell(t, srv)

	tq := protocol.ToolQuestionDTO{
		ID:        "tq-1",
		BotID:     bot.ID,
		MessageID: "m-q1",
		Status:    protocol.ToolQuestionPending,
		Questions: []protocol.ToolQuestionItemDTO{
			{
				ID:     "q1",
				Prompt: "选择目标平台",
				Options: []protocol.ToolQuestionOptionDTO{
					{ID: "mac", Label: "macOS", Recommended: true},
					{ID: "win", Label: "Windows"},
				},
			},
			{
				ID:     "q2",
				Prompt: "是否开启自动更新",
				Options: []protocol.ToolQuestionOptionDTO{
					{ID: "yes", Label: "开启"},
					{ID: "no", Label: "暂不"},
				},
			},
		},
	}

	mounted := ui.NewSignal(true)
	qSig := ui.NewSignalFunc([]protocol.ToolQuestionDTO{tq}, nil)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		qMemo := ui.NewMemoFunc(func() []protocol.ToolQuestionDTO { return qSig.Get() }, nil)
		ui.Show(mounted, func() {
			renderToolQuestionsList(sh, bot, qMemo)
		})
	}, 640, 560)
	tt.Advance(50 * time.Millisecond)

	// Press '1' shortcut to select first option ("mac").
	tt.Key(0, ui.Key1)
	tt.Advance(40 * time.Millisecond)
	draft := sh.getOrCreateQuestionDraft(tq)
	if !draft.items[0].selectedIDs.Peek()["mac"] {
		t.Fatalf("expected '1' shortcut to select option 'mac', got %+v", draft.items[0].selectedIDs.Peek())
	}

	// Collapse to one-line bar.
	if err := tt.Click("收起"); err != nil {
		t.Fatalf("click 收起: %v", err)
	}
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("已选 1/2 · 展开 ⌄") {
		t.Fatalf("expected collapsed summary with progress, texts=%v", tt.Texts())
	}

	// Unmount & remount (simulating ui.List virtualization recycling): collapsed & selected draft must persist!
	mounted.Set(false)
	tt.Advance(30 * time.Millisecond)
	mounted.Set(true)
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("已选 1/2 · 展开 ⌄") {
		t.Fatalf("expected persisted collapsed draft after remount, texts=%v", tt.Texts())
	}

	// Expand back and click "跳过/取消".
	if err := tt.Click("展开待回答提问"); err != nil {
		t.Fatalf("click 展开待回答提问: %v", err)
	}
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("跳过/取消") {
		t.Fatalf("expected 跳过/取消 button, texts=%v", tt.Texts())
	}
	if err := tt.Click("跳过/取消"); err != nil {
		t.Fatalf("click 跳过/取消: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && cancelCalled.Load() == 0 {
		tt.Advance(20 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
	}
	if cancelCalled.Load() != 1 {
		t.Fatalf("expected CancelToolQuestion API to be called once, got %d", cancelCalled.Load())
	}
	assertV24BZeroReactiveDiag(t, tt, "P0-4/P1-5 QuestionDraftPersistence")
}

// P0-5 & P1-6: Diff zero-CGO highlight + dual tnum line numbers + 16 MiB LRU + maxCollapsedDiffLines==8 + ANSI/stderr shell UI.
func TestAudit_DiffHighlightLRUAndShellFollowEndStderr(t *testing.T) {
	if maxCollapsedDiffLines != 8 {
		t.Fatalf("maxCollapsedDiffLines must stay 8, got %d", maxCollapsedDiffLines)
	}

	// 1. LRU cache bounded eviction test (small 512B budget).
	lru := newDiffHighlightLRU(512)
	for i := 0; i < 20; i++ {
		lru.Put(fmt.Sprintf("k-%d", i), []parsedDiffLine{{body: "line"}}, 128)
	}
	if lru.Bytes() > 512 {
		t.Fatalf("LRU exceeded byte cap: %d > 512", lru.Bytes())
	}
	if _, ok := lru.Get("k-0"); ok {
		t.Fatalf("expected oldest entry k-0 to be evicted")
	}
	if _, ok := lru.Get("k-19"); !ok {
		t.Fatalf("expected newest entry k-19 to remain cached")
	}

	// 2. Parse & highlight Go unified diff with hunk header line numbers.
	goDiff := []string{
		"@@ -10,2 +10,3 @@ func hello()",
		" func hello() {",
		"-    return 1",
		"+    const x = 42",
		"+    return x",
	}
	parsed := parseAndHighlightDiff("main.go", goDiff)
	if len(parsed) != 5 {
		t.Fatalf("expected 5 parsed lines, got %d", len(parsed))
	}
	if parsed[2].oldNum != 11 || parsed[2].newNum != 0 {
		t.Fatalf("expected removed line oldNum=11 newNum=0, got (%d,%d)", parsed[2].oldNum, parsed[2].newNum)
	}
	if parsed[3].oldNum != 0 || parsed[3].newNum != 11 {
		t.Fatalf("expected added line oldNum=0 newNum=11, got (%d,%d)", parsed[3].oldNum, parsed[3].newNum)
	}
	if len(parsed[3].tokens) == 0 {
		t.Fatalf("expected zero-CGO syntax tokens for main.go")
	}

	// 3. Render executing shell_exec approval card with ANSI + [stderr] output.
	sh, _ := setupAuditChatShell(t, nil)
	ap := protocol.ToolApprovalDTO{
		ID:       "ap-shell-ansi",
		ToolName: "shell_exec",
		Status:   protocol.ToolApprovalExecuting,
		UIMeta: map[string]any{
			"shell_risk_tier": "read",
			"command":         "go test ./...",
			"cwd":             "/workspace",
		},
	}
	sh.App.ApprovalProgress.Set(map[string]protocol.ApprovalProgressEventData{
		ap.ID: {
			ApprovalID: ap.ID,
			OutputTail: "\x1b[32mPASS\x1b[0m\n" + clienttools.ShellStderrLinePrefix + "warning: slow test",
			ElapsedMs:  1500,
		},
	})
	tt := ui.NewTester(func() {
		renderShellExecApprovalCard(sh, ap, nil)
	}, 600, 420)
	tt.Advance(50 * time.Millisecond)

	if !tt.HasText("PASS") || !tt.HasText(clienttools.ShellStderrLinePrefix+"warning: slow test") {
		t.Fatalf("expected stripped stdout & stderr lines in shell card, texts=%v", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "\x1b[") {
			t.Fatalf("raw ANSI escape leaked into UI text: %q", txt)
		}
	}
	assertV24BZeroReactiveDiag(t, tt, "P0-5/P1-6 DiffAndShellUI")
}

// P1-1 & P1-2: Chart empty/NaN/Inf handling, X-axis truncation/thinning, and 0px hover tooltip height jitter.
func TestAudit_ChartEmptySanitizeTruncateAndZeroJitterHover(t *testing.T) {
	sh, _ := setupAuditChatShell(t, nil)

	// 1. Empty / all-NaN / all-zero pie charts render unified empty state.
	emptyCases := []protocol.UIBlockDTO{
		{
			BlockID: "c-empty",
			Type:    protocol.UIBlockTypeChart,
			Chart:   &protocol.UIChartSpec{ChartType: protocol.UIChartTypeBar, Title: "空柱图"},
		},
		{
			BlockID: "c-nan",
			Type:    protocol.UIBlockTypeChart,
			Chart: &protocol.UIChartSpec{
				ChartType: protocol.UIChartTypeLine,
				Title:     "全异常折线",
				Labels:    []string{"A", "B"},
				Series:    []protocol.UIChartSeries{{Name: "S", Values: []float64{math.NaN(), math.Inf(1)}}},
			},
		},
		{
			BlockID: "c-zero-pie",
			Type:    protocol.UIBlockTypeChart,
			Chart: &protocol.UIChartSpec{
				ChartType: protocol.UIChartTypePie,
				Title:     "全零饼图",
				Labels:    []string{"A", "B"},
				Series:    []protocol.UIChartSeries{{Name: "S", Values: []float64{0, 0}}},
			},
		},
	}
	for _, blk := range emptyCases {
		b := blk
		tt := ui.NewTester(func() {
			renderUIChartBlock(sh, b)
		}, 620, 360)
		tt.Advance(40 * time.Millisecond)
		if !tt.HasText("暂无可展示的数据") {
			t.Fatalf("chart %s expected empty state text, texts=%v", b.BlockID, tt.Texts())
		}
		assertV24BZeroReactiveDiag(t, tt, "P1-1 EmptyChart "+b.BlockID)
	}

	// 2. Bar chart with >12 labels, >10-rune label truncation, NaN sanitization, and 0px hover height delta.
	labels := make([]string, 16)
	vals := make([]float64, 16)
	for i := range labels {
		labels[i] = fmt.Sprintf("超长分类标签名称第%02d项", i+1)
		vals[i] = float64((i + 1) * 10)
	}
	vals[3] = math.NaN()
	vals[7] = math.Inf(1)

	barBlock := protocol.UIBlockDTO{
		BlockID: "c-bar-long",
		Type:    protocol.UIBlockTypeChart,
		Chart: &protocol.UIChartSpec{
			ChartType: protocol.UIChartTypeBar,
			Title:     "长标签柱状图",
			Unit:      "元",
			Labels:    labels,
			Series:    []protocol.UIChartSeries{{Name: "金额", Values: vals}},
		},
	}
	tt := ui.NewTester(func() {
		renderUIChartBlock(sh, barBlock)
	}, 620, 420)
	tt.Advance(50 * time.Millisecond)

	cardRectBefore, ok := tt.Find("原生图表卡片")
	if !ok {
		t.Fatalf("expected 原生图表卡片 element")
	}

	wantTrunc := truncateChartAxisLabel(labels[0], chartMaxXAxisLabelRunes)
	if !tt.HasText(wantTrunc) {
		t.Fatalf("expected truncated axis label %q, texts=%v", wantTrunc, tt.Texts())
	}

	// Hover inside plot region of the chart card and verify tooltip appears with 0px height jitter.
	tt.MoveTo(ui.Point{X: cardRectBefore.X + cardRectBefore.W*0.25, Y: cardRectBefore.Y + cardRectBefore.H*0.52})
	tt.Advance(50 * time.Millisecond)

	cardRectAfter, _ := tt.Find("原生图表卡片")
	if math.Abs(float64(cardRectAfter.H-cardRectBefore.H)) > 0.5 {
		t.Fatalf("hovering chart tooltip caused card height jitter: before=%.1f after=%.1f", cardRectBefore.H, cardRectAfter.H)
	}
	assertV24BZeroReactiveDiag(t, tt, "P1-1/P1-2 ChartSanitizeAndHover")
}

// P1-3 & P1-4: 64 KiB huge message truncation + virtualized full-text dialog + row panic recovery boundary.
func TestAudit_HugeMessageTruncateModalAndRowPanicRecovery(t *testing.T) {
	sh, bot := setupAuditChatShell(t, nil)
	var copiedText string
	sh.WriteClipboard = func(s string) { copiedText = s }

	var sb strings.Builder
	sb.WriteString("超长代码块测试：\n```go\n")
	for i := 0; i < 1800; i++ {
		fmt.Fprintf(&sb, "fmt.Println(\"line_%04d_payload_0123456789_abcdef\")\n", i)
	}
	sb.WriteString("```\n结尾总结。\n")
	hugeBody := sb.String()
	if len(hugeBody) <= hugeMessageByteThreshold {
		t.Fatalf("expected hugeBody > 64 KiB, got %d", len(hugeBody))
	}

	preview, truncated, omitted := truncateHugeMessageForTimeline(hugeBody, hugeMessageByteThreshold)
	if !truncated || omitted <= 0 {
		t.Fatalf("expected truncated=true omitted>0")
	}
	if _, _, stillOpen := detectOpenCodeFence(preview); stillOpen {
		t.Fatalf("truncated preview left an unclosed fenced code block")
	}
	chunks := splitHugeMessageIntoChunks(hugeBody, hugeMessageChunkBytes)
	if len(chunks) < 5 {
		t.Fatalf("expected multiple ~4 KiB chunks, got %d", len(chunks))
	}

	now := time.Now()
	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "m-huge", BotID: bot.ID, Seq: 1, Role: protocol.MessageRoleAssistant, Content: hugeBody, Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{ID: "m-panic", BotID: bot.ID, Seq: 2, Role: protocol.MessageRoleAssistant, Content: "raw-panic-payload", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(time.Second)},
		{ID: "m-ok", BotID: bot.ID, Seq: 3, Role: protocol.MessageRoleAssistant, Content: "正常消息依然可见", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(2 * time.Second)},
	})

	prevPanicHook := renderMessageRowPanicHook
	renderMessageRowPanicHook = func(id string) {
		if id == "m-panic" {
			panic("simulated malformed message render panic")
		}
	}
	t.Cleanup(func() { renderMessageRowPanicHook = prevPanicHook })

	tt := ui.NewTester(func() {
		renderChatArea(sh)
		renderHugeMessageModal(sh)
	}, 1000, 900)
	tt.Advance(80 * time.Millisecond)

	// P1-4: Panic boundary caught panic, rendered fallback card, and sibling row remained healthy.
	if !tt.HasText("该消息渲染异常，已自动保护界面") {
		t.Fatalf("expected panic fallback card, texts=%v", tt.Texts())
	}
	if !tt.HasText("正常消息依然可见") {
		t.Fatalf("expected healthy sibling message to still render")
	}
	if err := tt.Click("复制原始内容"); err != nil {
		t.Fatalf("click 复制原始内容: %v", err)
	}
	tt.Advance(30 * time.Millisecond)
	if copiedText != "raw-panic-payload" {
		t.Fatalf("expected raw-panic-payload copied, got %q", copiedText)
	}

	// P1-3: Click "查看全文" to open virtualized dialog and copy full text.
	if !tt.HasText("查看全文") {
		t.Fatalf("expected 查看全文 button for huge message")
	}
	if err := tt.Click("查看全文"); err != nil {
		t.Fatalf("click 查看全文: %v", err)
	}
	tt.Advance(60 * time.Millisecond)
	if !tt.HasText("完整消息内容") || !tt.HasText("复制全文") {
		t.Fatalf("expected huge message modal to open, texts=%v", tt.Texts())
	}
	if err := tt.Click("复制全文"); err != nil {
		t.Fatalf("click 复制全文: %v", err)
	}
	tt.Advance(30 * time.Millisecond)
	if copiedText != hugeBody {
		t.Fatalf("expected full untruncated body (%d bytes) copied, got %d bytes", len(hugeBody), len(copiedText))
	}
	assertV24BZeroReactiveDiag(t, tt, "P1-3/P1-4 HugeMessageAndPanicRecovery")
}

// P1-9: 10 approval cards with 1 updating causes 0 rebuilds on the other 9; LocalTools single switch toggle doesn't rebuild AuthorizedDirs.
func TestAudit_ApprovalProgressIsolationAndLocalToolsMemo(t *testing.T) {
	sh, _ := setupAuditChatShell(t, nil)

	cards := make([]protocol.ToolApprovalDTO, 10)
	for i := 0; i < 10; i++ {
		cards[i] = protocol.ToolApprovalDTO{
			ID:       fmt.Sprintf("ap-iso-%d", i),
			ToolName: "shell_exec",
			Status:   protocol.ToolApprovalExecuting,
			UIMeta: map[string]any{
				"shell_risk_tier": "read",
				"command":         fmt.Sprintf("echo %d", i),
			},
		}
	}

	var mu sync.Mutex
	counts := make(map[string]int)
	prevHook := onApprovalProgressDynamicRenderHook
	onApprovalProgressDynamicRenderHook = func(id string) {
		mu.Lock()
		counts[id]++
		mu.Unlock()
	}
	t.Cleanup(func() { onApprovalProgressDynamicRenderHook = prevHook })

	tt := ui.NewTester(func() {
		apMemo := ui.NewMemoFunc(func() []protocol.ToolApprovalDTO { return cards }, nil)
		renderToolApprovalsList(sh, apMemo, nil)
	}, 600, 1800)
	tt.Advance(50 * time.Millisecond)

	mu.Lock()
	for k := range counts {
		counts[k] = 0
	}
	mu.Unlock()

	for tick := 1; tick <= 5; tick++ {
		sh.App.ApprovalProgress.Set(map[string]protocol.ApprovalProgressEventData{
			"ap-iso-3": {
				ApprovalID: "ap-iso-3",
				OutputTail: fmt.Sprintf("line %d", tick),
				ElapsedMs:  int64(tick * 200),
			},
		})
		tt.Advance(20 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if counts["ap-iso-3"] != 5 {
		t.Fatalf("expected ap-iso-3 to rebuild 5 times, got %d", counts["ap-iso-3"])
	}
	for i := 0; i < 10; i++ {
		if i == 3 {
			continue
		}
		id := fmt.Sprintf("ap-iso-%d", i)
		if counts[id] != 0 {
			t.Fatalf("sibling approval card %s rebuilt %d times (want 0)", id, counts[id])
		}
	}
	assertV24BZeroReactiveDiag(t, tt, "P1-9 ApprovalProgressIsolation")

	var dirsRenderCount atomic.Int32
	prevDirsHook := onLocalToolsAuthorizedDirsRenderHook
	onLocalToolsAuthorizedDirsRenderHook = func() { dirsRenderCount.Add(1) }
	t.Cleanup(func() { onLocalToolsAuthorizedDirsRenderHook = prevDirsHook })

	tt2 := ui.NewTester(func() {
		renderLocalToolsSettingsTab(sh)
	}, 900, 900)
	tt2.Advance(50 * time.Millisecond)
	baseDirsRenders := dirsRenderCount.Load()

	if err := sh.App.UpdateLocalToolsConfig(func(cfg *model.LocalToolsConfig) {
		cfg.AllowClipboard = !cfg.AllowClipboard
	}); err != nil {
		t.Fatal(err)
	}
	tt2.Advance(50 * time.Millisecond)
	if got := dirsRenderCount.Load(); got != baseDirsRenders {
		t.Fatalf("toggling AllowClipboard rebuilt AuthorizedDirs %d times (want 0)", got-baseDirsRenders)
	}
	assertV24BZeroReactiveDiag(t, tt2, "P1-9 LocalToolsMemo")
}

// P2-1: summary_card copy button auto-resets from "已复制" back to original label after timer.
func TestAudit_SummaryCardCopyAutoResets(t *testing.T) {
	sh, bot := setupAuditChatShell(t, nil)
	var copied string
	sh.WriteClipboard = func(s string) { copied = s }

	prevDelay := summaryCopyResetDelay
	summaryCopyResetDelay = 40 * time.Millisecond
	t.Cleanup(func() { summaryCopyResetDelay = prevDelay })

	blk := protocol.UIBlockDTO{
		BlockID: "blk-sum-1",
		Type:    protocol.UIBlockTypeWidget,
		Widget: &protocol.UIWidgetSpec{
			WidgetType: protocol.UIWidgetSummaryCard,
			SummaryCard: &protocol.UISummaryCardData{
				Title:   "周报摘要",
				Bullets: []string{"完成桌面端体验升级"},
				Actions: []protocol.UISummaryAction{
					{Type: "copy", Label: "复制要点", Payload: "完成桌面端体验升级"},
				},
			},
		},
	}

	tt := ui.NewTester(func() {
		renderUIBlockCard(sh, bot, "m-sum", blk, mainWindowChatBindings(sh))
	}, 600, 320)
	tt.Advance(40 * time.Millisecond)

	if err := tt.Click("复制要点"); err != nil {
		t.Fatalf("click 复制要点: %v", err)
	}
	tt.Advance(15 * time.Millisecond)
	if copied != "完成桌面端体验升级" {
		t.Fatalf("expected clipboard payload, got %q", copied)
	}
	if !tt.HasText("已复制") {
		t.Fatalf("expected '已复制' feedback immediately after click")
	}

	time.Sleep(80 * time.Millisecond)
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("复制要点") || tt.HasText("已复制") {
		t.Fatalf("expected summary_card copy button to auto-reset to '复制要点', texts=%v", tt.Texts())
	}
	assertV24BZeroReactiveDiag(t, tt, "P2-1 SummaryCardCopyAutoReset")
}

// P2-3: todo_write card supports manual collapse while running and persists collapse state across remount.
func TestAudit_TodoCardPersistentCollapseWhileRunning(t *testing.T) {
	sh, _ := setupAuditChatShell(t, nil)
	items := []protocol.TodoItemDTO{
		{ID: "1", Title: "分析代码", Status: protocol.TodoStatusCompleted},
		{ID: "2", Title: "修改组件", ActiveForm: "正在修改组件…", Status: protocol.TodoStatusInProgress},
		{ID: "3", Title: "运行测试", Status: protocol.TodoStatusPending},
	}
	mounted := ui.NewSignal(true)
	itemsSig := ui.NewSignalFunc(items, nil)

	tt := ui.NewTester(func() {
		memo := ui.NewMemoFunc(func() []protocol.TodoItemDTO { return itemsSig.Get() }, nil)
		ui.Show(mounted, func() {
			renderTodoProgressCard(sh, "msg-todo-persist", memo)
		})
	}, 600, 420)
	tt.Advance(50 * time.Millisecond)

	if !tt.HasText("任务进度") || !tt.HasText("正在修改组件…") || !tt.HasText("收起 ⌃") {
		t.Fatalf("expected active todo card with manual collapse button, texts=%v", tt.Texts())
	}

	if err := tt.Click("收起 ⌃"); err != nil {
		t.Fatalf("click 收起 ⌃: %v", err)
	}
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("任务进度 1 / 3 ⌄") {
		t.Fatalf("expected collapsed running pill, texts=%v", tt.Texts())
	}

	mounted.Set(false)
	tt.Advance(30 * time.Millisecond)
	mounted.Set(true)
	tt.Advance(40 * time.Millisecond)
	if !tt.HasText("任务进度 1 / 3 ⌄") {
		t.Fatalf("expected collapsed state to persist after remount, texts=%v", tt.Texts())
	}
	assertV24BZeroReactiveDiag(t, tt, "P2-3 TodoCardPersistentCollapse")
}

// PM Addition (#21): Markdown table top-right hover overlay copies raw Markdown & exports RFC 4180 CSV with UTF-8 BOM.
func TestAudit_MarkdownTableOverlayCopyAndExportCSV(t *testing.T) {
	sh, _ := setupAuditChatShell(t, nil)
	var copiedMD string
	sh.WriteClipboard = func(s string) { copiedMD = s }

	exportPath := filepath.Join(t.TempDir(), "exported.csv")
	sh.SaveCSVFile = func(defaultName string) (string, error) {
		return exportPath, nil
	}

	tableMD := strings.TrimSpace(`
| 姓名 | 备注 | 金额 |
| --- | --- | --- |
| 张三 | "VIP", 优先 | 1200 |
| 李四 | 普通 | 800 |
`)

	doc := parser.Parse(tableMD)
	var csvDirect string
	for i := 1; i < doc.Len(); i++ {
		if doc.Block(i).Kind == parser.Table {
			csvDirect = extractMarkdownTableCSV(doc, i)
			break
		}
	}
	if !strings.HasPrefix(csvDirect, "\xEF\xBB\xBF") {
		t.Fatalf("expected UTF-8 BOM prefix in CSV, got %q", csvDirect)
	}
	if !strings.Contains(csvDirect, `"""VIP"", 优先"`) {
		t.Fatalf("expected RFC 4180 escaped quotes/comma cell in CSV, got %q", csvDirect)
	}

	var mdOpts *markdown.Options
	mdOpts = &markdown.Options{
		Theme:              assistantMarkdownTheme,
		PreserveLineBreaks: true,
		Block: func(d *parser.Document, i int) bool {
			return renderMarkdownTableOverlayBlock(sh, d, i, mdOpts)
		},
	}

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		markdown.View(tableMD, mdOpts)
	}, 680, 320)
	tt.Advance(60 * time.Millisecond)

	if !tt.HasText("张三") || !tt.HasText("1200") {
		t.Fatalf("expected rendered Markdown table cells, texts=%v", tt.Texts())
	}
	// Toolbar is hidden by default (Opacity 0) until hovering the Markdown table container.
	if err := tt.Hover("张三"); err != nil {
		t.Fatalf("hover table cell: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	if _, ok := tt.Find("复制 Markdown"); !ok {
		t.Fatalf("expected 复制 Markdown overlay button after hover; access=%+v", tt.AccessAll())
	}
	if _, ok := tt.Find("导出 CSV"); !ok {
		t.Fatalf("expected 导出 CSV overlay button after hover")
	}

	if err := tt.Click("复制 Markdown"); err != nil {
		t.Fatalf("click 复制 Markdown: %v", err)
	}
	tt.Advance(40 * time.Millisecond)
	if strings.TrimSpace(copiedMD) != tableMD {
		t.Fatalf("copied Markdown mismatch:\ngot:\n%s\nwant:\n%s", copiedMD, tableMD)
	}

	if err := tt.Click("导出 CSV"); err != nil {
		t.Fatalf("click 导出 CSV: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var savedBytes []byte
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(exportPath); err == nil && len(b) > 0 {
			savedBytes = b
			break
		}
		tt.Advance(20 * time.Millisecond)
		time.Sleep(15 * time.Millisecond)
	}
	if len(savedBytes) == 0 {
		t.Fatalf("expected exported CSV file at %s", exportPath)
	}
	if !strings.HasPrefix(string(savedBytes), "\xEF\xBB\xBF") {
		t.Fatalf("exported CSV missing UTF-8 BOM")
	}
	if !strings.Contains(string(savedBytes), `"""VIP"", 优先"`) || !strings.Contains(string(savedBytes), "李四,普通,800") {
		t.Fatalf("exported CSV content mismatch: %q", string(savedBytes))
	}

	assertV24BZeroReactiveDiag(t, tt, "PM-21 MarkdownTableOverlay")
}
