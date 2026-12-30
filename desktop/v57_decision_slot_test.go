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

func TestV57_CallTypeLabelsAndCloneDecisionModelID(t *testing.T) {
	wantLabels := map[protocol.UsageCallType]string{
		protocol.CallTypeChatMain:        "主对话",
		protocol.CallTypeTopicRouting:    "话题路由决策",
		protocol.CallTypeMemoryRewrite:   "检索查询改写",
		protocol.CallTypeMemoryExtract:   "记忆提取",
		protocol.CallTypeMemorySleep:     "记忆睡眠整理",
		protocol.CallTypeContextCompact:  "上下文压缩",
		protocol.CallTypeMemoryEmbedding: "向量检索",
		protocol.CallTypeScheduledRun:    "定时任务",
		protocol.CallTypeToolSearch:      "工具检索",
	}
	for ct, want := range wantLabels {
		if got := callTypeLabel(ct); got != want {
			t.Errorf("callTypeLabel(%q) = %q, want %q", ct, got, want)
		}
	}

	origDec := "m-dec-1"
	origExt := "m-ext-1"
	origCmp := "m-cmp-1"
	src := protocol.SystemSettingsDTO{
		DecisionModelID:       &origDec,
		ExtractModelID:        &origExt,
		ContextCompactModelID: &origCmp,
	}
	cloned := model.CloneSystemSettingsDTO(src)
	if cloned.DecisionModelID == nil || *cloned.DecisionModelID != "m-dec-1" {
		t.Fatalf("expected cloned DecisionModelID=m-dec-1, got %v", cloned.DecisionModelID)
	}
	*cloned.DecisionModelID = "mutated"
	if *src.DecisionModelID != "m-dec-1" {
		t.Fatalf("CloneSystemSettingsDTO must deep-copy DecisionModelID")
	}
}

