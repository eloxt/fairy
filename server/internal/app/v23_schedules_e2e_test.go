package app_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

type v23ManualClock struct {
	mu sync.RWMutex
	t  time.Time
}

func newV23Clock(t time.Time) *v23ManualClock {
	return &v23ManualClock{t: t.UTC()}
}

func (c *v23ManualClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.t
}

func (c *v23ManualClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t.UTC()
	c.mu.Unlock()
}

func (c *v23ManualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func doJSONWithHeaders(t *testing.T, baseURL, method, path, token string, headers map[string]string, body any) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, baseURL+path, reader)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("http %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, raw
}

func startUserEventsStream(t *testing.T, baseURL, token string) (<-chan protocol.UserEventEnvelope, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/sync/events", nil)
	if err != nil {
		cancel()
		t.Fatalf("new user events req: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("connect /v1/sync/events: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		t.Fatalf("unexpected /v1/sync/events status %d", resp.StatusCode)
	}

	out := make(chan protocol.UserEventEnvelope, 64)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var env protocol.UserEventEnvelope
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &env); err == nil && env.Event != "" {
				select {
				case out <- env:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, cancel
}

func waitForV23UserEvent(t *testing.T, ch <-chan protocol.UserEventEnvelope, eventType protocol.UserEventType, pred func(protocol.UserEventEnvelope) bool) protocol.UserEventEnvelope {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("user event stream closed before receiving %s", eventType)
			}
			if ev.Event == eventType && (pred == nil || pred(ev)) {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for user SSE event %s", eventType)
		}
	}
}

