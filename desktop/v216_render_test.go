package main

import (
	"encoding/json"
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
)

func assertZeroV216OrdinaryJargon(t *testing.T, texts []string, contextLabel string) {
	t.Helper()
	joined := strings.Join(texts, " ")
	low := strings.ToLower(joined)
	for _, forbidden := range []string{
		"mcp",
		"streamable http",
		"ssrf",
		"cron",
		"bot_id",
		"system_event",
		"kv cache",
	} {
		if strings.Contains(low, forbidden) {
			t.Fatalf("[%s] forbidden technical jargon %q leaked in ordinary-user UI: %v", contextLabel, forbidden, texts)
		}
	}
}

func TestHeadlessV216_SidebarWideningCompactRailAndAvatarDecoupling(t *testing.T) {
	now := time.Now().UTC()
	bots := []protocol.BotDTO{
		{ID: "b1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, IsPinned: true, PinnedOrder: 0, LastMessageAt: &now},
		{ID: "b2", UserID: "u1", Name: "研发", AvatarIcon: "terminal", AvatarColor: "sky", IsPinned: true, PinnedOrder: 10, LastMessageAt: &now},
		{ID: "b3", UserID: "u1", Name: "写作", AvatarIcon: "pen", AvatarColor: "violet", IsPinned: true, PinnedOrder: 20, LastMessageAt: &now},
		{ID: "b4", UserID: "u1", Name: "旅行", AvatarIcon: "compass", AvatarColor: "amber", LastMessagePreview: "东京行程已整理", LastMessageAt: &now},
	}

	// Verify pinnedGridLayout & pinnedGridTileWidth V6.2 breakpoints
	if cols, box := pinnedGridLayout(247, 3); cols != 2 || box != 58 {
		t.Fatalf("pinnedGridLayout(247, 3) = (%d, %.0f), want (2, 58)", cols, box)
	}
	if cols, box := pinnedGridLayout(248, 3); cols != 3 || box != 54 {
		t.Fatalf("pinnedGridLayout(248, 3) = (%d, %.0f), want (3, 54)", cols, box)
	}
	if w := pinnedGridTileWidth(360, 2); w != 114 {
		t.Fatalf("2-col max tile width at 360px = %.0f, want 114", w)
	}
	if w := pinnedGridTileWidth(360, 3); w != 92 {
		t.Fatalf("3-col max tile width at 360px = %.0f, want 92", w)
	}

	for _, tc := range []struct {
		name string
		dark bool
	}{
		{name: "light", dark: false},
		{name: "dark", dark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
			sh.App.SetGate(model.GateReady)
			sh.App.SetBots(bots)
			sh.App.SetSelectedBotID("b1")

			tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)
			tt.SetDark(tc.dark)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			tt.Advance(260 * time.Millisecond)

			// 1. Default expanded sidebar width = 260px
			sbRect, ok := tt.Find("左侧边栏")
			if !ok || sbRect.W < 258 || sbRect.W > 262 {
				t.Fatalf("expected 260px default sidebar, got ok=%v rect=%+v", ok, sbRect)
			}

			// 2. At 260px (>=248px), 3 pinned bots render in a single 3-column row
			r1, ok1 := tt.Find("置顶助手 Fairy")
			r2, ok2 := tt.Find("置顶助手 研发")
			r3, ok3 := tt.Find("置顶助手 写作")
			if !ok1 || !ok2 || !ok3 {
				t.Fatalf("expected 3 pinned tiles, got ok=%v/%v/%v", ok1, ok2, ok3)
			}
			if absF(r1.Y-r2.Y) > 1.5 || absF(r2.Y-r3.Y) > 1.5 {
				t.Fatalf("expected 3 pinned tiles on single 3-col row at 260px, got Y=%.1f/%.1f/%.1f", r1.Y, r2.Y, r3.Y)
			}

			// 3. Narrowing to 220px (<248px) wraps 3 pinned bots into 2-col + 1 centered row
			sh.App.SidebarWidth.Set(220)
			tt.Advance(300 * time.Millisecond)
			r1n, _ := tt.Find("置顶助手 Fairy")
			r3n, _ := tt.Find("置顶助手 写作")
			if r3n.Y <= r1n.Y+20 {
				t.Fatalf("expected 3rd pinned tile wrapped to row 2 at 220px (<248px), got r1.Y=%.1f r3.Y=%.1f", r1n.Y, r3n.Y)
			}

			// 4. Compact rail = 92px with V6.2 58x58 capsules
			_ = sh.App.SetSidebarCompact(true)
			tt.Advance(300 * time.Millisecond)
			railRect, ok := tt.Find("左侧边栏")
			if !ok || railRect.W < 90 || railRect.W > 94 {
				t.Fatalf("expected 92px compact rail, got ok=%v rect=%+v", ok, railRect)
			}
			capRect, ok := tt.Find("Fairy")
			if !ok || capRect.W < 56 || capRect.W > 60 || capRect.H < 56 || capRect.H > 60 {
				t.Fatalf("expected 58x58 compact rail capsule, got ok=%v rect=%+v", ok, capRect)
			}

			assertZeroV216OrdinaryJargon(t, tt.Texts(), "sidebar-"+tc.name)
			assertNoReactiveDiagnostics(t, tt)
		})
	}
}

