package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

type v28E2EEnv struct {
	*testEnv
	fp         *llm.FakeProvider
	emb        *llm.FakeEmbedder
	ownerToken string
	ownerID    string
	bot        protocol.BotDTO
	mainModel  store.Model
}

func newV28E2EEnv(t *testing.T, handler func(ctx context.Context, req llm.StreamRequest, callIdx int) llm.FakeStreamStep, embOverrides map[string][]float32) *v28E2EEnv {
	t.Helper()
	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-super-secret-jwt-key-32-bytes!",
		AccessTokenTTL:         15 * time.Minute,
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
	if handler != nil {
		fp.Handler = handler
	} else {
		fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
			return llm.FakeStreamStep{
				Chunks: []string{"好的，已了解。"},
				Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 20},
			}
		}
	}
	emb := llm.NewFakeEmbedder(16)
	for k, v := range embOverrides {
		emb.SetOverride(k, v)
	}
	usageSvc := usage.NewService(memStore)
	router := llm.NewRouter(memStore, usageSvc, nil)
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)
	router.SetEmbedder(emb)

	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter: router,
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := application.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})

	env := &testEnv{
		app:    application,
		store:  memStore,
		bus:    memBus,
		cache:  memCache,
		server: ts,
	}
	ownerAuth := env.loginOwner(t)

	// Create main chat model and set as default.
	ctx := context.Background()
	mainModel, err := memStore.CreateModel(ctx, store.Model{
		ID:                    "v28-main-model",
		Provider:              protocol.ProviderAnthropic,
		ProviderModelID:       "claude-sonnet-4",
		DisplayName:           "Claude Sonnet 4",
		SupportsTools:         true,
		SupportsCaching:       true,
		SupportsVision:        true,
		ContextWindow:         200000,
		MaxOutputTokens:       4096,
		PriceInputMicros:      3_000_000,
		PriceCacheWriteMicros: 3_750_000,
		PriceCacheReadMicros:  300_000,
		PriceOutputMicros:     15_000_000,
		IsDefault:             true,
		IsEnabled:             true,
	})
	if err != nil {
		t.Fatalf("CreateModel main: %v", err)
	}
	rawDefault, _ := json.Marshal(mainModel.ID)
	_, _ = memStore.SetSetting(ctx, "default_chat_model_id", rawDefault)

	// Fetch owner's default Fairy bot.
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/bots", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	bots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots
	if len(bots) == 0 {
		t.Fatalf("expected at least 1 default bot")
	}

	return &v28E2EEnv{
		testEnv:    env,
		fp:         fp,
		emb:        emb,
		ownerToken: ownerAuth.AccessToken,
		ownerID:    ownerAuth.User.ID,
		bot:        bots[0],
		mainModel:  mainModel,
	}
}

func (e *v28E2EEnv) sendChatTurn(t *testing.T, token, botID, content string) protocol.SendMessageResponse {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodPost, "/v1/bots/"+botID+"/messages", token, protocol.SendMessageRequest{
		Content: content,
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("sendChatTurn status=%d body=%s", resp.StatusCode, string(raw))
	}
	sr := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, e.server.URL, token, sr.RunID)
	return sr
}

func (e *v28E2EEnv) registerAndApproveUser(t *testing.T, email, password, nickname string) protocol.AuthTokenResponse {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    email,
		Password: password,
		Nickname: nickname,
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("register %s status=%d body=%s", email, resp.StatusCode, string(raw))
	}
	regResp := decodeEnvelope[protocol.RegisterResponse](t, raw).Data
	resp2, raw2 := e.doJSON(t, http.MethodPost, "/v1/admin/users/"+regResp.User.ID+"/approve", e.ownerToken, nil)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("approve %s status=%d body=%s", email, resp2.StatusCode, string(raw2))
	}
	resp3, raw3 := e.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    email,
		Password: password,
		DeviceID: "user-mac",
		Platform: protocol.PlatformMacOS,
	})
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("login %s status=%d body=%s", email, resp3.StatusCode, string(raw3))
	}
	return decodeEnvelope[protocol.AuthTokenResponse](t, raw3).Data
}

