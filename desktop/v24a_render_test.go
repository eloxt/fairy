package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertV24AZeroReactiveDiag(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("%s: unexpected OwnedWrites: %v", name, ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("%s: unexpected Untracked reads: %v", name, ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("%s: unexpected StaticEffects: %v", name, se)
	}
}

func TestHeadlessV24A_DelayedBubbleAndNativeKageShimmerMainAndStandalone(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{
		ID:          "bot-1",
		UserID:      "u1",
		Name:        "Fairy",
		AvatarIcon:  "spark",
		AvatarColor: "emerald",
		IsDefault:   true,
	}})
	sh.App.SetSelectedBotID("bot-1")

	stepStatus := make(chan struct{})
	stepFirstVisible := make(chan struct{})
	stepPostBodyStatus := make(chan struct{})
	stepDone := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-shimmer/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			writeSSE := func(ev protocol.SSEEventType, payload any) {
				b, _ := json.Marshal(protocol.SSEEnvelope{Event: ev, Data: payload})
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, string(b))
				if fl != nil {
					fl.Flush()
				}
			}
			waitStep := func(ch <-chan struct{}) bool {
				select {
				case <-ch:
					return true
				case <-r.Context().Done():
					return false
				}
			}
			if !waitStep(stepStatus) {
				return
			}
			writeSSE(protocol.SSEEventStatus, protocol.SSEStatusPayload{Text: "正在联网搜索资料…"})
			if !waitStep(stepFirstVisible) {
				return
			}
			writeSSE(protocol.SSEEventDelta, protocol.SSEDeltaPayload{Text: "已为你找到最新进展。"})
			if !waitStep(stepPostBodyStatus) {
				return
			}
			writeSSE(protocol.SSEEventStatus, protocol.SSEStatusPayload{Text: "正在整理来源…"})
			if !waitStep(stepDone) {
				return
			}
			finalMsg := protocol.MessageDTO{
				ID:        "a-1",
				BotID:     "bot-1",
				Seq:       2,
				Role:      protocol.MessageRoleAssistant,
				Content:   "已为你找到最新进展。",
				Status:    protocol.MessageStatusCompleted,
				CreatedAt: now.Add(time.Second),
				ToolTraces: []protocol.ToolTraceDTO{
					{CallID: "tr-read-1", ToolName: "web_search", Summary: "联网搜索", Succeeded: true, CapsuleMode: "hidden"},
				},
			}
			writeSSE(protocol.SSEEventDone, protocol.SSEDonePayload{Message: finalMsg})
			return
		}
		http.NotFound(w, r)
	}))
	defer func() {
		sh.App.Shutdown()
		srv.Close()
	}()
	sh.App.Client = model.NewClient(srv.URL, "dev-shimmer", sh.App.Secrets, nil)
	_ = sh.App.Client.SetTokens("tok-shimmer", time.Now().Add(time.Hour), "ref-shimmer")

	msgs := []protocol.MessageDTO{
		{ID: "u-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "帮我查一下今天的新闻", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{ID: "a-1", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "", Status: protocol.MessageStatusStreaming, CreatedAt: now.Add(50 * time.Millisecond)},
	}
	sh.App.Messages.Set(msgs)
	sh.App.BotState("bot-1").Messages.Set(msgs)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	sh.App.AttachRunStream("bot-1", "run-shimmer", "u-1", "a-1")
	tt.Advance(50 * time.Millisecond)

	// 1. Pre-body TTFT: optimistic "正在思考…" Shimmer is shown, NO empty assistant bubble!
	if !tt.HasText(model.DefaultThinkingStatus) {
		t.Fatalf("expected optimistic Shimmer %q before first token, texts=%v", model.DefaultThinkingStatus, tt.Texts())
	}
	if _, hasBubble := tt.AccessNamed("助手消息气泡"); hasBubble {
		t.Fatalf("expected NO empty assistant bubble before first visible body character")
	}

	// Verify ReduceMotion static path + Dark theme path render cleanly while Shimmer is visible
	tt.SetReduceMotion(true)
	tt.Advance(40 * time.Millisecond)
	tt.SetDark(true)
	tt.Advance(40 * time.Millisecond)
	tt.SetDark(false)
	tt.SetReduceMotion(false)
	tt.Advance(40 * time.Millisecond)

	// 2. SSE status event updates Shimmer in place, still NO empty bubble
	close(stepStatus)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(35 * time.Millisecond)
		if tt.HasText("正在联网搜索资料…") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !tt.HasText("正在联网搜索资料…") {
		t.Fatalf("expected live Shimmer update to 正在联网搜索资料…, texts=%v", tt.Texts())
	}
	if _, hasBubble := tt.AccessNamed("助手消息气泡"); hasBubble {
		t.Fatalf("expected still NO empty assistant bubble on status-only SSE")
	}

	// Verify Standalone Single-Bot window shares identical Shimmer & delayed bubble behavior
	soloInspOpen := ui.NewSignal(false)
	soloInspTab := ui.NewSignal(InspectorTabMemory)
	soloSearchOpen := ui.NewSignal(false)
	ttSolo := ui.NewTester(func() {
		renderStandaloneBotView(sh, "bot-1", soloInspOpen, soloInspTab, soloSearchOpen, nil)
	}, 820, 900)
	ttSolo.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	ttSolo.Advance(60 * time.Millisecond)
	if !ttSolo.HasText("正在联网搜索资料…") {
		t.Fatalf("expected standalone window to render live Bot Shimmer status, texts=%v", ttSolo.Texts())
	}
	if _, hasBubble := ttSolo.AccessNamed("助手消息气泡"); hasBubble {
		t.Fatalf("standalone window must NOT show empty assistant bubble before first visible char")
	}
	assertV24AZeroReactiveDiag(t, ttSolo, "StandaloneWindowShimmer")

	// 3. First visible body text reveals assistant bubble and clears Shimmer
	close(stepFirstVisible)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(35 * time.Millisecond)
		if tt.HasText("已为你找到最新进展。") && !tt.HasText("正在联网搜索资料…") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !tt.HasText("已为你找到最新进展。") {
		t.Fatalf("expected assistant body rendered after first visible char, texts=%v", tt.Texts())
	}
	if _, hasBubble := tt.AccessNamed("助手消息气泡"); !hasBubble {
		t.Fatalf("expected assistant bubble to appear on first visible char")
	}
	if tt.HasText("正在联网搜索资料…") {
		t.Fatalf("expected Shimmer hidden immediately on first visible char")
	}

	// 4. Post-body status renders Shimmer beneath existing bubble
	close(stepPostBodyStatus)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(35 * time.Millisecond)
		if tt.HasText("正在整理来源…") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !tt.HasText("正在整理来源…") || !tt.HasText("已为你找到最新进展。") {
		t.Fatalf("expected post-body Shimmer alongside existing bubble, texts=%v", tt.Texts())
	}

	// 5. Done removes Shimmer completely; read-only tool trace renders ZERO capsule
	close(stepDone)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(40 * time.Millisecond)
		if sh.App.ActiveRunForBot("bot-1") == nil && !tt.HasText("正在整理来源…") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tt.Advance(200 * time.Millisecond)
	if tt.HasText("正在整理来源…") || tt.HasText("联网搜索") || tt.HasText("web_search") {
		t.Fatalf("expected Shimmer and read-only tool trace completely gone on done, texts=%v", tt.Texts())
	}

	assertV24AZeroReactiveDiag(t, tt, "MainWindowShimmerLifecycle")
}