func TestHeadlessV216_ChatSystemEventsAndLegacyReceiptSuppression(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name string
		dark bool
	}{
		{name: "light", dark: false},
		{name: "dark", dark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
			sh.App.SetGate(model.GateReady)
			sh.App.SetBots([]protocol.BotDTO{
				{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, LastMessageAt: &now},
			})
			sh.App.SetSelectedBotID("bot-1")

			sh.App.Messages.Set([]protocol.MessageDTO{
				{
					ID: "m-1", BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser,
					Content: "帮我每天早上八点发简报", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-5 * time.Minute),
				},
				{
					// Legacy assistant message with schedule_create write receipt + memory_create write receipt:
					// schedule_create MUST be suppressed; memory_create MUST remain visible!
					ID: "m-2", BotID: "bot-1", Seq: 2, Role: protocol.MessageRoleAssistant,
					Content: "好的，我已经为你安排好早报提醒。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-4 * time.Minute),
					ToolTraces: []protocol.ToolTraceDTO{
						{CallID: "c1", ToolName: "schedule_create", ActionLabel: "创建定时提醒", CapsuleMode: "receipt", Succeeded: true, Summary: "旧版提醒回执"},
						{CallID: "c2", ToolName: "memory_create", ActionLabel: "已记录偏好", CapsuleMode: "receipt", Succeeded: true, Summary: "偏好早上八点阅读简报"},
					},
				},
				{
					ID: "m-se-1", BotID: "bot-1", Seq: 3, Role: protocol.MessageRoleSystemEvent,
					Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-4 * time.Minute),
					SystemEvent: &protocol.SystemEventDTO{Type: protocol.SystemEventScheduleChanged, Action: protocol.ScheduleEventCreated},
				},
				{
					ID: "m-se-2", BotID: "bot-1", Seq: 4, Role: protocol.MessageRoleSystemEvent,
					Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-3 * time.Minute),
					SystemEvent: &protocol.SystemEventDTO{Type: protocol.SystemEventScheduleChanged, Action: protocol.ScheduleEventUpdated},
				},
				{
					ID: "m-se-3", BotID: "bot-1", Seq: 5, Role: protocol.MessageRoleSystemEvent,
					Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-2 * time.Minute),
					SystemEvent: &protocol.SystemEventDTO{Type: protocol.SystemEventScheduleChanged, Action: protocol.ScheduleEventDeleted},
				},
			})

			tt := ui.NewTester(func() { renderRootView(sh) }, 1360, 860)
			tt.SetDark(tc.dark)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			tt.Advance(240 * time.Millisecond)

			for _, want := range []string{"已创建提醒", "已更新提醒", "已删除提醒", "偏好早上八点阅读简报"} {
				if !tt.HasText(want) {
					t.Fatalf("expected %q in chat timeline, texts=%v", want, tt.Texts())
				}
			}
			if tt.HasText("旧版提醒回执") || tt.HasText("创建定时提醒") {
				t.Fatalf("legacy schedule write receipt must be suppressed in V2.16, texts=%v", tt.Texts())
			}

			// Verify system_event timeline rows exist and are centered inside the chat canvas
			se1, ok := tt.Find("已创建提醒")
			if !ok {
				t.Fatalf("expected accessible system_event text 已创建提醒")
			}
			if se1.W <= 0 || se1.H <= 0 {
				t.Fatalf("unexpected system_event rect: %+v", se1)
			}

			assertZeroV216OrdinaryJargon(t, tt.Texts(), "chat-sysevt-"+tc.name)
			assertNoReactiveDiagnostics(t, tt)
		})
	}
}

