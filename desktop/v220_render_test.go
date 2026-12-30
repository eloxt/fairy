package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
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

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
	"github.com/eloxt/fairy/shared/textutil"
)

func makeTestPNGBytes(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

// Module 1: Settings 5-Tab order (通用 / 账号 / 记忆 / 用量 / 权限), default SettingsTabGeneral,
// Connections tab removed, and Cmd+, never preloads /v1/connections/overview.
func TestV220_Module1_SettingsFiveTabsOrderDefaultGeneralAndNoConnectionsPreload(t *testing.T) {
	var connOverviewCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/connectors" {
			connOverviewCalls.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{}))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v220_m1.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v220-m1", sec, srv.Client())
	_ = client.SetTokens("tok-m1", time.Now().Add(time.Hour), "ref-m1")
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	if sh.SettingsTab.Peek() != SettingsTabGeneral {
		t.Fatalf("NewShellUI must default SettingsTab to SettingsTabGeneral, got %v", sh.SettingsTab.Peek())
	}
	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-m1", Email: "m1@fairy.test", Nickname: "Zane",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "b1", UserID: "u-m1", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("b1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 860)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// Cmd+, opens Settings on default tab 通用 and MUST NOT call /v1/connections/overview.
	tt.Key(ui.Cmd, ui.KeyComma)
	tt.Advance(80 * time.Millisecond)
	time.Sleep(60 * time.Millisecond)
	tt.Frame()

	if sh.ActiveRoute.Peek() != RouteSettings {
		t.Fatalf("expected RouteSettings after Cmd+,, got %v", sh.ActiveRoute.Peek())
	}
	if sh.SettingsTab.Peek() != SettingsTabGeneral {
		t.Fatalf("expected default tab SettingsTabGeneral, got %v", sh.SettingsTab.Peek())
	}
	if connOverviewCalls.Load() != 0 {
		t.Fatalf("Cmd+, opening Settings must NOT preload /v1/connections/overview, got %d calls", connOverviewCalls.Load())
	}

	// Verify exact 5-Tab order by Y coordinate: 通用 < 账号 < 记忆 < 用量 < 权限
	wantTabs := []string{"通用", "账号", "记忆", "用量", "权限"}
	rects := make([]ui.Rect, len(wantTabs))
	for i, name := range wantTabs {
		r, ok := tt.Find(name)
		if !ok {
			t.Fatalf("missing Settings tab %q, texts=%v", name, tt.Texts())
		}
		rects[i] = r
		if i > 0 && rects[i].Y <= rects[i-1].Y {
			t.Fatalf("Settings tab order mismatch: %q (Y=%.1f) must be below %q (Y=%.1f)",
				wantTabs[i], rects[i].Y, wantTabs[i-1], rects[i-1].Y)
		}
	}
	for _, removed := range []string{"连接", "全局画像", "本机工具"} {
		if tt.HasText(removed) {
			t.Fatalf("removed Settings tab label %q must NOT appear in Settings page, texts=%v", removed, tt.Texts())
		}
	}

	// Clicking 记忆 & 权限 updates headings properly.
	if err := tt.Click("记忆"); err != nil {
		t.Fatalf("click 记忆: %v", err)
	}
	tt.Frame()
	if sh.SettingsTab.Peek() != SettingsTabProfile || !tt.HasText("记忆") {
		t.Fatalf("expected SettingsTabProfile active with heading 记忆")
	}
	if err := tt.Click("权限"); err != nil {
		t.Fatalf("click 权限: %v", err)
	}
	tt.Frame()
	if sh.SettingsTab.Peek() != SettingsTabLocalTools || !tt.HasText("权限设置页") {
		t.Fatalf("expected SettingsTabLocalTools active with 权限设置页")
	}
	assertNoReactiveDiagnostics(t, tt)
}

// Module 2: Memory panel removes manual add (+ 新增 / + / A-09) in both Settings & Inspector,
// updates natural empty copy, and preserves edit/pin/delete/history/blocklist.
func TestV220_Module2_MemoryPanelNoManualAddAndNaturalEmptyCopy(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-m2", Email: "m2@fairy.test", Nickname: "Zane",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	sh.App.Gate.Set(model.GateReady)
	sh.App.Bots.Set([]protocol.BotDTO{{ID: "b1", UserID: "u-m2", Name: "Fairy", IsDefault: true}})
	sh.App.SelectedBotID.Set("b1")
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabMemory)

	tt := ui.NewTester(func() { renderRootView(sh) }, 1320, 860)
	tt.Frame()

	// 1. Inspector empty state: no + / 新增记忆, natural copy shown
	for _, forbidden := range []string{"+ 新增", "新增记忆", "点击新增"} {
		if tt.HasText(forbidden) {
			t.Fatalf("Inspector memory panel must NOT contain %q, texts=%v", forbidden, tt.Texts())
		}
	}
	if !tt.HasText("在对话中告诉当前助手相关背景或偏好，会自动沉淀在这里") {
		t.Fatalf("expected V6.2 Inspector memory empty copy, texts=%v", tt.Texts())
	}

	// 2. Existing memory still exposes 置顶 / 编辑 / 删除 / 变更历史 / 不再记住
	sh.App.BotMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "mem-1", Scope: protocol.MemoryScopeBot, BotID: strPtr("b1"), Tier: protocol.MemoryTierHot, Content: "偏好使用 Go 语言", Version: 1},
	})
	tt.Frame()
	for _, want := range []string{"偏好使用 Go 语言", "置顶", "编辑", "删除", "变更历史", "不再记住"} {
		if !tt.HasText(want) {
			t.Fatalf("Inspector memory missing preserved action %q, texts=%v", want, tt.Texts())
		}
	}
	if err := tt.Click("编辑"); err != nil {
		t.Fatalf("click 编辑: %v", err)
	}
	tt.Frame()
	if !tt.HasText("编辑记忆") {
		t.Fatalf("expected edit memory modal intact")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)

	// 3. Settings -> 记忆 empty state: no + 新增 / 新增记忆, natural global copy shown
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabProfile)
	sh.App.GlobalMemory.Memories.Set(nil)
	tt.Frame()
	for _, forbidden := range []string{"+ 新增", "新增记忆", "点击新增", "全局画像"} {
		if tt.HasText(forbidden) {
			t.Fatalf("Settings -> 记忆 must NOT contain %q, texts=%v", forbidden, tt.Texts())
		}
	}
	if !tt.HasText("在对话中告诉助手你的偏好与习惯，会自动记录在这里") {
		t.Fatalf("expected V6.2 global memory empty copy, texts=%v", tt.Texts())
	}
	assertNoReactiveDiagnostics(t, tt)
}

