package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/chat"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

// newV24ATestEnv constructs a production-mode V2.4-A test environment (LegacyEagerTools: false).
func newV24ATestEnv(
	t *testing.T,
	fp *llm.FakeProvider,
	up *v22MockUpstream,
	searchClient *http.Client,
	fetchClient *http.Client,
) (*testEnv, string, protocol.BotDTO) {
	t.Helper()
	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v24a-e2e-test-secret-key-32bytes!",
		PublicBaseURL:          "https://fairy.test.local",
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
	usageSvc := usage.NewService(memStore)
	router := llm.NewRouter(memStore, usageSvc, nil)
	if fp == nil {
		fp = llm.NewFakeProvider()
	}
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)
	router.RegisterProvider(protocol.ProviderGemini, wrappedFP)
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	_ = up
	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, app.Options{
		LLMRouter:           router,
		WebSearchHTTPClient: searchClient,
		WebFetchHTTPClient:  fetchClient,
		LegacyEagerTools:    false, // Production V2.4-A lazy mode
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := application.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap: %v", err)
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

	login := env.loginOwner(t)
	token := login.AccessToken

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	bots := decodeEnvelope[struct {
		Bots []protocol.BotDTO `json:"bots"`
	}](t, raw).Data.Bots
	return env, token, bots[0]
}

func connectV24AOAuthApps(t *testing.T, env *testEnv, token string, up *v22MockUpstream) mockOAuthApps {
	t.Helper()
	return connectMockOAuthApps(t, env, token, up)
}

func toolNames(defs []llm.ToolDefinition) map[string]bool {
	m := make(map[string]bool, len(defs))
	for _, d := range defs {
		m[d.Name] = true
	}
	return m
}

