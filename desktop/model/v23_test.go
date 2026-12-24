package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV23TimezoneDetectionAndNormalization(t *testing.T) {
	if got, ok := NormalizeIANATimezone("Asia/Shanghai"); !ok || got != "Asia/Shanghai" {
		t.Fatalf("expected Asia/Shanghai, got %q ok=%v", got, ok)
	}
	if got, ok := NormalizeIANATimezone("China Standard Time"); !ok || got != "Asia/Shanghai" {
		t.Fatalf("expected Windows China Standard Time -> Asia/Shanghai, got %q ok=%v", got, ok)
	}
	if got, ok := NormalizeIANATimezone("Pacific Standard Time"); !ok || got != "America/Los_Angeles" {
		t.Fatalf("expected Windows Pacific Standard Time -> America/Los_Angeles, got %q ok=%v", got, ok)
	}
	if got, ok := NormalizeIANATimezone("Mars/Phobos"); ok || got != "" {
		t.Fatalf("expected invalid timezone rejected, got %q ok=%v", got, ok)
	}

	// Precedence: TZ > /etc/localtime symlink > fallback
	if got := ResolveTimezoneFromSystem("America/New_York", "/var/db/timezone/zoneinfo/Asia/Tokyo", "UTC"); got != "America/New_York" {
		t.Fatalf("expected TZ env precedence, got %q", got)
	}
	if got := ResolveTimezoneFromSystem("", "/var/db/timezone/zoneinfo/Asia/Tokyo", "UTC"); got != "Asia/Tokyo" {
		t.Fatalf("expected macOS localtime symlink resolved, got %q", got)
	}
	if got := ResolveTimezoneFromSystem("", "/usr/share/zoneinfo/Europe/London", "UTC"); got != "Europe/London" {
		t.Fatalf("expected Linux localtime symlink resolved, got %q", got)
	}
	if got := ResolveTimezoneFromSystem("Invalid/Zone", "/nonexistent", "China Standard Time"); got != "Asia/Shanghai" {
		t.Fatalf("expected Windows fallback mapped to Asia/Shanghai, got %q", got)
	}
	if got := ResolveTimezoneFromSystem("", "", "Local"); got != "" {
		t.Fatalf("expected empty from ResolveTimezoneFromSystem on Local, got %q", got)
	}
	if got := fallbackTimezoneFromZoneOffset("UNKNOWN", 8*3600); got != "Asia/Shanghai" {
		t.Fatalf("expected +08:00 fallback -> Asia/Shanghai, got %q", got)
	}
	if got := fallbackTimezoneFromZoneOffset("UNKNOWN", 0); got != "UTC" {
		t.Fatalf("expected +00:00 fallback -> UTC, got %q", got)
	}
	if got := DetectLocalTimezone(); got == "" {
		t.Fatalf("expected DetectLocalTimezone to always return non-empty IANA timezone")
	}
}

