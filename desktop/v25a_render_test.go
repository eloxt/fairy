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
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertV25AZeroReactiveDiag(t *testing.T, tt *ui.Tester, name string) {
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

func assertNoTechnicalJargon(t *testing.T, texts []string, contextName string) {
	t.Helper()
	banned := []string{"NO_OUTPUT", "<fairy_no_output", "<fairy_notification", "sleep_archive", "sleep_merge", "cron"}
	for _, txt := range texts {
		// Admin -> System includes the admin-only system prompt template editor whose PRD Appendix A
		// default intentionally documents the hidden <fairy_no_output/> monitoring protocol.
		if strings.HasPrefix(contextName, "AdminMemorySleep-") && txt == prompttmpl.DefaultSystemPromptTemplate {
			continue
		}
		low := strings.ToLower(txt)
		for _, bad := range banned {
			if strings.Contains(low, strings.ToLower(bad)) {
				t.Fatalf("%s: leaked technical jargon %q in UI text %q", contextName, bad, txt)
			}
		}
	}
}

func TestV25ANotifierQuietHoursSuppressionAndActiveForeground(t *testing.T) {
	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true},
		{ID: "bot-2", UserID: "u1", Name: "工作助手", AvatarIcon: "briefcase", AvatarColor: "sky"},
	})
	sh.App.SetSelectedBotID("bot-1")

	ds := NewDesktopShell(sh)
	win := &fakeMainWinHandle{visible: false, focused: false}
	ds.AttachMainWindowHandle(win)
	ds.appIsActive = func() bool { return false }
	ds.onShowApp = func() {}

	var mu sync.Mutex
	var sent []mygo.NotificationOptions
	ds.notificationsSupported = func() bool { return true }
	ds.sendNativeNotification = func(opts mygo.NotificationOptions) error {
		mu.Lock()
		sent = append(sent, opts)
		mu.Unlock()
		return nil
	}

	var toastCount atomic.Int32
	sh.App.OnToast = func(_, _, _ string) {
		toastCount.Add(1)
	}

	loc := time.FixedZone("CST", 8*3600)
	mkTime := func(h, m int) time.Time {
		return time.Date(2026, 6, 15, h, m, 0, 0, loc)
	}
	apID := "ap-qh-1"

	// Enable cross-midnight quiet hours: 22:00 - 08:00
	sh.App.SetQuietHours(true, 22, 8)

	// 1. Inside quiet hours (22:00 & 07:59): suppress background reply, scheduled reminder, AND write-approval notifications
	for _, ts := range []time.Time{mkTime(22, 0), mkTime(2, 30), mkTime(7, 59)} {
		ds.SetNowFunc(func() time.Time { return ts })
		ds.NotifyRunFinishedIfUnfocused("bot-2", "工作助手", "**后台回复**已完成")
		ds.NotifyScheduleTriggered(protocol.ScheduleTriggeredEventData{
			ScheduleID:    "sc-1",
			ScheduleRunID: "run-1",
			ScheduleTitle: "晨间简报",
			BotID:         "bot-2",
			BotName:       "工作助手",
			Preview:       "今日待办 3 项",
		})
		ds.NotifyScheduleTriggered(protocol.ScheduleTriggeredEventData{
			ScheduleID:    "sc-2",
			ScheduleRunID: "run-2",
			ScheduleTitle: "发邮件确认",
			BotID:         "bot-2",
			BotName:       "工作助手",
			Preview:       "请确认发送邮件",
			ApprovalID:    &apID,
		})
	}
	mu.Lock()
	if len(sent) != 0 || toastCount.Load() != 0 {
		mu.Unlock()
		t.Fatalf("expected 0 notifications during quiet hours, got sent=%d toasts=%d", len(sent), toastCount.Load())
	}
	mu.Unlock()

	// 2. Outside quiet hours boundaries (21:59 and 08:00): notifications deliver & sanitize markdown/protocol tags
	ds.SetNowFunc(func() time.Time { return mkTime(21, 59) })
	ds.NotifyRunFinishedIfUnfocused("bot-2", "工作助手", "**重要更新** <fairy_notification>hidden</fairy_notification>")
	ds.SetNowFunc(func() time.Time { return mkTime(8, 0) })
	ds.NotifyScheduleTriggered(protocol.ScheduleTriggeredEventData{
		ScheduleID:    "sc-1",
		ScheduleRunID: "run-1",
		ScheduleTitle: "晨间简报",
		BotID:         "bot-2",
		BotName:       "工作助手",
		Preview:       "## 今日有 2 个会议",
	})
	ds.NotifyScheduleTriggered(protocol.ScheduleTriggeredEventData{
		ScheduleID:    "sc-2",
		ScheduleRunID: "run-2",
		ScheduleTitle: "发邮件确认",
		BotID:         "bot-2",
		BotName:       "工作助手",
		Preview:       "请确认发送周报",
		ApprovalID:    &apID,
	})
	mu.Lock()
	if len(sent) != 3 {
		mu.Unlock()
		t.Fatalf("expected 3 notifications outside quiet hours, got %d (%+v)", len(sent), sent)
	}
	if sent[0].Body != "重要更新" || strings.Contains(sent[0].Body, "fairy_notification") {
		mu.Unlock()
		t.Fatalf("expected sanitized reply notification body, got %q", sent[0].Body)
	}
	if sent[1].Body != "今日有 2 个会议" {
		mu.Unlock()
		t.Fatalf("expected markdown-stripped schedule notification body, got %q", sent[1].Body)
	}
	if sent[2].Group != "fairy-approval" {
		mu.Unlock()
		t.Fatalf("expected approval notification group, got %+v", sent[2])
	}
	mu.Unlock()

	// 3. Quiet hours disabled -> delivers even at 23:30
	sh.App.SetQuietHours(false, 22, 8)
	ds.SetNowFunc(func() time.Time { return mkTime(23, 30) })
	ds.NotifyRunFinishedIfUnfocused("bot-2", "工作助手", "深夜测试消息")
	mu.Lock()
	if len(sent) != 4 {
		mu.Unlock()
		t.Fatalf("expected notification delivered when quiet hours disabled, got %d", len(sent))
	}
	mu.Unlock()

	// 4. Foreground active bot is still suppressed while unread counter / timeline remains unaffected
	win.Show()
	win.Focus()
	ds.appIsActive = func() bool { return true }
	sh.ActiveRoute.Set(RouteChat)
	ds.NotifyRunFinishedIfUnfocused("bot-1", "Fairy", "前台当前助手消息")
	mu.Lock()
	if len(sent) != 4 {
		mu.Unlock()
		t.Fatalf("expected foreground active bot notification suppressed, got %d", len(sent))
	}
	mu.Unlock()
}