func TestHeadlessV24A_ZeroCharErrorRemovesShimmerAndShowsRetry(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	releaseErr := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-err0/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			select {
			case <-releaseErr:
			case <-r.Context().Done():
				return
			}
			b, _ := json.Marshal(protocol.SSEEnvelope{
				Event: protocol.SSEEventError,
				Data:  protocol.SSEErrorPayload{Code: protocol.ErrorCode("LLM_UPSTREAM"), Message: "upstream down"},
			})
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", protocol.SSEEventError, string(b))
			if fl != nil {
				fl.Flush()
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer func() {
		sh.App.Shutdown()
		srv.Close()
	}()
	sh.App.Client = model.NewClient(srv.URL, "dev-err0", sh.App.Secrets, nil)
	_ = sh.App.Client.SetTokens("tok-err0", time.Now().Add(time.Hour), "ref-err0")

	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "u-err", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "请回答我", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{ID: "a-err", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "", Status: protocol.MessageStatusStreaming, CreatedAt: now.Add(time.Second)},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	sh.App.AttachRunStream("bot-1", "run-err0", "u-err", "a-err")
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText(model.DefaultThinkingStatus) {
		t.Fatalf("expected Shimmer visible before error")
	}

	close(releaseErr)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(40 * time.Millisecond)
		if sh.App.ActiveRunForBot("bot-1") == nil && tt.HasText("重试") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Advance(200 * time.Millisecond)
	if tt.HasText(model.DefaultThinkingStatus) {
		t.Fatalf("expected Shimmer removed after 0-char error")
	}
	if _, hasBubble := tt.AccessNamed("助手消息气泡"); hasBubble {
		t.Fatalf("expected NO empty assistant bubble after 0-char error")
	}
	if !tt.HasText("重试") {
		t.Fatalf("expected always-visible 重试 button on failed user message, texts=%v", tt.Texts())
	}

	assertV24AZeroReactiveDiag(t, tt, "ZeroCharErrorRemovesShimmer")
}

func TestHeadlessV24A_TimeDividersAndOuterSideActions(t *testing.T) {
	// Unit-check natural 24h Chinese local time formatting across all 4 ranges
	loc := time.FixedZone("CST", 8*3600)
	ref := time.Date(2026, 12, 25, 14, 30, 0, 0, loc)
	if got := formatTimeSeparatorAt(time.Date(2026, 12, 25, 11, 41, 0, 0, loc), ref); got != "今天 11:41" {
		t.Fatalf("today separator = %q, want 今天 11:41", got)
	}
	if got := formatTimeSeparatorAt(time.Date(2026, 12, 24, 18, 52, 0, 0, loc), ref); got != "昨天 18:52" {
		t.Fatalf("yesterday separator = %q, want 昨天 18:52", got)
	}
	if got := formatTimeSeparatorAt(time.Date(2026, 12, 23, 18, 52, 0, 0, loc), ref); got != "12月23日 18:52" {
		t.Fatalf("same-year separator = %q, want 12月23日 18:52", got)
	}
	if got := formatTimeSeparatorAt(time.Date(2025, 12, 23, 18, 52, 0, 0, loc), ref); got != "2025年12月23日 18:52" {
		t.Fatalf("cross-year separator = %q, want 2025年12月23日 18:52", got)
	}

	// Render timeline with 4 messages: yesterday, today T0, today T0+2m (no divider), today T0+10m (divider)
	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	nowLocal := time.Now().In(time.Local)
	tYesterday := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day()-1, 18, 5, 0, 0, time.Local).UTC()
	tBase := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 9, 0, 0, 0, time.Local).UTC()
	tPlus2m := tBase.Add(2 * time.Minute)
	tPlus10m := tBase.Add(10 * time.Minute)

	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "m1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "昨天的消息", Status: protocol.MessageStatusCompleted, CreatedAt: tYesterday},
		{ID: "m2", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "今天九点回复", Status: protocol.MessageStatusCompleted, CreatedAt: tBase},
		{ID: "m3", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleUser, Content: "两分钟后追问", Status: protocol.MessageStatusCompleted, CreatedAt: tPlus2m},
		{ID: "m4", BotID: "bot-1", Seq: 4, Role: protocol.MessageRoleAssistant, Content: "十分钟后的总结\n\n第二行详细补充\n\n第三行落地结论", Status: protocol.MessageStatusCompleted, CreatedAt: tPlus10m},
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)
	tt.Advance(100 * time.Millisecond)

	// Centered dividers appear for m1 (first), m2 (cross-day), m4 (>=5m), NOT for m3 (2m gap)
	if !tt.HasText("昨天 18:05") {
		t.Fatalf("expected yesterday divider 昨天 18:05, texts=%v", tt.Texts())
	}
	if !tt.HasText("今天 09:00") {
		t.Fatalf("expected cross-day divider 今天 09:00, texts=%v", tt.Texts())
	}
	if tt.HasText("今天 09:02") {
		t.Fatalf("expected NO centered divider for 2-minute interval (<5m), texts=%v", tt.Texts())
	}
	if !tt.HasText("今天 09:10") {
		t.Fatalf("expected >=5m divider 今天 09:10, texts=%v", tt.Texts())
	}

	// Outer bottom-edge side actions: both 引用 and 复制 exist across user & assistant rows
	var quoteBtns, copyBtns []ui.AccessInfo
	for _, ai := range tt.AccessAll() {
		if ai.Name == "引用" && ai.Bounds.W > 0 && ai.Bounds.H > 0 {
			quoteBtns = append(quoteBtns, ai)
		}
		if ai.Name == "复制" && ai.Bounds.W > 0 && ai.Bounds.H > 0 {
			copyBtns = append(copyBtns, ai)
		}
	}
	if len(quoteBtns) < 4 || len(copyBtns) < 4 {
		t.Fatalf("expected 引用 & 复制 side buttons on all 4 messages, got quote=%d copy=%d", len(quoteBtns), len(copyBtns))
	}

	// V5.5 Item 129: Hovering user & assistant messages must NOT display side hover timestamps
	// or exact-time tooltips; only centered timeline dividers show timestamps while 引用/复制 stay bottom-aligned.
	exactDateFragment := fmt.Sprintf("%d年%d月%d日", nowLocal.Year(), int(nowLocal.Month()), nowLocal.Day())
	for _, msgText := range []string{"两分钟后追问", "今天九点回复"} {
		rect, ok := tt.Find(msgText)
		if !ok {
			t.Fatalf("expected message text %q in timeline", msgText)
		}
		tt.MoveTo(ui.Point{X: rect.X + rect.W/2, Y: rect.Y + rect.H/2})
		tt.Advance(900 * time.Millisecond)
		for _, txt := range tt.Texts() {
			if strings.Contains(txt, exactDateFragment) {
				t.Fatalf("hovering %q must NOT show exact-time tooltip (%q), got text %q", msgText, exactDateFragment, txt)
			}
			if txt == "09:02" || txt == "09:00" || txt == "18:05" || txt == "09:10" {
				t.Fatalf("hovering %q must NOT show side hover timestamp %q", msgText, txt)
			}
		}
	}

	// Verify bottom-edge alignment of Quote + Copy side buttons against single-line & multi-line bubbles.
	// Side actions align via s.Align(s.End) + s.PaddingBottom(4), so qBottom must stay tightly near
	// bubbleBottom ([bubbleBottom-8, bubbleBottom+2]) and never drift to the top of a multi-line bubble.
	assertBottomAligned := func(label string, textRect ui.Rect, padBottom float32, qBtn, cBtn ui.AccessInfo, requireMultiline bool) {
		t.Helper()
		qBottom := qBtn.Bounds.Y + qBtn.Bounds.H
		cBottom := cBtn.Bounds.Y + cBtn.Bounds.H
		if math.Abs(float64(qBottom-cBottom)) > 1.5 {
			t.Fatalf("%s: expected 引用 and 复制 bottom-aligned, got qBottom=%.1f cBottom=%.1f", label, qBottom, cBottom)
		}
		bubbleBottom := textRect.Y + textRect.H + padBottom
		if qBottom < bubbleBottom-8 || qBottom > bubbleBottom+2 {
			t.Fatalf("%s: expected qBottom in [%.1f, %.1f] (bubbleBottom=%.1f), got qBottom=%.1f (textRect=%+v)",
				label, bubbleBottom-8, bubbleBottom+2, bubbleBottom, qBottom, textRect)
		}
		if requireMultiline {
			midY := textRect.Y + textRect.H/2
			if qBtn.Bounds.Y < midY {
				t.Fatalf("%s: multi-line side actions must sit near bubble bottom, got qTop=%.1f midY=%.1f textRect=%+v",
					label, qBtn.Bounds.Y, midY, textRect)
			}
		}
	}
	if m2Rect, ok := tt.Find("今天九点回复"); ok {
		assertBottomAligned("m2(assistant)", m2Rect, 12, quoteBtns[1], copyBtns[1], false)
	} else {
		t.Fatalf("expected m2 assistant text rect")
	}
	if m3Rect, ok := tt.Find("两分钟后追问"); ok {
		assertBottomAligned("m3(user)", m3Rect, 10, quoteBtns[2], copyBtns[2], false)
	} else {
		t.Fatalf("expected m3 user text rect")
	}
	if m4LastRect, ok := tt.Find("第三行落地结论"); ok {
		m4TopRect, okTop := tt.Find("十分钟后的总结")
		if !okTop {
			t.Fatalf("expected m4 first line rect")
		}
		m4Span := ui.Rect{
			X: m4TopRect.X,
			Y: m4TopRect.Y,
			W: m4TopRect.W,
			H: (m4LastRect.Y + m4LastRect.H) - m4TopRect.Y,
		}
		if m4Span.H < 40 {
			t.Fatalf("expected m4 multi-line span height >= 40px, got %.1f", m4Span.H)
		}
		assertBottomAligned("m4(multi-line assistant)", m4Span, 12, quoteBtns[3], copyBtns[3], true)
	} else {
		t.Fatalf("expected m4 multi-line last line rect")
	}

	// Click 引用 on m2 (assistant) -> populates QuoteTarget
	tt.ClickAt(ui.Point{X: quoteBtns[1].Bounds.X + quoteBtns[1].Bounds.W/2, Y: quoteBtns[1].Bounds.Y + quoteBtns[1].Bounds.H/2})
	tt.Frame()
	if qt := sh.App.QuoteTarget.Peek(); qt == nil || qt.ID != "m2" {
		t.Fatalf("expected QuoteTarget set to m2 after clicking 引用, got %+v", qt)
	}

	assertV24AZeroReactiveDiag(t, tt, "TimeDividersAndOuterSideActions")
}