func TestV23ZeroCronFormattingAndNextRunPreview(t *testing.T) {
	loc := LoadLocationOrLocal("Asia/Shanghai")
	now := time.Date(2026, 8, 10, 8, 0, 0, 0, loc) // Monday 08:00 Asia/Shanghai

	// 1. Daily before & after target time
	nextToday, err := ComputeScheduleNextRunPreview(protocol.ScheduleKindDaily, "", "08:30", nil, 0, false, "Asia/Shanghai", now)
	if err != nil || nextToday.Format("2006-01-02 15:04") != "2026-08-10 08:30" {
		t.Fatalf("expected daily today 08:30, got %v err=%v", nextToday, err)
	}
	nextTomorrow, err := ComputeScheduleNextRunPreview(protocol.ScheduleKindDaily, "", "07:30", nil, 0, false, "Asia/Shanghai", now)
	if err != nil || nextTomorrow.Format("2006-01-02 15:04") != "2026-08-11 07:30" {
		t.Fatalf("expected daily tomorrow 07:30, got %v err=%v", nextTomorrow, err)
	}

	// 2. Weekly (Wednesday = 3)
	nextWed, err := ComputeScheduleNextRunPreview(protocol.ScheduleKindWeekly, "", "09:00", []int{3, 5}, 0, false, "Asia/Shanghai", now)
	if err != nil || nextWed.Format("2006-01-02 15:04") != "2026-08-12 09:00" {
		t.Fatalf("expected weekly Wed 2026-08-12 09:00, got %v err=%v", nextWed, err)
	}

	// 3. Monthly last day of month (August -> 31st)
	nextMonthEnd, err := ComputeScheduleNextRunPreview(protocol.ScheduleKindMonthly, "", "18:00", nil, 0, true, "Asia/Shanghai", now)
	if err != nil || nextMonthEnd.Format("2006-01-02 15:04") != "2026-08-31 18:00" {
		t.Fatalf("expected monthly last day 2026-08-31 18:00, got %v err=%v", nextMonthEnd, err)
	}

	// 4. Once in past must fail
	if _, err := ComputeScheduleNextRunPreview(protocol.ScheduleKindOnce, "2026-08-10", "07:00", nil, 0, false, "Asia/Shanghai", now); err == nil {
		t.Fatalf("expected error for past once schedule")
	}
	// Empty weekdays must fail
	if _, err := ComputeScheduleNextRunPreview(protocol.ScheduleKindWeekly, "", "09:00", nil, 0, false, "Asia/Shanghai", now); err == nil {
		t.Fatalf("expected error for empty weekdays")
	}
	// Invalid HH:MM must fail
	if _, err := ComputeScheduleNextRunPreview(protocol.ScheduleKindDaily, "", "25:99", nil, 0, false, "Asia/Shanghai", now); err == nil {
		t.Fatalf("expected error for invalid HH:MM")
	}

	// Natural Chinese summaries (zero Cron)
	day15 := 15
	if s := ScheduleFrequencySummary(protocol.ScheduleDTO{Kind: protocol.ScheduleKindDaily, TimeOfDay: "08:30"}); s != "每天 08:30" {
		t.Fatalf("unexpected daily summary: %q", s)
	}
	if s := ScheduleFrequencySummary(protocol.ScheduleDTO{Kind: protocol.ScheduleKindWeekdays, TimeOfDay: "09:00"}); s != "工作日 09:00" {
		t.Fatalf("unexpected weekdays summary: %q", s)
	}
	if s := ScheduleFrequencySummary(protocol.ScheduleDTO{Kind: protocol.ScheduleKindWeekly, Weekdays: []int{5, 1}, TimeOfDay: "10:00"}); s != "每周一、周五 10:00" {
		t.Fatalf("unexpected weekly summary: %q", s)
	}
	if s := ScheduleFrequencySummary(protocol.ScheduleDTO{Kind: protocol.ScheduleKindMonthly, DayOfMonth: &day15, TimeOfDay: "09:00"}); s != "每月 15 日 09:00" {
		t.Fatalf("unexpected monthly summary: %q", s)
	}
	if s := ScheduleFrequencySummary(protocol.ScheduleDTO{Kind: protocol.ScheduleKindMonthly, LastDayOfMonth: true, TimeOfDay: "18:00"}); s != "每月月末 18:00" {
		t.Fatalf("unexpected monthly last-day summary: %q", s)
	}
	if s := FormatLocalTriggerTime(nextToday, loc, now); s != "今天 08:30" {
		t.Fatalf("unexpected today trigger format: %q", s)
	}
	if s := FormatLocalTriggerTime(nextTomorrow, loc, now); s != "明天 07:30" {
		t.Fatalf("unexpected tomorrow trigger format: %q", s)
	}
}