func TestV24A_E2E_MinimalCoreSet_ToolSearch_SelfHeal_MemorySilence_AndMonotonicLoadedTools(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()

	var (
		turn1Step0Tools   map[string]bool
		turn1Step0Prefix  string
		turn1Step0Dynamic string
		turn1Step1Tools   map[string]bool
		turn2Step0Tools   map[string]bool
		toolSearchLLMUsed atomic.Bool
		sawSelfHealMsg    atomic.Bool
	)

	var mainStep atomic.Int32
	var oauthApps mockOAuthApps
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		// Auxiliary tool_search LLM ranking call (DisableThinking=true, no tools)
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "fast tool router") {
			toolSearchLLMUsed.Store(true)
			return llm.FakeStreamStep{
				Chunks: []string{`{"tool_ids":["` + oauthApps.CalListTool + `"]}`},
				Usage:  llm.TokenUsage{InputTokens: 80, OutputTokens: 12},
			}
		}

		step := mainStep.Add(1)
		switch step {
		case 1:
			turn1Step0Tools = toolNames(req.Tools)
			turn1Step0Prefix = req.SystemPrefix
			turn1Step0Dynamic = req.SystemDynamic
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "call-ts", Name: "tool_search", Arguments: json.RawMessage(`{"query":"查看谷歌日历"}`)},
					// Direct call to deferred tool schedule_list WITHOUT searching first -> silent self-heal!
					{ID: "call-heal", Name: "schedule_list", Arguments: json.RawMessage(`{"scope":"bot"}`)},
					// Memory search (visible read_group) + memory_upsert (PM-1 strictly silent!)
					{ID: "call-ms", Name: "memory_search", Arguments: json.RawMessage(`{"query":"coffee"}`)},
					{ID: "call-mu", Name: "memory_upsert", Arguments: json.RawMessage(`{"scope":"global","content":"User prefers black coffee"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 200, OutputTokens: 60},
			}
		case 2:
			turn1Step1Tools = toolNames(req.Tools)
			for _, m := range req.Messages {
				if m.ToolResult != nil && m.ToolResult.CallID == "call-heal" && strings.Contains(m.ToolResult.Content, `"self_healed":true`) {
					sawSelfHealMsg.Store(true)
				}
			}
			// Re-invoke schedule_list now that its full schema was silently loaded.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "call-sched-exec", Name: "schedule_list", Arguments: json.RawMessage(`{"scope":"bot"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 280, OutputTokens: 20},
			}
		case 3:
			return llm.FakeStreamStep{
				Chunks: []string{"已为你检查完日历、提醒与记忆。"},
				Usage:  llm.TokenUsage{InputTokens: 300, OutputTokens: 30},
			}
		default:
			turn2Step0Tools = toolNames(req.Tools)
			return llm.FakeStreamStep{
				Chunks: []string{"第二轮延续已加载的工具集合。"},
				Usage:  llm.TokenUsage{InputTokens: 250, OutputTokens: 20},
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, up, nil, nil)
	oauthApps = connectV24AOAuthApps(t, env, token, up)

	// Turn 1
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "查一下我的日历、提醒和咖啡偏好",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts1 := readRunSSEEvents(t, env.server.URL, token, send1.RunID)

	// 1. Minimal core set: web_search unconfigured -> strictly 9 core tools (todo_write removed)
	// (send_message, tool_search, read_tool_overflow, memory_*, ask_user_question, approval_decide, search_conversations).
	if len(turn1Step0Tools) != 9 {
		t.Fatalf("expected 9 always-loaded core tools when web_search unconfigured, got %d: %v", len(turn1Step0Tools), turn1Step0Tools)
	}
	for _, want := range []string{"send_message", "tool_search", "read_tool_overflow", "memory_search", "memory_upsert", "memory_forget", "ask_user_question", "approval_decide", "search_conversations"} {
		if !turn1Step0Tools[want] {
			t.Fatalf("expected core tool %q in step 0, got %v", want, turn1Step0Tools)
		}
	}
	for _, forbid := range []string{"todo_write", "web_search", "web_fetch", "schedule_list", oauthApps.CalListTool, oauthApps.MailSendTool} {
		if turn1Step0Tools[forbid] {
			t.Fatalf("did not expect deferred/hidden tool %q in step 0, got %v", forbid, turn1Step0Tools)
		}
	}
	if strings.Contains(turn1Step0Prefix, "[可用能力概览]") {
		t.Fatalf("expected capability overview kept out of cached SystemPrefix")
	}
	if turn1Step0Dynamic != "" {
		t.Fatalf("V2.7: expected empty SystemDynamic (single static system block), got %q", turn1Step0Dynamic)
	}

	// 2. Step 1 should monotonically contain tool_search result + self-healed schedule_list.
	if !sawSelfHealMsg.Load() {
		t.Fatalf("expected silent self-heal response for deferred schedule_list call")
	}
	if !turn1Step1Tools[oauthApps.CalListTool] {
		t.Fatalf("expected %s loaded after tool_search, got %v", oauthApps.CalListTool, turn1Step1Tools)
	}
	if !turn1Step1Tools["schedule_list"] {
		t.Fatalf("expected schedule_list loaded via silent self-heal, got %v", turn1Step1Tools)
	}
	if !toolSearchLLMUsed.Load() {
		t.Fatalf("expected auxiliary non-thinking LLM used for tool_search")
	}

	// 3. Verify SSE events: NO error events, NO tool_start/tool_end for tool_search or memory_upsert (PM-1),
	//    NO tool_start/tool_end for self-heal transient call-heal, and L1_READ tools use capsule_mode="hidden" (V2.4.1).
	var sawMemorySearchHidden, sawMemoryUpsertSSE, sawToolSearchSSE, sawSelfHealSSE bool
	for _, ev := range evts1 {
		if ev.Event == protocol.SSEEventError {
			t.Fatalf("unexpected SSE error during self-healing turn: %+v", ev)
		}
		if ev.Event == protocol.SSEEventToolStart || ev.Event == protocol.SSEEventToolEnd {
			b, _ := json.Marshal(ev.Data)
			var p struct {
				CallID      string `json:"call_id"`
				ToolName    string `json:"tool_name"`
				CapsuleMode string `json:"capsule_mode"`
			}
			_ = json.Unmarshal(b, &p)
			if p.CallID == "call-heal" {
				sawSelfHealSSE = true
			}
			if p.ToolName == "memory_upsert" {
				sawMemoryUpsertSSE = true
			}
			if p.ToolName == "tool_search" {
				sawToolSearchSSE = true
			}
			if ev.Event == protocol.SSEEventToolEnd && p.ToolName == "memory_search" && p.CapsuleMode == "hidden" {
				sawMemorySearchHidden = true
			}
		}
	}
	if sawSelfHealSSE {
		t.Fatalf("self-healing transient deferred call must remain completely silent on SSE")
	}
	if sawMemoryUpsertSSE {
		t.Fatalf("PM-1 violation: memory_upsert emitted tool_start/tool_end SSE event")
	}
	if sawToolSearchSSE {
		t.Fatalf("tool_search should stay hidden from user-facing tool_start/tool_end SSE events")
	}
	if !sawMemorySearchHidden {
		t.Fatalf("expected memory_search to emit tool_end with capsule_mode=hidden under V2.4.1")
	}

	// 4. Verify usage_ledger recorded call_type="tool_search".
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/admin/usage?call_type=tool_search", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin usage tool_search status=%d body=%s", resp.StatusCode, string(raw))
	}
	usageResp := decodeEnvelope[protocol.AdminUsageResponse](t, raw).Data
	if usageResp.Total.RequestCount < 1 {
		t.Fatalf("expected >= 1 usage_ledger call with call_type=tool_search, got %+v", usageResp.Total)
	}

	// 5. V2.4.1: Verify persisted assistant message leaves ZERO read-only capsule rows in messages.tool_traces
	//    (neither memory_search nor schedule_list nor memory_upsert should persist as read-only trace rows).
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=10", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list messages status=%d body=%s", resp.StatusCode, string(raw))
	}
	msgs := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages
	var asstMsg *protocol.MessageDTO
	for i := range msgs {
		if msgs[i].Role == protocol.MessageRoleAssistant && msgs[i].ParentUserMessageID != nil && *msgs[i].ParentUserMessageID == send1.UserMessage.ID {
			asstMsg = &msgs[i]
			break
		}
	}
	if asstMsg == nil {
		t.Fatalf("assistant message not found")
	}
	if len(asstMsg.ToolTraces) != 0 {
		t.Fatalf("V2.4.1 violation: read-only tools must not persist in messages.tool_traces, got %+v", asstMsg.ToolTraces)
	}

	// 6. Turn 2 in same topic segment restores persisted topic_segments.loaded_tools monotonically.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "继续查一下我的日历、提醒和咖啡偏好",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 2 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, send2.RunID)

	if !turn2Step0Tools[oauthApps.CalListTool] || !turn2Step0Tools["schedule_list"] {
		t.Fatalf("expected turn 2 to inherit persisted loaded_tools monotonically, got %v", turn2Step0Tools)
	}
}

type appTestRewriteRT struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt appTestRewriteRT) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func newMockExaHTTPClient(srv *httptest.Server) *http.Client {
	u, _ := url.Parse(srv.URL)
	return &http.Client{
		Transport: appTestRewriteRT{
			target: u,
			base:   srv.Client().Transport,
		},
	}
}

