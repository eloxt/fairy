package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV25AQuietHoursWindowLogicAndPersistence(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	mkTime := func(h, m int) time.Time {
		return time.Date(2026, 6, 15, h, m, 0, 0, loc)
	}

	// Disabled always false
	if IsWithinQuietHours(mkTime(23, 30), false, 22, 8) {
		t.Fatalf("expected disabled quiet hours to return false")
	}

	// Cross-midnight window: 22:00 - 08:00 (start inclusive, end exclusive)
	if IsWithinQuietHours(mkTime(21, 59), true, 22, 8) {
		t.Fatalf("expected 21:59 outside 22:00-08:00")
	}
	if !IsWithinQuietHours(mkTime(22, 0), true, 22, 8) {
		t.Fatalf("expected 22:00 inside 22:00-08:00")
	}
	if !IsWithinQuietHours(mkTime(0, 0), true, 22, 8) {
		t.Fatalf("expected 00:00 inside 22:00-08:00")
	}
	if !IsWithinQuietHours(mkTime(7, 59), true, 22, 8) {
		t.Fatalf("expected 07:59 inside 22:00-08:00")
	}
	if IsWithinQuietHours(mkTime(8, 0), true, 22, 8) {
		t.Fatalf("expected 08:00 outside 22:00-08:00 (end exclusive)")
	}
	if !QuietHoursCrossesMidnight(22, 8) {
		t.Fatalf("expected 22->8 to cross midnight")
	}

	// Daytime window: 13:00 - 15:00
	if QuietHoursCrossesMidnight(13, 15) {
		t.Fatalf("expected 13->15 not to cross midnight")
	}
	if IsWithinQuietHours(mkTime(12, 59), true, 13, 15) {
		t.Fatalf("expected 12:59 outside 13:00-15:00")
	}
	if !IsWithinQuietHours(mkTime(13, 0), true, 13, 15) {
		t.Fatalf("expected 13:00 inside 13:00-15:00")
	}
	if !IsWithinQuietHours(mkTime(14, 59), true, 13, 15) {
		t.Fatalf("expected 14:59 inside 13:00-15:00")
	}
	if IsWithinQuietHours(mkTime(15, 0), true, 13, 15) {
		t.Fatalf("expected 15:00 outside 13:00-15:00")
	}

	// All-day window: start == end
	if !IsWithinQuietHours(mkTime(12, 0), true, 9, 9) {
		t.Fatalf("expected start==end to cover all day")
	}
	if !QuietHoursCrossesMidnight(9, 9) {
		t.Fatalf("expected start==end to report crosses midnight")
	}

	// Format & normalize helpers
	if got := FormatQuietHourOption(8); got != "08:00" {
		t.Fatalf("expected 08:00, got %q", got)
	}
	if got := NormalizeQuietHour(-1, DefaultQuietHoursStart); got != DefaultQuietHoursStart {
		t.Fatalf("expected fallback %d, got %d", DefaultQuietHoursStart, got)
	}

	// SQLite persistence defaults & round-trip via AppState
	dbPath := filepath.Join(t.TempDir(), "quiet_hours.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	prefs, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs defaults: %v", err)
	}
	if prefs.QuietHoursEnabled || prefs.QuietHoursStart != DefaultQuietHoursStart || prefs.QuietHoursEnd != DefaultQuietHoursEnd {
		t.Fatalf("unexpected default quiet hours prefs: %+v", prefs)
	}

	secrets := NewMemorySecretStore()
	app := NewAppState(st, NewClient("http://127.0.0.1:1", "dev-qh", secrets, nil), secrets)
	app.SetQuietHours(true, 22, 7)
	if !app.IsWithinQuietHours(mkTime(22, 15)) || app.IsWithinQuietHours(mkTime(7, 0)) {
		t.Fatalf("AppState.IsWithinQuietHours mismatch after SetQuietHours")
	}
	app.Shutdown()
	_ = st.Close()

	// Reopen DB and verify hydration restores quiet hours
	st2, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("reopen OpenLocalStore: %v", err)
	}
	defer st2.Close()
	app2 := NewAppState(st2, NewClient("http://127.0.0.1:1", "dev-qh", secrets, nil), secrets)
	defer app2.Shutdown()
	app2.HydrateFromCache()
	en, startH, endH := app2.QuietHoursPrefs()
	if !en || startH != 22 || endH != 7 {
		t.Fatalf("expected hydrated quiet hours (true,22,7), got (%v,%d,%d)", en, startH, endH)
	}
}

