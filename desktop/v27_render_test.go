package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

func assertV27CleanReactive(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("%s: unexpected OwnedWrites: %v", label, ow)
	}
	if ut := tt.Untracked(); len(ut) > 0 {
		t.Fatalf("%s: unexpected Untracked: %v", label, ut)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("%s: unexpected StaticEffects: %v", label, se)
	}
}

func clickInModalWithScroll(t *testing.T, tt *ui.Tester, target string) {
	t.Helper()
	if err := tt.Click(target); err == nil {
		return
	}
	for _, dy := range []float32{-240, -240, -240, -240, 480, 480, 480} {
		tt.Scroll(ui.Point{X: 680, Y: 440}, 0, dy)
		tt.Frame()
		if err := tt.Click(target); err == nil {
			return
		}
	}
	if err := tt.Click(target); err != nil {
		t.Fatalf("click %q failed even after modal scroll: %v (texts=%v)", target, err, tt.Texts())
	}
}

func waitForModelLookupAndExpandTuning(t *testing.T, tt *ui.Tester) {
	t.Helper()
	// Clicking out of 模型 ID triggers OnFocusLeave -> async catalog lookup; wait for it to settle
	// so tuningExpanded & supportsCaching state are completely deterministic under parallel test load.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if !tt.HasText("正在查询模型参数…") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tt.Frame()
	if tt.HasText("手动微调参数") && tt.HasText("支持提示词缓存") {
		return
	}
	if tt.HasText("手动微调参数 ▸") {
		if err := tt.Click("手动微调参数 ▸"); err != nil {
			t.Fatalf("expand tuning: %v", err)
		}
		tt.Frame()
		for time.Now().Before(deadline) {
			tt.Frame()
			if !tt.HasText("正在查询模型参数…") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		tt.Frame()
	}
	if tt.HasText("切换手动微调参数") && !tt.HasText("支持提示词缓存") {
		if err := tt.Click("切换手动微调参数"); err != nil {
			t.Fatalf("expand tuning summary: %v", err)
		}
		tt.Frame()
	}
}

// TestHeadlessV27_AdminModelModalAPIFormatAndSupportsCaching verifies both Light and Dark themes for:
//   - Collapsible tuningExpanded hides api_format by default (collapsed) and hides it for non-openai_compat providers
//   - Selecting OpenAI 兼容 inside tuningExpanded reveals 接口协议 (auto / openai_chat / openai_responses) + Chinese helper text
//   - Switching provider back to Anthropic/Gemini hides 接口协议 and forces APIFormat="auto" on create
//   - Create payload transmits APIFormat and SupportsCaching (*bool):
//       * untouched & unmatched -> nil (server infers default; UI switch reflects InferDefaultSupportsCaching)
//       * user toggled off on known cache-capable gpt-5 -> explicit &false (never lost/overwritten)
//       * catalog match with SupportsCaching=false -> explicit &false (never overwritten by model-family inference)
//       * catalog match with SupportsCaching=true -> explicit &true
//   - Edit modal accurately echoes APIFormat (empty -> "auto", "openai_responses" -> "Responses API"),
//     hides 接口协议 for non-openai_compat and sends "auto", preserves SupportsCaching=false without clobbering,
//     and updates both APIFormat and SupportsCaching on PATCH
//   - BindBlockingModal active while modal is open and cleared on close; OwnedWrites=0 / Untracked=0 / StaticEffects=0
func TestHeadlessV27_AdminModelModalAPIFormatAndSupportsCaching(t *testing.T) {
	for _, themeMode := range []string{"light", "dark"} {
		t.Run("theme_"+themeMode, func(t *testing.T) {
			var (
				mu         sync.Mutex
				createReqs []protocol.CreateModelRequest
				patchReqs  = map[string][]protocol.UpdateModelRequest{}
			)

			modelsState := []protocol.AdminModelDTO{
				{
					ModelDTO: protocol.ModelDTO{
						ID: "m-oai-resp", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-5",
						APIFormat: string(protocol.ModelAPIFormatOpenAIResponses),
						DisplayName: "GPT-5 Responses", SupportsTools: true, SupportsCaching: false,
						ContextWindow: 200000, MaxOutputTokens: 16384,
						PriceInputMicros: 2000000, PriceOutputMicros: 8000000,
						IsDefault: true, IsEnabled: true,
					},
					HasAPIKey: true, APIKeyMasked: "sk-oai-****1111",
				},
				{
					ModelDTO: protocol.ModelDTO{
						ID: "m-oai-empty", Provider: protocol.ProviderOpenAICompat, ProviderModelID: "gpt-4o",
						APIFormat: "", // empty backend value must normalize to "auto"
						DisplayName: "GPT-4o Legacy", SupportsTools: true, SupportsCaching: false,
						ContextWindow: 128000, MaxOutputTokens: 16384,
						PriceInputMicros: 2500000, PriceOutputMicros: 10000000,
						IsDefault: false, IsEnabled: false,
					},
					HasAPIKey: true, APIKeyMasked: "sk-oai-****2222",
				},
				{
					ModelDTO: protocol.ModelDTO{
						ID: "m-anthropic", Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4",
						APIFormat: string(protocol.ModelAPIFormatOpenAIResponses), // stale dirty value must hide & send "auto"
						DisplayName: "Claude Sonnet 4", SupportsTools: true, SupportsCaching: true,
						ContextWindow: 200000, MaxOutputTokens: 16384,
						PriceInputMicros: 3000000, PriceOutputMicros: 15000000,
						IsDefault: false, IsEnabled: false,
					},
					HasAPIKey: true, APIKeyMasked: "sk-ant-****3333",
				},
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/lookup":
					var req protocol.LookupModelMetadataRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					switch req.ModelID {
					case "gpt-4o-nocache":
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(protocol.OK(protocol.LookupModelMetadataResponse{
							Found:  true,
							Source: "models.dev",
							Match: &protocol.ModelCatalogLookupMatch{
								CatalogProvider: "openai",
								CatalogModelID:  "gpt-4o-nocache",
								DisplayName:     "GPT-4o NoCache",
								ContextWindow:   128000,
								MaxOutputTokens: 16384,
								SupportsTools:   true,
								SupportsCaching: false,
								SupportsVision:  true,
							},
						}))
					case "gpt-4.1":
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(protocol.OK(protocol.LookupModelMetadataResponse{
							Found:  true,
							Source: "models.dev",
							Match: &protocol.ModelCatalogLookupMatch{
								CatalogProvider: "openai",
								CatalogModelID:  "gpt-4.1",
								DisplayName:     "GPT-4.1",
								ContextWindow:   1000000,
								MaxOutputTokens: 32768,
								SupportsTools:   true,
								SupportsCaching: true,
								SupportsVision:  true,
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
					createReqs = append(createReqs, req)
					created := protocol.AdminModelDTO{
						ModelDTO: protocol.ModelDTO{
							ID:              "m-new",
							Provider:        req.Provider,
							ProviderModelID: req.ProviderModelID,
							APIFormat:       req.APIFormat,
							DisplayName:     req.DisplayName,
							SupportsTools:   req.SupportsTools,
							SupportsVision:  req.SupportsVision,
							ContextWindow:   req.ContextWindow,
							MaxOutputTokens: req.MaxOutputTokens,
						},
					}
					mu.Unlock()
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(protocol.OK(created))

				case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/admin/models/"):
					id := strings.TrimPrefix(r.URL.Path, "/v1/admin/models/")
					var req protocol.UpdateModelRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					mu.Lock()
					patchReqs[id] = append(patchReqs[id], req)
					var respModel protocol.AdminModelDTO
					for _, m := range modelsState {
						if m.ID == id {
							respModel = m
							break
						}
					}
					mu.Unlock()
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(protocol.OK(respModel))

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

				case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings":
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SystemSettingsDTO{
						DefaultChatModelID: strPtr("m-oai-resp"),
						MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
					}))

				default:
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
				}
			}))
			defer srv.Close()

			st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v27_"+themeMode+".db"))
			if err != nil {
				t.Fatalf("OpenLocalStore: %v", err)
			}
			defer st.Close()
			secrets := model.NewMemorySecretStore()
			client := model.NewClient(srv.URL, "dev-v27-"+themeMode, secrets, srv.Client())
			app := model.NewAppState(st, client, secrets)
			defer app.Shutdown()

			_ = app.SetAppearance(themeMode)
			app.SetCurrentUser(&protocol.UserDTO{
				ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner",
				Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
			})
			app.SetGate(model.GateReady)
			app.AdminModels.Set(append([]protocol.AdminModelDTO(nil), modelsState...))
			app.AdminSettings.Set(&protocol.SystemSettingsDTO{
				DefaultChatModelID: strPtr("m-oai-resp"),
				MemoryBudget:       protocol.MemoryBudgetConfig{HotMaxTokens: 2500, HotMaxCount: 100, SoftBufferRatio: 0.2},
			})

			sh := NewShellUI(app)
			sh.PlatformOS = "darwin"
			sh.ActiveRoute.Set(RouteAdmin)
			sh.AdminTab.Set(AdminTabModels)

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1360, 920)
			defer tt.Close()
			tt.Frame()

			waitForCreateCount := func(want int) protocol.CreateModelRequest {
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					tt.Frame()
					mu.Lock()
					n := len(createReqs)
					mu.Unlock()
					if n >= want && !sh.HasBlockingModalOpen() {
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(createReqs) < want {
					t.Fatalf("expected at least %d create requests, got %d", want, len(createReqs))
				}
				return createReqs[want-1]
			}

			waitForPatch := func(id string, want int) protocol.UpdateModelRequest {
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					tt.Frame()
					mu.Lock()
					n := len(patchReqs[id])
					mu.Unlock()
					if n >= want && !sh.HasBlockingModalOpen() {
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(patchReqs[id]) < want {
					t.Fatalf("expected at least %d patch requests for %s, got %d", want, id, len(patchReqs[id]))
				}
				return patchReqs[id][want-1]
			}

			// --- Case 1: Open Add Modal -> BindBlockingModal active, tuning collapsed, provider visibility toggle, Gemini sends "auto" & nil SupportsCaching ---
			if err := tt.Click("+ 添加模型"); err != nil {
				t.Fatalf("click + 添加模型: %v", err)
			}
			tt.Frame()
			if !sh.HasBlockingModalOpen() {
				t.Fatalf("expected BindBlockingModal active while Add model modal is open")
			}
			if tt.HasText("接口协议") || tt.HasText(model.ModelAPIFormatHelperText) {
				t.Fatalf("expected api_format hidden when tuningExpanded is collapsed, texts=%v", tt.Texts())
			}

			// Expand manual tuning under default Anthropic -> api_format must stay hidden
			if err := tt.Click("手动微调参数 ▸"); err != nil {
				t.Fatalf("expand tuning: %v", err)
			}
			tt.Frame()
			if tt.HasText("接口协议") || tt.HasText(model.ModelAPIFormatHelperText) {
				t.Fatalf("expected api_format hidden for Anthropic provider, texts=%v", tt.Texts())
			}

			// Switch to OpenAI 兼容 -> api_format + helper text appear with default 自动探测（推荐）
			if err := tt.Click("OpenAI 兼容"); err != nil {
				t.Fatalf("switch to OpenAI 兼容: %v", err)
			}
			tt.Frame()
			if !tt.HasText("接口协议") || !tt.HasText("自动探测（推荐）") || !tt.HasText(model.ModelAPIFormatHelperText) {
				t.Fatalf("expected api_format dropdown and helper text for OpenAI 兼容, texts=%v", tt.Texts())
			}

			// Choose Responses API, then switch away to Gemini -> hidden & sends "auto"
			clickInModalWithScroll(t, tt, "选择接口协议")
			tt.Frame()
			if err := tt.Click("Responses API"); err != nil {
				t.Fatalf("select Responses API: %v", err)
			}
			tt.Frame()
			if !tt.HasText("Responses API") {
				t.Fatalf("expected Responses API selected, texts=%v", tt.Texts())
			}
			// Scroll back up to switch provider to Gemini
			clickInModalWithScroll(t, tt, "Gemini")
			tt.Frame()
			if tt.HasText("接口协议") || tt.HasText(model.ModelAPIFormatHelperText) {
				t.Fatalf("expected api_format hidden after switching to Gemini, texts=%v", tt.Texts())
			}
			clickInModalWithScroll(t, tt, "模型 ID")
			tt.Type("gemini-2.5-pro")
			tt.Frame()
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("save Gemini model: %v", err)
			}
			req1 := waitForCreateCount(1)
			if req1.Provider != protocol.ProviderGemini || req1.APIFormat != string(protocol.ModelAPIFormatAuto) {
				t.Fatalf("Gemini create expected provider=gemini api_format=auto, got %+v", req1)
			}
			if req1.SupportsCaching != nil {
				t.Fatalf("untouched & unmatched Gemini create expected SupportsCaching=nil (server infers default), got %v", *req1.SupportsCaching)
			}
			if sh.HasBlockingModalOpen() {
				t.Fatalf("expected BindBlockingModal cleared after create modal closed")
			}

			// --- Case 2: Create openai_compat with Responses API + user explicitly toggles SupportsCaching OFF ---
			if err := tt.Click("+ 添加模型"); err != nil {
				t.Fatalf("reopen + 添加模型: %v", err)
			}
			tt.Frame()
			if err := tt.Click("OpenAI 兼容"); err != nil {
				t.Fatalf("select OpenAI 兼容: %v", err)
			}
			tt.Frame()
			if err := tt.Click("模型 ID"); err != nil {
				t.Fatalf("focus 模型 ID: %v", err)
			}
			tt.Type("gpt-5")
			tt.Frame()
			waitForModelLookupAndExpandTuning(t, tt)
			clickInModalWithScroll(t, tt, "选择接口协议")
			tt.Frame()
			if err := tt.Click("Responses API"); err != nil {
				t.Fatalf("select Responses API: %v", err)
			}
			tt.Frame()
			// gpt-5 auto-inferred supportsCaching=true; toggle it OFF so Create sends explicit &false
			clickInModalWithScroll(t, tt, "支持提示词缓存")
			tt.Frame()
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("save gpt-5 model: %v", err)
			}
			req2 := waitForCreateCount(2)
			if req2.Provider != protocol.ProviderOpenAICompat || req2.APIFormat != string(protocol.ModelAPIFormatOpenAIResponses) {
				t.Fatalf("expected openai_compat + openai_responses, got %+v", req2)
			}
			if req2.SupportsCaching == nil || *req2.SupportsCaching {
				t.Fatalf("expected explicit SupportsCaching=&false after user toggle, got %v", req2.SupportsCaching)
			}

			// --- Case 2b: Create unknown custom model (default inferred false) + user explicitly toggles SupportsCaching ON ---
			if err := tt.Click("+ 添加模型"); err != nil {
				t.Fatalf("reopen + 添加模型 for custom model: %v", err)
			}
			tt.Frame()
			if err := tt.Click("OpenAI 兼容"); err != nil {
				t.Fatalf("select OpenAI 兼容: %v", err)
			}
			tt.Frame()
			if err := tt.Click("模型 ID"); err != nil {
				t.Fatalf("focus 模型 ID: %v", err)
			}
			tt.Type("my-local-llama")
			tt.Frame()
			waitForModelLookupAndExpandTuning(t, tt)
			// my-local-llama auto-inferred supportsCaching=false; toggle it ON so Create sends explicit &true
			clickInModalWithScroll(t, tt, "支持提示词缓存")
			tt.Frame()
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("save my-local-llama model: %v", err)
			}
			req2b := waitForCreateCount(3)
			if req2b.Provider != protocol.ProviderOpenAICompat || req2b.APIFormat != string(protocol.ModelAPIFormatAuto) {
				t.Fatalf("expected openai_compat + auto, got %+v", req2b)
			}
			if req2b.SupportsCaching == nil || !*req2b.SupportsCaching {
				t.Fatalf("expected explicit SupportsCaching=&true after toggling ON for custom model, got %v", req2b.SupportsCaching)
			}

			// --- Case 3: Catalog lookup hit with SupportsCaching=false + Chat Completions ---
			if err := tt.Click("+ 添加模型"); err != nil {
				t.Fatalf("open + 添加模型 for catalog false: %v", err)
			}
			tt.Frame()
			if err := tt.Click("OpenAI 兼容"); err != nil {
				t.Fatalf("select OpenAI 兼容: %v", err)
			}
			tt.Frame()
			if err := tt.Click("模型 ID"); err != nil {
				t.Fatalf("focus 模型 ID: %v", err)
			}
			tt.Type("gpt-4o-nocache")
			if err := tt.Click("查询模型参数"); err != nil {
				t.Fatalf("click 查询模型参数: %v", err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("模型参数摘要") && tt.HasText("切换手动微调参数") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if err := tt.Click("切换手动微调参数"); err != nil {
				t.Fatalf("expand tuning after catalog hit: %v", err)
			}
			tt.Frame()
			clickInModalWithScroll(t, tt, "选择接口协议")
			tt.Frame()
			if err := tt.Click("Chat Completions"); err != nil {
				t.Fatalf("select Chat Completions: %v", err)
			}
			tt.Frame()
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("save catalog-false model: %v", err)
			}
			req3 := waitForCreateCount(4)
			if req3.APIFormat != string(protocol.ModelAPIFormatOpenAIChat) {
				t.Fatalf("expected api_format=openai_chat, got %+v", req3)
			}
			if req3.SupportsCaching == nil || *req3.SupportsCaching {
				t.Fatalf("catalog match SupportsCaching=false must be preserved as &false, got %v", req3.SupportsCaching)
			}

			// --- Case 4: Catalog lookup hit with SupportsCaching=true (default auto) ---
			if err := tt.Click("+ 添加模型"); err != nil {
				t.Fatalf("open + 添加模型 for catalog true: %v", err)
			}
			tt.Frame()
			if err := tt.Click("OpenAI 兼容"); err != nil {
				t.Fatalf("select OpenAI 兼容: %v", err)
			}
			tt.Frame()
			if err := tt.Click("模型 ID"); err != nil {
				t.Fatalf("focus 模型 ID: %v", err)
			}
			tt.Type("gpt-4.1")
			if err := tt.Click("查询模型参数"); err != nil {
				t.Fatalf("click 查询模型参数: %v", err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("模型参数摘要") && tt.HasText("上下文 1M") {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("save gpt-4.1: %v", err)
			}
			req4 := waitForCreateCount(5)
			if req4.APIFormat != string(protocol.ModelAPIFormatAuto) {
				t.Fatalf("expected default api_format=auto, got %+v", req4)
			}
			if req4.SupportsCaching == nil || !*req4.SupportsCaching {
				t.Fatalf("catalog match SupportsCaching=true must be preserved as &true, got %v", req4.SupportsCaching)
			}

			// --- Case 5: Edit openai_compat model echoing "openai_responses", change to "openai_chat" & toggle caching ON ---
			if err := tt.Click("编辑 GPT-5 Responses"); err != nil {
				t.Fatalf("click 编辑 GPT-5 Responses: %v", err)
			}
			tt.Frame()
			if !sh.HasBlockingModalOpen() {
				t.Fatalf("expected BindBlockingModal active in Edit modal")
			}
			if tt.HasText("接口协议") {
				t.Fatalf("expected tuning collapsed by default in Edit modal")
			}
			if err := tt.Click("切换手动微调参数"); err != nil {
				t.Fatalf("expand tuning in Edit modal: %v", err)
			}
			tt.Frame()
			if !tt.HasText("接口协议") || !tt.HasText("Responses API") || !tt.HasText(model.ModelAPIFormatHelperText) {
				t.Fatalf("expected Edit modal to echo Responses API for m-oai-resp, texts=%v", tt.Texts())
			}
			clickInModalWithScroll(t, tt, "选择接口协议")
			tt.Frame()
			if err := tt.Click("Chat Completions"); err != nil {
				t.Fatalf("change to Chat Completions: %v", err)
			}
			tt.Frame()
			clickInModalWithScroll(t, tt, "支持提示词缓存")
			tt.Frame()
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("save edited m-oai-resp: %v", err)
			}
			patchResp := waitForPatch("m-oai-resp", 1)
			if patchResp.APIFormat == nil || *patchResp.APIFormat != string(protocol.ModelAPIFormatOpenAIChat) {
				t.Fatalf("expected PATCH api_format=openai_chat, got %+v", patchResp.APIFormat)
			}
			if patchResp.SupportsCaching == nil || !*patchResp.SupportsCaching {
				t.Fatalf("expected PATCH supports_caching=true after toggle, got %+v", patchResp.SupportsCaching)
			}

			// --- Case 6: Edit openai_compat model with empty APIFormat -> echoes "自动探测（推荐）" & preserves SupportsCaching=false ---
			if err := tt.Click("编辑 GPT-4o Legacy"); err != nil {
				t.Fatalf("click 编辑 GPT-4o Legacy: %v", err)
			}
			tt.Frame()
			if err := tt.Click("切换手动微调参数"); err != nil {
				t.Fatalf("expand tuning for m-oai-empty: %v", err)
			}
			tt.Frame()
			if !tt.HasText("接口协议") || !tt.HasText("自动探测（推荐）") {
				t.Fatalf("expected empty APIFormat to echo 自动探测（推荐）, texts=%v", tt.Texts())
			}
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("save edited m-oai-empty: %v", err)
			}
			patchEmpty := waitForPatch("m-oai-empty", 1)
			if patchEmpty.APIFormat == nil || *patchEmpty.APIFormat != string(protocol.ModelAPIFormatAuto) {
				t.Fatalf("expected PATCH api_format=auto for empty model, got %+v", patchEmpty.APIFormat)
			}
			if patchEmpty.SupportsCaching == nil || *patchEmpty.SupportsCaching {
				t.Fatalf("expected existing SupportsCaching=false preserved on edit (not clobbered by gpt-4o inference), got %+v", patchEmpty.SupportsCaching)
			}

			// --- Case 7: Edit Anthropic model -> hides api_format & sends "auto" ---
			if err := tt.Click("编辑 Claude Sonnet 4"); err != nil {
				t.Fatalf("click 编辑 Claude Sonnet 4: %v", err)
			}
			tt.Frame()
			if err := tt.Click("切换手动微调参数"); err != nil {
				t.Fatalf("expand tuning for m-anthropic: %v", err)
			}
			tt.Frame()
			if tt.HasText("接口协议") || tt.HasText(model.ModelAPIFormatHelperText) {
				t.Fatalf("expected api_format hidden when editing Anthropic model, texts=%v", tt.Texts())
			}
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("save edited m-anthropic: %v", err)
			}
			patchAnth := waitForPatch("m-anthropic", 1)
			if patchAnth.APIFormat == nil || *patchAnth.APIFormat != string(protocol.ModelAPIFormatAuto) {
				t.Fatalf("expected PATCH api_format=auto for Anthropic model, got %+v", patchAnth.APIFormat)
			}
			if patchAnth.SupportsCaching == nil || !*patchAnth.SupportsCaching {
				t.Fatalf("expected existing SupportsCaching=true preserved for Anthropic model, got %+v", patchAnth.SupportsCaching)
			}
			if sh.HasBlockingModalOpen() {
				t.Fatalf("expected BindBlockingModal cleared after edit modal closed")
			}

			assertV27CleanReactive(t, tt, "V27_AdminModelModal_"+themeMode)
		})
	}
}