// Module 3: Permissions 4-section collapse, single 操作 card, safe legacy migration (NO silent escalation),
// warning modal with default focus on 取消, and zero-dir modalWell hint.
func TestV220_Module3_PermissionsFourSectionsUnifiedActionsAndNoSilentEscalation(t *testing.T) {
	// Part A: Anti-silent-escalation SQLite migration verification
	dbPath := filepath.Join(t.TempDir(), "v220_m3.db")
	st, err := model.OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	app := model.NewAppState(st, model.NewClient("http://127.0.0.1:1", "dev-m3", sec, nil), sec)
	defer app.Shutdown()

	// Legacy partial config: AllowOpenResource=true, AllowFileWrite=true, AllowShellExec=false
	legacyPartial := model.LocalToolsConfig{
		PermissionMode:       protocol.ClientPermissionTiered,
		ConfirmHighRiskShell: true,
		AllowFileWrite:       true,
		AllowOpenResource:    true,
		AllowShellExec:       false,
		QuickChatAutoContext: true,
		ActionsUnifiedV220:   false,
	}
	if err := st.SaveLocalToolsConfig("u-partial", legacyPartial); err != nil {
		t.Fatalf("SaveLocalToolsConfig legacyPartial: %v", err)
	}
	app.LoadLocalToolsForUser("u-partial")
	loadedPartial := app.LocalTools.Peek()
	if loadedPartial.AllowShellExec {
		t.Fatalf("SECURITY VIOLATION: legacy partial config MUST NOT silently escalate AllowShellExec to true")
	}
	if loadedPartial.ActionsUnifiedEnabled() {
		t.Fatalf("expected ActionsUnifiedEnabled() == false for legacy partial config")
	}
	if !loadedPartial.HasLegacyPartialActions() {
		t.Fatalf("expected HasLegacyPartialActions() == true for legacy partial config")
	}

	// Legacy shell-enabled config: AllowShellExec=true -> cleanly unifies all 3 to true
	legacyShell := model.LocalToolsConfig{
		PermissionMode:       protocol.ClientPermissionTiered,
		ConfirmHighRiskShell: true,
		AllowFileWrite:       false,
		AllowOpenResource:    false,
		AllowShellExec:       true,
		QuickChatAutoContext: true,
		ActionsUnifiedV220:   false,
	}
	if err := st.SaveLocalToolsConfig("u-shell", legacyShell); err != nil {
		t.Fatalf("SaveLocalToolsConfig legacyShell: %v", err)
	}
	app.LoadLocalToolsForUser("u-shell")
	loadedShell := app.LocalTools.Peek()
	if !loadedShell.AllowShellExec || !loadedShell.AllowOpenResource || !loadedShell.AllowFileWrite || !loadedShell.ActionsUnifiedV220 {
		t.Fatalf("expected legacy AllowShellExec=true config to unify all 3 flags, got %+v", loadedShell)
	}
	if !loadedShell.ActionsUnifiedEnabled() || loadedShell.HasLegacyPartialActions() {
		t.Fatalf("unexpected unified state for legacy shell config: %+v", loadedShell)
	}

	// Part B: UI verification in Settings -> 权限
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-partial", Email: "p@fairy.test", Nickname: "Partial",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	app.LoadLocalToolsForUser("u-partial")
	app.Gate.Set(model.GateReady)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabLocalTools)

	tt := ui.NewTester(func() { renderRootView(sh) }, 1280, 1100)
	tt.Frame()

	// Exact 4 sections present; old 3 split sections gone
	for _, want := range []string{"权限", "授权模式", "瞬时悬浮问感知", "屏幕与剪贴板", "操作", "打开文件和运行任务", "授权文件夹", "+ 添加文件夹"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in V2.20 权限 tab, texts=%v", want, tt.Texts())
		}
	}
	for _, removed := range []string{"本机文件", "快捷操作", "进阶能力", "允许执行本机命令", "允许修改和写入文件", "允许打开网页、文件与本机应用"} {
		if tt.HasText(removed) {
			t.Fatalf("removed V2.19 permission text %q must NOT appear, texts=%v", removed, tt.Texts())
		}
	}
	// Legacy partial hint visible before user explicitly turns unified toggle ON
	if !tt.HasText("当前保留升级前的部分本地权限，开启后将统一启用文件读写、打开应用与本机任务") {
		t.Fatalf("expected legacy partial permissions hint, texts=%v", tt.Texts())
	}

	// Click unified switch ON -> warning modal opens; pressing Enter triggers safe Cancel (NOT confirm)!
	if err := tt.Click("打开文件和运行任务"); err != nil {
		t.Fatalf("click 打开文件和运行任务: %v", err)
	}
	tt.Frame()
	if !tt.HasText("开启「打开文件和运行任务」？") {
		t.Fatalf("expected unified actions warning modal, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Advance(200 * time.Millisecond)
	if app.LocalTools.Peek().AllowShellExec {
		t.Fatalf("Enter on Warning alert must default-focus 取消 and keep AllowShellExec=false")
	}

	// Re-open and click 确认开启 -> all 3 flags true + ActionsUnifiedV220=true + 0-dir modalWell hint appears!
	if err := tt.Click("打开文件和运行任务"); err != nil {
		t.Fatalf("re-click 打开文件和运行任务: %v", err)
	}
	tt.Frame()
	if err := tt.Click("确认开启"); err != nil {
		t.Fatalf("click 确认开启: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	lt := app.LocalTools.Peek()
	if !lt.AllowFileWrite || !lt.AllowOpenResource || !lt.AllowShellExec || !lt.ActionsUnifiedV220 {
		t.Fatalf("expected all 3 action flags + ActionsUnifiedV220 true after confirm, got %+v", lt)
	}
	if !tt.HasText("添加授权文件夹后即可读写本地文件与运行任务；打开网页与应用可直接生效") {
		t.Fatalf("expected zero-dir modalWell hint when unified actions enabled with 0 dirs, texts=%v", tt.Texts())
	}

	// Toggle OFF -> immediately disables all 3 flags with zero confirmation modal.
	if err := tt.Click("打开文件和运行任务"); err != nil {
		t.Fatalf("toggle OFF 打开文件和运行任务: %v", err)
	}
	tt.Frame()
	if tt.HasText("开启「打开文件和运行任务」？") {
		t.Fatalf("toggling OFF must NOT open confirmation modal")
	}
	ltOff := app.LocalTools.Peek()
	if ltOff.AllowFileWrite || ltOff.AllowOpenResource || ltOff.AllowShellExec || !ltOff.ActionsUnifiedV220 {
		t.Fatalf("expected all 3 action flags false and ActionsUnifiedV220=true after toggle OFF, got %+v", ltOff)
	}
	assertNoReactiveDiagnostics(t, tt)
}

// Module 4: Sidebar footer RBAC matrix (expanded + 92px compact rail) & independent Connections modal
// with on-demand load, nested child modal z-order, and single-layer Esc dismissal.
func TestV220_Module4_FooterRBACMatrixAndIndependentConnectionsModal(t *testing.T) {
	var overviewCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/connectors" {
			overviewCalls.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{
				OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
					{AppID: "app-cal", SourceKey: "oauth:app-cal", Name: "企业日历", Description: "同步团队日程", Status: protocol.OAuthStatusConnected, AccountLabel: "zane@corp.com"},
				},
				PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 5},
			}))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v220_m4.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-m4", sec, srv.Client())
	_ = client.SetTokens("tok-m4", time.Now().Add(time.Hour), "ref-m4")
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-norm", Email: "norm@fairy.test", Nickname: "NormalUser",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "b1", UserID: "u-norm", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("b1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 860)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// 1. Expanded footer for normal RoleUser: left 设置 + right ONLY 连接 (NO gear, NO 管理后台)
	if _, ok := tt.Find("连接"); !ok {
		t.Fatalf("expected 连接 button in expanded sidebar footer for RoleUser")
	}
	if _, ok := tt.Find("打开设置"); ok {
		t.Fatalf("normal RoleUser expanded footer must NOT have redundant gear button 打开设置")
	}
	if _, ok := tt.Find("管理后台"); ok {
		t.Fatalf("normal RoleUser expanded footer must NOT show 管理后台")
	}

	// 2. Expanded footer for RoleOwner: 管理后台 immediately left of 连接
	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-own", Email: "own@fairy.test", Nickname: "Owner",
		Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
	})
	app.AdminUsers.Set([]protocol.UserDTO{
		{ID: "u-pending", Email: "p@fairy.test", Nickname: "Pending", Status: protocol.UserStatusPending},
	})
	tt.Frame()
	adminRect, okA := tt.Find("管理后台")
	connRect, okC := tt.Find("连接")
	if !okA || !okC {
		t.Fatalf("expected both 管理后台 and 连接 in expanded footer for Owner, okA=%v okC=%v", okA, okC)
	}
	if adminRect.X >= connRect.X {
		t.Fatalf("expected 管理后台 left of 连接, got admin.X=%.1f conn.X=%.1f", adminRect.X, connRect.X)
	}

	// 3. Clicking 连接 opens independent Connections modal and loads overview on demand
	if err := tt.Click("连接"); err != nil {
		t.Fatalf("click 连接: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if overviewCalls.Load() >= 1 && tt.HasText("企业日历") && tt.HasText("已连接 1 项") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sh.ConnectionsModalOpen.Peek() || overviewCalls.Load() == 0 || !tt.HasText("企业日历") {
		t.Fatalf("expected independent Connections modal opened with on-demand overview, open=%v calls=%d texts=%v",
			sh.ConnectionsModalOpen.Peek(), overviewCalls.Load(), tt.Texts())
	}

	// 4. Nested child modal "+ 添加连接" + single-layer Esc dismissal (outer modal stays open!)
	if err := tt.Click("+ 添加连接"); err != nil {
		t.Fatalf("click + 添加连接: %v", err)
	}
	tt.Frame()
	if !tt.HasText("添加自定义连接") {
		t.Fatalf("expected nested 添加自定义连接 modal open, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	if tt.HasText("添加自定义连接") {
		t.Fatalf("first Esc must close nested 添加自定义连接 modal")
	}
	if !sh.ConnectionsModalOpen.Peek() || !tt.HasText("企业日历") {
		t.Fatalf("first Esc must keep outer Connections modal open!")
	}

	// 5. Nested Disconnect alert + single-layer Esc dismissal
	if err := tt.Click("断开"); err != nil {
		t.Fatalf("click 断开: %v", err)
	}
	tt.Frame()
	if !tt.HasText("断开与「企业日历」的连接？") {
		t.Fatalf("expected nested disconnect alert open, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	if tt.HasText("断开与「企业日历」的连接？") || !sh.ConnectionsModalOpen.Peek() {
		t.Fatalf("Esc on disconnect alert must close ONLY alert and preserve outer Connections modal")
	}

	// 6. Final Esc closes outer Connections modal cleanly
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	if sh.ConnectionsModalOpen.Peek() {
		t.Fatalf("second Esc must close outer Connections modal")
	}
	assertNoReactiveDiagnostics(t, tt)
}

// Module 5: Admin OAuth icon upload (zero dirty write on Cancel, sequential create + PUT icon on Save),
// SQLite persistent icon cache + ETag 304 hit, and 4-place icon/fallback rendering.
func TestV220_Module5_OAuthIconUploadZeroDirtyWriteCacheETagAndFourPlaces(t *testing.T) {
	validPNG := makeTestPNGBytes(t, 16, 16, color.RGBA{R: 32, G: 128, B: 240, A: 255})
	tmpDir := t.TempDir()
	validIconPath := filepath.Join(tmpDir, "app_logo.png")
	if err := os.WriteFile(validIconPath, validPNG, 0o600); err != nil {
		t.Fatalf("write valid png: %v", err)
	}
	badSVGPath := filepath.Join(tmpDir, "bad.svg")
	if err := os.WriteFile(badSVGPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o600); err != nil {
		t.Fatalf("write bad svg: %v", err)
	}

	var (
		mu             sync.Mutex
		order          []string
		iconPutCalls   atomic.Int32
		iconGetCalls   atomic.Int32
		icon304Replies atomic.Int32
		uploadedBytes  []byte
		uploadedCT     string
		storedETag     = `"etag-icon-v1"`
		apps           []protocol.AdminOAuthConnectorAppDTO
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/oauth-apps":
			var req protocol.UpsertAdminOAuthConnectorAppRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			isEn := true
			if req.IsEnabled != nil {
				isEn = *req.IsEnabled
			}
			appDTO := protocol.AdminOAuthConnectorAppDTO{
				ID:             "app-new-1",
				Name:           req.Name,
				Description:    req.Description,
				MCPEndpointURL: req.MCPEndpointURL,
				IsEnabled:      isEn,
			}
			mu.Lock()
			order = append(order, "create_app")
			apps = []protocol.AdminOAuthConnectorAppDTO{appDTO}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(appDTO))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/oauth-apps/app-new-1/icon":
			raw, _ := io.ReadAll(r.Body)
			iconPutCalls.Add(1)
			now := time.Now().UTC()
			mu.Lock()
			order = append(order, "put_icon")
			uploadedBytes = raw
			uploadedCT = r.Header.Get("Content-Type")
			if len(apps) > 0 {
				apps[0].IconURL = "/v1/connectors/oauth-apps/app-new-1/icon?v=1"
				apps[0].IconUpdatedAt = &now
			}
			ret := apps[0]
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(ret))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/oauth-apps":
			mu.Lock()
			list := append([]protocol.AdminOAuthConnectorAppDTO(nil), apps...)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminOAuthAppsResponse{Apps: list}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors/oauth-apps/app-new-1/icon":
			iconGetCalls.Add(1)
			if r.Header.Get("If-None-Match") == storedETag {
				icon304Replies.Add(1)
				w.Header().Set("ETag", storedETag)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", storedETag)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(validPNG)
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	dbPath := filepath.Join(t.TempDir(), "v220_m5.db")
	st, err := model.OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-m5", sec, srv.Client())
	_ = client.SetTokens("tok-m5", time.Now().Add(time.Hour), "ref-m5")
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	var nextPicked atomic.Value
	nextPicked.Store(badSVGPath)
	sh.PickConnectorIconFile = func() (string, error) {
		p, _ := nextPicked.Load().(string)
		return p, nil
	}

	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner",
		Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "b1", UserID: "u-owner", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("b1")
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabConnections)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 960)
	tt.Frame()

	// 1. Open Create OAuth App modal -> reject SVG locally, stage valid PNG, Cancel -> 0 HTTP icon calls!
	if err := tt.Click("+ 添加连接器应用"); err != nil {
		t.Fatalf("click + 添加连接器应用: %v", err)
	}
	tt.Frame()
	if err := tt.Click("选择图片"); err != nil {
		t.Fatalf("click 选择图片 (SVG): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("PNG、JPEG 或 WebP") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("PNG、JPEG 或 WebP") {
		t.Fatalf("expected SVG rejection inline error, texts=%v", tt.Texts())
	}

	nextPicked.Store(validIconPath)
	if err := tt.Click("选择图片"); err != nil {
		t.Fatalf("click 选择图片 (PNG): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("更换图片") && tt.HasText("清除") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("更换图片") || !tt.HasText("清除") {
		t.Fatalf("expected 更换图片 & 清除 after staging PNG, texts=%v", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click 取消: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	if iconPutCalls.Load() != 0 {
		t.Fatalf("Cancel must NOT send any PUT icon request (zero dirty write), got %d", iconPutCalls.Load())
	}

	// 2. Re-open, fill form + stage valid PNG + click 保存 -> sequential create_app then put_icon!
	if err := tt.Click("+ 添加连接器应用"); err != nil {
		t.Fatalf("re-open + 添加连接器应用: %v", err)
	}
	tt.Frame()
	if err := tt.Click("选择图片"); err != nil {
		t.Fatalf("stage valid PNG: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("更换图片") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err := tt.Click("连接器应用名称"); err != nil {
		t.Fatalf("focus name: %v", err)
	}
	tt.Type("Linear")
	if err := tt.Click("连接器服务地址"); err != nil {
		t.Fatalf("focus endpoint: %v", err)
	}
	tt.Type("https://mcp.linear.app/mcp")
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(25 * time.Millisecond)
		if iconPutCalls.Load() == 1 && !sh.HasBlockingModalOpen() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotOrder := append([]string(nil), order...)
	gotBytes := append([]byte(nil), uploadedBytes...)
	gotCT := uploadedCT
	mu.Unlock()
	if len(gotOrder) != 2 || gotOrder[0] != "create_app" || gotOrder[1] != "put_icon" {
		t.Fatalf("expected sequential [create_app, put_icon], got %v", gotOrder)
	}
	if gotCT != "image/png" || !bytes.Equal(gotBytes, validPNG) {
		t.Fatalf("unexpected uploaded icon payload ct=%q len=%d", gotCT, len(gotBytes))
	}

	// 3. SQLite cache persistence (cold start) + ClearConnectorIconCache full wipe + ETag 304 hit
	iconURL := "/v1/connectors/oauth-apps/app-new-1/icon?v=1"
	if err := st.SaveConnectorIcon("app-new-1", iconURL, storedETag, validPNG); err != nil {
		t.Fatalf("SaveConnectorIcon: %v", err)
	}
	coldApp := model.NewAppState(st, client, sec)
	defer coldApp.Shutdown()
	// Cold start hydrates from SQLite immediately without blocking; then test ETag 304 directly via client.
	if cached, ok := coldApp.CachedConnectorIconBytes("app-new-1", iconURL); !ok || !bytes.Equal(cached, validPNG) {
		t.Fatalf("expected SQLite persisted icon hydrated on cold start, ok=%v len=%d", ok, len(cached))
	}
	_, _, _, notMod, err := client.FetchConnectorIcon(context.Background(), "app-new-1", iconURL, storedETag)
	if err != nil || !notMod || icon304Replies.Load() != 1 {
		t.Fatalf("expected ETag 304 Not Modified hit, err=%v notMod=%v 304s=%d", err, notMod, icon304Replies.Load())
	}
	// ClearConnectorIconCache wipes both memory and SQLite (P0-1)
	coldApp.ClearConnectorIconCache()
	if _, ok := coldApp.CachedConnectorIconBytes("app-new-1", iconURL); ok {
		t.Fatalf("expected ClearConnectorIconCache to clear memory + SQLite cache")
	}

	// 4. Verify neutral fallback initial rendering (uppercase first rune) in Approval Card (18x18)
	sh.ActiveRoute.Set(RouteChat)
	app.Messages.Set([]protocol.MessageDTO{
		{
			ID:        "m-1",
			BotID:     "b1",
			Seq:       1,
			Role:      protocol.MessageRoleAssistant,
			Content:   "需要授权",
			Status:    protocol.MessageStatusAwaitingApproval,
			CreatedAt: time.Now(),
			Approvals: []protocol.ToolApprovalDTO{
				{
					ID:           "ap-oauth-1",
					BotID:        "b1",
					MessageID:    "m-1",
					Source:       protocol.ToolApprovalSourceChat,
					SourceKey:    "oauth:app-fallback",
					ServiceLabel: "github",
					HumanTitle:   "创建 Pull Request",
					RiskLevel:    protocol.ToolApprovalRiskWrite,
					Status:       protocol.ToolApprovalPending,
					ExpiresAt:    time.Now().Add(5 * time.Minute),
				},
			},
		},
	})
	tt.Frame()
	if !tt.HasText("G") {
		t.Fatalf("expected uppercase neutral fallback initial 'G' for OAuth approval 'github', texts=%v", tt.Texts())
	}
	assertNoReactiveDiagnostics(t, tt)
}

// Module 6: Independent Search modal 4 entry points (including compact rail 🔍 without expanding!),
// 200ms debounced SearchMessages, Markdown-stripped hits, JumpToMessage, clear ×, and Cmd+F chat search intact.
func TestV220_Module6_IndependentSearchModalFourEntriesDebounceAndJump(t *testing.T) {
	var (
		mu          sync.Mutex
		searchTerms []string
	)
	now := time.Now().UTC()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/search/messages":
			q := r.URL.Query().Get("q")
			mu.Lock()
			searchTerms = append(searchTerms, q)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SearchMessagesResponse{
				Hits: []protocol.SearchMessageHitDTO{
					{
						BotName: "发布助手",
						Snippet: "**生产发布**已完成 `v2.20` [详情](https://fairy.test/rel)",
						Message: protocol.MessageDTO{
							ID:        "msg-deploy-42",
							BotID:     "bot-2",
							Seq:       42,
							Role:      protocol.MessageRoleAssistant,
							Content:   "**生产发布**已完成 `v2.20`",
							Status:    protocol.MessageStatusCompleted,
							CreatedAt: now,
						},
					},
				},
			}))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/bots/bot-2/messages"):
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMessagesResponse{
				Messages: []protocol.MessageDTO{
					{ID: "msg-deploy-42", BotID: "bot-2", Seq: 42, Role: protocol.MessageRoleAssistant, Content: "生产发布已完成", Status: protocol.MessageStatusCompleted, CreatedAt: now},
				},
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v220_m6.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-m6", sec, srv.Client())
	_ = client.SetTokens("tok-m6", time.Now().Add(time.Hour), "ref-m6")
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	app.CurrentUser.Set(&protocol.UserDTO{
		ID: "u-m6", Email: "m6@fairy.test", Nickname: "Zane",
		Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-m6", Name: "Fairy", IsDefault: true, LastMessagePreview: "**欢迎**使用 Fairy", LastMessageAt: &now},
		{ID: "bot-2", UserID: "u-m6", Name: "发布助手", LastMessagePreview: "上次发布正常", LastMessageAt: &now},
	})
	app.SelectedBotID.Set("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 860)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Frame()

	// Entry 1: Expanded sidebar 搜索 button
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("click expanded 搜索: %v", err)
	}
	tt.Frame()
	if !sh.PaletteState.Open.Peek() {
		t.Fatalf("expected Search modal open from expanded sidebar 搜索 button")
	}
	if tt.HasText("搜索助手输入框") {
		t.Fatalf("inline sidebar search bar must be completely removed")
	}
	// Empty state sections & bottom hint bar
	for _, want := range []string{"最近活跃助手", "快捷操作", "连接", "↑↓ 选择 · ↵ 打开 · Esc 关闭", "⌘K · ⌘⇧F"} {
		if !tt.HasText(want) {
			t.Fatalf("Search modal empty state missing %q, texts=%v", want, tt.Texts())
		}
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)

	// Entry 2: 92px compact rail 🔍 opens Search modal WITHOUT expanding sidebar!
	_ = app.SetSidebarCompact(true)
	tt.Advance(300 * time.Millisecond)
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("click compact rail 搜索: %v", err)
	}
	tt.Advance(100 * time.Millisecond)
	if !sh.PaletteState.Open.Peek() || !app.SidebarCompact.Peek() {
		t.Fatalf("compact rail 🔍 must open Search modal WITHOUT expanding rail, open=%v compact=%v",
			sh.PaletteState.Open.Peek(), app.SidebarCompact.Peek())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	_ = app.SetSidebarCompact(false)
	tt.Advance(300 * time.Millisecond)

	// Entry 3 & 4: Cmd+K and Cmd+Shift+F both open Search modal
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Frame()
	if !sh.PaletteState.Open.Peek() {
		t.Fatalf("Cmd+K must open Search modal")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)

	tt.Key(ui.Cmd|ui.Shift, ui.KeyF)
	tt.Frame()
	if !sh.PaletteState.Open.Peek() {
		t.Fatalf("Cmd+Shift+F must open Search modal")
	}

	// Debounce test: rapid edits within 200ms fire strictly 1 backend SearchMessages call for the final query!
	sh.PaletteState.Query.Set("de")
	tt.Advance(40 * time.Millisecond)
	sh.PaletteState.Query.Set("dep")
	tt.Advance(40 * time.Millisecond)
	sh.PaletteState.Query.Set("deploy")
	tt.Advance(250 * time.Millisecond)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("历史消息") && tt.HasText("生产发布已完成 v2.20 详情") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	terms := append([]string(nil), searchTerms...)
	mu.Unlock()
	if len(terms) != 1 || terms[0] != "deploy" {
		t.Fatalf("expected 200ms debounce to emit strictly 1 SearchMessages call for 'deploy', got %v", terms)
	}
	if !tt.HasText("生产发布已完成 v2.20 详情") || tt.HasText("**生产发布**") {
		t.Fatalf("expected Markdown-stripped snippet in Search modal, texts=%v", tt.Texts())
	}

	// Clicking the history hit jumps to bot-2 and closes Search modal
	if err := tt.Click("生产发布已完成 v2.20 详情"); err != nil {
		t.Fatalf("click history message hit: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(25 * time.Millisecond)
		if !sh.PaletteState.Open.Peek() && app.SelectedBotID.Peek() == "bot-2" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if sh.PaletteState.Open.Peek() || app.SelectedBotID.Peek() != "bot-2" {
		t.Fatalf("expected JumpToMessage to switch to bot-2 and close modal, open=%v bot=%s",
			sh.PaletteState.Open.Peek(), app.SelectedBotID.Peek())
	}

	// Cmd+F in-chat search capsule remains intact
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Advance(220 * time.Millisecond)
	if !sh.ChatSearchOpen.Peek() {
		t.Fatalf("Cmd+F in-chat search capsule must remain intact")
	}
	assertNoReactiveDiagnostics(t, tt)
}

// Module 7: Sidebar Markdown stripping, V6.2 enlarged geometry (44/58/54/58/46),
// 248px & 260px 3-col non-overflow verification, AND static guard asserting zero raw dialogs.
func TestV220_Module7_SidebarEnlargementMarkdownStrippingAndZeroRawDialogs(t *testing.T) {
	// 1. StripMarkdownForPreview preservation & cleanup
	if got := textutil.StripMarkdownForPreview("[图片] **架构图** `v2.20`"); got != "[图片] 架构图 v2.20" {
		t.Fatalf("unexpected stripped preview with [图片]: %q", got)
	}
	if got := textutil.StripMarkdownForPreview("变量名 user_profile_id 已更新"); got != "变量名 user_profile_id 已更新" {
		t.Fatalf("snake_case must be preserved intact, got %q", got)
	}

	// 2. Pinned grid geometry at 248px & 260px: 3 columns, 54px avatar, zero overflow!
	if cols, box := pinnedGridLayout(247, 3); cols != 2 || box != 58 {
		t.Fatalf("pinnedGridLayout(247, 3) = (%d, %.0f), want (2, 58)", cols, box)
	}
	if cols, box := pinnedGridLayout(248, 3); cols != 3 || box != 54 {
		t.Fatalf("pinnedGridLayout(248, 3) = (%d, %.0f), want (3, 54)", cols, box)
	}
	if cols, box := pinnedGridLayout(260, 3); cols != 3 || box != 54 {
		t.Fatalf("pinnedGridLayout(260, 3) = (%d, %.0f), want (3, 54)", cols, box)
	}

	now := time.Now().UTC()
	bots := []protocol.BotDTO{
		{ID: "p1", UserID: "u1", Name: "置顶一", IsPinned: true, PinnedOrder: 0, LastMessageAt: &now},
		{ID: "p2", UserID: "u1", Name: "置顶二", IsPinned: true, PinnedOrder: 1, LastMessageAt: &now},
		{ID: "p3", UserID: "u1", Name: "置顶三", IsPinned: true, PinnedOrder: 2, LastMessageAt: &now},
		{ID: "r1", UserID: "u1", Name: "常规助手", LastMessagePreview: "### 标题\n**粗体**与 `inline_code` [链接](https://a.b) snake_case_val", LastMessageAt: &now},
	}

	for _, sbWidth := range []float32{248, 260} {
		sh := newTestShell(t)
		sh.PlatformOS = "darwin"
		sh.App.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
		sh.App.Gate.Set(model.GateReady)
		sh.App.Bots.Set(bots)
		sh.App.SelectedBotID.Set("p1")
		sh.App.SidebarWidth.Set(sbWidth)

		tt := ui.NewTester(func() { renderRootView(sh) }, 1280, 860)
		tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
		tt.Advance(260 * time.Millisecond)

		sbRect, ok := tt.Find("左侧边栏")
		if !ok {
			t.Fatalf("sidebar not found at width %.0f", sbWidth)
		}
		var prevRight float32
		var firstY float32
		for idx, lbl := range []string{"置顶助手 置顶一", "置顶助手 置顶二", "置顶助手 置顶三"} {
			r, ok := tt.Find(lbl)
			if !ok {
				t.Fatalf("pinned tile %q missing at %.0fpx", lbl, sbWidth)
			}
			if r.W < 66 {
				t.Fatalf("pinned tile %q too narrow (%.1fpx) for 54px avatar at %.0fpx", lbl, r.W, sbWidth)
			}
			if r.X < sbRect.X || r.X+r.W > sbRect.X+sbRect.W+0.5 {
				t.Fatalf("pinned tile %q overflows %.0fpx sidebar: tile=%+v sb=%+v", lbl, sbWidth, r, sbRect)
			}
			if idx == 0 {
				firstY = r.Y
			} else {
				if r.Y-firstY > 2 || firstY-r.Y > 2 {
					t.Fatalf("expected all 3 pinned tiles on 1 row at %.0fpx, tile %d Y=%.1f vs %.1f", sbWidth, idx, r.Y, firstY)
				}
				if r.X < prevRight-0.5 {
					t.Fatalf("pinned tile %q overlaps previous tile at %.0fpx", lbl, sbWidth)
				}
			}
			prevRight = r.X + r.W
		}

		// Markdown stripped cleanly in sidebar row preview while preserving snake_case_val!
		if !tt.HasText("标题 粗体与 inline_code 链接 snake_case_val") {
			t.Fatalf("expected stripped pure-text preview in sidebar row, texts=%v", tt.Texts())
		}
		if tt.HasText("###") || tt.HasText("**粗体**") || tt.HasText("https://a.b") {
			t.Fatalf("raw Markdown syntax leaked in sidebar row preview, texts=%v", tt.Texts())
		}
		assertNoReactiveDiagnostics(t, tt)
	}

	// 3. Static scan: ZERO raw ui.Dialog(, ui.AlertDialog(, or platformAlertDialog( in non-test desktop/*.go!
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir(.): %v", err)
	}
	forbiddenCalls := []string{"ui.Dialog(", "ui.AlertDialog(", "platformAlertDialog("}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		src := string(raw)
		for _, tok := range forbiddenCalls {
			if strings.Contains(src, tok) {
				t.Fatalf("FORBIDDEN raw dialog primitive %q found in %s; must use fairyModal/fairyAlert from modal_primitives.go", tok, name)
			}
		}
	}
}

// --- V2.20 R2 Regression Tests (P1-3, P1-4, P1-5, P1-6, P2-1, P2-2, P2-3, P2-6) ---

// P1-3: Same-account CurrentUser pointer refresh must NOT close ConnectionsModal or cancel
// pending OAuth flow; real account switch or logout MUST close it immediately.
func TestV220_R2_P1_3_ConnectionsModalSameAccountRefreshKeepsOpenAndOAuth(t *testing.T) {
	oauthStarted := make(chan struct{})
	releaseOAuth := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/connectors/oauth/app-1/start":
			select {
			case <-oauthStarted:
			default:
				close(oauthStarted)
			}
			<-releaseOAuth
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.StartOAuthResponse{
				AuthorizeURL: "https://auth.example.com/authorize?state=ok",
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{
				OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
					{AppID: "app-1", Name: "Linear", Status: protocol.OAuthStatusNeedsReauth},
				},
			}))
		}
	}))
	defer srv.Close()
	defer close(releaseOAuth)

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "r2_p1_3.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-p1-3", sec, srv.Client())
	_ = client.SetTokens("tok-p1-3", time.Now().Add(time.Hour), "ref-p1-3")
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	sh.OpenExternalURL = func(string) error { return nil }
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "Alice", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "b1", UserID: "u-1", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("b1")
	app.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
		OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
			{AppID: "app-1", Name: "Linear", Status: protocol.OAuthStatusNeedsReauth},
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 860)
	tt.Frame()

	sh.ConnectionsModalOpen.Set(true)
	tt.Frame()

	// Click "重新连接" to enter pending OAuth state
	if err := tt.Click("重新连接"); err != nil {
		t.Fatalf("click 重新连接: %v", err)
	}
	tt.Frame()
	select {
	case <-oauthStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for OAuth start")
	}
	if !tt.HasText("授权中…") {
		t.Fatalf("expected 授权中… while OAuth in flight, texts=%v", tt.Texts())
	}

	// Same-account CurrentUser pointer refresh (e.g. SSE user_updated / profile edit)
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "Alice Renamed", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	tt.Frame()
	if !sh.ConnectionsModalOpen.Peek() {
		t.Fatalf("same-account CurrentUser refresh must NOT close ConnectionsModal")
	}
	if !tt.HasText("授权中…") {
		t.Fatalf("same-account CurrentUser refresh must NOT cancel pending OAuth, texts=%v", tt.Texts())
	}

	// Real account switch (u-1 -> u-2) MUST immediately close ConnectionsModal and cancel pending OAuth
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-2", Email: "u2@fairy.test", Nickname: "Bob", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	tt.Advance(200 * time.Millisecond)
	if sh.ConnectionsModalOpen.Peek() {
		t.Fatalf("account switch must close ConnectionsModal")
	}
	assertNoReactiveDiagnostics(t, tt)
}