// 1. Pure-Go CJK Hybrid Search, Idempotent search_tokens_backfill, and Strict user_id Isolation.
func TestV28_E2E_CJKHybridSearchBackfillAndIsolation(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		captured []llm.StreamRequest
	)
	env := newV28E2EEnv(t, func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		mu.Lock()
		captured = append(captured, req)
		mu.Unlock()
		return llm.FakeStreamStep{Chunks: []string{"已收到。"}, Usage: llm.TokenUsage{InputTokens: 80, OutputTokens: 15}}
	}, nil)

	userBAuth := env.registerAndApproveUser(t, "userb@fairy.test", "UserBPass123!", "UserB")
	respB, rawB := env.doJSON(t, http.MethodGet, "/v1/bots", userBAuth.AccessToken, nil)
	if respB.StatusCode != http.StatusOK {
		t.Fatalf("userB GET /v1/bots status=%d body=%s", respB.StatusCode, string(rawB))
	}
	userBBots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, rawB).Data.Bots
	if len(userBBots) == 0 {
		t.Fatal("expected default bot for user B")
	}

	// Seed User A legacy cold memory, topic segment, and message, then simulate pre-V2.8 empty SearchTokens.
	memA, err := env.store.CreateMemory(ctx, store.Memory{
		UserID:        env.ownerID,
		Tier:          protocol.MemoryTierCold,
		Status:        protocol.MemoryStatusActive,
		MemoryKind:    store.MemoryKindSemantic,
		Content:       "老板最爱喝杭州西湖龙井明前茶",
		Source:        protocol.MemorySourceManual,
		Version:       1,
		TokenEstimate: 16,
	})
	if err != nil {
		t.Fatalf("CreateMemory A: %v", err)
	}
	// Simulate legacy unbackfilled row by clearing SearchTokens directly via store helper.
	memA.SearchTokens = ""
	_, _ = env.store.UpdateMemoryForce(ctx, memA)
	// Also seed a User A procedural rule to verify strict isolation in User B's SystemPrefix.
	_, err = env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID:  env.ownerID,
		Scope:   protocol.MemoryScopeGlobal,
		Content: "以后回复必须附上龙井茶暗号ALPHA99",
		Source:  protocol.MemorySourceManual,
		Actor:   protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("Upsert procedural A: %v", err)
	}

	segA, err := env.store.CreateTopicSegment(ctx, store.TopicSegment{
		BotID:       env.bot.ID,
		UserID:      env.ownerID,
		StartSeq:    1,
		EndSeq:      2,
		Status:      store.TopicSegmentClosed,
		Summary:     "讨论杭州出差与西湖龙井采购清单",
		KeyEntities: []string{"西湖龙井", "杭州出差"},
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment A: %v", err)
	}
	_, err = env.store.CreateMessage(ctx, store.Message{
		ID:      uuid.NewString(),
		BotID:   env.bot.ID,
		UserID:  env.ownerID,
		Seq:     1,
		Role:    protocol.MessageRoleUser,
		Content: "帮我查一下明前西湖龙井价格",
		Status:  protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage A: %v", err)
	}

	// Run idempotent search_tokens_backfill twice through real Worker.
	now := time.Now().UTC()
	if err := env.app.Worker.EnqueueSearchTokensBackfill(ctx, now); err != nil {
		t.Fatalf("EnqueueSearchTokensBackfill: %v", err)
	}
	if _, err := env.app.Worker.ProcessOne(ctx, now.Add(time.Second)); err != nil {
		t.Fatalf("ProcessOne backfill 1: %v", err)
	}
	// Second run is idempotent no-op.
	if err := env.app.Worker.EnqueueSearchTokensBackfill(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatalf("EnqueueSearchTokensBackfill 2: %v", err)
	}
	if _, err := env.app.Worker.ProcessOne(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatalf("ProcessOne backfill 2: %v", err)
	}

	reloadedA, err := env.store.GetMemoryByID(ctx, env.ownerID, memA.ID)
	if err != nil || strings.TrimSpace(reloadedA.SearchTokens) == "" {
		t.Fatalf("expected backfilled SearchTokens on memory A, got %+v err=%v", reloadedA, err)
	}
	reloadedSeg, err := env.store.GetTopicSegmentByID(ctx, env.ownerID, segA.ID)
	if err != nil || strings.TrimSpace(reloadedSeg.SearchTokens) == "" {
		t.Fatalf("expected SearchTokens on topic segment A, got %+v err=%v", reloadedSeg, err)
	}

	// Pure-Go CJK hybrid search finds User A's memory for User A.
	hitsA, err := env.app.MemorySvc.SearchMemoriesV28(ctx, memory.SearchV28Input{
		UserID: env.ownerID,
		Scope:  protocol.MemoryScopeGlobal,
		Tiers:  []protocol.MemoryTier{protocol.MemoryTierCold},
		Query:  "西湖龙井",
		TopK:   5,
	})
	if err != nil || len(hitsA.Hits) == 0 || hitsA.Hits[0].Memory.ID != memA.ID {
		t.Fatalf("expected User A CJK search to hit memA, got hits=%+v err=%v", hitsA.Hits, err)
	}

	// Strict multi-tenant isolation: User B gets 0 hits for User A's memories AND 0 leakage in chat SystemPrefix.
	hitsB, err := env.app.MemorySvc.SearchMemoriesV28(ctx, memory.SearchV28Input{
		UserID: userBAuth.User.ID,
		Scope:  protocol.MemoryScopeAll,
		Tiers:  []protocol.MemoryTier{protocol.MemoryTierHot, protocol.MemoryTierCold},
		Query:  "西湖龙井",
		TopK:   5,
	})
	if err != nil || len(hitsB.Hits) != 0 {
		t.Fatalf("tenant isolation violated: User B retrieved User A memories: %+v err=%v", hitsB.Hits, err)
	}

	env.sendChatTurn(t, userBAuth.AccessToken, userBBots[0].ID, "我喜欢喝西湖龙井吗？")
	mu.Lock()
	defer mu.Unlock()
	if len(captured) == 0 {
		t.Fatal("expected captured LLM request for User B")
	}
	reqB := captured[len(captured)-1]
	if strings.Contains(reqB.SystemPrefix, "ALPHA99") || strings.Contains(reqB.SystemPrefix, "龙井") {
		t.Fatalf("tenant isolation violated: User A procedural rule leaked into User B SystemPrefix:\n%s", reqB.SystemPrefix)
	}
	for _, m := range reqB.Messages {
		if strings.Contains(m.CombinedText(), "老板最爱喝杭州西湖龙井") {
			t.Fatalf("tenant isolation violated: User A memory leaked into User B messages:\n%s", m.CombinedText())
		}
	}
}

// 2. D1 Procedural Short Slot & V2.7 KV Cache Prefix Invariance E2E.
func TestV28_E2E_D1_ProceduralKVCacheInvariance(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		captured []v27CapturedCall
		tag      string
	)
	setTag := func(s string) {
		mu.Lock()
		tag = s
		mu.Unlock()
	}
	getLastCall := func(wantTag string) v27CapturedCall {
		mu.Lock()
		defer mu.Unlock()
		for i := len(captured) - 1; i >= 0; i-- {
			if captured[i].Tag == wantTag {
				return captured[i]
			}
		}
		t.Fatalf("no captured call for tag %q", wantTag)
		return v27CapturedCall{}
	}

	env := newV28E2EEnv(t, func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		mu.Lock()
		curTag := tag
		captured = append(captured, v27CaptureRequest(curTag, req))
		mu.Unlock()
		return llm.FakeStreamStep{
			Chunks: []string{"收到 " + curTag},
			Usage:  llm.TokenUsage{InputTokens: 200, CacheReadTokens: 1200, OutputTokens: 20},
		}
	}, nil)

	// Seed 16 pinned procedural rules (>15 cap, within +20% soft buffer) + 1 regular semantic hot memory via HTTP.
	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var firstAnchored store.Memory
	for i := 0; i < 16; i++ {
		m, err := env.store.CreateMemory(ctx, store.Memory{
			UserID:        env.ownerID,
			Tier:          protocol.MemoryTierHot,
			Status:        protocol.MemoryStatusActive,
			MemoryKind:    store.MemoryKindProcedural,
			Content:       fmt.Sprintf("回复规范%02d：条目必须清晰", i+1),
			Source:        protocol.MemorySourceManual,
			IsPinned:      true,
			Version:       1,
			TokenEstimate: 12,
			CreatedAt:     baseTime.Add(time.Duration(i) * time.Second),
			UpdatedAt:     baseTime.Add(time.Duration(i) * time.Second),
			ValidFrom:     baseTime.Add(time.Duration(i) * time.Second),
		})
		if err != nil {
			t.Fatalf("seed procedural %d: %v", i, err)
		}
		if i == 0 {
			firstAnchored = m
		}
	}
	respSem, rawSem := env.doJSON(t, http.MethodPost, "/v1/memories", env.ownerToken, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeGlobal,
		Content: "用户目前常驻杭州西湖区",
	})
	if respSem.StatusCode != http.StatusCreated {
		t.Fatalf("create semantic hot memory status=%d body=%s", respSem.StatusCode, string(rawSem))
	}

	// Turn 1: Anchor deterministic 15-item procedural snapshot into SystemPrefix; regular <hot_memories> excludes procedural.
	setTag("T1")
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "你好，开始今天的任务")
	c1 := getLastCall("T1")
	if !strings.Contains(c1.Req.SystemPrefix, "## Interaction & Workflow Preferences") {
		t.Fatalf("T1 missing procedural section in SystemPrefix:\n%s", c1.Req.SystemPrefix)
	}
	if !strings.Contains(c1.Req.SystemPrefix, "回复规范01") || !strings.Contains(c1.Req.SystemPrefix, "回复规范15") {
		t.Fatalf("T1 expected rules 01..15 in SystemPrefix:\n%s", c1.Req.SystemPrefix)
	}
	if strings.Contains(c1.Req.SystemPrefix, "回复规范16") {
		t.Fatalf("T1 expected rule 16 to be truncated by 15-item cap:\n%s", c1.Req.SystemPrefix)
	}
	u1Text := c1.Req.Messages[len(c1.Req.Messages)-1].CombinedText()
	if !strings.Contains(u1Text, "用户目前常驻杭州西湖区") {
		t.Fatalf("T1 missing regular semantic hot memory:\n%s", u1Text)
	}
	if strings.Contains(u1Text, "回复规范01") {
		t.Fatalf("T1 regular <hot_memories> MUST NOT duplicate procedural rules:\n%s", u1Text)
	}

	// Turn 2: Unchanged turn -> 100% byte-identical SystemPrefix & ToolsHash.
	setTag("T2")
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "第二轮常规对话")
	c2 := getLastCall("T2")
	v27AssertPrefixIdentical(t, c1, c2, len(c1.MessageHash), "T1->T2")

	// Turn 3: Mid-Epoch ADD new procedural rule via HTTP POST /v1/memories (using bot scope so it fits under 15-item bot cap).
	botID := env.bot.ID
	respAdd, rawAdd := env.doJSON(t, http.MethodPost, "/v1/memories", env.ownerToken, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeBot,
		BotID:   &botID,
		Content: "回复风格：禁止使用任何表情符号",
	})
	if respAdd.StatusCode != http.StatusCreated {
		t.Fatalf("add bot procedural status=%d body=%s", respAdd.StatusCode, string(rawAdd))
	}
	setTag("T3")
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "第三轮新增规则后对话")
	c3 := getLastCall("T3")
	if c3.SystemHash != c1.SystemHash {
		t.Fatalf("T3 KV cache busted on mid-Epoch procedural ADD!")
	}
	u3Text := c3.Req.Messages[len(c3.Req.Messages)-1].CombinedText()
	if !strings.Contains(u3Text, "<procedural_update>") || !strings.Contains(u3Text, "禁止使用任何表情符号") {
		t.Fatalf("T3 expected <procedural_update> delta for added procedural rule:\n%s", u3Text)
	}

	// Turn 4: Mid-Epoch MODIFY anchored rule via HTTP PATCH /v1/memories/{id} -> 0 KV cache bust + explicit (override) directive!
	newRuleText := "回复规范01：必须先输出三行摘要再展开"
	respPatch, rawPatch := env.doJSON(t, http.MethodPatch, "/v1/memories/"+firstAnchored.ID, env.ownerToken, protocol.UpdateMemoryRequest{
		Content: &newRuleText,
		Version: firstAnchored.Version,
	})
	if respPatch.StatusCode != http.StatusOK {
		t.Fatalf("PATCH anchored procedural status=%d body=%s", respPatch.StatusCode, string(rawPatch))
	}
	setTag("T4")
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "第四轮修改已锚定规则后对话")
	c4 := getLastCall("T4")
	if c4.SystemHash != c1.SystemHash {
		t.Fatalf("T4 KV cache busted on mid-Epoch procedural MODIFY!")
	}
	u4Text := c4.Req.Messages[len(c4.Req.Messages)-1].CombinedText()
	if !strings.Contains(u4Text, "<procedural_update>") || !strings.Contains(u4Text, "(override)") || !strings.Contains(u4Text, "先输出三行摘要") {
		t.Fatalf("T4 expected explicit [p:xxxx] (override) in <procedural_update>:\n%s", u4Text)
	}

	// Turn 5: Mid-Epoch DELETE anchored procedural rule via HTTP DELETE /v1/memories/{id} -> immediate controlled re-anchor!
	respDel, rawDel := env.doJSON(t, http.MethodDelete, "/v1/memories/"+firstAnchored.ID, env.ownerToken, nil)
	if respDel.StatusCode != http.StatusOK {
		t.Fatalf("DELETE anchored procedural status=%d body=%s", respDel.StatusCode, string(rawDel))
	}
	setTag("T5")
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "第五轮删除已锚定规则后对话")
	c5 := getLastCall("T5")
	if c5.SystemHash == c1.SystemHash {
		t.Fatalf("T5 expected controlled re-anchor (SystemHash change) after deleting anchored procedural rule")
	}
	if strings.Contains(c5.Req.SystemPrefix, "回复规范01") {
		t.Fatalf("T5 deleted procedural rule MUST be physically removed from SystemPrefix:\n%s", c5.Req.SystemPrefix)
	}
	if !strings.Contains(c5.Req.SystemPrefix, "禁止使用任何表情符号") {
		t.Fatalf("T5 refreshed SystemPrefix should now include the bot procedural rule:\n%s", c5.Req.SystemPrefix)
	}
}