func TestV23StatelessNotificationIDsRoutingAndGracefulFallback(t *testing.T) {
	// 1. Format & Parse stateless IDs (safe after hide-to-tray or cold start without memory map)
	chatID := FormatChatNotificationID("bot-1")
	if chatID != "fairy:chat:bot-1" {
		t.Fatalf("unexpected chat notif id: %q", chatID)
	}
	t1, ok := ParseNotificationID(chatID)
	if !ok || t1.Kind != NotificationKindChat || t1.BotID != "bot-1" || t1.ApprovalID != "" {
		t.Fatalf("unexpected parsed chat target: %+v ok=%v", t1, ok)
	}

	schedID := FormatScheduleNotificationID("bot-2", "run-99")
	if schedID != "fairy:schedule:bot-2:run-99" {
		t.Fatalf("unexpected schedule notif id: %q", schedID)
	}
	t2, ok := ParseNotificationID(schedID)
	if !ok || t2.Kind != NotificationKindSchedule || t2.BotID != "bot-2" || t2.RunID != "run-99" {
		t.Fatalf("unexpected parsed schedule target: %+v ok=%v", t2, ok)
	}

	apID := FormatApprovalNotificationID("bot-3", "ap-77")
	if apID != "fairy:approval:bot-3:ap-77" {
		t.Fatalf("unexpected approval notif id: %q", apID)
	}
	t3, ok := ParseNotificationID(apID)
	if !ok || t3.Kind != NotificationKindApproval || t3.BotID != "bot-3" || t3.ApprovalID != "ap-77" {
		t.Fatalf("unexpected parsed approval target: %+v ok=%v", t3, ok)
	}

	// Legacy fallback format
	tLegacy, ok := ParseNotificationID("fairy-bot-bot-old")
	if !ok || tLegacy.BotID != "bot-old" {
		t.Fatalf("expected legacy notif id supported, got %+v ok=%v", tLegacy, ok)
	}
	if _, ok := ParseNotificationID("unrelated-id"); ok {
		t.Fatalf("expected invalid notif id rejected")
	}

	// 2. Click routing: standalone window preferred over main window + approval highlight
	var focusedStandalone, focusedMain, navigatedChat, selectedBot, highlightedBot, highlightedAp string
	RouteNotificationClick(apID, NotificationRouteActions{
		HasStandaloneWindow:   func(bid string) bool { return bid == "bot-3" },
		FocusStandaloneWindow: func(bid string) { focusedStandalone = bid },
		FocusMainWindow:       func() { focusedMain = "yes" },
		NavigateChat:          func() { navigatedChat = "yes" },
		SelectBot:             func(bid string) { selectedBot = bid },
		HighlightApproval:     func(bid, aid string) { highlightedBot, highlightedAp = bid, aid },
	})
	if focusedStandalone != "bot-3" || focusedMain != "" || navigatedChat != "" || selectedBot != "" {
		t.Fatalf("expected standalone window focused directly without touching main window, got standalone=%q main=%q nav=%q sel=%q",
			focusedStandalone, focusedMain, navigatedChat, selectedBot)
	}
	if highlightedBot != "bot-3" || highlightedAp != "ap-77" {
		t.Fatalf("expected approval highlighted on standalone route, got bot=%q ap=%q", highlightedBot, highlightedAp)
	}

	// When no standalone window is open -> focus main window + RouteChat + SelectBot + HighlightApproval
	focusedStandalone, focusedMain, navigatedChat, selectedBot, highlightedBot, highlightedAp = "", "", "", "", "", ""
	RouteNotificationClick(apID, NotificationRouteActions{
		HasStandaloneWindow:   func(string) bool { return false },
		FocusStandaloneWindow: func(bid string) { focusedStandalone = bid },
		FocusMainWindow:       func() { focusedMain = "yes" },
		NavigateChat:          func() { navigatedChat = "yes" },
		SelectBot:             func(bid string) { selectedBot = bid },
		HighlightApproval:     func(bid, aid string) { highlightedBot, highlightedAp = bid, aid },
	})
	if focusedStandalone != "" || focusedMain != "yes" || navigatedChat != "yes" || selectedBot != "bot-3" || highlightedAp != "ap-77" {
		t.Fatalf("expected main window focus + chat + select + highlight, got main=%q nav=%q sel=%q ap=%q",
			focusedMain, navigatedChat, selectedBot, highlightedAp)
	}

	// 3. Graceful Toast fallback when unsupported or denied
	toastCalled := false
	if DeliverDesktopNotification(false, func() error { t.Fatal("must not call native when unsupported"); return nil }, func() { toastCalled = true }) {
		t.Fatalf("expected DeliverDesktopNotification=false when unsupported")
	}
	if !toastCalled {
		t.Fatalf("expected Toast fallback invoked when notifications unsupported")
	}

	toastCalled = false
	if DeliverDesktopNotification(true, func() error { return errors.New("permission denied") }, func() { toastCalled = true }) {
		t.Fatalf("expected DeliverDesktopNotification=false when native send fails")
	}
	if !toastCalled {
		t.Fatalf("expected Toast fallback invoked when native send returns error")
	}
}