func TestV24A_E2E_WebSearch_AdminConfig_TestEndpoint_SSRF_AndWebFetch(t *testing.T) {
	mockWeb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"title":      "Fairy V2.4 Release Notes",
						"url":        "https://docs.fairy.test/v24",
						"highlights": []string{"Fairy V2.4 introduces Tool Engine v2 and cloud web_search."},
					},
				},
			})
		case "/contents":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"id":            "https://docs.fairy.test/v24",
						"url":           "https://docs.fairy.test/v24",
						"title":         "Fairy Docs",
						"publishedDate": "2026-06-01T00:00:00.000Z",
						"text":          "# Fairy Engine\n\nClean markdown paragraph extracted by Exa contents.",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mockWeb.Close)

	fp := llm.NewFakeProvider()
	var step0Tools map[string]bool
	var callNum atomic.Int32
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "memory extractor") {
			return llm.FakeStreamStep{
				Chunks: []string{`[]`},
				Usage:  llm.TokenUsage{InputTokens: 50, OutputTokens: 5},
			}
		}
		n := callNum.Add(1)
		switch n {
		case 1:
			step0Tools = toolNames(req.Tools)
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "ws-1", Name: "web_search", Arguments: json.RawMessage(`{"query":"Fairy V2.4"}`)},
					{ID: "wf-1", Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://docs.fairy.test/v24"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 200, OutputTokens: 40},
			}
		default:
			return llm.FakeStreamStep{
				Chunks: []string{"根据搜索结果，Fairy V2.4 带来了工具引擎 v2。"},
				Usage:  llm.TokenUsage{InputTokens: 320, OutputTokens: 30},
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, newMockExaHTTPClient(mockWeb), nil)

	// 1. Configure Exa via admin REST API.
	resp, raw := env.doJSON(t, http.MethodPut, "/v1/admin/settings/web-search", token, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderExa,
		APIKey:         "exa-secret-test-key-9999",
		TimeoutSeconds: 15,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT web-search config status=%d body=%s", resp.StatusCode, string(raw))
	}
	wsCfg := decodeEnvelope[protocol.WebSearchConfigDTO](t, raw).Data
	if !wsCfg.Enabled || !wsCfg.HasAPIKey || wsCfg.APIKeyMasked == "exa-secret-test-key-9999" || wsCfg.Provider != protocol.WebSearchProviderExa {
		t.Fatalf("unexpected web search config DTO: %+v", wsCfg)
	}

	// 2. GET /v1/admin/settings exposes web_search + tool_overflow_stats.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/admin/settings", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET admin settings status=%d body=%s", resp.StatusCode, string(raw))
	}
	sysSettings := decodeEnvelope[protocol.SystemSettingsDTO](t, raw).Data
	if sysSettings.WebSearch == nil || !sysSettings.WebSearch.Enabled || sysSettings.ToolOverflowStats == nil {
		t.Fatalf("expected web_search and tool_overflow_stats in admin settings, got %+v", sysSettings)
	}

	// 3. POST /v1/admin/settings/web-search/test executes built-in lightweight Exa probe.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/settings/web-search/test", token, protocol.TestWebSearchRequest{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST web-search test status=%d body=%s", resp.StatusCode, string(raw))
	}
	testResp := decodeEnvelope[protocol.TestWebSearchResponse](t, raw).Data
	if !testResp.OK || testResp.Count != 1 || testResp.Provider != "exa" {
		t.Fatalf("unexpected test web search response: %+v", testResp)
	}

	// 4. Send chat turn -> web_search appears in core set, zero citations emitted on SSE & persisted!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "搜索一下 Fairy V2.4 的特性",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send chat status=%d body=%s", resp.StatusCode, string(raw))
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts := readRunSSEEvents(t, env.server.URL, token, sendResp.RunID)

	if len(step0Tools) != 10 || !step0Tools["web_search"] || !step0Tools["send_message"] || !step0Tools["search_conversations"] || step0Tools["todo_write"] {
		t.Fatalf("expected exactly 10 core tools including send_message, web_search and search_conversations (no todo_write), got %d: %v", len(step0Tools), step0Tools)
	}
	sawWebSearchToolEnd := false
	for _, ev := range evts {
		if ev.Event == protocol.SSEEventToolEnd {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEToolEndPayload
			_ = json.Unmarshal(b, &p)
			if p.ToolName == "web_search" {
				sawWebSearchToolEnd = true
				if len(p.Citations) != 0 {
					t.Fatalf("expected web_search SSE tool_end event to emit zero citations, got %+v", p.Citations)
				}
			}
		}
	}
	if !sawWebSearchToolEnd {
		t.Fatalf("expected web_search SSE tool_end event")
	}

	// Verify persisted message has zero citations.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=10", token, nil)
	msgs := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages
	var foundCitations int
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleAssistant && m.ParentUserMessageID != nil && *m.ParentUserMessageID == sendResp.UserMessage.ID {
			foundCitations += len(m.Citations)
		}
	}
	if foundCitations != 0 {
		t.Fatalf("expected 0 persisted citations on assistant message, got %d", foundCitations)
	}

	// 5. V2.18: Loopback / plaintext HTTP base_url for Exa is strictly blocked by SSRF guard!
	envInternal, tokenInternal, _ := newV24ATestEnv(t, nil, nil, nil, nil)
	resp, raw = envInternal.doJSON(t, http.MethodPut, "/v1/admin/settings/web-search", tokenInternal, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderExa,
		BaseURL:  mockWeb.URL + "/search",
		APIKey:   "exa-blocked-key",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 SSRF/HTTP block for loopback Exa base_url, got status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Meanwhile web_fetch on default SSRF-guarded client MUST block loopback 127.0.0.1!
	if _, err := envInternal.app.WebToolsSvc.Fetch(context.Background(), mockWeb.URL+"/article", "", store.Model{}); err == nil {
		t.Fatalf("expected web_fetch to block private loopback URL via SSRF guard")
	}
}

