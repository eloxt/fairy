package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV25_FullStackE2E_RunFinishedReason_Recovery_QuickChat_AndTenantIsolation(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = bus.Close()
		_ = cache.Close()
	})

	fakeProv := llm.NewFakeProvider()
	fakeProv.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "当前窗口上下文") {
				return llm.FakeStreamStep{Chunks: []string{"已收到悬浮窗上下文回复"}}
			}
		}
		return llm.FakeStreamStep{Chunks: []string{"你好，这是 V2.5 完整链路回复。"}}
	}
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrapLegacySendMessageProvider(fakeProv))
	router.SetEmbedder(llm.NewFakeEmbedder(8))

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-v25-e2e-secret-key-0123456789-32b",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      200,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner-v25@fairy.local",
		BootstrapAdminPassword: "Password123!",
		BootstrapAdminNickname: "Owner",
		AllowOrigin:            "*",
	}
	application, err := app.NewWithOptions(cfg, st, bus, cache, app.Options{LLMRouter: router})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := application.Bootstrap(ctx); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	srv := httptest.NewServer(application.Handler())
	defer srv.Close()

	doJSON := func(method, path, token string, body any) (*http.Response, map[string]any) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, srv.URL+path, rdr)
		if err != nil {
			t.Fatalf("NewRequest %s %s: %v", method, path, err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("Do %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	// 1. Login as bootstrapped Owner and configure default chat model.
	resp, loginBody := doJSON(http.MethodPost, "/v1/auth/login", "", map[string]any{
		"email":     cfg.BootstrapAdminEmail,
		"password":  cfg.BootstrapAdminPassword,
		"device_id": "dev-owner",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner login failed: %d %v", resp.StatusCode, loginBody)
	}
	loginData := loginBody["data"].(map[string]any)
	ownerToken := loginData["access_token"].(string)
	ownerUser := loginData["user"].(map[string]any)
	ownerID := ownerUser["id"].(string)

	// Add and activate default chat model.
	t.Setenv("OPENAI_API_KEY", "sk-test-fake")
	resp, modelBody := doJSON(http.MethodPost, "/v1/admin/models", ownerToken, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "fake-gpt-v25",
		APIKeyRef:       "ENV:OPENAI_API_KEY",
		DisplayName:     "Fake GPT V2.5",
		SupportsTools:   true,
		ContextWindow:   128000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
		IsEnabled:       true,
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("create default model failed: %d %v", resp.StatusCode, modelBody)
	}

	// Fetch owner's default Fairy bot via bootstrap.
	resp, bootBody := doJSON(http.MethodGet, "/v1/sync/bootstrap", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap failed: %d %v", resp.StatusCode, bootBody)
	}
	bots := bootBody["data"].(map[string]any)["bots"].([]any)
	if len(bots) == 0 {
		t.Fatal("expected default Fairy bot")
	}
	botID := bots[0].(map[string]any)["id"].(string)

	// 2. Subscribe to Owner realtime events, send a QuickChat ephemeral context message,
	//    and verify UserEventRunFinished carries Reason == "completed".
	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(ownerID))
	if err != nil {
		t.Fatalf("subscribe bus: %v", err)
	}
	defer func() { _ = sub.Close() }()
	evCh := sub.Messages()

	resp, sendBody := doJSON(http.MethodPost, "/v1/bots/"+botID+"/messages", ownerToken, map[string]any{
		"client_msg_id": uuid.NewString(),
		"content":       "总结当前页面",
		"ephemeral_context": map[string]any{
			"app_name":      "Safari",
			"window_title":  "Fairy Release Notes",
			"selected_text": "自动更新已就绪",
		},
	})
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusAccepted {
		t.Fatalf("send message failed: %d %v", resp.StatusCode, sendBody)
	}

	gotCompletedReason := false
	deadline := time.After(3 * time.Second)
waitDone:
	for {
		select {
		case raw := <-evCh:
			var env protocol.UserEventEnvelope
			if json.Unmarshal(raw, &env) == nil && env.Event == protocol.UserEventRunFinished {
				b, _ := json.Marshal(env.Data)
				var d protocol.RunFinishedEventData
				if json.Unmarshal(b, &d) == nil && d.BotID == botID && d.Reason == protocol.RunFinishedReasonCompleted {
					gotCompletedReason = true
					break waitDone
				}
			}
		case <-deadline:
			break waitDone
		}
	}
	if !gotCompletedReason {
		t.Fatal("expected real turn to emit UserEventRunFinished with reason='completed'")
	}

	// Verify persisted user message never saved ephemeral_context text to DB.
	resp, listBody := doJSON(http.MethodGet, "/v1/bots/"+botID+"/messages?limit=20", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list messages failed: %d", resp.StatusCode)
	}
	rawList, _ := json.Marshal(listBody)
	if strings.Contains(string(rawList), "Fairy Release Notes") {
		t.Fatalf("ephemeral_context must never persist into DB message history: %s", string(rawList))
	}

	// 3. Simulate server crash (stale active_run_id + empty streaming message) and run RunStartupRecovery.
	staleRun := uuid.NewString()
	_ = st.UpdateBotActiveRun(ctx, ownerID, botID, &staleRun)
	ghostMsg, _ := st.CreateMessage(ctx, store.Message{
		ID:      uuid.NewString(),
		BotID:   botID,
		UserID:  ownerID,
		Role:    protocol.MessageRoleAssistant,
		Status:  protocol.MessageStatusStreaming,
		Content: "",
	})
	rep, err := application.RunStartupRecoveryAt(ctx, time.Now().UTC().Add(3*time.Minute))
	if err != nil {
		t.Fatalf("RunStartupRecovery: %v", err)
	}
	if rep.DeletedEmptyStreaming < 1 || rep.ClearedActiveRuns < 1 {
		t.Fatalf("expected startup recovery to clean ghost streaming msg and active run, got %+v", rep)
	}
	if _, err := st.GetMessageByID(ctx, ownerID, botID, ghostMsg.ID); err == nil {
		t.Fatal("expected ghost streaming message to be deleted by startup recovery")
	}

	// 4. Multi-tenant isolation: create a second active user and verify 404/403 accessing Owner's bot.
	_, regBody := doJSON(http.MethodPost, "/v1/auth/register", "", map[string]any{
		"email":    "tenant-b@fairy.local",
		"password": "Password123!",
		"nickname": "TenantB",
	})
	userBID := regBody["data"].(map[string]any)["user"].(map[string]any)["id"].(string)
	_, _ = doJSON(http.MethodPost, "/v1/admin/users/"+userBID+"/approve", ownerToken, map[string]any{})
	_, loginB := doJSON(http.MethodPost, "/v1/auth/login", "", map[string]any{
		"email":     "tenant-b@fairy.local",
		"password":  "Password123!",
		"device_id": "dev-b",
	})
	tokenB := loginB["data"].(map[string]any)["access_token"].(string)

	isoResp, _ := doJSON(http.MethodGet, "/v1/bots/"+botID+"/messages", tokenB, nil)
	if isoResp.StatusCode != http.StatusNotFound && isoResp.StatusCode != http.StatusForbidden {
		t.Fatalf("tenant B must not read owner's bot messages, got http %d", isoResp.StatusCode)
	}
}