func TestV23SchedulesClientTimezoneHeaderSSECacheIsolationAndAdminSettings(t *testing.T) {
	var (
		mu             sync.Mutex
		sawTZHeaders   []string
		sysPolicyCap   = 20
		createdSchedID = "sched-1"
		schedules      = []protocol.ScheduleDTO{}
		putSysCalled   atomic.Bool
	)
	now := time.Now().UTC()
	nextRun := now.Add(2 * time.Hour)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		sawTZHeaders = append(sawTZHeaders, r.Header.Get(protocol.HeaderFairyTimezone))
		mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/schedules":
			mu.Lock()
			var resp protocol.ListSchedulesResponse
			for _, sc := range schedules {
				switch sc.Status {
				case protocol.ScheduleStatusActive:
					resp.Active = append(resp.Active, sc)
				case protocol.ScheduleStatusPaused:
					resp.Paused = append(resp.Paused, sc)
				case protocol.ScheduleStatusCompleted:
					resp.Completed = append(resp.Completed, sc)
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(resp))

		case r.Method == http.MethodPost && r.URL.Path == "/v1/schedules":
			var req protocol.CreateScheduleRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			sc := protocol.ScheduleDTO{
				ID:          createdSchedID,
				UserID:      "u-1",
				BotID:       req.BotID,
				Title:       req.Title,
				Instruction: req.Instruction,
				Kind:        req.Kind,
				TimeOfDay:   req.TimeOfDay,
				Timezone:    req.Timezone,
				Status:      protocol.ScheduleStatusActive,
				NextRunAt:   &nextRun,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			mu.Lock()
			schedules = append(schedules, sc)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(protocol.OK(sc))

		case r.Method == http.MethodPatch && r.URL.Path == "/v1/schedules/sched-1":
			var req protocol.UpdateScheduleRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			var updated protocol.ScheduleDTO
			for i := range schedules {
				if schedules[i].ID == "sched-1" {
					if req.Status != nil {
						schedules[i].Status = *req.Status
					}
					if req.Instruction != nil {
						schedules[i].Instruction = *req.Instruction
					}
					updated = schedules[i]
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(updated))

		case r.Method == http.MethodDelete && r.URL.Path == "/v1/schedules/sched-1":
			mu.Lock()
			schedules = nil
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"ok": true}))

		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/system-settings":
			mu.Lock()
			capVal := sysPolicyCap
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SystemSettingsDTO{
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
				SchedulePolicy: protocol.SchedulePolicyConfig{MaxActivePerUser: capVal, CatchupWindowMinutes: 15, OnceLateNoticeMaxHours: 24, MaxConsecutiveFailures: 3},
			}))

		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/system-settings":
			var req protocol.UpdateSystemSettingsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if req.SchedulePolicy != nil {
				sysPolicyCap = req.SchedulePolicy.MaxActivePerUser
			}
			capVal := sysPolicyCap
			mu.Unlock()
			putSysCalled.Store(true)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SystemSettingsDTO{
				MemoryBudget:   protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
				SchedulePolicy: protocol.SchedulePolicyConfig{MaxActivePerUser: capVal, CatchupWindowMinutes: 15, OnceLateNoticeMaxHours: 24, MaxConsecutiveFailures: 3},
			}))

		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	dbPath := filepath.Join(t.TempDir(), "v23_model.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()

	client := NewClient(srv.URL, "dev-v23", secrets, srv.Client())
	client.SetTimezone("Asia/Tokyo")
	client.SetTokens("access-u1", time.Now().Add(time.Hour), "refresh-u1")

	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	ctx := context.Background()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "User1", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-1", Name: "Fairy", AvatarIcon: "spark", AvatarColor: "emerald", IsDefault: true},
		{ID: "bot-2", UserID: "u-1", Name: "工作助手", AvatarIcon: "briefcase", AvatarColor: "sky"},
	})
	app.SetSelectedBotID("bot-1")

	// 1. Create schedule -> inherits client IANA timezone & sends X-Fairy-Timezone header
	sc, err := app.CreateSchedule(ctx, protocol.CreateScheduleRequest{
		BotID:       "bot-2",
		Title:       "每日晨报",
		Instruction: "每天汇总今日日程",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:30",
	})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	if sc.Timezone != "Asia/Tokyo" {
		t.Fatalf("expected inherited timezone Asia/Tokyo, got %q", sc.Timezone)
	}
	if len(app.CachedSchedules().Active) != 1 || app.CachedSchedules().Active[0].BotName != "工作助手" {
		t.Fatalf("expected schedule cached and enriched with BotName, got %+v", app.CachedSchedules())
	}

	// Verify X-Fairy-Timezone header sent
	mu.Lock()
	if len(sawTZHeaders) == 0 || sawTZHeaders[0] != "Asia/Tokyo" {
		mu.Unlock()
		t.Fatalf("expected X-Fairy-Timezone: Asia/Tokyo header, got %v", sawTZHeaders)
	}
	mu.Unlock()

	// 2. Verify SQLite persistence & hydration
	persisted, err := st.ListSchedules("u-1")
	if err != nil || len(persisted.Active) != 1 || persisted.Active[0].ID != "sched-1" {
		t.Fatalf("expected schedule persisted in SQLite, got %+v err=%v", persisted, err)
	}

	// 3. Toggle pause via API
	paused, err := app.ToggleScheduleEnabled(ctx, sc, false)
	if err != nil || paused.Status != protocol.ScheduleStatusPaused {
		t.Fatalf("expected schedule paused, got %+v err=%v", paused, err)
	}
	if len(app.CachedSchedules().Active) != 0 || len(app.CachedSchedules().Paused) != 1 {
		t.Fatalf("expected schedule moved from active to paused, got %+v", app.CachedSchedules())
	}

	// 4. SSE schedule_triggered event fires OnScheduleTriggeredNotify
	var notified atomic.Int32
	var lastNotif protocol.ScheduleTriggeredEventData
	app.OnScheduleTriggeredNotify = func(ev protocol.ScheduleTriggeredEventData) {
		lastNotif = ev
		notified.Add(1)
	}
	apID := "ap-99"
	trigPayload, _ := json.Marshal(protocol.ScheduleTriggeredEventData{
		ScheduleID:    "sched-1",
		ScheduleRunID: "run-55",
		ScheduleTitle: "每日晨报",
		BotID:         "bot-2",
		BotName:       "工作助手",
		Preview:       "请确认发送邮件",
		ApprovalID:    &apID,
	})
	app.handleRealtimeUserEvent(ctx, protocol.UserEventEnvelope{
		Event: protocol.UserEventScheduleTriggered,
	}, trigPayload)
	if notified.Load() != 1 || lastNotif.ApprovalID == nil || *lastNotif.ApprovalID != "ap-99" {
		t.Fatalf("expected OnScheduleTriggeredNotify fired with approval ap-99, got count=%d ev=%+v", notified.Load(), lastNotif)
	}

	// 5. Delete bot cascades removal of that bot's schedules in memory and SQLite
	app.removeBotLocal(ctx, "bot-2")
	if len(app.CachedSchedules().Paused) != 0 {
		t.Fatalf("expected bot-2 schedules removed from memory on removeBotLocal, got %+v", app.CachedSchedules())
	}
	persistedAfterBotDel, _ := st.ListSchedules("u-1")
	if len(persistedAfterBotDel.Paused) != 0 {
		t.Fatalf("expected bot-2 schedules deleted from SQLite on DeleteBot")
	}

	// 6. Cross-account isolation: re-insert schedule for surviving bot-1, then Logout wipes memory & SQLite
	scBot1 := sc
	scBot1.ID = "sched-bot1"
	scBot1.BotID = "bot-1"
	app.UpsertScheduleLocal(scBot1)
	if len(app.CachedSchedules().Active) != 1 {
		t.Fatalf("expected schedule re-added on surviving bot-1")
	}
	app.Logout(ctx, false)
	if len(app.CachedSchedules().Active) != 0 || len(app.Schedules.Peek().Active) != 0 {
		t.Fatalf("expected schedules cleared in memory & signal on Logout")
	}
	persistedAfterLogout, _ := st.ListSchedules("u-1")
	if len(persistedAfterLogout.Active) != 0 {
		t.Fatalf("expected schedules wiped from SQLite on Logout")
	}

	// 7. Admin GET/PUT /v1/admin/system-settings
	client.SetTokens("access-u1", time.Now().Add(time.Hour), "refresh-u1")
	gotSys, err := client.AdminGetSystemSettings(ctx)
	if err != nil || gotSys.SchedulePolicy.MaxActivePerUser != 20 {
		t.Fatalf("AdminGetSystemSettings failed: %+v err=%v", gotSys, err)
	}
	updatedSys, err := client.AdminUpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		SchedulePolicy: &protocol.SchedulePolicyConfig{MaxActivePerUser: 30},
	})
	if err != nil || !putSysCalled.Load() || updatedSys.SchedulePolicy.MaxActivePerUser != 30 {
		t.Fatalf("AdminUpdateSystemSettings failed: %+v err=%v", updatedSys, err)
	}
}