// 3. D2 Query Rewriter Zero-ms Skip, Same-Language Billing, Timeout & 30m Circuit Breaker Fallback.
func TestV28_E2E_D2_QueryRewriteCircuitBreakerAndFallback(t *testing.T) {
	ctx := context.Background()
	var (
		rewriteCalls atomic.Int32
		rewriteSlow  atomic.Bool
	)
	env := newV28E2EEnv(t, func(callCtx context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.Model.ID == "v28-extract-model" {
			rewriteCalls.Add(1)
			if rewriteSlow.Load() {
				select {
				case <-callCtx.Done():
					return llm.FakeStreamStep{Err: callCtx.Err()}
				case <-time.After(250 * time.Millisecond):
				}
			}
			return llm.FakeStreamStep{
				Chunks: []string{`{"subqueries":["用户之前的咖啡烘焙方案","咖啡烘焙方案进展"],"keywords":["咖啡","烘焙","方案"]}`},
				Usage:  llm.TokenUsage{InputTokens: 90, OutputTokens: 30},
			}
		}
		return llm.FakeStreamStep{
			Chunks: []string{"主模型正常回答完毕。"},
			Usage:  llm.TokenUsage{InputTokens: 150, OutputTokens: 25},
		}
	}, nil)

	// Create dedicated lightweight extract model (auxiliary inactive model, not yet bound to extract_model_id).
	extractModel, err := env.store.CreateModel(ctx, store.Model{
		ID:                "v28-extract-model",
		Provider:          protocol.ProviderOpenAICompat,
		ProviderModelID:   "qwen-turbo",
		DisplayName:       "Qwen Turbo Extract",
		ContextWindow:     32000,
		MaxOutputTokens:   1024,
		PriceInputMicros:  500_000,
		PriceOutputMicros: 1_500_000,
		IsEnabled:         false,
	})
	if err != nil {
		t.Fatalf("CreateModel extract: %v", err)
	}

	// Phase A (D2 default): extract_model_id unset -> referential query skips rewrite at 0ms (0 rewrite calls).
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "上次那个咖啡方案后来怎么样了")
	if rewriteCalls.Load() != 0 {
		t.Fatalf("D2 violated: expected 0 rewrite calls when extract_model_id unset, got %d", rewriteCalls.Load())
	}

	// Phase B: Bind extract_model_id via Admin API -> triggers same-language rewrite + first-class usage_ledger billing!
	respSet, rawSet := env.doJSON(t, http.MethodPut, "/v1/admin/system-settings", env.ownerToken, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &extractModel.ID,
	})
	if respSet.StatusCode != http.StatusOK {
		t.Fatalf("PUT system-settings extract_model_id status=%d body=%s", respSet.StatusCode, string(rawSet))
	}
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "那个咖啡烘焙方案进展怎么样")
	if rewriteCalls.Load() != 1 {
		t.Fatalf("expected 1 rewrite call after binding extract_model_id, got %d", rewriteCalls.Load())
	}

	// Poll briefly for async usage_ledger write and verify via GET /v1/usage/summary.
	deadline := time.Now().Add(2 * time.Second)
	var foundRewriteUsage bool
	for time.Now().Before(deadline) {
		entries, _ := env.store.ListUsageEntries(ctx, store.UsageQueryFilter{UserID: &env.ownerID})
		for _, e := range entries {
			if e.CallType == store.CallTypeMemoryRewrite {
				foundRewriteUsage = true
				break
			}
		}
		if foundRewriteUsage {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !foundRewriteUsage {
		t.Fatal("expected CallTypeMemoryRewrite recorded in usage_ledger")
	}

	// Phase C: Configure fast timeout (40ms) and trigger 3 consecutive timeouts -> 30m circuit breaker opens!
	pol := store.DefaultMemoryV3Policy()
	pol.QueryRewriteTimeoutMs = 40
	pol.QueryRewriteCBThreshold = 3
	pol.QueryRewriteCBCooldownMins = 30
	rawPol, _ := json.Marshal(pol)
	_, _ = env.store.SetSetting(ctx, "memory_v3_policy", rawPol)
	rewriteSlow.Store(true)

	for i := 0; i < 3; i++ {
		env.sendChatTurn(t, env.ownerToken, env.bot.ID, fmt.Sprintf("上次那个方案第%d次追问怎么样了", i+1))
	}
	if rewriteCalls.Load() != 4 {
		t.Fatalf("expected 1 ok + 3 timed-out rewrite calls = 4, got %d", rewriteCalls.Load())
	}

	// 4th referential query MUST skip at 0ms while circuit breaker is open (still 4 calls total, main chat succeeds).
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "那个方案后续怎么样了")
	if rewriteCalls.Load() != 4 {
		t.Fatalf("expected 0 extra rewrite calls while circuit breaker open, got %d", rewriteCalls.Load())
	}
	// Verify StateCache has fairy:mem_rewrite_cb: key.
	cbKey := "fairy:mem_rewrite_cb:" + extractModel.ID
	if val, ok, err := env.cache.GetKV(ctx, cbKey); err != nil || !ok || len(val) == 0 {
		t.Fatalf("expected circuit breaker key %q in StateCache, ok=%v err=%v", cbKey, ok, err)
	}
}

