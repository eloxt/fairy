package main

import (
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

func assertV23ZeroReactiveDiag(t *testing.T, tt *ui.Tester, name string) {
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

func TestHeadlessV23InspectorThreeTabsAndDefaults(t *testing.T) {
	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// 1. First launch: Inspector MUST be collapsed by default and default tab MUST be Memory.
	if sh.InspectorOpen.Peek() {
		t.Fatalf("expected Inspector collapsed on first launch")
	}
	if sh.InspectorTab.Peek() != InspectorTabMemory {
		t.Fatalf("expected default Inspector tab to be InspectorTabMemory, got %d", sh.InspectorTab.Peek())
	}

	// 2. Open Inspector: all 3 tabs ("记忆" | "提醒" | "设置") appear, Memory active by default.
	sh.InspectorOpen.Set(true)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	for _, tab := range []string{"记忆", "提醒", "设置"} {
		if !tt.HasText(tab) {
			t.Fatalf("expected 3-tab Inspector to display %q, texts=%v", tab, tt.Texts())
		}
	}

	// 3. Click "提醒" tab: shows empty state, "当前助手" / "全部助手" toggle, and "+ 新建提醒".
	if err := tt.Click("助手提醒"); err != nil {
		t.Fatalf("click 助手提醒 tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("当前助手") || !tt.HasText("全部助手") || !tt.HasText("+ 新建提醒") || !tt.HasText("暂无提醒") {
		t.Fatalf("expected Schedules tab empty state and toolbar, texts=%v", tt.Texts())
	}

	assertV23ZeroReactiveDiag(t, tt, "InspectorThreeTabsAndDefaults")
}

func TestHeadlessV23SchedulesScopeJumpAutoPausedAndCompleted(t *testing.T) {
	var patchCalled atomic.Bool
	var lastPatchStatus protocol.ScheduleStatus
	var mu sync.Mutex

	now := time.Now().UTC()
	nextRun := now.Add(3 * time.Hour)
	doneAt := now.Add(-2 * time.Hour)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/schedules/sc-active" {
			var req protocol.UpdateScheduleRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if req.Status != nil {
				lastPatchStatus = *req.Status
			}
			mu.Unlock()
			patchCalled.Store(true)
			st := protocol.ScheduleStatusPaused
			if req.Status != nil {
				st = *req.Status
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ScheduleDTO{
				ID:          "sc-active",
				UserID:      "u1",
				BotID:       "bot-fairy",
				Title:       "晨间简报",
				Instruction: "每天早上总结我的日程和邮件",
				Kind:        protocol.ScheduleKindDaily,
				TimeOfDay:   "08:30",
				Timezone:    "Asia/Shanghai",
				Status:      st,
				NextRunAt:   &nextRun,
				CreatedAt:   now,
				UpdatedAt:   now,
			}))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-work/messages" {
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"messages": []protocol.MessageDTO{}}))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v23_scope.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v23-ui", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{
		{ID: "bot-fairy", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true},
		{ID: "bot-work", UserID: "u1", Name: "工作助手", AvatarIcon: "briefcase", AvatarColor: "sky"},
	})
	app.SetSelectedBotID("bot-fairy")
	app.SetSchedules(protocol.ListSchedulesResponse{
		Active: []protocol.ScheduleDTO{
			{
				ID:          "sc-active",
				UserID:      "u1",
				BotID:       "bot-fairy",
				BotName:     "Fairy",
				Title:       "晨间简报",
				Instruction: "每天早上总结我的日程和邮件",
				Kind:        protocol.ScheduleKindDaily,
				TimeOfDay:   "08:30",
				Timezone:    "Asia/Shanghai",
				Status:      protocol.ScheduleStatusActive,
				NextRunAt:   &nextRun,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
		},
		Paused: []protocol.ScheduleDTO{
			{
				ID:                  "sc-paused-work",
				UserID:              "u1",
				BotID:               "bot-work",
				BotName:             "工作助手",
				BotAvatarIcon:       "briefcase",
				BotAvatarColor:      "sky",
				Title:               "每周五周报提醒",
				Instruction:         "汇总本周 GitHub PR 并起草周报",
				Kind:                protocol.ScheduleKindWeekly,
				Weekdays:            []int{5},
				TimeOfDay:           "17:00",
				Timezone:            "Asia/Shanghai",
				Status:              protocol.ScheduleStatusPaused,
				ConsecutiveFailures: 3,
				PauseReason:         "连续 3 次失败已自动暂停",
				CreatedAt:           now,
				UpdatedAt:           now,
			},
		},
		Completed: []protocol.ScheduleDTO{
			{
				ID:          "sc-done-once",
				UserID:      "u1",
				BotID:       "bot-fairy",
				BotName:     "Fairy",
				Title:       "一次性交水电费",
				Instruction: "提醒我交水电费",
				Kind:        protocol.ScheduleKindOnce,
				RunAt:       &doneAt,
				Timezone:    "Asia/Shanghai",
				Status:      protocol.ScheduleStatusCompleted,
				LastRunAt:   &doneAt,
				CreatedAt:   doneAt,
				UpdatedAt:   doneAt,
			},
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabSchedules)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	// 1. Default "当前助手" scope: shows Fairy's active schedule; hides 工作助手's paused schedule;
	// bottom completed section is collapsed by default.
	if !tt.HasText("每天早上总结我的日程和邮件") {
		t.Fatalf("expected Fairy active schedule visible, texts=%v", tt.Texts())
	}
	if tt.HasText("汇总本周 GitHub PR 并起草周报") {
		t.Fatalf("did not expect 工作助手 schedule in 当前助手 scope")
	}
	if !tt.HasText("▸ 已完成提醒（1 条）") || tt.HasText("提醒我交水电费") {
		t.Fatalf("expected completed section collapsed by default, texts=%v", tt.Texts())
	}

	// 2. Expand completed section -> shows completed one-off reminder and "再次创建"
	if err := tt.Click("切换已完成提醒"); err != nil {
		t.Fatalf("click expand completed: %v", err)
	}
	tt.Frame()
	if !tt.HasText("▾ 已完成提醒（1 条）") || !tt.HasText("提醒我交水电费") || !tt.HasText("再次创建") {
		t.Fatalf("expected expanded completed schedule card, texts=%v", tt.Texts())
	}

	// 3. Toggle active schedule switch -> PATCH /v1/schedules/sc-active (status=paused)
	if err := tt.Click("启停提醒 每天早上总结我的日程和邮…"); err != nil {
		// Fall back to matching accessible switch prefix
		for _, ai := range tt.AccessAll() {
			if strings.HasPrefix(ai.Name, "启停提醒") {
				_ = tt.Click(ai.Name)
				break
			}
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if patchCalled.Load() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotStatus := lastPatchStatus
	mu.Unlock()
	if !patchCalled.Load() || gotStatus != protocol.ScheduleStatusPaused {
		t.Fatalf("expected toggle switch to PATCH status=paused, called=%v status=%q", patchCalled.Load(), gotStatus)
	}

	// 4. Switch to "全部助手": shows 工作助手 card + 3-failure amber auto-paused notice; clicking jumps to bot-work!
	if err := tt.Click("提醒范围全部助手"); err != nil {
		t.Fatalf("click 全部助手: %v", err)
	}
	tt.Frame()
	if !tt.HasText("汇总本周 GitHub PR 并起草周报") || !tt.HasText("连续 3 次失败已自动暂停") {
		t.Fatalf("expected 工作助手 3-failure auto-paused card in 全部助手 view, texts=%v", tt.Texts())
	}
	if err := tt.Click("跳转助手 工作助手"); err != nil {
		t.Fatalf("click 跳转助手 工作助手: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if app.SelectedBotID.Peek() == "bot-work" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if app.SelectedBotID.Peek() != "bot-work" {
		t.Fatalf("expected clicking bot attribution in 全部助手 to jump to bot-work, got %q", app.SelectedBotID.Peek())
	}

	assertV23ZeroReactiveDiag(t, tt, "SchedulesScopeJumpAutoPausedAndCompleted")
}

func TestHeadlessV23ZeroCronCreateEditModalAndGenGuard(t *testing.T) {
	var (
		mu             sync.Mutex
		createCount    atomic.Int32
		lastCreateReq  protocol.CreateScheduleRequest
		releaseFirst   = make(chan struct{})
		firstInFlight  = make(chan struct{})
	)
	now := time.Now().UTC()
	nextRun := now.Add(4 * time.Hour)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/schedules" {
			n := createCount.Add(1)
			var req protocol.CreateScheduleRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if n == 1 {
				// Simulate slow first request that fails AFTER user closes & reopens modal (tests schedModalGen guard)
				close(firstInFlight)
				<-releaseFirst
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrInternal, "stale-first-request-error", nil))
				return
			}
			mu.Lock()
			lastCreateReq = req
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ScheduleDTO{
				ID:          "sc-new-1",
				UserID:      "u1",
				BotID:       req.BotID,
				Title:       req.Title,
				Instruction: req.Instruction,
				Kind:        req.Kind,
				TimeOfDay:   req.TimeOfDay,
				Weekdays:    req.Weekdays,
				Timezone:    req.Timezone,
				Status:      protocol.ScheduleStatusActive,
				NextRunAt:   &nextRun,
				CreatedAt:   now,
				UpdatedAt:   now,
			}))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v23_modal.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v23-modal", secrets, srv.Client())
	client.SetTimezone("Asia/Shanghai")
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabSchedules)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	// 1. Open "+ 新建提醒" modal -> verify zero Cron expressions & all 5 zero-Cron frequency options
	if err := tt.Click("新建提醒"); err != nil {
		t.Fatalf("click 新建提醒: %v", err)
	}
	tt.Frame()
	for _, txt := range tt.Texts() {
		low := strings.ToLower(txt)
		if strings.Contains(low, "cron") || strings.Contains(low, "* * *") {
			t.Fatalf("ZERO CRON VIOLATION in modal text: %q", txt)
		}
	}
	for _, freq := range []string{"一次性", "每天", "工作日", "每周", "每月"} {
		if !tt.HasText(freq) {
			t.Fatalf("expected frequency option %q in modal, texts=%v", freq, tt.Texts())
		}
	}
	if !tt.HasText("按本地时间（Asia/Shanghai）执行") {
		t.Fatalf("expected local timezone preview in modal, texts=%v", tt.Texts())
	}

	// 2. Empty instruction submit -> inline error without HTTP call
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 on empty: %v", err)
	}
	tt.Frame()
	if !tt.HasText("请输入提醒内容或指令") {
		t.Fatalf("expected empty instruction validation error, texts=%v", tt.Texts())
	}
	if createCount.Load() != 0 {
		t.Fatalf("expected no HTTP call on validation failure")
	}

	// 3. Test switching through all 5 frequencies
	for _, label := range []string{"周期一次性", "周期工作日", "周期每月", "周期每周"} {
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %s: %v", label, err)
		}
		tt.Frame()
	}
	// Multi-select Wednesday in Weekly mode
	if err := tt.Click("周三"); err != nil {
		t.Fatalf("click 周三: %v", err)
	}
	tt.Frame()

	// Helper to type into the instruction textarea
	focusAndType := func(accName, text string) {
		for _, ai := range tt.AccessAll() {
			if ai.Focusable && ai.Name == accName {
				tt.ClickAt(ui.Point{X: ai.Bounds.X + ai.Bounds.W/2, Y: ai.Bounds.Y + ai.Bounds.H/2})
				tt.Type(text)
				tt.Frame()
				return
			}
		}
		t.Fatalf("focusable field %q not found", accName)
	}

	// 4. schedModalGen race guard: submit slow failing request #1, close & reopen modal before response returns
	focusAndType("提醒内容", "第一次提交测试竞态守卫")
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 #1: %v", err)
	}
	select {
	case <-firstInFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow request #1")
	}
	// Close modal and immediately reopen before request #1 completes
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click 取消 to abort modal #1: %v", err)
	}
	tt.Frame()
	if err := tt.Click("新建提醒"); err != nil {
		t.Fatalf("reopen 新建提醒: %v", err)
	}
	tt.Frame()
	// Release request #1's 500 error -> MUST be discarded by schedModalGen!
	close(releaseFirst)
	time.Sleep(60 * time.Millisecond)
	tt.Frame()
	if tt.HasText("stale-first-request-error") {
		t.Fatalf("schedModalGen guard FAILED: stale error leaked into reopened modal!")
	}

	// 5. Submit valid request #2 (Weekly Monday + Wednesday) -> succeeds & adds card to Inspector!
	if err := tt.Click("周期每周"); err != nil {
		t.Fatalf("click 周期每周: %v", err)
	}
	if err := tt.Click("周三"); err != nil {
		t.Fatalf("click 周三: %v", err)
	}
	focusAndType("提醒内容", "每周一和周三汇总产品进度")
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 #2: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if len(app.CachedSchedules().Active) == 1 && tt.HasText("每周一和周三汇总产品进度") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotReq := lastCreateReq
	mu.Unlock()
	if gotReq.Kind != protocol.ScheduleKindWeekly || gotReq.Timezone != "Asia/Shanghai" || len(gotReq.Weekdays) != 2 {
		t.Fatalf("expected Weekly schedule with 2 weekdays and Asia/Shanghai tz, got %+v", gotReq)
	}
	if !tt.HasText("每周一和周三汇总产品进度") {
		t.Fatalf("expected newly created schedule rendered in Inspector, texts=%v", tt.Texts())
	}

	assertV23ZeroReactiveDiag(t, tt, "ZeroCronCreateEditModalAndGenGuard")
}