func TestV23MalformedHostileNotificationIDsAndCrossAccountRouteGuard(t *testing.T) {
	overlong := "fairy:approval:bot-1:" + string(make([]byte, 300))
	overlongASCII := "fairy:approval:bot-1:"
	for len(overlongASCII) < 300 {
		overlongASCII += "a"
	}
	malformed := []string{
		"",
		"   ",
		"fairy:",
		"fairy:chat",
		"fairy:chat:",
		"fairy:chat:bot-1:extra",
		"fairy:schedule:bot-1",
		"fairy:schedule:bot-1:",
		"fairy:schedule::run-1",
		"fairy:schedule:bot-1:run-1:extra",
		"fairy:approval:bot-1",
		"fairy:approval:bot-1:",
		"fairy:approval::ap-1",
		"fairy:approval:bot-1:ap-1:extra",
		"fairy:approval:bot 1:ap-1",
		"fairy:approval:bot-1:ap\n1",
		"fairy:approval:bot-1:ap\x001",
		"fairy:unknown:bot-1:x",
		"fairy-bot-",
		"fairy-bot-bot 1",
		"fairy-bot-bot:1",
		overlong,
		overlongASCII,
	}
	for _, raw := range malformed {
		if target, ok := ParseNotificationID(raw); ok {
			t.Fatalf("expected malformed notif ID %q rejected, got %+v", raw, target)
		}
	}

	// Cross-account / logged-out guard: CanRouteBot returning false must ONLY focus main window.
	var focusedMain, highlighted, selected, navigated, focusedStandalone bool
	_, ok := RouteNotificationClick("fairy:approval:bot-other:ap-secret", NotificationRouteActions{
		CanRouteBot:           func(botID string) bool { return botID == "bot-mine" },
		HasStandaloneWindow:   func(string) bool { return true },
		FocusStandaloneWindow: func(string) { focusedStandalone = true },
		FocusMainWindow:       func() { focusedMain = true },
		NavigateChat:          func() { navigated = true },
		SelectBot:             func(string) { selected = true },
		HighlightApproval:     func(string, string) { highlighted = true },
	})
	if ok || !focusedMain || highlighted || selected || navigated || focusedStandalone {
		t.Fatalf("CanRouteBot=false must block routing/highlighting and only focus main: ok=%v main=%v hi=%v sel=%v nav=%v st=%v",
			ok, focusedMain, highlighted, selected, navigated, focusedStandalone)
	}
}

