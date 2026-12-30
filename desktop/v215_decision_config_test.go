package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV215_DecisionProviderLabelsAndClone(t *testing.T) {
	want := map[protocol.ModelProvider]string{
		protocol.ModelProvider(protocol.DecisionProtocolOpenAI):    "OpenAI 决策",
		protocol.ModelProvider(protocol.DecisionProtocolSystemOne): "System One",
		protocol.ModelProvider(protocol.DecisionProtocolGemini):    "Gemini 决策",
	}
	for p, lbl := range want {
		if got := providerLabel(p); got != lbl {
			t.Errorf("providerLabel(%q) = %q, want %q", p, got, lbl)
		}
	}

	now := time.Now().UTC()
	orig := &protocol.DecisionConfigDTO{
		Enabled:          true,
		Protocol:         protocol.DecisionProtocolSystemOne,
		BaseURL:          "https://dashscope.aliyuncs.com/compatible-mode/v1",
		HasAPIKey:        true,
		APIKeyMasked:     "sk-****1234",
		ModelID:          "jev",
		PriceInputMicros: 100_000,
		AllowPrivateIP:   false,
		UpdatedAt:        &now,
	}
	cp := model.CloneDecisionConfigDTO(orig)
	if cp == nil || cp == orig || cp.UpdatedAt == orig.UpdatedAt || cp.ModelID != "jev" {
		t.Fatalf("CloneDecisionConfigDTO must deep copy struct and UpdatedAt")
	}
}