func TestV24A_E2E_OverflowTruncation_ReadToolOverflow_AndHourlyGCStats(t *testing.T) {
	middleMarker := "UNIQUE_MIDDLE_SECRET_MARKER_2026"
	hugeText := strings.Repeat("头部内容A", 4000) +
		middleMarker +
		strings.Repeat("尾部内容Z", 7000)

	mockPage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{{
				"id":    "https://docs.fairy.test/huge",
				"url":   "https://docs.fairy.test/huge",
				"title": "Huge Document",
				"text":  hugeText,
			}},
		})
	}))
	t.Cleanup(mockPage.Close)

	fp := llm.NewFakeProvider()
	var (
		capturedRefID   string
		sawMiddleInRead atomic.Bool
		callNum         atomic.Int32
	)
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "memory extractor") {
			return llm.FakeStreamStep{
				Chunks: []string{`[]`},
				Usage:  llm.TokenUsage{InputTokens: 50, OutputTokens: 5},
			}
		}
		n := callNum.Add(1)
		switch n {
		case 1:
			// First call to deferred web_fetch -> silently self-heals schema.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "wf-heal", Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://docs.fairy.test/huge"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 150, OutputTokens: 20},
			}
		case 2:
			// Second call now executes web_fetch and produces >30K runes -> 30/70 truncated + ovf_ blob!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "wf-huge", Name: "web_fetch", Arguments: json.RawMessage(`{"url":"https://docs.fairy.test/huge"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 200, OutputTokens: 30},
			}
		case 3:
			// Extract ovf_... ref_id from truncated tool output.
			for _, m := range req.Messages {
				if m.ToolResult != nil && m.ToolResult.CallID == "wf-huge" {
					if idx := strings.Index(m.ToolResult.Content, "ovf_"); idx >= 0 {
						rest := m.ToolResult.Content[idx:]
						end := 4
						for end < len(rest) && ((rest[end] >= '0' && rest[end] <= '9') || (rest[end] >= 'a' && rest[end] <= 'f')) {
							end++
						}
						capturedRefID = rest[:end]
					}
				}
			}
			args, _ := json.Marshal(map[string]any{
				"ref_id": capturedRefID,
				"offset": 19000,
				"limit":  4000,
			})
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "ovf-read", Name: "read_tool_overflow", Arguments: args},
				},
				Usage: llm.TokenUsage{InputTokens: 400, OutputTokens: 30},
			}
		default:
			for _, m := range req.Messages {
				if m.ToolResult != nil && m.ToolResult.CallID == "ovf-read" {
					if strings.Contains(m.ToolResult.Content, middleMarker) {
						sawMiddleInRead.Store(true)
					}
				}
			}
			return llm.FakeStreamStep{
				Chunks: []string{"已分段读取完整输出并定位到中间标记。"},
				Usage:  llm.TokenUsage{InputTokens: 500, OutputTokens: 30},
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, newMockExaHTTPClient(mockPage), nil)
	if _, err := env.app.AdminSvc.UpdateWebSearchConfig(context.Background(), protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderExa,
		APIKey:         "exa-overflow-e2e-key",
		TimeoutSeconds: 10,
	}); err != nil {
		t.Fatalf("UpdateWebSearchConfig: %v", err)
	}

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "读取那个超长网页并找出中间标记",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send chat status=%d body=%s", resp.StatusCode, string(raw))
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, sendResp.RunID)

	if capturedRefID == "" || !strings.HasPrefix(capturedRefID, "ovf_") {
		t.Fatalf("expected truncated web_fetch output to include ovf_ ref_id, got %q", capturedRefID)
	}
	if !sawMiddleInRead.Load() {
		t.Fatalf("expected read_tool_overflow to retrieve middle marker %q from stored overflow blob", middleMarker)
	}

	// OPS-4: admin settings reflects live blob count & bytes.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/admin/settings", token, nil)
	settingsBefore := decodeEnvelope[protocol.SystemSettingsDTO](t, raw).Data
	if settingsBefore.ToolOverflowStats == nil || settingsBefore.ToolOverflowStats.BlobCount != 1 || settingsBefore.ToolOverflowStats.TotalBytes <= 0 {
		t.Fatalf("expected 1 overflow blob in admin settings, got %+v", settingsBefore.ToolOverflowStats)
	}

	// Advance clock past 24h TTL and run overflow_gc worker job.
	future := time.Now().UTC().Add(26 * time.Hour)
	_, err := env.store.EnqueueJob(context.Background(), store.BGJob{
		Kind:      store.JobKindOverflowGC,
		DedupeKey: "overflow_gc_test",
		Payload:   json.RawMessage(`{}`),
		RunAfter:  future.Add(-time.Second),
	})
	if err != nil {
		t.Fatalf("EnqueueJob overflow_gc: %v", err)
	}
	for {
		processed, pErr := env.app.Worker.ProcessOne(context.Background(), future)
		if pErr != nil {
			t.Fatalf("Worker.ProcessOne: %v", pErr)
		}
		if !processed {
			break
		}
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/admin/settings", token, nil)
	settingsAfter := decodeEnvelope[protocol.SystemSettingsDTO](t, raw).Data
	if settingsAfter.ToolOverflowStats == nil ||
		settingsAfter.ToolOverflowStats.BlobCount != 0 ||
		settingsAfter.ToolOverflowStats.LastGCDeleted != 1 ||
		settingsAfter.ToolOverflowStats.LastGCFreedByte <= 0 ||
		settingsAfter.ToolOverflowStats.LastGCAt == nil {
		t.Fatalf("expected overflow_gc stats updated in admin settings, got %+v", settingsAfter.ToolOverflowStats)
	}
}

