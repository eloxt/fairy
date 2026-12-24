package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func absF(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

type fakeStandaloneWin struct {
	mu        sync.Mutex
	opts      mygo.WindowOptions
	onClosed  func()
	title     string
	showCalls int
	focusCalls int
	destroyed bool
}

func (f *fakeStandaloneWin) Show() {
	f.mu.Lock()
	f.showCalls++
	f.mu.Unlock()
}

func (f *fakeStandaloneWin) Focus() {
	f.mu.Lock()
	f.focusCalls++
	f.mu.Unlock()
}

func (f *fakeStandaloneWin) Close() {
	f.mu.Lock()
	if f.destroyed {
		f.mu.Unlock()
		return
	}
	f.destroyed = true
	cb := f.onClosed
	f.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (f *fakeStandaloneWin) IsDestroyed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.destroyed
}

func (f *fakeStandaloneWin) SetTitle(title string) {
	f.mu.Lock()
	f.title = title
	f.mu.Unlock()
}

func TestHeadlessV45_PinnedGridSectionsCompactRailAndContextMenu(t *testing.T) {
	now := time.Now().UTC()
	var mu sync.Mutex
	var organizeCalls []protocol.OrganizeBotRequest
	var markReadCalls atomic.Int32
	var deleteSecCalls atomic.Int32

	secWork := "sec-work"
	botsMap := map[string]protocol.BotDTO{
		"bot-fairy": {ID: "bot-fairy", UserID: "u1", Name: "Fairy", AvatarIcon: "sparkles", AvatarColor: "ink", IsDefault: true, IsPinned: true, PinnedOrder: 10, LastMessagePreview: "置顶不应显示摘要", CreatedAt: now, UpdatedAt: now},
		"bot-code":  {ID: "bot-code", UserID: "u1", Name: "研发助手", AvatarIcon: "terminal", AvatarColor: "sky", IsPinned: true, PinnedOrder: 20, SectionID: &secWork, LastMessagePreview: "置顶2摘要", CreatedAt: now, UpdatedAt: now},
		"bot-write": {ID: "bot-write", UserID: "u1", Name: "写作助手", AvatarIcon: "pen", AvatarColor: "violet", IsPinned: true, PinnedOrder: 30, LastMessagePreview: "置顶3摘要", CreatedAt: now, UpdatedAt: now},
		"bot-sec":   {ID: "bot-sec", UserID: "u1", Name: "架构师", AvatarIcon: "compass", AvatarColor: "emerald", IsPinned: false, SectionID: &secWork, SortOrder: 10, UnreadCount: 2, LastMessagePreview: "分组内摘要", CreatedAt: now, UpdatedAt: now},
		"bot-free":  {ID: "bot-free", UserID: "u1", Name: "随手记", AvatarIcon: "book", AvatarColor: "amber", IsPinned: false, SortOrder: 20, UnreadCount: 0, LastMessagePreview: "未分组摘要", CreatedAt: now, UpdatedAt: now},
	}
	sections := []protocol.BotSectionDTO{
		{ID: secWork, UserID: "u1", Name: "工作", SortOrder: 10, CreatedAt: now, UpdatedAt: now},
	}

	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/bots/") && strings.HasSuffix(r.URL.Path, "/organize"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/bots/"), "/organize")
			var req protocol.OrganizeBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			organizeCalls = append(organizeCalls, req)
			b := botsMap[id]
			if req.IsPinned != nil {
				b.IsPinned = *req.IsPinned
			}
			if req.SectionID != nil {
				s := *req.SectionID
				b.SectionID = &s
			} else if req.ClearSection != nil && *req.ClearSection {
				b.SectionID = nil
			}
			botsMap[id] = b
			list := make([]protocol.BotDTO, 0, len(botsMap))
			for _, item := range botsMap {
				list = append(list, item)
			}
			mu.Unlock()
			writeJSON(w, http.StatusOK, protocol.OK(protocol.OrganizeBotResponse{Bot: b, Bots: list}))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/read"):
			markReadCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/bot-sections/"):
			deleteSecCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v45_sidebar.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v45-ui", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	var openedStandalone []string
	sh.StandaloneWindows.Factory = func(opts mygo.WindowOptions, onClosed func()) StandaloneWindowHandle {
		openedStandalone = append(openedStandalone, opts.Title)
		return &fakeStandaloneWin{opts: opts, onClosed: onClosed, title: opts.Title}
	}

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBotSections(sections)
	app.SetBots([]protocol.BotDTO{botsMap["bot-fairy"], botsMap["bot-code"], botsMap["bot-write"], botsMap["bot-sec"], botsMap["bot-free"]})
	app.SetSelectedBotID("bot-fairy")
	app.SidebarWidth.Set(240)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Pinned grid: 3 pinned bots at 240px (>=224px) -> 3 columns on the same row, NO "置顶" title, NO preview text!
	for _, txt := range tt.Texts() {
		if txt == "置顶" || txt == "未分组" {
			t.Fatalf("V4.5 sidebar must NOT show redundant 置顶 or 未分组 section titles, texts=%v", tt.Texts())
		}
	}
	if tt.HasText("置顶不应显示摘要") || tt.HasText("置顶2摘要") {
		t.Fatalf("V4.5 pinned cards must NOT show message preview text, texts=%v", tt.Texts())
	}
	r1, ok1 := tt.Find("Fairy")
	r2, ok2 := tt.Find("研发助手")
	r3, ok3 := tt.Find("写作助手")
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("expected all 3 pinned bot cards visible")
	}
	if absF(r1.Y-r2.Y) > 2 || absF(r2.Y-r3.Y) > 2 {
		t.Fatalf("expected 3 pinned bots on single 3-column row at 240px width, got Ys=%.1f, %.1f, %.1f", r1.Y, r2.Y, r3.Y)
	}

	// Narrowing sidebar to 200px (<224px) switches pinned grid to 2 columns (3rd card wraps to next row).
	app.SidebarWidth.Set(200)
	tt.Frame()
	r1n, _ := tt.Find("Fairy")
	r3n, _ := tt.Find("写作助手")
	if r3n.Y <= r1n.Y+20 {
		t.Fatalf("expected 2-column wrap when sidebar width 200 < 224px, got r1.Y=%.1f r3.Y=%.1f", r1n.Y, r3n.Y)
	}
	app.SidebarWidth.Set(240)
	tt.Frame()

	// 2. Section collapse/expand & flattened search through collapsed section!
	if !tt.HasText("工作") || !tt.HasText("架构师") {
		t.Fatalf("expected expanded section 工作 and member 架构师")
	}
	if err := tt.Click("分组 工作"); err != nil {
		t.Fatalf("click section header to collapse: %v", err)
	}
	tt.Frame()
	if !app.IsSectionCollapsed(secWork) {
		t.Fatalf("expected section 工作 collapsed after click")
	}
	if tt.HasText("架构师") {
		t.Fatalf("collapsed section member 架构师 should be hidden")
	}
	// Search query flattens collapsed sections and reveals 架构师!
	sh.SidebarSearchOpen.Set(true)
	app.BotSearchQuery.Set("架构")
	tt.Frame()
	if !tt.HasText("架构师") {
		t.Fatalf("sidebar search must flatten collapsed sections and reveal 架构师")
	}
	sh.SidebarSearchOpen.Set(false)
	app.BotSearchQuery.Set("")
	tt.Frame()
	// Re-expand section 工作.
	if err := tt.Click("分组 工作"); err != nil {
		t.Fatalf("click section header to expand: %v", err)
	}
	tt.Frame()

	// 3. Unified 5-item Bot Context Menu:
	//    - Right-clicking 架构师 (unread=2, non-default) must NOT switch SelectedBotID away from bot-fairy!
	if err := tt.RightClick("架构师"); err != nil {
		t.Fatalf("RightClick 架构师: %v", err)
	}
	tt.Frame()
	if app.SelectedBotID.Peek() != "bot-fairy" {
		t.Fatalf("right-click on sidebar bot must NOT switch SelectedBotID, got %s", app.SelectedBotID.Peek())
	}
	menu := tt.SystemMenu()
	if menu == nil {
		t.Fatalf("expected native context menu for 架构师")
	}
	var topLabels []string
	var markReadDisabled bool
	for _, item := range menu.Items {
		if item.Label == "" {
			continue
		}
		topLabels = append(topLabels, item.Label)
		if item.Label == "标记为已读" {
			markReadDisabled = !item.Enabled
		}
	}
	wantLabels := []string{"置顶", "标记为已读", "移动到分组", "在新窗口打开", "删除"}
	if strings.Join(topLabels, "|") != strings.Join(wantLabels, "|") {
		t.Fatalf("expected unified 5-item bot menu %v, got %v", wantLabels, topLabels)
	}
	if markReadDisabled {
		t.Fatalf("标记为已读 must be enabled when unread=2")
	}
	if err := tt.ChooseMenuItem("标记为已读"); err != nil {
		t.Fatalf("ChooseMenuItem 标记为已读: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && markReadCalls.Load() == 0 {
		time.Sleep(15 * time.Millisecond)
		tt.Frame()
	}
	if markReadCalls.Load() != 1 || app.SelectedBotID.Peek() != "bot-fairy" {
		t.Fatalf("expected MarkBotRead without switching SelectedBotID, calls=%d sel=%s", markReadCalls.Load(), app.SelectedBotID.Peek())
	}

	// Default Fairy hides 删除 and shows 取消置顶 + disabled 标记为已读 (unread==0).
	if err := tt.RightClick("Fairy"); err != nil {
		t.Fatalf("RightClick Fairy: %v", err)
	}
	tt.Frame()
	fairyMenu := tt.SystemMenu()
	if fairyMenu == nil {
		t.Fatalf("expected native context menu for Fairy")
	}
	var fairyLabels []string
	var fairyMarkDisabled bool
	for _, item := range fairyMenu.Items {
		if item.Label == "" {
			continue
		}
		fairyLabels = append(fairyLabels, item.Label)
		if item.Label == "标记为已读" {
			fairyMarkDisabled = !item.Enabled
		}
	}
	wantFairy := []string{"取消置顶", "标记为已读", "移动到分组", "在新窗口打开"}
	if strings.Join(fairyLabels, "|") != strings.Join(wantFairy, "|") {
		t.Fatalf("default Fairy must hide 删除 and show %v, got %v", wantFairy, fairyLabels)
	}
	if !fairyMarkDisabled {
		t.Fatalf("标记为已读 must be disabled when unread==0")
	}
	if err := tt.ChooseMenuItem("在新窗口打开"); err != nil {
		t.Fatalf("ChooseMenuItem 在新窗口打开: %v", err)
	}
	tt.Frame()
	if len(openedStandalone) != 1 || openedStandalone[0] != "Fairy" {
		t.Fatalf("expected standalone window opened for Fairy, got %v", openedStandalone)
	}

	// 4. Section Header 2-item context menu -> Delete Section shows non-destructive notice!
	if err := tt.RightClick("分组 工作"); err != nil {
		t.Fatalf("RightClick 分组 工作: %v", err)
	}
	tt.Frame()
	if err := tt.ChooseMenuItem("删除分组"); err != nil {
		t.Fatalf("ChooseMenuItem 删除分组: %v", err)
	}
	tt.Frame()
	if !sh.DeleteSectionConfirmOpen.Peek() || !tt.HasText("不会删除其中的助手") {
		t.Fatalf("expected non-destructive delete section warning dialog, texts=%v", tt.Texts())
	}
	sh.DeleteSectionConfirmOpen.Set(false)
	tt.Frame()

	// 5. 88px compact icon-only rail hides section text & supports identical Bot context menu!
	_ = app.SetSidebarCompact(true)
	tt.Advance(300 * time.Millisecond)
	if tt.HasText("工作") || tt.HasText("分组内摘要") {
		t.Fatalf("88px compact rail must hide section headers and message previews")
	}
	if err := tt.RightClick("随手记"); err != nil {
		t.Fatalf("RightClick compact rail bot 随手记: %v", err)
	}
	tt.Frame()
	if tt.SystemMenu() == nil {
		t.Fatalf("expected unified native context menu in 88px compact rail")
	}

	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV45_SidebarDragAndDrop(t *testing.T) {
	now := time.Now().UTC()
	var mu sync.Mutex
	var lastOrgBotID string
	var lastOrgReq protocol.OrganizeBotRequest
	var orgCount atomic.Int32

	secWork := "sec-work"
	botsMap := map[string]protocol.BotDTO{
		"bot-fairy": {ID: "bot-fairy", UserID: "u1", Name: "Fairy", AvatarIcon: "sparkles", AvatarColor: "ink", IsDefault: true, IsPinned: false, SortOrder: 10, CreatedAt: now, UpdatedAt: now},
		"bot-sec":   {ID: "bot-sec", UserID: "u1", Name: "架构师", AvatarIcon: "compass", AvatarColor: "emerald", IsPinned: false, SectionID: &secWork, SortOrder: 10, CreatedAt: now, UpdatedAt: now},
		"bot-free":  {ID: "bot-free", UserID: "u1", Name: "随手记", AvatarIcon: "book", AvatarColor: "amber", IsPinned: false, SortOrder: 20, CreatedAt: now, UpdatedAt: now},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/bots/") && strings.HasSuffix(r.URL.Path, "/organize") {
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/bots/"), "/organize")
			var req protocol.OrganizeBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastOrgBotID = id
			lastOrgReq = req
			b := botsMap[id]
			if req.IsPinned != nil {
				b.IsPinned = *req.IsPinned
			}
			if req.SectionID != nil {
				s := *req.SectionID
				b.SectionID = &s
			} else if req.ClearSection != nil && *req.ClearSection {
				b.SectionID = nil
			}
			botsMap[id] = b
			list := []protocol.BotDTO{botsMap["bot-fairy"], botsMap["bot-sec"], botsMap["bot-free"]}
			mu.Unlock()
			orgCount.Add(1)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.OrganizeBotResponse{Bot: b, Bots: list}))
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, _ := model.OpenLocalStore(filepath.Join(t.TempDir(), "v45_dnd.db"))
	t.Cleanup(func() { _ = st.Close() })
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v45-dnd", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBotSections([]protocol.BotSectionDTO{{ID: secWork, UserID: "u1", Name: "工作", SortOrder: 10, CreatedAt: now, UpdatedAt: now}})
	app.SetBots([]protocol.BotDTO{botsMap["bot-fairy"], botsMap["bot-sec"], botsMap["bot-free"]})
	app.SetSelectedBotID("bot-fairy")
	_ = app.SetSectionCollapsed(secWork, true)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. 0 pinned bots initially: empty-pin dropzone must be hidden before drag starts.
	if tt.HasText("拖到此处置顶") {
		t.Fatalf("empty-pin dropzone must stay hidden when not dragging")
	}

	freeRect, ok := tt.Find("随手记")
	if !ok {
		t.Fatalf("expected bot row 随手记")
	}
	secHdrRect, ok := tt.Find("分组 工作")
	if !ok {
		t.Fatalf("expected collapsed section header 分组 工作")
	}

	startPt := ui.Point{X: freeRect.X + 20, Y: freeRect.Y + freeRect.H/2}

	// 2. 5px deadzone: moving 3px does NOT start drag.
	tt.PressButton(startPt, 0, 1)
	tt.MoveTo(ui.Point{X: startPt.X + 3, Y: startPt.Y})
	tt.Frame()
	if tt.HasText("拖到此处置顶") {
		t.Fatalf("3px move must remain inside 5px drag deadzone")
	}

	// 3. Moving >5px activates drag -> reveals 58px dashed empty-pin dropzone & hovering collapsed section for 450ms auto-expands it!
	secHoverPt := ui.Point{X: secHdrRect.X + 30, Y: secHdrRect.Y + secHdrRect.H/2}
	tt.MoveTo(secHoverPt)
	tt.Frame()
	if !tt.HasText("拖到此处置顶") {
		t.Fatalf("expected 58px empty-pin dropzone visible when dragging with 0 pinned bots, texts=%v", tt.Texts())
	}
	tt.Advance(500 * time.Millisecond)
	if app.IsSectionCollapsed(secWork) {
		t.Fatalf("expected hovering collapsed section for 450ms during drag to auto-expand it")
	}

	// 4. Escape cancels active drag with ZERO OrganizeBot calls!
	tt.Key(0, ui.KeyEscape)
	tt.ReleaseButton(secHoverPt, 0)
	tt.Frame()
	if orgCount.Load() != 0 {
		t.Fatalf("Escape cancel must not trigger OrganizeBot, got %d calls", orgCount.Load())
	}

	// 5. Drag 随手记 into the empty-pin dropzone -> triggers OrganizeBot with IsPinned=true!
	freeRect, _ = tt.Find("随手记")
	startPt = ui.Point{X: freeRect.X + 20, Y: freeRect.Y + freeRect.H/2}
	tt.PressButton(startPt, 0, 1)
	tt.MoveTo(ui.Point{X: startPt.X, Y: startPt.Y - 12})
	tt.Frame()
	dropPinRect, ok := tt.Find("拖到此处置顶")
	if !ok {
		t.Fatalf("expected 拖到此处置顶 dropzone during active drag")
	}
	pinTargetPt := ui.Point{X: dropPinRect.X + dropPinRect.W/2, Y: dropPinRect.Y + dropPinRect.H/2}
	tt.MoveTo(pinTargetPt)
	tt.Frame()
	tt.ReleaseButton(pinTargetPt, 0)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && orgCount.Load() == 0 {
		time.Sleep(15 * time.Millisecond)
		tt.Frame()
	}
	mu.Lock()
	gotID := lastOrgBotID
	gotReq := lastOrgReq
	mu.Unlock()
	if orgCount.Load() != 1 || gotID != "bot-free" || gotReq.IsPinned == nil || !*gotReq.IsPinned {
		t.Fatalf("expected drop on empty-pin zone to call OrganizeBot(bot-free, is_pinned=true), got calls=%d id=%q req=%+v", orgCount.Load(), gotID, gotReq)
	}
}