func TestV23_E2E_SchedulesCRUD_Timezone_PendingGuard_Isolation_AndAdminPolicy(t *testing.T) {
	up := newV22MockUpstream(t)
	env, adminToken, defaultBot := newV22TestEnv(t, nil, up, nil)

	clk := newV23Clock(time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC)) // 09:00 Asia/Shanghai
	env.app.SchedulerSvc.SetClock(clk)

	// 1. Register a pending user -> all /v1/schedules routes MUST return 403 ERR_ACCOUNT_PENDING.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "pending-v23@fairy.test",
		Password: "PendingPass123!",
		Nickname: "PendingV23",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register pending: status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "pending-v23@fairy.test",
		Password: "PendingPass123!",
		DeviceID: "dev-p-v23",
		Platform: protocol.PlatformMacOS,
	})
	pendingToken := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken

	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/schedules", nil},
		{http.MethodPost, "/v1/schedules", protocol.CreateScheduleRequest{BotID: defaultBot.ID, Title: "T", Instruction: "I", Kind: protocol.ScheduleKindDaily, TimeOfDay: "08:00"}},
		{http.MethodPatch, "/v1/schedules/00000000-0000-0000-0000-000000000001", protocol.UpdateScheduleRequest{}},
		{http.MethodDelete, "/v1/schedules/00000000-0000-0000-0000-000000000001", nil},
	} {
		r, rb := env.doJSON(t, tc.method, tc.path, pendingToken, tc.body)
		if r.StatusCode != http.StatusForbidden || !strings.Contains(string(rb), string(protocol.ErrAccountPending)) {
			t.Fatalf("expected 403 ERR_ACCOUNT_PENDING on %s %s, got status=%d body=%s", tc.method, tc.path, r.StatusCode, string(rb))
		}
	}

	// 2. Admin GET/PUT /v1/admin/system-settings validates schedule_policy.max_active_per_user (1..200).
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/admin/system-settings", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get admin system-settings: status=%d body=%s", resp.StatusCode, string(raw))
	}
	sysCfg := decodeEnvelope[protocol.SystemSettingsDTO](t, raw).Data
	if sysCfg.SchedulePolicy.MaxActivePerUser != 20 {
		t.Fatalf("expected default schedule_policy.max_active_per_user=20, got %+v", sysCfg.SchedulePolicy)
	}

	// Out-of-range values rejected with 400.
	for _, badCap := range []int{0, 201} {
		r, _ := env.doJSON(t, http.MethodPut, "/v1/admin/system-settings", adminToken, protocol.UpdateSystemSettingsRequest{
			SchedulePolicy: &protocol.SchedulePolicyConfig{MaxActivePerUser: badCap},
		})
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for max_active_per_user=%d, got %d", badCap, r.StatusCode)
		}
	}
	// Set cap to 2 to verify live enforcement.
	resp, raw = env.doJSON(t, http.MethodPut, "/v1/admin/system-settings", adminToken, protocol.UpdateSystemSettingsRequest{
		SchedulePolicy: &protocol.SchedulePolicyConfig{MaxActivePerUser: 2},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put schedule_policy=2 failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 3. Invalid IANA timezone & Cron syntax rejected with HTTP 400.
	resp, _ = doJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/schedules", adminToken, nil, protocol.CreateScheduleRequest{
		BotID:       defaultBot.ID,
		Title:       "Bad TZ",
		Instruction: "Test",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:00",
		Timezone:    "Mars/Phobos",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid IANA timezone, got %d", resp.StatusCode)
	}
	resp, _ = doJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/schedules", adminToken, nil, protocol.CreateScheduleRequest{
		BotID:       defaultBot.ID,
		Title:       "Cron Attempt",
		Instruction: "Test",
		Kind:        protocol.ScheduleKind("*/5 * * * *"),
		TimeOfDay:   "08:00",
		Timezone:    "Asia/Shanghai",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for cron kind, got %d", resp.StatusCode)
	}

	// 4. Create second bot and create 2 schedules (one inherits X-Fairy-Timezone: Asia/Shanghai).
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots", adminToken, protocol.CreateBotRequest{
		Name: "工作助手",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create second bot: status=%d body=%s", resp.StatusCode, string(raw))
	}
	workBot := decodeEnvelope[protocol.BotDTO](t, raw).Data

	resp, raw = doJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/schedules", adminToken,
		map[string]string{protocol.HeaderFairyTimezone: "Asia/Shanghai"},
		protocol.CreateScheduleRequest{
			BotID:       defaultBot.ID,
			Title:       "每日晨报",
			Instruction: "总结今天要做的三件事",
			Kind:        protocol.ScheduleKindDaily,
			TimeOfDay:   "10:00",
		},
	)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule 1: status=%d body=%s", resp.StatusCode, string(raw))
	}
	sc1 := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data
	if sc1.Timezone != "Asia/Shanghai" {
		t.Fatalf("expected inherited X-Fairy-Timezone Asia/Shanghai, got %q", sc1.Timezone)
	}
	wantNext1 := time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC) // 10:00 CST == 02:00 UTC
	if sc1.NextRunAt == nil || !sc1.NextRunAt.Equal(wantNext1) {
		t.Fatalf("expected next_run_at=%v, got %v", wantNext1, sc1.NextRunAt)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/schedules", adminToken, protocol.CreateScheduleRequest{
		BotID:       workBot.ID,
		Title:       "工作日站会提醒",
		Instruction: "准备站会更新",
		Kind:        protocol.ScheduleKindWeekdays,
		TimeOfDay:   "09:30",
		Timezone:    "Asia/Shanghai",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule 2: status=%d body=%s", resp.StatusCode, string(raw))
	}
	sc2 := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data

	// 3rd active schedule hits max_active_per_user=2 -> 400!
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/schedules", adminToken, protocol.CreateScheduleRequest{
		BotID:       workBot.ID,
		Title:       "超额提醒",
		Instruction: "应被拦截",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "12:00",
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when exceeding schedule_policy.max_active_per_user=2, got %d", resp.StatusCode)
	}

	// List all bots vs filtered by bot_id.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/schedules", adminToken, nil)
	allList := decodeEnvelope[protocol.ListSchedulesResponse](t, raw).Data
	if len(allList.Active) != 2 {
		t.Fatalf("expected 2 active schedules across all bots, got %d", len(allList.Active))
	}
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/schedules?bot_id="+workBot.ID, adminToken, nil)
	workList := decodeEnvelope[protocol.ListSchedulesResponse](t, raw).Data
	if len(workList.Active) != 1 || workList.Active[0].ID != sc2.ID {
		t.Fatalf("expected 1 schedule for workBot, got %+v", workList.Active)
	}

	// 5. Cross-user isolation: approve a second active user and verify 404 on admin's schedule.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "other-v23@fairy.test",
		Password: "OtherPass123!",
		Nickname: "OtherV23",
	})
	otherUser := decodeEnvelope[struct {
		User protocol.UserDTO `json:"user"`
	}](t, raw).Data.User
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+otherUser.ID+"/approve", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve other user status=%d", resp.StatusCode)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "other-v23@fairy.test",
		Password: "OtherPass123!",
		DeviceID: "dev-other",
		Platform: protocol.PlatformMacOS,
	})
	otherToken := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken

	newTitle := "Hacked"
	rPatch, _ := env.doJSON(t, http.MethodPatch, "/v1/schedules/"+sc1.ID, otherToken, protocol.UpdateScheduleRequest{Title: &newTitle})
	if rPatch.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on cross-user PATCH schedule, got %d", rPatch.StatusCode)
	}
	rDel, _ := env.doJSON(t, http.MethodDelete, "/v1/schedules/"+sc1.ID, otherToken, nil)
	if rDel.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on cross-user DELETE schedule, got %d", rDel.StatusCode)
	}

	// 6. Pause & resume via PATCH, and verify Bot delete cascades workBot's schedule.
	paused := protocol.ScheduleStatusPaused
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/schedules/"+sc1.ID, adminToken, protocol.UpdateScheduleRequest{Status: &paused})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pause sc1: status=%d body=%s", resp.StatusCode, string(raw))
	}
	if pausedDTO := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data; pausedDTO.Status != protocol.ScheduleStatusPaused || pausedDTO.NextRunAt != nil {
		t.Fatalf("expected paused with nil next_run_at, got %+v", pausedDTO)
	}

	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/bots/"+workBot.ID, adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete workBot status=%d", resp.StatusCode)
	}
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/schedules", adminToken, nil)
	afterBotDel := decodeEnvelope[protocol.ListSchedulesResponse](t, raw).Data
	if len(afterBotDel.Active) != 0 || len(afterBotDel.Paused) != 1 || afterBotDel.Paused[0].ID != sc1.ID {
		t.Fatalf("expected workBot schedule cascaded on bot delete, got active=%d paused=%d", len(afterBotDel.Active), len(afterBotDel.Paused))
	}

	// Delete sc1 explicitly.
	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/schedules/"+sc1.ID, adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete sc1 status=%d", resp.StatusCode)
	}
}