func TestV24A_E2E_RememberForTurn_L2Receipt_AndL3AlwaysRequiresApproval(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	var step atomic.Int32
	var oauthApps mockOAuthApps
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "fast tool router") {
			return llm.FakeStreamStep{
				Chunks: []string{`{"tool_ids":["` + oauthApps.MailSendTool + `","` + oauthApps.CalDeleteTool + `"]}`},
				Usage:  llm.TokenUsage{InputTokens: 50, OutputTokens: 10},
			}
		}
		switch step.Add(1) {
		case 1:
			// Load deferred write tools via tool_search first.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "ts-1", Name: "tool_search", Arguments: json.RawMessage(`{"query":"mail send calendar delete"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
			}
		case 2:
			// First L2 write -> triggers confirmation card.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "gm-1", Name: oauthApps.MailSendTool, Arguments: json.RawMessage(`{"to":"a@example.com","subject":"One","body":"Body 1"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 120, OutputTokens: 30},
			}
		case 3:
			// After approve with remember_for_turn_scope="same_tool":
			// 1) Second mail send should auto-execute with capsule_mode="receipt" (PM-6)!
			// 2) Subsequent destructive calendar delete MUST STILL pause for confirmation!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "gm-2", Name: oauthApps.MailSendTool, Arguments: json.RawMessage(`{"to":"b@example.com","subject":"Two","body":"Body 2"}`)},
					{ID: "cal-del-1", Name: oauthApps.CalDeleteTool, Arguments: json.RawMessage(`{"calendar_id":"primary","event_id":"ev-1"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 180, OutputTokens: 40},
			}
		case 4:
			// Even if L3 approval request tried remember_for_turn_scope="same_tool", a second destructive delete MUST STILL pause!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "cal-del-2", Name: oauthApps.CalDeleteTool, Arguments: json.RawMessage(`{"calendar_id":"primary","event_id":"ev-2"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 200, OutputTokens: 30},
			}
		default:
			return llm.FakeStreamStep{
				Chunks: []string{"全部处理完成。"},
				Usage:  llm.TokenUsage{InputTokens: 200, OutputTokens: 20},
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, up, nil, nil)
	oauthApps = connectV24AOAuthApps(t, env, token, up)

	// Turn 1 -> pauses for gmail_send_message #1.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "发两封邮件并删除会议",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send status=%d body=%s", resp.StatusCode, string(raw))
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts1 := readRunSSEEvents(t, env.server.URL, token, sendResp.RunID)

	var firstApprovalID string
	for _, ev := range evts1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			firstApprovalID = p.ApprovalID
			if p.Approval == nil || !p.Approval.AllowRememberForTurn {
				t.Fatalf("expected L2 write approval to set allow_remember_for_turn=true, got %+v", p.Approval)
			}
		}
	}
	if firstApprovalID == "" {
		t.Fatalf("expected first approval_required SSE event")
	}

	// Approve L2 with remember_for_turn_scope="same_tool".
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+firstApprovalID+"/approve", token, protocol.ApproveToolApprovalRequest{
		RememberForTurnScope: protocol.RememberForTurnScopeSameTool,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve L2 status=%d body=%s", resp.StatusCode, string(raw))
	}
	dec1 := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if dec1.RunID == "" {
		t.Fatalf("expected resume run_id after approving latest turn card")
	}
	evts2 := readRunSSEEvents(t, env.server.URL, token, dec1.RunID)

	var (
		sawReceiptForSecondGmail bool
		l3ApprovalID             string
	)
	for _, ev := range evts2 {
		if ev.Event == protocol.SSEEventToolEnd {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEToolEndPayload
			_ = json.Unmarshal(b, &p)
			if p.ToolName == oauthApps.MailSendTool && p.CapsuleMode == "receipt" {
				sawReceiptForSecondGmail = true
			}
		}
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			l3ApprovalID = p.ApprovalID
			if p.Approval == nil || p.Approval.RiskLevel != protocol.ToolApprovalRiskDestructive || p.Approval.AllowRememberForTurn {
				t.Fatalf("expected destructive L3 card with allow_remember_for_turn=false, got %+v", p.Approval)
			}
		}
	}
	if !sawReceiptForSecondGmail {
		t.Fatalf("PM-6: expected second gmail_send_message in same run to execute directly with capsule_mode=receipt; gmailSendCount=%d evts2=%+v", up.gmailSendCount.Load(), evts2)
	}
	if up.gmailSendCount.Load() != 2 {
		t.Fatalf("expected 2 Gmail sends executed (1st approved + 2nd remembered for turn), got %d", up.gmailSendCount.Load())
	}
	if l3ApprovalID == "" || up.calDeleteCount.Load() != 0 {
		t.Fatalf("expected destructive calendar delete to pause for confirmation (calDeleteCount=%d, l3ApprovalID=%q)", up.calDeleteCount.Load(), l3ApprovalID)
	}

	// Approve L3 while passing remember_for_turn_scope="same_tool" -> MUST be ignored for destructive L3!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+l3ApprovalID+"/approve", token, protocol.ApproveToolApprovalRequest{
		RememberForTurnScope: protocol.RememberForTurnScopeSameTool,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve L3 status=%d body=%s", resp.StatusCode, string(raw))
	}
	dec2 := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	evts3 := readRunSSEEvents(t, env.server.URL, token, dec2.RunID)

	var secondL3ApprovalID string
	for _, ev := range evts3 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			secondL3ApprovalID = p.ApprovalID
		}
	}
	if secondL3ApprovalID == "" || up.calDeleteCount.Load() != 1 {
		t.Fatalf("PM-6 red line violated: second destructive delete must still require confirmation! calDeleteCount=%d secondL3=%q", up.calDeleteCount.Load(), secondL3ApprovalID)
	}
}