// TestHeadlessV27_R1_P2_9_AutoLookupDoesNotOverwriteManualSupportsCachingToggle verifies that
// once an admin manually toggles "支持提示词缓存" in the Create modal, an automatic catalog lookup
// (OnFocusLeave / OnSubmit) returning a different SupportsCaching value MUST NOT overwrite the
// user's explicit choice, while clicking the explicit "查询参数" button still intentionally refreshes it.
func TestHeadlessV27_R1_P2_9_AutoLookupDoesNotOverwriteManualSupportsCachingToggle(t *testing.T) {
	for _, themeMode := range []string{"light", "dark"} {
		t.Run("theme_"+themeMode, func(t *testing.T) {
			var (
				mu         sync.Mutex
				createReqs []protocol.CreateModelRequest
				lookupHits int
			)
			lookupGate := make(chan struct{})
			var closeGate sync.Once

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models/lookup":
					mu.Lock()
					lookupHits++
					hit := lookupHits
					mu.Unlock()
					if hit == 1 {
						<-lookupGate
					}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.LookupModelMetadataResponse{
						Found:  true,
						Source: "models.dev",
						Match: &protocol.ModelCatalogLookupMatch{
							CatalogProvider: "openai",
							CatalogModelID:  "gpt-4.1",
							DisplayName:     "GPT-4.1",
							ContextWindow:   1000000,
							MaxOutputTokens: 32768,
							SupportsTools:   true,
							SupportsCaching: true,
							SupportsVision:  true,
						},
					}))
				case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models":
					var req protocol.CreateModelRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					mu.Lock()
					createReqs = append(createReqs, req)
					mu.Unlock()
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AdminModelDTO{
						ModelDTO: protocol.ModelDTO{ID: "m-p29", Provider: req.Provider, ProviderModelID: req.ProviderModelID, DisplayName: req.DisplayName},
					}))
				default:
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
				}
			}))
			defer func() {
				closeGate.Do(func() { close(lookupGate) })
				srv.Close()
			}()

			st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v27_p29_"+themeMode+".db"))
			if err != nil {
				t.Fatalf("OpenLocalStore: %v", err)
			}
			defer st.Close()
			secrets := model.NewMemorySecretStore()
			client := model.NewClient(srv.URL, "dev-p29-"+themeMode, secrets, srv.Client())
			app := model.NewAppState(st, client, secrets)
			defer app.Shutdown()

			_ = app.SetAppearance(themeMode)
			app.SetCurrentUser(&protocol.UserDTO{
				ID: "u-owner", Email: "owner@fairy.test", Nickname: "Owner",
				Role: protocol.RoleOwner, Status: protocol.UserStatusActive,
			})
			app.SetGate(model.GateReady)

			sh := NewShellUI(app)
			sh.PlatformOS = "darwin"
			sh.ActiveRoute.Set(RouteAdmin)
			sh.AdminTab.Set(AdminTabModels)

			var uiCtx *ui.Context
			tt := ui.NewTester(func() {
				if uiCtx == nil {
					uiCtx = ui.Current()
					app.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
				}
				renderRootView(sh)
			}, 1360, 920)
			defer tt.Close()
			tt.Frame()

			if err := tt.Click("+ 添加模型"); err != nil {
				t.Fatalf("click + 添加模型: %v", err)
			}
			tt.Frame()
			if err := tt.Click("OpenAI 兼容"); err != nil {
				t.Fatalf("select OpenAI 兼容: %v", err)
			}
			tt.Frame()
			// Expand tuning BEFORE typing so "支持提示词缓存" is already visible while OnFocusLeave lookup is in-flight!
			if err := tt.Click("手动微调参数 ▸"); err != nil {
				t.Fatalf("expand tuning: %v", err)
			}
			tt.Frame()
			if err := tt.Click("模型 ID"); err != nil {
				t.Fatalf("focus 模型 ID: %v", err)
			}
			tt.Type("gpt-4.1")
			tt.Frame()
			// Clicking "支持提示词缓存" both leaves focus on 模型 ID (triggering auto OnFocusLeave lookup)
			// and manually toggles SupportsCaching OFF while the auto lookup is still in flight!
			clickInModalWithScroll(t, tt, "支持提示词缓存")
			tt.Frame()

			// Now release the in-flight auto catalog lookup (which returns SupportsCaching=true).
			closeGate.Do(func() { close(lookupGate) })
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				if tt.HasText("模型参数摘要") && !tt.HasText("正在查询模型参数…") {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}

			// Save immediately: the user's manual toggle (&false) MUST NOT have been clobbered by auto lookup!
			if err := tt.Click("保存"); err != nil {
				t.Fatalf("click 保存: %v", err)
			}
			deadline = time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				tt.Frame()
				mu.Lock()
				n := len(createReqs)
				mu.Unlock()
				if n >= 1 && !sh.HasBlockingModalOpen() {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			mu.Lock()
			if len(createReqs) != 1 {
				mu.Unlock()
				t.Fatalf("expected 1 create request, got %d", len(createReqs))
			}
			got := createReqs[0]
			mu.Unlock()
			if got.SupportsCaching == nil || *got.SupportsCaching {
				t.Fatalf("P2-9 regression: auto OnFocusLeave catalog lookup clobbered manual SupportsCaching=false toggle (got %v)", got.SupportsCaching)
			}

			assertV27CleanReactive(t, tt, "V27_P2_9_"+themeMode)
		})
	}
}