func TestHeadlessV45_StandaloneSingleBotWindowAndSharedState(t *testing.T) {
	now := time.Now().UTC()
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "sparkles", AvatarColor: "ink", IsDefault: true, CreatedAt: now, UpdatedAt: now},
		{ID: "bot-2", UserID: "u1", Name: "代码搭档", AvatarIcon: "terminal", AvatarColor: "sky", IsDefault: false, CreatedAt: now, UpdatedAt: now},
	})
	sh.App.SetSelectedBotID("bot-1")

	// 1. StandaloneWindowManager dedup, multi-bot concurrency, and delete auto-close.
	var created []*fakeStandaloneWin
	sh.StandaloneWindows.Factory = func(opts mygo.WindowOptions, onClosed func()) StandaloneWindowHandle {
		fw := &fakeStandaloneWin{opts: opts, onClosed: onClosed, title: opts.Title}
		created = append(created, fw)
		return fw
	}

	if !sh.StandaloneWindows.OpenOrFocus("bot-2") {
		t.Fatalf("expected first OpenOrFocus(bot-2) to create window")
	}
	if sh.StandaloneWindows.OpenOrFocus("bot-2") {
		t.Fatalf("expected second OpenOrFocus(bot-2) to deduplicate and focus existing window")
	}
	if len(created) != 1 || created[0].focusCalls < 2 {
		t.Fatalf("expected 1 window focused twice, got len=%d focus=%d", len(created), created[0].focusCalls)
	}
	if created[0].opts.Width != 760 || created[0].opts.Height != 680 || created[0].opts.MinWidth != 460 || created[0].opts.MinHeight != 440 {
		t.Fatalf("unexpected standalone window dimensions: %+v", created[0].opts)
	}
	// Concurrent second different bot window allowed.
	if !sh.StandaloneWindows.OpenOrFocus("bot-1") || len(created) != 2 {
		t.Fatalf("expected concurrent standalone window for bot-1")
	}
	// Triggering OnBotDeleted closes bot-2's standalone window while keeping bot-1 open!
	if sh.App.OnBotDeleted != nil {
		sh.App.OnBotDeleted("bot-2")
	}
	if sh.StandaloneWindows.HasOpen("bot-2") || !created[0].IsDestroyed() {
		t.Fatalf("expected bot-2 standalone window auto-closed on bot deletion")
	}
	if !sh.StandaloneWindows.HasOpen("bot-1") {
		t.Fatalf("expected bot-1 standalone window unaffected")
	}

	// 2. Render standalone single-bot view headlessly at 760x680 (<1080px):
	//    - ZERO left sidebar; per-bot messages isolated from main window's SelectedBotID ("bot-1")
	//    - Clicking floating Bot capsule opens right overlay drawer WITHOUT squeezing chat canvas
	sh.App.Messages.Set([]protocol.MessageDTO{
		{ID: "m-main", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleAssistant, Content: "主窗消息", Status: protocol.MessageStatusCompleted, CreatedAt: now},
	})
	sh.App.BotState("bot-2").Messages.Set([]protocol.MessageDTO{
		{ID: "m-sa", BotID: "bot-2", Seq: 1, Role: protocol.MessageRoleAssistant, Content: "独立窗专属消息", Status: protocol.MessageStatusCompleted, CreatedAt: now},
	})

	inspOpen := ui.NewSignal(false)
	inspTab := ui.NewSignal(InspectorTabMemory)
	searchOpen := ui.NewSignal(false)
	var syncedTitle string
	tt := ui.NewTester(func() {
		renderStandaloneBotView(sh, "bot-2", inspOpen, inspTab, searchOpen, func(title string) {
			syncedTitle = title
		})
	}, 760, 680)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 76})
	tt.Frame()

	if _, hasSidebar := tt.Find("左侧边栏"); hasSidebar {
		t.Fatalf("standalone single-bot window must NOT render left sidebar")
	}
	if !tt.HasText("独立窗专属消息") || tt.HasText("主窗消息") {
		t.Fatalf("standalone window must show only bot-2 messages without cross-talk, texts=%v", tt.Texts())
	}
	// Top floating Bot capsule respects macOS 76px traffic-light safe area (+16px margin => X >= 92).
	pillRect, ok := tt.Find("切换右侧详情")
	if !ok || pillRect.X < 90 {
		t.Fatalf("expected macOS standalone floating capsule clear of 76px traffic lights, got ok=%v rect=%+v", ok, pillRect)
	}

	// Click Bot capsule -> opens overlay drawer at 760px (<1080px), keeping chat canvas unsqueezed!
	msgBefore, _ := tt.Find("独立窗专属消息")
	if err := tt.Click("切换右侧详情"); err != nil {
		t.Fatalf("click standalone capsule: %v", err)
	}
	tt.Advance(260 * time.Millisecond)
	if !inspOpen.Peek() {
		t.Fatalf("expected standalone inspector drawer open")
	}
	if _, hasDrawer := tt.Find("右侧抽屉容器"); !hasDrawer {
		t.Fatalf("expected overlay drawer at 760px (<1080px)")
	}
	msgAfter, _ := tt.Find("独立窗专属消息")
	if absF(msgAfter.X-msgBefore.X) > 2 {
		t.Fatalf("overlay drawer at <1080px must NOT squeeze chat timeline (before X=%.1f after X=%.1f)", msgBefore.X, msgAfter.X)
	}

	// Resize >= 1080px -> switches to docked right Inspector with resizer; narrowing back < 1080px auto-collapses!
	tt.Resize(1180, 720)
	tt.Frame()
	if _, hasResizer := tt.Find("调整右侧栏宽度"); !hasResizer {
		t.Fatalf("expected docked Inspector with resizer at 1180px (>=1080px)")
	}
	tt.Resize(900, 680)
	tt.Frame()
	if inspOpen.Peek() {
		t.Fatalf("expected standalone Inspector auto-collapsed when narrowing below 1080px")
	}

	// Renaming bot-2 updates standalone window title reactively.
	sh.App.ApplyBotLocalPreview("bot-2", func(b *protocol.BotDTO) { b.Name = "架构搭档" })
	tt.Frame()
	if syncedTitle != "架构搭档" {
		t.Fatalf("expected standalone window title synced to 架构搭档, got %q", syncedTitle)
	}

	// Windows 11 narrow (<520px) left-aligns capsule while clearing 138px right caption controls.
	sh.PlatformOS = "windows"
	ttWin := ui.NewTester(func() {
		renderStandaloneBotView(sh, "bot-2", ui.NewSignal(false), ui.NewSignal(InspectorTabMemory), ui.NewSignal(false), nil)
	}, 480, 600)
	ttWin.SetTitleBar(ui.TitleBar{Height: 44, Right: 138})
	ttWin.Frame()
	winPill, ok := ttWin.Find("切换右侧详情")
	if !ok || winPill.X > 24 || winPill.X+winPill.W > 480-138 {
		t.Fatalf("expected Win11 narrow (<520px) standalone capsule left-aligned and clear of 138px right controls, got ok=%v rect=%+v", ok, winPill)
	}
}