func TestV24A_E2E_VerbalApproval_Approve_Cancel_Edit_AndPM2HighRiskRefusal(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()

	var (
		pendingL2ID        string
		pendingCancelID    string
		pendingEditID      string
		pendingL3ID        string
		sawPendingBlock    atomic.Bool
		sawApprovalTool    atomic.Bool
		sawPM2RefusalInRes atomic.Bool
	)
	var oauthApps mockOAuthApps
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "fast tool router") {
			return llm.FakeStreamStep{
				Chunks: []string{`{"tool_ids":["` + oauthApps.MailSendTool + `","` + oauthApps.CalDeleteTool + `"]}`},
				Usage:  llm.TokenUsage{InputTokens: 50, OutputTokens: 10},
			}
		}
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "memory extractor") {
			return llm.FakeStreamStep{Chunks: []string{`[]`}}
		}
		tools := toolNames(req.Tools)
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "<pending_approvals>") {
				sawPendingBlock.Store(true)
			}
		}
		if tools["approval_decide"] {
			sawApprovalTool.Store(true)
		}

		// Inspect the latest message (tool_result or user message) to drive deterministic multi-turn behavior.
		last := req.Messages[len(req.Messages)-1]
		if last.ToolResult != nil {
			switch last.ToolResult.CallID {
			case "va-1":
				return llm.FakeStreamStep{Chunks: []string{"好的，邮件已发出。"}, Usage: llm.TokenUsage{InputTokens: 150, OutputTokens: 20}}
			case "vc-1":
				return llm.FakeStreamStep{Chunks: []string{"已取消发送。"}, Usage: llm.TokenUsage{InputTokens: 150, OutputTokens: 20}}
			case "ve-1":
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{ID: "g3-rev", Name: oauthApps.MailSendTool, Arguments: json.RawMessage(`{"to":"new@example.com","subject":"Revised","body":"Updated"}`)}},
					Usage:     llm.TokenUsage{InputTokens: 180, OutputTokens: 20},
				}
			case "vd-1":
				if strings.Contains(last.ToolResult.Content, chat.HighRiskVerbalApprovalRefusal) {
					sawPM2RefusalInRes.Store(true)
				}
				return llm.FakeStreamStep{
					Chunks: []string{chat.HighRiskVerbalApprovalRefusal},
					Usage:  llm.TokenUsage{InputTokens: 180, OutputTokens: 30},
				}
			}
		}

		// Find latest user message text (strip any <retrieved_context> prefix).
		lastUser := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == llm.RoleUser {
				lastUser = req.Messages[i].Content
				if idx := strings.LastIndex(lastUser, "</retrieved_context>"); idx >= 0 {
					lastUser = strings.TrimSpace(lastUser[idx+len("</retrieved_context>"):])
				}
				break
			}
		}

		switch {
		case strings.Contains(lastUser, "发邮件给 v@example.com"):
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "g1", Name: oauthApps.MailSendTool, Arguments: json.RawMessage(`{"to":"v@example.com","subject":"Hi","body":"Verbal"}`)}},
				Usage:     llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "发吧"):
			args, _ := json.Marshal(map[string]any{"approval_id": pendingL2ID, "decision": "approve"})
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "va-1", Name: "approval_decide", Arguments: args}},
				Usage:     llm.TokenUsage{InputTokens: 150, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "再发一封"):
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "g2", Name: oauthApps.MailSendTool, Arguments: json.RawMessage(`{"to":"c@example.com","subject":"CancelMe","body":"Nope"}`)}},
				Usage:     llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "算了别发了"):
			args, _ := json.Marshal(map[string]any{"approval_id": pendingCancelID, "decision": "cancel"})
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "vc-1", Name: "approval_decide", Arguments: args}},
				Usage:     llm.TokenUsage{InputTokens: 150, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "发给 old@example.com"):
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "g3", Name: oauthApps.MailSendTool, Arguments: json.RawMessage(`{"to":"old@example.com","subject":"Draft","body":"Old"}`)}},
				Usage:     llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "改发给 new@example.com"):
			args, _ := json.Marshal(map[string]any{"approval_id": pendingEditID, "decision": "edit"})
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "ve-1", Name: "approval_decide", Arguments: args}},
				Usage:     llm.TokenUsage{InputTokens: 150, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "删除日历事件 ev-99"):
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "d1", Name: oauthApps.CalDeleteTool, Arguments: json.RawMessage(`{"calendar_id":"primary","event_id":"ev-99"}`)}},
				Usage:     llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "确认删掉吧"):
			args, _ := json.Marshal(map[string]any{"approval_id": pendingL3ID, "decision": "approve"})
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "vd-1", Name: "approval_decide", Arguments: args}},
				Usage:     llm.TokenUsage{InputTokens: 150, OutputTokens: 20},
			}
		default:
			return llm.FakeStreamStep{Chunks: []string{"OK"}, Usage: llm.TokenUsage{InputTokens: 50, OutputTokens: 5}}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, up, nil, nil)
	oauthApps = connectV24AOAuthApps(t, env, token, up)

	extractApprovalID := func(evts []protocol.SSEEnvelope) string {
		for _, ev := range evts {
			if ev.Event == protocol.SSEEventApprovalRequired {
				b, _ := json.Marshal(ev.Data)
				var p protocol.SSEApprovalRequiredPayload
				_ = json.Unmarshal(b, &p)
				return p.ApprovalID
			}
		}
		return ""
	}

	// --- Subcase A: Verbal Approve L2 ---
	_, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "发邮件给 v@example.com"})
	s1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evtsS1 := readRunSSEEvents(t, env.server.URL, token, s1.RunID)
	pendingL2ID = extractApprovalID(evtsS1)
	if pendingL2ID == "" {
		t.Fatalf("expected pending L2 card; evtsS1=%+v", evtsS1)
	}

	_, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "发吧"})
	s2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, s2.RunID)

	if !sawPendingBlock.Load() || !sawApprovalTool.Load() {
		t.Fatalf("expected <pending_approvals> block and dynamic-tail approval_decide tool when pending card exists")
	}
	if up.gmailSendCount.Load() != 1 {
		t.Fatalf("expected verbal approve to execute Gmail send once, got %d", up.gmailSendCount.Load())
	}
	_, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/approvals", token, nil)
	apps := decodeEnvelope[protocol.ListBotApprovalsResponse](t, raw).Data.Approvals
	var foundVerbalApprove bool
	for _, a := range apps {
		if a.ID == pendingL2ID && a.Status == protocol.ToolApprovalSucceeded && a.DecidedVia == "verbal" && a.DecidedByMessageID != nil && *a.DecidedByMessageID == s2.UserMessage.ID {
			foundVerbalApprove = true
		}
	}
	if !foundVerbalApprove {
		t.Fatalf("expected L2 approval audited as succeeded/verbal with decided_by_message_id=%s, got %+v", s2.UserMessage.ID, apps)
	}

	// --- Subcase B: Verbal Cancel L2 ---
	_, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "再发一封"})
	s3 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	pendingCancelID = extractApprovalID(readRunSSEEvents(t, env.server.URL, token, s3.RunID))

	_, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "算了别发了"})
	s4 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, s4.RunID)

	_, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/approvals", token, nil)
	apps = decodeEnvelope[protocol.ListBotApprovalsResponse](t, raw).Data.Approvals
	var foundVerbalCancel bool
	for _, a := range apps {
		if a.ID == pendingCancelID && a.Status == protocol.ToolApprovalCanceled && a.DecidedVia == "verbal" && a.CancelReason == "user_canceled" {
			foundVerbalCancel = true
		}
	}
	if !foundVerbalCancel {
		t.Fatalf("expected verbal cancel audited with cancel_reason=user_canceled, got %+v", apps)
	}

	// --- Subcase C: Verbal Edit L2 -> supersedes old card & creates fresh pending card ---
	_, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "发给 old@example.com"})
	s5 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	pendingEditID = extractApprovalID(readRunSSEEvents(t, env.server.URL, token, s5.RunID))

	_, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "改发给 new@example.com"})
	s6 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	newEditCardID := extractApprovalID(readRunSSEEvents(t, env.server.URL, token, s6.RunID))
	if newEditCardID == "" || newEditCardID == pendingEditID {
		t.Fatalf("expected verbal edit to create a fresh pending card, old=%q new=%q", pendingEditID, newEditCardID)
	}
	_, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/approvals", token, nil)
	apps = decodeEnvelope[protocol.ListBotApprovalsResponse](t, raw).Data.Approvals
	var foundSuperseded bool
	for _, a := range apps {
		if a.ID == pendingEditID && a.Status == protocol.ToolApprovalCanceled && a.CancelReason == "superseded_by_verbal_edit" {
			foundSuperseded = true
		}
	}
	if !foundSuperseded {
		t.Fatalf("expected old card canceled with cancel_reason=superseded_by_verbal_edit, got %+v", apps)
	}
	// Cancel the revised card and drain any resume run before moving to Subcase D so bot is idle.
	_, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+newEditCardID+"/cancel", token, nil)
	if decC := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data; decC.RunID != "" {
		_ = readRunSSEEvents(t, env.server.URL, token, decC.RunID)
	}

	// --- Subcase D: PM-2 Red High-Risk Destructive Verbal Refusal ---
	_, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "删除日历事件 ev-99"})
	s7 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	pendingL3ID = extractApprovalID(readRunSSEEvents(t, env.server.URL, token, s7.RunID))
	if pendingL3ID == "" {
		t.Fatalf("expected pending destructive L3 card")
	}

	_, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "确认删掉吧"})
	s8 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, s8.RunID)

	if !sawPM2RefusalInRes.Load() {
		t.Fatalf("PM-2 violation: expected approval_decide tool result to include exact refusal %q", chat.HighRiskVerbalApprovalRefusal)
	}
	if up.calDeleteCount.Load() != 0 {
		t.Fatalf("PM-2 violation: destructive delete MUST NOT execute via verbal approval, calDeleteCount=%d", up.calDeleteCount.Load())
	}
	_, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/approvals", token, nil)
	apps = decodeEnvelope[protocol.ListBotApprovalsResponse](t, raw).Data.Approvals
	var l3StillPending bool
	for _, a := range apps {
		if a.ID == pendingL3ID && a.Status == protocol.ToolApprovalPending {
			l3StillPending = true
		}
	}
	if !l3StillPending {
		t.Fatalf("PM-2: destructive L3 card must remain pending for button confirmation, got %+v", apps)
	}
}