func TestV23_E2E_BuiltinChatTools_NoApprovalCard_AndSSESync(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, token, bot := newV22TestEnv(t, fp, up, nil)

	clk := newV23Clock(time.Date(2026, 8, 10, 1, 0, 0, 0, time.UTC))
	env.app.SchedulerSvc.SetClock(clk)

	// Subscribe to /v1/sync/events to verify real-time schedule_updated SSE broadcasts.
	userEvents, cancelEvents := startUserEventsStream(t, env.server.URL, token)
	defer cancelEvents()

	var (
		createdScheduleID string
		mu                sync.Mutex
		sawOrderedTools   bool
	)

	fp.Handler = func(_ context.Context, req llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		switch callIdx {
		case 0:
			// Verify all 4 built-in schedule tools are registered in deterministic order (Prompt Caching stability).
			var schedNames []string
			for _, td := range req.Tools {
				if strings.HasPrefix(td.Name, "schedule_") {
					schedNames = append(schedNames, td.Name)
				}
			}
			expected := []string{"schedule_create", "schedule_delete", "schedule_list", "schedule_update"}
			if len(schedNames) == len(expected) {
				ok := true
				for i := range expected {
					if schedNames[i] != expected[i] {
						ok = false
					}
				}
				sawOrderedTools = ok
			}
			// Create schedule without explicit timezone -> must inherit X-Fairy-Timezone: Asia/Shanghai!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_create",
					Name:      "schedule_create",
					Arguments: json.RawMessage(`{"title":"喝水提醒","instruction":"提醒我起来喝一杯水","kind":"daily","time_of_day":"15:00"}`),
				}},
			}
		case 1:
			// Extract schedule_id from tool result message, then invoke schedule_list.
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.CallID == "tc_create" {
					var parsed struct {
						Schedule protocol.ScheduleDTO `json:"schedule"`
					}
					if json.Unmarshal([]byte(m.ToolResult.Content), &parsed) == nil && parsed.Schedule.ID != "" {
						mu.Lock()
						createdScheduleID = parsed.Schedule.ID
						mu.Unlock()
					}
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_list",
					Name:      "schedule_list",
					Arguments: json.RawMessage(`{"scope":"bot"}`),
				}},
			}
		case 2:
			mu.Lock()
			sid := createdScheduleID
			mu.Unlock()
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_update",
					Name:      "schedule_update",
					Arguments: json.RawMessage(`{"schedule_id":"` + sid + `","time_of_day":"16:30"}`),
				}},
			}
		case 3:
			mu.Lock()
			sid := createdScheduleID
			mu.Unlock()
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "tc_delete",
					Name:      "schedule_delete",
					Arguments: json.RawMessage(`{"schedule_id":"` + sid + `"}`),
				}},
			}
		default:
			return llm.FakeStreamStep{Chunks: []string{"已帮你完成提醒的创建、查看、改期和删除。"}}
		}
	}

	resp, raw := doJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token,
		map[string]string{protocol.HeaderFairyTimezone: "Asia/Shanghai"},
		protocol.SendMessageRequest{Content: "每天下午三点提醒我喝水，再帮我改成四点半，最后删掉测试"},
	)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send chat: status=%d body=%s", resp.StatusCode, string(raw))
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	runEvents := readRunSSEEvents(t, env.server.URL, token, sendResp.RunID)

	if !sawOrderedTools {
		t.Fatal("expected deterministic sorted schedule tools in LLM tool definitions")
	}
	// Verify ZERO approval_required events were emitted (built-in schedule tools never need external approval cards).
	for _, ev := range runEvents {
		if ev.Event == protocol.SSEEventApprovalRequired {
			t.Fatalf("built-in schedule tool MUST NOT trigger external write approval card: %+v", ev)
		}
	}

	// Verify schedule_updated SSE events arrived on /v1/sync/events (create with Asia/Shanghai, update to 16:30, delete=true).
	evCreate := waitForV23UserEvent(t, userEvents, protocol.UserEventScheduleUpdated, func(e protocol.UserEventEnvelope) bool {
		b, _ := json.Marshal(e.Data)
		var d protocol.ScheduleUpdatedEventData
		_ = json.Unmarshal(b, &d)
		return !d.Deleted && d.Schedule != nil && d.Schedule.TimeOfDay == "15:00"
	})
	bCreate, _ := json.Marshal(evCreate.Data)
	var dCreate protocol.ScheduleUpdatedEventData
	_ = json.Unmarshal(bCreate, &dCreate)
	if dCreate.Schedule.Timezone != "Asia/Shanghai" {
		t.Fatalf("expected chat schedule_create to inherit Asia/Shanghai, got %q", dCreate.Schedule.Timezone)
	}

	waitForV23UserEvent(t, userEvents, protocol.UserEventScheduleUpdated, func(e protocol.UserEventEnvelope) bool {
		b, _ := json.Marshal(e.Data)
		var d protocol.ScheduleUpdatedEventData
		_ = json.Unmarshal(b, &d)
		return !d.Deleted && d.Schedule != nil && d.Schedule.TimeOfDay == "16:30"
	})
	waitForV23UserEvent(t, userEvents, protocol.UserEventScheduleUpdated, func(e protocol.UserEventEnvelope) bool {
		b, _ := json.Marshal(e.Data)
		var d protocol.ScheduleUpdatedEventData
		_ = json.Unmarshal(b, &d)
		return d.Deleted && d.ScheduleID == dCreate.ScheduleID
	})
}

