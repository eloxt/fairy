package app_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV25A_EndToEnd_SilentMonitor_TimeClues_ScheduledSend_429_And_MemorySleep(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = bus.Close()
		_ = cache.Close()
	})

	var stepMu sync.Mutex
	var stepQueue []llm.FakeStreamStep
	pushStep := func(step llm.FakeStreamStep) {
		stepMu.Lock()
		stepQueue = append(stepQueue, step)
		stepMu.Unlock()
	}

	fakeProv := llm.NewFakeProvider()
	fakeProv.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		stepMu.Lock()
		defer stepMu.Unlock()
		if len(stepQueue) > 0 {
			s := stepQueue[0]
			stepQueue = stepQueue[1:]
			return s
		}
		return llm.FakeStreamStep{Chunks: []string{"ok"}}
	}
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrapLegacySendMessageProvider(fakeProv))
	router.SetEmbedder(llm.NewFakeEmbedder(8))

	baseTime := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC) // 15:00 Asia/Shanghai
	clk := newV23Clock(baseTime)

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-v25a-secret-key-0123456789-32b",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      200,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "admin-v25a@fairy.local",
		BootstrapAdminPassword: "Password123!",
		BootstrapAdminNickname: "Admin",
		AllowOrigin:            "*",
	}
	a, err := app.NewWithOptions(cfg, st, bus, cache, app.Options{LLMRouter: router})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := a.Bootstrap(ctx); err != nil {
		t.Fatalf("app.Bootstrap: %v", err)
	}
	a.SchedulerSvc.SetClock(clk)
	a.ChatSvc.SetNowFunc(clk.Now)
	a.SleepConsolidator.SetNowFunc(clk.Now)
	a.Worker.SetNowFunc(clk.Now)

	srv := httptest.NewServer(a.Handler())
	defer srv.Close()

	// Seed active model.
	_, err = st.CreateModel(ctx, store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "fake-v25a-chat",
		DisplayName:     "Fake V2.5-A Chat",
		SupportsTools:   true,
		IsDefault:       true,
		IsEnabled:       true,
		ContextWindow:   64000,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	// Login as bootstrapped admin user.
	adminLoginResp, adminLoginBody := doJSONWithHeaders(t, srv.URL, http.MethodPost, "/v1/auth/login", "", nil, map[string]any{
		"email":     "admin-v25a@fairy.local",
		"password":  "Password123!",
		"device_id": "dev-v25a-admin",
		"platform":  "macos",
	})
	if adminLoginResp.StatusCode != http.StatusOK {
		t.Fatalf("login admin: %d %s", adminLoginResp.StatusCode, string(adminLoginBody))
	}
	var adminAuth struct {
		OK   bool `json:"ok"`
		Data struct {
			AccessToken string           `json:"access_token"`
			User        protocol.UserDTO `json:"user"`
		} `json:"data"`
	}
	_ = json.Unmarshal(adminLoginBody, &adminAuth)
	adminToken := adminAuth.Data.AccessToken

	// Bootstrap admin to ensure default bot exists.
	bootResp, bootBody := doJSONWithHeaders(t, srv.URL, http.MethodGet, "/v1/sync/bootstrap", adminToken, nil, nil)
	if bootResp.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap: %d %s", bootResp.StatusCode, string(bootBody))
	}
	var bootData struct {
		OK   bool `json:"ok"`
		Data struct {
			Bots           []protocol.BotDTO        `json:"bots"`
			ScheduledSends []store.ScheduledSendDTO `json:"scheduled_sends"`
		} `json:"data"`
	}
	_ = json.Unmarshal(bootBody, &bootData)
	if len(bootData.Data.Bots) == 0 {
		t.Fatalf("expected default Fairy bot in bootstrap")
	}
	botID := bootData.Data.Bots[0].ID

	// Connect user events stream to assert silent vs alerting events.
	eventsCh, stopEvents := startUserEventsStream(t, srv.URL, adminToken)
	defer stopEvents()

	// === 1. Silent Monitoring Schedule (NO_OUTPUT) + Alerting Schedule (<fairy_notification>) ===
	silentTrue := true
	schedResp, schedBody := doJSONWithHeaders(t, srv.URL, http.MethodPost, "/v1/schedules", adminToken, map[string]string{
		protocol.HeaderFairyTimezone: "Asia/Shanghai",
	}, map[string]any{
		"bot_id":              botID,
		"title":               "站点监控",
		"instruction":         "巡检站点，正常就静默",
		"kind":                "daily",
		"time_of_day":         "15:01",
		"timezone":            "Asia/Shanghai",
		"silent_if_no_change": silentTrue,
	})
	if schedResp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule: %d %s", schedResp.StatusCode, string(schedBody))
	}
	var createdSched struct {
		Data store.ScheduleDTOV25 `json:"data"`
	}
	_ = json.Unmarshal(schedBody, &createdSched)
	if !createdSched.Data.SilentIfNoChange {
		t.Fatalf("expected silent_if_no_change=true on created schedule")
	}

	// Trigger silent run: model emits status tag + <fairy_no_output/> -> zero message, zero unread, last_check_status='normal'.
	pushStep(llm.FakeStreamStep{
		Chunks: []string{
			"<fairy_status>正在巡检站点</fairy_status>",
			"<fairy_no_output/>",
		},
	})
	clk.Advance(70 * time.Second)
	if err := a.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("scheduler tick silent: %v", err)
	}

	msgsResp, msgsBody := doJSONWithHeaders(t, srv.URL, http.MethodGet, "/v1/bots/"+botID+"/messages", adminToken, nil, nil)
	if msgsResp.StatusCode != http.StatusOK {
		t.Fatalf("list messages: %d %s", msgsResp.StatusCode, string(msgsBody))
	}
	var msgList struct {
		Data protocol.ListMessagesResponse `json:"data"`
	}
	_ = json.Unmarshal(msgsBody, &msgList)
	for _, m := range msgList.Data.Messages {
		if m.Role != protocol.MessageRoleSystemEvent {
			t.Fatalf("expected ZERO non-system_event messages persisted after silent NO_OUTPUT run, got %+v", msgList.Data.Messages)
		}
	}

	listSchedResp, listSchedBody := doJSONWithHeaders(t, srv.URL, http.MethodGet, "/v1/schedules?bot_id="+botID, adminToken, nil, nil)
	if listSchedResp.StatusCode != http.StatusOK {
		t.Fatalf("list schedules: %d %s", listSchedResp.StatusCode, string(listSchedBody))
	}
	var schedList struct {
		Data struct {
			Active []store.ScheduleDTOV25 `json:"active"`
		} `json:"data"`
	}
	_ = json.Unmarshal(listSchedBody, &schedList)
	if len(schedList.Data.Active) != 1 || schedList.Data.Active[0].LastCheckStatus != store.ScheduleLastCheckNormal || schedList.Data.Active[0].LastCheckedAt == nil {
		t.Fatalf("expected last_check_status='normal' after silent run, got %+v", schedList.Data.Active)
	}

	// Next day alerting run with <fairy_notification> -> persists clean body, uses notification summary in schedule_triggered preview!
	pushStep(llm.FakeStreamStep{
		Chunks: []string{"检测到主站 502 错误率升至 8%，建议立刻重启网关。\n<fairy_notification>**告警**：主站 502 错误率达 8%，请及时检查网关。</fairy_notification>"},
	})
	clk.Advance(24 * time.Hour)
	if err := a.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("scheduler tick alerting: %v", err)
	}

	var triggeredPreview string
	waitAlert := time.NewTimer(2 * time.Second)
	for triggeredPreview == "" {
		select {
		case ev := <-eventsCh:
			if ev.Event == protocol.UserEventScheduleTriggered {
				raw, _ := json.Marshal(ev.Data)
				var td protocol.ScheduleTriggeredEventData
				if json.Unmarshal(raw, &td) == nil {
					triggeredPreview = td.Preview
				}
			}
		case <-waitAlert.C:
			t.Fatalf("timed out waiting for schedule_triggered event")
		}
	}
	waitAlert.Stop()
	if strings.Contains(triggeredPreview, "**") || !strings.Contains(triggeredPreview, "502") {
		t.Fatalf("expected sanitized notification summary in schedule_triggered preview, got %q", triggeredPreview)
	}

	// Verify persisted assistant message does NOT contain <fairy_notification> (V2.16 also persists schedule_changed system_event).
	_, msgsBody2 := doJSONWithHeaders(t, srv.URL, http.MethodGet, "/v1/bots/"+botID+"/messages", adminToken, nil, nil)
	_ = json.Unmarshal(msgsBody2, &msgList)
	var assistantMsgs []protocol.MessageDTO
	for _, m := range msgList.Data.Messages {
		if m.Role == protocol.MessageRoleAssistant {
			assistantMsgs = append(assistantMsgs, m)
		}
	}
	if len(assistantMsgs) != 1 || strings.Contains(assistantMsgs[0].Content, "fairy_notification") {
		t.Fatalf("expected clean assistant message without notification tag, got %+v", msgList.Data.Messages)
	}

	// === 2. Time Clues Freezing + User Timezone Sync ===
	pushStep(llm.FakeStreamStep{Chunks: []string{"好的，已记下下周五的会议。"}})
	sendResp, sendBody := doJSONWithHeaders(t, srv.URL, http.MethodPost, "/v1/bots/"+botID+"/messages", adminToken, map[string]string{
		protocol.HeaderFairyTimezone: "Asia/Shanghai",
	}, map[string]any{
		"content": "我下周五下午三点要开复盘会",
	})
	if sendResp.StatusCode != http.StatusCreated {
		t.Fatalf("send message: %d %s", sendResp.StatusCode, string(sendBody))
	}
	var sendOut struct {
		Data protocol.SendMessageResponse `json:"data"`
	}
	_ = json.Unmarshal(sendBody, &sendOut)

	// Wait for run completion.
	waitRunSSE(t, srv.URL, adminToken, sendOut.Data.RunID)

	// Inspect persisted user message in store: Content unchanged, TimeClues frozen!
	savedMsg, err := st.GetMessageByID(ctx, adminAuth.Data.User.ID, botID, sendOut.Data.UserMessage.ID)
	if err != nil {
		t.Fatalf("get saved user msg: %v", err)
	}
	if savedMsg.Content != "我下周五下午三点要开复盘会" || len(savedMsg.TimeClues) != 1 || savedMsg.TimeClues[0].Time != "15:00" || savedMsg.SentTimezone != "Asia/Shanghai" {
		t.Fatalf("expected frozen time clues without content mutation, got msg=%+v", savedMsg)
	}

	// === 3. One-Shot Scheduled Send REST + Bootstrap Sync + Dispatch ===
	dueAt := clk.Now().Add(2 * time.Minute)
	putSSResp, putSSBody := doJSONWithHeaders(t, srv.URL, http.MethodPut, "/v1/bots/"+botID+"/scheduled-send", adminToken, nil, map[string]any{
		"content": "继续整理",
		"send_at": dueAt,
		"source":  "rate_limit_resume",
	})
	if putSSResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT scheduled-send: %d %s", putSSResp.StatusCode, string(putSSBody))
	}

	// Bootstrap must include the active scheduled send.
	_, bootBody2 := doJSONWithHeaders(t, srv.URL, http.MethodGet, "/v1/sync/bootstrap", adminToken, nil, nil)
	_ = json.Unmarshal(bootBody2, &bootData)
	if len(bootData.Data.ScheduledSends) != 1 || bootData.Data.ScheduledSends[0].Content != "继续整理" {
		t.Fatalf("expected active scheduled_send in bootstrap, got %+v", bootData.Data.ScheduledSends)
	}

	// GET scheduled-send returns wrapped {scheduled_send: ...}.
	getSSResp, getSSBody := doJSONWithHeaders(t, srv.URL, http.MethodGet, "/v1/bots/"+botID+"/scheduled-send", adminToken, nil, nil)
	if getSSResp.StatusCode != http.StatusOK || !strings.Contains(string(getSSBody), "继续整理") {
		t.Fatalf("GET scheduled-send failed: %d %s", getSSResp.StatusCode, string(getSSBody))
	}

	// Advance past dueAt and tick -> dispatches scheduled send as real chat turn!
	pushStep(llm.FakeStreamStep{Chunks: []string{"已为您继续整理。"}})
	clk.Advance(3 * time.Minute)
	processed, _, err := a.SchedulerSvc.ProcessDueScheduledSends(ctx)
	if err != nil || processed != 1 {
		t.Fatalf("ProcessDueScheduledSends: processed=%d err=%v", processed, err)
	}
	// Wait briefly for dispatched chat run to finish so bot isn't busy for next step.
	waitBotIdle(t, st, adminAuth.Data.User.ID, botID)

	// DELETE scheduled-send is idempotent 200 even when none active.
	delSSResp, _ := doJSONWithHeaders(t, srv.URL, http.MethodDelete, "/v1/bots/"+botID+"/scheduled-send", adminToken, nil, nil)
	if delSSResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE scheduled-send expected 200, got %d", delSSResp.StatusCode)
	}

	// === 4. Upstream 429 RateLimitError -> SSE error includes rate_limited + retry_after_at ===
	retryAt := clk.Now().Add(4 * time.Minute)
	pushStep(llm.FakeStreamStep{
		Err: &llm.RateLimitError{
			Provider:     "openai",
			StatusCode:   http.StatusTooManyRequests,
			RetryAfterAt: &retryAt,
			Detail:       "upstream 429 rate limited",
		},
	})
	rlResp, rlBody := doJSONWithHeaders(t, srv.URL, http.MethodPost, "/v1/bots/"+botID+"/messages", adminToken, nil, map[string]any{
		"content": "触发限流测试",
	})
	if rlResp.StatusCode != http.StatusCreated {
		t.Fatalf("send 429 test msg: %d %s", rlResp.StatusCode, string(rlBody))
	}
	var rlOut struct {
		Data protocol.SendMessageResponse `json:"data"`
	}
	_ = json.Unmarshal(rlBody, &rlOut)
	sseLines := waitRunSSE(t, srv.URL, adminToken, rlOut.Data.RunID)
	if !strings.Contains(sseLines, `"rate_limited":true`) || !strings.Contains(sseLines, `"retry_after_at"`) {
		t.Fatalf("expected SSE error payload to include rate_limited and retry_after_at, got:\n%s", sseLines)
	}

	// === 5. Admin System Settings (memory_sleep) + User Memory Sleep Manual Run & Runs List ===
	getSetResp, getSetBody := doJSONWithHeaders(t, srv.URL, http.MethodGet, "/v1/admin/settings", adminToken, nil, nil)
	if getSetResp.StatusCode != http.StatusOK || !strings.Contains(string(getSetBody), `"memory_sleep"`) || !strings.Contains(string(getSetBody), `"memory_sleep_status"`) {
		t.Fatalf("GET /v1/admin/settings missing memory_sleep fields: %d %s", getSetResp.StatusCode, string(getSetBody))
	}

	patchSetResp, patchSetBody := doJSONWithHeaders(t, srv.URL, http.MethodPatch, "/v1/admin/settings", adminToken, nil, map[string]any{
		"memory_sleep": map[string]any{
			"enabled":    true,
			"daily_time": "03:30",
		},
	})
	if patchSetResp.StatusCode != http.StatusOK || !strings.Contains(string(patchSetBody), `"03:30"`) {
		t.Fatalf("PATCH /v1/admin/settings memory_sleep failed: %d %s", patchSetResp.StatusCode, string(patchSetBody))
	}

	// Seed two exact duplicate memories for admin user, trigger manual sleep run via REST, verify archived & listed!
	_, _ = st.CreateMemory(ctx, store.Memory{UserID: adminAuth.Data.User.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "喜欢喝乌龙茶", Source: protocol.MemorySourceManual, TokenEstimate: 8, Version: 1})
	_, _ = st.CreateMemory(ctx, store.Memory{UserID: adminAuth.Data.User.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "  喜欢喝乌龙茶  ", Source: protocol.MemorySourceAuto, TokenEstimate: 8, Version: 1})

	runSleepResp, runSleepBody := doJSONWithHeaders(t, srv.URL, http.MethodPost, "/v1/memories/sleep/run", adminToken, nil, nil)
	if runSleepResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/memories/sleep/run failed: %d %s", runSleepResp.StatusCode, string(runSleepBody))
	}
	var sleepRunOut struct {
		Data store.MemorySleepRun `json:"data"`
	}
	_ = json.Unmarshal(runSleepBody, &sleepRunOut)
	if sleepRunOut.Data.Status != store.MemorySleepStatusCompleted || sleepRunOut.Data.ArchivedExact != 1 {
		t.Fatalf("expected completed sleep run with archived_exact=1, got %+v", sleepRunOut.Data)
	}

	listRunsResp, listRunsBody := doJSONWithHeaders(t, srv.URL, http.MethodGet, "/v1/memories/sleep/runs", adminToken, nil, nil)
	if listRunsResp.StatusCode != http.StatusOK || !strings.Contains(string(listRunsBody), sleepRunOut.Data.ID) {
		t.Fatalf("GET /v1/memories/sleep/runs missing run: %d %s", listRunsResp.StatusCode, string(listRunsBody))
	}
}