// P1-4: Nested mcpModal inside ConnectionsModal must close cleanly even while Saving==true
// (no Saving-guard bounce-back, zero modalDepthByCtx leak) on GateDisabled, account switch, or outer close.
func TestV220_R2_P1_4_NestedMCPModalCloseOnSavingGateAndOuterClose(t *testing.T) {
	for _, trigger := range []string{"GateDisabled", "AccountSwitch", "OuterClose"} {
		t.Run(trigger, func(t *testing.T) {
			postStarted := make(chan struct{})
			releasePost := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost && r.URL.Path == "/v1/connections/mcp-servers" {
					select {
					case <-postStarted:
					default:
						close(postStarted)
					}
					<-releasePost
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.MCPServerDTO{ID: "m1", Name: "Custom"}))
					return
				}
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{
					PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
				}))
			}))
			defer srv.Close()
			defer close(releasePost)

			st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "p1_4_"+trigger+".db"))
			if err != nil {
				t.Fatalf("OpenLocalStore: %v", err)
			}
			defer st.Close()
			sec := model.NewMemorySecretStore()
			client := model.NewClient(srv.URL, "dev-p1-4", sec, srv.Client())
			_ = client.SetTokens("tok-p1-4", time.Now().Add(time.Hour), "ref-p1-4")
			app := model.NewAppState(st, client, sec)
			defer app.Shutdown()

			sh := NewShellUI(app)
			sh.PlatformOS = "darwin"
			app.CurrentUser.Set(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "Alice", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
			app.Gate.Set(model.GateReady)
			app.Bots.Set([]protocol.BotDTO{{ID: "b1", UserID: "u-1", Name: "Fairy", IsDefault: true}})
			app.SelectedBotID.Set("b1")
			app.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
				PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
			})

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1280, 860)
			tt.Frame()

			sh.ConnectionsModalOpen.Set(true)
			tt.Frame()
			if err := tt.Click("+ 添加连接"); err != nil {
				t.Fatalf("click + 添加连接: %v", err)
			}
			tt.Frame()
			if err := tt.Click("连接名称"); err != nil {
				t.Fatalf("focus 连接名称: %v", err)
			}
			tt.Type("MyService")
			if err := tt.Click("服务地址"); err != nil {
				t.Fatalf("focus endpoint: %v", err)
			}
			tt.Type("https://mcp.example.com/mcp")
			tt.Frame()
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("click 保存: %v", err)
			}
			tt.Frame()
			select {
			case <-postStarted:
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for MCP save POST")
			}
			tt.Frame()
			if !tt.HasText("保存中…") {
				t.Fatalf("expected 保存中… active while POST blocked, texts=%v", tt.Texts())
			}

			switch trigger {
			case "GateDisabled":
				app.Gate.Set(model.GateDisabled)
			case "AccountSwitch":
				app.CurrentUser.Set(&protocol.UserDTO{ID: "u-2", Email: "u2@fairy.test", Nickname: "Bob", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
			case "OuterClose":
				sh.ConnectionsModalOpen.Set(false)
			}
			tt.Advance(250 * time.Millisecond)

			if sh.ConnectionsModalOpen.Peek() {
				t.Fatalf("%s: outer ConnectionsModal must be closed", trigger)
			}
			if tt.HasText("添加自定义连接") || tt.HasText("保存中…") {
				t.Fatalf("%s: nested mcpModal must be closed without Saving-guard bounce-back, texts=%v", trigger, tt.Texts())
			}
			sh.modalDepthMu.Lock()
			depth := sh.modalDepthByCtx[uiCtx]
			sh.modalDepthMu.Unlock()
			if depth != 0 {
				t.Fatalf("%s: expected modalDepthByCtx == 0 (no leak), got %d", trigger, depth)
			}
			assertNoReactiveDiagnostics(t, tt)
		})
	}
}

