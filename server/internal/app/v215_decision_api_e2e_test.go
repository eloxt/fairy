package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

func TestV215_DecisionAPI_EndToEndConfigTestRoutingUsageAndDeleteCompat(t *testing.T) {
	ctx := context.Background()
	startTime := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	clk := newV29FakeClock(startTime)

	// Real local mock OpenAI Decisions upstream server
	var decisionHits atomic.Int32
	decisionUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/decisions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-e2e-decision-live-8888" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		decisionHits.Add(1)

		// Distinguish test probe ("1 + 1 = 2") from idle topic routing ("related")
		if inputStr, _ := body["input"].(string); strings.Contains(inputStr, "1 + 1 = 2") {
			_, _ = w.Write([]byte(`{"answers":[{"name":"is_true","type":"predicate","choice":"true","probability":0.99}],"usage":{"input_tokens":30}}`))
			return
		}
		// Topic routing decision -> unrelated (0.18 < 0.70 -> SPLIT)
		_, _ = w.Write([]byte(`{"answers":[{"name":"related","type":"predicate","choice":"false","probability":0.18}],"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":200}}}`))
	}))
	defer decisionUpstream.Close()

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v215-e2e-jwt-secret-key-32-bytes-ok!",
		AccessTokenTTL:         24 * time.Hour,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      200,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		BootstrapAdminNickname: "FairyOwner",
		AllowOrigin:            "*",
	}
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		return llm.FakeStreamStep{
			Chunks: []string{"收到，已完成处理。"},
			Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
		}
	}
	usageSvc := usage.NewService(memStore)
	router := llm.NewRouter(memStore, usageSvc, nil)
	router.SetSecretKey(cfg.JWTSecret)
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)

	decClient := llm.NewHTTPDecisionClient(llm.WithDecisionHTTPClient(decisionUpstream.Client()))

	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter:      router,
		DecisionClient: decClient,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	application.ChatSvc.SetNowFunc(clk.Now)
	application.Assembler.SetNowFunc(clk.Now)
	application.Worker.SetNowFunc(clk.Now)
	application.SchedulerSvc.SetNowFunc(clk.Now)

	if err := application.Bootstrap(ctx); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	ts := httptest.NewServer(application.Handler())
	defer func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	}()

	env := &testEnv{app: application, store: memStore, bus: memBus, cache: memCache, server: ts}
	ownerAuth := env.loginOwner(t)

	// Seed main chat model + backup model (that also has a residual decision_model_id setting).
	mainModel, _ := memStore.CreateModel(ctx, store.Model{
		ID:                "v215-main",
		Provider:          protocol.ProviderAnthropic,
		ProviderModelID:   "claude-sonnet-4",
		DisplayName:       "Claude Sonnet 4",
		ContextWindow:     200000,
		MaxOutputTokens:   4096,
		PriceInputMicros:  3_000_000,
		PriceOutputMicros: 15_000_000,
		IsEnabled:         true,
		IsDefault:         true,
	})
	rawMain, _ := json.Marshal(mainModel.ID)
	_, _ = memStore.SetSetting(ctx, "default_chat_model_id", rawMain)

	legacyDecModel, _ := memStore.CreateModel(ctx, store.Model{
		ID:              "v215-legacy-dec",
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "old-jev",
		DisplayName:     "Old Jev",
		IsEnabled:       false,
	})
	rawLeg, _ := json.Marshal(legacyDecModel.ID)
	_, _ = memStore.SetSetting(ctx, store.SettingKeyDecisionModelID, rawLeg)

	// 1. AC-11: Legacy PATCH /v1/admin/settings with decision_model_id succeeds 200, and DELETE ignores residual decision_model_id!
	resp, rawPatch := env.doJSON(t, http.MethodPatch, "/v1/admin/settings", ownerAuth.AccessToken, map[string]any{
		"decision_model_id": legacyDecModel.ID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("legacy PATCH /v1/admin/settings expected 200, got %d: %s", resp.StatusCode, string(rawPatch))
	}
	resp, rawDel := env.doJSON(t, http.MethodDelete, "/v1/admin/models/"+legacyDecModel.ID, ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE model referenced only by residual decision_model_id expected 200, got %d: %s", resp.StatusCode, string(rawDel))
	}

	// 2. AC-9: POST /v1/admin/decision-config/test succeeds against real mock upstream, writes 0 DB & 0 usage rows.
	allowTrue := true
	resp, rawTest := env.doJSON(t, http.MethodPost, "/v1/admin/decision-config/test", ownerAuth.AccessToken, protocol.TestDecisionConfigRequest{
		Protocol:       protocol.DecisionProtocolOpenAI,
		BaseURL:        decisionUpstream.URL + "/v1",
		APIKey:         "sk-e2e-decision-live-8888",
		ModelID:        "gpt-5-decision-mini",
		AllowPrivateIP: &allowTrue,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/admin/decision-config/test expected 200, got %d: %s", resp.StatusCode, string(rawTest))
	}
	testResp := decodeEnvelope[protocol.TestDecisionConfigResponse](t, rawTest).Data
	if !testResp.OK || testResp.Probability < 0.9 {
		t.Fatalf("expected OK probe with prob~0.99, got %+v", testResp)
	}
	if rows, _ := memStore.ListUsageEntries(ctx, store.UsageQueryFilter{}); len(rows) != 0 {
		t.Fatalf("POST /test must not write usage_ledger, got %d rows", len(rows))
	}

	// 3. AC-10: PUT /v1/admin/decision-config saves encrypted key, GET returns masked key.
	priceIn := int64(200_000) // $0.20 / 1M
	resp, rawPut := env.doJSON(t, http.MethodPut, "/v1/admin/decision-config", ownerAuth.AccessToken, protocol.UpdateDecisionConfigRequest{
		Enabled:          true,
		Protocol:         protocol.DecisionProtocolOpenAI,
		BaseURL:          decisionUpstream.URL + "/v1",
		APIKey:           "sk-e2e-decision-live-8888",
		ModelID:          "gpt-5-decision-mini",
		DisplayName:      "GPT-5 Decision Mini",
		PriceInputMicros: &priceIn,
		AllowPrivateIP:   true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /v1/admin/decision-config expected 200, got %d: %s", resp.StatusCode, string(rawPut))
	}
	putDTO := decodeEnvelope[protocol.DecisionConfigDTO](t, rawPut).Data
	if !putDTO.Enabled || !putDTO.HasAPIKey || strings.Contains(putDTO.APIKeyMasked, "sk-e2e-decision-live-8888") {
		t.Fatalf("unexpected PUT DTO: %+v", putDTO)
	}

	// 4. Send 3 turns on default bot, advance clock 2h, send unrelated message -> triggers dedicated decision API split!
	resp, rawBots := env.doJSON(t, http.MethodGet, "/v1/bots", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/bots failed: %d", resp.StatusCode)
	}
	bots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, rawBots).Data.Bots
	if len(bots) == 0 {
		t.Fatalf("expected default bot")
	}
	botID := bots[0].ID

	sendAndWait := func(text string) {
		t.Helper()
		res, body := env.doJSON(t, http.MethodPost, "/v1/bots/"+botID+"/messages", ownerAuth.AccessToken, protocol.SendMessageRequest{
			Content: text,
		})
		if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
			t.Fatalf("POST message %q failed: %d %s", text, res.StatusCode, string(body))
		}
		sr := decodeEnvelope[protocol.SendMessageResponse](t, body).Data
		_ = readRunSSEEvents(t, env.server.URL, ownerAuth.AccessToken, sr.RunID)
	}

	sendAndWait("我们先规划一下 Q3 后端服务重构的技术方案。")
	clk.Advance(2 * time.Minute)
	sendAndWait("数据库连接池和迁移脚本需要提前做灰度演练。")
	clk.Advance(2 * time.Minute)
	sendAndWait("另外监控告警指标也要覆盖慢查询和连接数。")
	clk.Advance(2 * time.Minute)
	sendAndWait("灰度发布回滚预案也要写进上线检查清单。")

	openBefore, err := memStore.GetOpenTopicSegment(ctx, ownerAuth.User.ID, botID)
	if err != nil || openBefore == nil {
		t.Fatalf("expected open segment before idle gap, got %v (err=%v)", openBefore, err)
	}
	closedBefore, err := memStore.ListClosedTopicSegments(ctx, ownerAuth.User.ID, botID, 10)
	if err != nil || len(closedBefore) != 0 {
		t.Fatalf("expected 0 closed segments before idle gap, got %d (err=%v)", len(closedBefore), err)
	}

	// Advance 2 hours (within 30m..24h L2 window) and send an unrelated topic message.
	clk.Advance(2 * time.Hour)
	sendAndWait("顺便推荐几款适合周末去露营用的轻量化双人帐篷吧。")

	openAfter, err := memStore.GetOpenTopicSegment(ctx, ownerAuth.User.ID, botID)
	closedAfter, err2 := memStore.ListClosedTopicSegments(ctx, ownerAuth.User.ID, botID, 10)
	if err != nil || err2 != nil || openAfter == nil || openAfter.ID == openBefore.ID || len(closedAfter) < 1 {
		t.Fatalf("expected dedicated decision API to split topic segment, before=%s after=%+v closed=%d err=%v/%v", openBefore.ID, openAfter, len(closedAfter), err, err2)
	}
	if decisionHits.Load() < 2 {
		t.Fatalf("expected at least 2 hits to decision upstream (1 test + 1 routing), got %d", decisionHits.Load())
	}

	// 5. AC-12: Verify GET /v1/admin/usage aggregates dedicated decision topic_routing cleanly!
	deadline := time.Now().Add(2 * time.Second)
	var usageSummary protocol.AdminUsageResponse
	var foundDecisionModel bool
	for time.Now().Before(deadline) {
		res, rawUsage := env.doJSON(t, http.MethodGet, "/v1/admin/usage?range=30d", ownerAuth.AccessToken, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET /v1/admin/usage failed: %d %s", res.StatusCode, string(rawUsage))
		}
		usageSummary = decodeEnvelope[protocol.AdminUsageResponse](t, rawUsage).Data
		for _, m := range usageSummary.ByModel {
			if m.Provider == string(protocol.DecisionProtocolOpenAI) && m.ModelName == "GPT-5 Decision Mini" {
				foundDecisionModel = true
				break
			}
		}
		if foundDecisionModel {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !foundDecisionModel {
		t.Fatalf("expected ByModel to include dedicated decision model (provider=openai_decisions), got %+v", usageSummary.ByModel)
	}

	var foundTopicRouting bool
	for _, ct := range usageSummary.ByCallType {
		if ct.CallType == protocol.CallTypeTopicRouting {
			foundTopicRouting = true
			// 1000 total_in (800 non-cached + 200 cache_read) * 200_000 / 1_000_000 = 200 micros, output=0
			if ct.Summary.OutputTokens != 0 || ct.Summary.InputTokens != 800 || ct.Summary.CacheReadTokens != 200 || ct.Summary.CostUSDMicros != 200 {
				t.Fatalf("unexpected topic_routing aggregation: %+v", ct)
			}
		}
	}
	if !foundTopicRouting {
		t.Fatalf("expected ByCallType to include topic_routing, got %+v", usageSummary.ByCallType)
	}

	// 4-way accounting identity: Total == sum(ByCallGroup) == sum(ByCallType) == sum(ByModel).
	sumSummary := func(items []protocol.TokenUsageSummary) protocol.TokenUsageSummary {
		var acc protocol.TokenUsageSummary
		for _, it := range items {
			acc.RequestCount += it.RequestCount
			acc.InputTokens += it.InputTokens
			acc.CacheWriteTokens += it.CacheWriteTokens
			acc.CacheReadTokens += it.CacheReadTokens
			acc.OutputTokens += it.OutputTokens
			acc.CostUSDMicros += it.CostUSDMicros
		}
		if denom := acc.InputTokens + acc.CacheReadTokens; denom > 0 {
			acc.CacheHitRate = float64(acc.CacheReadTokens) / float64(denom)
		}
		return acc
	}
	var groupSums, typeSums, modelSums []protocol.TokenUsageSummary
	for _, r := range usageSummary.ByCallGroup {
		groupSums = append(groupSums, r.Summary)
	}
	for _, r := range usageSummary.ByCallType {
		typeSums = append(typeSums, r.Summary)
	}
	for _, r := range usageSummary.ByModel {
		modelSums = append(modelSums, r.Summary)
	}
	sg := sumSummary(groupSums)
	st := sumSummary(typeSums)
	sm := sumSummary(modelSums)
	if usageSummary.Total != sg || usageSummary.Total != st || usageSummary.Total != sm {
		t.Fatalf("4-way usage aggregation mismatch:\nTotal:       %+v\nByCallGroup: %+v\nByCallType:  %+v\nByModel:     %+v",
			usageSummary.Total, sg, st, sm)
	}
}