func TestHeadlessV25ASettingsQuietHoursAndPersistence(t *testing.T) {
	sh := newTestShell(t)
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)
	tt.Frame()

	if !tt.HasText("通知") || !tt.HasText("通知安静时段") {
		t.Fatalf("expected Quiet Hours section in 设置→通用, texts=%v", tt.Texts())
	}
	if tt.HasText("23:00") || tt.HasText("次日") {
		t.Fatalf("expected Quiet Hours time pickers collapsed when switch is off, texts=%v", tt.Texts())
	}

	// Enable Quiet Hours via switch click
	if err := tt.Click("通知安静时段"); err != nil {
		t.Fatalf("click 通知安静时段 switch: %v", err)
	}
	tt.Frame()
	if !tt.HasText("安静时段") || !tt.HasText("次日") {
		t.Fatalf("expected expanded quiet hours pickers with 次日 for default 23:00-08:00, texts=%v", tt.Texts())
	}
	en, startH, endH := sh.App.QuietHoursPrefs()
	if !en || startH != 23 || endH != 8 {
		t.Fatalf("expected persisted (true,23,8), got (%v,%d,%d)", en, startH, endH)
	}

	// Switch to daytime window (13:00-15:00): 次日 indicator hides
	sh.App.SetQuietHours(true, 13, 15)
	tt.Frame()
	if tt.HasText("次日") {
		t.Fatalf("expected 次日 hidden for daytime quiet hours 13:00-15:00, texts=%v", tt.Texts())
	}

	assertNoTechnicalJargon(t, tt.Texts(), "SettingsQuietHours")
	assertV25AZeroReactiveDiag(t, tt, "SettingsQuietHours")
}