func TestV23LogoutClearsHighlightedApprovalAcrossMainAndStandaloneStates(t *testing.T) {
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v23_logout_hi.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient("http://127.0.0.1:1", "dev-v23-hi", secrets, nil)
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	app.SetCurrentUser(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Nickname: "User1", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetGate(GateReady)
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u-1", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-1")

	bs := app.BotState("bot-1")
	app.SetHighlightedApproval("bot-1", "ap-123")
	if app.HighlightedApprovalID.Peek() != "ap-123" || bs.HighlightedApprovalID.Peek() != "ap-123" {
		t.Fatalf("expected approval highlight set on main & standalone state, got main=%q bs=%q",
			app.HighlightedApprovalID.Peek(), bs.HighlightedApprovalID.Peek())
	}

	app.Logout(context.Background(), false)
	if app.HighlightedApprovalID.Peek() != "" || bs.HighlightedApprovalID.Peek() != "" {
		t.Fatalf("expected Logout to clear HighlightedApprovalID on main & standalone state, got main=%q bs=%q",
			app.HighlightedApprovalID.Peek(), bs.HighlightedApprovalID.Peek())
	}
	if app.IsReady() || app.HasCachedBot("bot-1") {
		t.Fatalf("expected IsReady=false and HasCachedBot=false after Logout")
	}
}

