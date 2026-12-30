package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// TestHeadless_FirstLoginFromColdStartShowsBotsAndSelectsFairyWithoutRestart reproduces
// the exact desktop cold-start -> login UI flow (including auth_view ui.OnCleanup on GateReady
// and concurrent RestoreSession on startup) and asserts Bots are immediately rendered and
// default Fairy is auto-selected without restarting the app.
func TestHeadless_FirstLoginFromColdStartShowsBotsAndSelectsFairyWithoutRestart(t *testing.T) {
	now := time.Now().UTC()
	user := protocol.UserDTO{
		ID:        "u-first",
		Email:     "first@fairy.test",
		Nickname:  "FirstUser",
		Role:      protocol.RoleUser,
		Status:    protocol.UserStatusActive,
		CreatedAt: now,
	}
	fairy := protocol.BotDTO{
		ID:          "bot-fairy-default",
		UserID:      user.ID,
		Name:        "Fairy",
		AvatarIcon:  protocol.DefaultBotAvatarIcon,
		AvatarColor: protocol.DefaultBotAvatarColor,
		IsPinned:    true,
		IsDefault:   true,
		PinnedOrder: 0,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	coder := protocol.BotDTO{
		ID:          "bot-coder",
		UserID:      user.ID,
		Name:        "代码助手",
		AvatarIcon:  "terminal",
		AvatarColor: "sky",
		IsPinned:    false,
		IsDefault:   false,
		SortOrder:   10,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/login":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.AuthTokenResponse{
				AccessToken:  "access-first",
				RefreshToken: "refresh-first",
				User:         user,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			// Small delay ensures any premature view-unmount cancel would have fired before completion.
			time.Sleep(15 * time.Millisecond)
			writeJSON(w, http.StatusOK, protocol.OK(protocol.SyncBootstrapResponse{
				User:      user,
				Models:    []protocol.ModelDTO{{ID: "m1", DisplayName: "Claude Sonnet", IsDefault: true, IsEnabled: true}},
				Bots:      []protocol.BotDTO{fairy, coder},
				ChangeSeq: 1,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/changes":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.SyncChangesResponse{LatestSeq: 1}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/events/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/messages"):
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMessagesResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoriesResponse{Budget: protocol.MemoryBudgetDTO{MaxTokens: 2500, MaxCount: 100}}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryRevisionsResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryBlocklistResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ConnectionsOverviewResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/schedules":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListSchedulesResponse{}))
		default:
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "cold_login.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-cold-ui", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	t.Cleanup(app.Shutdown)

	// Cold start: hydrate empty cache (mirrors main.go).
	app.HydrateFromCache()

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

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

	// Kick off startup RestoreSession concurrently just like main.go.
	go func() {
		_ = app.RestoreSession(context.Background())
		app.StartRealtimeLoopIfReady()
	}()

	if app.Gate.Peek() != model.GateLogin {
		t.Fatalf("expected cold start at GateLogin, got %s", app.Gate.Peek())
	}

	// Fill email + password and click "登录" in the real auth_view!
	if err := tt.Click("邮箱"); err != nil {
		t.Fatalf("click 邮箱: %v", err)
	}
	tt.Type("first@fairy.test")
	tt.Frame()
	if err := tt.Click("密码"); err != nil {
		t.Fatalf("click 密码: %v", err)
	}
	tt.Type("Password123!")
	tt.Frame()
	if err := tt.Click("登录"); err != nil {
		t.Fatalf("click 登录: %v", err)
	}

	// Pump frames until login + bootstrap complete (NO app restart!).
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if app.Gate.Peek() == model.GateReady && len(app.Bots.Peek()) == 2 && tt.HasText("Fairy") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tt.Frame()

	if app.Gate.Peek() != model.GateReady {
		t.Fatalf("expected GateReady after login, got %s (err=%q)", app.Gate.Peek(), app.AuthError.Peek())
	}
	if len(app.Bots.Peek()) != 2 {
		t.Fatalf("expected 2 bots immediately after first login without restart, got %+v", app.Bots.Peek())
	}
	if app.SelectedBotID.Peek() != fairy.ID {
		t.Fatalf("expected default Fairy (%s) auto-selected after first login, got %q", fairy.ID, app.SelectedBotID.Peek())
	}
	if tt.HasText("暂无助手") {
		t.Fatalf("sidebar must NOT show 暂无助手 after first login")
	}
	if _, ok := tt.Find("置顶助手 Fairy"); !ok {
		t.Fatalf("expected pinned default Fairy tile immediately visible after first login, texts=%v", tt.Texts())
	}
	if !tt.HasText("代码助手") {
		t.Fatalf("expected custom bot 代码助手 immediately visible after first login")
	}
	assertNoReactiveDiagnostics(t, tt)
}

// TestHeadless_DefaultFairyHidesDeleteInAllMenusAndInspector verifies that default Fairy
// hides the Delete item (and its preceding separator) across ALL 4 sidebar surfaces
// (pinned grid, section group, ungrouped list, 88px compact rail) and hides the bottom
// "删除助手" section in the right Inspector Settings tab.
func TestHeadless_DefaultFairyHidesDeleteInAllMenusAndInspector(t *testing.T) {
	now := time.Now().UTC()
	secID := "sec-main"
	sections := []protocol.BotSectionDTO{
		{ID: secID, UserID: "u1", Name: "常用分组", SortOrder: 10, CreatedAt: now, UpdatedAt: now},
	}

	makeFairy := func(pinned bool, sectionID *string) protocol.BotDTO {
		return protocol.BotDTO{
			ID:          "bot-fairy",
			UserID:      "u1",
			Name:        "Fairy",
			AvatarIcon:  protocol.DefaultBotAvatarIcon,
			AvatarColor: protocol.DefaultBotAvatarColor,
			IsPinned:    pinned,
			IsDefault:   true,
			SectionID:   sectionID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
	}
	customBot := protocol.BotDTO{
		ID:          "bot-custom",
		UserID:      "u1",
		Name:        "自定义助手",
		AvatarIcon:  "terminal",
		AvatarColor: "sky",
		IsPinned:    false,
		IsDefault:   false,
		SortOrder:   20,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Owner", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBotSections(sections)
	sh.App.SetBots([]protocol.BotDTO{makeFairy(true, nil), customBot})
	sh.App.SetSelectedBotID("bot-fairy")
	sh.App.SidebarWidth.Set(240)
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	assertNoDeleteInMenu := func(zone string, targetLabel string) {
		t.Helper()
		if err := tt.RightClick(targetLabel); err != nil {
			t.Fatalf("[%s] RightClick %q failed: %v", zone, targetLabel, err)
		}
		tt.Frame()
		menu := tt.SystemMenu()
		if menu == nil {
			t.Fatalf("[%s] expected context menu for %q", zone, targetLabel)
		}
		if len(menu.Items) == 0 {
			t.Fatalf("[%s] empty context menu for %q", zone, targetLabel)
		}
		for _, item := range menu.Items {
			if item.Label == "删除" {
				t.Fatalf("[%s] default Fairy context menu must NOT contain 删除", zone)
			}
		}
		// Must not end with a dangling separator where 删除 used to be.
		last := menu.Items[len(menu.Items)-1]
		if last.Label == "" || last.Label != "在新窗口打开" {
			t.Fatalf("[%s] default Fairy context menu must end with 在新窗口打开 without trailing separator, got last=%+v", zone, last)
		}
	}

	// 1. Pinned grid context menu for default Fairy.
	assertNoDeleteInMenu("pinned", "置顶助手 Fairy")

	// 2. Section group context menu for default Fairy (unpinned, moved into section).
	// Select custom bot so "Fairy" uniquely targets the sidebar row and verifies right-click does not switch selection.
	sh.App.SetSelectedBotID("bot-custom")
	sh.App.SetBots([]protocol.BotDTO{makeFairy(false, &secID), customBot})
	tt.Frame()
	assertNoDeleteInMenu("section", "Fairy")

	// 3. Ungrouped list context menu for default Fairy (unpinned, no section).
	sh.App.SetBots([]protocol.BotDTO{makeFairy(false, nil), customBot})
	tt.Frame()
	assertNoDeleteInMenu("ungrouped", "Fairy")

	// 4. 88px compact icon-only rail context menu for default Fairy.
	sh.App.SetBots([]protocol.BotDTO{makeFairy(true, nil), customBot})
	sh.App.SetSidebarCompact(true)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	assertNoDeleteInMenu("compact-rail", "Fairy")
	sh.App.SetSidebarCompact(false)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	// 5. Custom bot context menu STILL includes 删除.
	sh.App.SetSelectedBotID("bot-fairy")
	tt.Frame()
	if err := tt.RightClick("自定义助手"); err != nil {
		t.Fatalf("RightClick custom bot: %v", err)
	}
	tt.Frame()
	customMenu := tt.SystemMenu()
	if customMenu == nil {
		t.Fatalf("expected context menu for custom bot")
	}
	foundCustomDelete := false
	for _, item := range customMenu.Items {
		if item.Label == "删除" {
			foundCustomDelete = true
		}
	}
	if !foundCustomDelete {
		t.Fatalf("custom non-default bot context menu MUST show 删除")
	}

	// 6. Right Inspector -> Settings tab MUST hide "删除助手" for default Fairy, and show it for custom bot.
	sh.App.SetSelectedBotID("bot-fairy")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)
	tt.Frame()
	if tt.HasText("删除助手") {
		t.Fatalf("Inspector Settings tab must completely hide 删除助手 for default Fairy")
	}

	// Programmatic dialog trigger must also refuse default Fairy.
	sh.OpenDeleteBotDialog(makeFairy(true, nil))
	if sh.DeleteBotConfirmOpen.Peek() {
		t.Fatalf("OpenDeleteBotDialog must refuse default Fairy")
	}

	// Switch to custom bot -> Inspector Settings tab MUST show "删除助手".
	sh.App.SetSelectedBotID("bot-custom")
	tt.Frame()
	if !tt.HasText("删除助手") {
		t.Fatalf("Inspector Settings tab must show 删除助手 for non-default custom bot")
	}

	assertNoReactiveDiagnostics(t, tt)
}

// TestHeadless_PinnedBotsGridHorizontallyCenteredAndUniformSlotWidth verifies pixel-level
// geometry for pinned Bot rows across 1, 2, full-row, multi-row partial trailing rows,
// wide/narrow sidebars, and 88px compact icon-only rail mode.
func TestHeadless_PinnedBotsGridHorizontallyCenteredAndUniformSlotWidth(t *testing.T) {
	now := time.Now().UTC()
	makePinnedBots := func(n int) []protocol.BotDTO {
		names := []string{"Fairy", "研发", "写作", "翻译", "数据", "旅行"}
		out := make([]protocol.BotDTO, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, protocol.BotDTO{
				ID:          "bot-p-" + names[i],
				UserID:      "u1",
				Name:        names[i],
				AvatarIcon:  protocol.DefaultBotAvatarIcon,
				AvatarColor: protocol.DefaultBotAvatarColor,
				IsPinned:    true,
				IsDefault:   i == 0,
				PinnedOrder: i * 10,
				CreatedAt:   now,
				UpdatedAt:   now,
			})
		}
		return out
	}

	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Owner", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots(makePinnedBots(1))
	sh.App.SetSelectedBotID("bot-p-Fairy")
	sh.App.SidebarWidth.Set(model.DefaultSidebarWidth)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	assertCenteredRow := func(caseName string, sidebarW float32, total int, rowLabels []string) []ui.Rect {
		t.Helper()
		gridRect, ok := tt.Find("置顶助手网格")
		if !ok {
			t.Fatalf("[%s] 置顶助手网格 not found", caseName)
		}
		gridCenterX := gridRect.X + gridRect.W/2
		cols, _ := pinnedGridLayout(sidebarW, total)
		wantW := pinnedGridTileWidth(sidebarW, cols)

		rects := make([]ui.Rect, len(rowLabels))
		for i, lbl := range rowLabels {
			r, found := tt.Find(lbl)
			if !found {
				t.Fatalf("[%s] tile %q not found", caseName, lbl)
			}
			rects[i] = r
			if absF(r.W-wantW) > 1.5 {
				t.Fatalf("[%s] tile %q width=%.1f, want fixed uniform slot width %.1f (cols=%d, sidebarW=%.0f)", caseName, lbl, r.W, wantW, cols, sidebarW)
			}
			if i > 0 && absF(r.Y-rects[0].Y) > 1.5 {
				t.Fatalf("[%s] tiles %q and %q expected on same row, got Y=%.1f vs %.1f", caseName, rowLabels[0], lbl, rects[0].Y, r.Y)
			}
		}
		rowLeft := rects[0].X
		rowRight := rects[len(rects)-1].X + rects[len(rects)-1].W
		rowCenterX := (rowLeft + rowRight) / 2
		if absF(rowCenterX-gridCenterX) > 1.5 {
			t.Fatalf("[%s] row %v not horizontally centered: rowCenter=%.1f gridCenter=%.1f (row=[%.1f..%.1f], grid=[%.1f..%.1f])",
				caseName, rowLabels, rowCenterX, gridCenterX, rowLeft, rowRight, gridRect.X, gridRect.X+gridRect.W)
		}
		// Ensure tiles never overflow the pinned grid container horizontally.
		if rowLeft < gridRect.X || rowRight > gridRect.X+gridRect.W+0.5 {
			t.Fatalf("[%s] row overflows grid container: row=[%.1f..%.1f] grid=[%.1f..%.1f]",
				caseName, rowLeft, rowRight, gridRect.X, gridRect.X+gridRect.W)
		}
		return rects
	}

	// Case 1: 1 pinned bot @ 260px -> cols=2, fixed tile centered horizontally (NOT stretched).
	sh.App.SidebarWidth.Set(model.DefaultSidebarWidth)
	sh.App.SetBots(makePinnedBots(1))
	tt.Frame()
	assertCenteredRow("1-pinned@260px", 260, 1, []string{"置顶助手 Fairy"})

	// Case 2: 2 pinned bots @ 260px -> cols=2, both centered horizontally.
	sh.App.SetBots(makePinnedBots(2))
	tt.Frame()
	assertCenteredRow("2-pinned@260px", 260, 2, []string{"置顶助手 Fairy", "置顶助手 研发"})

	// Case 3: 3 pinned bots @ 260px (>=248px) -> full 3-col row, equal slot width, centered.
	sh.App.SetBots(makePinnedBots(3))
	tt.Frame()
	assertCenteredRow("3-pinned@260px", 260, 3, []string{"置顶助手 Fairy", "置顶助手 研发", "置顶助手 写作"})

	// Case 4: 4 pinned bots @ 260px -> row 1 (3 tiles) + partial row 2 (1 tile) centered & identical width.
	sh.App.SetBots(makePinnedBots(4))
	tt.Frame()
	r4Row1 := assertCenteredRow("4-pinned-row1@260px", 260, 4, []string{"置顶助手 Fairy", "置顶助手 研发", "置顶助手 写作"})
	r4Row2 := assertCenteredRow("4-pinned-row2@260px", 260, 4, []string{"置顶助手 翻译"})
	if r4Row2[0].Y <= r4Row1[0].Y+20 {
		t.Fatalf("4-pinned row 2 expected below row 1: row1.Y=%.1f row2.Y=%.1f", r4Row1[0].Y, r4Row2[0].Y)
	}
	if absF(r4Row2[0].W-r4Row1[0].W) > 0.5 {
		t.Fatalf("partial row 2 tile must match row 1 width: row1=%.1f row2=%.1f", r4Row1[0].W, r4Row2[0].W)
	}

	// Case 5: 5 pinned bots @ 260px -> row 1 (3 tiles) + partial row 2 (2 tiles) centered & identical width.
	sh.App.SetBots(makePinnedBots(5))
	tt.Frame()
	r5Row1 := assertCenteredRow("5-pinned-row1@260px", 260, 5, []string{"置顶助手 Fairy", "置顶助手 研发", "置顶助手 写作"})
	r5Row2 := assertCenteredRow("5-pinned-row2@260px", 260, 5, []string{"置顶助手 翻译", "置顶助手 数据"})
	if r5Row2[0].Y <= r5Row1[0].Y+20 {
		t.Fatalf("5-pinned row 2 expected below row 1: row1.Y=%.1f row2.Y=%.1f", r5Row1[0].Y, r5Row2[0].Y)
	}

	// Case 6: 3 pinned bots @ 220px (<248px -> cols=2) -> row 1 (2 tiles) + partial row 2 (1 tile) centered.
	sh.App.SidebarWidth.Set(220)
	sh.App.SetBots(makePinnedBots(3))
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	rNarrow1 := assertCenteredRow("3-pinned-row1@220px", 220, 3, []string{"置顶助手 Fairy", "置顶助手 研发"})
	rNarrow2 := assertCenteredRow("3-pinned-row2@220px", 220, 3, []string{"置顶助手 写作"})
	if rNarrow2[0].Y <= rNarrow1[0].Y+20 {
		t.Fatalf("3-pinned@220px row 2 expected below row 1: row1.Y=%.1f row2.Y=%.1f", rNarrow1[0].Y, rNarrow2[0].Y)
	}

	// Case 7: 3 pinned bots @ 360px (wide sidebar -> cols=3, capped at 92px) -> centered without stretching.
	sh.App.SidebarWidth.Set(model.MaxSidebarWidth)
	sh.App.SetBots(makePinnedBots(3))
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	rWide := assertCenteredRow("3-pinned@360px", 360, 3, []string{"置顶助手 Fairy", "置顶助手 研发", "置顶助手 写作"})
	if absF(rWide[0].W-92) > 1.0 {
		t.Fatalf("expected 3-col tile width capped at 92px at 360px sidebar, got %.1f", rWide[0].W)
	}

	// Case 8: 92px compact icon-only rail -> V6.2 58x58px capsules centered horizontally along 92px rail.
	sh.App.SetSidebarCompact(true)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	railItem, ok := tt.Find("Fairy")
	if !ok {
		t.Fatalf("compact rail item Fairy not found")
	}
	if absF(railItem.W-58) > 1.5 || absF(railItem.H-58) > 1.5 {
		t.Fatalf("expected 58x58 compact rail capsule, got %.1fx%.1f", railItem.W, railItem.H)
	}
	railCenterX := railItem.X + railItem.W/2
	if absF(railCenterX-model.CompactSidebarWidth/2) > 2.0 {
		t.Fatalf("expected 92px compact rail capsule centered around X=46, got center=%.1f (rect=%+v)", railCenterX, railItem)
	}

	assertNoReactiveDiagnostics(t, tt)
}

// TestHeadless_PinnedGridMultiRowCenteredWhitespaceHitTest verifies P2-1:
// In a 240px sidebar with 4 pinned bots (row 1: 3 bots, row 2: 1 centered bot),
// dragging an external bot over row 2's left whitespace (x=16) or right whitespace (x=224)
// locks hit-testing to row 2 and resolves TargetIndex=3 (before row 2's bot) and
// TargetIndex=4 (after row 2's bot), NEVER jumping back to row 1's corner tiles.
func TestHeadless_PinnedGridMultiRowCenteredWhitespaceHitTest(t *testing.T) {
	now := time.Now().UTC()
	bots := []protocol.BotDTO{
		{ID: "bot-p0", UserID: "u1", Name: "Fairy", AvatarIcon: protocol.DefaultBotAvatarIcon, AvatarColor: protocol.DefaultBotAvatarColor, IsPinned: true, IsDefault: true, PinnedOrder: 0, CreatedAt: now, UpdatedAt: now},
		{ID: "bot-p1", UserID: "u1", Name: "研发", AvatarIcon: "terminal", AvatarColor: "sky", IsPinned: true, PinnedOrder: 10, CreatedAt: now, UpdatedAt: now},
		{ID: "bot-p2", UserID: "u1", Name: "写作", AvatarIcon: "book", AvatarColor: "amber", IsPinned: true, PinnedOrder: 20, CreatedAt: now, UpdatedAt: now},
		{ID: "bot-p3", UserID: "u1", Name: "翻译", AvatarIcon: "compass", AvatarColor: "coral", IsPinned: true, PinnedOrder: 30, CreatedAt: now, UpdatedAt: now},
		{ID: "bot-ext", UserID: "u1", Name: "外部助手", AvatarIcon: "code", AvatarColor: "violet", IsPinned: false, SortOrder: 10, CreatedAt: now, UpdatedAt: now},
	}

	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Owner", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots(bots)
	sh.App.SetSelectedBotID("bot-p0")
	sh.App.SidebarWidth.Set(model.DefaultSidebarWidth)
	sh.App.SidebarCompact.Set(false)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	tileLabels := []struct {
		id    string
		label string
	}{
		{"bot-p0", "置顶助手 Fairy"},
		{"bot-p1", "置顶助手 研发"},
		{"bot-p2", "置顶助手 写作"},
		{"bot-p3", "置顶助手 翻译"},
	}
	tiles := make([]pinnedTileHitBox, 0, len(tileLabels))
	for i, tl := range tileLabels {
		r, ok := tt.Find(tl.label)
		if !ok {
			t.Fatalf("pinned tile %q not found", tl.label)
		}
		tiles = append(tiles, pinnedTileHitBox{Index: i, BotID: tl.id, Rect: r})
	}

	row2Rect := tiles[3].Rect
	row2CenterY := row2Rect.Y + row2Rect.H/2
	if row2Rect.X <= 16.0 || row2Rect.X+row2Rect.W >= 224.0 {
		t.Fatalf("expected row 2 single tile centered inside 240px sidebar with left/right whitespace at x=16/x=224, got rect=%+v", row2Rect)
	}

	// 1. Direct row-locked hitTestPinnedGridTiles verification on rendered geometry.
	if anchor, after, rawIdx, ok := hitTestPinnedGridTiles(16.0, row2CenterY, tiles); !ok || anchor != "bot-p3" || after || rawIdx != 3 {
		t.Fatalf("left whitespace (16.0, %.1f): got ok=%v anchor=%q after=%v rawIdx=%d, want ok=true anchor=bot-p3 after=false rawIdx=3",
			row2CenterY, ok, anchor, after, rawIdx)
	}
	if anchor, after, rawIdx, ok := hitTestPinnedGridTiles(224.0, row2CenterY, tiles); !ok || anchor != "bot-p3" || !after || rawIdx != 4 {
		t.Fatalf("right whitespace (224.0, %.1f): got ok=%v anchor=%q after=%v rawIdx=%d, want ok=true anchor=bot-p3 after=true rawIdx=4",
			row2CenterY, ok, anchor, after, rawIdx)
	}

	// 2. End-to-end headless pointer drags from ungrouped "外部助手" onto row 2 left (x=16) and right (x=224) whitespace.
	runDragSubtest := func(t *testing.T, dropX float32, wantIdx int) {
		t.Helper()
		subGotCh := make(chan protocol.OrganizeBotRequest, 2)
		subSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/organize") {
				var req protocol.OrganizeBotRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
					subGotCh <- req
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.OrganizeBotResponse{
					Bot:  bots[4],
					Bots: bots,
				}))
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}))
		defer subSrv.Close()

		subSt, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "pinned_drag_sub.db"))
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		t.Cleanup(func() { _ = subSt.Close() })
		subSec := model.NewMemorySecretStore()
		subCli := model.NewClient(subSrv.URL, "dev-pinned-dnd-sub", subSec, subSrv.Client())
		_ = subCli.SetTokens("tok-dnd-sub", now.Add(time.Hour), "ref-dnd-sub")
		subApp := model.NewAppState(subSt, subCli, subSec)
		t.Cleanup(subApp.Shutdown)

		subSh := NewShellUI(subApp)
		subSh.PlatformOS = "darwin"
		subSh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Owner", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
		subSh.App.SetGate(model.GateReady)
		subSh.App.SetBots(bots)
		subSh.App.SetSelectedBotID("bot-p0")
		subSh.App.SidebarWidth.Set(model.DefaultSidebarWidth)
		subSh.App.SidebarCompact.Set(false)

		var subCtx *ui.Context
		subTT := ui.NewTester(func() {
			if subCtx == nil {
				subCtx = ui.Current()
				subSh.App.SetDispatch(func(fn func()) { subCtx.Post(fn) })
			}
			renderRootView(subSh)
		}, 1280, 820)
		subTT.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
		subTT.Frame()

		extRect, ok := subTT.Find("外部助手")
		if !ok {
			t.Fatalf("external bot 外部助手 not found")
		}
		origin := ui.Point{X: extRect.X + extRect.W/2, Y: extRect.Y + extRect.H/2}
		target := ui.Point{X: dropX, Y: row2CenterY}
		subTT.PressButton(origin, 0, 1)
		subTT.MoveTo(ui.Point{X: origin.X, Y: origin.Y - 12})
		subTT.Frame()
		subTT.MoveTo(target)
		subTT.Frame()
		subTT.ReleaseButton(target, 0)
		subTT.Frame()

		select {
		case req := <-subGotCh:
			if req.IsPinned == nil || !*req.IsPinned {
				t.Fatalf("drop at (%.1f, %.1f): expected IsPinned=true, got %+v", dropX, row2CenterY, req)
			}
			if req.TargetIndex == nil || *req.TargetIndex != wantIdx {
				got := -1
				if req.TargetIndex != nil {
					got = *req.TargetIndex
				}
				t.Fatalf("drop at (%.1f, %.1f): expected TargetIndex=%d (locked to row 2), got %d", dropX, row2CenterY, wantIdx, got)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for organize request on drop at (%.1f, %.1f)", dropX, row2CenterY)
		}
		assertNoReactiveDiagnostics(t, subTT)
	}

	t.Run("row2_left_whitespace_x16_inserts_before_row2_tile", func(t *testing.T) {
		runDragSubtest(t, 16.0, 3)
	})
	t.Run("row2_right_whitespace_x224_inserts_after_row2_tile", func(t *testing.T) {
		runDragSubtest(t, 224.0, 4)
	})

	assertNoReactiveDiagnostics(t, tt)
}

func assertNoReactiveDiagnostics(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked reactive reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected static effects: %v", se)
	}
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected owned signal writes: %v", ow)
	}
}