func TestHeadlessV24A_WebSearchCitationsRemovedAndRegularLinksPreserved(t *testing.T) {
	cits := []protocol.CitationDTO{
		{Index: 1, Title: "香港新闻", URL: "https://www.hk01.com/article/1", Domain: "hk01.com", PublishedAt: "2026-08-01"},
		{Index: 2, Title: "Go Docs", URL: "https://go.dev/doc", Domain: "go.dev"},
	}

	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	var openedURLs []string
	sh.OpenExternalURL = func(raw string) error {
		openedURLs = append(openedURLs, raw)
		return nil
	}
	var toastTitles []string
	sh.App.OnToast = func(title, body, kind string) {
		toastTitles = append(toastTitles, title)
	}

	sh.App.Messages.Set([]protocol.MessageDTO{
		{
			ID:        "u-cit",
			BotID:     "bot-1",
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "帮我查一下最新动态和官方文档",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now,
		},
		{
			ID:        "a-cit",
			BotID:     "bot-1",
			Seq:       2,
			Role:      protocol.MessageRoleAssistant,
			Content:   "最新整理结果如下：核心功能已更新[1]，正文仅保留自然叙述。\n\n[官方文档](https://go.dev/doc)\n\n[危险链接](javascript:alert(1))",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(time.Second),
			Citations: cits,
		},
		{
			// Legacy/empty assistant message carrying ONLY Citations (>5 min later) must be skipped by rowsMemo:
			// zero ghost bubble AND zero orphaned time divider above it.
			ID:        "a-cit-only",
			BotID:     "bot-1",
			Seq:       3,
			Role:      protocol.MessageRoleAssistant,
			Content:   "",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(20 * time.Minute),
			Citations: cits,
		},
		{
			// Stopped empty assistant message with only hidden read-only trace must also be skipped without orphan divider.
			ID:        "a-stopped-empty",
			BotID:     "bot-1",
			Seq:       4,
			Role:      protocol.MessageRoleAssistant,
			Content:   "   \n  ",
			Status:    protocol.MessageStatusStopped,
			CreatedAt: now.Add(40 * time.Minute),
			ToolTraces: []protocol.ToolTraceDTO{
				{CallID: "tr-hidden", ToolName: "web_search", CapsuleMode: "hidden", Succeeded: true},
			},
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})

	shotsDir := os.Getenv("FAIRY_WEBSEARCH_NOCITE_SHOTS")

	for _, tc := range []struct {
		name  string
		dark  bool
		theme *ui.Theme
		shot  string
	}{
		{name: "light", dark: false, theme: buildMacLightTheme(ui.Preferences{}), shot: "chat-nocite-light.png"},
		{name: "dark", dark: true, theme: buildMacDarkTheme(ui.Preferences{}), shot: "chat-nocite-dark.png"},
	} {
		openedURLs = nil
		toastTitles = nil
		uiCtx.SetTheme(tc.theme)
		tt.SetDark(tc.dark)
		tt.Advance(150 * time.Millisecond)

		saveVisualShotIfRequested(t, shotsDir, tc.shot, tt.Image())

		// 1. Legacy stored Citations MUST NOT render bottom website pills or source list container.
		for _, forbidden := range []string{"[1] hk01.com", "[2] go.dev", "hk01.com", "go.dev"} {
			if tt.HasText(forbidden) {
				t.Fatalf("[%s] unexpected legacy citation pill text %q rendered, texts=%v", tc.name, forbidden, tt.Texts())
			}
		}
		var citeBarCount, assistantBubbleCount int
		for _, ai := range tt.AccessAll() {
			if ai.Name == "来源引用列表" {
				citeBarCount++
			}
			if ai.Name == "助手消息气泡" && ai.Bounds.W > 0 && ai.Bounds.H > 0 {
				assistantBubbleCount++
			}
		}
		if citeBarCount != 0 {
			t.Fatalf("[%s] expected zero 来源引用列表 nodes, got %d", tc.name, citeBarCount)
		}

		// 2. Empty assistant messages with only Citations or hidden traces must NOT render ghost bubbles
		// or orphaned time dividers (P2-2).
		if assistantBubbleCount != 1 {
			t.Fatalf("[%s] expected exactly 1 assistant bubble (no ghost bubble for empty rows), got %d", tc.name, assistantBubbleCount)
		}
		for _, orphanTime := range []time.Time{now.Add(20 * time.Minute), now.Add(40 * time.Minute)} {
			if label := formatTimeSeparator(orphanTime); tt.HasText(label) {
				t.Fatalf("[%s] P2-2: expected zero orphaned time divider %q for skipped empty assistant row, texts=%v", tc.name, label, tt.Texts())
			}
		}

		// 3. Plain [1] stays non-clickable prose; regular underlined Markdown link still opens externally;
		// unsafe javascript: link is still blocked with warning toast.
		if !tt.HasText("核心功能已更新[1]") {
			t.Fatalf("[%s] expected plain [1] preserved in body text, texts=%v", tc.name, tt.Texts())
		}
		if proseRect, ok := tt.Find("核心功能已更新[1]"); ok {
			tt.ClickAt(ui.Point{X: proseRect.X + proseRect.W/2, Y: proseRect.Y + proseRect.H/2})
			tt.Frame()
		}
		if len(openedURLs) != 0 {
			t.Fatalf("[%s] clicking plain [1] prose MUST NOT open any citation link, got %v", tc.name, openedURLs)
		}
		linkRect, ok := tt.Find("官方文档")
		if !ok {
			t.Fatalf("[%s] missing regular markdown link 官方文档, texts=%v", tc.name, tt.Texts())
		}
		tt.ClickAt(ui.Point{X: linkRect.X + 16, Y: linkRect.Y + linkRect.H/2})
		tt.Frame()
		if len(openedURLs) != 1 || openedURLs[0] != "https://go.dev/doc" {
			t.Fatalf("[%s] expected regular markdown link opened https://go.dev/doc, got %v", tc.name, openedURLs)
		}
		unsafeRect, ok := tt.Find("危险链接")
		if !ok {
			t.Fatalf("[%s] missing unsafe markdown link 危险链接, texts=%v", tc.name, tt.Texts())
		}
		tt.ClickAt(ui.Point{X: unsafeRect.X + 16, Y: unsafeRect.Y + unsafeRect.H/2})
		tt.Frame()
		if len(openedURLs) != 1 {
			t.Fatalf("[%s] unsafe javascript: link MUST NOT open externally, opened=%v", tc.name, openedURLs)
		}
		if len(toastTitles) == 0 || toastTitles[len(toastTitles)-1] != "无法打开链接" {
			t.Fatalf("[%s] expected warning toast for unsafe link, got %v", tc.name, toastTitles)
		}
	}

	assertV24AZeroReactiveDiag(t, tt, "WebSearchCitationsRemoved")
}

func TestHeadlessV24A_HugeMessageModal_OnLinkGuard(t *testing.T) {
	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	var openedURLs []string
	sh.OpenExternalURL = func(raw string) error {
		openedURLs = append(openedURLs, raw)
		return nil
	}
	var toastTitles []string
	sh.App.OnToast = func(title, body, kind string) {
		toastTitles = append(toastTitles, title)
	}

	sh.HugeMsgModal.Show("完整消息", strings.Join([]string{
		"[安全文档链接](https://go.dev/doc)",
		"[恶意JS链接](javascript:alert(1))",
		"[本地文件链接](file:///etc/passwd)",
		"[Data协议链接](data:text/html,hi)",
		"[VBScript链接](vbscript:msgbox(1))",
		"[邮件链接](mailto:test@example.com)",
		"[带凭证链接](https://user:pass@evil.test/x)",
	}, "\n\n"))

	tt := ui.NewTester(func() { renderRootView(sh) }, 1280, 820)
	tt.Advance(100 * time.Millisecond)

	// 1. Valid https link opens via sh.OpenExternalURL.
	safeRect, ok := tt.Find("安全文档链接")
	if !ok {
		t.Fatalf("missing 安全文档链接 in huge message modal, texts=%v", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: safeRect.X + 16, Y: safeRect.Y + safeRect.H/2})
	tt.Frame()
	if len(openedURLs) != 1 || openedURLs[0] != "https://go.dev/doc" {
		t.Fatalf("expected valid https link opened from huge message modal, got %v", openedURLs)
	}

	// 2. All unsafe / non-http(s) / userinfo links are blocked with warning toast.
	for _, label := range []string{"恶意JS链接", "本地文件链接", "Data协议链接", "VBScript链接", "邮件链接", "带凭证链接"} {
		beforeToasts := len(toastTitles)
		rect, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing unsafe link %q in huge message modal, texts=%v", label, tt.Texts())
		}
		tt.ClickAt(ui.Point{X: rect.X + 16, Y: rect.Y + rect.H/2})
		tt.Frame()
		if len(openedURLs) != 1 {
			t.Fatalf("P2-3: unsafe link %q MUST NOT open externally, opened=%v", label, openedURLs)
		}
		if len(toastTitles) != beforeToasts+1 || toastTitles[len(toastTitles)-1] != "无法打开链接" {
			t.Fatalf("P2-3: expected 无法打开链接 warning toast for %q, toasts=%v", label, toastTitles)
		}
	}

	assertV24AZeroReactiveDiag(t, tt, "HugeMessageModalOnLinkGuard")
}