func TestV24A_E2E_P1_3_ScheduledRejectsRememberForTurn(t *testing.T) {
	ctx := context.Background()
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, token, bot := newV24ATestEnv(t, fp, up, nil, nil)
	oauthApps := connectV24AOAuthApps(t, env, token, up)

	clk := newV23Clock(time.Date(2026, 9, 2, 7, 50, 0, 0, time.UTC))
	env.app.SchedulerSvc.SetClock(clk)

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/schedules", token, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "定时邮件双发测试",
		Instruction: "连续发送两封提醒邮件",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "08:00",
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule: status=%d body=%s", resp.StatusCode, string(raw))
	}

	var sentCount atomic.Int32
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 {
			return llm.FakeStreamStep{Chunks: []string{`{"tool_ids":["` + oauthApps.MailSendTool + `"]}`}}
		}
		last := req.Messages[len(req.Messages)-1]
		if last.ToolResult != nil && strings.Contains(last.ToolResult.Content, `"self_healed":true`) {
			// Re-issue the first write call right after self-healing loaded its schema.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sc-g1-real",
					Name:      oauthApps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"a@example.com","subject":"Scheduled 1","body":"First"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 220, OutputTokens: 30},
			}
		}
		if last.ToolResult != nil && (last.ToolResult.CallID == "sc-g1" || last.ToolResult.CallID == "sc-g1-real") {
			// Resumed after user approved the 1st scheduled email -> attempt a 2nd mail send!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sc-g2",
					Name:      oauthApps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"b@example.com","subject":"Scheduled 2","body":"Second"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 250, OutputTokens: 30},
			}
		}
		if sentCount.Add(1) == 1 {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "sc-g1",
					Name:      oauthApps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"a@example.com","subject":"Scheduled 1","body":"First"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 200, OutputTokens: 30},
			}
		}
		return llm.FakeStreamStep{Chunks: []string{"完成"}, Usage: llm.TokenUsage{InputTokens: 250, OutputTokens: 10}}
	}

	clk.Set(time.Date(2026, 9, 2, 8, 0, 5, 0, time.UTC))
	if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("scheduler tick: %v", err)
	}

	// Wait for scheduled L2 approval card to land.
	var firstCard protocol.ToolApprovalDTO
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/approvals", token, nil)
		apps := decodeEnvelope[protocol.ListBotApprovalsResponse](t, raw).Data.Approvals
		for _, a := range apps {
			if a.Status == protocol.ToolApprovalPending && a.Source == protocol.ToolApprovalSourceScheduled {
				firstCard = a
				break
			}
		}
		if firstCard.ID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if firstCard.ID == "" {
		t.Fatalf("expected pending scheduled approval card")
	}
	if firstCard.AllowRememberForTurn {
		t.Fatalf("P1-3: scheduled approval card MUST have AllowRememberForTurn=false, got %+v", firstCard)
	}

	// Even if a client forcibly sends remember_for_turn_scope="same_tool", scheduled resume MUST NOT skip 2nd confirmation!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+firstCard.ID+"/approve", token, protocol.ApproveToolApprovalRequest{
		RememberForTurnScope: protocol.RememberForTurnScopeSameTool,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve scheduled card: status=%d body=%s", resp.StatusCode, string(raw))
	}
	dec := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if dec.RunID == "" {
		t.Fatalf("expected resume run_id for scheduled approval")
	}
	evts := readRunSSEEvents(t, env.server.URL, token, dec.RunID)
	var secondCardID string
	for _, ev := range evts {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			secondCardID = p.ApprovalID
			if p.Approval != nil && p.Approval.AllowRememberForTurn {
				t.Fatalf("P1-3: second scheduled approval card MUST also have AllowRememberForTurn=false")
			}
		}
	}
	if secondCardID == "" || up.gmailSendCount.Load() != 1 {
		t.Fatalf("P1-3 violation: scheduled resume skipped 2nd write confirmation! gmailSendCount=%d secondCardID=%q", up.gmailSendCount.Load(), secondCardID)
	}
}