func TestHeadlessV215_AdminDecisionConfigFullFlowAndVisualShots(t *testing.T) {
	var (
		mu        sync.Mutex
		putReqs   []protocol.UpdateDecisionConfigRequest
		testReqs  []protocol.TestDecisionConfigRequest
		testMode  = "ok"
		serverCfg = protocol.DecisionConfigDTO{
			Enabled:          false,
			Protocol:         protocol.DecisionProtocolOpenAI,
			BaseURL:          "",
			HasAPIKey:        false,
			APIKeyMasked:     "",
			ModelID:          "",
			PriceInputMicros: 100_000,
			AllowPrivateIP:   false,
		}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/decision-config":
			mu.Lock()
			dto := serverCfg
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(dto))

		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/decision-config":
			var req protocol.UpdateDecisionConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			putReqs = append(putReqs, req)
			now := time.Now().UTC()
			serverCfg.Enabled = req.Enabled
			serverCfg.Protocol = req.Protocol
			serverCfg.BaseURL = strings.TrimSpace(req.BaseURL)
			serverCfg.ModelID = strings.TrimSpace(req.ModelID)
			serverCfg.DisplayName = strings.TrimSpace(req.ModelID)
			if req.PriceInputMicros != nil {
				serverCfg.PriceInputMicros = *req.PriceInputMicros
			}
			serverCfg.AllowPrivateIP = req.AllowPrivateIP
			if strings.TrimSpace(req.APIKey) != "" {
				serverCfg.HasAPIKey = true
				serverCfg.APIKeyMasked = "sk-****7890"
			}
			serverCfg.UpdatedAt = &now
			dto := serverCfg
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(dto))

		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/decision-config/test":
			var req protocol.TestDecisionConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			testReqs = append(testReqs, req)
			mode := testMode
			mu.Unlock()
			if mode == "fail" {
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestDecisionConfigResponse{
					OK:        false,
					Protocol:  string(req.Protocol),
					ModelID:   req.ModelID,
					LatencyMs: 64,
					Message:   "连接失败：API Key 无效或无权限（HTTP 401）",
				}))
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestDecisionConfigResponse{
				OK:          true,
				Protocol:    string(req.Protocol),
				ModelID:     req.ModelID,
				LatencyMs:   42,
				Probability: 0.99,
				Message:     "连接正常（42 ms · 返回概率 0.99）",
			}))

		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v215_decision_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v215-test", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.CurrentUser.Set(&protocol.UserDTO{
		ID:       "admin-1",
		Email:    "owner@fairy.test",
		Nickname: "Owner",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)
	app.Bots.Set([]protocol.BotDTO{
		{ID: "bot-1", UserID: "admin-1", Name: "Fairy", AvatarIcon: "sparkles", AvatarColor: "emerald", IsDefault: true},
	})
	app.SelectedBotID.Set("bot-1")
	app.AdminModels.Set([]protocol.AdminModelDTO{
		{
			ModelDTO: protocol.ModelDTO{
				ID:                "m-main",
				Provider:          protocol.ProviderAnthropic,
				ProviderModelID:   "claude-sonnet-4-20250514",
				DisplayName:       "Claude Sonnet 4",
				ContextWindow:     200000,
				MaxOutputTokens:   16384,
				PriceInputMicros:  3_000_000,
				PriceOutputMicros: 15_000_000,
				IsEnabled:         true,
				IsDefault:         true,
			},
			HasAPIKey:    true,
			APIKeyMasked: "sk-****1111",
		},
		{
			ModelDTO: protocol.ModelDTO{
				ID:                "m-ext",
				Provider:          protocol.ProviderOpenAICompat,
				ProviderModelID:   "gpt-4o-mini",
				DisplayName:       "GPT-4o mini",
				ContextWindow:     128000,
				MaxOutputTokens:   16384,
				PriceInputMicros:  150_000,
				PriceOutputMicros: 600_000,
				IsEnabled:         false,
			},
			HasAPIKey:    true,
			APIKeyMasked: "sk-****3333",
		},
	})
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		DefaultChatModelID: strPtr("m-main"),
		ExtractModelID:     strPtr("m-ext"),
		MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	})
	app.AdminEmbeddingConfig.Set(&model.AdminEmbeddingConfigDTO{
		Enabled:          true,
		Provider:         string(protocol.ProviderOpenAICompat),
		ProviderModelID:  "text-embedding-3-small",
		DisplayName:      "OpenAI Embedding 3 Small",
		Dimensions:       1536,
		PriceInputMicros: 20_000,
		HasAPIKey:        true,
		APIKeyMasked:     "sk-****9999",
	})

	var uiCtx *ui.Context
	// Tall viewport (1280x1680) lets all 4 groups render cleanly without scrolling for visual inspection & click tests.
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 1680)
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	tt.SetDark(false)

	// 1. Ordinary user view has ZERO technical leakage (AC-8).
	sh.ActiveRoute.Set(RouteChat)
	tt.Frame()
	for _, forbidden := range []string{"决策模型", "System One", "OpenAI Decisions", "Gemini Decisions", "decision_config"} {
		if tt.HasText(forbidden) {
			t.Fatalf("ordinary user chat view must NOT expose %q", forbidden)
		}
	}

	// 2. Open Admin Models tab with zero user clicks + async passive AdminDecisionConfig hydration -> 0 HTTP writes!
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()

	go func() {
		time.Sleep(15 * time.Millisecond)
		app.RunOnUI(func() {
			cp := model.CloneDecisionConfigDTO(&serverCfg)
			app.AdminDecisionConfig.Set(cp)
		})
	}()
	for i := 0; i < 8; i++ {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(putReqs) != 0 || len(testReqs) != 0 {
		mu.Unlock()
		t.Fatalf("passive hydration must emit 0 PUT/POST requests, got put=%d test=%d", len(putReqs), len(testReqs))
	}
	mu.Unlock()

	// Verify 4-group layout & copy (V2.18 decluttered titles).
	texts := tt.Texts()
	idxOf := func(needle string) int {
		for i, tx := range texts {
			if tx == needle {
				return i
			}
		}
		return -1
	}
	g1 := idxOf("对话模型")
	g2 := idxOf("辅助模型")
	g3 := idxOf("决策模型")
	g4 := idxOf("向量模型")
	if g1 < 0 || g2 < 0 || g3 < 0 || g4 < 0 || !(g1 < g2 && g2 < g3 && g3 < g4) {
		t.Fatalf("expected 4 groups in order (对话模型 < 辅助模型 < 决策模型 < 向量模型), indices=%d,%d,%d,%d", g1, g2, g3, g4)
	}
	if !tt.HasText("未配置") {
		t.Fatalf("expected unconfigured decision model summary")
	}

	// Open unified 480px Decision Model modal ("配置决策模型")
	if err := tt.Click("配置决策模型"); err != nil {
		t.Fatalf("open decision model modal: %v", err)
	}
	tt.Frame()
	if !tt.HasText("配置决策模型") {
		t.Fatalf("expected decision modal title 配置决策模型, texts=%v", tt.Texts())
	}

	// 3. Protocol switching: OpenAI -> System One auto-fills official Base URL
	if err := tt.Click("决策模型协议格式"); err != nil {
		t.Fatalf("open protocol select: %v", err)
	}
	if err := tt.Click("System One (/v1/systemone · Jev / 阿里云百炼)"); err != nil {
		t.Fatalf("pick System One: %v", err)
	}
	tt.Frame()

	replaceInput := func(label, text string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("focus %q: %v", label, err)
		}
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Key(0, ui.KeyBackspace)
		if text != "" {
			tt.Type(text)
		}
		tt.Frame()
	}

	// Type custom gateway Base URL, then switch protocol to Gemini and back to System One -> custom URL MUST NOT be overwritten!
	customGateway := "https://dashscope.aliyuncs.com/compatible-mode/v1"
	replaceInput("决策模型 Base URL", customGateway)

	if err := tt.Click("决策模型协议格式"); err != nil {
		t.Fatalf("reopen protocol select: %v", err)
	}
	if err := tt.Click("Google Gemini Decisions (/v1beta/decisions)"); err != nil {
		t.Fatalf("pick Gemini Decisions: %v", err)
	}
	tt.Frame()
	if !tt.HasText(customGateway) {
		t.Fatalf("switching protocol MUST NOT overwrite custom gateway URL %q", customGateway)
	}

	// Switch back to System One
	if err := tt.Click("决策模型协议格式"); err != nil {
		t.Fatalf("reopen protocol select 2: %v", err)
	}
	if err := tt.Click("System One (/v1/systemone · Jev / 阿里云百炼)"); err != nil {
		t.Fatalf("pick System One 2: %v", err)
	}
	tt.Frame()

	// Fill Model ID and API Key (first-time save auto-enables without modal enable switch)
	replaceInput("决策模型 ID", "jev")
	replaceInput("决策模型 API Key", "sk-live-secret-key-7890")

	// 4. Click "测试连接" -> emerald success banner appears!
	if err := tt.Click("测试连接"); err != nil {
		t.Fatalf("click 测试连接: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	okBannerShown := false
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("✓ 连接正常（42 ms · 返回概率 0.99）") {
			okBannerShown = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !okBannerShown {
		t.Fatalf("expected emerald test OK banner, texts=%v", tt.Texts())
	}

	// 5. Editing any draft field MUST immediately clear the old test OK banner!
	replaceInput("决策模型 ID", "jev-2")
	if tt.HasText("✓ 连接正常（42 ms · 返回概率 0.99）") {
		t.Fatalf("editing draft field MUST immediately clear stale test OK banner")
	}
	replaceInput("决策模型 ID", "jev")

	// Save config -> sends PUT /v1/admin/decision-config (auto-enabled), closes modal, shows 已保存 & summary row (jev / System One)!
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	savedDone := false
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("已保存") && tt.HasText("jev") && tt.HasText("System One") {
			savedDone = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !savedDone {
		t.Fatalf("expected 已保存 and configured decision summary (jev / System One), texts=%v", tt.Texts())
	}
	if tt.HasText("sk-live-secret-key-7890") {
		t.Fatalf("plaintext API key must be cleared after save")
	}

	// Export Light HD screenshot if requested
	shotsDir := os.Getenv("FAIRY_V215_SHOTS_DIR")
	saveVisualShotIfRequested(t, shotsDir, "01-admin-models-4groups-light-test-ok.png", tt.Image())

	// 6. Reopen in Dark mode and test connection failure -> renders sanitized red banner with 0 key leak!
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	if err := tt.Click("编辑决策模型"); err != nil {
		t.Fatalf("reopen 编辑决策模型: %v", err)
	}
	tt.Frame()
	mu.Lock()
	testMode = "fail"
	mu.Unlock()
	if err := tt.Click("测试连接"); err != nil {
		t.Fatalf("click 测试连接 (fail): %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	failBannerShown := false
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("连接失败：API Key 无效或无权限（HTTP 401）") {
			failBannerShown = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !failBannerShown {
		t.Fatalf("expected sanitized red failure banner, texts=%v", tt.Texts())
	}
	if tt.HasText("sk-live-secret-key-7890") {
		t.Fatalf("error banner must never leak plaintext API key")
	}

	// Export Dark HD screenshot showing all 4 groups + Group 3 failure banner in Dark mode.
	saveVisualShotIfRequested(t, shotsDir, "02-admin-models-4groups-dark-test-fail.png", tt.Image())

	// Verify PUT payload contents
	mu.Lock()
	if len(putReqs) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 PUT request, got %d", len(putReqs))
	}
	pr := putReqs[0]
	mu.Unlock()
	if !pr.Enabled || pr.Protocol != protocol.DecisionProtocolSystemOne || pr.BaseURL != customGateway || pr.ModelID != "jev" || pr.PriceInputMicros == nil || *pr.PriceInputMicros != 100_000 {
		t.Fatalf("unexpected PUT payload: %+v", pr)
	}

	// Reactive hygiene checks
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites (%d): %v", len(ow), ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked (%d): %v", len(ut), ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects (%d): %v", len(se), se)
	}
}

func TestHeadlessV215_CustomBaseURLHydrationPriceValidationAndCrossTargetError(t *testing.T) {
	var (
		mu        sync.Mutex
		putReqs   []protocol.UpdateDecisionConfigRequest
		testReqs  []protocol.TestDecisionConfigRequest
		serverCfg = protocol.DecisionConfigDTO{
			Enabled:          true,
			Protocol:         protocol.DecisionProtocolSystemOne,
			BaseURL:          "https://custom.gateway.example/v1",
			HasAPIKey:        true,
			APIKeyMasked:     "sk-****4321",
			ModelID:          "jev",
			PriceInputMicros: 100_000,
			AllowPrivateIP:   false,
		}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/decision-config":
			var req protocol.UpdateDecisionConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			putReqs = append(putReqs, req)
			// Simulate backend same-origin guard rejecting changed target with empty API key.
			if strings.TrimSpace(req.APIKey) == "" && (req.Protocol != serverCfg.Protocol || strings.TrimSpace(req.BaseURL) != serverCfg.BaseURL || req.AllowPrivateIP != serverCfg.AllowPrivateIP) {
				mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrValidation, "修改协议、接口地址或内网访问开关后，出于安全原因请重新填写 API Key", nil))
				return
			}
			now := time.Now().UTC()
			serverCfg.Enabled = req.Enabled
			serverCfg.Protocol = req.Protocol
			serverCfg.BaseURL = strings.TrimSpace(req.BaseURL)
			serverCfg.ModelID = strings.TrimSpace(req.ModelID)
			if req.PriceInputMicros != nil {
				serverCfg.PriceInputMicros = *req.PriceInputMicros
			}
			serverCfg.AllowPrivateIP = req.AllowPrivateIP
			serverCfg.UpdatedAt = &now
			dto := serverCfg
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(dto))

		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/decision-config/test":
			var req protocol.TestDecisionConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			testReqs = append(testReqs, req)
			mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrValidation, "修改协议、接口地址或内网访问开关后，出于安全原因请重新填写 API Key", nil))

		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v215_p26_ui.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v215-p26", secrets, srv.Client())
	app := model.NewAppState(st, client, secrets)
	defer app.Shutdown()
	sh := NewShellUI(app)

	app.CurrentUser.Set(&protocol.UserDTO{
		ID:       "admin-1",
		Email:    "owner@fairy.test",
		Nickname: "Owner",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	app.Gate.Set(model.GateReady)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 1680)
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))

	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()

	// 1. Async hydration of custom Base URL with System One MUST NOT be overwritten by protocol watch (and emits 0 PUTs).
	go func() {
		time.Sleep(15 * time.Millisecond)
		app.RunOnUI(func() {
			cp := model.CloneDecisionConfigDTO(&serverCfg)
			app.AdminDecisionConfig.Set(cp)
		})
	}()
	deadline := time.Now().Add(2 * time.Second)
	hydrated := false
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("jev") && tt.HasText("System One") {
			hydrated = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !hydrated {
		t.Fatalf("expected async hydrated decision summary (jev / System One), texts=%v", tt.Texts())
	}
	if err := tt.Click("编辑决策模型"); err != nil {
		t.Fatalf("open 编辑决策模型 modal: %v", err)
	}
	for i := 0; i < 6; i++ {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("https://custom.gateway.example/v1") {
		t.Fatalf("protocol watch overwrote async hydrated custom Base URL! texts=%v", tt.Texts())
	}
	mu.Lock()
	if len(putReqs) != 0 || len(testReqs) != 0 {
		mu.Unlock()
		t.Fatalf("passive hydration emitted unexpected writes: put=%d test=%d", len(putReqs), len(testReqs))
	}
	mu.Unlock()

	replaceInput := func(label, text string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("focus %q: %v", label, err)
		}
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Key(0, ui.KeyBackspace)
		if text != "" {
			tt.Type(text)
		}
		tt.Frame()
	}

	// 2. Price validation: "-1" and "abc" show inline error and emit 0 PUT; "" sends nil; "0" sends &0.
	for _, badPrice := range []string{"-1", "abc"} {
		replaceInput("决策模型输入单价", badPrice)
		if err := tt.Click("保存"); err != nil {
			t.Fatalf("click 保存 (%s): %v", badPrice, err)
		}
		tt.Frame()
		if !tt.HasText("输入单价必须为非负美元数值（$/1M）") {
			t.Fatalf("expected validation error for price=%q, texts=%v", badPrice, tt.Texts())
		}
	}
	mu.Lock()
	if len(putReqs) != 0 {
		mu.Unlock()
		t.Fatalf("invalid price inputs must not emit PUT, got %d", len(putReqs))
	}
	mu.Unlock()

	// Empty price "" -> sends PriceInputMicros == nil!
	replaceInput("决策模型输入单价", "")
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 (empty price): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		n := len(putReqs)
		mu.Unlock()
		if n >= 1 && tt.HasText("已保存") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(putReqs) != 1 || putReqs[0].PriceInputMicros != nil {
		mu.Unlock()
		t.Fatalf("empty price input must send PriceInputMicros=nil, got %+v", putReqs)
	}
	mu.Unlock()

	// Reopen modal and submit explicit "0" -> sends *PriceInputMicros == 0!
	if err := tt.Click("编辑决策模型"); err != nil {
		t.Fatalf("reopen 编辑决策模型 (0 price): %v", err)
	}
	tt.Frame()
	replaceInput("决策模型输入单价", "0")
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 (0 price): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		n := len(putReqs)
		mu.Unlock()
		if n >= 2 && tt.HasText("已保存") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(putReqs) != 2 || putReqs[1].PriceInputMicros == nil || *putReqs[1].PriceInputMicros != 0 {
		mu.Unlock()
		t.Fatalf("explicit 0 price input must send *PriceInputMicros=0, got %+v", putReqs)
	}
	mu.Unlock()

	// 3. Changing Base URL with empty API key triggers 400 inline red notice on both Test and Save.
	if err := tt.Click("编辑决策模型"); err != nil {
		t.Fatalf("reopen 编辑决策模型 (cross-target): %v", err)
	}
	tt.Frame()
	replaceInput("决策模型 Base URL", "https://other.gateway.example/v1")
	if err := tt.Click("测试连接"); err != nil {
		t.Fatalf("click 测试连接 (cross-target): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("修改协议、接口地址或内网访问开关后，出于安全原因请重新填写 API Key") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("修改协议、接口地址或内网访问开关后，出于安全原因请重新填写 API Key") {
		t.Fatalf("expected 400 red banner on cross-target test with empty key, texts=%v", tt.Texts())
	}

	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click 保存 (cross-target): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("保存失败：修改协议、接口地址或内网访问开关后，出于安全原因请重新填写 API Key") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !tt.HasText("保存失败：修改协议、接口地址或内网访问开关后，出于安全原因请重新填写 API Key") {
		t.Fatalf("expected 400 inline save failure on cross-target save with empty key, texts=%v", tt.Texts())
	}

	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected OwnedWrites (%d): %v", len(ow), ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("unexpected Untracked (%d): %v", len(ut), ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected StaticEffects (%d): %v", len(se), se)
	}
}