func TestHeadlessV216_InspectorPersistentHeroMemoryPruningSchedulesAndBotMCP(t *testing.T) {
	now := time.Now().UTC()
	nextRun := now.Add(3 * time.Hour)
	botID := "bot-custom"

	var mu sync.Mutex
	var toggleCalls atomic.Int32
	var createMCPCalls atomic.Int32
	var deleteMCPCalls atomic.Int32
	var patchBotCalls atomic.Int32

	curBot := protocol.BotDTO{
		ID: botID, UserID: "u1", Name: "研发助手", AvatarIcon: "terminal", AvatarColor: "sky",
		IsDefault: false, CreatedAt: now, UpdatedAt: now,
	}
	activeScheds := []protocol.ScheduleDTO{
		{
			ID: "sc-bot", BotID: botID, UserID: "u1", Title: "每早 8 点汇总 PR",
			Instruction: "总结昨天的代码评审与 CI 状态", Kind: protocol.ScheduleKindDaily,
			TimeOfDay: "08:00", Timezone: "Asia/Shanghai", Status: protocol.ScheduleStatusActive,
			NextRunAt: &nextRun, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "sc-other", BotID: "bot-other", UserID: "u1", Title: "别的助手的提醒",
			Instruction: "不应出现在当前助手提醒列表", Kind: protocol.ScheduleKindDaily,
			TimeOfDay: "09:00", Status: protocol.ScheduleStatusActive, CreatedAt: now, UpdatedAt: now,
		},
	}
	pausedScheds := []protocol.ScheduleDTO{}
	completedScheds := []protocol.ScheduleDTO{
		{
			ID: "sc-done", BotID: botID, UserID: "u1", Title: "发版前检查",
			Instruction: "确认迁移脚本和回归测试通过", Kind: protocol.ScheduleKindOnce,
			Status: protocol.ScheduleStatusCompleted, CreatedAt: now, UpdatedAt: now,
		},
	}
	botMCPs := []protocol.MCPServerDTO{
		{ID: "bmcp-1", Scope: protocol.MCPScopeBot, BotID: &botID, Name: "内部文档库", EndpointURL: "https://docs.internal.test/api", IsEnabled: true, ToolCount: 5},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/bots/"+botID:
			patchBotCalls.Add(1)
			var req protocol.UpdateBotRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Name != nil {
				curBot.Name = *req.Name
			}
			if req.AvatarColor != nil {
				curBot.AvatarColor = protocol.NormalizeBotAvatarColor(*req.AvatarColor)
			}
			if req.AvatarIcon != nil {
				curBot.AvatarIcon = protocol.NormalizeBotAvatarIcon(*req.AvatarIcon)
			}
			writeJSON(w, http.StatusOK, protocol.OK(curBot))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/schedules":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ListSchedulesResponse{
				Active:    append([]protocol.ScheduleDTO(nil), activeScheds...),
				Paused:    append([]protocol.ScheduleDTO(nil), pausedScheds...),
				Completed: append([]protocol.ScheduleDTO(nil), completedScheds...),
			}))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/schedules/sc-bot":
			toggleCalls.Add(1)
			var req protocol.UpdateScheduleRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Status != nil && *req.Status == protocol.ScheduleStatusPaused && len(activeScheds) > 0 {
				sc := activeScheds[0]
				sc.Status = protocol.ScheduleStatusPaused
				activeScheds = activeScheds[1:]
				pausedScheds = append(pausedScheds, sc)
				writeJSON(w, http.StatusOK, protocol.OK(sc))
				return
			}
			if req.Status != nil && *req.Status == protocol.ScheduleStatusActive && len(pausedScheds) > 0 {
				sc := pausedScheds[0]
				sc.Status = protocol.ScheduleStatusActive
				pausedScheds = nil
				activeScheds = append([]protocol.ScheduleDTO{sc}, activeScheds...)
				writeJSON(w, http.StatusOK, protocol.OK(sc))
				return
			}
			writeJSON(w, http.StatusOK, protocol.OK(activeScheds[0]))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/"+botID+"/mcp-servers":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.BotMCPServersResponse{
				Servers:            append([]protocol.MCPServerDTO(nil), botMCPs...),
				PersonalPolicy:     protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 5},
				TotalPersonalCount: len(botMCPs) + 1,
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/"+botID+"/mcp-servers":
			createMCPCalls.Add(1)
			var req protocol.CreateMCPServerRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			added := protocol.MCPServerDTO{
				ID: "bmcp-2", Scope: protocol.MCPScopeBot, BotID: &botID,
				Name: req.Name, EndpointURL: req.EndpointURL, IsEnabled: true, ToolCount: 2,
			}
			botMCPs = append(botMCPs, added)
			writeJSON(w, http.StatusOK, protocol.OK(added))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/bots/"+botID+"/mcp-servers/"):
			deleteMCPCalls.Add(1)
			id := strings.TrimPrefix(r.URL.Path, "/v1/bots/"+botID+"/mcp-servers/")
			kept := botMCPs[:0]
			for _, it := range botMCPs {
				if it.ID != id {
					kept = append(kept, it)
				}
			}
			botMCPs = kept
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{"deleted": true}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
			writeJSON(w, http.StatusOK, protocol.OK(protocol.ConnectionsOverviewResponse{
				PersonalMCPServers: []protocol.MCPServerDTO{
					{ID: "umcp-1", Scope: protocol.MCPScopeUser, Name: "通用知识库", EndpointURL: "https://u.test/mcp", IsEnabled: true, ToolCount: 3},
				},
				PersonalPolicy:        protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 5},
				TotalPersonalMCPCount: len(botMCPs) + 1,
			}))
		default:
			writeJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v216_insp.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v216", sec, srv.Client())
	app := model.NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)
	sh := NewShellUI(app)
	sh.PlatformOS = "darwin"

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{
		curBot,
		{ID: "bot-other", UserID: "u1", Name: "其他助手", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true},
	})
	app.SetSelectedBotID(botID)
	app.Schedules.Set(protocol.ListSchedulesResponse{
		Active:    append([]protocol.ScheduleDTO(nil), activeScheds...),
		Paused:    append([]protocol.ScheduleDTO(nil), pausedScheds...),
		Completed: append([]protocol.ScheduleDTO(nil), completedScheds...),
	})
	app.BotMemory.Budget.Set(protocol.MemoryBudgetDTO{UsedTokens: 2800, MaxTokens: 2500, UsedCount: 105, MaxCount: 100, UsageRatio: 1.12, InSoftBuffer: true})
	app.GlobalMemory.Budget.Set(protocol.MemoryBudgetDTO{UsedTokens: 2800, MaxTokens: 2500, UsedCount: 105, MaxCount: 100, UsageRatio: 1.12, InSoftBuffer: true})
	bs := app.BotState(botID)
	bs.BotMCPPolicy.Set(&protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 5})
	bs.BotMCPServers.Set(botMCPs)
	bs.BotMCPTotalPersonalCount.Set(2)
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabMemory)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	tt.Advance(260 * time.Millisecond)

	// 1. Memory tab: persistent Hero visible + ZERO capacity bar/warning
	if _, ok := tt.Find("更换头像与颜色"); !ok {
		t.Fatalf("expected persistent Hero avatar on Memory tab")
	}
	if _, ok := tt.Find("编辑助手名称"); !ok {
		t.Fatalf("expected persistent Hero inline rename button on Memory tab")
	}
	if tt.HasText("记忆已满") || tt.HasText("记忆快满了") || tt.HasText("记忆容量") {
		t.Fatalf("V2.16 must NOT render memory capacity UI in Inspector Memory tab, texts=%v", tt.Texts())
	}

	// 2. Hero Avatar Popover + Inline Rename directly from Memory tab (works across all 3 tabs!)
	if err := tt.Click("更换头像与颜色"); err != nil {
		t.Fatalf("open Hero Popover on Memory tab: %v", err)
	}
	tt.Advance(180 * time.Millisecond)
	if popRect, ok := tt.Find("选择头像与颜色"); !ok || popRect.W < 328 || popRect.W > 336 {
		t.Fatalf("expected 332px V5.10 Hero Avatar Popover, got ok=%v rect=%+v", ok, popRect)
	}
	if err := tt.Click("颜色 珊瑚红"); err != nil {
		t.Fatalf("click color coral in Hero Popover: %v", err)
	}
	waitColor := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitColor) {
		tt.Frame()
		if patchBotCalls.Load() >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Inline rename: Escape reverts cleanly without sending PATCH
	callsBeforeEsc := patchBotCalls.Load()
	if err := tt.Click("编辑助手名称"); err != nil {
		t.Fatalf("open inline rename: %v", err)
	}
	tt.Frame()
	tt.Type("临时放弃名")
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("临时放弃名") || !tt.HasText("研发助手") {
		t.Fatalf("Escape must revert inline rename to 研发助手, texts=%v", tt.Texts())
	}
	if patchBotCalls.Load() != callsBeforeEsc {
		t.Fatalf("Escape revert must not send PATCH")
	}

	// 3. Schedules tab: Hero stays visible; fixed to current bot; NO scope toggle / + 新建提醒 / inline edit-delete / 再次创建
	if err := tt.Click("助手提醒"); err != nil {
		t.Fatalf("click 助手提醒 tab: %v", err)
	}
	tt.Advance(220 * time.Millisecond)
	if _, ok := tt.Find("更换头像与颜色"); !ok {
		t.Fatalf("expected persistent Hero avatar on Schedules tab")
	}
	if !tt.HasText("总结昨天的代码评审与 CI 状态") || !tt.HasText("已完成提醒（1 条）") {
		t.Fatalf("expected current bot schedule & collapsed completed section, texts=%v", tt.Texts())
	}
	if err := tt.Click("切换已完成提醒"); err != nil {
		t.Fatalf("expand completed schedules: %v", err)
	}
	tt.Frame()
	if !tt.HasText("确认迁移脚本和回归测试通过") {
		t.Fatalf("expected expanded completed schedule item, texts=%v", tt.Texts())
	}
	for _, forbidden := range []string{"不应出现在当前助手提醒列表", "当前助手", "全部助手", "+ 新建提醒", "再次创建"} {
		if tt.HasText(forbidden) {
			t.Fatalf("V5.9 Schedules tab must NOT show %q, texts=%v", forbidden, tt.Texts())
		}
	}
	// Right fairySwitch toggles WITHOUT opening modal
	switchLabel := ""
	for _, ai := range tt.AccessAll() {
		if strings.HasPrefix(ai.Name, "启停提醒 ") {
			switchLabel = ai.Name
			break
		}
	}
	if switchLabel == "" {
		t.Fatalf("expected schedule right-side fairySwitch with prefix 启停提醒")
	}
	if err := tt.Click(switchLabel); err != nil {
		t.Fatalf("click schedule switch %q: %v", switchLabel, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if toggleCalls.Load() >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if toggleCalls.Load() < 1 {
		t.Fatalf("expected schedule toggle PATCH call")
	}
	if sh.HasBlockingModalOpen() || tt.HasText("下次运行时间") {
		t.Fatalf("clicking right fairySwitch must NOT open 提醒详情 modal")
	}
	// Left click completed card opens read-only 提醒详情 modal with header xmark + 删除 (NO redundant footer 关闭 or 保存)
	if err := tt.Click("已完成提醒卡片 确认迁移脚本和回归测试通过"); err != nil {
		t.Fatalf("click completed schedule card: %v", err)
	}
	tt.Frame()
	if !tt.HasText("提醒详情") || !tt.HasText("删除") || tt.HasText("保存") {
		t.Fatalf("completed schedule modal must show 提醒详情/删除 and hide 保存, texts=%v", tt.Texts())
	}
	if err := tt.Click("关闭弹窗"); err != nil {
		t.Fatalf("close completed schedule modal: %v", err)
	}
	tt.Frame()

	// 4. Settings tab: strictly ONLY 专属外部连接 + 删除助手 (with updated V2.16 delete copy)
	if err := tt.Click("助手设置"); err != nil {
		t.Fatalf("click 助手设置 tab: %v", err)
	}
	tt.Advance(220 * time.Millisecond)
	for _, want := range []string{"专属外部连接", "+ 添加连接", "内部文档库", "已启用 · 5 项能力", "删除助手"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q on V5.9 Inspector Settings tab, texts=%v", want, tt.Texts())
		}
	}
	for _, forbidden := range []string{"允许本助手使用本机工具", "侧栏置顶"} {
		if tt.HasText(forbidden) {
			t.Fatalf("V5.9 Inspector Settings tab must NOT show %q", forbidden)
		}
	}

	// Open edit-mode shared 440x580 modal on 内部文档库 -> bottom-left red 删除 present + zero jargon!
	if err := tt.Click("编辑专属外部连接 内部文档库"); err != nil {
		t.Fatalf("click 内部文档库 row: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"编辑专属外部连接", "连接名称", "服务地址（HTTPS）", "允许访问本地或内网地址", "认证方式", "测试连接", "删除", "保存"} {
		if !tt.HasText(want) {
			t.Fatalf("edit Bot MCP modal missing %q, texts=%v", want, tt.Texts())
		}
	}
	assertZeroV216OrdinaryJargon(t, tt.Texts(), "bot-mcp-edit-modal")

	// Delete inside edit modal -> fairyAlert -> 删除连接
	if err := tt.Click("删除专属外部连接"); err != nil {
		t.Fatalf("click 删除专属外部连接 in edit modal: %v", err)
	}
	tt.Frame()
	if err := tt.Click("删除连接"); err != nil {
		t.Fatalf("confirm delete bot MCP: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if deleteMCPCalls.Load() >= 1 && !tt.HasText("内部文档库") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if deleteMCPCalls.Load() < 1 {
		t.Fatalf("expected DELETE /v1/bots/bot-custom/mcp-servers/bmcp-1 call")
	}

	// Verify custom bot Delete AlertDialog includes updated V2.16 copy ("与该助手专属外部连接")
	if err := tt.Click("删除助手"); err != nil {
		t.Fatalf("click 删除助手: %v", err)
	}
	tt.Frame()
	if !tt.HasText("删除该助手将同时永久清空其所有聊天记录、该助手专属记忆与该助手专属外部连接（不影响您的全局个人画像、通用外部连接与其他助手）。此操作不可撤销。") {
		t.Fatalf("expected updated V2.16 delete bot warning copy, texts=%v", tt.Texts())
	}
	_ = tt.Click("取消")
	tt.Frame()

	// 5. Settings -> Global Profile has ZERO capacity bar/warning; Settings -> Connections uses "自定义连接"
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabProfile)
	tt.Frame()
	if tt.HasText("记忆已满") || tt.HasText("记忆快满了") || tt.HasText("记忆容量") {
		t.Fatalf("V2.16 Global Profile must NOT render capacity bar/warnings, texts=%v", tt.Texts())
	}
	app.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
		PersonalPolicy:        protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 5},
		TotalPersonalMCPCount: 3,
	})
	sh.ConnectionsModalOpen.Set(true)
	tt.Frame()
	if !tt.HasText("自定义连接") {
		t.Fatalf("expected de-jargonized 自定义连接 group title in Connections modal, texts=%v", tt.Texts())
	}
	assertZeroV216OrdinaryJargon(t, tt.Texts(), "settings-connections")
	sh.ConnectionsModalOpen.Set(false)
	tt.Frame()
	_ = createMCPCalls.Load()

	// Verify dark theme renders cleanly with zero diagnostics too
	tt.SetDark(true)
	sh.ActiveRoute.Set(RouteChat)
	tt.Frame()
	assertNoReactiveDiagnostics(t, tt)
}