func TestV23FormatScheduleNote_NoRawInternalCodes(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"late_noticed_after_downtime", "已迟到补发"},
		{"missed_over_24h", "已超时跳过"},
		{"missed_catchup_window", "已跳过错过窗口"},
		{"interrupted_by_shutdown", "服务维护中断，已重新排队"},
		{"recovered_orphan_once_schedule", "已自动收口"},
		{"unknown_internal_error_code", "任务状态已更新"},
		{"ERR_INTERNAL_SOMETHING", "任务状态已更新"},
		{"连续失败 3 次已自动暂停：服务异常", "连续失败 3 次已自动暂停：服务异常"},
		{"已手动暂停", "已手动暂停"},
	}
	for _, tc := range cases {
		if got := FormatScheduleNote(tc.in); got != tc.want {
			t.Fatalf("FormatScheduleNote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestV23NotificationTokenStrictWhitelist(t *testing.T) {
	// Valid [A-Za-z0-9_-] tokens must pass.
	for _, validID := range []string{
		"fairy:chat:bot_1-ABC",
		"fairy:schedule:550e8400-e29b-41d4-a716-446655440000:run_01-ok",
		"fairy:approval:bot-1:ap_99-Z",
		"fairy-bot-bot_legacy-1",
	} {
		if _, ok := ParseNotificationID(validID); !ok {
			t.Fatalf("expected valid notification ID %q to be accepted", validID)
		}
	}

	// Any non-whitelist char (/, \, .., ., space, %, $, unicode, control chars) MUST be rejected!
	for _, badID := range []string{
		"fairy:chat:../etc/passwd",
		"fairy:chat:bot/1",
		"fairy:chat:bot\\1",
		"fairy:chat:bot.1",
		"fairy:chat:bot 1",
		"fairy:approval:bot-1:ap/../secret",
		"fairy:approval:bot-1:ap%2f1",
		"fairy:schedule:bot-1:run$1",
		"fairy:chat:助手1",
		"fairy-bot-../escape",
	} {
		if _, ok := ParseNotificationID(badID); ok {
			t.Fatalf("P2-3: expected non-whitelist notification ID %q to be rejected", badID)
		}
	}
}