func TestHeadlessV25AScheduleSilentCheckboxAndLastCheckCard(t *testing.T) {
	var mu sync.Mutex
	var postBody map[string]any
	var postDone atomic.Bool
	now := time.Now().UTC()
	nextRun := now.Add(2 * time.Hour)
	checkedAt := now.Add(-10 * time.Minute)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v1/schedules" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			postBody = body
			mu.Unlock()
			postDone.Store(true)
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"id":                  "sc-created-silent",
				"user_id":             "u1",
				"bot_id":              "bot-1",
				"title":               "每日服务巡检",
				"instruction":         "每天巡检线上日志，有异常再提醒",
				"kind":                "daily",
				"time_of_day":         "08:30",
				"timezone":            "Asia/Shanghai",
				"status":              "active",
				"next_run_at":         nextRun.Format(time.RFC3339),
				"silent_if_no_change": true,
				"created_at":          now.Format(time.RFC3339),
				"updated_at":          now.Format(time.RFC3339),
			}))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v25_sched_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v25-sched-ui", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true}})
	app.SetSelectedBotID("bot-1")
	app.SetSchedules(protocol.ListSchedulesResponse{
		Active: []protocol.ScheduleDTO{
			{
				ID:          "sc-silent-card",
				UserID:      "u1",
				BotID:       "bot-1",
				Title:       "磁盘监控",
				Instruction: "每小时检查磁盘空间",
				Kind:        protocol.ScheduleKindDaily,
				TimeOfDay:   "09:00",
				Timezone:    "Asia/Shanghai",
				Status:      protocol.ScheduleStatusActive,
				NextRunAt:   &nextRun,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
			{
				ID:                  "sc-autopaused-card",
				UserID:              "u1",
				BotID:               "bot-1",
				Title:               "异常暂停测试",
				Instruction:         "检查异常接口",
				Kind:                protocol.ScheduleKindDaily,
				TimeOfDay:           "10:00",
				Timezone:            "Asia/Shanghai",
				Status:              protocol.ScheduleStatusPaused,
				ConsecutiveFailures: 3,
				PauseReason:         "连续 3 次执行失败，已自动暂停",
				CreatedAt:           now,
				UpdatedAt:           now,
			},
		},
	})
	app.ScheduleMeta.Set(map[string]model.ScheduleV25Meta{
		"sc-silent-card": {
			SilentIfNoChange: true,
			LastCheckStatus:  model.ScheduleCheckStatusNormal,
			LastCheckedAt:    &checkedAt,
		},
		"sc-autopaused-card": {
			SilentIfNoChange: true,
			LastCheckStatus:  model.ScheduleCheckStatusFailed,
			LastCheckedAt:    &checkedAt,
		},
	})
	sh.InspectorOpen.Set(true)
	sh.InspectorTab.Set(InspectorTabSchedules)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)
	tt.Frame()

	// 1. Verify normal silent card shows last check line and auto-paused card prioritizes amber banner
	var foundNormalLine bool
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "最近一次检查：正常/无事 ·") {
			foundNormalLine = true
		}
		if strings.Contains(txt, "最近一次检查：检查异常 ·") {
			t.Fatalf("auto-paused card should prioritize amber banner over last-check line, texts=%v", tt.Texts())
		}
	}
	if !foundNormalLine {
		t.Fatalf("expected silent card to show last check status line, texts=%v", tt.Texts())
	}

	// 2. Open "+ 新建提醒" modal, check "无异常或无新内容时静默不打扰", verify sub-hint & POST payload
	if err := tt.Click("+ 新建提醒"); err != nil {
		t.Fatalf("click + 新建提醒: %v", err)
	}
	tt.Frame()
	if !tt.HasText("无异常或无新内容时静默不打扰") {
		t.Fatalf("expected silent checkbox in schedule modal, texts=%v", tt.Texts())
	}
	if tt.HasText("例行检查无变化时仅记录巡检时间，不发消息也不弹通知") {
		t.Fatalf("expected silent sub-hint hidden while checkbox is unchecked by default")
	}

	if err := tt.Click("无异常或无新内容时静默不打扰"); err != nil {
		t.Fatalf("click silent checkbox: %v", err)
	}
	tt.Frame()
	if !tt.HasText("例行检查无变化时仅记录巡检时间，不发消息也不弹通知") {
		t.Fatalf("expected silent sub-hint visible after checking silent box, texts=%v", tt.Texts())
	}

	if err := tt.Click("提醒内容"); err != nil {
		t.Fatalf("focus 提醒内容: %v", err)
	}
	tt.Type("每天巡检线上日志，有异常再提醒")
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !postDone.Load() {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if !postDone.Load() {
		t.Fatalf("expected POST /v1/schedules to be called")
	}
	mu.Lock()
	if got, _ := postBody["silent_if_no_change"].(bool); !got {
		mu.Unlock()
		t.Fatalf("expected silent_if_no_change=true in POST payload, got %+v", postBody)
	}
	mu.Unlock()

	assertNoTechnicalJargon(t, tt.Texts(), "ScheduleSilentModalAndCard")
	assertV25AZeroReactiveDiag(t, tt, "ScheduleSilentModalAndCard")
}

