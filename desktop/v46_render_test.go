package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

// TestHeadlessV46_SettingsAndAdminInsetGroupedPureUSDDualMode verifies all 7 V4.6 pages
// (Settings 3 pages + Admin 4 pages) in Light & Dark modes:
//   - macOS Inset Grouped layout & pure USD ($) everywhere (ZERO ¥ / CNY / 汇率 leakage)
//   - Settings 3 pages maintain 0 technical jargon (V4.3 invariant)
//   - Admin 4 pages retain full technical controls (4D tokens, cache hit rate, call types, hot memory budget, Embedding)
//   - Admin Users centered 380px reset code modal opens, displays code, copies, and resets cleanly on close
//   - Zero MyGo reactive hygiene issues (OwnedWrites, Untracked, StaticEffects)
func TestHeadlessV46_SettingsAndAdminInsetGroupedPureUSDDualMode(t *testing.T) {
	var resetCalled atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reset-code") {
			resetCalled.Add(1)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminGenerateResetCodeResponse{
				UserID:    "u-owner",
				Code:      "FAIRY-9482-XK",
				ExpiresAt: time.Now().UTC().Add(30 * time.Minute),
			}))
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v46_7pages.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v46-7pages", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-owner",
		Email:    "owner@fairy.test",
		Nickname: "Zane",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "u-owner", Name: "Fairy", AvatarIcon: "sparkles", AvatarColor: "emerald", IsDefault: true},
		{ID: "bot-2", UserID: "u-owner", Name: "代码搭档", AvatarIcon: "terminal", AvatarColor: "sky"},
	})
	app.SelectedBotID.Set("bot-1")

	now := time.Now().UTC()
	exp := now.Add(12 * 24 * time.Hour)
	app.GlobalMemory.Memories.Set([]protocol.MemoryDTO{
		{ID: "gm-1", Scope: protocol.MemoryScopeGlobal, Content: "偏好简洁直观的中文表达", Tier: protocol.MemoryTierHot, IsPinned: true},
		{ID: "gm-2", Scope: protocol.MemoryScopeGlobal, Content: "常驻上海时区", Tier: protocol.MemoryTierHot},
		{ID: "gm-cold", Scope: protocol.MemoryScopeGlobal, Content: "去年出差住过静安区", Tier: protocol.MemoryTierCold, ExpiresAt: &exp},
	})
	app.GlobalMemory.Budget.Set(protocol.MemoryBudgetDTO{UsedTokens: 600, MaxTokens: 2500, UsedCount: 2, MaxCount: 100, UsageRatio: 0.24})

	app.MyUsage.Set(&protocol.UserUsageResponse{
		Today: protocol.UsagePeriodSummary{
			Total: protocol.TokenUsageSummary{CostUSDMicros: 240000},
			ByBot: []protocol.BotUsageSummary{
				{BotID: strPtr("bot-1"), BotName: "Fairy", Summary: protocol.TokenUsageSummary{CostUSDMicros: 240000}},
			},
		},
		ThisMonth: protocol.UsagePeriodSummary{
			Total: protocol.TokenUsageSummary{InputTokens: 80000, OutputTokens: 20000, CacheReadTokens: 60000, CacheHitRate: 0.75, CostUSDMicros: 6850000},
			ByBot: []protocol.BotUsageSummary{
				{BotID: strPtr("bot-1"), BotName: "Fairy", Summary: protocol.TokenUsageSummary{CostUSDMicros: 3850000}},
				{BotID: strPtr("bot-2"), BotName: "代码搭档", Summary: protocol.TokenUsageSummary{CostUSDMicros: 3000000}},
			},
		},
		AllTime: protocol.UsagePeriodSummary{
			Total: protocol.TokenUsageSummary{CostUSDMicros: 32400000},
		},
	})

	app.AdminModels.Set([]protocol.AdminModelDTO{
		{
			ModelDTO: protocol.ModelDTO{
				ID: "m-pro", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4-20250514",
				DisplayName: "Claude Sonnet 4", SupportsTools: true, SupportsCaching: true,
				ContextWindow: 200000, MaxOutputTokens: 16384,
				PriceInputMicros: 3000000, PriceOutputMicros: 15000000, PriceCacheReadMicros: 300000, PriceCacheWriteMicros: 3750000,
				IsDefault: true, IsEnabled: true,
			},
			HasAPIKey: true, APIKeyMasked: "sk-****1111",
		},
		{
			ModelDTO: protocol.ModelDTO{
				ID: "m-mini", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o-mini",
				DisplayName: "GPT-4o mini", SupportsTools: true,
				ContextWindow: 128000, MaxOutputTokens: 16384,
				PriceInputMicros: 150000, PriceOutputMicros: 600000,
				IsDefault: false, IsEnabled: false,
			},
			HasAPIKey: true, APIKeyMasked: "sk-****2222",
		},
	})
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		DefaultChatModelID:    strPtr("m-pro"),
		ExtractModelID:        strPtr("m-mini"),
		ContextCompactModelID: nil,
		MemoryBudget:          protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	})
	app.AdminEmbeddingConfig.Set(&model.AdminEmbeddingConfigDTO{
		Provider: "openai_compat", ProviderModelID: "text-embedding-3-small", DisplayName: "OpenAI Embedding 3 Small",
		BaseURL: "https://api.openai.com/v1", HasAPIKey: true, APIKeyMasked: "sk-****9999",
		Dimensions: 1536, PriceInputMicros: 20000, Enabled: true,
	})
	app.AdminUsers.Set([]protocol.UserDTO{
		{ID: "u-owner", Email: "owner@fairy.test", Nickname: "Zane", Role: protocol.RoleOwner, Status: protocol.UserStatusActive},
		{ID: "u-member", Email: "alice@fairy.test", Nickname: "Alice", Role: protocol.RoleUser, Status: protocol.UserStatusActive},
		{ID: "u-pending", Email: "bob@fairy.test", Nickname: "Bob", SignupNote: "团队成员", Role: protocol.RoleUser, Status: protocol.UserStatusPending},
	})
	app.AdminUsage.Set(&protocol.AdminUsageResponse{
		Total: protocol.TokenUsageSummary{
			RequestCount: 2846, InputTokens: 5000000, OutputTokens: 1200000, CacheReadTokens: 7000000, CacheWriteTokens: 1000000,
			CacheHitRate: 0.684, CostUSDMicros: 48920000,
		},
		ByCallType: []protocol.AdminCallTypeUsageRow{
			{CallType: protocol.CallTypeChatMain, Summary: protocol.TokenUsageSummary{RequestCount: 1800, CostUSDMicros: 40000000}},
			{CallType: protocol.CallTypeMemoryExtract, Summary: protocol.TokenUsageSummary{RequestCount: 600, CostUSDMicros: 5400000}},
			{CallType: protocol.CallTypeContextCompact, Summary: protocol.TokenUsageSummary{RequestCount: 246, CostUSDMicros: 2800000}},
			{CallType: protocol.CallTypeMemoryEmbedding, Summary: protocol.TokenUsageSummary{RequestCount: 200, CostUSDMicros: 720000}},
		},
		ByUser:  []protocol.AdminUserUsageRow{{UserID: "u-owner", Nickname: "Zane", Email: "owner@fairy.test", Summary: protocol.TokenUsageSummary{RequestCount: 2846, InputTokens: 5000000, OutputTokens: 1200000, CacheHitRate: 0.684, CostUSDMicros: 48920000}}},
		ByModel: []protocol.AdminModelUsageRow{{Provider: "anthropic", ModelName: "claude-sonnet-4-20250514", Summary: protocol.TokenUsageSummary{RequestCount: 1800, InputTokens: 4000000, OutputTokens: 1000000, CostUSDMicros: 40000000}}},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 920)

	assertNoCNY := func(pageName string) {
		t.Helper()
		for _, txt := range tt.Texts() {
			if strings.Contains(txt, "¥") || strings.Contains(txt, "人民币") || strings.Contains(txt, "汇率") || strings.Contains(strings.ToUpper(txt), "CNY") {
				t.Fatalf("%s must NEVER render CNY/¥/汇率 text, got %q", pageName, txt)
			}
		}
	}

	// Verify both Light and Dark themes across all 7 pages
	for _, mode := range []string{"light", "dark"} {
		_ = app.SetAppearance(mode)
		tt.Frame()

		// 1a. Settings -> Account (V4.7 new tab: profile/avatar, security, sessions)
		sh.ActiveRoute.Set(RouteSettings)
		sh.SettingsTab.Set(SettingsTabAccount)
		tt.Frame()
		for _, want := range []string{"账号", "个人资料", "Zane", "owner@fairy.test", "登录安全", "修改密码…", "设备会话", "退出当前设备", "退出全部设备"} {
			if !tt.HasText(want) {
				t.Fatalf("[%s] Settings Account missing %q, texts=%v", mode, want, tt.Texts())
			}
		}
		assertNoCNY("Settings Account (" + mode + ")")

		// 1b. Settings -> General (V5.2: 外观 / 通知 / 快捷键 / 关于与更新)
		sh.SettingsTab.Set(SettingsTabGeneral)
		tt.Frame()
		for _, want := range []string{"通用", "外观", "关于与更新", "自动检查更新", "快捷键", "全局唤起 Fairy"} {
			if !tt.HasText(want) {
				t.Fatalf("[%s] Settings General missing %q, texts=%v", mode, want, tt.Texts())
			}
		}
		for _, forbidden := range []string{"服务器地址", "切换左栏图标模式"} {
			if tt.HasText(forbidden) {
				t.Fatalf("[%s] Settings General must NOT contain %q", mode, forbidden)
			}
		}
		assertNoCNY("Settings General (" + mode + ")")

		// 2. Settings -> Memory (V2.20 renamed from 全局画像 to 记忆; Inset Grouped + collapsible older memories, 0 technical words)
		sh.SettingsTab.Set(SettingsTabProfile)
		tt.Frame()
		for _, want := range []string{"记忆", "2 条记忆", "偏好简洁直观的中文表达", "常驻上海时区", "更多较早记忆（1 条）"} {
			if !tt.HasText(want) {
				t.Fatalf("[%s] Settings Memory missing %q, texts=%v", mode, want, tt.Texts())
			}
		}
		for _, forbidden := range []string{"Token", "tokens", "缓存命中", "冷记忆", "热记忆", "409"} {
			if tt.HasText(forbidden) {
				t.Fatalf("[%s] Settings Global Profile must NOT contain %q", mode, forbidden)
			}
		}
		assertNoCNY("Settings Profile (" + mode + ")")

		// 3. Settings -> Usage (pure USD, 0 technical words)
		sh.SettingsTab.Set(SettingsTabUsage)
		tt.Frame()
		for _, want := range []string{"用量", "费用概览（USD）", "今日", "$0.24", "本月", "$6.85", "累计", "$32.40", "按助手分布", "Fairy", "代码搭档"} {
			if !tt.HasText(want) {
				t.Fatalf("[%s] Settings Usage missing %q, texts=%v", mode, want, tt.Texts())
			}
		}
		for _, forbidden := range []string{"Token", "tokens", "缓存命中", "4 维", "请求", "记忆提取", "向量检索"} {
			if tt.HasText(forbidden) {
				t.Fatalf("[%s] Settings Usage must NOT contain %q", mode, forbidden)
			}
		}
		assertNoCNY("Settings Usage (" + mode + ")")

		// 4. Admin -> Models (3 Inset Groups: Chat Models + Background Task Models + Embedding)
		sh.ActiveRoute.Set(RouteAdmin)
		sh.AdminTab.Set(AdminTabModels)
		tt.Frame()
		for _, want := range []string{"模型", "对话模型", "+ 添加模型", "Claude Sonnet 4", "使用中", "GPT-4o mini", "启用", "辅助模型", "决策模型", "记忆提取", "上下文压缩", "向量模型", "OpenAI Embedding 3 Small", "编辑"} {
			if !tt.HasText(want) {
				t.Fatalf("[%s] Admin Models missing %q, texts=%v", mode, want, tt.Texts())
			}
		}
		assertNoCNY("Admin Models (" + mode + ")")

		// 5. Admin -> Users
		sh.AdminTab.Set(AdminTabUsers)
		tt.Frame()
		for _, want := range []string{"用户", "Alice", "Bob", "通过", "拒绝", "重置口令…"} {
			if !tt.HasText(want) {
				t.Fatalf("[%s] Admin Users missing %q, texts=%v", mode, want, tt.Texts())
			}
		}
		assertNoCNY("Admin Users (" + mode + ")")

		// 6. Admin -> System (pure memory budget, NO bg models, NO exchange rate)
		sh.AdminTab.Set(AdminTabSystem)
		tt.Frame()
		for _, want := range []string{"系统", "记忆容量", "Token 上限", "条数上限", "弹性缓冲比例", "保存系统设置"} {
			if !tt.HasText(want) {
				t.Fatalf("[%s] Admin System missing %q, texts=%v", mode, want, tt.Texts())
			}
		}
		for _, forbidden := range []string{"记忆提取模型", "上下文压缩模型", "汇率", "USD / CNY"} {
			if tt.HasText(forbidden) {
				t.Fatalf("[%s] Admin System must NOT contain %q", mode, forbidden)
			}
		}
		assertNoCNY("Admin System (" + mode + ")")

		// 7. Admin -> Global Usage (full technical metrics, pure USD)
		sh.AdminTab.Set(AdminTabUsage)
		tt.Frame()
		for _, want := range []string{"全站用量", "核心汇总（USD）", "$48.92", "14.20M", "68.4%", "2846", "4 维 Token 明细", "输入", "输出", "缓存读取", "缓存写入", "主对话", "记忆提取", "上下文压缩", "向量检索", "明细排行", "按用户", "按模型"} {
			if !tt.HasText(want) {
				t.Fatalf("[%s] Admin Usage missing %q, texts=%v", mode, want, tt.Texts())
			}
		}
		assertNoCNY("Admin Usage (" + mode + ")")
	}

	// Verify Admin Users 380px centered one-time reset code modal
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabUsers)
	tt.Frame()
	if err := tt.Click("重置口令…"); err != nil {
		t.Fatalf("click 重置口令…: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("FAIRY-9482-XK") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("一次性重置口令") || !tt.HasText("FAIRY-9482-XK") || !tt.HasText("复制口令") {
		t.Fatalf("expected reset code modal with generated code, texts=%v", tt.Texts())
	}
	if err := tt.Click("复制口令"); err != nil {
		t.Fatalf("click 复制口令: %v", err)
	}
	tt.Frame()
	if !tt.HasText("✓ 已复制") {
		t.Fatalf("expected copied feedback in reset modal, texts=%v", tt.Texts())
	}
	if err := tt.Click("关闭"); err != nil {
		t.Fatalf("click 关闭: %v", err)
	}
	tt.Frame()
	if tt.HasText("FAIRY-9482-XK") {
		t.Fatalf("expected reset code modal closed and cleared")
	}

	// MyGo reactive hygiene audit
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

// TestHeadlessV46_AdminUnifiedModelCenterDiscoverLookupActivateAnd409 verifies:
//   - Single-active atomic switch via POST /v1/admin/models/{id}/activate
//   - 409 conflict Chinese error banner when attempting to delete active/referenced model
//   - Add/Edit 480px modal: discover -> select -> models.dev hit read-only summary -> manual fallback -> miss auto-expands manual tuning -> non-blocking save
//   - Edit modal blank API Key passes existing_model_id on discover and omits api_key on PATCH
//   - Out-of-order async lookup response is strictly discarded (anti-race protection)
//   - Background task models in Models tab allow picking inactive saved backup models
//   - Closing standalone window cleans up its own MemoryConflict without touching main window conflict
func TestHeadlessV46_AdminUnifiedModelCenterDiscoverLookupActivateAnd409(t *testing.T) {
	var (
		mu              sync.Mutex
		discoverReqs    []protocol.DiscoverModelsRequest
		createReq       *protocol.CreateModelRequest
		patchReq        *protocol.UpdateModelRequest
		patchCalled     atomic.Bool
		createCalled    atomic.Bool
		activateCalled  atomic.Bool
		bgSettingsReqs  []protocol.UpdateSystemSettingsRequest
		releaseSlowGate = make(chan struct{})
		slowLookupHit   = make(chan struct{}, 1)
	)

	modelsState := []protocol.AdminModelDTO{
		{
			ModelDTO: protocol.ModelDTO{
				ID: "m-claude", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4-20250514",
				DisplayName: "Claude Sonnet 4", SupportsTools: true, SupportsCaching: true,
				ContextWindow: 200000, MaxOutputTokens: 16384,
				PriceInputMicros: 3000000, PriceOutputMicros: 15000000,
				IsDefault: true, IsEnabled: true,
			},
			HasAPIKey: true, APIKeyMasked: "sk-ant-****1234",
		},
		{
			ModelDTO: protocol.ModelDTO{
				ID: "m-mini", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o-mini",
				DisplayName: "GPT-4o mini", SupportsTools: true,
				ContextWindow: 128000, MaxOutputTokens: 16384,
				PriceInputMicros: 150000, PriceOutputMicros: 600000,
				IsDefault: false, IsEnabled: false,
			},
			HasAPIKey: true, APIKeyMasked: "sk-oai-****5678",
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/m-mini/activate":
			mu.Lock()
			for i := range modelsState {
				active := modelsState[i].ID == "m-mini"
				modelsState[i].IsEnabled = active
				modelsState[i].IsDefault = active
			}
			snapshot := append([]protocol.AdminModelDTO(nil), modelsState...)
			chosen := modelsState[1]
			mu.Unlock()
			activateCalled.Store(true)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ActivateModelResponse{
				Model:  chosen,
				Models: snapshot,
			}))

		case r.Method == http.MethodDelete && r.URL.Path == "/v1/admin/models/m-mini":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrConflict, "当前主对话模型不能直接删除，请先启用其他对话模型", nil))

		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/discover":
			var req protocol.DiscoverModelsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			discoverReqs = append(discoverReqs, req)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.DiscoverModelsResponse{
				Provider: req.Provider,
				BaseURL:  "https://api.openai.com/v1",
				Models: []protocol.DiscoveredModelDTO{
					{ID: "gpt-4.1", DisplayName: "GPT-4.1"},
					{ID: "custom-relay-alias", DisplayName: "Custom Alias"},
				},
			}))

		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/lookup":
			var req protocol.LookupModelMetadataRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.ModelID {
			case "slow-stale-model":
				select {
				case slowLookupHit <- struct{}{}:
				default:
				}
				<-releaseSlowGate
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.LookupModelMetadataResponse{
					Found: true,
					Match: &protocol.ModelCatalogLookupMatch{
						CatalogProvider:   string(req.Provider),
						CatalogModelID:    req.ModelID,
						DisplayName:       "STALE-OVERWRITE-BUG",
						ContextWindow:     999000,
						MaxOutputTokens:   99000,
						PriceInputMicros:  99000000,
						PriceOutputMicros: 99000000,
					},
				}))
			case "gpt-4.1":
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.LookupModelMetadataResponse{
					Found:  true,
					Source: "models.dev",
					Match: &protocol.ModelCatalogLookupMatch{
						CatalogProvider:       string(req.Provider),
						CatalogModelID:        "gpt-4.1",
						DisplayName:           "GPT-4.1",
						ContextWindow:         1000000,
						MaxOutputTokens:       32768,
						PriceInputMicros:      2000000,
						PriceOutputMicros:     8000000,
						PriceCacheReadMicros:  500000,
						PriceCacheWriteMicros: 0,
						SupportsTools:         true,
						SupportsCaching:       true,
					},
				}))
			default:
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.LookupModelMetadataResponse{
					Found:   false,
					Source:  "models.dev",
					Message: "未匹配到 models.dev 参数，请核对或手动填写（可随时保存）",
				}))
			}

		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models":
			var req protocol.CreateModelRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			cp := req
			createReq = &cp
			newModel := protocol.AdminModelDTO{
				ModelDTO: protocol.ModelDTO{
					ID: "m-new", Provider: req.Provider, ProviderModelID: req.ProviderModelID,
					DisplayName: req.DisplayName, ContextWindow: req.ContextWindow, MaxOutputTokens: req.MaxOutputTokens,
					PriceInputMicros: req.PriceInputMicros, PriceOutputMicros: req.PriceOutputMicros,
					IsDefault: req.IsDefault, IsEnabled: req.IsEnabled,
				},
			}
			modelsState = append(modelsState, newModel)
			mu.Unlock()
			createCalled.Store(true)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(protocol.OK(newModel))

		case r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/models/m-claude":
			var req protocol.UpdateModelRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			cp := req
			patchReq = &cp
			mu.Unlock()
			patchCalled.Store(true)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(modelsState[0]))

		case r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings":
			var req protocol.UpdateSystemSettingsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			bgSettingsReqs = append(bgSettingsReqs, req)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SystemSettingsDTO{
				DefaultChatModelID:    strPtr("m-mini"),
				ExtractModelID:        req.ExtractModelID,
				ContextCompactModelID: req.ContextCompactModelID,
				MemoryBudget:          protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
			}))

		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/models":
			mu.Lock()
			snap := append([]protocol.AdminModelDTO(nil), modelsState...)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminListModelsResponse{Models: snap}))

		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			mu.Lock()
			var enabled []protocol.ModelDTO
			for _, m := range modelsState {
				if m.IsEnabled {
					enabled = append(enabled, m.ModelDTO)
				}
			}
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListModelsResponse{Models: enabled}))

		default:
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v46_models.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v46-models", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.AdminModels.Set(append([]protocol.AdminModelDTO(nil), modelsState...))
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		DefaultChatModelID: strPtr("m-claude"),
		MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 1680)

	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()

	// 1. Atomic activate backup model m-mini -> moves 使用中 badge and updates AdminSettings.DefaultChatModelID
	if err := tt.Click("启用 GPT-4o mini"); err != nil {
		t.Fatalf("click 启用 GPT-4o mini: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if activateCalled.Load() && app.AdminSettings.Peek() != nil && app.AdminSettings.Peek().DefaultChatModelID != nil && *app.AdminSettings.Peek().DefaultChatModelID == "m-mini" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !activateCalled.Load() {
		t.Fatalf("expected POST /v1/admin/models/m-mini/activate to be called")
	}

	// 2. Delete active model degrades to single-button C-02 guard modal ("无法删除模型「GPT-4o mini」" / "知道了")
	if err := tt.Click("删除 GPT-4o mini"); err != nil {
		t.Fatalf("click 删除 GPT-4o mini: %v", err)
	}
	tt.Frame()
	if !tt.HasText("无法删除模型「GPT-4o mini」") || !tt.HasText("当前模型正在作为全站主对话模型使用。请先启用其他对话模型后再删除当前主模型。") || !tt.HasText("知道了") {
		t.Fatalf("expected V6.1 C-02 single-button guard modal for active model, texts=%v", tt.Texts())
	}
	if err := tt.Click("知道了"); err != nil {
		t.Fatalf("click 知道了: %v", err)
	}
	tt.Frame()

	// 3. Background Task Models: pick inactive saved model (Claude Sonnet 4) for 记忆提取
	if err := tt.Click("记忆提取"); err != nil {
		t.Fatalf("open 记忆提取 select: %v", err)
	}
	if err := tt.Click("Claude Sonnet 4 · Anthropic"); err != nil {
		t.Fatalf("select inactive backup model for memory extract: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		n := len(bgSettingsReqs)
		mu.Unlock()
		if n >= 1 && tt.HasText("已保存") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(bgSettingsReqs) == 0 || bgSettingsReqs[0].ExtractModelID == nil || *bgSettingsReqs[0].ExtractModelID != "m-claude" {
		mu.Unlock()
		t.Fatalf("expected background task model PATCH with inactive model m-claude, got %+v", bgSettingsReqs)
	}
	mu.Unlock()

	// 4. Add Model 480px modal: provider switch + discover + models.dev hit + out-of-order race protection + manual miss save
	if err := tt.Click("+ 添加模型"); err != nil {
		t.Fatalf("click + 添加模型: %v", err)
	}
	tt.Frame()
	if !tt.HasText("默认：https://api.anthropic.com") {
		t.Fatalf("expected Anthropic official Base URL default hint, texts=%v", tt.Texts())
	}
	if err := tt.Click("OpenAI 兼容"); err != nil {
		t.Fatalf("switch provider to OpenAI 兼容: %v", err)
	}
	tt.Frame()
	if !tt.HasText("默认：https://api.openai.com/v1") {
		t.Fatalf("expected OpenAI official Base URL default hint, texts=%v", tt.Texts())
	}

	// Trigger slow lookup first, then trigger fast discover -> gpt-4.1 lookup; verify stale response is discarded!
	if err := tt.Click("模型 ID"); err != nil {
		t.Fatalf("focus 模型 ID: %v", err)
	}
	tt.Type("slow-stale-model")
	if err := tt.Click("查询模型参数"); err != nil {
		t.Fatalf("click 查询模型参数 for slow model: %v", err)
	}
	select {
	case <-slowLookupHit:
	case <-time.After(2 * time.Second):
		t.Fatalf("slow lookup request did not reach server")
	}

	// Now click 拉取模型 -> discovers gpt-4.1 and auto-triggers fast lookup for gpt-4.1
	if err := tt.Click("拉取模型"); err != nil {
		t.Fatalf("click 拉取模型: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("模型参数摘要") && tt.HasText("上下文 1M") && tt.HasText("手动微调参数 ▸") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("模型参数摘要") || !tt.HasText("上下文 1M") || !tt.HasText("输入 $2.00 / 输出 $8.00") {
		t.Fatalf("expected models.dev auto-filled read-only summary for gpt-4.1, texts=%v", tt.Texts())
	}

	// Release slow stale lookup response and ensure it is strictly discarded!
	close(releaseSlowGate)
	for i := 0; i < 8; i++ {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if tt.HasText("999K") || tt.HasText("STALE-OVERWRITE-BUG") || tt.HasText("$99.00") {
		t.Fatalf("stale out-of-order lookup response overwrote active form state! texts=%v", tt.Texts())
	}

	// Switch to manual model ID fallback, enter unknown custom model -> miss auto-expands manual tuning -> save succeeds
	if err := tt.Click("手动输入模型 ID"); err != nil {
		t.Fatalf("click 手动输入模型 ID: %v", err)
	}
	tt.Frame()
	if err := tt.Click("模型 ID"); err != nil {
		t.Fatalf("focus manual 模型 ID: %v", err)
	}
	tt.Type("-unknown-custom")
	if err := tt.Click("查询模型参数"); err != nil {
		t.Fatalf("click 查询模型参数 for miss: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("未匹配到 models.dev 参数") && tt.HasText("展示名称（可选）") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("未匹配到 models.dev 参数") || !tt.HasText("展示名称（可选）") {
		t.Fatalf("expected miss notice + auto-expanded manual tuning fields, texts=%v", tt.Texts())
	}

	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 on manual miss model: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if createCalled.Load() && !sh.HasBlockingModalOpen() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotCreate := createReq
	mu.Unlock()
	if gotCreate == nil || !strings.Contains(gotCreate.ProviderModelID, "-unknown-custom") {
		t.Fatalf("expected non-blocking save for models.dev miss, got %+v", gotCreate)
	}

	// 5. Edit modal with blank API Key passes existing_model_id on discover & omits api_key on PATCH
	if err := tt.Click("编辑 Claude Sonnet 4"); err != nil {
		t.Fatalf("click 编辑 Claude Sonnet 4: %v", err)
	}
	tt.Frame()
	if !tt.HasText("编辑模型") {
		t.Fatalf("expected edit modal title 编辑模型, texts=%v", tt.Texts())
	}
	if err := tt.Click("拉取模型"); err != nil {
		t.Fatalf("click 拉取模型 in edit modal: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		n := len(discoverReqs)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	lastDisc := discoverReqs[len(discoverReqs)-1]
	mu.Unlock()
	if lastDisc.ExistingModelID != "m-claude" || lastDisc.APIKey != "" {
		t.Fatalf("expected edit discover with blank key to pass existing_model_id=m-claude, got %+v", lastDisc)
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 in edit modal: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if patchCalled.Load() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	gotPatch := patchReq
	mu.Unlock()
	if gotPatch == nil || gotPatch.APIKey != nil {
		t.Fatalf("expected blank API key in edit modal to omit api_key on PATCH, got %+v", gotPatch)
	}

	// 6. V4.5 review fix: closing standalone window cleans up its own MemoryConflict only
	app.SetMemoryConflict(&model.MemoryConflictDraft{
		SourceWindowID: "standalone:bot-standalone",
		DraftContent:   "standalone draft",
	})
	tt.Frame()
	if app.MemoryConflict.Peek() == nil {
		t.Fatalf("expected standalone MemoryConflict to be set")
	}
	sh.StandaloneWindows.CloseForBot("bot-standalone")
	tt.Frame()
	if app.MemoryConflict.Peek() != nil {
		t.Fatalf("expected CloseForBot to clear standalone window's stale MemoryConflict")
	}
	app.SetMemoryConflict(&model.MemoryConflictDraft{
		SourceWindowID: "",
		DraftContent:   "main window draft",
	})
	tt.Frame()
	if app.MemoryConflict.Peek() == nil {
		t.Fatalf("expected main window MemoryConflict to be set")
	}
	sh.StandaloneWindows.CloseForBot("bot-standalone")
	tt.Frame()
	if app.MemoryConflict.Peek() == nil || app.MemoryConflict.Peek().SourceWindowID != "" {
		t.Fatalf("CloseForBot must NOT clear main window's MemoryConflict")
	}
	app.SetMemoryConflict(nil)
	tt.Frame()

	// Reactive hygiene audit
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked: %v", ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects: %v", se)
	}
}

func TestHeadlessV46_ModalGenerationAndLookupModelIDGuards(t *testing.T) {
	slowLookupHit := make(chan struct{}, 1)
	releaseLookupGate := make(chan struct{})
	slowSaveHit := make(chan struct{}, 1)
	releaseSaveGate := make(chan struct{})
	slowEmbHit := make(chan struct{}, 1)
	releaseEmbGate := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/lookup":
			select {
			case slowLookupHit <- struct{}{}:
			default:
			}
			<-releaseLookupGate
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.LookupModelMetadataResponse{
				Found:  true,
				Source: "models.dev",
				Match: &protocol.ModelCatalogLookupMatch{
					CatalogProvider:   "anthropic",
					CatalogModelID:    "stale-lookup-id",
					DisplayName:       "STALE-LOOKUP-OVERWRITE",
					ContextWindow:     999000,
					MaxOutputTokens:   99000,
					PriceInputMicros:  99000000,
					PriceOutputMicros: 99000000,
					SupportsTools:     true,
					SupportsCaching:   true,
				},
			}))

		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models":
			select {
			case slowSaveHit <- struct{}{}:
			default:
			}
			<-releaseSaveGate
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrInternal, "STALE-MODEL-SAVE-ERROR", nil))

		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/embedding-config":
			select {
			case slowEmbHit <- struct{}{}:
			default:
			}
			<-releaseEmbGate
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrInternal, "STALE-EMB-SAVE-ERROR", nil))

		default:
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	closeSafe := func(ch chan struct{}) {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
	defer func() {
		closeSafe(releaseLookupGate)
		closeSafe(releaseSaveGate)
		closeSafe(releaseEmbGate)
		srv.Close()
	}()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v46_modal_guards.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v46-guards", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.CurrentUser.Set(&protocol.UserDTO{ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.Gate.Set(model.GateReady)
	app.AdminModels.Set([]protocol.AdminModelDTO{
		{
			ModelDTO: protocol.ModelDTO{
				ID: "m-1", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4",
				DisplayName: "Claude Sonnet 4", ContextWindow: 200000, MaxOutputTokens: 8192,
				IsDefault: true, IsEnabled: true,
			},
		},
	})
	app.AdminEmbeddingConfig.Set(&model.AdminEmbeddingConfigDTO{
		Provider:        string(protocol.ProviderOpenAICompat),
		ProviderModelID: "text-embedding-3-small",
		DisplayName:     "OpenAI Embedding 3 Small",
		HasAPIKey:       true,
		APIKeyMasked:    "sk-****9999",
		Dimensions:      1536,
		Enabled:         true,
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1360, 1680)

	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()

	// 1. triggerCatalogLookup must discard stale result when user edits modelID without launching a second lookup
	if err := tt.Click("+ 添加模型"); err != nil {
		t.Fatalf("click + 添加模型: %v", err)
	}
	tt.Frame()
	if err := tt.Click("模型 ID"); err != nil {
		t.Fatalf("focus 模型 ID: %v", err)
	}
	tt.Type("stale-lookup-id")
	if err := tt.Click("查询模型参数"); err != nil {
		t.Fatalf("click 查询模型参数: %v", err)
	}
	select {
	case <-slowLookupHit:
	case <-time.After(2 * time.Second):
		t.Fatalf("lookup request did not reach server")
	}

	// Edit modelID before the in-flight lookup completes (without triggering a new lookup)
	if err := tt.Click("模型 ID"); err != nil {
		t.Fatalf("refocus 模型 ID: %v", err)
	}
	tt.Type("-modified")
	close(releaseLookupGate)
	for i := 0; i < 8; i++ {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if tt.HasText("999K") || tt.HasText("STALE-LOOKUP-OVERWRITE") || tt.HasText("$99.00") || tt.HasText("正在查询 models.dev 参数…") {
		t.Fatalf("stale lookup overwrote modified modelID or left loading stuck! texts=%v", tt.Texts())
	}

	// 2. V6.1 saving guard refuses Esc while save is in flight; after failure completes, reopening clears stale error.
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
	}
	select {
	case <-slowSaveHit:
	case <-time.After(2 * time.Second):
		t.Fatalf("model save request did not reach server")
	}
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !sh.HasBlockingModalOpen() || !tt.HasText("添加模型") {
		t.Fatalf("V6.1 saving guard must keep Add Model modal open on Escape while saving")
	}
	closeSafe(releaseSaveGate)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("STALE-MODEL-SAVE-ERROR") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("close model modal after save settled: %v", err)
	}
	tt.Frame()
	if err := tt.Click("+ 添加模型"); err != nil {
		t.Fatalf("reopen + 添加模型: %v", err)
	}
	tt.Frame()
	if tt.HasText("STALE-MODEL-SAVE-ERROR") {
		t.Fatalf("stale model save error leaked into reopened modal! texts=%v", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("close model modal: %v", err)
	}
	tt.Frame()

	// 3. Embedding modal V6.1 saving guard refuses Esc while save is in flight; reopening after settle clears stale error.
	if err := tt.Click("编辑向量模型"); err != nil {
		t.Fatalf("click 编辑向量模型: %v", err)
	}
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
	}
	select {
	case <-slowEmbHit:
	case <-time.After(2 * time.Second):
		t.Fatalf("embedding save request did not reach server")
	}
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !sh.HasBlockingModalOpen() || !tt.HasText("编辑向量模型") {
		t.Fatalf("V6.1 saving guard must keep Embedding modal open on Escape while saving")
	}
	closeSafe(releaseEmbGate)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("STALE-EMB-SAVE-ERROR") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("close embedding modal after save settled: %v", err)
	}
	tt.Frame()
	if err := tt.Click("编辑向量模型"); err != nil {
		t.Fatalf("reopen 编辑向量模型: %v", err)
	}
	tt.Frame()
	if tt.HasText("STALE-EMB-SAVE-ERROR") {
		t.Fatalf("stale embedding save error leaked into reopened modal! texts=%v", tt.Texts())
	}
}