func TestV25ASchedulesSQLiteMigrationAndWireMeta(t *testing.T) {
	// 1. Pre-create a legacy V2.3 cached_schedules table WITHOUT the 3 V2.5-A columns
	dbPath := filepath.Join(t.TempDir(), "legacy_schedules.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	_, err = rawDB.Exec(`
		CREATE TABLE cached_schedules (
			user_id TEXT NOT NULL,
			schedule_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			status TEXT NOT NULL,
			payload TEXT NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (user_id, schedule_id)
		);
	`)
	if err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	_ = rawDB.Close()

	// Opening via OpenLocalStore must idempotently migrate columns and create cached_scheduled_sends
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore on legacy DB: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	checkedAt := now.Add(-15 * time.Minute)
	sc := protocol.ScheduleDTO{
		ID:          "sc-silent-1",
		UserID:      "u1",
		BotID:       "bot-1",
		Title:       "服务巡检",
		Instruction: "检查服务健康，无异常不打扰",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "09:00",
		Timezone:    "Asia/Shanghai",
		Status:      protocol.ScheduleStatusActive,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	meta := ScheduleV25Meta{
		SilentIfNoChange: true,
		LastCheckStatus:  ScheduleCheckStatusNormal,
		LastCheckedAt:    &checkedAt,
	}
	if err := st.ReplaceSchedulesWithMeta("u1", protocol.ListSchedulesResponse{Active: []protocol.ScheduleDTO{sc}}, map[string]ScheduleV25Meta{sc.ID: meta}); err != nil {
		t.Fatalf("ReplaceSchedulesWithMeta: %v", err)
	}
	listResp, loadedMeta, err := st.ListSchedulesWithMeta("u1")
	if err != nil {
		t.Fatalf("ListSchedulesWithMeta: %v", err)
	}
	if len(listResp.Active) != 1 || listResp.Active[0].ID != sc.ID {
		t.Fatalf("unexpected schedules list: %+v", listResp)
	}
	gotMeta := loadedMeta[sc.ID]
	if !gotMeta.SilentIfNoChange || gotMeta.LastCheckStatus != ScheduleCheckStatusNormal || gotMeta.LastCheckedAt == nil {
		t.Fatalf("unexpected loaded V2.5 meta: %+v", gotMeta)
	}

	// FormatScheduleLastCheckLine checks
	if line := FormatScheduleLastCheckLine(gotMeta, "Asia/Shanghai", now); !strings.Contains(line, "最近一次检查：正常/无事 ·") {
		t.Fatalf("unexpected normal check line: %q", line)
	}
	gotMeta.LastCheckStatus = ScheduleCheckStatusAlerted
	if line := FormatScheduleLastCheckLine(gotMeta, "Asia/Shanghai", now); !strings.Contains(line, "最近一次检查：已提醒 ·") {
		t.Fatalf("unexpected alerted check line: %q", line)
	}
	gotMeta.LastCheckStatus = ScheduleCheckStatusFailed
	if line := FormatScheduleLastCheckLine(gotMeta, "Asia/Shanghai", now); !strings.Contains(line, "最近一次检查：检查异常 ·") {
		t.Fatalf("unexpected failed check line: %q", line)
	}
	gotMeta.SilentIfNoChange = false
	if line := FormatScheduleLastCheckLine(gotMeta, "Asia/Shanghai", now); line != "" {
		t.Fatalf("expected empty line when silent disabled, got %q", line)
	}

	// 2. Wire round-trip via CreateScheduleWithSilent & UpdateScheduleWithSilent & ListSchedulesV25
	var mu sync.Mutex
	var createPayload map[string]any
	var patchPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/schedules":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			createPayload = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"id":                  "sc-new",
				"user_id":             "u1",
				"bot_id":              "bot-1",
				"title":               "每日巡检",
				"instruction":         "巡检",
				"kind":                "daily",
				"time_of_day":         "09:00",
				"timezone":            "Asia/Shanghai",
				"status":              "active",
				"silent_if_no_change": true,
				"last_check_status":   "normal",
				"last_checked_at":     checkedAt.Format(time.RFC3339),
				"created_at":          now.Format(time.RFC3339),
				"updated_at":          now.Format(time.RFC3339),
			}))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/schedules/sc-new":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			patchPayload = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"id":                  "sc-new",
				"user_id":             "u1",
				"bot_id":              "bot-1",
				"title":               "每日巡检",
				"instruction":         "巡检更新",
				"kind":                "daily",
				"time_of_day":         "09:30",
				"timezone":            "Asia/Shanghai",
				"status":              "active",
				"silent_if_no_change": false,
				"created_at":          now.Format(time.RFC3339),
				"updated_at":          now.Format(time.RFC3339),
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/schedules":
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"active": []map[string]any{{
					"id":                  "sc-new",
					"user_id":             "u1",
					"bot_id":              "bot-1",
					"title":               "每日巡检",
					"instruction":         "巡检",
					"kind":                "daily",
					"time_of_day":         "09:00",
					"timezone":            "Asia/Shanghai",
					"status":              "active",
					"silent_if_no_change": true,
					"last_check_status":   "alerted",
					"last_checked_at":     checkedAt.Format(time.RFC3339),
					"created_at":          now.Format(time.RFC3339),
					"updated_at":          now.Format(time.RFC3339),
				}},
				"completed": []map[string]any{},
			}))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v25-sched", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})

	created, err := app.CreateScheduleWithSilent(context.Background(), protocol.CreateScheduleRequest{
		BotID:       "bot-1",
		Title:       "每日巡检",
		Instruction: "巡检",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "09:00",
		Timezone:    "Asia/Shanghai",
	}, true)
	if err != nil {
		t.Fatalf("CreateScheduleWithSilent: %v", err)
	}
	if created.ID != "sc-new" || !app.ScheduleMetaFor("sc-new").SilentIfNoChange {
		t.Fatalf("expected silent_if_no_change=true in state after create")
	}
	mu.Lock()
	if got, _ := createPayload["silent_if_no_change"].(bool); !got {
		mu.Unlock()
		t.Fatalf("expected silent_if_no_change=true in POST payload, got %+v", createPayload)
	}
	mu.Unlock()

	silentFalse := false
	_, err = app.UpdateScheduleWithSilent(context.Background(), "sc-new", protocol.UpdateScheduleRequest{}, &silentFalse)
	if err != nil {
		t.Fatalf("UpdateScheduleWithSilent: %v", err)
	}
	if app.ScheduleMetaFor("sc-new").SilentIfNoChange {
		t.Fatalf("expected silent_if_no_change=false after update")
	}
	mu.Lock()
	if val, exists := patchPayload["silent_if_no_change"]; !exists || val != false {
		mu.Unlock()
		t.Fatalf("expected silent_if_no_change=false in PATCH payload, got %+v", patchPayload)
	}
	mu.Unlock()

	// Sync via LoadSchedules
	if _, err := app.LoadSchedules(context.Background()); err != nil {
		t.Fatalf("LoadSchedules: %v", err)
	}
	if m := app.ScheduleMetaFor("sc-new"); !m.SilentIfNoChange || m.LastCheckStatus != ScheduleCheckStatusAlerted {
		t.Fatalf("expected LoadSchedules to hydrate V2.5 meta, got %+v", m)
	}
}

func TestV25ANoOutputSentinelsProtocolTagsAndNotificationSummary(t *testing.T) {
	// Sentinel prefix holding (anti-flicker)
	for _, partial := range []string{"", " ", "<", "<fairy", "<fairy_no_output", "(no ", "（无", "HEARTBEAT"} {
		if !CouldBecomeNoOutputSentinel(partial) {
			t.Fatalf("expected CouldBecomeNoOutputSentinel(%q) == true", partial)
		}
	}
	for _, normal := range []string{"今天天气不错", "Hello world", "收到，马上处理"} {
		if CouldBecomeNoOutputSentinel(normal) {
			t.Fatalf("expected CouldBecomeNoOutputSentinel(%q) == false", normal)
		}
	}

	// Whole sentinel detection
	for _, whole := range []string{"<fairy_no_output/>", "<fairy_no_output />", "(no output)", "（无输出）", "HEARTBEAT_OK", "无输出。"} {
		if !IsWholeNoOutputSentinel(whole) {
			t.Fatalf("expected IsWholeNoOutputSentinel(%q) == true", whole)
		}
	}
	if IsWholeNoOutputSentinel("正常汇报：发现 1 条待办") {
		t.Fatalf("expected normal text not to be whole sentinel")
	}

	// StripHiddenProtocolTags strips <fairy_notification>, <fairy_no_output/>, and partial tails
	raw := "正文回复在这里。\n<fairy_notification>简洁摘要</fairy_notification><fairy_no_output/>"
	if got := strings.TrimSpace(StripHiddenProtocolTags(raw)); got != "正文回复在这里。" {
		t.Fatalf("StripHiddenProtocolTags mismatch: got %q", got)
	}
	partialTail := "正在回答中<fairy_notif"
	if got := StripHiddenProtocolTags(partialTail); got != "正在回答中" {
		t.Fatalf("StripHiddenProtocolTags partial tail mismatch: got %q", got)
	}

	// Notification summary sanitization
	if got := SanitizeNotificationSummary("**明早9点** 有 2 个会议 [查看](https://example.com)", "fallback"); got != "明早9点 有 2 个会议 查看" {
		t.Fatalf("SanitizeNotificationSummary markdown strip mismatch: got %q", got)
	}
	if got := SanitizeNotificationSummary("", "## **标题**\n- `code` 提醒内容<fairy_notification>hidden</fairy_notification>"); got != "标题 code 提醒内容" {
		t.Fatalf("SanitizeNotificationSummary fallback mismatch: got %q", got)
	}
}

func TestV25AScheduledSendRateLimitAndSyncEvents(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	sendAt := now.Add(12 * time.Minute)
	var mu sync.Mutex
	var lastPutReq UpsertScheduledSendRequest
	var deleteCalled bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/v1/bots/bot-1/scheduled-send":
			var req UpsertScheduledSendRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastPutReq = req
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(ScheduledSendDTO{
				ID:        "ss-1",
				UserID:    "u1",
				BotID:     "bot-1",
				Content:   req.Content,
				SendAt:    req.SendAt,
				Status:    ScheduledSendStatusPending,
				Source:    req.Source,
				CreatedAt: now,
				UpdatedAt: now,
			}))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/bots/bot-1/scheduled-send":
			mu.Lock()
			deleteCalled = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"deleted": true}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"user":           protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive},
				"bots":           []protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy", IsDefault: true}},
				"latest_sync_id": 10,
				"scheduled_sends": []ScheduledSendDTO{{
					ID:        "ss-boot",
					UserID:    "u1",
					BotID:     "bot-1",
					Content:   "继续整理周报",
					SendAt:    sendAt,
					Status:    ScheduledSendStatusPending,
					Source:    "rate_limit_resume",
					CreatedAt: now,
					UpdatedAt: now,
				}},
			}))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "scheduled_send.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v25-ss", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Nickname: "Zane", Role: protocol.RoleUser, Status: protocol.UserStatusActive})

	// SyncBootstrapV25 decodes scheduled_sends
	_, sends, err := client.SyncBootstrapV25(context.Background())
	if err != nil {
		t.Fatalf("SyncBootstrapV25: %v", err)
	}
	if len(sends) != 1 || sends[0].ID != "ss-boot" || sends[0].Content != "继续整理周报" {
		t.Fatalf("unexpected bootstrap scheduled_sends: %+v", sends)
	}

	// UpsertScheduledSend persists in state & SQLite and clears bot rate-limit failures
	app.SetRateLimitFailureForTest(RateLimitFailureInfo{
		BotID:        "bot-1",
		UserMsgID:    "u-msg-1",
		RetryAfterAt: &sendAt,
		Message:      "限流",
	})
	ss, err := app.UpsertScheduledSend(context.Background(), "bot-1", UpsertScheduledSendRequest{
		Content: "继续",
		SendAt:  sendAt,
		Source:  "rate_limit_resume",
	})
	if err != nil {
		t.Fatalf("UpsertScheduledSend: %v", err)
	}
	if ss.ID != "ss-1" {
		t.Fatalf("expected ss-1, got %+v", ss)
	}
	if app.ScheduledSendForBot("bot-1") == nil {
		t.Fatalf("expected scheduled send in AppState")
	}
	if len(app.RateLimitFailures.Peek()) != 0 {
		t.Fatalf("expected rate-limit failure cleared after scheduling resume")
	}
	mu.Lock()
	if lastPutReq.Content != "继续" || lastPutReq.Source != "rate_limit_resume" {
		mu.Unlock()
		t.Fatalf("unexpected PUT payload: %+v", lastPutReq)
	}
	mu.Unlock()

	cached, err := st.ListScheduledSends("u1")
	if err != nil || len(cached) != 1 || cached["bot-1"].ID != "ss-1" {
		t.Fatalf("expected ss-1 cached in SQLite, got %+v err=%v", cached, err)
	}

	// Strip & button formatters
	loc := time.FixedZone("CST", 8*3600)
	baseNow := time.Date(2026, 6, 15, 14, 50, 0, 0, loc)
	retryAt := time.Date(2026, 6, 15, 15, 1, 0, 0, loc)
	stripTxt := FormatScheduledSendStripText(ScheduledSendDTO{Content: "继续", SendAt: retryAt}, loc, baseNow)
	if stripTxt != "将在 15:01 自动发送「继续」" {
		t.Fatalf("unexpected strip text: %q", stripTxt)
	}
	btnLabel, target := FormatRateLimitResumeButtonLabel(RateLimitFailureInfo{RetryAfterAt: &retryAt}, loc, baseNow)
	if btnLabel != "15:01 自动续发" || !target.Equal(retryAt.UTC()) {
		t.Fatalf("unexpected rate-limit label=%q target=%v", btnLabel, target)
	}
	fallbackLabel, fallbackTarget := FormatRateLimitResumeButtonLabel(RateLimitFailureInfo{}, loc, baseNow)
	if fallbackLabel != "10 分钟后自动继续" || !fallbackTarget.Equal(baseNow.Add(10*time.Minute).UTC()) {
		t.Fatalf("unexpected fallback label=%q target=%v", fallbackLabel, fallbackTarget)
	}

	// CancelScheduledSend clears state & SQLite
	if err := app.CancelScheduledSend(context.Background(), "bot-1"); err != nil {
		t.Fatalf("CancelScheduledSend: %v", err)
	}
	if app.ScheduledSendForBot("bot-1") != nil {
		t.Fatalf("expected scheduled send removed after cancel")
	}
	mu.Lock()
	if !deleteCalled {
		mu.Unlock()
		t.Fatalf("expected DELETE /v1/bots/bot-1/scheduled-send to be called")
	}
	mu.Unlock()

	// Realtime SSE event scheduled_send_updated & run_finished notification_summary
	var notifPreview string
	app.OnRunFinishedNotify = func(_, _, preview string) {
		notifPreview = preview
	}
	ssEvRaw, _ := json.Marshal(ScheduledSendUpdatedEventData{
		BotID: "bot-1",
		ScheduledSend: &ScheduledSendDTO{
			ID:      "ss-sse",
			BotID:   "bot-1",
			Content: "继续写文档",
			SendAt:  sendAt,
			Status:  ScheduledSendStatusPending,
		},
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event: UserEventScheduledSendUpdated,
		Data:  ssEvRaw,
	}, ssEvRaw)
	if got := app.ScheduledSendForBot("bot-1"); got == nil || got.ID != "ss-sse" {
		t.Fatalf("expected SSE scheduled_send_updated to populate state, got %+v", got)
	}

	rfRaw, _ := json.Marshal(map[string]any{
		"bot_id":               "bot-1",
		"assistant_message_id": "m-1",
		"status":               "completed",
		"preview":              "## **超长原始正文** <fairy_notification>ignored</fairy_notification>",
		"notification_summary": "**简洁摘要** 已完成",
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{
		Event: protocol.UserEventRunFinished,
		Data:  rfRaw,
	}, rfRaw)
	if notifPreview != "简洁摘要 已完成" {
		t.Fatalf("expected notification_summary prioritized and sanitized, got %q", notifPreview)
	}

	// Incremental sync event SyncEntityScheduledSend upsert + delete
	app.applySyncEvent(context.Background(), protocol.SyncEventDTO{
		EntityType: SyncEntityScheduledSend,
		EntityID:   "bot-1",
		Op:         protocol.SyncOpUpsert,
		Payload: ScheduledSendDTO{
			ID:      "ss-sync-1",
			UserID:  "u1",
			BotID:   "bot-1",
			Content: "继续总结",
			SendAt:  sendAt,
			Status:  ScheduledSendStatusPending,
		},
	})
	if got := app.ScheduledSendForBot("bot-1"); got == nil || got.ID != "ss-sync-1" {
		t.Fatalf("expected SyncEntityScheduledSend upsert to update state, got %+v", got)
	}
	app.applySyncEvent(context.Background(), protocol.SyncEventDTO{
		EntityType: SyncEntityScheduledSend,
		EntityID:   "bot-1",
		Op:         protocol.SyncOpDelete,
	})
	if got := app.ScheduledSendForBot("bot-1"); got != nil {
		t.Fatalf("expected SyncEntityScheduledSend delete to clear state, got %+v", got)
	}
}

func TestV25AMemoryGovernanceMetaRestoreAndAdminSleepPolicy(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var mu sync.Mutex
	var patchBody map[string]any
	var restoreBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"scope": "global",
				"memories": []map[string]any{{
					"id":              "mem-cold-1",
					"user_id":         "u1",
					"scope":           "global",
					"tier":            "cold",
					"status":          "active",
					"content":         "去年冬天去过北海道",
					"archived_reason": "sleep_archive",
					"created_at":      now.Format(time.RFC3339),
					"updated_at":      now.Format(time.RFC3339),
				}},
				"budget": protocol.MemoryBudgetDTO{UsedTokens: 100, MaxTokens: 1000, UsedCount: 0, MaxCount: 100},
			}))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/memories/mem-cold-1":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			restoreBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.MemoryDTO{
				ID:        "mem-cold-1",
				UserID:    "u1",
				Scope:     protocol.MemoryScopeGlobal,
				Tier:      protocol.MemoryTierHot,
				Status:    protocol.MemoryStatusActive,
				Content:   "去年冬天去过北海道",
				CreatedAt: now,
				UpdatedAt: now,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings":
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"memory_sleep": MemorySleepPolicyConfig{
					Enabled:           true,
					LocalHour:         3,
					HotColdCutoffDays: 30,
					MaxUsersPerTick:   20,
					MaxMemoriesPerRun: 120,
				},
				"memory_sleep_status": MemorySleepOverviewDTO{
					LastRunAt:         &now,
					LastStatus:        "healthy",
					CompletedUsers24h: 12,
					FailedUsers24h:    0,
				},
			}))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			patchBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"memory_sleep": MemorySleepPolicyConfig{
					Enabled:           false,
					LocalHour:         3,
					HotColdCutoffDays: 30,
					MaxUsersPerTick:   20,
					MaxMemoriesPerRun: 120,
				},
				"memory_sleep_status": MemorySleepOverviewDTO{
					LastRunAt:  &now,
					LastStatus: "idle",
				},
			}))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "mem_gov.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v25-mem", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	// LoadMemoryScope decodes V2.5 MemoryMeta
	if err := app.LoadMemoryScope(context.Background(), protocol.MemoryScopeGlobal, nil); err != nil {
		t.Fatalf("LoadMemoryScope: %v", err)
	}
	metaMap := app.GlobalMemory.MemoryMeta.Peek()
	if metaMap["mem-cold-1"].ArchivedReason != "sleep_archive" {
		t.Fatalf("expected archived_reason=sleep_archive, got %+v", metaMap)
	}

	// FormatArchivedReasonLabel de-technifies all codes and hides raw snake_case
	if got := FormatArchivedReasonLabel("sleep_archive"); got != "夜间自动归档" {
		t.Fatalf("unexpected sleep_archive label: %q", got)
	}
	if got := FormatArchivedReasonLabel("sleep_merge"); got != "已自动整合" {
		t.Fatalf("unexpected sleep_merge label: %q", got)
	}
	if got := FormatArchivedReasonLabel("unknown_internal_code"); got != "已自动整理" {
		t.Fatalf("expected raw snake_case hidden, got %q", got)
	}

	// Offline RestoreMemory fails cleanly
	app.SetOfflineMode(true)
	if _, err := app.RestoreMemory(context.Background(), protocol.MemoryDTO{
		ID:      "mem-cold-1",
		Scope:   protocol.MemoryScopeGlobal,
		Tier:    protocol.MemoryTierCold,
		Status:  protocol.MemoryStatusActive,
		Content: "去年冬天去过北海道",
	}); err == nil {
		t.Fatalf("expected RestoreMemory to fail while offline")
	}
	app.SetOfflineMode(false)

	// Online RestoreMemory succeeds
	restored, err := app.RestoreMemory(context.Background(), protocol.MemoryDTO{
		ID:      "mem-cold-1",
		Scope:   protocol.MemoryScopeGlobal,
		Tier:    protocol.MemoryTierCold,
		Status:  protocol.MemoryStatusActive,
		Content: "去年冬天去过北海道",
	})
	if err != nil || restored.Tier != protocol.MemoryTierHot {
		t.Fatalf("RestoreMemory failed: restored=%+v err=%v", restored, err)
	}
	mu.Lock()
	if restoreBody["tier"] != string(protocol.MemoryTierHot) {
		mu.Unlock()
		t.Fatalf("unexpected restore PATCH body: %+v", restoreBody)
	}
	mu.Unlock()

	// Admin memory sleep settings get & patch
	_, sleepMeta, err := client.AdminGetSettingsV25(context.Background())
	if err != nil {
		t.Fatalf("AdminGetSettingsV25: %v", err)
	}
	if sleepMeta.MemorySleep == nil || !sleepMeta.MemorySleep.Enabled || sleepMeta.MemorySleepStatus == nil {
		t.Fatalf("unexpected AdminGetSettingsV25 meta: %+v", sleepMeta)
	}
	if line := FormatMemorySleepOverview(sleepMeta.MemorySleepStatus, time.Local, now); !strings.Contains(line, "最近运行：") || !strings.Contains(line, "正常") {
		t.Fatalf("unexpected memory sleep overview: %q", line)
	}

	updatedSleep := DefaultMemorySleepPolicy()
	updatedSleep.Enabled = false
	if _, err := app.UpdateAdminMemorySleep(context.Background(), updatedSleep); err != nil {
		t.Fatalf("UpdateAdminMemorySleep: %v", err)
	}
	mu.Lock()
	if _, ok := patchBody["memory_sleep"]; !ok {
		mu.Unlock()
		t.Fatalf("expected memory_sleep key in PATCH /v1/admin/settings, got %+v", patchBody)
	}
	mu.Unlock()
	if cur := app.AdminMemorySleep.Peek(); cur == nil || cur.MemorySleep == nil || cur.MemorySleep.Enabled {
		t.Fatalf("expected AppState.AdminMemorySleep updated to enabled=false, got %+v", cur)
	}
}