func TestV23_E2E_UnattendedExecution_ReadAuto_WriteForces2hApproval_AndUsageBilling(t *testing.T) {
	ctx := context.Background()
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, token, bot := newV22TestEnv(t, fp, up, nil)

	// Set non-zero micro-USD pricing on the default model to verify exact scheduled_run billing.
	models, err := env.store.ListModels(ctx, false)
	if err != nil || len(models) == 0 {
		t.Fatalf("list models: %v", err)
	}
	mod := models[0]
	mod.PriceInputMicros = 3_000_000   // $3 / 1M input tokens
	mod.PriceOutputMicros = 15_000_000 // $15 / 1M output tokens
	if _, err := env.store.UpdateModel(ctx, mod); err != nil {
		t.Fatalf("update model pricing: %v", err)
	}

	// Connect Google OAuth (Calendar + Gmail) via admin settings + OAuth start/callback.
	resp, raw := env.doJSON(t, http.MethodPut, "/v1/admin/connections/oauth-apps/google", token, protocol.UpsertOAuthAppRequest{
		ClientID:     "google-client-id-v23",
		ClientSecret: "google-client-secret-v23",
		IsEnabled:    true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("config google oauth app: status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/connectors/oauth/google_all/start", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start google oauth: status=%d body=%s", resp.StatusCode, string(raw))
	}
	authURLStr := decodeEnvelope[protocol.StartOAuthResponse](t, raw).Data.AuthorizeURL
	parsedURL, _ := url.Parse(authURLStr)
	state := parsedURL.Query().Get("state")
	cbResp, err := http.Get(env.server.URL + "/v1/oauth/callback/google?code=v23-code&state=" + url.QueryEscape(state))
	if err != nil || cbResp.StatusCode != http.StatusOK {
		t.Fatalf("oauth callback failed: err=%v resp=%v", err, cbResp)
	}
	cbResp.Body.Close()

	// Subscribe to /v1/sync/events for schedule_triggered verification.
	userEvents, cancelEvents := startUserEventsStream(t, env.server.URL, token)
	defer cancelEvents()

	clk := newV23Clock(time.Date(2026, 9, 1, 7, 50, 0, 0, time.UTC))
	env.app.SchedulerSvc.SetClock(clk)

	// Create a daily 08:00 UTC schedule.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/schedules", token, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "每日日程同步",
		Instruction: "查看今天的 Google 日历并把摘要发给团队邮箱",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:00",
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule: status=%d body=%s", resp.StatusCode, string(raw))
	}
	sc := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data

	// Script unattended turn:
	// Step 0: read-only google_calendar_list_events (MUST auto-execute!).
	// Step 1: write gmail_send_message (MUST NOT execute silently; MUST produce 2-hour approval card!).
	// Step 2: after user approves -> final summary.
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		switch callIdx {
		case 0:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sched_cal_read",
					Name:      "google_calendar_list_events",
					Arguments: json.RawMessage(`{"max_results":5}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 1000, OutputTokens: 200},
			}
		case 1:
			return llm.FakeStreamStep{
				Chunks: []string{"已查看今日日历（含产品周会），请确认是否发送以下邮件摘要："},
				ToolCalls: []llm.ToolCall{{
					ID:        "sched_gmail_send",
					Name:      "gmail_send_message",
					Arguments: json.RawMessage(`{"to":"team@example.com","subject":"今日日程摘要","body":"10:00 产品周会"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 1200, OutputTokens: 300},
			}
		default:
			return llm.FakeStreamStep{
				Chunks: []string{"已按你的确认将今日日程摘要发送给团队。"},
				Usage:  llm.TokenUsage{InputTokens: 1500, OutputTokens: 200},
			}
		}
	}

	// Advance clock to 08:00:05 UTC and run scheduler tick.
	clk.Set(time.Date(2026, 9, 1, 8, 0, 5, 0, time.UTC))
	if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("scheduler tick: %v", err)
	}

	// 1. Read tool executed automatically; write tool strictly blocked!
	if up.calListCount.Load() != 1 {
		t.Fatalf("expected unattended read tool google_calendar_list_events to auto-execute once, got %d", up.calListCount.Load())
	}
	if up.gmailSendCount.Load() != 0 {
		t.Fatalf("UNATTENDED WRITE RED LINE VIOLATED: gmail_send_message executed %d times without approval!", up.gmailSendCount.Load())
	}

	// 2. Verify schedule_triggered SSE event arrived with approval_id.
	trigEv := waitForV23UserEvent(t, userEvents, protocol.UserEventScheduleTriggered, func(e protocol.UserEventEnvelope) bool {
		b, _ := json.Marshal(e.Data)
		var d protocol.ScheduleTriggeredEventData
		_ = json.Unmarshal(b, &d)
		return d.ScheduleID == sc.ID && d.ApprovalID != nil && *d.ApprovalID != ""
	})
	bTrig, _ := json.Marshal(trigEv.Data)
	var trigData protocol.ScheduleTriggeredEventData
	_ = json.Unmarshal(bTrig, &trigData)
	approvalID := *trigData.ApprovalID

	// 3. Verify approval record has source="scheduled" and 2-hour (120m) expiry TTL!
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list messages: status=%d body=%s", resp.StatusCode, string(raw))
	}
	msgs := decodeEnvelope[struct {
		Messages []protocol.MessageDTO `json:"messages"`
	}](t, raw).Data.Messages
	var foundApproval *protocol.ToolApprovalDTO
	for _, m := range msgs {
		for i := range m.Approvals {
			if m.Approvals[i].ID == approvalID {
				cp := m.Approvals[i]
				foundApproval = &cp
			}
		}
	}
	if foundApproval == nil {
		t.Fatalf("expected approval %s attached to scheduled assistant message", approvalID)
	}
	if foundApproval.Source != protocol.ToolApprovalSourceScheduled {
		t.Fatalf("expected approval source='scheduled', got %q", foundApproval.Source)
	}
	ttl := foundApproval.ExpiresAt.Sub(foundApproval.CreatedAt)
	if ttl < 119*time.Minute || ttl > 121*time.Minute {
		t.Fatalf("expected scheduled approval TTL ~2h (120m), got %v", ttl)
	}

	// 4. User approves -> Gmail send executes once and run finishes cleanly!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+approvalID+"/approve", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve scheduled write: status=%d body=%s", resp.StatusCode, string(raw))
	}
	approveRes := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if approveRes.RunID != "" {
		_ = readRunSSEEvents(t, env.server.URL, token, approveRes.RunID)
	}
	if up.gmailSendCount.Load() != 1 {
		t.Fatalf("expected gmail_send_message to execute once after user approval, got %d", up.gmailSendCount.Load())
	}

	// 5. Verify GET /v1/admin/usage aggregates scheduled_run under pure micro-USD.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/admin/usage?period=all_time", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin usage: status=%d body=%s", resp.StatusCode, string(raw))
	}
	adminUsage := decodeEnvelope[protocol.AdminUsageResponse](t, raw).Data
	var foundGroup, foundType bool
	for _, g := range adminUsage.ByCallGroup {
		if g.Group == protocol.CallGroupScheduled && g.Summary.RequestCount >= 2 && g.Summary.CostUSDMicros > 0 {
			foundGroup = true
		}
	}
	for _, ct := range adminUsage.ByCallType {
		if ct.CallType == protocol.CallTypeScheduledRun && ct.Summary.RequestCount >= 2 && ct.Summary.CostUSDMicros > 0 {
			foundType = true
		}
	}
	if !foundGroup || !foundType {
		t.Fatalf("expected scheduled_run in admin usage breakdown, got groups=%+v types=%+v", adminUsage.ByCallGroup, adminUsage.ByCallType)
	}
}