func TestHeadlessV45_InspectorDragResizeCenterClampAndAdaptiveSwatches(t *testing.T) {
	now := time.Now().UTC()
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "sparkles", AvatarColor: "ink", IsDefault: true, IsPinned: true, CreatedAt: now, UpdatedAt: now},
	})
	sh.App.SetSelectedBotID("bot-1")
	sh.App.SidebarWidth.Set(240)
	sh.App.InspectorWidth.Set(model.DefaultInspectorWidth) // 282
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)

	tt := ui.NewTester(func() {
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Default Inspector width is 282px; 11-color swatches are 2 rows (6 + 5) at 282px (<320px).
	inspRect, ok := tt.Find("右侧详情栏")
	if !ok || absF(inspRect.W-282) > 2 {
		t.Fatalf("expected default Inspector width 282px, got ok=%v rect=%+v", ok, inspRect)
	}
	c1, ok1 := tt.Find("颜色 石墨黑")
	c7, ok7 := tt.Find("颜色 青碧")
	if !ok1 || !ok7 || c7.Y <= c1.Y+10 {
		t.Fatalf("expected 6+5 two-row swatches at 282px width, got c1=%+v c7=%+v", c1, c7)
	}

	// 2. Drag right Inspector resizer left by 100px -> widens to ~382px (>=320px) -> 11 swatches flow onto SINGLE row!
	resizer, ok := tt.Find("调整右侧栏宽度")
	if !ok {
		t.Fatalf("expected Inspector resizer handle")
	}
	startX := resizer.X + resizer.W/2
	tt.PressButton(ui.Point{X: startX, Y: 300}, 0, 1)
	tt.MoveTo(ui.Point{X: startX - 100, Y: 300})
	tt.Frame()
	if !sh.InspectorDragging.Peek() {
		t.Fatalf("expected InspectorDragging=true while dragging")
	}
	// Verify ZERO floating pixel badge text during drag!
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "px") {
			t.Fatalf("V4.5 resizer MUST NOT render floating pixel badge text, found %q", txt)
		}
	}
	tt.ReleaseButton(ui.Point{X: startX - 100, Y: 300}, 0)
	tt.Advance(260 * time.Millisecond)

	if w := sh.App.InspectorWidth.Peek(); absF(w-382) > 4 {
		t.Fatalf("expected InspectorWidth ~382px after dragging left 100px, got %.1f", w)
	}
	// Verify persisted to LocalPrefs in SQLite!
	prefs, err := sh.App.Store.LoadPrefs()
	if err != nil || absF(prefs.InspectorWidth-382) > 4 {
		t.Fatalf("expected InspectorWidth persisted to LocalPrefs (~382), got %+v err=%v", prefs, err)
	}
	// Verify all 11 swatches now lie on a single horizontal row!
	c1w, _ := tt.Find("颜色 石墨黑")
	c11w, ok11 := tt.Find("颜色 中性灰")
	if !ok11 || absF(c11w.Y-c1w.Y) > 2 {
		t.Fatalf("expected single-row 11-color swatches at width >= 320px, got c1=%+v c11=%+v", c1w, c11w)
	}

	// 3. Dynamic center canvas protection (>= 420px):
	//    At window width 1080px + sidebar 280px, max Inspector width is 1080 - 280 - 420 = 380px (clamps 420 -> 380).
	sh.App.SidebarWidth.Set(340)
	sh.App.InspectorWidth.Set(420)
	tt.Resize(1080, 820)
	tt.Advance(260 * time.Millisecond)
	inspClamped, _ := tt.Find("右侧详情栏")
	// 1080 - 340 - 420 = 320px max Inspector width!
	if inspClamped.W > 322 {
		t.Fatalf("expected Inspector dynamically clamped to <=320px to protect >=420px chat canvas, got W=%.1f", inspClamped.W)
	}

	// 4. Double-clicking resizer resets width cleanly back to 282px!
	tt.Resize(1280, 820)
	tt.Advance(260 * time.Millisecond)
	resizer2, _ := tt.Find("调整右侧栏宽度")
	dblPt := ui.Point{X: resizer2.X + resizer2.W/2, Y: 300}
	tt.PressButton(dblPt, 0, 2)
	tt.ReleaseButton(dblPt, 0)
	tt.Advance(260 * time.Millisecond)
	if w := sh.App.InspectorWidth.Peek(); absF(w-model.DefaultInspectorWidth) > 1 {
		t.Fatalf("expected double-click reset to %.0fpx, got %.1f", model.DefaultInspectorWidth, w)
	}

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites in V4.5 Inspector test: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked reads in V4.5 Inspector test: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects in V4.5 Inspector test: %v", se)
	}
}