func TestV24A_E2E_P1_5_RuntimeWatermarkFoldingAndSegmentPersistence(t *testing.T) {
	ctx := context.Background()

	shortBody := "短工具输出内容（小于600字符，绝对不应被折叠）"
	longBody := strings.Repeat("这是一段用于验证运行时水位线微折叠机制的长网页正文资料。", 950) // ~24,700 runes, < 30,000 overflow limit

	fetchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reqBody struct {
			URLs []string `json:"urls"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		target := ""
		if len(reqBody.URLs) > 0 {
			target = reqBody.URLs[0]
		}
		w.Header().Set("Content-Type", "application/json")
		text := target + "\n" + longBody
		if strings.HasSuffix(target, "/p1") {
			text = shortBody
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{{
				"id":    target,
				"url":   target,
				"title": "Doc",
				"text":  text,
			}},
		})
	}))
	defer fetchSrv.Close()

	fp := llm.NewFakeProvider()
	var (
		stepIdx         atomic.Int32
		sawFolded       atomic.Bool
		sawShortIntact  atomic.Bool
		keptRecentCount atomic.Int32
	)
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 {
			return llm.FakeStreamStep{Chunks: []string{`[]`}}
		}
		last := req.Messages[len(req.Messages)-1]
		if last.ToolResult != nil && strings.Contains(last.ToolResult.Content, `"self_healed":true`) {
			// Retry /p1 immediately after self-healing loaded web_fetch schema.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "wf-1-real",
					Name:      "web_fetch",
					Arguments: json.RawMessage(`{"url":"https://docs.fairy.test/p1"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 1000, OutputTokens: 50},
			}
		}
		n := stepIdx.Add(1)
		if n <= 6 {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "wf-" + string(rune('0'+n)),
					Name:      "web_fetch",
					Arguments: json.RawMessage(`{"url":"https://docs.fairy.test/p` + string(rune('0'+n)) + `"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 1000, OutputTokens: 50},
			}
		}
		// Inspect all real web_fetch results (excluding any initial self_healed JSON message):
		// p1 (short <600 runes) stays intact, p2 & p3 (large) are folded, p4..p6 (latest 3) stay intact!
		var realResults []string
		for _, m := range req.Messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil && !strings.Contains(m.ToolResult.Content, `"self_healed":true`) {
				realResults = append(realResults, m.ToolResult.Content)
			}
		}
		if len(realResults) == 6 {
			if strings.Contains(realResults[0], shortBody) && !strings.HasPrefix(realResults[0], "[旧工具输出已折叠：") {
				sawShortIntact.Store(true)
			}
			if strings.HasPrefix(realResults[1], "[Folded earlier tool output: web_fetch") && strings.HasPrefix(realResults[2], "[Folded earlier tool output: web_fetch") {
				sawFolded.Store(true)
			}
			var recent int32
			for _, tr := range realResults[3:] {
				if !strings.HasPrefix(tr, "[Folded earlier tool output:") && strings.Contains(tr, "水位线微折叠") {
					recent++
				}
			}
			keptRecentCount.Store(recent)
		}
		return llm.FakeStreamStep{
			Chunks: []string{"已汇总全部 6 篇资料。"},
			Usage:  llm.TokenUsage{InputTokens: 1500, OutputTokens: 40},
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, newMockExaHTTPClient(fetchSrv), nil)
	if _, err := env.app.AdminSvc.UpdateWebSearchConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderExa,
		APIKey:         "exa-p15-fold-key",
		TimeoutSeconds: 10,
	}); err != nil {
		t.Fatalf("UpdateWebSearchConfig: %v", err)
	}

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "抓取 6 篇资料并汇总",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send status=%d body=%s", resp.StatusCode, string(raw))
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	_ = readRunSSEEvents(t, env.server.URL, token, sendResp.RunID)

	if !sawFolded.Load() {
		t.Fatalf("P1-5: expected FoldOldToolOutputs to fold older large tool outputs (p2, p3) before step 7 LLM call")
	}
	if !sawShortIntact.Load() {
		t.Fatalf("P1-5: expected short tool output (<600 runes, p1) to remain unfolded")
	}
	if keptRecentCount.Load() != 3 {
		t.Fatalf("P1-5: expected latest 3 tool outputs (p4..p6) preserved intact, got %d", keptRecentCount.Load())
	}

	// Verify watermark persisted monotonically on topic_segments.tool_outputs_cleared_through!
	owner, err := env.store.GetUserByEmail(ctx, "owner@fairy.test")
	if err != nil {
		t.Fatalf("get owner: %v", err)
	}
	seg, err := env.store.GetOpenTopicSegment(ctx, owner.ID, bot.ID)
	if err != nil || seg == nil {
		t.Fatalf("get open topic segment: seg=%+v err=%v", seg, err)
	}
	if seg.ToolOutputsClearedThrough <= 0 {
		t.Fatalf("P1-5: expected topic_segments.tool_outputs_cleared_through > 0 after folding, got %d", seg.ToolOutputsClearedThrough)
	}
}