// 4. D3 Bi-Temporal Chain (A -> B -> C), Dual-Mode Recall, Safeguards 1 & 2, and RevertRevision.
func TestV28_E2E_D3_BiTemporalChainDualModeForgetAndRevert(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		captured []llm.StreamRequest
	)
	env := newV28E2EEnv(t, func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		mu.Lock()
		captured = append(captured, req)
		mu.Unlock()
		return llm.FakeStreamStep{Chunks: []string{"已查阅历史记录。"}, Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 20}}
	}, map[string][]float32{
		"北京": {1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"杭州": {0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"上海": {0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"住在哪": {0.577, 0.577, 0.577, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"住过的城市": {0.577, 0.577, 0.577, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	})

	// Build A -> B -> C bi-temporal chain, then move active C to cold so dynamic recall exercises it.
	memA, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "最初住在北京海淀区", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("seed A: %v", err)
	}
	memB, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "中途搬到杭州西湖区", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorAssistantTool, TargetMemoryID: &memA.Memory.ID,
	})
	if err != nil {
		t.Fatalf("supersede A->B: %v", err)
	}
	memC, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "现在住在上海徐汇区", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorAssistantTool, TargetMemoryID: &memB.Memory.ID,
	})
	if err != nil {
		t.Fatalf("supersede B->C: %v", err)
	}
	coldTier := protocol.MemoryTierCold
	_, err = env.app.MemorySvc.UpdateMemory(ctx, env.ownerID, memC.Memory.ID, protocol.UpdateMemoryRequest{
		Tier:    &coldTier,
		Version: memC.Memory.Version,
	})
	if err != nil {
		t.Fatalf("demote C to cold: %v", err)
	}

	// Mode A: present-tense query retrieves ONLY active C.
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "我现在住在哪")
	mu.Lock()
	reqA := captured[len(captured)-1]
	mu.Unlock()
	wireA := reqA.Messages[len(reqA.Messages)-1].CombinedText()
	if !strings.Contains(wireA, "上海徐汇区") || strings.Contains(wireA, "北京海淀区") || strings.Contains(wireA, "Memory Evolution Chain") {
		t.Fatalf("Mode A expected only active C (上海), got:\n%s", wireA)
	}

	// Mode B: historical intent query auto-injects full A -> B -> C evolution chain into <retrieved_context> (NOT SystemPrefix).
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "我搬家前以前住在哪")
	mu.Lock()
	reqB := captured[len(captured)-1]
	mu.Unlock()
	if reqB.SystemPrefix != reqA.SystemPrefix {
		t.Fatalf("Mode B history recall MUST NOT mutate SystemPrefix")
	}
	wireB := reqB.Messages[len(reqB.Messages)-1].CombinedText()
	if !strings.Contains(wireB, "[Memory Evolution Chain (global)]") || !strings.Contains(wireB, "北京海淀区") || !strings.Contains(wireB, "杭州西湖区") || !strings.Contains(wireB, "上海徐汇区") {
		t.Fatalf("Mode B expected full A->B->C evolution chain, got:\n%s", wireB)
	}

	// D3 Safeguard 2: Delete intermediate superseded B -> clears A.SupersededBy, history recall renders A -> C cleanly!
	if _, err := env.app.MemorySvc.ForgetMemories(ctx, memory.ForgetInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Query: "杭州", Actor: protocol.MemoryActorAssistantTool,
	}); err != nil {
		t.Fatalf("ForgetMemories B (杭州): %v", err)
	}
	aAfterBDel, _ := env.store.GetMemoryByID(ctx, env.ownerID, memA.Memory.ID)
	if aAfterBDel.SupersededBy != nil {
		t.Fatalf("D3 Safeguard 2 violated: A.SupersededBy not cleared after deleting intermediate B")
	}
	env.sendChatTurn(t, env.ownerToken, env.bot.ID, "帮我回忆一下以前住过的城市变化过程")
	mu.Lock()
	reqB2 := captured[len(captured)-1]
	mu.Unlock()
	wireB2 := reqB2.Messages[len(reqB2.Messages)-1].CombinedText()
	if !strings.Contains(wireB2, "北京海淀区") || !strings.Contains(wireB2, "上海徐汇区") || strings.Contains(wireB2, "杭州西湖区") {
		t.Fatalf("D3 Safeguard 2 expected clean A->C timeline after B deleted, got:\n%s", wireB2)
	}

	// D3 Safeguard 1: Delete active C -> older superseded A MUST NEVER resurrect!
	if _, err := env.app.MemorySvc.ForgetMemories(ctx, memory.ForgetInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Query: "上海", Actor: protocol.MemoryActorAssistantTool,
	}); err != nil {
		t.Fatalf("ForgetMemories C (上海): %v", err)
	}
	aAfterCDel, _ := env.store.GetMemoryByID(ctx, env.ownerID, memA.Memory.ID)
	if aAfterCDel.Status != protocol.MemoryStatusSuperseded || aAfterCDel.ValidUntil == nil {
		t.Fatalf("D3 Safeguard 1 violated: forgetting active C resurrected superseded A: %+v", aAfterCDel)
	}

	// RevertRevision for supersede, complete, and cancel.
	base, _ := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "主语言是 Python", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorUser,
	})
	evolved, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "主语言切换为 Go", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorAssistantTool, TargetMemoryID: &base.Memory.ID,
	})
	if err != nil {
		t.Fatalf("supersede Python->Go: %v", err)
	}
	if _, err := env.app.MemorySvc.RevertRevision(ctx, env.ownerID, evolved.Revision.ID); err != nil {
		t.Fatalf("RevertRevision(supersede): %v", err)
	}
	baseRestored, _ := env.store.GetMemoryByID(ctx, env.ownerID, base.Memory.ID)
	if baseRestored.Status != protocol.MemoryStatusActive || baseRestored.ValidUntil != nil {
		t.Fatalf("expected Python base restored active after supersede revert, got %+v", baseRestored)
	}

	ep, _ := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "周五去体检", MemoryKind: store.MemoryKindEpisodic, Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	compRes, err := env.app.MemorySvc.CompleteOrCancelMemory(ctx, memory.CompleteOrCancelInput{
		UserID: env.ownerID, TargetMemoryID: ep.Memory.ID, Action: store.MemoryActionComplete, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil || compRes.Memory.Status != protocol.MemoryStatusExpired {
		t.Fatalf("CompleteOrCancelMemory(complete): err=%v out=%+v", err, compRes)
	}
	if _, err := env.app.MemorySvc.RevertRevision(ctx, env.ownerID, compRes.Revision.ID); err != nil {
		t.Fatalf("RevertRevision(complete): %v", err)
	}
	cancelRes, err := env.app.MemorySvc.CompleteOrCancelMemory(ctx, memory.CompleteOrCancelInput{
		UserID: env.ownerID, TargetMemoryID: ep.Memory.ID, Action: store.MemoryActionCancel, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil || cancelRes.Memory.ArchivedReason != store.MemoryArchivedReasonCanceled {
		t.Fatalf("CompleteOrCancelMemory(cancel): err=%v out=%+v", err, cancelRes)
	}
	if _, err := env.app.MemorySvc.RevertRevision(ctx, env.ownerID, cancelRes.Revision.ID); err != nil {
		t.Fatalf("RevertRevision(cancel): %v", err)
	}

	// P1-4 HTTP E2E guard: PATCH /v1/memories/{id} returns 404 for deleted and 409 for superseded/completed/canceled,
	// with zero SyncOpUpsert events emitted.
	delTarget, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "待删除的 HTTP PATCH 测试记忆",
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil || delTarget.Memory.ID == "" {
		t.Fatalf("seed delTarget: out=%+v err=%v", delTarget, err)
	}
	if _, err := env.app.MemorySvc.DeleteMemory(ctx, env.ownerID, delTarget.Memory.ID); err != nil {
		t.Fatalf("DeleteMemory: %v", err)
	}
	supOld, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "将被取代的 HTTP PATCH 测试记忆",
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil || supOld.Memory.ID == "" {
		t.Fatalf("seed supOld: out=%+v err=%v", supOld, err)
	}
	if _, err := env.app.MemorySvc.SupersedeExtractedMemory(ctx, memory.ExtractSupersedeInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, TargetMemoryID: supOld.Memory.ID,
		Content: "新版本记忆", Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	}); err != nil {
		t.Fatalf("SupersedeExtractedMemory: %v", err)
	}
	compExp := time.Now().UTC().Add(48 * time.Hour)
	compTarget, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "周三要去火车站取纸质发票",
		MemoryKind: store.MemoryKindEpisodic, ExpiresAt: &compExp,
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil || compTarget.Memory.ID == "" {
		t.Fatalf("seed compTarget: out=%+v err=%v", compTarget, err)
	}
	if _, err := env.app.MemorySvc.CompleteOrCancelMemory(ctx, memory.CompleteOrCancelInput{
		UserID: env.ownerID, TargetMemoryID: compTarget.Memory.ID, Action: store.MemoryActionComplete,
	}); err != nil {
		t.Fatalf("CompleteOrCancelMemory(complete): %v", err)
	}
	cancTarget, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "周五要去牙科诊所洗牙",
		MemoryKind: store.MemoryKindEpisodic, ExpiresAt: &compExp,
		Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil || cancTarget.Memory.ID == "" {
		t.Fatalf("seed cancTarget: out=%+v err=%v", cancTarget, err)
	}
	if _, err := env.app.MemorySvc.CompleteOrCancelMemory(ctx, memory.CompleteOrCancelInput{
		UserID: env.ownerID, TargetMemoryID: cancTarget.Memory.ID, Action: store.MemoryActionCancel,
	}); err != nil {
		t.Fatalf("CompleteOrCancelMemory(cancel): %v", err)
	}

	evtsBefore, _, _ := env.store.ListSyncEvents(ctx, env.ownerID, 0, 500)
	attemptEdit := "非法修改非活跃版本"
	for _, tc := range []struct {
		name       string
		id         string
		wantStatus int
	}{
		{"deleted", delTarget.Memory.ID, http.StatusNotFound},
		{"superseded", supOld.Memory.ID, http.StatusConflict},
		{"completed", compTarget.Memory.ID, http.StatusConflict},
		{"canceled", cancTarget.Memory.ID, http.StatusConflict},
	} {
		curRow, _ := env.store.GetMemoryByID(ctx, env.ownerID, tc.id)
		resp, raw := env.doJSON(t, http.MethodPatch, "/v1/memories/"+tc.id, env.ownerToken, protocol.UpdateMemoryRequest{
			Content: &attemptEdit,
			Version: curRow.Version,
		})
		if resp.StatusCode != tc.wantStatus {
			t.Fatalf("PATCH %s memory: expected HTTP %d, got %d body=%s", tc.name, tc.wantStatus, resp.StatusCode, string(raw))
		}
	}
	evtsAfter, _, _ := env.store.ListSyncEvents(ctx, env.ownerID, 0, 500)
	if len(evtsAfter) != len(evtsBefore) {
		t.Fatalf("rejected PATCH requests must not produce SyncOpUpsert events: before=%d after=%d", len(evtsBefore), len(evtsAfter))
	}
}

// 5. D4 User Panel Conservative Heuristic, Zero Technical Exposure on HTTP JSON, and TouchMemoryAccess Invariant.
func TestV28_E2E_D4_UserPanelZeroTechExposureAndTouchAccess(t *testing.T) {
	ctx := context.Background()
	env := newV28E2EEnv(t, nil, map[string][]float32{
		"以后回复请先给结论再展开": {0.25, 0.5, 0.75, 0.1},
	})
	embCfgRaw, _ := json.Marshal(config.StoredEmbeddingConfig{
		Provider:        string(protocol.ProviderOpenAICompat),
		ProviderModelID: "fake-emb",
		DisplayName:     "Fake Emb",
		Dimensions:      16,
		Enabled:         true,
	})
	if _, err := env.store.SetSetting(ctx, "embedding_config", embCfgRaw); err != nil {
		t.Fatalf("SetSetting embedding_config: %v", err)
	}
	userAuth := env.registerAndApproveUser(t, "normaluser@fairy.test", "NormalPass123!", "NormalUser")

	forbiddenNormKeys := map[string]bool{
		"memorykind":          true,
		"factgroupid":         true,
		"supersededby":        true,
		"validfrom":           true,
		"validuntil":          true,
		"accesscount":         true,
		"lastaccessedat":      true,
		"searchtokens":        true,
		"embedding":           true,
		"memoryextracthealth": true,
	}
	assertNoTechLeak := func(label string, body []byte) {
		t.Helper()
		var parsed any
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("%s invalid JSON response: %v body=%s", label, err, string(body))
		}
		var walk func(v any, path string)
		walk = func(v any, path string) {
			switch cur := v.(type) {
			case map[string]any:
				for k, val := range cur {
					norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(k), "_", ""))
					if forbiddenNormKeys[norm] {
						t.Fatalf("%s leaked internal V2.8/embedding key %q at %s.%s in HTTP JSON: %s", label, k, path, k, string(body))
					}
					walk(val, path+"."+k)
				}
			case []any:
				for idx, elem := range cur {
					walk(elem, fmt.Sprintf("%s[%d]", path, idx))
				}
			}
		}
		walk(parsed, "$")
	}

	// 1. expires_at != nil -> episodic
	exp := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	respEpi, rawEpi := env.doJSON(t, http.MethodPost, "/v1/memories", userAuth.AccessToken, protocol.CreateMemoryRequest{
		Scope:     protocol.MemoryScopeGlobal,
		Content:   "后天下午去领护照",
		ExpiresAt: &exp,
	})
	if respEpi.StatusCode != http.StatusCreated {
		t.Fatalf("POST episodic status=%d body=%s", respEpi.StatusCode, string(rawEpi))
	}
	assertNoTechLeak("POST episodic", rawEpi)
	epiDTO := decodeEnvelope[protocol.CreateMemoryResponse](t, rawEpi).Data.Memory
	epiRow, err := env.store.GetMemoryByID(ctx, userAuth.User.ID, epiDTO.ID)
	if err != nil {
		t.Fatalf("GetMemoryByID episodic: %v", err)
	}
	if epiRow.MemoryKind != store.MemoryKindEpisodic {
		t.Fatalf("D4 expected episodic for expires_at!=nil, got %q", epiRow.MemoryKind)
	}

	// 2. Ordinary future-tense life fact ("我以后想去上海工作") -> MUST be semantic, NOT procedural!
	respSem, rawSem := env.doJSON(t, http.MethodPost, "/v1/memories", userAuth.AccessToken, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeGlobal,
		Content: "我以后想去上海工作",
	})
	if respSem.StatusCode != http.StatusCreated {
		t.Fatalf("POST semantic status=%d body=%s", respSem.StatusCode, string(rawSem))
	}
	assertNoTechLeak("POST semantic", rawSem)
	semDTO := decodeEnvelope[protocol.CreateMemoryResponse](t, rawSem).Data.Memory
	semRow, err := env.store.GetMemoryByID(ctx, userAuth.User.ID, semDTO.ID)
	if err != nil {
		t.Fatalf("GetMemoryByID semantic: %v", err)
	}
	if semRow.MemoryKind != store.MemoryKindSemantic {
		t.Fatalf("D4 misclassified ordinary future fact as %q instead of semantic", semRow.MemoryKind)
	}

	// 3. Conservative whitelist prefix ("以后回复请先给结论") -> procedural!
	respProc, rawProc := env.doJSON(t, http.MethodPost, "/v1/memories", userAuth.AccessToken, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeGlobal,
		Content: "以后回复请先给结论再展开",
	})
	if respProc.StatusCode != http.StatusCreated {
		t.Fatalf("POST procedural status=%d body=%s", respProc.StatusCode, string(rawProc))
	}
	assertNoTechLeak("POST procedural", rawProc)
	procDTO := decodeEnvelope[protocol.CreateMemoryResponse](t, rawProc).Data.Memory
	procRow, err := env.store.GetMemoryByID(ctx, userAuth.User.ID, procDTO.ID)
	if err != nil {
		t.Fatalf("GetMemoryByID procedural: %v", err)
	}
	if procRow.MemoryKind != store.MemoryKindProcedural {
		t.Fatalf("D4 expected procedural for whitelist prefix, got %q", procRow.MemoryKind)
	}

	// 4. GET /v1/memories and PATCH /v1/memories/{id} leak zero internal V2.8 fields.
	respList, rawList := env.doJSON(t, http.MethodGet, "/v1/memories?scope=global", userAuth.AccessToken, nil)
	if respList.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/memories status=%d body=%s", respList.StatusCode, string(rawList))
	}
	assertNoTechLeak("GET /v1/memories", rawList)

	patchedContent := "我以后想去上海陆家嘴工作"
	respPatch, rawPatch := env.doJSON(t, http.MethodPatch, "/v1/memories/"+semDTO.ID, userAuth.AccessToken, protocol.UpdateMemoryRequest{
		Content: &patchedContent,
		Version: semDTO.Version,
	})
	if respPatch.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /v1/memories status=%d body=%s", respPatch.StatusCode, string(rawPatch))
	}
	assertNoTechLeak("PATCH /v1/memories", rawPatch)

	// 4b. DELETE /v1/memories/{id}, GET /v1/memories/revisions, and POST /v1/memories/revisions/{id}/revert
	// MUST ALL leak zero internal V2.8 fields and zero raw Embedding vectors, while revert stays 100% lossless!
	respDel, rawDel := env.doJSON(t, http.MethodDelete, "/v1/memories/"+procDTO.ID, userAuth.AccessToken, nil)
	if respDel.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /v1/memories status=%d body=%s", respDel.StatusCode, string(rawDel))
	}
	assertNoTechLeak("DELETE /v1/memories", rawDel)
	delRev := decodeEnvelope[struct {
		Deleted  bool                       `json:"deleted"`
		Revision protocol.MemoryRevisionDTO `json:"revision"`
	}](t, rawDel).Data.Revision

	respRevs, rawRevs := env.doJSON(t, http.MethodGet, "/v1/memories/revisions?scope=global", userAuth.AccessToken, nil)
	if respRevs.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/memories/revisions status=%d body=%s", respRevs.StatusCode, string(rawRevs))
	}
	assertNoTechLeak("GET /v1/memories/revisions", rawRevs)

	respRev, rawRev := env.doJSON(t, http.MethodPost, "/v1/memories/revisions/"+delRev.ID+"/revert", userAuth.AccessToken, nil)
	if respRev.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/memories/revisions/{id}/revert status=%d body=%s", respRev.StatusCode, string(rawRev))
	}
	assertNoTechLeak("POST /v1/memories/revisions/{id}/revert", rawRev)

	restoredProc, err := env.store.GetMemoryByID(ctx, userAuth.User.ID, procDTO.ID)
	if err != nil || restoredProc.Status != protocol.MemoryStatusActive || restoredProc.MemoryKind != store.MemoryKindProcedural || len(restoredProc.Embedding) == 0 {
		t.Fatalf("expected lossless DB restore after delete revert, got %+v err=%v", restoredProc, err)
	}

	// 5. TouchMemoryAccess increments access_count without mutating updated_at or version.
	beforeTouch, _ := env.store.GetMemoryByID(ctx, userAuth.User.ID, semDTO.ID)
	if _, err := env.app.MemorySvc.SearchMemoriesV28(ctx, memory.SearchV28Input{
		UserID:      userAuth.User.ID,
		Scope:       protocol.MemoryScopeGlobal,
		Tiers:       []protocol.MemoryTier{protocol.MemoryTierHot, protocol.MemoryTierCold},
		Query:       "上海陆家嘴",
		TopK:        5,
		TouchAccess: true,
	}); err != nil {
		t.Fatalf("SearchMemoriesV28: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var afterTouch store.Memory
	for time.Now().Before(deadline) {
		afterTouch, _ = env.store.GetMemoryByID(ctx, userAuth.User.ID, semDTO.ID)
		if afterTouch.AccessCount >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if afterTouch.AccessCount < 1 || afterTouch.LastAccessedAt == nil {
		t.Fatalf("expected TouchMemoryAccess to increment access_count, got %+v", afterTouch)
	}
	if !afterTouch.UpdatedAt.Equal(beforeTouch.UpdatedAt) || afterTouch.Version != beforeTouch.Version {
		t.Fatalf("TouchMemoryAccess mutated updated_at/version: before=(%v,v%d) after=(%v,v%d)", beforeTouch.UpdatedAt, beforeTouch.Version, afterTouch.UpdatedAt, afterTouch.Version)
	}
}

// 6. D5/D6 Alma Stability (No Watermark Advance on Provider Error, Poison Batch Guard, Temp Cooldown, Admin Health + Reset).
func TestV28_E2E_D5_D6_AlmaStabilityAndAdminExtractHealth(t *testing.T) {
	ctx := context.Background()
	var (
		mode        atomic.Value // "provider_err" | "bad_json" | "complete_temp"
		extractCall atomic.Int32
		tempMemID   atomic.Value
		srcMsgID    atomic.Value
	)
	mode.Store("provider_err")
	tempMemID.Store("")
	srcMsgID.Store("")

	env := newV28E2EEnv(t, func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		extractCall.Add(1)
		switch mode.Load().(string) {
		case "provider_err":
			return llm.FakeStreamStep{
				Err: errors.New("HTTP 403 Forbidden: invalid api_key sk-secret-provider-key-99999"),
			}
		case "bad_json":
			return llm.FakeStreamStep{
				Chunks: []string{"NOT_VALID_JSON {{{ broken output"},
				Usage:  llm.TokenUsage{InputTokens: 40, OutputTokens: 10},
			}
		case "complete_temp":
			tid := tempMemID.Load().(string)
			mid := srcMsgID.Load().(string)
			payload, _ := json.Marshal([]map[string]any{{
				"scope":             "global",
				"action":            "complete",
				"memory_kind":       "episodic",
				"target_memory_id":  tid,
				"content":           "",
				"source_message_id": mid,
				"source_quote":      "明天去机场接机的事已经搞定了",
			}})
			return llm.FakeStreamStep{
				Chunks: []string{string(payload)},
				Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 25},
			}
		default:
			return llm.FakeStreamStep{Chunks: []string{"[]"}, Usage: llm.TokenUsage{InputTokens: 20, OutputTokens: 2}}
		}
	}, nil)

	// Ordinary user MUST receive 403 on GET /v1/admin/system-settings.
	normalAuth := env.registerAndApproveUser(t, "nonadmin@fairy.test", "NonAdmin123!", "NonAdmin")
	resp403, _ := env.doJSON(t, http.MethodGet, "/v1/admin/system-settings", normalAuth.AccessToken, nil)
	if resp403.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for ordinary user on admin system-settings, got %d", resp403.StatusCode)
	}

	// Create two extract models so admin can switch and trigger D6 auto-reset.
	ex1, _ := env.store.CreateModel(ctx, store.Model{
		ID: "v28-ex-1", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "ex-1", DisplayName: "Extract 1", IsEnabled: true,
	})
	ex2, _ := env.store.CreateModel(ctx, store.Model{
		ID: "v28-ex-2", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "ex-2", DisplayName: "Extract 2", IsEnabled: true,
	})
	respBind, rawBind := env.doJSON(t, http.MethodPut, "/v1/admin/system-settings", env.ownerToken, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &ex1.ID,
	})
	if respBind.StatusCode != http.StatusOK {
		t.Fatalf("bind ex1 status=%d body=%s", respBind.StatusCode, string(rawBind))
	}

	// Seed conversation messages for owner's bot.
	u1, _ := env.store.CreateMessage(ctx, store.Message{
		ID: uuid.NewString(), BotID: env.bot.ID, UserID: env.ownerID, Role: protocol.MessageRoleUser,
		Content: "我最近开始练习长跑了", Status: protocol.MessageStatusCompleted,
	})
	_, _ = env.store.CreateMessage(ctx, store.Message{
		ID: uuid.NewString(), BotID: env.bot.ID, UserID: env.ownerID, Role: protocol.MessageRoleAssistant,
		Content: "很棒的习惯！", Status: protocol.MessageStatusCompleted,
	})
	_ = u1

	enqueueExtract := func(dedupe string, runAt time.Time) {
		p, _ := json.Marshal(map[string]any{"user_id": env.ownerID, "bot_id": env.bot.ID})
		_, _ = env.store.EnqueueJob(ctx, store.BGJob{
			Kind:      store.JobKindMemoryExtract,
			DedupeKey: dedupe,
			Payload:   p,
			RunAfter:  runAt,
		})
	}

	// 1. Provider 403 error x3 -> watermark MUST NOT advance, admin health becomes degraded with sanitized Chinese summary (0 secrets!).
	now := time.Now().UTC()
	for i := 1; i <= 3; i++ {
		enqueueExtract(fmt.Sprintf("prov-err-%d", i), now.Add(time.Duration(i)*time.Second))
		_, _ = env.app.Worker.ProcessOne(ctx, now.Add(time.Duration(i+1)*time.Second))
	}
	botAfterErr, _ := env.store.GetBotByID(ctx, env.ownerID, env.bot.ID)
	if botAfterErr.LastExtractedSeq != 0 {
		t.Fatalf("provider error MUST NOT advance last_extracted_seq, got %d", botAfterErr.LastExtractedSeq)
	}
	respHealth, rawHealth := env.doJSON(t, http.MethodGet, "/v1/admin/system-settings", env.ownerToken, nil)
	if respHealth.StatusCode != http.StatusOK {
		t.Fatalf("GET admin system-settings status=%d body=%s", respHealth.StatusCode, string(rawHealth))
	}
	if strings.Contains(string(rawHealth), "sk-secret-provider-key") {
		t.Fatalf("SECURITY VIOLATION: raw provider secret leaked in admin system-settings: %s", string(rawHealth))
	}
	settingsDTO := decodeEnvelope[protocol.SystemSettingsDTO](t, rawHealth).Data
	if settingsDTO.MemoryExtractHealth == nil || settingsDTO.MemoryExtractHealth.Status != protocol.MemoryExtractHealthDegraded || settingsDTO.MemoryExtractHealth.ConsecutiveFailures < 3 {
		t.Fatalf("expected degraded memory_extract_health with >=3 failures, got %+v", settingsDTO.MemoryExtractHealth)
	}
	if strings.TrimSpace(settingsDTO.MemoryExtractHealth.LastErrorSummary) == "" {
		t.Fatalf("expected sanitized Chinese LastErrorSummary, got empty")
	}

	// 2. D6 Admin config update auto-resets extract health immediately!
	respReset, rawReset := env.doJSON(t, http.MethodPut, "/v1/admin/system-settings", env.ownerToken, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &ex2.ID,
	})
	if respReset.StatusCode != http.StatusOK {
		t.Fatalf("PUT system-settings ex2 status=%d body=%s", respReset.StatusCode, string(rawReset))
	}
	resetSettings := decodeEnvelope[protocol.SystemSettingsDTO](t, rawReset).Data
	if resetSettings.MemoryExtractHealth != nil && (resetSettings.MemoryExtractHealth.ConsecutiveFailures != 0 || resetSettings.MemoryExtractHealth.Status == protocol.MemoryExtractHealthDegraded) {
		t.Fatalf("D6 expected extract health auto-reset on model update, got %+v", resetSettings.MemoryExtractHealth)
	}

	// 3. D5 Poison-batch guard: 5 consecutive invalid JSON parses advance watermark on attempt 5 (NOT attempts 1..4).
	mode.Store("bad_json")
	for i := 1; i <= 4; i++ {
		enqueueExtract(fmt.Sprintf("poison-%d", i), now.Add(time.Duration(10+i)*time.Second))
		_, _ = env.app.Worker.ProcessOne(ctx, now.Add(time.Duration(11+i)*time.Second))
		b, _ := env.store.GetBotByID(ctx, env.ownerID, env.bot.ID)
		if b.LastExtractedSeq != 0 {
			t.Fatalf("poison attempt %d (<5) MUST NOT advance watermark, got %d", i, b.LastExtractedSeq)
		}
	}
	enqueueExtract("poison-5", now.Add(20*time.Second))
	if _, err := env.app.Worker.ProcessOne(ctx, now.Add(21*time.Second)); err != nil {
		t.Fatalf("poison attempt 5 ProcessOne: %v", err)
	}
	botAfterPoison, _ := env.store.GetBotByID(ctx, env.ownerID, env.bot.ID)
	if botAfterPoison.LastExtractedSeq < 2 {
		t.Fatalf("D5 expected watermark to advance past poison batch on attempt 5, got %d", botAfterPoison.LastExtractedSeq)
	}

	// 4. Zero-extra-LLM-call temporary memory completion cooldown (pinned stays protected).
	expAt := now.Add(24 * time.Hour)
	unpinnedTemp, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "明天去机场接机", MemoryKind: store.MemoryKindEpisodic, ExpiresAt: &expAt, Source: protocol.MemorySourceAuto, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil {
		t.Fatalf("seed unpinned temp: %v", err)
	}
	pinnedTemp, err := env.app.MemorySvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: env.ownerID, Scope: protocol.MemoryScopeGlobal, Content: "重要的置顶提醒事项", MemoryKind: store.MemoryKindEpisodic, ExpiresAt: &expAt, IsPinned: true, Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("seed pinned temp: %v", err)
	}

	uDone, _ := env.store.CreateMessage(ctx, store.Message{
		ID: uuid.NewString(), BotID: env.bot.ID, UserID: env.ownerID, Role: protocol.MessageRoleUser,
		Content: "明天去机场接机的事已经搞定了", Status: protocol.MessageStatusCompleted,
	})
	_, _ = env.store.CreateMessage(ctx, store.Message{
		ID: uuid.NewString(), BotID: env.bot.ID, UserID: env.ownerID, Role: protocol.MessageRoleAssistant,
		Content: "好的，辛苦了！", Status: protocol.MessageStatusCompleted,
	})

	tempMemID.Store(unpinnedTemp.Memory.ID)
	srcMsgID.Store(uDone.ID)
	mode.Store("complete_temp")
	callsBefore := extractCall.Load()
	enqueueExtract("complete-temp-1", now.Add(30*time.Second))
	if _, err := env.app.Worker.ProcessOne(ctx, now.Add(31*time.Second)); err != nil {
		t.Fatalf("complete-temp ProcessOne: %v", err)
	}
	if callsAfter := extractCall.Load() - callsBefore; callsAfter != 1 {
		t.Fatalf("expected exactly 1 LLM call (zero extra calls) for temp cooldown, got %d", callsAfter)
	}
	cooled, _ := env.store.GetMemoryByID(ctx, env.ownerID, unpinnedTemp.Memory.ID)
	if cooled.Tier != protocol.MemoryTierCold || cooled.Status != protocol.MemoryStatusExpired || cooled.ValidUntil == nil || cooled.ArchivedReason != store.MemoryArchivedReasonCompleted {
		t.Fatalf("expected unpinned temp memory cooled to cold/expired/completed, got %+v", cooled)
	}
	// Verify pinned memory cannot be cooled down by CompleteOrCancelMemory.
	pinRes, err := env.app.MemorySvc.CompleteOrCancelMemory(ctx, memory.CompleteOrCancelInput{
		UserID: env.ownerID, TargetMemoryID: pinnedTemp.Memory.ID, Action: store.MemoryActionComplete, Actor: protocol.MemoryActorAsyncWorker,
	})
	if err != nil || !pinRes.Skipped || pinRes.Memory.Status != protocol.MemoryStatusActive {
		t.Fatalf("expected pinned temporary memory to stay protected, err=%v out=%+v", err, pinRes)
	}
}