// P1-5 & P2-2: Legacy partial permissions show direct "关闭全部遗留权限" revoke button that
// disables all 3 flags without ever triggering AllowShellExec=true; same-account CurrentUser
// refresh does NOT dismiss actions confirmation dialog.
func TestV220_R2_P1_5_And_P2_2_LegacyPartialRevokeAndSameAccountConfirmPersistence(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.CurrentUser.Set(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "Alice", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.Gate.Set(model.GateReady)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabLocalTools)

	legacy := model.DefaultLocalToolsConfig()
	legacy.AllowOpenResource = true
	legacy.AllowFileWrite = false
	legacy.AllowShellExec = false
	legacy.ActionsUnifiedV220 = false
	_ = sh.App.UpdateLocalToolsConfig(func(c *model.LocalToolsConfig) { *c = legacy })

	var sawShellTrue atomic.Bool
	tt := ui.NewTester(func() {
		ui.Watch(func() bool { return sh.App.LocalTools.Get().AllowShellExec }, func(v, _ bool) {
			if v {
				sawShellTrue.Store(true)
			}
		})
		renderRootView(sh)
	}, 1280, 860)
	tt.Frame()

	// P2-2: Opening confirmation modal and receiving same-account CurrentUser refresh must keep dialog open
	if err := tt.Click("打开文件和运行任务"); err != nil {
		t.Fatalf("click switch: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("开启「打开文件和运行任务」？") {
		t.Fatalf("expected confirmation dialog open, texts=%v", tt.Texts())
	}
	sh.App.CurrentUser.Set(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "Alice Refreshed", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	tt.Frame()
	if !tt.HasText("开启「打开文件和运行任务」？") {
		t.Fatalf("same-account CurrentUser refresh must NOT dismiss confirmation modal")
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("cancel dialog: %v", err)
	}
	tt.Advance(200 * time.Millisecond)

	// P1-5: Click "关闭全部遗留权限" directly without escalating AllowShellExec
	if !tt.HasText("关闭全部遗留权限") {
		t.Fatalf("expected 关闭全部遗留权限 button in legacy partial banner, texts=%v", tt.Texts())
	}
	if err := tt.Click("关闭全部遗留权限"); err != nil {
		t.Fatalf("click 关闭全部遗留权限: %v", err)
	}
	tt.Frame()

	after := sh.App.LocalTools.Peek()
	if after.AllowOpenResource || after.AllowFileWrite || after.AllowShellExec || !after.ActionsUnifiedV220 {
		t.Fatalf("expected all 3 action flags false + ActionsUnifiedV220=true, got %+v", after)
	}
	if sawShellTrue.Load() {
		t.Fatalf("AllowShellExec MUST NEVER transition to true during legacy partial revocation")
	}
	if tt.HasText("关闭全部遗留权限") {
		t.Fatalf("legacy partial notice should disappear after revocation")
	}
	assertNoReactiveDiagnostics(t, tt)
}

// P1-6 & P2-3: ConnectionsModal first-open failure shows error + 重试 button and recovers on retry;
// initial focus does NOT land on × (Space/Enter do not accidentally close modal, Esc closes it).
func TestV220_R2_P1_6_And_P2_3_ConnectionsModalErrorRetryAndInitialFocus(t *testing.T) {
	var failFirst atomic.Bool
	failFirst.Store(true)
	var getCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/connectors" {
			getCalls.Add(1)
			if failFirst.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": "INTERNAL_ERROR", "message": "服务暂时不可用"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{
				OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
					{AppID: "app-lin", Name: "Linear", Status: protocol.OAuthStatusNotConnected},
				},
			}))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "p1_6_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-p1-6-ui", sec, srv.Client())
	_ = client.SetTokens("tok-p1-6-ui", time.Now().Add(time.Hour), "ref-p1-6-ui")
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "Alice", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "b1", UserID: "u-1", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("b1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 860)
	tt.Frame()

	sh.OpenConnectionsModal()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("重试") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("加载连接状态失败") || !tt.HasText("重试") {
		t.Fatalf("expected error message + 重试 button on initial load failure, texts=%v", tt.Texts())
	}
	if tt.HasText("正在加载连接状态…") {
		t.Fatalf("must NOT remain stuck on loading text after error")
	}

	// P2-3: Space and Enter right after opening must NOT close the modal (focus not on ×)
	tt.Key(0, ui.KeySpace)
	tt.Key(0, ui.KeyEnter)
	tt.Advance(50 * time.Millisecond)
	if !sh.ConnectionsModalOpen.Peek() {
		t.Fatalf("P2-3: Space/Enter immediately after opening ConnectionsModal must NOT dismiss it")
	}

	// Retry recovers and renders Linear connector
	failFirst.Store(false)
	if err := tt.Click("重试"); err != nil {
		t.Fatalf("click 重试: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("Linear") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("Linear") || tt.HasText("加载连接状态失败") {
		t.Fatalf("expected Linear rendered after retry, texts=%v", tt.Texts())
	}
	if getCalls.Load() < 2 {
		t.Fatalf("expected at least 2 GET /v1/connectors calls, got %d", getCalls.Load())
	}

	// Esc still closes ConnectionsModal
	tt.Key(0, ui.KeyEscape)
	tt.Advance(200 * time.Millisecond)
	if sh.ConnectionsModalOpen.Peek() {
		t.Fatalf("Esc must still close ConnectionsModal")
	}
	assertNoReactiveDiagnostics(t, tt)
}

// P2-1: Leaving GateReady and switching accounts reset SettingsTab, AdminTab, PaletteState.Open, and GlobalSearchHits.
func TestV220_R2_P2_1_ResetTransientTabsAndSearchOnGateAndAccountSwitch(t *testing.T) {
	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.CurrentUser.Set(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "Alice", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	sh.App.Gate.Set(model.GateReady)

	tt := ui.NewTester(func() { renderRootView(sh) }, 1280, 860)
	tt.Frame()

	// Dirty state before Gate leave
	sh.SettingsTab.Set(SettingsTabLocalTools)
	sh.AdminTab.Set(AdminTabUsers)
	sh.PaletteState.Open.Set(true)
	sh.GlobalSearchHits.Set([]protocol.SearchMessageHitDTO{{BotName: "B1", Snippet: "hit"}})
	tt.Frame()

	sh.App.Gate.Set(model.GateLogin)
	tt.Frame()
	if sh.SettingsTab.Peek() != SettingsTabGeneral || sh.AdminTab.Peek() != AdminTabModels || sh.PaletteState.Open.Peek() || len(sh.GlobalSearchHits.Peek()) != 0 {
		t.Fatalf("Gate leave did not reset tabs/palette/search: settings=%d admin=%d pal=%v hits=%d",
			sh.SettingsTab.Peek(), sh.AdminTab.Peek(), sh.PaletteState.Open.Peek(), len(sh.GlobalSearchHits.Peek()))
	}

	// Restore and dirty state before cross-account switch
	sh.App.Gate.Set(model.GateReady)
	sh.SettingsTab.Set(SettingsTabUsage)
	sh.AdminTab.Set(AdminTabConnections)
	sh.PaletteState.Open.Set(true)
	sh.GlobalSearchHits.Set([]protocol.SearchMessageHitDTO{{BotName: "B1", Snippet: "hit"}})
	tt.Frame()

	sh.App.CurrentUser.Set(&protocol.UserDTO{ID: "u-2", Email: "u2@fairy.test", Nickname: "Bob", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	tt.Frame()
	if sh.SettingsTab.Peek() != SettingsTabGeneral || sh.AdminTab.Peek() != AdminTabModels || sh.PaletteState.Open.Peek() || len(sh.GlobalSearchHits.Peek()) != 0 {
		t.Fatalf("Account switch did not reset tabs/palette/search: settings=%d admin=%d pal=%v hits=%d",
			sh.SettingsTab.Peek(), sh.AdminTab.Peek(), sh.PaletteState.Open.Peek(), len(sh.GlobalSearchHits.Peek()))
	}
	assertNoReactiveDiagnostics(t, tt)
}

// P2-6a: readAndValidateConnectorIconFile rejects >2 MiB and >4096x4096 files,
// and OAuth create-succeeds + icon-upload-fails switches modal into edit mode so retry never duplicates app.
func TestV220_R2_P2_6_OAuthIconValidationLimitsAndCreateUploadFailRetry(t *testing.T) {
	// 1. Validate >2 MiB rejection
	tmpDir := t.TempDir()
	overSizePath := filepath.Join(tmpDir, "huge.png")
	if err := os.WriteFile(overSizePath, make([]byte, protocol.MaxConnectorIconBytes+128), 0o600); err != nil {
		t.Fatalf("write huge file: %v", err)
	}
	if _, _, err := readAndValidateConnectorIconFile(overSizePath); err == nil {
		t.Fatalf("expected >2 MiB file rejected by readAndValidateConnectorIconFile")
	}

	// 2. Validate >4096x4096 PNG dimension rejection (crafted minimal PNG header with 5000x5000 IHDR)
	overDimPath := filepath.Join(tmpDir, "huge_dim.png")
	overDimPNG := makePNGHeaderBytes(5000, 5000)
	if err := os.WriteFile(overDimPath, overDimPNG, 0o600); err != nil {
		t.Fatalf("write huge_dim.png: %v", err)
	}
	if _, _, err := readAndValidateConnectorIconFile(overDimPath); err == nil {
		t.Fatalf("expected >4096x4096 PNG rejected by readAndValidateConnectorIconFile")
	}

	// 3. OAuth create succeeds, icon PUT fails -> switches to edit mode, retry updates app + uploads icon (1 POST total!)
	validPNG := makeTestPNGBytes(t, 16, 16, color.RGBA{R: 32, G: 128, B: 240, A: 255})
	validIconPath := filepath.Join(tmpDir, "valid.png")
	if err := os.WriteFile(validIconPath, validPNG, 0o600); err != nil {
		t.Fatalf("write valid.png: %v", err)
	}

	var postCalls, putAppCalls, iconPutCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/oauth-apps":
			postCalls.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminOAuthConnectorAppDTO{
				ID:             "app-retry-1",
				Name:           "Notion",
				MCPEndpointURL: "https://mcp.notion.com/mcp",
				IsEnabled:      true,
			}))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/oauth-apps/app-retry-1":
			putAppCalls.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminOAuthConnectorAppDTO{
				ID:             "app-retry-1",
				Name:           "Notion",
				MCPEndpointURL: "https://mcp.notion.com/mcp",
				IsEnabled:      true,
			}))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/oauth-apps/app-retry-1/icon":
			n := iconPutCalls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": "INTERNAL_ERROR", "message": "图标存储暂时不可用"},
				})
				return
			}
			now := time.Now().UTC()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminOAuthConnectorAppDTO{
				ID:             "app-retry-1",
				Name:           "Notion",
				MCPEndpointURL: "https://mcp.notion.com/mcp",
				IsEnabled:      true,
				IconURL:        "/v1/connectors/oauth-apps/app-retry-1/icon?v=1",
				IconUpdatedAt:  &now,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/oauth-apps":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminOAuthAppsResponse{
				Apps: []protocol.AdminOAuthConnectorAppDTO{{ID: "app-retry-1", Name: "Notion", MCPEndpointURL: "https://mcp.notion.com/mcp", IsEnabled: true}},
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(tmpDir, "oauth_retry.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-oauth-retry", sec, srv.Client())
	_ = client.SetTokens("tok-retry", time.Now().Add(time.Hour), "ref-retry")
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	sh.PickConnectorIconFile = func() (string, error) { return validIconPath, nil }
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{{ID: "b1", UserID: "u-owner", Name: "Fairy", IsDefault: true}})
	app.SelectedBotID.Set("b1")
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabConnections)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 960)
	tt.Frame()

	if err := tt.Click("+ 添加连接器应用"); err != nil {
		t.Fatalf("click + 添加连接器应用: %v", err)
	}
	tt.Frame()
	if err := tt.Click("选择图片"); err != nil {
		t.Fatalf("click 选择图片: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("更换图片") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err := tt.Click("连接器应用名称"); err != nil {
		t.Fatalf("focus name: %v", err)
	}
	tt.Type("Notion")
	if err := tt.Click("连接器服务地址"); err != nil {
		t.Fatalf("focus endpoint: %v", err)
	}
	tt.Type("https://mcp.notion.com/mcp")
	tt.Frame()

	// First Save: POST succeeds, PUT icon fails -> modal stays open in edit mode!
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("first click 保存: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("编辑连接器应用") && iconPutCalls.Load() == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if postCalls.Load() != 1 || iconPutCalls.Load() != 1 || !tt.HasText("编辑连接器应用") {
		t.Fatalf("expected modal switched to edit mode after icon upload failure; post=%d iconPut=%d texts=%v",
			postCalls.Load(), iconPutCalls.Load(), tt.Texts())
	}

	// Retry Save: must PUT existing app (NOT duplicate POST!) + succeed PUT icon and close modal
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("retry click 保存: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Advance(25 * time.Millisecond)
		if iconPutCalls.Load() == 2 && !sh.HasBlockingModalOpen() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if postCalls.Load() != 1 {
		t.Fatalf("retry must NOT create duplicate OAuth app! expected 1 POST, got %d", postCalls.Load())
	}
	if putAppCalls.Load() < 1 || iconPutCalls.Load() != 2 || sh.HasBlockingModalOpen() {
		t.Fatalf("expected retry update+upload success and modal closed; putApp=%d iconPut=%d modalOpen=%v",
			putAppCalls.Load(), iconPutCalls.Load(), sh.HasBlockingModalOpen())
	}
	assertNoReactiveDiagnostics(t, tt)
}

func makePNGHeaderBytes(w, h uint32) []byte {
	// Valid 8-byte PNG signature + 25-byte IHDR chunk with big-endian width & height
	buf := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, // PNG signature
		0x00, 0x00, 0x00, 0x0d, // IHDR length (13)
		'I', 'H', 'D', 'R',
		byte(w >> 24), byte(w >> 16), byte(w >> 8), byte(w),
		byte(h >> 24), byte(h >> 16), byte(h >> 8), byte(h),
		8, 6, 0, 0, 0, // bit depth, color type, compression, filter, interlace
		0, 0, 0, 0, // dummy CRC
	}
	return buf
}