func TestHeadlessV216_VisualShotsLightAndDark(t *testing.T) {
	shotsDir := strings.TrimSpace(os.Getenv("FAIRY_V216_SHOTS_DIR"))
	if shotsDir == "" {
		return
	}
	now := time.Now().UTC()
	nextRun := now.Add(4 * time.Hour)
	secID := "sec-work"
	botID := "bot-dev"

	for _, tc := range []struct {
		suffix string
		dark   bool
	}{
		{suffix: "light", dark: false},
		{suffix: "dark", dark: true},
	} {
		sh := newTestShell(t)
		sh.PlatformOS = "darwin"
		sh.App.SetCurrentUser(&protocol.UserDTO{
			ID: "u1", Email: "zane@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive,
		})
		sh.App.SetGate(model.GateReady)
		sh.App.BotSections.Set([]protocol.BotSectionDTO{
			{ID: secID, UserID: "u1", Name: "工作流", SortOrder: 10},
		})
		sh.App.SetBots([]protocol.BotDTO{
			{ID: "bot-fairy", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true, IsPinned: true, PinnedOrder: 0, LastMessageAt: &now},
			{ID: botID, UserID: "u1", Name: "研发助手", AvatarIcon: "terminal", AvatarColor: "sky", IsPinned: true, PinnedOrder: 10, LastMessagePreview: "PR 评审建议已整理", LastMessageAt: &now},
			{ID: "bot-write", UserID: "u1", Name: "写作助手", AvatarIcon: "pen", AvatarColor: "violet", IsPinned: true, PinnedOrder: 20, LastMessagePreview: "周报润色完成", LastMessageAt: &now},
			{ID: "bot-ops", UserID: "u1", Name: "运维值班", AvatarIcon: "shield", AvatarColor: "amber", SectionID: &secID, LastMessagePreview: "集群健康检查通过", LastMessageAt: &now},
			{ID: "bot-data", UserID: "u1", Name: "数据分析", AvatarIcon: "chart", AvatarColor: "indigo", SectionID: &secID, LastMessagePreview: "留存漏斗已更新", LastMessageAt: &now},
			{ID: "bot-travel", UserID: "u1", Name: "旅行规划", AvatarIcon: "compass", AvatarColor: "coral", LastMessagePreview: "京都行程推荐", LastMessageAt: &now},
		})
		sh.App.SetSelectedBotID(botID)
		sh.App.Messages.Set([]protocol.MessageDTO{
			{
				ID: "m1", BotID: botID, Seq: 1, Role: protocol.MessageRoleUser,
				Content: "每天早上八点帮我汇总待评审的 PR 和 CI 失败记录。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-6 * time.Minute),
			},
			{
				ID: "m2", BotID: botID, Seq: 2, Role: protocol.MessageRoleAssistant,
				Content: "好的，我已经为你设置好每日早间代码评审提醒，并记住了你关注 Go 后端仓库的偏好。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-5 * time.Minute),
				ToolTraces: []protocol.ToolTraceDTO{
					{CallID: "c1", ToolName: "schedule_create", CapsuleMode: "receipt", Succeeded: true, Summary: "旧回执应隐藏"},
					{CallID: "c2", ToolName: "memory_create", CapsuleMode: "receipt", Succeeded: true, Summary: "已记住：关注 Go 后端仓库的 PR 与 CI 状态"},
				},
			},
			{
				ID: "m3", BotID: botID, Seq: 3, Role: protocol.MessageRoleSystemEvent,
				Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-5 * time.Minute),
				SystemEvent: &protocol.SystemEventDTO{Type: protocol.SystemEventScheduleChanged, Action: protocol.ScheduleEventCreated, Title: "每日早间 PR 汇总"},
			},
			{
				ID: "m4", BotID: botID, Seq: 4, Role: protocol.MessageRoleUser,
				Content: "顺便把提醒时间改到 8:30 吧。", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-3 * time.Minute),
			},
			{
				ID: "m5", BotID: botID, Seq: 5, Role: protocol.MessageRoleSystemEvent,
				Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-3 * time.Minute),
				SystemEvent: &protocol.SystemEventDTO{Type: protocol.SystemEventScheduleChanged, Action: protocol.ScheduleEventUpdated, Title: "每日 8:30 PR 与 CI 汇总"},
			},
			{
				ID: "m6", BotID: botID, Seq: 6, Role: protocol.MessageRoleSystemEvent,
				Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(-1 * time.Minute),
				SystemEvent: &protocol.SystemEventDTO{Type: protocol.SystemEventScheduleChanged, Action: protocol.ScheduleEventDeleted, Title: "旧版周报提醒"},
			},
		})
		sh.App.BotMemory.Memories.Set([]protocol.MemoryDTO{
			{ID: "mem-1", Scope: protocol.MemoryScopeBot, BotID: &botID, Tier: protocol.MemoryTierHot, Source: protocol.MemorySourceManual, Content: "代码评审优先检查数据竞争、错误处理与边界条件", IsPinned: true, Version: 1},
			{ID: "mem-2", Scope: protocol.MemoryScopeBot, BotID: &botID, Tier: protocol.MemoryTierHot, Source: protocol.MemorySourceAuto, Content: "关注 Go 后端仓库的 PR 与 CI 状态", Version: 1},
		})
		sh.App.Schedules.Set(protocol.ListSchedulesResponse{
			Active: []protocol.ScheduleDTO{
				{
					ID: "sc-1", BotID: botID, UserID: "u1",
					Instruction: "每天早上汇总待评审 PR 与 CI 失败记录，按优先级列出链接",
					Kind:        protocol.ScheduleKindDaily, TimeOfDay: "08:30", Timezone: "Asia/Shanghai",
					Status: protocol.ScheduleStatusActive, NextRunAt: &nextRun, CreatedAt: now, UpdatedAt: now,
				},
			},
			Paused: []protocol.ScheduleDTO{
				{
					ID: "sc-2", BotID: botID, UserID: "u1",
					Instruction: "每周五下午整理本周线上告警复盘清单",
					Kind:        protocol.ScheduleKindWeekly, TimeOfDay: "17:00", Timezone: "Asia/Shanghai",
					Status: protocol.ScheduleStatusPaused, CreatedAt: now, UpdatedAt: now,
				},
			},
			Completed: []protocol.ScheduleDTO{
				{
					ID: "sc-3", BotID: botID, UserID: "u1",
					Instruction: "提醒核对发版迁移脚本与灰度名单",
					Kind:        protocol.ScheduleKindOnce, Status: protocol.ScheduleStatusCompleted,
					CreatedAt: now, UpdatedAt: now,
				},
			},
		})
		bs := sh.App.BotState(botID)
		bs.BotMCPPolicy.Set(&protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 5})
		bs.BotMCPServers.Set([]protocol.MCPServerDTO{
			{ID: "bm-1", Scope: protocol.MCPScopeBot, BotID: &botID, Name: "研发知识库", EndpointURL: "https://docs.team.example/api", IsEnabled: true, ToolCount: 6},
			{ID: "bm-2", Scope: protocol.MCPScopeBot, BotID: &botID, Name: "工单系统", EndpointURL: "https://issues.team.example/api", IsEnabled: false, ToolCount: 3},
		})
		bs.BotMCPTotalPersonalCount.Set(3)
		sh.InspectorOpen.Set(true)
		sh.InspectorTab.Set(InspectorTabMemory)

		var uiCtx *ui.Context
		tt := ui.NewTester(func() {
			if uiCtx == nil {
				uiCtx = ui.Current()
				sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				if tc.dark {
					uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
				} else {
					uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
				}
			}
			renderRootView(sh)
		}, 1280, 840)
		tt.SetScale(2)
		tt.SetDark(tc.dark)
		tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
		tt.Advance(300 * time.Millisecond)

		// Scene 1: 260px widened sidebar + chat system_event timeline + Inspector Hero & Memory tab (no capacity bar)
		saveVisualShotIfRequested(t, shotsDir, "v216_01_workspace_"+tc.suffix+".png", tt.Image())

		// Scene 2: 92px compact rail + Inspector Settings (专属外部连接 + 删除助手) + Hero Avatar Popover open
		_ = sh.App.SetSidebarCompact(true)
		sh.InspectorTab.Set(InspectorTabConfig)
		tt.Advance(300 * time.Millisecond)
		_ = tt.Click("更换头像与颜色")
		tt.Advance(220 * time.Millisecond)
		saveVisualShotIfRequested(t, shotsDir, "v216_02_hero_popover_settings_"+tc.suffix+".png", tt.Image())
		tt.Key(0, ui.KeyEscape)
		tt.Advance(120 * time.Millisecond)

		// Scene 3: Expanded sidebar + Inspector Schedules tab + 400x440 提醒详情 modal
		_ = sh.App.SetSidebarCompact(false)
		sh.InspectorTab.Set(InspectorTabSchedules)
		tt.Advance(300 * time.Millisecond)
		_ = tt.Click("切换已完成提醒")
		tt.Frame()
		for _, ai := range tt.AccessAll() {
			if strings.HasPrefix(ai.Name, "查看提醒详情 ") {
				_ = tt.Click(ai.Name)
				break
			}
		}
		tt.Advance(220 * time.Millisecond)
		saveVisualShotIfRequested(t, shotsDir, "v216_03_schedules_modal_"+tc.suffix+".png", tt.Image())
		_ = tt.Click("取消")
		tt.Advance(120 * time.Millisecond)

		// Scene 4: Inspector Settings tab + 440x580 编辑专属外部连接 modal
		sh.InspectorTab.Set(InspectorTabConfig)
		tt.Advance(220 * time.Millisecond)
		_ = tt.Click("编辑专属外部连接 研发知识库")
		tt.Advance(220 * time.Millisecond)
		saveVisualShotIfRequested(t, shotsDir, "v216_04_bot_mcp_modal_"+tc.suffix+".png", tt.Image())
	}
}

