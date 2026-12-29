package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func sendMsgStepV211(id, content string) llm.FakeStreamStep {
	raw, _ := json.Marshal(map[string]any{"content": content})
	return llm.FakeStreamStep{
		ToolCalls: []llm.ToolCall{{
			ID:        id,
			Name:      agent.ToolNameSendMessage,
			Arguments: raw,
		}},
		Usage: llm.TokenUsage{InputTokens: 40, OutputTokens: 15},
	}
}

func lastMsgWasSendMessageV211(req llm.StreamRequest) bool {
	if len(req.Messages) == 0 {
		return false
	}
	last := req.Messages[len(req.Messages)-1]
	return last.Role == llm.RoleTool && last.ToolResult != nil && last.ToolResult.Name == agent.ToolNameSendMessage
}

func TestV211_AdminSystemPrompt_RBAC_Validation_Pinning_ForceEffective_MultiReplica_AndAudit(t *testing.T) {
	ctx, cancelAll := context.WithCancel(context.Background())
	t.Cleanup(cancelAll)

	sharedStore := store.NewMemoryStore()
	sharedBus := realtime.NewMemoryBus()
	sharedCache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = sharedBus.Close()
		_ = sharedCache.Close()
	})

	var mu sync.Mutex
	var replicaASysPrompts []string
	var replicaBSysPrompts []string

	fpA := llm.NewFakeProvider()
	fpA.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgWasSendMessageV211(req) {
			return llm.FakeStreamStep{}
		}
		mu.Lock()
		replicaASysPrompts = append(replicaASysPrompts, req.SystemPrefix)
		mu.Unlock()
		return sendMsgStepV211("sm-a-"+uuid.NewString()[:6], "Replica A reply")
	}

	fpB := llm.NewFakeProvider()
	fpB.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgWasSendMessageV211(req) {
			return llm.FakeStreamStep{}
		}
		mu.Lock()
		replicaBSysPrompts = append(replicaBSysPrompts, req.SystemPrefix)
		mu.Unlock()
		return sendMsgStepV211("sm-b-"+uuid.NewString()[:6], "Replica B reply")
	}

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v211-admin-prompt-test-jwt-secret-32b!",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        24 * time.Hour,
		LoginRateLimitMax:      100,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		BootstrapAdminNickname: "Owner",
		AllowOrigin:            "*",
	}

	usageA := usage.NewService(sharedStore)
	routerA := llm.NewRouter(sharedStore, usageA, nil)
	routerA.RegisterProvider(protocol.ProviderAnthropic, fpA)
	routerA.SetEmbedder(llm.NewFakeEmbedder(16))
	appA, err := app.NewWithOptions(cfg, sharedStore, sharedBus, sharedCache, app.Options{
		LLMRouter:   routerA,
		ShutdownCtx: ctx,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions A: %v", err)
	}
	if err := appA.Bootstrap(ctx); err != nil {
		t.Fatalf("bootstrap A: %v", err)
	}

	usageB := usage.NewService(sharedStore)
	routerB := llm.NewRouter(sharedStore, usageB, nil)
	routerB.RegisterProvider(protocol.ProviderAnthropic, fpB)
	routerB.SetEmbedder(llm.NewFakeEmbedder(16))
	appB, err := app.NewWithOptions(cfg, sharedStore, sharedBus, sharedCache, app.Options{
		LLMRouter:   routerB,
		ShutdownCtx: ctx,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions B: %v", err)
	}

	tsA := httptest.NewServer(appA.Handler())
	tsB := httptest.NewServer(appB.Handler())
	t.Cleanup(func() {
		tsA.Close()
		tsB.Close()
	})
	envA := &testEnv{app: appA, store: sharedStore, bus: sharedBus, cache: sharedCache, server: tsA}
	envB := &testEnv{app: appB, store: sharedStore, bus: sharedBus, cache: sharedCache, server: tsB}

	ownerToken := envA.loginOwner(t).AccessToken

	// Create default FC model.
	resp, raw := envA.doJSON(t, http.MethodPost, "/v1/admin/models", ownerToken, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
		IsEnabled:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model failed: %d %s", resp.StatusCode, raw)
	}

	// Create a normal approved non-admin user to verify RBAC 403 on all 4 endpoints.
	resp, raw = envA.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "member@fairy.test",
		Password: "MemberPassword123!",
		Nickname: "Member",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register member: %d %s", resp.StatusCode, raw)
	}
	memberID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	resp, raw = envA.doJSON(t, http.MethodPost, "/v1/admin/users/"+memberID+"/approve", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve member: %d %s", resp.StatusCode, raw)
	}
	resp, raw = envA.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "member@fairy.test",
		Password: "MemberPassword123!",
		DeviceID: "member-dev",
		Platform: protocol.PlatformMacOS,
	})
	memberToken := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken

	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/admin/system-prompt", nil},
		{http.MethodPut, "/v1/admin/system-prompt", protocol.UpdateAdminSystemPromptRequest{Template: "hi"}},
		{http.MethodPost, "/v1/admin/system-prompt/preview", protocol.PreviewAdminSystemPromptRequest{Template: "hi"}},
		{http.MethodPost, "/v1/admin/system-prompt/reset", protocol.ResetAdminSystemPromptRequest{}},
	} {
		r, b := envA.doJSON(t, tc.method, tc.path, memberToken, tc.body)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("RBAC failed for non-admin %s %s: got %d %s", tc.method, tc.path, r.StatusCode, b)
		}
	}

	// Capture structured audit logs to verify zero plaintext template leaks (AC #19).
	var auditLogBuf bytes.Buffer
	origLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&auditLogBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(origLogger) })

	// 1. GET /v1/admin/system-prompt returns default template & metadata.
	resp, raw = envA.doJSON(t, http.MethodGet, "/v1/admin/system-prompt", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/admin/system-prompt: %d %s", resp.StatusCode, raw)
	}
	initial := decodeEnvelope[protocol.AdminSystemPromptDTO](t, raw).Data
	if !initial.IsDefault || initial.Template == "" || initial.Version != 0 || len(initial.Placeholders) == 0 {
		t.Fatalf("unexpected initial AdminSystemPromptDTO: %+v", initial)
	}

	// 2. Validation blocker: unknown placeholder -> 400 ERR_VALIDATION.
	resp, raw = envA.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", ownerToken, protocol.UpdateAdminSystemPromptRequest{
		Template: "Hello {{bot_name}} with {{unknown_var}} and send_message",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), string(protocol.ErrValidation)) {
		t.Fatalf("expected 400 ERR_VALIDATION for unknown placeholder, got %d %s", resp.StatusCode, raw)
	}

	// 3. Preview endpoint renders sample vars and flags soft warning when send_message guidance is omitted.
	resp, raw = envA.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/preview", ownerToken, protocol.PreviewAdminSystemPromptRequest{
		Template: "我是 {{bot_name}}，时区 {{timezone}}。",
		BotName:  "测试小仙",
		Timezone: "Asia/Shanghai",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST preview: %d %s", resp.StatusCode, raw)
	}
	prev := decodeEnvelope[protocol.PreviewAdminSystemPromptResponse](t, raw).Data
	if !strings.Contains(prev.Rendered, "测试小仙") || !strings.Contains(prev.Rendered, "Asia/Shanghai") {
		t.Fatalf("unexpected rendered preview: %q", prev.Rendered)
	}
	if len(prev.Validation.Warnings) == 0 {
		t.Fatalf("expected soft warning when send_message guidance is missing in preview")
	}

	// 4. Open a conversation on Bot 1 (pins default template on its open topic segment).
	resp, raw = envA.doJSON(t, http.MethodGet, "/v1/bots", ownerToken, nil)
	bot1 := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots[0]

	sendAndWait := func(env *testEnv, botID, content string) {
		t.Helper()
		r, b := env.doJSON(t, http.MethodPost, "/v1/bots/"+botID+"/messages", ownerToken, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     content,
		})
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("send message to %s failed: %d %s", botID, r.StatusCode, b)
		}
		sr := decodeEnvelope[protocol.SendMessageResponse](t, b).Data
		_ = readAllSSE(t, env.server.URL+"/v1/runs/"+sr.RunID+"/stream", ownerToken, "")
	}

	sendAndWait(envA, bot1.ID, "Bot1 turn 1 before admin update")
	// Warm Replica B's cached admin system prompt provider before Replica A saves.
	resp, raw = envB.doJSON(t, http.MethodPost, "/v1/bots", ownerToken, protocol.CreateBotRequest{Name: "BotB-Warm"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create BotB-Warm: %d %s", resp.StatusCode, raw)
	}
	botWarm := decodeEnvelope[protocol.BotDTO](t, raw).Data
	sendAndWait(envB, botWarm.ID, "Warm replica B cache")

	// 5. PUT /v1/admin/system-prompt (apply_immediately: false) with optimistic locking!
	secretMarkerV1 := "SECRET_PROMPT_MARKER_V1_NEVER_LOG_IN_AUDIT"
	expV0 := initial.Version
	resp, raw = envA.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", ownerToken, protocol.UpdateAdminSystemPromptRequest{
		Template:         "你是 {{bot_name}}。标记：" + secretMarkerV1 + "。请通过 send_message 工具回复用户，并使用 <fairy_status> 汇报状态。",
		ApplyImmediately: false,
		ExpectedVersion:  &expV0,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT v1 failed: %d %s", resp.StatusCode, raw)
	}
	savedV1 := decodeEnvelope[protocol.AdminSystemPromptDTO](t, raw).Data
	if savedV1.Version != 1 || savedV1.ForceEffectiveVersion != 0 || savedV1.IsDefault {
		t.Fatalf("unexpected savedV1: %+v", savedV1)
	}

	// Optimistic lock mismatch (stale expected_version=0) -> 409 ERR_CONFLICT.
	resp, raw = envA.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", ownerToken, protocol.UpdateAdminSystemPromptRequest{
		Template:        "stale update with send_message",
		ExpectedVersion: &expV0,
	})
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), string(protocol.ErrConflict)) {
		t.Fatalf("expected 409 ERR_CONFLICT for stale expected_version, got %d %s", resp.StatusCode, raw)
	}

	// Give pub/sub invalidation a brief moment to reach Replica B (< 5s TTL!).
	time.Sleep(50 * time.Millisecond)

	// 5a. Existing open segment on Bot 1 MUST keep its pinned default snapshot (does NOT contain secretMarkerV1)!
	sendAndWait(envA, bot1.ID, "Bot1 turn 2 keeps pinned default")
	mu.Lock()
	bot1Turn2Prompt := replicaASysPrompts[len(replicaASysPrompts)-1]
	mu.Unlock()
	if strings.Contains(bot1Turn2Prompt, secretMarkerV1) {
		t.Fatalf("AC #17 violated: default mode (apply_immediately=false) mutated existing open segment system prompt!")
	}

	// 5b. Brand-new bot on REPLICA B MUST immediately pick up secretMarkerV1 via hot bus invalidation!
	resp, raw = envB.doJSON(t, http.MethodPost, "/v1/bots", ownerToken, protocol.CreateBotRequest{Name: "BotB-New"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create BotB-New: %d %s", resp.StatusCode, raw)
	}
	botNewOnB := decodeEnvelope[protocol.BotDTO](t, raw).Data
	sendAndWait(envB, botNewOnB.ID, "New bot on Replica B should see V1 immediately")
	mu.Lock()
	replicaBPromptAfterV1 := replicaBSysPrompts[len(replicaBSysPrompts)-1]
	mu.Unlock()
	if !strings.Contains(replicaBPromptAfterV1, secretMarkerV1) {
		t.Fatalf("AC #18 violated: Replica B did not pick up V1 template immediately via hot invalidation! got=%q", replicaBPromptAfterV1)
	}

	// 6. PUT /v1/admin/system-prompt (apply_immediately: true) -> bumps ForceEffectiveVersion -> existing open segment on Bot 1 re-pins immediately!
	markerV2 := "FORCE_EFFECTIVE_MARKER_V2"
	expV1 := savedV1.Version
	resp, raw = envA.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", ownerToken, protocol.UpdateAdminSystemPromptRequest{
		Template:         "你是 {{bot_name}}。强制生效：" + markerV2 + "。请调用 send_message 回复用户，并用 <fairy_status> 提示进度。",
		ApplyImmediately: true,
		ExpectedVersion:  &expV1,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT v2 force-effective failed: %d %s", resp.StatusCode, raw)
	}
	savedV2 := decodeEnvelope[protocol.AdminSystemPromptDTO](t, raw).Data
	if savedV2.Version != 2 || savedV2.ForceEffectiveVersion != 2 {
		t.Fatalf("expected Version=2 ForceEffectiveVersion=2, got %+v", savedV2)
	}
	time.Sleep(50 * time.Millisecond)

	// Existing open segment on Bot 1 (even served by Replica B!) MUST re-pin immediately to markerV2!
	sendAndWait(envB, bot1.ID, "Bot1 turn 3 must re-pin to V2 immediately")
	mu.Lock()
	bot1Turn3Prompt := replicaBSysPrompts[len(replicaBSysPrompts)-1]
	mu.Unlock()
	if !strings.Contains(bot1Turn3Prompt, markerV2) {
		t.Fatalf("AC #17/#18 violated: existing open segment on Replica B did not re-pin on apply_immediately=true! got=%q", bot1Turn3Prompt)
	}

	// 7. AC #19: Structured audit logs MUST record metadata + sha256_prefix ONLY, with ZERO plaintext template leaked!
	logged := auditLogBuf.String()
	if strings.Contains(logged, secretMarkerV1) || strings.Contains(logged, markerV2) {
		t.Fatalf("AC #19 violated: plaintext system prompt leaked into structured audit logs: %s", logged)
	}
	for _, wantField := range []string{`"actor_user_id"`, `"sha256_prefix"`, `"force_effective_version"`, `"apply_immediately"`} {
		if !strings.Contains(logged, wantField) {
			t.Fatalf("expected metadata field %s in system_prompt audit log, got:\n%s", wantField, logged)
		}
	}

	// 8. POST /v1/admin/system-prompt/reset (apply_immediately: true) restores default and invalidates cache.
	resp, raw = envA.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/reset", ownerToken, protocol.ResetAdminSystemPromptRequest{
		ApplyImmediately: true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST reset failed: %d %s", resp.StatusCode, raw)
	}
	resetDTO := decodeEnvelope[protocol.AdminSystemPromptDTO](t, raw).Data
	if !resetDTO.IsDefault || resetDTO.Template != initial.DefaultTemplate {
		t.Fatalf("expected reset to restore default template, got %+v", resetDTO)
	}
	time.Sleep(50 * time.Millisecond)

	sendAndWait(envB, bot1.ID, "Bot1 turn 4 after reset")
	mu.Lock()
	bot1Turn4Prompt := replicaBSysPrompts[len(replicaBSysPrompts)-1]
	mu.Unlock()
	if strings.Contains(bot1Turn4Prompt, markerV2) {
		t.Fatalf("expected reset with apply_immediately=true to clear V2 on Replica B, got %q", bot1Turn4Prompt)
	}
}
