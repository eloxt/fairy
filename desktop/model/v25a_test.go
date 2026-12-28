package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
			pol := DefaultMemorySleepPolicy()
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"memory_sleep": pol,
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
			pol := DefaultMemorySleepPolicy()
			pol.Enabled = false
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"memory_sleep": pol,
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

	// FormatArchivedReasonLabel de-technifies all 5 server codes and hides raw snake_case
	for code, want := range map[string]string{
		"exact_dup":             "已去重归档",
		"expired":               "已过期归档",
		"similarity_merge":      "已自动整合",
		"llm_synthesis":         "已自动整合",
		"budget_evict":          "容量自动移出",
		"sleep_archive":         "夜间自动归档",
		"sleep_merge":           "已自动整合",
		"unknown_internal_code": "已自动整理",
	} {
		if got := FormatArchivedReasonLabel(code); got != want {
			t.Fatalf("FormatArchivedReasonLabel(%q) = %q, want %q", code, got, want)
		}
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

func TestNoOutputSentinel_ParityWithServer(t *testing.T) {
	// B-P2-4: Desktop no-output sentinel wrapper/punct sets must match server/internal/agent/nooutput.go 100%
	// (rejecting 「」『』 and ?/？).
	for _, wantTrue := range []string{
		"<fairy_no_output/>",
		"`<fairy_no_output/>`",
		"\"(no output)\"",
		"**HEARTBEAT_OK**",
		"（无输出）",
		"没有输出。",
	} {
		if !IsWholeNoOutputSentinel(wantTrue) {
			t.Fatalf("expected IsWholeNoOutputSentinel(%q)=true", wantTrue)
		}
	}
	for _, wantFalse := range []string{
		"「HEARTBEAT_OK」",
		"『(no output)』",
		"没有输出？",
		"nothing to report?",
	} {
		if IsWholeNoOutputSentinel(wantFalse) {
			t.Fatalf("B-P2-4: expected IsWholeNoOutputSentinel(%q)=false (must match server rune set)", wantFalse)
		}
	}
}

func TestAccountSwitch_V25A4_AsyncScheduledSendAndScheduleIsolation(t *testing.T) {
	// D-P1-1: In-flight UpsertScheduledSend / CreateScheduleWithSilent / LoadScheduledSend from User A
	// returning AFTER switching to User B must NOT pollute User B's signals, memory caches, or SQLite,
	// and cachedRateLimitFails must be wiped on account switch.
	gateCh := make(chan struct{})
	startedCh := make(chan string, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/scheduled-send"):
			startedCh <- "upsert_ss"
			<-gateCh
			_ = json.NewEncoder(w).Encode(protocol.OK(ScheduledSendDTO{
				ID:      "ss-user-a",
				UserID:  "user-a",
				BotID:   "bot-a",
				Content: "A的自动续发",
				SendAt:  time.Now().Add(10 * time.Minute).UTC(),
				Status:  ScheduledSendStatusPending,
				Source:  "rate_limit_resume",
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/schedules":
			startedCh <- "create_sched"
			<-gateCh
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"id":                  "sc-user-a",
				"user_id":             "user-a",
				"bot_id":              "bot-a",
				"title":               "A的巡检",
				"instruction":         "A的巡检指令",
				"kind":                protocol.ScheduleKindDaily,
				"time_of_day":         "09:00",
				"timezone":            "Asia/Shanghai",
				"status":              protocol.ScheduleStatusActive,
				"silent_if_no_change": true,
			}))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/scheduled-send"):
			startedCh <- "load_ss"
			<-gateCh
			_ = json.NewEncoder(w).Encode(protocol.OK(GetScheduledSendResponse{
				ScheduledSend: &ScheduledSendDTO{
					ID:      "ss-load-a",
					UserID:  "user-a",
					BotID:   "bot-a-2",
					Content: "A的旧计划",
					SendAt:  time.Now().Add(15 * time.Minute).UTC(),
					Status:  ScheduledSendStatusPending,
				},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{
				"user": protocol.UserDTO{
					ID: "user-b", Email: "b@test.local", Nickname: "UserB", Status: protocol.UserStatusActive,
				},
				"bots":            []protocol.BotDTO{{ID: "bot-b", UserID: "user-b", Name: "BotB", IsDefault: true}},
				"bot_sections":    []protocol.BotSectionDTO{},
				"models":          []protocol.ModelDTO{},
				"global_memories": []protocol.MemoryDTO{},
				"scheduled_sends": []ScheduledSendDTO{},
				"change_seq":      1,
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "switch_iso.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-switch", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	// Seed User A active session + rate-limit failure
	app.mu.Lock()
	app.cachedUserID = "user-a"
	app.cachedGate = GateReady
	app.mu.Unlock()
	app.SetRateLimitFailureForTest(RateLimitFailureInfo{
		BotID:     "bot-a",
		UserMsgID: "msg-rl-a",
	})

	// Launch 3 in-flight User A requests
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		_, _ = app.UpsertScheduledSend(context.Background(), "bot-a", UpsertScheduledSendRequest{
			Content: "继续",
			SendAt:  time.Now().Add(10 * time.Minute),
		})
	}()
	go func() {
		defer wg.Done()
		_, _ = app.CreateScheduleWithSilent(context.Background(), protocol.CreateScheduleRequest{
			BotID:       "bot-a",
			Title:       "A的巡检",
			Instruction: "A的巡检指令",
			Kind:        protocol.ScheduleKindDaily,
			TimeOfDay:   "09:00",
			Timezone:    "Asia/Shanghai",
		}, true)
	}()
	go func() {
		defer wg.Done()
		_, _ = app.LoadScheduledSend(context.Background(), "bot-a-2")
	}()

	for i := 0; i < 3; i++ {
		<-startedCh
	}

	// Switch to User B via BootstrapAndSync while User A's 3 requests are still in-flight!
	if err := app.BootstrapAndSync(context.Background()); err != nil {
		t.Fatalf("BootstrapAndSync(UserB): %v", err)
	}

	// Verify User A's cachedRateLimitFails was wiped on switch!
	if _, ok := app.RateLimitFailureFor("msg-rl-a"); ok {
		t.Fatalf("D-P1-1: expected cachedRateLimitFails cleared on account switch")
	}

	// Now release User A's slow HTTP responses and wait for them to finish.
	close(gateCh)
	wg.Wait()

	// Assert ZERO pollution in User B's signals, memory caches, and SQLite!
	if ss := app.BotScheduledSends.Peek(); len(ss) != 0 {
		t.Fatalf("D-P1-1: User A scheduled send leaked into User B signal: %+v", ss)
	}
	if app.ScheduledSendForBot("bot-a") != nil || app.ScheduledSendForBot("bot-a-2") != nil {
		t.Fatalf("D-P1-1: User A scheduled send leaked into User B memory cache")
	}
	if scs := app.Schedules.Peek(); len(scs.Active) != 0 {
		t.Fatalf("D-P1-1: User A schedule leaked into User B signal: %+v", scs)
	}
	if dbSS, _ := st.ListScheduledSends("user-b"); len(dbSS) != 0 {
		t.Fatalf("D-P1-1: User A scheduled send leaked into User B SQLite: %+v", dbSS)
	}
	if dbSc, _, _ := st.ListSchedulesWithMeta("user-b"); len(dbSc.Active) != 0 {
		t.Fatalf("D-P1-1: User A schedule leaked into User B SQLite: %+v", dbSc)
	}
}

func TestRateLimitResume_ClickTimeRecomputeSingleFlightAndRetryRollback(t *testing.T) {
	// D-P1-2:
	// 1. FormatRateLimitResumeButtonLabel recomputed >10m after RetryAfterAt returns a future sendAt (+10m).
	// 2. Concurrent double-click on UpsertScheduledSend / CancelScheduledSend sends strictly 1 HTTP request per bot.
	// 3. RetryUserMessage failure preserves RateLimitFailures[userMsgID].
	pastReset := time.Now().Add(-15 * time.Minute).UTC()
	now := time.Now().UTC()
	lbl, sendAt := FormatRateLimitResumeButtonLabel(RateLimitFailureInfo{
		BotID:        "bot-1",
		UserMsgID:    "msg-1",
		RetryAfterAt: &pastReset,
	}, time.UTC, now)
	if lbl != "10 分钟后自动继续" || !sendAt.After(now.Add(9*time.Minute)) {
		t.Fatalf("expected fallback +10m future sendAt when RetryAfterAt is past, got lbl=%q sendAt=%v", lbl, sendAt)
	}

	var putCount, delCount atomic.Int32
	gate := make(chan struct{})
	putStarted := make(chan struct{}, 2)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/scheduled-send"):
			putCount.Add(1)
			putStarted <- struct{}{}
			<-gate
			_ = json.NewEncoder(w).Encode(protocol.OK(ScheduledSendDTO{
				ID: "ss-1", BotID: "bot-1", Content: "继续", SendAt: time.Now().Add(10 * time.Minute).UTC(), Status: ScheduledSendStatusPending,
			}))
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/scheduled-send"):
			delCount.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"canceled": true}))
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/retry"):
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "internal_error", "message": "temporary failure"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "rl_sf.db"))
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-rl-sf", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	// Concurrent double-click on UpsertScheduledSend -> strictly 1 PUT!
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = app.UpsertScheduledSend(context.Background(), "bot-1", UpsertScheduledSendRequest{Content: "继续", SendAt: time.Now().Add(10 * time.Minute)})
	}()
	<-putStarted
	if !app.ScheduledSendBusyIDs.Peek()["bot-1"] {
		t.Fatalf("expected ScheduledSendBusyIDs['bot-1']=true while in-flight")
	}
	go func() {
		defer wg.Done()
		_, _ = app.UpsertScheduledSend(context.Background(), "bot-1", UpsertScheduledSendRequest{Content: "继续", SendAt: time.Now().Add(10 * time.Minute)})
	}()
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	if putCount.Load() != 1 {
		t.Fatalf("expected strictly 1 PUT on concurrent UpsertScheduledSend, got %d", putCount.Load())
	}
	if app.ScheduledSendBusyIDs.Peek()["bot-1"] {
		t.Fatalf("expected ScheduledSendBusyIDs['bot-1'] cleared after completion")
	}

	// RetryUserMessage failure preserves RateLimitFailures!
	futureReset := time.Now().Add(12 * time.Minute).UTC()
	app.SetRateLimitFailureForTest(RateLimitFailureInfo{
		BotID:        "bot-1",
		UserMsgID:    "msg-retry-fail",
		RetryAfterAt: &futureReset,
	})
	_, err := app.RetryUserMessage(context.Background(), "bot-1", protocol.MessageDTO{ID: "msg-retry-fail", Role: protocol.MessageRoleUser})
	if err == nil {
		t.Fatalf("expected RetryUserMessage to fail on 500")
	}
	restoredInfo, ok := app.RateLimitFailureFor("msg-retry-fail")
	if !ok || restoredInfo.RetryAfterAt == nil || !restoredInfo.RetryAfterAt.Equal(futureReset) {
		t.Fatalf("D-P1-2: expected RateLimitFailureInfo restored on retry failure, got ok=%v info=%+v", ok, restoredInfo)
	}
	if _, okSig := app.RateLimitFailures.Peek()["msg-retry-fail"]; !okSig {
		t.Fatalf("D-P1-2: expected RateLimitFailures signal restored on retry failure")
	}
}