type recordingBotAvatarRenderer struct {
	mu    sync.Mutex
	calls []BotAvatarProps
}

func (r *recordingBotAvatarRenderer) Render(props BotAvatarProps) ui.Element {
	r.mu.Lock()
	r.calls = append(r.calls, props)
	r.mu.Unlock()
	return volumetric3DBotAvatarRenderer{}.Render(props)
}

func (r *recordingBotAvatarRenderer) snapshot() []BotAvatarProps {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]BotAvatarProps, len(r.calls))
	copy(out, r.calls)
	return out
}

func TestHeadlessV216_R1P15_BotAvatarRendererHookCapturesAllScenesAndIsWorking(t *testing.T) {
	rec := &recordingBotAvatarRenderer{}
	restore := setBotAvatarRenderer(rec)
	defer restore()

	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{
		{ID: "bot-pin", UserID: "u1", Name: "置顶助手", AvatarIcon: "spark", AvatarColor: "emerald", IsPinned: true, IsDefault: true, UpdatedAt: now},
		{ID: "bot-row", UserID: "u1", Name: "常规助手", AvatarIcon: "code", AvatarColor: "indigo", UpdatedAt: now},
	})
	sh.App.SelectedBotID.Set("bot-pin")
	sh.App.StreamingBotIDs.Set(map[string]bool{"bot-pin": true})
	sh.InspectorOpen.Set(true)

	// 1. Render main workspace (expanded sidebar -> SidebarPinned, SidebarRow, ChatHeader, ChatEmpty, InspectorHero)
	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 840)
	tt.Frame()

	// 2. Switch to compact rail -> SidebarCompact
	_ = sh.App.SetSidebarCompact(true)
	tt.Frame()
	_ = sh.App.SetSidebarCompact(false)
	tt.Frame()

	// 3. Open Command Palette -> Palette
	sh.PaletteState.Open.Set(true)
	tt.Frame()
	sh.PaletteState.Open.Set(false)
	tt.Frame()

	// 4. Render Shimmer row directly -> ChatShimmer
	ttShim := ui.NewTester(func() {
		renderBotShimmerStatusRow(sh, protocol.BotDTO{ID: "bot-pin", AvatarIcon: "spark", AvatarColor: "emerald"}, "正在思考")
	}, 400, 80)
	ttShim.Frame()

	// 5. Render QuickChat panel -> QuickChat
	qcm := NewQuickChatManager(sh)
	qcm.BotID.Set("bot-pin")
	qcm.BotMenuOpen.Set(true)
	ttQC := ui.NewTester(func() {
		renderQuickChatPanel(sh, qcm)
	}, 520, 360)
	ttQC.Frame()

	calls := rec.snapshot()
	seenScene := make(map[BotAvatarScene]bool)
	seenWorkingTrue := make(map[BotAvatarScene]bool)
	for _, c := range calls {
		seenScene[c.Scene] = true
		if c.IsWorking != nil && c.IsWorking() {
			seenWorkingTrue[c.Scene] = true
		}
	}

	requiredScenes := []BotAvatarScene{
		AvatarSceneSidebarPinned,
		AvatarSceneSidebarRow,
		AvatarSceneSidebarCompact,
		AvatarSceneChatHeader,
		AvatarSceneChatEmpty,
		AvatarSceneChatShimmer,
		AvatarSceneInspectorHero,
		AvatarScenePalette,
		AvatarSceneQuickChat,
	}
	for _, sc := range requiredScenes {
		if !seenScene[sc] {
			t.Fatalf("P1-5: expected BotAvatarRenderer to receive scene %d, seen=%+v", sc, seenScene)
		}
	}
	for _, sc := range []BotAvatarScene{AvatarSceneSidebarPinned, AvatarSceneSidebarCompact, AvatarSceneChatHeader, AvatarSceneChatShimmer} {
		if !seenWorkingTrue[sc] {
			t.Fatalf("P1-5: expected IsWorking()==true for streaming bot in scene %d, seenWorking=%+v", sc, seenWorkingTrue)
		}
	}
}