func TestHeadlessV23AdminSchedulePolicyAndScheduledRunUsage(t *testing.T) {
	var mu sync.Mutex
	var savedPolicy *protocol.SchedulePolicyConfig
	var patchCalled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings" {
			var req protocol.UpdateSystemSettingsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			savedPolicy = req.SchedulePolicy
			mu.Unlock()
			patchCalled.Store(true)
			resp := protocol.SystemSettingsDTO{
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
				SchedulePolicy: protocol.DefaultSchedulePolicy(),
			}
			if req.SchedulePolicy != nil {
				resp.SchedulePolicy = *req.SchedulePolicy
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(resp))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v23_admin.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v23-admin", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.SetCurrentUser(&protocol.UserDTO{ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u-owner", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-1")
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
		SchedulePolicy: protocol.DefaultSchedulePolicy(),
	})
	app.AdminUsage.Set(&protocol.AdminUsageResponse{
		Total: protocol.TokenUsageSummary{RequestCount: 12, InputTokens: 20000, OutputTokens: 5000, CostUSDMicros: 420_000},
		ByCallType: []protocol.AdminCallTypeUsageRow{
			{CallType: protocol.CallTypeChatMain, Group: protocol.CallGroupChat, Summary: protocol.TokenUsageSummary{RequestCount: 8, CostUSDMicros: 300_000}},
			{CallType: protocol.CallTypeScheduledRun, Group: protocol.CallGroupScheduled, Summary: protocol.TokenUsageSummary{RequestCount: 4, CostUSDMicros: 120_000}},
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	// 1. Admin System tab: verify "每人最多活跃定时提醒数" default 20 & save
	tt.Resize(1360, 3200)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()
	if !tt.HasText("每人最多活跃定时提醒数") {
		t.Fatalf("expected schedule limit setting in Admin System tab, texts=%v", tt.Texts())
	}
	if err := tt.Click("保存系统设置"); err != nil {
		t.Fatalf("click 保存系统设置: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if patchCalled.Load() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotPolicy := savedPolicy
	mu.Unlock()
	if gotPolicy == nil || gotPolicy.MaxActivePerUser != 20 {
		t.Fatalf("expected SchedulePolicy.MaxActivePerUser=20 submitted, got %+v", gotPolicy)
	}

	// 2. Admin Usage tab: verify "定时任务" row rendered in pure USD ($) with zero exchange rate
	sh.AdminTab.Set(AdminTabUsage)
	tt.Frame()
	if !tt.HasText("定时任务") || !tt.HasText("$0.12") {
		t.Fatalf("expected 定时任务 row with pure USD $0.12 in Admin Usage, texts=%v", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "CNY") || strings.Contains(txt, "¥") || strings.Contains(txt, "汇率") {
			t.Fatalf("pure USD invariant violated in Admin Usage: %q", txt)
		}
	}

	assertV23ZeroReactiveDiag(t, tt, "AdminSchedulePolicyAndScheduledRunUsage")
}

type fakeMainWinHandle struct {
	visible bool
	focused bool
	shows   int
	focuses int
}

func (f *fakeMainWinHandle) Show()           { f.visible = true; f.shows++ }
func (f *fakeMainWinHandle) Hide()           { f.visible = false; f.focused = false }
func (f *fakeMainWinHandle) Focus()          { f.focused = true; f.focuses++ }
func (f *fakeMainWinHandle) IsVisible() bool { return f.visible }
func (f *fakeMainWinHandle) IsFocused() bool { return f.focused }

func TestV23NotificationRoutingStandaloneMainApprovalAndFallback(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true},
		{ID: "bot-2", UserID: "u1", Name: "工作助手"},
	})
	sh.App.SetSelectedBotID("bot-1")
	sh.App.Messages.Set([]protocol.MessageDTO{
		{
			ID: "m-sched-ap", BotID: "bot-2", Seq: 1, Role: protocol.MessageRoleAssistant,
			Content: "定时任务请求发送邮件", Status: protocol.MessageStatusCompleted, CreatedAt: now,
			Approvals: []protocol.ToolApprovalDTO{{
				ID:         "ap-sched-1",
				BotID:      "bot-2",
				Source:     protocol.ToolApprovalSourceScheduled,
				SourceKey:  "oauth:google_gmail",
				HumanTitle: "发送 Gmail 邮件",
				Status:     protocol.ToolApprovalPending,
			}},
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	ds := NewDesktopShell(sh)
	win := &fakeMainWinHandle{visible: false, focused: false} // hidden to tray / Dock
	ds.AttachMainWindowHandle(win)
	ds.appIsActive = func() bool { return false }
	ds.onShowApp = func() {}

	var sentOpts []mygo.NotificationOptions
	ds.notificationsSupported = func() bool { return true }
	ds.sendNativeNotification = func(opts mygo.NotificationOptions) error {
		sentOpts = append(sentOpts, opts)
		return nil
	}

	// 1. Trigger unattended approval notification while window is hidden -> stateless ID emitted
	apID := "ap-sched-1"
	ds.NotifyScheduleTriggered(protocol.ScheduleTriggeredEventData{
		ScheduleID:    "sc-1",
		ScheduleRunID: "run-1",
		ScheduleTitle: "每日邮件汇总",
		BotID:         "bot-2",
		BotName:       "工作助手",
		Preview:       "请确认发送今日工作简报",
		ApprovalID:    &apID,
	})
	if len(sentOpts) != 1 || sentOpts[0].ID != "fairy:approval:bot-2:ap-sched-1" {
		t.Fatalf("expected stateless approval notif ID, got %+v", sentOpts)
	}

	// 2. Click notification while on Settings route & hidden window -> restores main window, RouteChat, selects bot-2, highlights ap-sched-1
	sh.ActiveRoute.Set(RouteSettings)
	tt.Frame()
	ds.HandleNotificationClick(sentOpts[0].ID)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if sh.ActiveRoute.Peek() == RouteChat && sh.App.HighlightedApprovalID.Peek() == "ap-sched-1" && sh.App.SelectedBotID.Peek() == "bot-2" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !win.visible || !win.focused || sh.ActiveRoute.Peek() != RouteChat || sh.App.HighlightedApprovalID.Peek() != "ap-sched-1" {
		t.Fatalf("expected main window shown+focused on RouteChat with approval highlighted, vis=%v foc=%v route=%q ap=%q",
			win.visible, win.focused, sh.ActiveRoute.Peek(), sh.App.HighlightedApprovalID.Peek())
	}

	// 3. Notifications unsupported (e.g. macOS `go run` dev mode) -> silent graceful Toast fallback, no panic/error
	var toastTitle, toastBody string
	sh.App.OnToast = func(title, body, _ string) {
		toastTitle, toastBody = title, body
	}
	ds.notificationsSupported = func() bool { return false }
	win.Hide()
	ds.NotifyScheduleTriggered(protocol.ScheduleTriggeredEventData{
		ScheduleID:    "sc-2",
		ScheduleRunID: "run-2",
		ScheduleTitle: "喝水提醒",
		BotID:         "bot-1",
		BotName:       "Fairy",
		Preview:       "该起来喝一杯水啦",
	})
	tt.Frame()
	if toastTitle != "Fairy" || !strings.Contains(toastBody, "喝一杯水") {
		t.Fatalf("expected graceful Toast fallback when unsupported, got title=%q body=%q", toastTitle, toastBody)
	}

	assertV23ZeroReactiveDiag(t, tt, "NotificationRoutingStandaloneMainApprovalAndFallback")
}

func TestHeadlessV23ScheduleToggleFailureRevertsWithoutPingPong(t *testing.T) {
	var patchCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/v1/schedules/sc-fail" {
			patchCount.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrValidation, "活跃定时提醒已达上限", nil))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v23_toggle_revert.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v23-revert", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	now := time.Now().UTC()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Email: "u1@fairy.test", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-1")
	app.SetSchedules(protocol.ListSchedulesResponse{
		Paused: []protocol.ScheduleDTO{{
			ID:          "sc-fail",
			UserID:      "u1",
			BotID:       "bot-1",
			Title:       "上限测试提醒",
			Instruction: "测试启停失败回滚",
			Kind:        protocol.ScheduleKindDaily,
			TimeOfDay:   "09:00",
			Timezone:    "Asia/Shanghai",
			Status:      protocol.ScheduleStatusPaused,
			PauseReason: "已手动暂停",
			CreatedAt:   now,
			UpdatedAt:   now,
		}},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabSchedules)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	// Manual pause must NOT display an error warning banner.
	if tt.HasText("已手动暂停") {
		t.Fatalf("manual pause should not show amber warning banner, texts=%v", tt.Texts())
	}

	// Click toggle switch -> server rejects with 400 -> must revert cleanly with ZERO ping-pong (exactly 1 PATCH).
	if err := tt.Click("启停提醒 测试启停失败回滚"); err != nil {
		t.Fatalf("click schedule switch: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("活跃定时提醒已达上限") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Let several extra frames settle to prove zero recursive re-triggers.
	for i := 0; i < 6; i++ {
		tt.Advance(30 * time.Millisecond)
		tt.Frame()
	}
	if !tt.HasText("活跃定时提醒已达上限") {
		t.Fatalf("expected inline error shown on failed toggle, texts=%v", tt.Texts())
	}
	if got := patchCount.Load(); got != 1 {
		t.Fatalf("expected strictly 1 PATCH call (zero switch revert ping-pong), got %d", got)
	}

	assertV23ZeroReactiveDiag(t, tt, "ScheduleToggleFailureRevertsWithoutPingPong")
}

func TestV23NotificationClickBlockedWhenLoggedOutOrCrossAccount(t *testing.T) {
	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)

	ds := NewDesktopShell(sh)
	win := &fakeMainWinHandle{visible: false, focused: false}
	ds.AttachMainWindowHandle(win)
	ds.onShowApp = func() {}

	// 1. Foreign / unknown bot notification click -> focuses window, does NOT select foreign bot or highlight approval.
	ds.HandleNotificationClick("fairy:approval:bot-foreign:ap-secret")
	tt.Frame()
	if !win.visible || !win.focused {
		t.Fatalf("expected main window focused even for stale notification")
	}
	if sh.App.SelectedBotID.Peek() != "bot-1" || sh.App.HighlightedApprovalID.Peek() != "" {
		t.Fatalf("foreign notification must not select bot or highlight approval: bot=%q ap=%q",
			sh.App.SelectedBotID.Peek(), sh.App.HighlightedApprovalID.Peek())
	}

	// 2. Hostile / malformed notification IDs -> zero panics, zero state pollution.
	ds.HandleNotificationClick("fairy:approval::\n\x00")
	ds.HandleNotificationClick("fairy:approval:bot-1:" + strings.Repeat("x", 300))
	tt.Frame()
	if sh.App.HighlightedApprovalID.Peek() != "" {
		t.Fatalf("malformed notification must not highlight approval")
	}

	// 3. Logged-out state (GateLogin) -> even valid bot-1 ID must not highlight approval or select bot.
	sh.App.SetGate(model.GateLogin)
	sh.App.SetCurrentUser(nil)
	tt.Frame()
	ds.HandleNotificationClick("fairy:approval:bot-1:ap-1")
	tt.Frame()
	if sh.App.HighlightedApprovalID.Peek() != "" {
		t.Fatalf("logged-out notification click must not set HighlightedApprovalID, got %q", sh.App.HighlightedApprovalID.Peek())
	}

	assertV23ZeroReactiveDiag(t, tt, "NotificationClickBlockedWhenLoggedOutOrCrossAccount")
}

func TestHeadlessV23CompletedScheduleCardHidesRawInternalCodesAndUIThreadFocus(t *testing.T) {
	sh := newTestShell(t)
	now := time.Now().UTC()
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}})
	sh.App.SetSelectedBotID("bot-1")
	sh.App.SetSchedules(protocol.ListSchedulesResponse{
		Completed: []protocol.ScheduleDTO{
			{
				ID:          "sc-c1",
				UserID:      "u1",
				BotID:       "bot-1",
				Title:       "迟到提醒卡片",
				Instruction: "迟到补发测试",
				Kind:        protocol.ScheduleKindOnce,
				Timezone:    "Asia/Shanghai",
				Status:      protocol.ScheduleStatusCompleted,
				LastError:   "late_noticed_after_downtime",
				LastRunAt:   &now,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
			{
				ID:          "sc-c2",
				UserID:      "u1",
				BotID:       "bot-1",
				Title:       "超时跳过卡片",
				Instruction: "超时跳过测试",
				Kind:        protocol.ScheduleKindOnce,
				Timezone:    "Asia/Shanghai",
				Status:      protocol.ScheduleStatusCompleted,
				LastError:   "missed_over_24h",
				LastRunAt:   &now,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
			{
				ID:          "sc-c3",
				UserID:      "u1",
				BotID:       "bot-1",
				Title:       "未知码兜底卡片",
				Instruction: "未知内部码兜底测试",
				Kind:        protocol.ScheduleKindOnce,
				Timezone:    "Asia/Shanghai",
				Status:      protocol.ScheduleStatusCompleted,
				LastError:   "custom_internal_err_code",
				LastRunAt:   &now,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
		},
	})

	var uiCtx *ui.Context
	var dispatchCalls atomic.Int32
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) {
				dispatchCalls.Add(1)
				uiCtx.Post(fn)
			})
		}
		renderRootView(sh)
	}, 1360, 860)

	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabSchedules)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	// Expand completed section ("已完成（3）") and assert friendly Chinese copy & zero raw underscore internal codes.
	if err := tt.Click("切换已完成提醒"); err != nil {
		t.Fatalf("expand completed schedules: %v", err)
	}
	tt.Frame()

	allText := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"已迟到补发", "已超时跳过", "任务状态已更新"} {
		if !strings.Contains(allText, want) {
			t.Fatalf("P2-2: expected friendly label %q in rendered completed cards, got:\n%s", want, allText)
		}
	}
	for _, forbidden := range []string{"late_noticed_after_downtime", "missed_over_24h", "custom_internal_err_code"} {
		if strings.Contains(allText, forbidden) {
			t.Fatalf("P2-2: raw internal error code %q leaked into desktop UI:\n%s", forbidden, allText)
		}
	}

	// P2-3: Verify HandleNotificationClick dispatches FocusMainWindow onto the UI thread via App.RunOnUI (not directly on caller goroutine).
	ds := NewDesktopShell(sh)
	win := &fakeMainWinHandle{visible: false, focused: false}
	ds.AttachMainWindowHandle(win)
	ds.onShowApp = func() {}

	beforeDispatch := dispatchCalls.Load()
	ds.HandleNotificationClick("fairy:chat:bot-1")
	if win.visible || win.focused {
		t.Fatalf("P2-3: expected FocusMainWindow to be queued via App.RunOnUI, not executed synchronously off UI thread")
	}
	if dispatchCalls.Load() <= beforeDispatch {
		t.Fatalf("P2-3: expected HandleNotificationClick to dispatch focus onto App.RunOnUI")
	}
	tt.Frame()
	if !win.visible || !win.focused {
		t.Fatalf("P2-3: expected queued FocusMainWindow to execute on UI frame")
	}

	assertV23ZeroReactiveDiag(t, tt, "CompletedScheduleCardHidesRawInternalCodesAndUIThreadFocus")
}