// TestHeadlessV45_RemoteBotDeleteAutoClosesStandaloneWindow verifies end-to-end that remote bot deletion
// via BOTH SyncChanges (SyncOpDelete) AND live SSE realtime (UserEventBotUpdated{Deleted:true}) flows through
// AppState.removeBotLocal -> OnBotDeleted (under async UI dispatch) -> StandaloneWindowManager.CloseForBot,
// automatically closing the deleted bot's standalone window without affecting other open standalone windows.
func TestHeadlessV45_RemoteBotDeleteAutoClosesStandaloneWindow(t *testing.T) {
	now := time.Now().UTC()
	bot1 := protocol.BotDTO{ID: "bot-1", UserID: "u-del-sa", Name: "Fairy", AvatarIcon: "sparkles", AvatarColor: "ink", IsDefault: true, CreatedAt: now, UpdatedAt: now}
	bot2 := protocol.BotDTO{ID: "bot-2", UserID: "u-del-sa", Name: "代码搭档", AvatarIcon: "terminal", AvatarColor: "sky", CreatedAt: now, UpdatedAt: now}
	bot3 := protocol.BotDTO{ID: "bot-3", UserID: "u-del-sa", Name: "设计搭档", AvatarIcon: "compass", AvatarColor: "coral", CreatedAt: now, UpdatedAt: now}

	sseEventCh := make(chan string, 4)
	sseReady := make(chan struct{})
	var sseReadyOnce sync.Once
	var sendSyncDelete atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.SyncBootstrapResponse{
					User:      protocol.UserDTO{ID: "u-del-sa", Email: "sa@fairy.test", Nickname: "SA", Role: protocol.RoleUser, Status: protocol.UserStatusActive},
					Bots:      []protocol.BotDTO{bot1, bot2, bot3},
					ChangeSeq: 10,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/changes":
			w.Header().Set("Content-Type", "application/json")
			var evts []protocol.SyncEventDTO
			latest := int64(10)
			if sendSyncDelete.CompareAndSwap(true, false) {
				evts = []protocol.SyncEventDTO{{
					ChangeSeq:  11,
					EntityType: protocol.SyncEntityBot,
					EntityID:   "bot-2",
					Op:         protocol.SyncOpDelete,
				}}
				latest = 11
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.SyncChangesResponse{
					Events:    evts,
					LatestSeq: latest,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			fl, ok := w.(http.Flusher)
			if ok {
				_, _ = w.Write([]byte(": connected\n\n"))
				fl.Flush()
			}
			sseReadyOnce.Do(func() { close(sseReady) })
			for {
				select {
				case <-r.Context().Done():
					return
				case frame := <-sseEventCh:
					_, _ = w.Write([]byte(frame))
					if ok {
						fl.Flush()
					}
				}
			}
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/messages"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": protocol.ListMessagesResponse{},
			})
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v45_remote_delete_sa.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-sa-del", secrets, srv.Client())
	_ = client.SetTokens("tok-access", time.Now().Add(time.Hour), "tok-refresh")
	app := model.NewAppState(st, client, secrets)

	// Genuinely ASYNC single-threaded UI dispatcher to verify race-free OnBotDeleted -> CloseForBot.
	uiQueue := make(chan func(), 256)
	uiDone := make(chan struct{})
	go func() {
		defer close(uiDone)
		for fn := range uiQueue {
			fn()
		}
	}()
	app.SetDispatch(func(fn func()) {
		select {
		case uiQueue <- fn:
		default:
			fn()
		}
	})
	drainUI := func() {
		done := make(chan struct{})
		uiQueue <- func() { close(done) }
		<-done
	}
	defer func() {
		app.Shutdown()
		close(uiQueue)
		<-uiDone
	}()

	sh := NewShellUI(app)
	var winMu sync.Mutex
	wins := make(map[string]*fakeStandaloneWin)
	sh.StandaloneWindows.Factory = func(opts mygo.WindowOptions, onClosed func()) StandaloneWindowHandle {
		fw := &fakeStandaloneWin{opts: opts, onClosed: onClosed, title: opts.Title}
		winMu.Lock()
		wins[opts.Title] = fw
		winMu.Unlock()
		return fw
	}

	ctx := context.Background()
	app.SetGate(model.GateReady)
	if err := app.BootstrapAndSync(ctx); err != nil {
		t.Fatalf("BootstrapAndSync: %v", err)
	}
	drainUI()
	app.SetSelectedBotID("bot-2")
	drainUI()

	// Open standalone windows for all 3 bots on UI thread.
	uiQueue <- func() {
		sh.StandaloneWindows.OpenOrFocus("bot-1")
		sh.StandaloneWindows.OpenOrFocus("bot-2")
		sh.StandaloneWindows.OpenOrFocus("bot-3")
	}
	drainUI()
	if !sh.StandaloneWindows.HasOpen("bot-1") || !sh.StandaloneWindows.HasOpen("bot-2") || !sh.StandaloneWindows.HasOpen("bot-3") {
		t.Fatalf("expected all 3 standalone windows open before remote deletes")
	}

	// 1. Remote SyncChanges SyncOpDelete for bot-2 -> MUST auto-close bot-2 standalone window and switch SelectedBotID!
	sendSyncDelete.Store(true)
	if _, err := app.SyncChanges(ctx); err != nil {
		t.Fatalf("SyncChanges: %v", err)
	}
	drainUI()

	winMu.Lock()
	w1, w2, w3 := wins["Fairy"], wins["代码搭档"], wins["设计搭档"]
	winMu.Unlock()
	if sh.StandaloneWindows.HasOpen("bot-2") || w2 == nil || !w2.IsDestroyed() {
		t.Fatalf("SyncOpDelete must auto-close bot-2 standalone window, hasOpen=%v destroyed=%v", sh.StandaloneWindows.HasOpen("bot-2"), w2 != nil && w2.IsDestroyed())
	}
	if !sh.StandaloneWindows.HasOpen("bot-1") || w1.IsDestroyed() || !sh.StandaloneWindows.HasOpen("bot-3") || w3.IsDestroyed() {
		t.Fatalf("SyncOpDelete(bot-2) must leave bot-1 and bot-3 standalone windows intact")
	}
	if sel := app.SelectedBotID.Peek(); sel != "bot-1" {
		t.Fatalf("SyncOpDelete of selected bot-2 must switch SelectedBotID to bot-1, got %q", sel)
	}

	// 2. Remote SSE UserEventBotUpdated{Deleted:true} for bot-3 -> MUST auto-close bot-3 standalone window!
	app.StartRealtimeLoopIfReady()
	select {
	case <-sseReady:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for SSE stream connection")
	}
	sseEventCh <- "event: bot_updated\ndata: {\"event\":\"bot_updated\",\"data\":{\"bot_id\":\"bot-3\",\"deleted\":true}}\n\n"

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !sh.StandaloneWindows.HasOpen("bot-3") && w3.IsDestroyed() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	drainUI()
	if sh.StandaloneWindows.HasOpen("bot-3") || !w3.IsDestroyed() {
		t.Fatalf("SSE bot_updated(deleted=true) must auto-close bot-3 standalone window, hasOpen=%v destroyed=%v", sh.StandaloneWindows.HasOpen("bot-3"), w3.IsDestroyed())
	}
	if !sh.StandaloneWindows.HasOpen("bot-1") || w1.IsDestroyed() {
		t.Fatalf("SSE delete(bot-3) must leave bot-1 standalone window open")
	}
}