func TestHeadlessV24A_ApprovalsRememberForTurnVerbalEditAndWriteReceipts(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	var mu sync.Mutex
	var gotApproveScope string
	var approveCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/approvals/ap-l2/approve" {
			var req protocol.ApproveToolApprovalRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			gotApproveScope = req.RememberForTurnScope
			mu.Unlock()
			approveCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ApprovalDecisionResponse{
				Approval: protocol.ToolApprovalDTO{
					ID:                   "ap-l2",
					BotID:                "bot-1",
					MessageID:            "m-ap",
					ToolName:             "calendar_create_event",
					HumanTitle:          "创建团队例会",
					RiskLevel:            protocol.ToolApprovalRiskWrite,
					Status:               protocol.ToolApprovalSucceeded,
					ResultSummary:        "已创建团队例会",
				},
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	sh.App.Client = model.NewClient(srv.URL, "dev-ap-ui", sh.App.Secrets, nil)
	_ = sh.App.Client.SetTokens("tok-ap-ui", time.Now().Add(time.Hour), "ref-ap-ui")

	sh.App.Messages.Set([]protocol.MessageDTO{
		{
			ID:        "m-ap",
			BotID:     "bot-1",
			Seq:       1,
			Role:      protocol.MessageRoleAssistant,
			Content:   "我为你准备了以下操作，请确认：",
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now,
			ToolTraces: []protocol.ToolTraceDTO{
				{
					CallID:      "tr-hidden",
					ToolName:    "web_search",
					Summary:     "不应显示的只读查询",
					Succeeded:   true,
					CapsuleMode: "hidden",
				},
				{
					CallID:       "tr-receipt",
					ToolName:     "file_edit",
					Summary:      "已更新 config.yaml",
					Succeeded:    true,
					CapsuleMode:  "receipt",
					LinesAdded:   4,
					LinesRemoved: 1,
					DiffPreview:  "-port: 8080\n+port: 9090",
				},
			},
			Approvals: []protocol.ToolApprovalDTO{
				{
					ID:                   "ap-l2",
					BotID:                "bot-1",
					MessageID:            "m-ap",
					ToolName:             "calendar_create_event",
					HumanTitle:          "创建团队例会",
					RiskLevel:            protocol.ToolApprovalRiskWrite,
					AllowRememberForTurn: true,
					Status:               protocol.ToolApprovalPending,
					CreatedAt:            now,
					ExpiresAt:            now.Add(10 * time.Minute),
				},
				{
					ID:                   "ap-l3",
					BotID:                "bot-1",
					MessageID:            "m-ap",
					ToolName:             "shell_exec",
					HumanTitle:          "删除旧构建目录",
					RiskLevel:            protocol.ToolApprovalRiskDestructive,
					AllowRememberForTurn: false,
					Status:               protocol.ToolApprovalPending,
					CreatedAt:            now,
					ExpiresAt:            now.Add(10 * time.Minute),
				},
				{
					ID:           "ap-superseded",
					BotID:        "bot-1",
					MessageID:    "m-ap",
					ToolName:     "gmail_send_message",
					HumanTitle:  "发送旧版周报",
					RiskLevel:    protocol.ToolApprovalRiskWrite,
					Status:       protocol.ToolApprovalCanceled,
					CancelReason: "superseded_by_verbal_edit",
					CreatedAt:    now,
					ExpiresAt:    now.Add(10 * time.Minute),
				},
			},
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 1200)
	tt.Advance(100 * time.Millisecond)

	// 1. Read-only trace MUST NOT render; Write receipt renders compact row & expands Diff on click
	if tt.HasText("不应显示的只读查询") {
		t.Fatalf("read-only hidden trace MUST NOT render in timeline")
	}
	if !tt.HasText("已更新 config.yaml") || !tt.HasText("+4 / -1 行") {
		t.Fatalf("expected compact write receipt row, texts=%v", tt.Texts())
	}
	if err := tt.Click("查看详情"); err != nil {
		t.Fatalf("click write receipt to expand: %v", err)
	}
	tt.Frame()
	if !tt.HasText("+port: 9090") {
		t.Fatalf("expected expanded diff preview after clicking write receipt, texts=%v", tt.Texts())
	}

	// 2. Superseded-by-verbal-edit canceled card renders dedicated V2.4-A status copy
	if !tt.HasText("已取消 · 已按新要求重新发起") {
		t.Fatalf("expected verbal-edit superseded label, texts=%v", tt.Texts())
	}

	// 3. Composer placeholder gently hints verbal approval/cancel/edit and stays unlocked
	foundVerbalComposer := false
	for _, ai := range tt.AccessAll() {
		if ai.Focusable && !ai.Disabled && strings.Contains(ai.Name, "可直接回复确认、取消或修改要求") {
			foundVerbalComposer = true
			break
		}
	}
	if !foundVerbalComposer {
		t.Fatalf("expected unlocked composer with verbal approval hint placeholder")
	}

	// 4. Exactly ONE "本轮同类不再询问" checkbox (shown on L2, forbidden on L3 destructive)
	var remCheckboxes []ui.AccessInfo
	for _, ai := range tt.AccessAll() {
		if strings.Contains(ai.Name, "本轮同类不再询问") {
			remCheckboxes = append(remCheckboxes, ai)
		}
	}
	if len(remCheckboxes) != 1 {
		t.Fatalf("expected exactly 1 本轮同类不再询问 checkbox (L2 only, never L3), got %d", len(remCheckboxes))
	}
	// Toggle checkbox ON and click "允许" on L2 card
	if err := tt.Click("本轮同类不再询问"); err != nil {
		t.Fatalf("click 本轮同类不再询问: %v", err)
	}
	tt.Frame()
	if err := tt.Click("允许"); err != nil {
		t.Fatalf("click 允许: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(30 * time.Millisecond)
		if approveCalls.Load() == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	scope := gotApproveScope
	mu.Unlock()
	if approveCalls.Load() != 1 || scope != "same_tool" {
		t.Fatalf("expected approve with remember_for_turn_scope=same_tool, calls=%d scope=%q", approveCalls.Load(), scope)
	}

	assertV24AZeroReactiveDiag(t, tt, "ApprovalsRememberAndReceipts")
}

func TestHeadlessV24A_AdminWebSearchConfigExaSummaryModalAndTestSearch(t *testing.T) {
	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "admin-1", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)
	sh.App.AdminWebSearchConfig.Set(&protocol.WebSearchConfigDTO{
		Enabled:        false,
		Provider:       protocol.WebSearchProviderExa,
		HasAPIKey:      true,
		APIKeyMasked:   "exa-****99",
		TimeoutSeconds: 15,
		SearchType:     protocol.ExaSearchTypeAuto,
		ContentMode:    protocol.ExaContentModeHighlights,
		NumResults:     5,
		MaxCharacters:  2000,
		MaxAgeHours:    -1,
	})

	var mu sync.Mutex
	var savedReq *protocol.UpdateWebSearchConfigRequest
	var testedReq *protocol.TestWebSearchRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings/web-search":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.WebSearchConfigDTO{
				Enabled:        false,
				Provider:       protocol.WebSearchProviderExa,
				HasAPIKey:      true,
				APIKeyMasked:   "exa-****99",
				TimeoutSeconds: 15,
				SearchType:     protocol.ExaSearchTypeAuto,
				ContentMode:    protocol.ExaContentModeHighlights,
				NumResults:     5,
				MaxCharacters:  2000,
				MaxAgeHours:    -1,
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/settings/web-search/test":
			var req protocol.TestWebSearchRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			testedReq = &req
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestWebSearchResponse{
				OK:        true,
				Provider:  string(protocol.WebSearchProviderExa),
				LatencyMs: 142,
				Count:     1,
			}))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/settings/web-search":
			var req protocol.UpdateWebSearchConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			savedReq = &req
			mu.Unlock()
			maxAge := -1
			if req.MaxAgeHours != nil {
				maxAge = *req.MaxAgeHours
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.WebSearchConfigDTO{
				Enabled:        req.Enabled,
				Provider:       protocol.WebSearchProviderExa,
				BaseURL:        req.BaseURL,
				HasAPIKey:      !req.ClearAPIKey,
				APIKeyMasked:   "exa-****99",
				TimeoutSeconds: req.TimeoutSeconds,
				SearchType:     req.SearchType,
				ContentMode:    req.ContentMode,
				NumResults:     req.NumResults,
				MaxCharacters:  req.MaxCharacters,
				MaxAgeHours:    maxAge,
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sh.App.Client = model.NewClient(srv.URL, "dev-admin-ws", sh.App.Secrets, nil)
	_ = sh.App.Client.SetTokens("tok-admin-ws", time.Now().Add(time.Hour), "ref-admin-ws")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 1200)
	tt.Advance(100 * time.Millisecond)

	// Initial state: single-instance collapsed Exa summary row (no header statusPill, no legacy subtitles)
	for _, want := range []string{"联网搜索", "Exa", "auto · highlights · 5 条", "编辑"} {
		if !tt.HasText(want) {
			t.Fatalf("expected admin web search summary text %q, texts=%v", want, tt.Texts())
		}
	}
	for _, banned := range []string{"已停用", "未配置联网搜索", "当前密钥：exa-****99", "测试查询词"} {
		if tt.HasText(banned) {
			t.Fatalf("unexpected decluttered text %q still visible, texts=%v", banned, tt.Texts())
		}
	}

	// Direct summary switch toggles enabled via PUT immediately without opening modal
	if err := tt.Click("启用联网搜索"); err != nil {
		t.Fatalf("click 启用联网搜索 switch: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(30 * time.Millisecond)
		mu.Lock()
		got := savedReq
		mu.Unlock()
		if got != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if savedReq == nil || !savedReq.Enabled || savedReq.Provider != protocol.WebSearchProviderExa || savedReq.APIKey != "" {
		mu.Unlock()
		t.Fatalf("expected direct switch PUT with Enabled=true, Provider=exa, empty APIKey, got %+v", savedReq)
	}
	mu.Unlock()

	// Open unified 480px modal and click "测试搜索"
	if err := tt.Click("编辑联网搜索"); err != nil {
		t.Fatalf("click 编辑联网搜索: %v", err)
	}
	tt.Advance(60 * time.Millisecond)
	if !tt.HasText("编辑联网搜索") || !tt.HasText("测试搜索") {
		t.Fatalf("expected Exa edit modal open, texts=%v", tt.Texts())
	}
	if err := tt.Click("测试搜索"); err != nil {
		t.Fatalf("click 测试搜索: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(30 * time.Millisecond)
		if tt.HasText("✓ 连接正常（142 ms）") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("✓ 连接正常（142 ms）") {
		t.Fatalf("expected inline test search success message, texts=%v", tt.Texts())
	}
	mu.Lock()
	if testedReq == nil || testedReq.SearchType != protocol.ExaSearchTypeAuto {
		mu.Unlock()
		t.Fatalf("expected test request sent for Exa auto mode, got %+v", testedReq)
	}
	mu.Unlock()

	assertV24AZeroReactiveDiag(t, tt, "AdminWebSearchConfig")
}

func TestHeadlessV24A_P1_3_ScheduledApprovalHidesRememberShowsHint(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	sh.App.Messages.Set([]protocol.MessageDTO{
		{
			ID:        "m-sched-ap",
			BotID:     "bot-1",
			Seq:       1,
			Role:      protocol.MessageRoleAssistant,
			Content:   "定时任务需要你确认发送邮件：",
			Status:    protocol.MessageStatusAwaitingApproval,
			CreatedAt: now,
			Approvals: []protocol.ToolApprovalDTO{
				{
					ID:                   "ap-sched-l2",
					BotID:                "bot-1",
					MessageID:            "m-sched-ap",
					Source:               protocol.ToolApprovalSourceScheduled,
					ToolName:             "gmail_send_message",
					HumanTitle:           "发送每日晨报",
					RiskLevel:            protocol.ToolApprovalRiskWrite,
					AllowRememberForTurn: true, // even if true, UI must hide remember checkbox for scheduled!
					Status:               protocol.ToolApprovalPending,
					CreatedAt:            now,
					ExpiresAt:            now.Add(2 * time.Hour),
				},
			},
		},
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)
	tt.Advance(100 * time.Millisecond)

	if tt.HasText("本轮同类不再询问") {
		t.Fatalf("P1-3: scheduled L2 card MUST NOT show 本轮同类不再询问 checkbox")
	}
	if !tt.HasText("来自定时提醒 · 2 小时内有效") {
		t.Fatalf("P1-3: scheduled L2 card MUST display 来自定时提醒 · 2 小时内有效, texts=%v", tt.Texts())
	}
	assertV24AZeroReactiveDiag(t, tt, "P1_3_ScheduledApproval")
}

func TestHeadlessV24A_P1_6_EmptyFailedAssistantRendersZeroGhostBubble(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	parentID := "u-p16"
	sh.App.RetryableMsgIDs.Set(map[string]bool{parentID: true})
	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: parentID, BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "请帮我查一下", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{ID: "a-empty-fail", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant, ParentUserMessageID: &parentID, Content: "", Status: protocol.MessageStatusFailed, CreatedAt: now.Add(time.Second)},
	})

	tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)
	tt.Advance(100 * time.Millisecond)

	for _, ai := range tt.AccessAll() {
		if ai.Name == "助手消息气泡" {
			t.Fatalf("P1-6: empty failed assistant message MUST NOT render 助手消息气泡")
		}
	}
	if tt.HasText("生成失败") {
		t.Fatalf("P1-6: empty failed assistant message MUST NOT render 生成失败 badge")
	}
	if !tt.HasText("重试") {
		t.Fatalf("P1-6: expected Retry button visible on parent user message, texts=%v", tt.Texts())
	}
	assertV24AZeroReactiveDiag(t, tt, "P1_6_EmptyFailedAssistant")
}

func TestHeadlessV24A_P2_1_DarkModeGraphiteShimmerAndP2_7_ToolSearchLabel(t *testing.T) {
	// P2-7: Verify callTypeLabel maps CallTypeToolSearch -> "工具检索".
	if got := callTypeLabel(protocol.CallTypeToolSearch); got != "工具检索" {
		t.Fatalf("P2-7: callTypeLabel(CallTypeToolSearch) = %q, want 工具检索", got)
	}

	// P2-1: Verify dark mode graphite shimmer badge uses high-contrast bubble colors and 0 reactive diagnostics.
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-g", UserID: "u1", Name: "GraphiteBot", AvatarColor: "graphite", AvatarIcon: "spark", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-g")

	doneCh := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/runs/run-g1/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			b, _ := json.Marshal(protocol.SSEEnvelope{Event: protocol.SSEEventStatus, Data: protocol.SSEStatusPayload{Text: "正在查询天气"}})
			_, _ = fmt.Fprintf(w, "event: status\ndata: %s\n\n", string(b))
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-doneCh:
			case <-r.Context().Done():
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer func() {
		close(doneCh)
		srv.Close()
	}()
	sh.App.Client = model.NewClient(srv.URL, "dev-p21", sh.App.Secrets, nil)
	_ = sh.App.Client.SetTokens("tok-p21", time.Now().Add(time.Hour), "ref-p21")

	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "u-g1", BotID: "bot-g", Seq: 1, Role: protocol.MessageRoleUser, Content: "查天气", Status: protocol.MessageStatusCompleted, CreatedAt: now},
		{ID: "a-g1", BotID: "bot-g", Seq: 2, Role: protocol.MessageRoleAssistant, Content: "", Status: protocol.MessageStatusStreaming, CreatedAt: now.Add(time.Second)},
	})

	preset := lookupBotColorPreset("graphite")
	if preset.DarkBubbleHex == preset.DarkBubbleFg || preset.DarkBubbleHex == "#E5E5EA" {
		t.Fatalf("P2-1: expected high-contrast dark bubble palette for graphite, got %+v", preset)
	}

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	sh.App.AttachRunStream("bot-g", "run-g1", "u-g1", "a-g1")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(30 * time.Millisecond)
		if tt.HasText("正在查询天气") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("正在查询天气") {
		t.Fatalf("P2-1: expected dark-mode graphite shimmer status visible, texts=%v", tt.Texts())
	}
	assertV24AZeroReactiveDiag(t, tt, "P2_1_DarkModeGraphiteShimmer")
}