func TestMemoryActions_SingleFlightRestoreAndRevert(t *testing.T) {
	// D-P1-3: Concurrent RestoreMemory and RevertRevision send strictly 1 HTTP request each.
	var restoreCalls, revertCalls atomic.Int32
	gateRestore := make(chan struct{})
	gateRevert := make(chan struct{})
	restoreStarted := make(chan struct{}, 2)
	revertStarted := make(chan struct{}, 2)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/memories/mem-1":
			restoreCalls.Add(1)
			restoreStarted <- struct{}{}
			<-gateRestore
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.MemoryDTO{ID: "mem-1", Scope: protocol.MemoryScopeGlobal, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "偏好"}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/memories/revisions/rev-1/revert":
			revertCalls.Add(1)
			revertStarted <- struct{}{}
			<-gateRevert
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"reverted": true}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"memories": []any{}, "revisions": []any{}, "items": []any{}}))
		}
	}))
	defer srv.Close()

	st, _ := OpenLocalStore(filepath.Join(t.TempDir(), "mem_sf.db"))
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-mem-sf", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	mem := protocol.MemoryDTO{ID: "mem-1", Scope: protocol.MemoryScopeGlobal, Tier: protocol.MemoryTierCold, Content: "偏好"}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = app.RestoreMemory(context.Background(), mem) }()
	<-restoreStarted
	if !app.MemoryRestoreBusyIDs.Peek()["mem-1"] {
		t.Fatalf("expected MemoryRestoreBusyIDs['mem-1']=true while in-flight")
	}
	go func() { defer wg.Done(); _, _ = app.RestoreMemory(context.Background(), mem) }()
	time.Sleep(30 * time.Millisecond)
	close(gateRestore)
	wg.Wait()
	if restoreCalls.Load() != 1 {
		t.Fatalf("expected strictly 1 RestoreMemory PATCH, got %d", restoreCalls.Load())
	}

	wg.Add(2)
	go func() { defer wg.Done(); _ = app.RevertRevision(context.Background(), "rev-1", protocol.MemoryScopeGlobal, nil) }()
	<-revertStarted
	if !app.MemoryRevertBusyIDs.Peek()["rev-1"] {
		t.Fatalf("expected MemoryRevertBusyIDs['rev-1']=true while in-flight")
	}
	go func() { defer wg.Done(); _ = app.RevertRevision(context.Background(), "rev-1", protocol.MemoryScopeGlobal, nil) }()
	time.Sleep(30 * time.Millisecond)
	close(gateRevert)
	wg.Wait()
	if revertCalls.Load() != 1 {
		t.Fatalf("expected strictly 1 RevertRevision POST, got %d", revertCalls.Load())
	}
}