func waitRunSSE(t *testing.T, baseURL, token, runID string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/v1/runs/"+runID+"/stream", nil)
	if err != nil {
		t.Fatalf("new sse req: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get sse: %v", err)
	}
	defer resp.Body.Close()

	var sb strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		sb.WriteString(scanner.Text())
		sb.WriteByte('\n')
	}
	return sb.String()
}

func waitBotIdle(t *testing.T, st *store.MemoryStore, userID, botID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, err := st.GetBotByID(context.Background(), userID, botID)
		if err == nil && (b.ActiveRunID == nil || *b.ActiveRunID == "") {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for bot %s to become idle", botID)
}

func TestV25A_ScheduledSendUnattendedAndSilentUnreadE2E(t *testing.T) {
	// B-P1-8 & B-P2-8 E2E:
	// 1. Scheduled send executes via SendScheduledMessage with Unattended=true (blocks schedule mutation tools).
	// 2. 1 silent monitoring run + 1 alerting run produces UnreadCount == 1 (zero unread inflation).
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = bus.Close()
		_ = cache.Close()
	})

	var stepMu sync.Mutex
	var stepQueue []llm.FakeStreamStep
	var seenToolNames [][]string
	pushStep := func(step llm.FakeStreamStep) {
		stepMu.Lock()
		stepQueue = append(stepQueue, step)
		stepMu.Unlock()
	}

	fakeProv := llm.NewFakeProvider()
	fakeProv.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		stepMu.Lock()
		defer stepMu.Unlock()
		names := make([]string, 0, len(req.Tools))
		for _, td := range req.Tools {
			names = append(names, td.Name)
		}
		seenToolNames = append(seenToolNames, names)
		if len(stepQueue) > 0 {
			s := stepQueue[0]
			stepQueue = stepQueue[1:]
			return s
		}
		return llm.FakeStreamStep{Chunks: []string{"ok"}}
	}
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrapLegacySendMessageProvider(fakeProv))
	router.SetEmbedder(llm.NewFakeEmbedder(8))

	baseTime := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC) // 15:00 Asia/Shanghai
	clk := newV23Clock(baseTime)

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v25a-e2e-unattended-secret-32b!!",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      200,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "v25unattended@test.local",
		BootstrapAdminPassword: "Password123!",
		BootstrapAdminNickname: "Admin",
		AllowOrigin:            "*",
	}
	a, err := app.NewWithOptions(cfg, st, bus, cache, app.Options{LLMRouter: router})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := a.Bootstrap(ctx); err != nil {
		t.Fatalf("app.Bootstrap: %v", err)
	}
	a.SchedulerSvc.SetClock(clk)
	a.ChatSvc.SetNowFunc(clk.Now)
	a.SleepConsolidator.SetNowFunc(clk.Now)
	a.Worker.SetNowFunc(clk.Now)

	srv := httptest.NewServer(a.Handler())
	defer srv.Close()

	_, _ = st.CreateModel(ctx, store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-v25-unattended",
		DisplayName:     "GPT V25 Unattended",
		SupportsTools:   true,
		ContextWindow:   64000,
		MaxOutputTokens: 2048,
		IsEnabled:       true,
		IsDefault:       true,
	})

	loginResp, loginBody := doJSONWithHeaders(t, srv.URL, http.MethodPost, "/v1/auth/login", "", nil, map[string]any{
		"email":     "v25unattended@test.local",
		"password":  "Password123!",
		"device_id": "dev-v25-unattended",
		"platform":  "macos",
	})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login: %d %s", loginResp.StatusCode, string(loginBody))
	}
	var authOut struct {
		Data struct {
			AccessToken string           `json:"access_token"`
			User        protocol.UserDTO `json:"user"`
		} `json:"data"`
	}
	_ = json.Unmarshal(loginBody, &authOut)
	tok := authOut.Data.AccessToken
	userID := authOut.Data.User.ID

	bootResp, bootBody := doJSONWithHeaders(t, srv.URL, http.MethodGet, "/v1/sync/bootstrap", tok, nil, nil)
	if bootResp.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap: %d %s", bootResp.StatusCode, string(bootBody))
	}
	var bootOut struct {
		Data struct {
			Bots []protocol.BotDTO `json:"bots"`
		} `json:"data"`
	}
	_ = json.Unmarshal(bootBody, &bootOut)
	if len(bootOut.Data.Bots) == 0 {
		t.Fatalf("expected default bot")
	}
	botID := bootOut.Data.Bots[0].ID

	// 1. Trigger a due scheduled send via SchedulerSvc -> must execute with Unattended=true (schedule tools excluded from tool definitions!).
	sendAt := clk.Now().Add(time.Minute)
	putResp, putBody := doJSONWithHeaders(t, srv.URL, http.MethodPut, "/v1/bots/"+botID+"/scheduled-send", tok, nil, map[string]any{
		"content": "继续执行",
		"send_at": sendAt.Format(time.RFC3339),
		"source":  "rate_limit_resume",
	})
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT scheduled-send failed: %d %s", putResp.StatusCode, string(putBody))
	}

	pushStep(llm.FakeStreamStep{Chunks: []string{"已继续完成。"}})
	clk.Set(sendAt.Add(time.Second))
	processed, _, err := a.SchedulerSvc.ProcessDueScheduledSends(ctx)
	if err != nil || processed != 1 {
		t.Fatalf("ProcessDueScheduledSends: processed=%d err=%v", processed, err)
	}
	waitBotIdle(t, st, userID, botID)

	stepMu.Lock()
	if len(seenToolNames) == 0 {
		stepMu.Unlock()
		t.Fatalf("expected LLM call from scheduled send")
	}
	for _, tn := range seenToolNames[0] {
		if strings.Contains(tn, "schedule") {
			stepMu.Unlock()
			t.Fatalf("B-P1-8 violated: unattended scheduled send exposed schedule mutation tool %q", tn)
		}
	}
	stepMu.Unlock()

	// Mark bot read so unread starts at 0 before silent + alert schedule runs.
	msgsNow, _, _, _ := st.ListMessages(ctx, store.MessageListFilter{UserID: userID, BotID: botID, Limit: 50})
	if len(msgsNow) > 0 {
		_, _ = st.MarkBotRead(ctx, userID, botID, msgsNow[len(msgsNow)-1].Seq)
	}

	// 2. Create silent monitoring schedule, run 1 silent turn + 1 alerting turn -> UnreadCount MUST equal 1 (B-P2-8)!
	scResp, scBody := doJSONWithHeaders(t, srv.URL, http.MethodPost, "/v1/schedules", tok, nil, map[string]any{
		"bot_id":              botID,
		"title":               "静默未读测试",
		"instruction":         "巡检集群状态",
		"kind":                protocol.ScheduleKindDaily,
		"time_of_day":         "15:10",
		"timezone":            "Asia/Shanghai",
		"silent_if_no_change": true,
	})
	if scResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/schedules failed: %d %s", scResp.StatusCode, string(scBody))
	}

	// Run 1: wrapped silent tag `<fairy_no_output/>` -> suppressed!
	pushStep(llm.FakeStreamStep{Chunks: []string{"`<fairy_no_output/>`"}})
	clk.Set(time.Date(2026, 12, 26, 7, 10, 5, 0, time.UTC))
	if err := a.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("Tick(silent): %v", err)
	}
	waitBotIdle(t, st, userID, botID)

	bAfterSilent, _ := st.GetBotByID(ctx, userID, botID)
	if bAfterSilent.ToDTO().UnreadCount != 0 {
		t.Fatalf("B-P2-8: expected UnreadCount=0 after silent run, got %d", bAfterSilent.ToDTO().UnreadCount)
	}

	// Run 2 (next day): alerting message -> UnreadCount MUST be exactly 1 (not 2)!
	pushStep(llm.FakeStreamStep{Chunks: []string{"告警：主节点负载过高"}})
	clk.Set(time.Date(2026, 12, 27, 7, 10, 5, 0, time.UTC))
	if err := a.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("Tick(alert): %v", err)
	}
	waitBotIdle(t, st, userID, botID)

	bAfterAlert, _ := st.GetBotByID(ctx, userID, botID)
	if bAfterAlert.ToDTO().UnreadCount != 1 {
		t.Fatalf("B-P2-8: expected UnreadCount=1 after 1 silent run + 1 alert, got %d", bAfterAlert.ToDTO().UnreadCount)
	}

	// 3. B-P1-7 HTTP Retry-After header verification on manual sleep cooldown (2nd POST /v1/memories/sleep/run within 10m).
	resp1, body1 := doJSONWithHeaders(t, srv.URL, http.MethodPost, "/v1/memories/sleep/run", tok, nil, nil)
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("first POST /v1/memories/sleep/run failed: %d %s", resp1.StatusCode, string(body1))
	}

	resp2, body2 := doJSONWithHeaders(t, srv.URL, http.MethodPost, "/v1/memories/sleep/run", tok, nil, nil)
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("B-P1-7: expected 429 on 2nd POST /v1/memories/sleep/run, got %d %s", resp2.StatusCode, string(body2))
	}
	if resp2.Header.Get("Retry-After") == "" {
		t.Fatalf("B-P1-7: expected Retry-After header on 429 manual sleep cooldown")
	}
}