func TestV23_E2E_SingleFlightBusyConflict_CatchupMatrix_And3FailureAutoPause(t *testing.T) {
	ctx := context.Background()
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, token, bot := newV22TestEnv(t, fp, up, nil)

	clk := newV23Clock(time.Date(2026, 10, 1, 7, 50, 0, 0, time.UTC))
	env.app.SchedulerSvc.SetClock(clk)

	// --- Part A: Single-flight busy conflict E2E ---
	liveStarted := make(chan struct{})
	var liveStartedOnce sync.Once
	releaseLive := make(chan struct{})
	var failLLM atomic.Bool
	var llmCalls atomic.Int32

	fp.Handler = func(callCtx context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		llmCalls.Add(1)
		// Detect live chat turn (only inspect the newest user message, not prior timeline history).
		if len(req.Messages) > 0 && strings.Contains(req.Messages[len(req.Messages)-1].Content, "正在进行长对话") {
			liveStartedOnce.Do(func() { close(liveStarted) })
			select {
			case <-releaseLive:
			case <-callCtx.Done():
			}
			return llm.FakeStreamStep{Chunks: []string{"实时对话已完成"}}
		}
		if failLLM.Load() {
			return llm.FakeStreamStep{Err: errors.New("simulated LLM outage 503")}
		}
		return llm.FakeStreamStep{Chunks: []string{"定时晨报送达"}}
	}

	// Create daily 08:00 schedule.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/schedules", token, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "单飞测试晨报",
		Instruction: "汇总进展",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:00",
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule: status=%d body=%s", resp.StatusCode, string(raw))
	}
	dailySc := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data

	// Start live user chat holding the bot single-flight lock.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "正在进行长对话，先别打断",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start live chat: status=%d body=%s", resp.StatusCode, string(raw))
	}
	liveRunID := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID
	<-liveStarted

	// Schedule becomes due while live chat holds single-flight lock -> must backoff smoothly!
	clk.Set(time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC))
	if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("tick during busy: %v", err)
	}
	runs, _ := env.store.ListScheduleRuns(ctx, dailySc.ID, 5)
	if len(runs) != 1 || runs[0].Status != protocol.ScheduleRunStatusQueued || runs[0].BackoffAttempts != 1 {
		t.Fatalf("expected schedule_run backed off to queued (attempts=1), got %+v", runs)
	}

	// Release live chat and wait for SSE stream to finish.
	close(releaseLive)
	_ = readRunSSEEvents(t, env.server.URL, token, liveRunID)

	// Advance clock past 15s backoff -> scheduled run now succeeds!
	clk.Advance(16 * time.Second)
	if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("tick after idle: %v", err)
	}
	runs, _ = env.store.ListScheduleRuns(ctx, dailySc.ID, 5)
	if runs[0].Status != protocol.ScheduleRunStatusSucceeded {
		t.Fatalf("expected succeeded after live chat finished, got %s", runs[0].Status)
	}

	// --- Part B: Restart catch-up matrix E2E (once 15m..24h late notice w/ 0 LLM calls, once >24h silent) ---
	onceLateAt := clk.Now().Add(time.Hour) // 09:00:16 UTC == 17:00 CST
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/schedules", token, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "提交报销单",
		Instruction: "别忘了提交本月报销单",
		Kind:        protocol.ScheduleKindOnce,
		RunAt:       &onceLateAt,
		Timezone:    "Asia/Shanghai",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create once late: status=%d body=%s", resp.StatusCode, string(raw))
	}
	onceLateSc := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data

	// Simulate outage: jump 2 hours past onceLateAt -> onceLate gets gentle late notice (0 LLM calls).
	callsBeforeCatchup := llmCalls.Load()
	clk.Set(onceLateAt.Add(2 * time.Hour))
	if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("catchup tick 1: %v", err)
	}
	if llmCalls.Load() != callsBeforeCatchup {
		t.Fatalf("expected 0 LLM calls during 15m..24h late notice catchup, got delta=%d", llmCalls.Load()-callsBeforeCatchup)
	}

	// Verify gentle late notice appeared in bot timeline messages.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages", token, nil)
	msgs := decodeEnvelope[struct {
		Messages []protocol.MessageDTO `json:"messages"`
	}](t, raw).Data.Messages
	foundLateNotice := false
	for _, m := range msgs {
		if strings.Contains(m.Content, "原定 17:00 的提醒因服务维护未能准点送达：别忘了提交本月报销单") {
			foundLateNotice = true
		}
	}
	if !foundLateNotice {
		t.Fatalf("expected gentle late notice in bot timeline for schedule %s", onceLateSc.ID)
	}

	// Now create another once schedule and jump >24h past it -> strictly silent (0 LLM calls, 0 messages).
	silentAt := clk.Now().Add(time.Hour)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/schedules", token, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "静默过期测试",
		Instruction: "这条绝对不能出现在时间线上",
		Kind:        protocol.ScheduleKindOnce,
		RunAt:       &silentAt,
		Timezone:    "UTC",
	})
	silentSc := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data

	callsBeforeSilent := llmCalls.Load()
	clk.Set(silentAt.Add(26 * time.Hour))
	if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("catchup silent tick: %v", err)
	}
	if llmCalls.Load() != callsBeforeSilent {
		t.Fatalf("expected 0 LLM calls for >24h missed once schedule")
	}
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages", token, nil)
	msgs = decodeEnvelope[struct {
		Messages []protocol.MessageDTO `json:"messages"`
	}](t, raw).Data.Messages
	for _, m := range msgs {
		if strings.Contains(m.Content, "这条绝对不能出现在时间线上") {
			t.Fatalf(">24h missed once schedule MUST remain silent, found message: %q", m.Content)
		}
	}
	silentUpdated, _ := env.store.GetScheduleByIDInternal(ctx, silentSc.ID)
	if silentUpdated.Status != protocol.ScheduleStatusCompleted {
		t.Fatalf("expected >24h once schedule marked completed, got %s", silentUpdated.Status)
	}

	// --- Part C: 3 consecutive LLM failures auto-pause + timeline notice + re-enable reset ---
	failLLM.Store(true)
	// Align dailySc to next 3 daily triggers cleanly by inspecting its current NextRunAt.
	for attempt := 1; attempt <= 3; attempt++ {
		cur, err := env.store.GetScheduleByIDInternal(ctx, dailySc.ID)
		if err != nil || cur.NextRunAt == nil {
			t.Fatalf("attempt %d: expected active dailySc with next_run_at, got %+v err=%v", attempt, cur, err)
		}
		clk.Set(cur.NextRunAt.Add(5 * time.Second))
		if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
			t.Fatalf("failure tick %d: %v", attempt, err)
		}
	}

	pausedSc, _ := env.store.GetScheduleByIDInternal(ctx, dailySc.ID)
	if pausedSc.Status != protocol.ScheduleStatusPaused || pausedSc.ConsecutiveFailures != 3 {
		t.Fatalf("expected dailySc auto-paused after 3 failures, got status=%s failures=%d", pausedSc.Status, pausedSc.ConsecutiveFailures)
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages", token, nil)
	msgs = decodeEnvelope[struct {
		Messages []protocol.MessageDTO `json:"messages"`
	}](t, raw).Data.Messages
	foundAutoPauseNotice := false
	for _, m := range msgs {
		if strings.Contains(m.Content, "单飞测试晨报") && strings.Contains(m.Content, "已自动暂停") {
			foundAutoPauseNotice = true
		}
	}
	if !foundAutoPauseNotice {
		t.Fatalf("expected auto-pause notice in bot timeline")
	}

	// Re-enable via REST PATCH -> consecutive_failures resets to 0 and next_run_at recomputed.
	active := protocol.ScheduleStatusActive
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/schedules/"+dailySc.ID, token, protocol.UpdateScheduleRequest{
		Status: &active,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-enable dailySc: status=%d body=%s", resp.StatusCode, string(raw))
	}
	reenabled := decodeEnvelope[protocol.ScheduleDTO](t, raw).Data
	if reenabled.Status != protocol.ScheduleStatusActive || reenabled.ConsecutiveFailures != 0 || reenabled.NextRunAt == nil {
		t.Fatalf("expected reset active schedule on re-enable, got %+v", reenabled)
	}
}