func TestLocalStore_MemoryMetaPersistenceAndOfflineHydration(t *testing.T) {
	// D-P2-1: archived_reason persists in SQLite cached_memories, migrates legacy DBs,
	// and hydrates GlobalMemory.MemoryMeta & BotMemory.MemoryMeta on cold-start and offline bot switch.
	dbPath := filepath.Join(t.TempDir(), "mem_meta_v25.db")
	// 1. Seed a legacy SQLite DB WITHOUT archived_reason column to prove idempotent migration!
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	_, err = rawDB.Exec(`CREATE TABLE cached_memories (
		user_id TEXT NOT NULL,
		memory_id TEXT NOT NULL,
		scope TEXT NOT NULL,
		bot_id TEXT NOT NULL DEFAULT '',
		payload TEXT NOT NULL,
		PRIMARY KEY (user_id, memory_id)
	)`)
	if err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	_ = rawDB.Close()

	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore migration: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	botID := "bot-offline-1"
	_ = st.SaveUser(protocol.UserDTO{ID: "u-off", Email: "off@local", Status: protocol.UserStatusActive})
	_ = st.SavePrefs(LocalPrefs{LastUserID: "u-off"})
	_ = st.ReplaceBots("u-off", []protocol.BotDTO{{ID: botID, UserID: "u-off", Name: "Fairy", IsDefault: true}})
	_ = st.ReplaceMemoriesWithMeta("u-off", protocol.MemoryScopeGlobal, "", []protocol.MemoryDTO{{
		ID: "gm-cold", UserID: "u-off", Scope: protocol.MemoryScopeGlobal, Tier: protocol.MemoryTierCold, Status: protocol.MemoryStatusActive, Content: "全局旧记忆", CreatedAt: now, UpdatedAt: now,
	}}, map[string]MemoryV25Meta{"gm-cold": {ArchivedReason: "sleep_archive"}})
	_ = st.ReplaceMemoriesWithMeta("u-off", protocol.MemoryScopeBot, botID, []protocol.MemoryDTO{{
		ID: "bm-cold", UserID: "u-off", Scope: protocol.MemoryScopeBot, BotID: &botID, Tier: protocol.MemoryTierCold, Status: protocol.MemoryStatusActive, Content: "助手旧记忆", CreatedAt: now, UpdatedAt: now,
	}}, map[string]MemoryV25Meta{"bm-cold": {ArchivedReason: "expired"}})
	_ = st.Close()

	// 2. Reopen LocalStore and cold-start HydrateFromCache -> both global & bot MemoryMeta hydrated!
	st2, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("reopen LocalStore: %v", err)
	}
	defer st2.Close()
	secrets := NewMemorySecretStore()
	app := NewAppState(st2, NewClient("http://127.0.0.1:1", "dev-off", secrets, nil), secrets)
	defer app.Shutdown()

	if !app.HydrateFromCache() {
		t.Fatalf("expected HydrateFromCache()=true")
	}
	if got := app.GlobalMemory.MemoryMeta.Peek()["gm-cold"].ArchivedReason; got != "sleep_archive" {
		t.Fatalf("D-P2-1: expected GlobalMemory.MemoryMeta['gm-cold']='sleep_archive', got %q", got)
	}
	if got := app.BotMemory.MemoryMeta.Peek()["bm-cold"].ArchivedReason; got != "expired" {
		t.Fatalf("D-P2-1: expected BotMemory.MemoryMeta['bm-cold']='expired', got %q", got)
	}

	// 3. Offline LoadBotConversation also hydrates BotMemory.MemoryMeta!
	app.BotMemory.MemoryMeta.Set(map[string]MemoryV25Meta{})
	app.SetOfflineMode(true)
	if err := app.LoadBotConversation(context.Background(), botID); err != nil {
		t.Fatalf("offline LoadBotConversation: %v", err)
	}
	if got := app.BotMemory.MemoryMeta.Peek()["bm-cold"].ArchivedReason; got != "expired" {
		t.Fatalf("D-P2-1: expected offline LoadBotConversation to hydrate MemoryMeta='expired', got %q", got)
	}
}