func TestHeadlessV57_AdminModelsThreeSlotsSparsePatchDeleteWarningAndDirtyRef(t *testing.T) {
	var (
		mu        sync.Mutex
		patchReqs []protocol.UpdateSystemSettingsRequest
		curDec    = ""
		curExt    = "m-ext"
		curCmp    = ""
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings":
			var req protocol.UpdateSystemSettingsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			patchReqs = append(patchReqs, req)
			if req.DecisionModelID != nil {
				curDec = strings.TrimSpace(*req.DecisionModelID)
			}
			if req.ExtractModelID != nil {
				curExt = strings.TrimSpace(*req.ExtractModelID)
			}
			if req.ContextCompactModelID != nil {
				curCmp = strings.TrimSpace(*req.ContextCompactModelID)
			}
			d, e, c := curDec, curExt, curCmp
			mu.Unlock()
			respDTO := protocol.SystemSettingsDTO{
				MemoryBudget: protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
			}
			if d != "" {
				respDTO.DecisionModelID = &d
			}
			if e != "" {
				respDTO.ExtractModelID = &e
			}
			if c != "" {
				respDTO.ContextCompactModelID = &c
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(respDTO))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings":
			mu.Lock()
			d, e, c := curDec, curExt, curCmp
			mu.Unlock()
			respDTO := protocol.SystemSettingsDTO{
				MemoryBudget: protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
			}
			if d != "" {
				respDTO.DecisionModelID = &d
			}
			if e != "" {
				respDTO.ExtractModelID = &e
			}
			if c != "" {
				respDTO.ContextCompactModelID = &c
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(respDTO))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v57_decision_slot.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v57-test", secrets, srv.Client())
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
				ID:                "m-dec",
				Provider:          protocol.ProviderOpenAICompat,
				ProviderModelID:   "gpt-6-luna-decision",
				DisplayName:       "GPT-6 Luna Decision",
				ContextWindow:     128000,
				MaxOutputTokens:   4096,
				PriceInputMicros:  50_000,
				PriceOutputMicros: 100_000,
				IsEnabled:         false,
			},
			HasAPIKey:    true,
			APIKeyMasked: "sk-****2222",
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
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		DefaultChatModelID: strPtr("m-main"),
		ExtractModelID:     strPtr("m-ext"),
		MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 960)
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))
	tt.SetDark(false)

	// 1. Verify normal user view has ZERO technical leakage (AC-10)
	sh.ActiveRoute.Set(RouteChat)
	tt.Frame()
	for _, forbidden := range []string{"决策模型", "辅助模型", "上下文压缩"} {
		if tt.HasText(forbidden) {
			t.Fatalf("user chat view must NOT expose %q", forbidden)
		}
	}

	// 2. Admin Models tab: verify V5.8 Group 2 clean 2 slots + subtitles
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Advance(250 * time.Millisecond)

	if tt.HasText("后台任务模型") {
		t.Fatalf("Group 2 must be renamed from 后台任务模型 to 辅助模型")
	}
	if tt.HasText("未单独指定（借用记忆提取模型 / 未配则跳过）") {
		t.Fatalf("V5.8 Group 2 must NOT render retired 决策模型 dropdown empty label")
	}
	for _, want := range []string{
		"辅助模型",
		"记忆提取",
		"GPT-4o mini · OpenAI 兼容",
		"上下文压缩",
		"未单独指定",
		"决策模型",
		"未配置",
		"配置…",
	} {
		if !tt.HasText(want) {
			t.Fatalf("Admin Models missing V2.18 text %q, texts=%v", want, tt.Texts())
		}
	}
	if tt.HasText("启用独立决策模型") {
		t.Fatalf("V2.18 unconfigured decision model must collapse to summary card without inline switch")
	}
	if tt.HasText("已停用") || tt.HasText("指向的模型已不存在或不可用") {
		t.Fatalf("inactive backup chat model must NOT trigger disabled/invalid warning, texts=%v", tt.Texts())
	}

	// Optional Light theme screenshot export
	shotsDir := os.Getenv("FAIRY_V212_SHOTS_DIR")
	saveVisualShotIfRequested(t, shotsDir, "01-admin-models-2slots-light.png", tt.Image())

	// 3. Select inactive backup model for Context Compact slot -> verifies sparse PATCH
	if err := tt.Click("上下文压缩"); err != nil {
		t.Fatalf("open 上下文压缩 select: %v", err)
	}
	if err := tt.Click("GPT-6 Luna Decision · OpenAI 兼容"); err != nil {
		t.Fatalf("pick GPT-6 Luna Decision: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	synced := false
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		n := len(patchReqs)
		mu.Unlock()
		cfg := app.AdminSettings.Peek()
		if n >= 1 &&
			tt.HasText("已保存") &&
			cfg != nil && cfg.ContextCompactModelID != nil && *cfg.ContextCompactModelID == "m-dec" {
			synced = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !synced {
		t.Fatalf("timed out waiting for RunOnUI to persist AdminSettings(compact=m-dec) and 已保存")
	}
	mu.Lock()
	if len(patchReqs) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 sparse PATCH after changing compact slot, got %d", len(patchReqs))
	}
	p0 := patchReqs[0]
	mu.Unlock()
	if p0.ContextCompactModelID == nil || *p0.ContextCompactModelID != "m-dec" || p0.ExtractModelID != nil || p0.DecisionModelID != nil {
		t.Fatalf("expected sparse PATCH with ONLY ContextCompactModelID=m-dec, got %+v", p0)
	}

	// 4. Delete confirmation dialog for single-slot & 2-slot references (AC-11 + V6.1 C-02 single-button guard)
	if err := tt.Click("删除 GPT-6 Luna Decision"); err != nil {
		t.Fatalf("click delete on m-dec: %v", err)
	}
	tt.Frame()
	wantSingleDel := "该模型正被「辅助模型」中的上下文压缩引用，请先切换或清空对应槽位后再删除。"
	if !tt.HasText(wantSingleDel) || !tt.HasText("知道了") {
		t.Fatalf("expected single-slot delete warning %q with 知道了, texts=%v", wantSingleDel, tt.Texts())
	}
	if err := tt.Click("知道了"); err != nil {
		t.Fatalf("close single-slot guard modal: %v", err)
	}
	tt.Frame()

	// Bind m-dec to BOTH 记忆提取模型 and 上下文压缩模型 (plus residual legacy DecisionModelID which must be ignored)
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		DefaultChatModelID:    strPtr("m-main"),
		DecisionModelID:       strPtr("m-dec"),
		ExtractModelID:        strPtr("m-dec"),
		ContextCompactModelID: strPtr("m-dec"),
		MemoryBudget:          protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	})
	tt.Frame()
	if err := tt.Click("删除 GPT-6 Luna Decision"); err != nil {
		t.Fatalf("click delete on m-dec (2-slot): %v", err)
	}
	tt.Frame()
	wantMultiDel := "该模型正被「辅助模型」中的记忆提取、上下文压缩引用，请先切换或清空对应槽位后再删除。"
	if !tt.HasText(wantMultiDel) || !tt.HasText("知道了") {
		t.Fatalf("expected 2-slot delete warning %q with 知道了, texts=%v", wantMultiDel, tt.Texts())
	}
	if err := tt.Click("知道了"); err != nil {
		t.Fatalf("close 2-slot guard modal: %v", err)
	}
	tt.Frame()

	// 5. Dirty reference state in Dark mode: shows 已移除模型 + amber inline notice for 记忆提取模型
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		DefaultChatModelID: strPtr("m-main"),
		ExtractModelID:     strPtr("deleted-extract-uuid-404"),
		MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	})
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)
	tt.Advance(250 * time.Millisecond)

	wantAmber := "当前「记忆提取」指向的模型已不存在或不可用，运行时已自动安全降级；请重新选择有效模型或切回默认。"
	if !tt.HasText("已移除模型") || !tt.HasText(wantAmber) {
		t.Fatalf("expected 已移除模型 and amber notice %q, texts=%v", wantAmber, tt.Texts())
	}
	if tt.HasText("deleted-extract-uuid-404") {
		t.Fatalf("must NEVER leak raw UUID in UI")
	}
	saveVisualShotIfRequested(t, shotsDir, "02-admin-models-2slots-dark-invalid.png", tt.Image())

	// Clearing dirty ref removes amber notice immediately
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		DefaultChatModelID: strPtr("m-main"),
		ExtractModelID:     strPtr("m-ext"),
		MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	})
	for i := 0; i < 6; i++ {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if tt.HasText(wantAmber) {
		t.Fatalf("amber notice must disappear once dirty reference is resolved")
	}
	if tt.HasText("保存失败") {
		t.Fatalf("passive AdminSettings updates must NOT trigger save failure notice, texts=%v", tt.Texts())
	}
	mu.Lock()
	totalPatches := len(patchReqs)
	mu.Unlock()
	if totalPatches != 1 {
		t.Fatalf("expected strictly 1 PATCH across entire flow (only Step 3 user click), got %d", totalPatches)
	}

	// Reactive hygiene check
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

func TestHeadlessV57_PendingAdminModelsDoesNotFlashDirtyRef(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v57_pending_admin_models.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v57-pending", secrets, srv.Client())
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
	// User-facing Models contains ONLY the single enabled main model; AdminModels has NOT loaded yet.
	app.Models.Set([]protocol.ModelDTO{
		{
			ID:              "m-main",
			Provider:        protocol.ProviderAnthropic,
			ProviderModelID: "claude-sonnet-4",
			DisplayName:     "Claude Sonnet 4",
			IsEnabled:       true,
			IsDefault:       true,
		},
	})
	// AdminSettings references an inactive backup model (m-ext) not present in user-facing Models.
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{
		DefaultChatModelID: strPtr("m-main"),
		ExtractModelID:     strPtr("m-ext"),
		MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 900)
	uiCtx.SetTheme(buildMacLightTheme(ui.Preferences{}))

	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()

	// Must NOT flash "已移除模型" or amber dirty-ref banner before AdminModels loads!
	if tt.HasText("已移除模型") || tt.HasText("指向的模型已不存在或不可用") {
		t.Fatalf("pending AdminModels must NOT flash dirty-ref warning for inactive backup model, texts=%v", tt.Texts())
	}

	// Once AdminModels loads containing the inactive backup model, it renders cleanly with zero warning.
	app.AdminModels.Set([]protocol.AdminModelDTO{
		{
			ModelDTO: protocol.ModelDTO{
				ID:              "m-main",
				Provider:        protocol.ProviderAnthropic,
				ProviderModelID: "claude-sonnet-4",
				DisplayName:     "Claude Sonnet 4",
				IsEnabled:       true,
				IsDefault:       true,
			},
		},
		{
			ModelDTO: protocol.ModelDTO{
				ID:              "m-ext",
				Provider:        protocol.ProviderOpenAICompat,
				ProviderModelID: "gpt-4o-mini",
				DisplayName:     "GPT-4o mini",
				IsEnabled:       false,
			},
		},
	})
	tt.Frame()

	if !tt.HasText("GPT-4o mini · OpenAI 兼容") {
		t.Fatalf("expected loaded inactive backup model name, texts=%v", tt.Texts())
	}
	if tt.HasText("已移除模型") || tt.HasText("指向的模型已不存在或不可用") {
		t.Fatalf("valid inactive backup model must NOT trigger dirty-ref warning, texts=%v", tt.Texts())
	}
}

func TestHeadlessV57_PassiveHydrationEmitsZeroPatchRequests(t *testing.T) {
	var (
		mu        sync.Mutex
		patchReqs []protocol.UpdateSystemSettingsRequest
	)

	hydratedDTO := protocol.SystemSettingsDTO{
		DefaultChatModelID:    strPtr("m-main"),
		ExtractModelID:        strPtr("deleted-uuid-404"),
		ContextCompactModelID: strPtr("m-cmp"),
		MemoryBudget:          protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/settings":
			var req protocol.UpdateSystemSettingsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			patchReqs = append(patchReqs, req)
			mu.Unlock()
			isDirty := (req.DecisionModelID != nil && strings.TrimSpace(*req.DecisionModelID) == "deleted-uuid-404") ||
				(req.ExtractModelID != nil && strings.TrimSpace(*req.ExtractModelID) == "deleted-uuid-404") ||
				(req.ContextCompactModelID != nil && strings.TrimSpace(*req.ContextCompactModelID) == "deleted-uuid-404")
			if isDirty {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(protocol.Fail(protocol.ErrNotFound, "decision_model_id references nonexistent model", nil))
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(hydratedDTO))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings":
			_ = json.NewEncoder(w).Encode(protocol.OK(hydratedDTO))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v57_passive_hydration.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(srv.URL, "dev-v57-hydration", secrets, srv.Client())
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
	app.AdminModels.Set([]protocol.AdminModelDTO{
		{
			ModelDTO: protocol.ModelDTO{
				ID:              "m-main",
				Provider:        protocol.ProviderAnthropic,
				ProviderModelID: "claude-sonnet-4",
				DisplayName:     "Claude Sonnet 4",
				IsEnabled:       true,
				IsDefault:       true,
			},
		},
		{
			ModelDTO: protocol.ModelDTO{
				ID:              "m-ext",
				Provider:        protocol.ProviderOpenAICompat,
				ProviderModelID: "gpt-4o-mini",
				DisplayName:     "GPT-4o mini",
				IsEnabled:       false,
			},
		},
		{
			ModelDTO: protocol.ModelDTO{
				ID:              "m-cmp",
				Provider:        protocol.ProviderOpenAICompat,
				ProviderModelID: "gpt-4.1-mini",
				DisplayName:     "GPT-4.1 mini",
				IsEnabled:       false,
			},
		},
	})

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 960)
	uiCtx.SetTheme(buildMacDarkTheme(ui.Preferences{}))
	tt.SetDark(true)

	// Open Admin Models tab before AdminSettings arrives (zero user clicks).
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabModels)
	tt.Frame()

	// Asynchronously hydrate AdminSettings with a dirty DecisionModelID plus valid Extract/Compact slots.
	go func() {
		time.Sleep(15 * time.Millisecond)
		app.RunOnUI(func() {
			cp := model.CloneSystemSettingsDTO(hydratedDTO)
			app.AdminSettings.Set(&cp)
		})
	}()

	wantAmber := "当前「记忆提取」指向的模型已不存在或不可用，运行时已自动安全降级；请重新选择有效模型或切回默认。"
	deadline := time.Now().Add(2 * time.Second)
	hydrated := false
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("已移除模型") && tt.HasText(wantAmber) {
			hydrated = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !hydrated {
		t.Fatalf("timed out waiting for passive AdminSettings hydration to render dirty-ref UI, texts=%v", tt.Texts())
	}

	// Pump extra frames and wait briefly to ensure no deferred/async PATCH fires.
	for i := 0; i < 8; i++ {
		tt.Frame()
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	gotPatches := len(patchReqs)
	mu.Unlock()
	if gotPatches != 0 {
		t.Fatalf("passive AdminSettings hydration must emit 0 PATCH requests, got %d: %+v", gotPatches, patchReqs)
	}
	if tt.HasText("保存失败") {
		t.Fatalf("passive hydration must NOT render 保存失败 banner, texts=%v", tt.Texts())
	}
	if !tt.HasText("已移除模型") || !tt.HasText(wantAmber) {
		t.Fatalf("expected 已移除模型 and amber banner %q, texts=%v", wantAmber, tt.Texts())
	}
	if !tt.HasText("GPT-4.1 mini · OpenAI 兼容") {
		t.Fatalf("expected hydrated compact slot label, texts=%v", tt.Texts())
	}
	if tt.HasText("deleted-uuid-404") {
		t.Fatalf("must NEVER leak raw UUID in UI")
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
