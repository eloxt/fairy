package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestHeadlessV218_AdminModelsEmbeddingAndDecisionLifecycle(t *testing.T) {
	for _, themeMode := range []string{"light", "dark"} {
		t.Run("theme_"+themeMode, func(t *testing.T) {
			var (
				mu            sync.Mutex
				embTestReqs   []protocol.TestEmbeddingConfigRequest
				embSaveReqs   []model.UpdateAdminEmbeddingConfigRequest
				failNextPut   atomic.Bool
				savedEmb      = model.AdminEmbeddingConfigDTO{}
				savedDecision = protocol.DecisionConfigDTO{
					Protocol:       protocol.DecisionProtocolOpenAI,
					ModelID:        "qwen2.5-3b-local",
					BaseURL:        "http://127.0.0.1:11434/v1",
					AllowPrivateIP: true,
					Enabled:        true,
				}
			)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/embedding-config/test":
					var req protocol.TestEmbeddingConfigRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					mu.Lock()
					embTestReqs = append(embTestReqs, req)
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestEmbeddingConfigResponse{
						OK:         true,
						LatencyMs:  52,
						Dimensions: 1536,
						Message:    "连接正常（52 ms）· 1536 维",
					}))
				case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/embedding-config":
					if failNextPut.Swap(false) {
						w.WriteHeader(http.StatusInternalServerError)
						_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrInternal, "保存向量模型开关失败", nil))
						return
					}
					var req model.UpdateAdminEmbeddingConfigRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					mu.Lock()
					embSaveReqs = append(embSaveReqs, req)
					savedEmb = model.AdminEmbeddingConfigDTO{
						Provider:         req.Provider,
						BaseURL:          req.BaseURL,
						ProviderModelID:  req.ProviderModelID,
						DisplayName:      req.DisplayName,
						Dimensions:       req.Dimensions,
						PriceInputMicros: req.PriceInputMicros,
						Enabled:          req.Enabled,
						HasAPIKey:        true,
						APIKeyMasked:     "sk-****7788",
					}
					resp := savedEmb
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(resp))
				case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/embedding-config":
					mu.Lock()
					resp := savedEmb
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(resp))
				case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/decision-config":
					mu.Lock()
					resp := savedDecision
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(protocol.OK(resp))
				default:
					_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
				}
			}))
			defer srv.Close()

			sh := newTestShell(t)
			sh.PlatformOS = "darwin"
			_ = sh.App.SetAppearance(themeMode)
			sh.App.Client = model.NewClient(srv.URL, "dev-v218-emb", model.NewMemorySecretStore(), srv.Client())
			sh.App.Client.SetTokens("admin-tok", time.Now().Add(time.Hour), "")
			sh.App.SetCurrentUser(&protocol.UserDTO{
				ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner",
				Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
			})
			sh.App.SetGate(model.GateReady)
			sh.App.AdminModels.Set([]protocol.AdminModelDTO{
				{
					ModelDTO: protocol.ModelDTO{
						ID: "m-main", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4-20250514",
						DisplayName: "Claude Sonnet 4", ContextWindow: 200000, MaxOutputTokens: 16384,
						IsEnabled: true, IsDefault: true,
					},
					HasAPIKey: true, APIKeyMasked: "sk-****1111",
				},
			})
			// Keyless self-hosted decision model (AllowPrivateIP=true, HasAPIKey=false) MUST render as configured!
			decCopy := savedDecision
			sh.App.AdminDecisionConfig.Set(&decCopy)
			// Embedding starts unconfigured
			sh.App.AdminEmbeddingConfig.Set(&model.AdminEmbeddingConfigDTO{})
			sh.App.AdminSettings.Set(&protocol.SystemSettingsDTO{
				DefaultChatModelID: strPtr("m-main"),
				MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
			})

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1280, 1400)
			tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
			sh.ActiveRoute.Set(RouteAdmin)
			sh.AdminTab.Set(AdminTabModels)
			tt.Frame()

			hasAccessName := func(name string) bool {
				for _, ai := range tt.AccessAll() {
					if ai.Name == name {
						return true
					}
				}
				return false
			}

			// 1. Keyless AllowPrivateIP decision model is configured; unconfigured embedding shows only 未配置 + 配置…
			for _, want := range []string{"决策模型", "qwen2.5-3b-local", "OpenAI Decisions", "向量模型", "未配置", "配置…"} {
				if !tt.HasText(want) {
					t.Fatalf("theme=%s missing %q, texts=%v", themeMode, want, tt.Texts())
				}
			}
			if !hasAccessName("启用决策模型") || !hasAccessName("编辑决策模型") {
				t.Fatalf("theme=%s expected direct switch and edit button on configured keyless decision model", themeMode)
			}
			if hasAccessName("启用向量模型") {
				t.Fatalf("theme=%s unconfigured embedding card must NOT render direct switch", themeMode)
			}

			// 2. Open Embedding modal -> no internal enable switch, left 测试连接, right 取消/保存
			if err := tt.Click("配置向量模型"); err != nil {
				t.Fatalf("theme=%s click 配置向量模型: %v", themeMode, err)
			}
			tt.Frame()
			if !tt.HasText("配置向量模型") || tt.HasText("启用向量模型") {
				t.Fatalf("theme=%s embedding modal title mismatch or unexpected internal switch, texts=%v", themeMode, tt.Texts())
			}

			// Fill fields and click 测试连接 -> hits POST /v1/admin/embedding-config/test
			fill := func(label, val string) {
				if err := tt.Click(label); err != nil {
					t.Fatalf("theme=%s focus %s: %v", themeMode, label, err)
				}
				tt.Type(val)
				tt.Frame()
			}
			fill("向量模型名", "text-embedding-3-small")
			fill("向量展示名称", "OpenAI Embedding 3 Small")
			fill("向量 Base URL", "https://api.openai.com/v1")
			fill("向量 API Key", "sk-emb-secret-7788")

			if err := tt.Click("测试连接"); err != nil {
				t.Fatalf("theme=%s click 测试连接: %v", themeMode, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if strings.Contains(strings.Join(tt.Texts(), "\n"), "52 ms · 1536 维") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !strings.Contains(strings.Join(tt.Texts(), "\n"), "52 ms · 1536 维") {
				t.Fatalf("theme=%s expected green embedding test success banner, texts=%v", themeMode, tt.Texts())
			}
			mu.Lock()
			if len(embTestReqs) != 1 || embTestReqs[0].ProviderModelID != "text-embedding-3-small" {
				mu.Unlock()
				t.Fatalf("theme=%s unexpected embedding test request: %+v", themeMode, embTestReqs)
			}
			mu.Unlock()

			// Editing any draft field immediately clears test-success banner
			fill("向量展示名称", " Pro")
			if strings.Contains(strings.Join(tt.Texts(), "\n"), "52 ms · 1536 维") {
				t.Fatalf("theme=%s editing draft field must immediately clear embedding test success banner", themeMode)
			}

			// 3. First-time save auto-enables (Enabled=true) and collapses card into double-line summary
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("theme=%s click 保存: %v", themeMode, err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if !sh.HasBlockingModalOpen() && hasAccessName("启用向量模型") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !hasAccessName("启用向量模型") || !tt.HasText("text-embedding-3-small · 1536 维") {
				t.Fatalf("theme=%s expected configured embedding summary after first-time save, texts=%v", themeMode, tt.Texts())
			}
			mu.Lock()
			if len(embSaveReqs) != 1 || !embSaveReqs[0].Enabled {
				mu.Unlock()
				t.Fatalf("theme=%s first-time embedding save must auto-enable, got %+v", themeMode, embSaveReqs)
			}
			mu.Unlock()

			// 4. Direct switch toggle failure rolls back and shows inline red error banner
			failNextPut.Store(true)
			if err := tt.Click("启用向量模型"); err != nil {
				t.Fatalf("theme=%s click 启用向量模型 (error rollback): %v", themeMode, err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if strings.Contains(strings.Join(tt.Texts(), "\n"), "保存向量模型开关失败") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !strings.Contains(strings.Join(tt.Texts(), "\n"), "保存向量模型开关失败") {
				t.Fatalf("theme=%s expected inline error banner on switch failure, texts=%v", themeMode, tt.Texts())
			}
			if cfg := sh.App.AdminEmbeddingConfig.Peek(); cfg == nil || !cfg.Enabled {
				t.Fatalf("theme=%s switch failure must preserve Enabled=true", themeMode)
			}

			// 5. Direct switch toggle OFF succeeds -> editing modal preserves Enabled=false
			if err := tt.Click("启用向量模型"); err != nil {
				t.Fatalf("theme=%s click 启用向量模型 (toggle off): %v", themeMode, err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if cfg := sh.App.AdminEmbeddingConfig.Peek(); cfg != nil && !cfg.Enabled {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if err := tt.Click("编辑向量模型"); err != nil {
				t.Fatalf("theme=%s click 编辑向量模型: %v", themeMode, err)
			}
			tt.Frame()
			if !tt.HasText("编辑向量模型") {
				t.Fatalf("theme=%s expected modal title 编辑向量模型, texts=%v", themeMode, tt.Texts())
			}
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("theme=%s click 保存 (edit preserve enabled=false): %v", themeMode, err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				mu.Lock()
				n := len(embSaveReqs)
				mu.Unlock()
				if n >= 3 && !sh.HasBlockingModalOpen() {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			mu.Lock()
			lastSave := embSaveReqs[len(embSaveReqs)-1]
			mu.Unlock()
			if lastSave.Enabled {
				t.Fatalf("theme=%s editing configured embedding must preserve Enabled=false, got Enabled=true", themeMode)
			}

			assertReactiveClean(t, tt, "V218_AdminModelsEmbeddingDecision_"+themeMode)
		})
	}
}

func TestHeadlessV218_AdminExaSearchModalLiteFreshnessAndDeclutter(t *testing.T) {
	var (
		mu          sync.Mutex
		saveReqs    []protocol.UpdateWebSearchConfigRequest
		testReqs    []protocol.TestWebSearchRequest
		failNextPut atomic.Bool
		savedCfg    = protocol.WebSearchConfigDTO{
			Enabled:        false,
			Provider:       protocol.WebSearchProviderExa,
			TimeoutSeconds: 15,
			SearchType:     protocol.ExaSearchTypeAuto,
			ContentMode:    protocol.ExaContentModeHighlights,
			NumResults:     5,
			MaxCharacters:  2000,
			MaxAgeHours:    -1,
		}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings/web-search":
			mu.Lock()
			resp := savedCfg
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(resp))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/settings/web-search":
			if failNextPut.Swap(false) {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrInternal, "更新联网搜索开关失败", nil))
				return
			}
			var req protocol.UpdateWebSearchConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			maxAge := -1
			if req.MaxAgeHours != nil {
				maxAge = *req.MaxAgeHours
			}
			mu.Lock()
			saveReqs = append(saveReqs, req)
			savedCfg = protocol.WebSearchConfigDTO{
				Enabled:        req.Enabled,
				Provider:       protocol.WebSearchProviderExa,
				BaseURL:        req.BaseURL,
				HasAPIKey:      true,
				APIKeyMasked:   "exa-****3210",
				TimeoutSeconds: req.TimeoutSeconds,
				SearchType:     req.SearchType,
				ContentMode:    req.ContentMode,
				NumResults:     req.NumResults,
				MaxCharacters:  req.MaxCharacters,
				MaxAgeHours:    maxAge,
			}
			resp := savedCfg
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(resp))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/settings/web-search/test":
			var req protocol.TestWebSearchRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			testReqs = append(testReqs, req)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestWebSearchResponse{
				OK:        true,
				Provider:  string(protocol.WebSearchProviderExa),
				LatencyMs: 38,
				Message:   "连接正常（38 ms）",
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	_ = sh.App.SetAppearance("light")
	sh.App.Client = model.NewClient(srv.URL, "dev-v218-exa", model.NewMemorySecretStore(), srv.Client())
	sh.App.Client.SetTokens("admin-tok", time.Now().Add(time.Hour), "")
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner",
		Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)
	wsCopy := savedCfg
	sh.App.AdminSettings.Set(&protocol.SystemSettingsDTO{
		MemoryBudget: protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
		WebSearch:    &wsCopy,
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 2600)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()

	// 1. Unconfigured Exa card shows 未配置 + 配置…; zero legacy provider names anywhere
	joined := strings.ToLower(strings.Join(tt.Texts(), "\n"))
	for _, legacy := range []string{"tavily", "brave", "serper", "searxng"} {
		if strings.Contains(joined, legacy) {
			t.Fatalf("legacy search provider %q leaked in Admin System UI", legacy)
		}
	}
	if !tt.HasText("联网搜索") || !tt.HasText("未配置") || !tt.HasText("配置…") {
		t.Fatalf("expected unconfigured web search card, texts=%v", tt.Texts())
	}

	// 2. Open modal -> configure Exa API Key + test + first-time save (auto-enables)
	if err := tt.Click("配置联网搜索"); err != nil {
		t.Fatalf("click 配置联网搜索: %v", err)
	}
	tt.Frame()
	if err := tt.Click("联网搜索 API Key"); err != nil {
		t.Fatalf("focus 联网搜索 API Key: %v", err)
	}
	tt.Type("exa-secret-key-3210")
	tt.Frame()

	// Select 内容新鲜度 = 24 小时内, then switch 搜索模式 to 极速缓存 (lite) -> dims & disables freshness with 1-line hint
	if err := tt.Click("Exa 内容新鲜度"); err != nil {
		t.Fatalf("open Exa 内容新鲜度: %v", err)
	}
	if err := tt.Click("24 小时内"); err != nil {
		t.Fatalf("pick 24 小时内: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Exa 搜索模式"); err != nil {
		t.Fatalf("open Exa 搜索模式: %v", err)
	}
	if err := tt.Click("极速缓存"); err != nil {
		t.Fatalf("pick 极速缓存: %v", err)
	}
	tt.Frame()
	if !tt.HasText("极速缓存模式固定读取索引缓存，不生效新鲜度设置") {
		t.Fatalf("expected lite mode freshness hint, texts=%v", tt.Texts())
	}

	// Switch back to 均衡（默认） -> hint disappears and 内容新鲜度 preserves 24 小时内!
	if err := tt.Click("Exa 搜索模式"); err != nil {
		t.Fatalf("reopen Exa 搜索模式: %v", err)
	}
	if err := tt.Click("均衡（默认）"); err != nil {
		t.Fatalf("pick 均衡（默认）: %v", err)
	}
	tt.Frame()
	if tt.HasText("极速缓存模式固定读取索引缓存，不生效新鲜度设置") {
		t.Fatalf("lite mode hint must hide after switching back to auto")
	}
	if !tt.HasText("24 小时内") {
		t.Fatalf("expected 内容新鲜度 value 24 小时内 preserved after lite round-trip, texts=%v", tt.Texts())
	}

	// Test search -> green banner, then edit timeout clears banner
	if err := tt.Click("测试搜索"); err != nil {
		t.Fatalf("click 测试搜索: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("✓ 连接正常（38 ms）") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("✓ 连接正常（38 ms）") {
		t.Fatalf("expected green test search banner, texts=%v", tt.Texts())
	}
	if err := tt.Click("超时 (秒)"); err != nil {
		t.Fatalf("focus 超时 (秒): %v", err)
	}
	tt.Type("0")
	tt.Frame()
	if tt.HasText("✓ 连接正常（38 ms）") {
		t.Fatalf("editing draft field must immediately clear Exa test success banner")
	}
	// Restore valid timeout (15) via backspace & save
	tt.KeyPress(0, ui.KeyBackspace)
	tt.Frame()
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if !sh.HasBlockingModalOpen() && tt.HasText("Exa") && tt.HasText("auto · highlights · 5 条") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("Exa") || !tt.HasText("auto · highlights · 5 条") {
		t.Fatalf("expected configured Exa collapsed summary, texts=%v", tt.Texts())
	}

	// Direct switch error rollback
	failNextPut.Store(true)
	if err := tt.Click("启用联网搜索"); err != nil {
		t.Fatalf("click 启用联网搜索 (error rollback): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if strings.Contains(strings.Join(tt.Texts(), "\n"), "更新联网搜索开关失败") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "更新联网搜索开关失败") {
		t.Fatalf("expected inline error banner on web search switch failure, texts=%v", tt.Texts())
	}

	mu.Lock()
	if len(saveReqs) == 0 || !saveReqs[0].Enabled || saveReqs[0].MaxAgeHours == nil || *saveReqs[0].MaxAgeHours != 24 {
		mu.Unlock()
		t.Fatalf("unexpected first save req: %+v", saveReqs)
	}
	if len(testReqs) != 1 || testReqs[0].SearchType != protocol.ExaSearchTypeAuto {
		mu.Unlock()
		t.Fatalf("unexpected test reqs: %+v", testReqs)
	}
	mu.Unlock()

	assertReactiveClean(t, tt, "V218_AdminExaSearchModalLiteFreshnessAndDeclutter")
}

// TestHeadlessV218_Export16VisualVerificationShots exports all 16 @2x Retina visual verification PNGs
// (8 Light + 8 Dark) strictly to the directory specified by FAIRY_V218_VISUAL_DIR (e.g. /tmp/fairy-v218-visual).
func TestHeadlessV218_Export16VisualVerificationShots(t *testing.T) {
	shotDir := strings.TrimSpace(os.Getenv("FAIRY_V218_VISUAL_DIR"))
	if shotDir == "" {
		t.Skip("set FAIRY_V218_VISUAL_DIR to export V2.18 16 @2x visual verification PNGs")
	}
	if err := os.MkdirAll(shotDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", shotDir, err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/decision-config/test":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestDecisionConfigResponse{
				OK:        true,
				LatencyMs: 45,
				Message:   "连接正常（45 ms）",
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/embedding-config/test":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestEmbeddingConfigResponse{
				OK:         true,
				LatencyMs:  52,
				Dimensions: 1536,
				Message:    "连接正常（52 ms）· 1536 维",
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/settings/web-search/test":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestWebSearchResponse{
				OK:        true,
				Provider:  string(protocol.WebSearchProviderExa),
				LatencyMs: 38,
				Message:   "连接正常（38 ms）",
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	now := time.Now().UTC()

	newSeededAdminShell := func(themeMode string) *ShellUI {
		sh := newTestShell(t)
		sh.PlatformOS = "darwin"
		_ = sh.App.SetAppearance(themeMode)
		sh.App.Client = model.NewClient(srv.URL, "dev-v218-visual", model.NewMemorySecretStore(), srv.Client())
		sh.App.Client.SetTokens("admin-tok", time.Now().Add(time.Hour), "")
		sh.App.SetCurrentUser(&protocol.UserDTO{
			ID: "u-owner", Email: "owner@fairy.test", Nickname: "Zane",
			Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
		})
		sh.App.SetGate(model.GateReady)
		sh.App.AdminModels.Set([]protocol.AdminModelDTO{
			{
				ModelDTO: protocol.ModelDTO{
					ID: "m-claude", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4-20250514",
					DisplayName: "Claude Sonnet 4", SupportsTools: true, SupportsCaching: true,
					ContextWindow: 200000, MaxOutputTokens: 16384,
					PriceInputMicros: 3_000_000, PriceOutputMicros: 15_000_000,
					IsEnabled: true, IsDefault: true,
				},
				HasAPIKey: true, APIKeyMasked: "sk-ant-****1234",
			},
			{
				ModelDTO: protocol.ModelDTO{
					ID: "m-mini", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o-mini",
					DisplayName: "GPT-4o mini", SupportsTools: true,
					ContextWindow: 128000, MaxOutputTokens: 16384,
					PriceInputMicros: 150_000, PriceOutputMicros: 600_000,
					IsEnabled: false, IsDefault: false,
				},
				HasAPIKey: true, APIKeyMasked: "sk-oai-****5678",
			},
		})
		sh.App.AdminDecisionConfig.Set(&protocol.DecisionConfigDTO{
			Enabled:          true,
			Protocol:         protocol.DecisionProtocolOpenAI,
			BaseURL:          "https://api.openai.com/v1",
			ModelID:          "gpt-4.1-nano",
			PriceInputMicros: 100_000,
			HasAPIKey:        true,
			APIKeyMasked:     "sk-dec-****4455",
		})
		sh.App.AdminEmbeddingConfig.Set(&model.AdminEmbeddingConfigDTO{
			Enabled:          true,
			Provider:         string(protocol.ProviderOpenAICompat),
			BaseURL:          "https://api.openai.com/v1",
			ProviderModelID:  "text-embedding-3-small",
			DisplayName:      "OpenAI Embedding 3 Small",
			Dimensions:       1536,
			PriceInputMicros: 20_000,
			HasAPIKey:        true,
			APIKeyMasked:     "sk-emb-****9999",
		})
		sh.App.AdminOAuthApps.Set([]protocol.AdminOAuthAppDTO{
			{
				ID:                 "oa-1",
				Name:               "Notion",
				Description:        "连接个人或团队 Notion 知识库",
				Icon:               "book",
				Color:              "graphite",
				MCPEndpointURL:     "https://mcp.notion.com/mcp",
				ConfigMode:         protocol.OAuthConfigModeAuto,
				CallbackURL:        "https://fairy.example.com/v1/oauth/callback",
				IsEnabled:          true,
				ConnectedUserCount: 3,
			},
			{
				ID:             "oa-2",
				Name:           "内部 Jira",
				Description:    "内网研发项目与缺陷追踪",
				Icon:           "briefcase",
				Color:          "sky",
				MCPEndpointURL: "http://10.0.0.12:8080/mcp",
				AllowPrivateIP: true,
				ConfigMode:     protocol.OAuthConfigModeManual,
				CallbackURL:    "https://fairy.example.com/v1/oauth/callback",
				IsEnabled:      false,
			},
		})
		sh.App.AdminMCPServers.Set([]protocol.MCPServerDTO{
			{
				ID:            "mcp-1",
				Scope:         protocol.MCPScopeGlobal,
				Name:          "研发工单系统",
				Description:   "查询与创建内部工单",
				EndpointURL:   "https://ops.example.com/mcp",
				Transport:     protocol.MCPTransportStreamableHTTP,
				AuthType:      protocol.MCPAuthBearer,
				HasAuthSecret: true,
				IsEnabled:     true,
				ForceReadOnly: false,
				ToolCount:     12,
				LastSyncedAt:  &now,
			},
		})
		sh.App.AdminPersonalMCPPolicy.Set(&protocol.PersonalMCPPolicyDTO{
			AllowPersonalMCP: true,
			MaxPerUser:       10,
		})
		sh.App.AdminSystemPrompt.Set(&protocol.AdminSystemPromptDTO{
			Template:        prompttmpl.DefaultSystemPromptTemplate,
			DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
			IsDefault:       true,
			Version:         3,
			UpdatedByName:   "Zane",
			UpdatedAt:       &now,
			Placeholders:    prompttmpl.SupportedPlaceholders(),
			Validation:      prompttmpl.ValidateTemplate(prompttmpl.DefaultSystemPromptTemplate),
		})
		sleepPolicy := model.DefaultMemorySleepPolicy()
		sh.App.AdminMemorySleep.Set(&model.SystemSettingsV25Meta{
			MemorySleep: &sleepPolicy,
		})
		sh.App.AdminSettings.Set(&protocol.SystemSettingsDTO{
			DefaultChatModelID:      strPtr("m-claude"),
			ExtractModelID:          strPtr("m-mini"),
			MemoryBudget:            protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
			SchedulePolicy:          protocol.DefaultSchedulePolicy(),
			OutboundSSRFMode:        protocol.OutboundSSRFModeTransparentProxy,
			OutboundSSRFFakeIPCIDRs: protocol.DefaultOutboundSSRFFakeIPCIDRs,
			MemoryExtractHealth: &protocol.MemoryExtractHealthDTO{
				Status:        protocol.MemoryExtractHealthOK,
				LastSuccessAt: &now,
			},
			AttachmentStorage: &protocol.AttachmentStorageConfigDTO{
				Driver: protocol.AttachmentStorageDriverS3,
				Source: protocol.AttachmentStorageSourceAdmin,
				S3: &protocol.AttachmentStorageS3ConfigDTO{
					Endpoint:        "https://s3.cn-east-1.qiniucs.com",
					Region:          "cn-east-1",
					Bucket:          "fairy-attachments",
					AccessKeyID:     "AK_DEMO_1234",
					HasSecretKey:    true,
					SecretKeyMasked: "****8899",
					KeyPrefix:       "prod/files",
				},
			},
			WebSearch: &protocol.WebSearchConfigDTO{
				Enabled:        true,
				Provider:       protocol.WebSearchProviderExa,
				BaseURL:        "https://api.exa.ai",
				HasAPIKey:      true,
				APIKeyMasked:   "exa-****3210",
				TimeoutSeconds: 15,
				SearchType:     protocol.ExaSearchTypeAuto,
				ContentMode:    protocol.ExaContentModeHighlights,
				NumResults:     5,
				MaxCharacters:  2000,
				MaxAgeHours:    24,
			},
		})
		sh.ActiveRoute.Set(RouteAdmin)
		return sh
	}

	makeTester := func(sh *ShellUI, w, h float32) *ui.Tester {
		var uiCtx *ui.Context
		tt := ui.NewTester(func() {
			if uiCtx == nil {
				uiCtx = ui.Current()
				sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
			}
			renderRootView(sh)
		}, w, h)
		tt.SetScale(2)
		tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
		tt.Frame()
		tt.Advance(200 * time.Millisecond)
		return tt
	}

	expectedFiles := make([]string, 0, 16)

	for _, tc := range []struct {
		mode   string
		offset int
	}{
		{"light", 0},
		{"dark", 1},
	} {
		// Pair 1 (01/02): Tab 1 Models
		{
			sh := newSeededAdminShell(tc.mode)
			sh.AdminTab.Set(AdminTabModels)
			tt := makeTester(sh, 1180, 960)
			name := "01-admin-models-light.png"
			if tc.mode == "dark" {
				name = "02-admin-models-dark.png"
			}
			saveVisualShotIfRequested(t, shotDir, name, tt.Image())
			expectedFiles = append(expectedFiles, name)
		}

		// Pair 2 (03/04): Decision Model 480px modal with test OK banner
		{
			sh := newSeededAdminShell(tc.mode)
			sh.AdminTab.Set(AdminTabModels)
			tt := makeTester(sh, 1180, 860)
			if err := tt.Click("编辑决策模型"); err != nil {
				t.Fatalf("%s click 编辑决策模型: %v", tc.mode, err)
			}
			tt.Frame()
			if err := tt.Click("测试连接"); err != nil {
				t.Fatalf("%s click decision 测试连接: %v", tc.mode, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if strings.Contains(strings.Join(tt.Texts(), "\n"), "45 ms") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			tt.Advance(200 * time.Millisecond)
			name := "03-decision-modal-light.png"
			if tc.mode == "dark" {
				name = "04-decision-modal-dark.png"
			}
			saveVisualShotIfRequested(t, shotDir, name, tt.Image())
			expectedFiles = append(expectedFiles, name)
		}

		// Pair 3 (05/06): Embedding Model 480px modal with test OK banner
		{
			sh := newSeededAdminShell(tc.mode)
			sh.AdminTab.Set(AdminTabModels)
			tt := makeTester(sh, 1180, 860)
			if err := tt.Click("编辑向量模型"); err != nil {
				t.Fatalf("%s click 编辑向量模型: %v", tc.mode, err)
			}
			tt.Frame()
			if err := tt.Click("测试连接"); err != nil {
				t.Fatalf("%s click embedding 测试连接: %v", tc.mode, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if strings.Contains(strings.Join(tt.Texts(), "\n"), "52 ms") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			tt.Advance(200 * time.Millisecond)
			name := "05-embedding-modal-light.png"
			if tc.mode == "dark" {
				name = "06-embedding-modal-dark.png"
			}
			saveVisualShotIfRequested(t, shotDir, name, tt.Image())
			expectedFiles = append(expectedFiles, name)
		}

		// Pair 4 (07/08): Tab 2 Connections
		{
			sh := newSeededAdminShell(tc.mode)
			sh.AdminTab.Set(AdminTabConnections)
			tt := makeTester(sh, 1180, 860)
			name := "07-admin-connections-light.png"
			if tc.mode == "dark" {
				name = "08-admin-connections-dark.png"
			}
			saveVisualShotIfRequested(t, shotDir, name, tt.Image())
			expectedFiles = append(expectedFiles, name)
		}

		// Pair 5 (09/10): Tab 4 System Top (System Prompt + Exa Summary + Memory Capacity + Schedule)
		{
			sh := newSeededAdminShell(tc.mode)
			sh.AdminTab.Set(AdminTabSystem)
			tt := makeTester(sh, 1180, 1180)
			name := "09-admin-system-top-light.png"
			if tc.mode == "dark" {
				name = "10-admin-system-top-dark.png"
			}
			saveVisualShotIfRequested(t, shotDir, name, tt.Image())
			expectedFiles = append(expectedFiles, name)
		}

		// Pair 6 (11/12): Tab 4 System Bottom (Scrolled to Memory Governance + S3 Storage + SSRF Fake-IP)
		{
			sh := newSeededAdminShell(tc.mode)
			sh.AdminTab.Set(AdminTabSystem)
			tt := makeTester(sh, 1180, 1280)
			// Scroll in the right gutter (outside the System Prompt TextArea) so the outer Admin ScrollView scrolls to the bottom groups.
			scrollPt := ui.Point{X: 1120, Y: 600}
			tt.MoveTo(scrollPt)
			for i := 0; i < 24; i++ {
				tt.Scroll(scrollPt, 0, 140)
				tt.Frame()
			}
			tt.Advance(200 * time.Millisecond)
			name := "11-admin-system-bottom-light.png"
			if tc.mode == "dark" {
				name = "12-admin-system-bottom-dark.png"
			}
			saveVisualShotIfRequested(t, shotDir, name, tt.Image())
			expectedFiles = append(expectedFiles, name)
		}

		// Pair 7 (13/14): Exa 480px modal in auto mode with test OK banner
		{
			sh := newSeededAdminShell(tc.mode)
			sh.AdminTab.Set(AdminTabSystem)
			tt := makeTester(sh, 1180, 1400)
			if err := tt.Click("编辑联网搜索"); err != nil {
				t.Fatalf("%s click 编辑联网搜索: %v", tc.mode, err)
			}
			tt.Frame()
			if err := tt.Click("测试搜索"); err != nil {
				t.Fatalf("%s click 测试搜索: %v", tc.mode, err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("✓ 连接正常（38 ms）") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !tt.HasText("✓ 连接正常（38 ms）") {
				t.Fatalf("%s expected Exa green test banner before screenshot, texts=%v", tc.mode, tt.Texts())
			}
			tt.Resize(1180, 860)
			tt.Frame()
			tt.Advance(200 * time.Millisecond)
			name := "13-exa-modal-auto-light.png"
			if tc.mode == "dark" {
				name = "14-exa-modal-auto-dark.png"
			}
			saveVisualShotIfRequested(t, shotDir, name, tt.Image())
			expectedFiles = append(expectedFiles, name)
		}

		// Pair 8 (15/16): Exa 480px modal in lite mode dimming 内容新鲜度 + 1-line hint
		{
			sh := newSeededAdminShell(tc.mode)
			sh.AdminTab.Set(AdminTabSystem)
			tt := makeTester(sh, 1180, 1400)
			if err := tt.Click("编辑联网搜索"); err != nil {
				t.Fatalf("%s click 编辑联网搜索 (lite): %v", tc.mode, err)
			}
			tt.Frame()
			if err := tt.Click("Exa 搜索模式"); err != nil {
				t.Fatalf("%s click Exa 搜索模式: %v", tc.mode, err)
			}
			if err := tt.Click("极速缓存"); err != nil {
				t.Fatalf("%s pick 极速缓存: %v", tc.mode, err)
			}
			tt.Frame()
			if !tt.HasText("极速缓存模式固定读取索引缓存，不生效新鲜度设置") {
				t.Fatalf("%s expected lite mode hint before screenshot, texts=%v", tc.mode, tt.Texts())
			}
			tt.Resize(1180, 860)
			tt.Frame()
			tt.Advance(200 * time.Millisecond)
			name := "15-exa-modal-lite-light.png"
			if tc.mode == "dark" {
				name = "16-exa-modal-lite-dark.png"
			}
			saveVisualShotIfRequested(t, shotDir, name, tt.Image())
			expectedFiles = append(expectedFiles, name)
		}
	}

	if len(expectedFiles) != 16 {
		t.Fatalf("expected 16 visual verification shots, got %d", len(expectedFiles))
	}
	for _, name := range expectedFiles {
		info, err := os.Stat(filepath.Join(shotDir, name))
		if err != nil || info.Size() == 0 {
			t.Fatalf("missing or empty visual verification shot %s: err=%v", name, err)
		}
	}
}

func TestV218_DecisionProtocolShortLabels(t *testing.T) {
	if got := decisionProtocolShortLabel(protocol.DecisionProtocolOpenAI); got != "OpenAI Decisions" {
		t.Fatalf("OpenAI short label = %q, want %q", got, "OpenAI Decisions")
	}
	if got := decisionProtocolShortLabel(protocol.DecisionProtocolGemini); got != "Gemini Decisions" {
		t.Fatalf("Gemini short label = %q, want %q", got, "Gemini Decisions")
	}
	if got := decisionProtocolShortLabel(protocol.DecisionProtocolSystemOne); got != "System One" {
		t.Fatalf("System One short label = %q, want %q", got, "System One")
	}
}

func TestHeadlessV218_DirectSwitchesIgnorePassiveHydrationWhileInFlight(t *testing.T) {
	var (
		decStarted = make(chan struct{}, 1)
		decRelease = make(chan struct{})
		decPuts    atomic.Int32

		embStarted = make(chan struct{}, 1)
		embRelease = make(chan struct{})
		embPuts    atomic.Int32

		wsStarted = make(chan struct{}, 1)
		wsRelease = make(chan struct{})
		wsPuts    atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/decision-config":
			decPuts.Add(1)
			var req protocol.UpdateDecisionConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			select {
			case decStarted <- struct{}{}:
			default:
			}
			<-decRelease
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.DecisionConfigDTO{
				Enabled:        req.Enabled,
				Protocol:       req.Protocol,
				BaseURL:        req.BaseURL,
				ModelID:        req.ModelID,
				AllowPrivateIP: req.AllowPrivateIP,
				HasAPIKey:      true,
				APIKeyMasked:   "sk-****1111",
			}))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/embedding-config":
			embPuts.Add(1)
			var req model.UpdateAdminEmbeddingConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			select {
			case embStarted <- struct{}{}:
			default:
			}
			<-embRelease
			_ = json.NewEncoder(w).Encode(protocol.OK(model.AdminEmbeddingConfigDTO{
				Provider:        req.Provider,
				BaseURL:         req.BaseURL,
				ProviderModelID: req.ProviderModelID,
				Dimensions:      req.Dimensions,
				Enabled:         req.Enabled,
				HasAPIKey:       true,
				APIKeyMasked:    "sk-****2222",
			}))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/settings/web-search":
			wsPuts.Add(1)
			var req protocol.UpdateWebSearchConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			select {
			case wsStarted <- struct{}{}:
			default:
			}
			<-wsRelease
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.WebSearchConfigDTO{
				Enabled:        req.Enabled,
				Provider:       protocol.WebSearchProviderExa,
				HasAPIKey:      true,
				APIKeyMasked:   "exa-****3333",
				SearchType:     protocol.ExaSearchTypeAuto,
				ContentMode:    protocol.ExaContentModeHighlights,
				NumResults:     5,
				MaxCharacters:  2000,
				MaxAgeHours:    -1,
				TimeoutSeconds: 15,
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	sh := newTestShell(t)
	sh.PlatformOS = "darwin"
	sh.App.Client = model.NewClient(srv.URL, "dev-v218-busy", model.NewMemorySecretStore(), srv.Client())
	sh.App.Client.SetTokens("admin-tok", time.Now().Add(time.Hour), "")
	sh.App.SetCurrentUser(&protocol.UserDTO{
		ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner",
		Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
	})
	sh.App.SetGate(model.GateReady)

	initDec := protocol.DecisionConfigDTO{
		Enabled:      true,
		Protocol:     protocol.DecisionProtocolOpenAI,
		ModelID:      "gpt-6-luna",
		HasAPIKey:    true,
		APIKeyMasked: "sk-****1111",
	}
	initEmb := model.AdminEmbeddingConfigDTO{
		Provider:        string(protocol.ProviderOpenAICompat),
		ProviderModelID: "text-embedding-3-small",
		Dimensions:      1536,
		Enabled:         true,
		HasAPIKey:       true,
		APIKeyMasked:    "sk-****2222",
	}
	initWS := protocol.WebSearchConfigDTO{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderExa,
		HasAPIKey:      true,
		APIKeyMasked:   "exa-****3333",
		SearchType:     protocol.ExaSearchTypeAuto,
		ContentMode:    protocol.ExaContentModeHighlights,
		NumResults:     5,
		MaxCharacters:  2000,
		MaxAgeHours:    -1,
		TimeoutSeconds: 15,
	}
	sh.App.AdminDecisionConfig.Set(&initDec)
	sh.App.AdminEmbeddingConfig.Set(&initEmb)
	sh.App.AdminWebSearchConfig.Set(&initWS)
	sh.App.AdminSettings.Set(&protocol.SystemSettingsDTO{
		WebSearch: &initWS,
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 1400)
	tt.SetTitleBar(ui.TitleBar{Height: 52, Left: 72})
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()

	switchChecked := func(name string) bool {
		for _, ai := range tt.AccessAll() {
			if ai.Name == name {
				return ai.Value == "true" || strings.Contains(strings.ToLower(ai.Value), "on")
			}
		}
		t.Fatalf("switch %q not found in accessibility tree", name)
		return false
	}

	// 1. Decision switch: click OFF -> while PUT is in-flight, passive stale Enabled=true hydration MUST NOT flip switch back or trigger extra PUT!
	if err := tt.Click("启用决策模型"); err != nil {
		t.Fatalf("click 启用决策模型: %v", err)
	}
	select {
	case <-decStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for decision PUT to start")
	}
	tt.Frame()
	if switchChecked("启用决策模型") {
		t.Fatal("decision switch should be optimistically OFF while PUT is in-flight")
	}
	staleDec := initDec
	staleDec.Enabled = true
	sh.App.AdminDecisionConfig.Set(&staleDec)
	tt.Frame()
	if switchChecked("启用决策模型") {
		t.Fatal("passive stale AdminDecisionConfig hydration flickered decision switch back ON while PUT was in-flight")
	}
	close(decRelease)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cfg := sh.App.AdminDecisionConfig.Peek(); cfg != nil && !cfg.Enabled {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if decPuts.Load() != 1 || switchChecked("启用决策模型") {
		t.Fatalf("expected exactly 1 decision PUT and final OFF, puts=%d checked=%v", decPuts.Load(), switchChecked("启用决策模型"))
	}

	// 2. Embedding switch: click OFF -> stale Enabled=true hydration during in-flight PUT MUST be ignored!
	if err := tt.Click("启用向量模型"); err != nil {
		t.Fatalf("click 启用向量模型: %v", err)
	}
	select {
	case <-embStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for embedding PUT to start")
	}
	tt.Frame()
	if switchChecked("启用向量模型") {
		t.Fatal("embedding switch should be optimistically OFF while PUT is in-flight")
	}
	staleEmb := initEmb
	staleEmb.Enabled = true
	sh.App.AdminEmbeddingConfig.Set(&staleEmb)
	tt.Frame()
	if switchChecked("启用向量模型") {
		t.Fatal("passive stale AdminEmbeddingConfig hydration flickered embedding switch back ON while PUT was in-flight")
	}
	close(embRelease)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cfg := sh.App.AdminEmbeddingConfig.Peek(); cfg != nil && !cfg.Enabled {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if embPuts.Load() != 1 || switchChecked("启用向量模型") {
		t.Fatalf("expected exactly 1 embedding PUT and final OFF, puts=%d checked=%v", embPuts.Load(), switchChecked("启用向量模型"))
	}

	// 3. Web Search switch: click OFF -> stale AdminWebSearchConfig AND AdminSettings hydration during in-flight PUT MUST be ignored!
	sh.AdminTab.Set(AdminTabSystem)
	tt.Frame()
	if err := tt.Click("启用联网搜索"); err != nil {
		t.Fatalf("click 启用联网搜索: %v", err)
	}
	select {
	case <-wsStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for web-search PUT to start")
	}
	tt.Frame()
	if switchChecked("启用联网搜索") {
		t.Fatal("web search switch should be optimistically OFF while PUT is in-flight")
	}
	staleWS := initWS
	staleWS.Enabled = true
	sh.App.AdminWebSearchConfig.Set(&staleWS)
	sh.App.AdminSettings.Set(&protocol.SystemSettingsDTO{WebSearch: &staleWS})
	tt.Frame()
	if switchChecked("启用联网搜索") {
		t.Fatal("passive stale web-search hydration flickered switch back ON while PUT was in-flight")
	}
	close(wsRelease)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cfg := sh.App.AdminWebSearchConfig.Peek(); cfg != nil && !cfg.Enabled {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if wsPuts.Load() != 1 || switchChecked("启用联网搜索") {
		t.Fatalf("expected exactly 1 web-search PUT and final OFF, puts=%d checked=%v", wsPuts.Load(), switchChecked("启用联网搜索"))
	}
}