func TestFormatArchivedReasonLabel_UnknownSingleWordASCII(t *testing.T) {
	// D-P2-2: Unknown single-word ASCII codes must map to "已自动整理" instead of leaking raw ASCII.
	for _, code := range []string{"decay", "dedup", "pruned", "merged_v2", "ttl"} {
		if got := FormatArchivedReasonLabel(code); got != "已自动整理" {
			t.Fatalf("FormatArchivedReasonLabel(%q) = %q, want 已自动整理", code, got)
		}
	}
	if got := FormatArchivedReasonLabel("手动归档"); got != "手动归档" {
		t.Fatalf("expected Chinese reason preserved, got %q", got)
	}
}

func TestBotByIDConcurrentRaceAndRevertErrorFormatting(t *testing.T) {
	// Item 1: BotByID must be race-free against concurrent upsertBotLocal background updates.
	app := NewAppState(nil, nil, nil)
	app.SetDispatch(func(fn func()) { fn() })
	defer app.Shutdown()
	app.SetBots([]protocol.BotDTO{{ID: "bot-race", Name: "Initial"}})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			app.upsertBotLocal(protocol.BotDTO{ID: "bot-race", Name: "Updated"})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			b := app.BotByID("bot-race")
			if b == nil || b.ID != "bot-race" {
				t.Errorf("expected bot-race from BotByID, got %+v", b)
				return
			}
		}
	}()
	wg.Wait()

	// Item 2: RevertRevision 409 errors strip ERR_CONFLICT: and localize English messages.
	if got := FormatMemoryActionError(&APIError{
		StatusCode: http.StatusConflict,
		Code:       protocol.ErrConflict,
		Message:    "revision has already been reverted",
	}); got != "该整理记录此前已撤销" {
		t.Fatalf("expected localized already-reverted message, got %q", got)
	}
	if got := FormatMemoryActionError(&APIError{
		StatusCode: http.StatusConflict,
		Code:       protocol.ErrConflict,
		Message:    "无法撤销：涉及的记忆已被后续修改",
	}); got != "无法撤销：涉及的记忆已被后续修改" {
		t.Fatalf("expected Chinese conflict message without ERR_CONFLICT prefix, got %q", got)
	}
	if got := FormatMemoryActionError(errors.New("ERR_CONFLICT: revision already been reverted")); got != "该整理记录此前已撤销" {
		t.Fatalf("expected plain ERR_CONFLICT stripped & localized, got %q", got)
	}
}