func TestHeadlessV25AScheduledSendStripAndRateLimitResumePill(t *testing.T) {
	var putCalled atomic.Bool
	var delCalled atomic.Bool
	now := time.Now().UTC()
	retryAt := now.Add(15 * time.Minute)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/v1/bots/bot-1/scheduled-send":
			var req model.UpsertScheduledSendRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			putCalled.Store(true)
			_ = json.NewEncoder(w).Encode(protocol.OK(model.ScheduledSendDTO{
				ID:        "ss-resume-1",
				UserID:    "u1",
				BotID:     "bot-1",
				Content:   req.Content,
				SendAt:    req.SendAt,
				Status:    model.ScheduledSendStatusPending,
				Source:    req.Source,
				CreatedAt: now,
				UpdatedAt: now,
			}))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/bots/bot-1/scheduled-send":
			delCalled.Store(true)
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"deleted": true}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v25_ss_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v25-ss-ui", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true}})
	app.SetSelectedBotID("bot-1")
	app.Messages.Set([]protocol.MessageDTO{
		{
			ID:        "u-msg-rl",
			BotID:     "bot-1",
			Seq:       1,
			Role:      protocol.MessageRoleUser,
			Content:   "帮我把这份报告继续写完",
			Status:    protocol.MessageStatusFailed,
			CreatedAt: now,
		},
	})
	app.RetryableMsgIDs.Set(map[string]bool{"u-msg-rl": true})
	app.SetRateLimitFailureForTest(model.RateLimitFailureInfo{
		BotID:        "bot-1",
		UserMsgID:    "u-msg-rl",
		RetryAfterAt: &retryAt,
		Message:      "上游限流",
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 860)
	tt.Frame()

	// 1. Verify emerald auto-resume pill appears next to failed user message
	expectedLabel, _ := model.FormatRateLimitResumeButtonLabel(model.RateLimitFailureInfo{RetryAfterAt: &retryAt}, model.LoadLocationOrLocal(app.LocalTimezone()), time.Now())
	if !tt.HasText(expectedLabel) {
		t.Fatalf("expected rate-limit resume pill %q, texts=%v", expectedLabel, tt.Texts())
	}

	// Click auto-resume pill -> PUT /v1/bots/bot-1/scheduled-send -> pending strip appears
	if err := tt.Click(expectedLabel); err != nil {
		t.Fatalf("click rate-limit resume pill: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !putCalled.Load() {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	for time.Now().Before(deadline) {
		tt.Frame()
		if ss, ok := app.BotScheduledSends.Peek()["bot-1"]; ok && ss.IsActive() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if !putCalled.Load() {
		t.Fatalf("expected PUT scheduled-send to be called")
	}

	var foundStrip bool
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "自动发送「继续」") {
			foundStrip = true
		}
	}
	if !foundStrip {
		t.Fatalf("expected composer pending scheduled send strip, texts=%v", tt.Texts())
	}

	// 2. Offline mode disables cancel click
	app.OfflineMode.Set(true)
	tt.Frame()
	_ = tt.Click("取消自动发送")
	tt.Frame()
	if delCalled.Load() {
		t.Fatalf("expected offline mode to prevent DELETE scheduled-send")
	}

	// 3. Online cancel calls DELETE and dismisses strip
	app.OfflineMode.Set(false)
	tt.Frame()
	if err := tt.Click("取消自动发送"); err != nil {
		t.Fatalf("click 取消自动发送: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !delCalled.Load() {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	for time.Now().Before(deadline) {
		tt.Frame()
		if _, ok := app.BotScheduledSends.Peek()["bot-1"]; !ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if !delCalled.Load() {
		t.Fatalf("expected DELETE scheduled-send to be called")
	}

	assertNoTechnicalJargon(t, tt.Texts(), "ScheduledSendAndRateLimit")
	assertV25AZeroReactiveDiag(t, tt, "ScheduledSendAndRateLimit")
}

func TestHeadlessV25AMemoryGovernanceAdminAndDualTheme(t *testing.T) {
	var sleepPatched atomic.Bool
	var restoreCalled atomic.Bool
	now := time.Now().UTC()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings":
			sleepPatched.Store(true)
			pol := model.DefaultMemorySleepPolicy()
			pol.Enabled = false
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"memory_sleep": pol,
				"memory_sleep_status": model.MemorySleepOverviewDTO{
					LastRunAt:  &now,
					LastStatus: "idle",
				},
			}))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/memories/mem-old-1":
			restoreCalled.Store(true)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.MemoryDTO{
				ID:        "mem-old-1",
				UserID:    "u1",
				Scope:     protocol.MemoryScopeGlobal,
				Tier:      protocol.MemoryTierHot,
				Status:    protocol.MemoryStatusActive,
				Content:   "偏好喝燕麦拿铁",
				CreatedAt: now,
				UpdatedAt: now,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"scope": "global",
				"memories": []map[string]any{{
					"id":         "mem-old-1",
					"user_id":    "u1",
					"scope":      "global",
					"tier":       "hot",
					"status":     "active",
					"content":    "偏好喝燕麦拿铁",
					"created_at": now.Format(time.RFC3339),
					"updated_at": now.Format(time.RFC3339),
				}},
				"budget": protocol.MemoryBudgetDTO{UsedTokens: 50, MaxTokens: 1000, UsedCount: 1, MaxCount: 100},
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v25_mem_admin.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v25-mem-ui", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Admin", Role: protocol.RoleAdmin, Status: protocol.UserStatusActive})
	app.SetGate(model.GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true}})
	app.SetSelectedBotID("bot-1")

	sleepCfg := model.DefaultMemorySleepPolicy()
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		SchedulePolicy: protocol.SchedulePolicyConfig{MaxActivePerUser: 20},
	})
	app.AdminMemorySleep.Set(&model.SystemSettingsV25Meta{
		MemorySleep: &sleepCfg,
		MemorySleepStatus: &model.MemorySleepOverviewDTO{
			LastRunAt:         &now,
			LastStatus:        "healthy",
			CompletedUsers24h: 5,
		},
	})

	// Populate global memory panel with archived cold memory & V2.5 metadata
	app.GlobalMemory.Memories.Set([]protocol.MemoryDTO{{
		ID:        "mem-old-1",
		UserID:    "u1",
		Scope:     protocol.MemoryScopeGlobal,
		Tier:      protocol.MemoryTierCold,
		Status:    protocol.MemoryStatusActive,
		Content:   "偏好喝燕麦拿铁",
		CreatedAt: now,
		UpdatedAt: now,
	}})
	app.GlobalMemory.MemoryMeta.Set(map[string]model.MemoryV25Meta{
		"mem-old-1": {ArchivedReason: "sleep_archive"},
	})
	app.GlobalMemory.Budget.Set(protocol.MemoryBudgetDTO{UsedTokens: 120, MaxTokens: 1000, UsedCount: 0, MaxCount: 100})

	// Verify revision action labels map cleanly
	if got := memoryActionLabel(model.MemoryActionSleepArchive); got != "自动归档" {
		t.Fatalf("expected 自动归档, got %q", got)
	}
	if got := memoryActionLabel(model.MemoryActionSleepMerge); got != "自动整合" {
		t.Fatalf("expected 自动整合, got %q", got)
	}

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 1100)
	tt.Frame()

	// 1. Test both Light and Dark themes across Admin -> 系统, Settings -> 全局画像, Settings -> 通用, Chat + Inspector
	themes := []struct {
		name  string
		theme *ui.Theme
	}{
		{"light", buildMacLightTheme(ui.Preferences{})},
		{"dark", buildMacDarkTheme(ui.Preferences{})},
	}
	for _, tc := range themes {
		uiCtx.SetTheme(tc.theme)

		// Admin -> 系统 (Memory Sleep Governance)
		sh.ActiveRoute.Set(RouteAdmin)
		sh.AdminTab.Set(AdminTabSystem)
		tt.Frame()
		if !tt.HasText("记忆长期治理") || !tt.HasText("夜间记忆自动整理") {
			t.Fatalf("theme=%s: expected 记忆长期治理 in Admin→系统, texts=%v", tc.name, tt.Texts())
		}
		assertNoTechnicalJargon(t, tt.Texts(), "AdminMemorySleep-"+tc.name)

		// Settings -> 全局画像 (Memory panel loading, archived reason, restore)
		sh.ActiveRoute.Set(RouteSettings)
		sh.SettingsTab.Set(SettingsTabProfile)
		tt.Frame()
		if !tt.HasText("更多较早记忆（1 条）") {
			t.Fatalf("theme=%s: expected cold memory toggle in 全局画像, texts=%v", tc.name, tt.Texts())
		}
		assertNoTechnicalJargon(t, tt.Texts(), "GlobalMemory-"+tc.name)

		// Settings -> 通用 (Quiet hours)
		sh.SettingsTab.Set(SettingsTabGeneral)
		tt.Frame()
		if !tt.HasText("通知安静时段") {
			t.Fatalf("theme=%s: expected 通知安静时段 in 通用, texts=%v", tc.name, tt.Texts())
		}
		assertNoTechnicalJargon(t, tt.Texts(), "SettingsGeneral-"+tc.name)

		// Chat + Inspector Schedules
		sh.ActiveRoute.Set(RouteChat)
		sh.InspectorOpen.Set(true)
		sh.InspectorTab.Set(InspectorTabSchedules)
		tt.Frame()
		assertNoTechnicalJargon(t, tt.Texts(), "ChatInspector-"+tc.name)
	}

	// 2. Toggle 夜间记忆自动整理 switch -> PATCH /v1/admin/settings
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	tt.Resize(1280, 3200)
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()
	if err := tt.Click("夜间记忆自动整理"); err != nil {
		t.Fatalf("click 夜间记忆自动整理: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !sleepPatched.Load() {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if !sleepPatched.Load() {
		t.Fatalf("expected PATCH /v1/admin/settings for memory_sleep toggle")
	}

	// 3. Expand cold memory in 全局画像 and click 恢复
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabProfile)
	tt.Frame()
	if err := tt.Click("更多较早记忆（1 条）"); err != nil {
		t.Fatalf("expand cold memory: %v", err)
	}
	tt.Frame()
	if !tt.HasText("夜间自动归档") {
		t.Fatalf("expected natural-language archive reason 夜间自动归档, texts=%v", tt.Texts())
	}
	if err := tt.Click("恢复"); err != nil {
		t.Fatalf("click 恢复 on cold memory: %v", err)
	}
	memRestoredHot := func() bool {
		for _, m := range app.GlobalMemory.Memories.Peek() {
			if m.ID == "mem-old-1" && m.Tier == protocol.MemoryTierHot {
				return true
			}
		}
		return false
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (!restoreCalled.Load() || app.MemoryRestoreBusyIDs.Peek()["mem-old-1"] || app.GlobalMemory.Loading.Peek() || !memRestoredHot()) {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	tt.Frame()
	if !restoreCalled.Load() {
		t.Fatalf("expected PATCH /v1/memories/mem-old-1 on 恢复 click")
	}
	if !memRestoredHot() {
		t.Fatalf("expected mem-old-1 to reload as hot tier after restore")
	}

	// 4. Verify loading state indicator renders cleanly when Loading=true and Memories empty
	app.GlobalMemory.Memories.Set(nil)
	app.GlobalMemory.Loading.Set(true)
	tt.Frame()
	if !tt.HasText("正在加载记忆…") {
		t.Fatalf("expected loading state text 正在加载记忆…, texts=%v", tt.Texts())
	}
	app.GlobalMemory.Loading.Set(false)
	tt.Frame()

	assertV25AZeroReactiveDiag(t, tt, "MemoryGovernanceAdminAndDualTheme")
}

func TestInspectorLocalModals_BlockChatShortcutsAndCleanup(t *testing.T) {
	// D-P1-3: Inspector view-local schedule/memory modals registered via BindBlockingModal must flip
	// ShellUI.HasBlockingModalOpen()=true while open, return to false on close, and release cleanly on unmount.
	sh := newTestShell(t)
	openSig := ui.NewSignal(false)
	mounted := ui.NewSignal(true)

	tt := ui.NewTester(func() {
		ui.Show(mounted.Get, func() {
			sh.BindBlockingModal(openSig)
			ui.Text("panel")
		})
	}, 400, 300)
	tt.Frame()

	if sh.HasBlockingModalOpen() {
		t.Fatalf("expected HasBlockingModalOpen()=false initially")
	}

	openSig.Set(true)
	tt.Frame()
	if !sh.HasBlockingModalOpen() {
		t.Fatalf("D-P1-3: expected HasBlockingModalOpen()=true while local modal is open")
	}

	openSig.Set(false)
	tt.Frame()
	if sh.HasBlockingModalOpen() {
		t.Fatalf("D-P1-3: expected HasBlockingModalOpen()=false after local modal closes")
	}

	// Open again, then unmount the view directly without closing -> OnCleanup must decrement counter!
	openSig.Set(true)
	tt.Frame()
	if !sh.HasBlockingModalOpen() {
		t.Fatalf("expected HasBlockingModalOpen()=true before unmount")
	}
	mounted.Set(false)
	tt.Frame()
	if sh.HasBlockingModalOpen() {
		t.Fatalf("D-P1-3: expected OnCleanup to release blocking modal count on unmount")
	}

	assertV25AZeroReactiveDiag(t, tt, "InspectorLocalModalsBlocking")
}

func TestStandaloneBotWindow_V25A_LightAndDarkZeroWarnings(t *testing.T) {
	// D-P2-3: Standalone single-bot window renders V2.5-A rate-limit pill, scheduled-send banner,
	// and Inspector tabs cleanly in both Light & Dark themes with 0 reactive warnings.
	sh := newTestShell(t)
	now := time.Now().UTC()
	bot := protocol.BotDTO{ID: "bot-solo", UserID: "u1", Name: "SoloFairy", AvatarIcon: "spark", AvatarColor: "emerald"}
	sh.App.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	sh.App.SetGate(model.GateReady)
	sh.App.SetBots([]protocol.BotDTO{bot})

	bs := sh.App.BotState(bot.ID)
	bs.Messages.Set([]protocol.MessageDTO{{
		ID: "u-msg-1", BotID: bot.ID, Role: protocol.MessageRoleUser, Status: protocol.MessageStatusCompleted, Content: "请继续分析", Seq: 1, CreatedAt: now,
	}})
	bs.Memory.Memories.Set([]protocol.MemoryDTO{{
		ID: "m-solo-cold", UserID: "u1", Scope: protocol.MemoryScopeBot, BotID: &bot.ID, Tier: protocol.MemoryTierCold, Status: protocol.MemoryStatusActive, Content: "单独窗口历史记忆", CreatedAt: now, UpdatedAt: now,
	}})
	bs.Memory.MemoryMeta.Set(map[string]model.MemoryV25Meta{
		"m-solo-cold": {ArchivedReason: "sleep_archive"},
	})
	retryAt := now.Add(20 * time.Minute)
	sh.App.SetRateLimitFailureForTest(model.RateLimitFailureInfo{
		BotID:        bot.ID,
		UserMsgID:    "u-msg-1",
		RetryAfterAt: &retryAt,
	})
	sh.App.SetScheduledSendLocal(bot.ID, &model.ScheduledSendDTO{
		ID: "ss-solo", BotID: bot.ID, Content: "继续", SendAt: retryAt, Status: model.ScheduledSendStatusPending, Source: "rate_limit_resume",
	})

	inspOpen := ui.NewSignal(true)
	inspTab := ui.NewSignal(InspectorTabMemory)
	searchOpen := ui.NewSignal(false)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderStandaloneBotView(sh, bot.ID, inspOpen, inspTab, searchOpen, nil)
	}, 1100, 760)
	tt.Frame()

	for _, tc := range []struct {
		name  string
		theme *ui.Theme
	}{
		{"light", buildMacLightTheme(ui.Preferences{})},
		{"dark", buildMacDarkTheme(ui.Preferences{})},
	} {
		uiCtx.SetTheme(tc.theme)
		inspTab.Set(InspectorTabMemory)
		tt.Frame()
		assertNoTechnicalJargon(t, tt.Texts(), "StandaloneMemory-"+tc.name)

		inspTab.Set(InspectorTabSchedules)
		tt.Frame()
		assertNoTechnicalJargon(t, tt.Texts(), "StandaloneSchedules-"+tc.name)
	}

	assertV25AZeroReactiveDiag(t, tt, "StandaloneBotWindowV25ADualTheme")
}

func TestMemoryConflictDialog_BindBlockingModal(t *testing.T) {
	sh := newTestShell(t)
	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderMemoryConflictDialog(sh, "")
	}, 900, 600)
	tt.Frame()
	if sh.HasBlockingModalOpen() {
		t.Fatal("expected HasBlockingModalOpen()=false before conflict")
	}

	sh.App.MemoryConflict.Set(&model.MemoryConflictDraft{
		SourceWindowID: "",
		DraftContent:   "用户本地草稿",
		ServerLatest:   protocol.MemoryDTO{ID: "m-1", Content: "服务端最新内容", Version: 2},
	})
	tt.Frame()
	if !sh.HasBlockingModalOpen() {
		t.Fatal("expected renderMemoryConflictDialog to set HasBlockingModalOpen()=true via BindBlockingModal")
	}

	sh.App.MemoryConflict.Set(nil)
	tt.Frame()
	if sh.HasBlockingModalOpen() {
		t.Fatal("expected HasBlockingModalOpen()=false after conflict clears")
	}
	assertV25AZeroReactiveDiag(t, tt, "MemoryConflictDialogBlocking")
}