// P2-6b: Search modal out-of-order searchGen discards stale responses, backspace clears hits,
// and pressing Enter on 0-hit query neither closes modal nor jumps.
func TestV220_R2_P2_6_SearchModalOutOfOrderGenBackspaceAndZeroHitEnter(t *testing.T) {
	alphaStarted := make(chan struct{})
	releaseAlpha := make(chan struct{})
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/search/messages" {
			q := r.URL.Query().Get("q")
			switch q {
			case "alpha":
				select {
				case <-alphaStarted:
				default:
					close(alphaStarted)
				}
				<-releaseAlpha
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SearchMessagesResponse{
					Hits: []protocol.SearchMessageHitDTO{
						{BotName: "B1", Snippet: "AlphaStaleResult", Message: protocol.MessageDTO{ID: "m-a", BotID: "b1", Seq: 1, CreatedAt: now}},
					},
				}))
			case "beta":
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SearchMessagesResponse{
					Hits: []protocol.SearchMessageHitDTO{
						{BotName: "B2", Snippet: "BetaFreshResult", Message: protocol.MessageDTO{ID: "m-b", BotID: "b2", Seq: 2, CreatedAt: now}},
					},
				}))
			default:
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SearchMessagesResponse{Hits: nil}))
			}
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "search_r2.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-search-r2", sec, srv.Client())
	_ = client.SetTokens("tok-sr2", time.Now().Add(time.Hour), "ref-sr2")
	app := model.NewAppState(st, client, sec)
	defer app.Shutdown()

	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"
	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "Alice", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{
		{ID: "b1", UserID: "u-1", Name: "AlphaBot", IsDefault: true},
		{ID: "b2", UserID: "u-1", Name: "BetaBot"},
	})
	app.SelectedBotID.Set("b1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 860)
	tt.Frame()

	sh.PaletteState.Open.Set(true)
	tt.Frame()

	// 1. Trigger slow "alpha"
	sh.PaletteState.Query.Set("alpha")
	tt.Advance(250 * time.Millisecond)
	select {
	case <-alphaStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for alpha search")
	}

	// 2. Replace with fast "beta" -> returns BetaFreshResult
	sh.PaletteState.Query.Set("beta")
	tt.Advance(250 * time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("BetaFreshResult") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("BetaFreshResult") {
		t.Fatalf("expected BetaFreshResult, texts=%v", tt.Texts())
	}

	// 3. Release slow "alpha" -> searchGen must discard stale AlphaStaleResult
	close(releaseAlpha)
	time.Sleep(100 * time.Millisecond)
	tt.Frame()
	if tt.HasText("AlphaStaleResult") || !tt.HasText("BetaFreshResult") {
		t.Fatalf("stale searchGen response overwrote fresh results! texts=%v", tt.Texts())
	}

	// 4. Backspace to <2 chars clears GlobalSearchHits immediately
	sh.PaletteState.Query.Set("b")
	tt.Frame()
	if len(sh.GlobalSearchHits.Peek()) != 0 {
		t.Fatalf("expected backspace to <2 chars to clear GlobalSearchHits, got %d", len(sh.GlobalSearchHits.Peek()))
	}

	// 5. 0-hit query + Enter keeps modal open and does not switch bot
	sh.PaletteState.Query.Set("zzzz_no_match_9999")
	tt.Advance(250 * time.Millisecond)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("未找到匹配的助手或消息") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !sh.PaletteState.Open.Peek() || app.SelectedBotID.Peek() != "b1" {
		t.Fatalf("Enter on 0-hit search must not close modal or switch bot: open=%v bot=%s",
			sh.PaletteState.Open.Peek(), app.SelectedBotID.Peek())
	}
	assertNoReactiveDiagnostics(t, tt)
}