func TestHeadlessV216_R1P2_MCPModalSameUserRefreshAndOfflineBotMCPSwitch(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	botID := "bot-p2"
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{
		{ID: botID, UserID: "u1", Name: "专属助手", AvatarIcon: "code", AvatarColor: "indigo", UpdatedAt: now},
	})
	sh.App.SelectedBotID.Set(botID)
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabConfig)

	bs := sh.App.BotState(botID)
	bs.BotMCPPolicy.Set(&protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 5})
	bs.BotMCPServers.Set([]protocol.MCPServerDTO{
		{ID: "bm-1", Scope: protocol.MCPScopeBot, BotID: &botID, Name: "研发知识库", EndpointURL: "https://kb.test/mcp", IsEnabled: true, ToolCount: 2},
	})
	bs.BotMCPTotalPersonalCount.Set(1)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 840)
	tt.Frame()

	// P2-13: Open MCP modal, trigger same-user profile refresh -> modal MUST stay open; switch user -> modal MUST close.
	if err := tt.Click("添加专属外部连接"); err != nil {
		t.Fatalf("click 添加专属外部连接: %v", err)
	}
	tt.Frame()
	if !tt.HasText("添加专属外部连接") {
		t.Fatalf("expected MCP modal open")
	}
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID: "u1", Email: "u1@fairy.test", Nickname: "Zane Updated", Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	tt.Frame()
	if !tt.HasText("服务地址") {
		t.Fatalf("P2-13: same-user CurrentUser refresh must NOT close open MCP modal")
	}
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID: "u2", Email: "u2@fairy.test", Nickname: "Other", Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	tt.Frame()
	if tt.HasText("服务地址") {
		t.Fatalf("P2-13: cross-user CurrentUser switch MUST close open MCP modal")
	}

	// P2-15: OfflineMode disables the bot MCP switch.
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive,
	})
	sh.App.SetOfflineMode(true)
	tt.Frame()
	var foundDisabled bool
	for _, ai := range tt.AccessAll() {
		if ai.Name == "启用 研发知识库" && ai.Disabled {
			foundDisabled = true
			break
		}
	}
	if !foundDisabled {
		t.Fatalf("P2-15: expected bot MCP switch '启用 研发知识库' to be disabled in OfflineMode")
	}
}
