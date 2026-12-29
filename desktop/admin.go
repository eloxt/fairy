package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/shared/protocol"
)

const embeddingSwitchWarningText = "切换向量模型可能影响已有历史记忆与对话的向量检索匹配度"

func renderAdminView(sh *ShellUI) {
	ui.Dynamic(func() {
		renderAdminViewBody(sh)
	})
}

func renderAdminViewBody(sh *ShellUI) {
	// Strict double RBAC guard inside the view itself
	u := sh.App.CurrentUser.Get()
	if u == nil || !u.Role.IsAdmin() {
		renderMainSurface(sh, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(12),
			).Children(func() {
				ui.Text("无权限访问管理后台").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Danger))
				ghostActionBtn(sh, "返回对话", func() { sh.ActiveRoute.Set(RouteChat) })
			})
		})
		return
	}

	ctx := ui.Current()
	isMac := sh.IsMacOS()

	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		// Left 208px Gray Admin Navigation Rail (hides Bot list)
		ui.Column().Style(
			s.Width(208),
			s.NoShrink(true),
			s.Height(s.Fill),
			s.Background(sidebarSurfaceColor()),
		).Children(func() {
			if isMac {
				ui.Row().Style(s.Dynamic(func() s.Attr {
					left := float32(78)
					if ctx != nil {
						if tb := ctx.TitleBar().Get(); tb.Left > 0 {
							left = tb.Left + 10
						}
					}
					return s.Of(s.Width(s.Fill), s.Height(52), s.NoShrink(true), s.Padding(0, 12, 0, left), s.Align(s.Center))
				})).DragWindow()
			}

			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(6, 12, 12, 12),
				s.Align(s.Center),
				s.Gap(10),
			).Children(func() {
				renderCircleIconBtn(sh, "返回", "返回对话", "chevron.left", svgChevronLeft, 14, false, false, func() {
					sh.ActiveRoute.Set(RouteChat)
				})
				ui.Text("管理后台").Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			})

			ui.Column().Style(s.Width(s.Fill), s.Padding(2, 10), s.Gap(3)).Children(func() {
				ui.Dynamic(func() {
					active := sh.AdminTab.Get()
					pending := pendingUserCount(sh.App.AdminUsers.Get())
					renderNavSidebarItem(sh, "模型", active == AdminTabModels, 0, func() {
						sh.AdminTab.Set(AdminTabModels)
						if sh.App != nil && sh.App.Client != nil && sh.App.AdminDecisionConfig.Peek() == nil {
							go func() { _, _ = sh.App.LoadAdminDecisionConfig(sh.App.SessionContext()) }()
						}
					})
					renderNavSidebarItem(sh, "连接", active == AdminTabConnections, 0, func() {
						sh.AdminTab.Set(AdminTabConnections)
						go func() { _ = sh.App.LoadAdminConnections(sh.App.SessionContext()) }()
					})
					renderNavSidebarItem(sh, "用户", active == AdminTabUsers, pending, func() {
						sh.AdminTab.Set(AdminTabUsers)
					})
					renderNavSidebarItem(sh, "系统", active == AdminTabSystem, 0, func() {
						sh.AdminTab.Set(AdminTabSystem)
						if sh.App != nil && sh.App.Client != nil {
							go func() {
								ctx := sh.App.SessionContext()
								_, _ = sh.App.LoadAdminSystemPrompt(ctx)
								_, _, _ = sh.App.LoadAdminSystemSettings(ctx)
								_, _ = sh.App.LoadAdminWebSearchConfig(ctx)
								_, _ = sh.App.LoadAdminAttachmentStorage(ctx)
							}()
						}
					})
					renderNavSidebarItem(sh, "全站用量", active == AdminTabUsage, 0, func() {
						sh.AdminTab.Set(AdminTabUsage)
					})
				})
			})
		})

		// Right Pure Opaque Content Surface (Centered 720px for Models/System, 840px for Users/Usage)
		renderMainSurface(sh, func() {
			ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Padding(28, 36, 48, 36)).Children(func() {
					ui.Column().Style(
						s.Width(s.Fill),
						s.AlignSelf(s.Center),
						s.Dynamic(func() s.Attr {
							tab := sh.AdminTab.Get()
							if tab == AdminTabConnections || tab == AdminTabUsers || tab == AdminTabUsage {
								return s.MaxWidth(840)
							}
							return s.MaxWidth(720)
						}),
					).Children(func() {
						ui.Dynamic(func() {
							switch sh.AdminTab.Get() {
							case AdminTabConnections:
								renderAdminConnectionsTab(sh)
							case AdminTabUsers:
								renderAdminUsersTab(sh)
							case AdminTabSystem:
								renderAdminSettingsTab(sh)
							case AdminTabUsage:
								renderAdminUsageTab(sh)
							default:
								renderAdminModelsTab(sh)
							}
						})
					})
				})
			})
		})
	})
}

func refreshAdminAndUserModels(ctx context.Context, sh *ShellUI) {
	if sh == nil || sh.App == nil {
		return
	}
	_ = sh.App.RefreshAdminAndUserModels(ctx)
}

func providerIndexFromModelProvider(p protocol.ModelProvider) int {
	switch p {
	case protocol.ProviderOpenAICompat:
		return 1
	case protocol.ProviderGemini:
		return 2
	default:
		return 0
	}
}

func modelProviderFromIndex(idx int) protocol.ModelProvider {
	switch idx {
	case 1:
		return protocol.ProviderOpenAICompat
	case 2:
		return protocol.ProviderGemini
	default:
		return protocol.ProviderAnthropic
	}
}

func renderAdminModelsTab(sh *ShellUI) {
	// --- Page-level errors & status ---
	errMsg := ui.NewSignal("")
	activatingID := ui.NewSignal("")

	// --- Group 1: Unified Add / Edit Chat Model Modal (480px) ---
	modalOpen := ui.NewSignal(false)
	modalMode := ui.NewSignal("create") // "create" | "edit"
	editingID := ui.NewSignal("")
	editingWasActive := ui.NewSignal(false)
	editHasAPIKey := ui.NewSignal(false)
	editAPIKeyMasked := ui.NewSignal("")

	providerIdx := ui.NewSignal(0) // 0=Anthropic, 1=OpenAI 兼容, 2=Gemini
	apiFormat := ui.NewSignal(string(protocol.ModelAPIFormatAuto))
	baseURL := ui.NewSignal("")
	apiKey := ui.NewSignal("")
	apiKeyRef := ui.NewSignal("")
	modelID := ui.NewSignal("")
	displayName := ui.NewSignal("")
	ctxWindow := ui.NewSignal("200000")
	maxOut := ui.NewSignal("8192")
	pInUSD := ui.NewSignal("0.00")
	pOutUSD := ui.NewSignal("0.00")
	pCRUSD := ui.NewSignal("0.00")
	pCWUSD := ui.NewSignal("0.00")
	supportsTools := ui.NewSignal(true)
	supportsCaching := ui.NewSignal(false)
	supportsVision := ui.NewSignal(false)
	activateOnSave := ui.NewSignal(true)

	discoveredModels := ui.NewSignalFunc([]protocol.DiscoveredModelDTO(nil), nil)
	selectedDiscoveredID := ui.NewSignal("")
	manualModelMode := ui.NewSignal(true)
	discoverLoading := ui.NewSignal(false)
	discoverErr := ui.NewSignal("")

	lookupLoading := ui.NewSignal(false)
	lookupMatched := ui.NewSignal(false)
	lookupMessage := ui.NewSignal("")
	tuningExpanded := ui.NewSignal(false)

	modalErr := ui.NewSignal("")
	modalSaving := ui.NewSignal(false)

	// Monotonic UI-thread-only generation & sequence counters to discard out-of-order async discover/lookup responses.
	var modalGen uint64
	var discoverSeq uint64
	var lookupSeq uint64
	var tabAlive atomic.Bool
	tabAlive.Store(true)

	lastExpectedProviderIdx := 0
	lastExpectedCaching := supportsCaching.Peek()
	supportsCachingTouched := false
	supportsCachingFromCatalog := false
	lastCatalogMatchedModelID := ""
	suppressDiscoveredWatch := false
	displayNameAutoFilled := false

	deleteConfirmOpen := ui.NewSignal(false)
	pendingDeleteModel := ui.NewSignalFunc[*protocol.AdminModelDTO](nil, nil)

	sh.BindBlockingModal(modalOpen)
	sh.BindBlockingModal(deleteConfirmOpen)

	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	setProviderIdxProgrammatic := func(idx int) {
		lastExpectedProviderIdx = idx
		providerIdx.Set(idx)
	}

	setSupportsCachingProgrammatic := func(v bool) {
		lastExpectedCaching = v
		supportsCaching.Set(v)
	}

	syncInferredSupportsCaching := func(prov protocol.ModelProvider, rawModelID string) {
		if modalMode.Peek() != "create" || supportsCachingTouched || supportsCachingFromCatalog {
			return
		}
		setSupportsCachingProgrammatic(protocol.InferDefaultSupportsCaching(prov, rawModelID))
	}

	countSavedChatModels := func() int {
		n := 0
		for _, m := range sh.App.AdminModels.Peek() {
			if m.Provider != protocol.ProviderEmbedding {
				n++
			}
		}
		return n
	}

	resetModalTransient := func() {
		modalGen++
		discoverSeq++
		lookupSeq++
		suppressDiscoveredWatch = true
		displayNameAutoFilled = false
		supportsCachingTouched = false
		supportsCachingFromCatalog = false
		lastCatalogMatchedModelID = ""

		modalMode.Set("create")
		editingID.Set("")
		editingWasActive.Set(false)
		editHasAPIKey.Set(false)
		editAPIKeyMasked.Set("")
		setProviderIdxProgrammatic(0)
		apiFormat.Set(string(protocol.ModelAPIFormatAuto))
		baseURL.Set("")
		apiKey.Set("")
		apiKeyRef.Set("")
		modelID.Set("")
		displayName.Set("")
		ctxWindow.Set("200000")
		maxOut.Set("8192")
		pInUSD.Set("0.00")
		pOutUSD.Set("0.00")
		pCRUSD.Set("0.00")
		pCWUSD.Set("0.00")
		supportsTools.Set(true)
		setSupportsCachingProgrammatic(false)
		supportsVision.Set(false)
		activateOnSave.Set(countSavedChatModels() == 0)

		discoveredModels.Set(nil)
		selectedDiscoveredID.Set("")
		manualModelMode.Set(true)
		discoverLoading.Set(false)
		discoverErr.Set("")

		lookupLoading.Set(false)
		lookupMatched.Set(false)
		lookupMessage.Set("")
		tuningExpanded.Set(false)

		modalErr.Set("")
		modalSaving.Set(false)

		suppressDiscoveredWatch = false
	}

	// Cleanly reset form & invalidate in-flight async calls when modal closes via Escape/backdrop/Cancel/Save.
	modalOpenInit := false
	ui.Watch(modalOpen.Get, func(on, _ bool) {
		if !modalOpenInit {
			modalOpenInit = true
			return
		}
		if !on {
			resetModalTransient()
		}
	})

	applyCatalogMatch := func(match *protocol.ModelCatalogLookupMatch, fallbackID string, explicitLookup bool) {
		if match == nil {
			return
		}
		if strings.TrimSpace(displayName.Peek()) == "" || displayNameAutoFilled {
			dn := strings.TrimSpace(match.DisplayName)
			if dn == "" {
				dn = fallbackID
			}
			displayName.Set(dn)
			displayNameAutoFilled = true
		}
		if match.ContextWindow > 0 {
			ctxWindow.Set(strconv.Itoa(match.ContextWindow))
		}
		if match.MaxOutputTokens > 0 {
			maxOut.Set(strconv.Itoa(match.MaxOutputTokens))
		}
		pInUSD.Set(formatUSDPerMillionInput(match.PriceInputMicros))
		pOutUSD.Set(formatUSDPerMillionInput(match.PriceOutputMicros))
		pCRUSD.Set(formatUSDPerMillionInput(match.PriceCacheReadMicros))
		pCWUSD.Set(formatUSDPerMillionInput(match.PriceCacheWriteMicros))
		supportsTools.Set(match.SupportsTools)
		if explicitLookup || !supportsCachingTouched {
			setSupportsCachingProgrammatic(match.SupportsCaching)
			supportsCachingFromCatalog = true
			supportsCachingTouched = false
		}
		lastCatalogMatchedModelID = strings.TrimSpace(fallbackID)
		supportsVision.Set(match.SupportsVision)
	}

	triggerCatalogLookup := func(prov protocol.ModelProvider, rawModelID string, explicitLookup bool) {
		mid := strings.TrimSpace(rawModelID)
		if mid == "" {
			lookupSeq++
			lookupLoading.Set(false)
			lookupMatched.Set(false)
			lookupMessage.Set("")
			return
		}
		myGen := modalGen
		lookupSeq++
		mySeq := lookupSeq
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		lookupLoading.Set(true)
		lookupMatched.Set(false)
		lookupMessage.Set("")

		go func(p protocol.ModelProvider, id string, explicit bool, gen, seq uint64, uid string, reqCtx context.Context) {
			resp, err := sh.App.LookupAdminModelCatalog(reqCtx, protocol.LookupModelMetadataRequest{
				Provider: p,
				ModelID:  id,
			})
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || !modalOpen.Peek() || modalGen != gen || lookupSeq != seq || currentAccountID() != uid {
					return
				}
				lookupLoading.Set(false)
				if strings.TrimSpace(modelID.Peek()) != id {
					return
				}
				if err != nil {
					lookupMatched.Set(false)
					supportsCachingFromCatalog = false
					lastCatalogMatchedModelID = ""
					syncInferredSupportsCaching(p, id)
					lookupMessage.Set("未匹配到 models.dev 参数，请核对或手动填写（可随时保存）")
					tuningExpanded.Set(true)
					return
				}
				if resp.Found && resp.Match != nil {
					lookupMatched.Set(true)
					lookupMessage.Set("")
					applyCatalogMatch(resp.Match, id, explicit)
					tuningExpanded.Set(false)
					return
				}
				lookupMatched.Set(false)
				supportsCachingFromCatalog = false
				lastCatalogMatchedModelID = ""
				syncInferredSupportsCaching(p, id)
				msg := strings.TrimSpace(resp.Message)
				if msg == "" {
					msg = "未匹配到 models.dev 参数，请核对或手动填写（可随时保存）"
				}
				lookupMessage.Set(msg)
				tuningExpanded.Set(true)
			})
		}(prov, mid, explicitLookup, myGen, mySeq, startUID, sessCtx)
	}

	triggerDiscoverModels := func() {
		if discoverLoading.Peek() {
			return
		}
		prov := modelProviderFromIndex(providerIdx.Peek())
		req := protocol.DiscoverModelsRequest{
			Provider: prov,
			BaseURL:  strings.TrimSpace(baseURL.Peek()),
			APIKey:   strings.TrimSpace(apiKey.Peek()),
		}
		if modalMode.Peek() == "edit" && req.APIKey == "" {
			req.ExistingModelID = editingID.Peek()
		}

		myGen := modalGen
		discoverSeq++
		mySeq := discoverSeq
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		discoverLoading.Set(true)
		discoverErr.Set("")

		go func(r protocol.DiscoverModelsRequest, gen, seq uint64, uid string, reqCtx context.Context) {
			resp, err := sh.App.DiscoverAdminModels(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || !modalOpen.Peek() || modalGen != gen || discoverSeq != seq || currentAccountID() != uid {
					return
				}
				discoverLoading.Set(false)
				if err != nil {
					discoverErr.Set("拉取模型失败：" + formatAdminAPIError(err) + "（已切换为手动输入，可直接保存）")
					discoveredModels.Set(nil)
					manualModelMode.Set(true)
					return
				}
				if len(resp.Models) == 0 {
					discoverErr.Set("未从该接口获取到模型列表，请手动输入模型 ID")
					discoveredModels.Set(nil)
					manualModelMode.Set(true)
					return
				}

				discoverErr.Set("")
				discoveredModels.Set(resp.Models)
				manualModelMode.Set(false)

				curID := strings.TrimSpace(modelID.Peek())
				chosenID := resp.Models[0].ID
				for _, dm := range resp.Models {
					if dm.ID == curID && curID != "" {
						chosenID = dm.ID
						break
					}
				}
				suppressDiscoveredWatch = true
				selectedDiscoveredID.Set(chosenID)
				modelID.Set(chosenID)
				suppressDiscoveredWatch = false
				syncInferredSupportsCaching(r.Provider, chosenID)

				triggerCatalogLookup(r.Provider, chosenID, false)
			})
		}(req, myGen, mySeq, startUID, sessCtx)
	}

	// Switching provider in Create mode clears previous discovered models, resets api_format, and invalidates stale async requests
	providerWatchInit := false
	ui.Watch(providerIdx.Get, func(idx, prev int) {
		if !providerWatchInit {
			providerWatchInit = true
			return
		}
		if idx == lastExpectedProviderIdx || idx == prev {
			return
		}
		lastExpectedProviderIdx = idx
		discoverSeq++
		lookupSeq++
		discoverLoading.Set(false)
		discoverErr.Set("")
		discoveredModels.Set(nil)
		suppressDiscoveredWatch = true
		selectedDiscoveredID.Set("")
		suppressDiscoveredWatch = false
		manualModelMode.Set(true)
		lookupLoading.Set(false)
		lookupMatched.Set(false)
		lookupMessage.Set("")
		apiFormat.Set(string(protocol.ModelAPIFormatAuto))
		supportsCachingFromCatalog = false
		lastCatalogMatchedModelID = ""
		syncInferredSupportsCaching(modelProviderFromIndex(idx), modelID.Peek())
	})

	// Typing or changing model ID in Create mode keeps supportsCaching synced to InferDefaultSupportsCaching
	// unless the user explicitly toggled the switch or the current model ID matched the catalog.
	modelIDWatchInit := false
	ui.Watch(modelID.Get, func(val, prev string) {
		if !modelIDWatchInit {
			modelIDWatchInit = true
			return
		}
		if val == prev || modalMode.Peek() != "create" {
			return
		}
		if strings.TrimSpace(val) != lastCatalogMatchedModelID {
			supportsCachingFromCatalog = false
		}
		syncInferredSupportsCaching(modelProviderFromIndex(providerIdx.Peek()), val)
	})

	// Detect explicit user toggles on the supportsCaching switch without racing MyGo handler batching.
	cachingWatchInit := false
	ui.Watch(supportsCaching.Get, func(val, prev bool) {
		if !cachingWatchInit {
			cachingWatchInit = true
			return
		}
		if val == lastExpectedCaching {
			return
		}
		supportsCachingTouched = true
		lastExpectedCaching = val
	})

	// Selecting a discovered model updates modelID and triggers catalog lookup
	discoveredWatchInit := false
	ui.Watch(selectedDiscoveredID.Get, func(val, prev string) {
		if !discoveredWatchInit {
			discoveredWatchInit = true
			return
		}
		if suppressDiscoveredWatch || val == prev || strings.TrimSpace(val) == "" || manualModelMode.Peek() {
			return
		}
		modelID.Set(val)
		triggerCatalogLookup(modelProviderFromIndex(providerIdx.Peek()), val, false)
	})

	openAddModal := func() {
		resetModalTransient()
		modalMode.Set("create")
		activateOnSave.Set(countSavedChatModels() == 0)
		modalOpen.Set(true)
	}

	openEditModal := func(m protocol.AdminModelDTO) {
		resetModalTransient()
		modalMode.Set("edit")
		editingID.Set(m.ID)
		editingWasActive.Set(m.IsEnabled)
		editHasAPIKey.Set(m.HasAPIKey)
		editAPIKeyMasked.Set(m.APIKeyMasked)
		setProviderIdxProgrammatic(providerIndexFromModelProvider(m.Provider))
		apiFormat.Set(string(model.ResolveModelAPIFormat(m.Provider, m.APIFormat)))
		if m.BaseURL != nil {
			baseURL.Set(*m.BaseURL)
		}
		apiKey.Set("")
		apiKeyRef.Set(m.APIKeyRef)
		modelID.Set(m.ProviderModelID)
		displayName.Set(m.DisplayName)
		ctxWindow.Set(strconv.Itoa(m.ContextWindow))
		maxOut.Set(strconv.Itoa(m.MaxOutputTokens))
		pInUSD.Set(formatUSDPerMillionInput(m.PriceInputMicros))
		pOutUSD.Set(formatUSDPerMillionInput(m.PriceOutputMicros))
		pCRUSD.Set(formatUSDPerMillionInput(m.PriceCacheReadMicros))
		pCWUSD.Set(formatUSDPerMillionInput(m.PriceCacheWriteMicros))
		supportsTools.Set(m.SupportsTools)
		setSupportsCachingProgrammatic(m.SupportsCaching)
		supportsVision.Set(m.SupportsVision)
		activateOnSave.Set(m.IsEnabled)
		lookupMatched.Set(true) // Show compact existing-parameter summary; admin can expand manual tuning if needed
		tuningExpanded.Set(false)
		modalOpen.Set(true)
	}

	activateChatModel := func(m protocol.AdminModelDTO) {
		if m.IsEnabled || activatingID.Peek() != "" {
			return
		}
		errMsg.Set("")
		activatingID.Set(m.ID)
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		go func(id, uid string, reqCtx context.Context) {
			_, err := sh.App.ActivateAdminModel(reqCtx, id)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || currentAccountID() != uid {
					return
				}
				activatingID.Set("")
				if err != nil {
					errMsg.Set(formatAdminAPIError(err))
				}
			})
		}(m.ID, startUID, sessCtx)
	}

	// --- Group 2: Auxiliary Models (2 clean slots: Memory Extract / Context Compact) ---
	initExtract := ""
	initCompact := ""
	if cfg := sh.App.AdminSettings.Peek(); cfg != nil {
		if cfg.ExtractModelID != nil {
			initExtract = strings.TrimSpace(*cfg.ExtractModelID)
		}
		if cfg.ContextCompactModelID != nil {
			initCompact = strings.TrimSpace(*cfg.ContextCompactModelID)
		}
	}
	extractModelID := ui.NewSignal(initExtract)
	compactModelID := ui.NewSignal(initCompact)
	syncedExtractID := strings.TrimSpace(extractModelID.Peek())
	syncedCompactID := strings.TrimSpace(compactModelID.Peek())
	bgSavedNote := ui.NewSignal("")
	bgErrNote := ui.NewSignal("")
	var bgSaveSeq uint64

	ui.Watch(func() *protocol.SystemSettingsDTO { return sh.App.AdminSettings.Get() }, func(cfg, _ *protocol.SystemSettingsDTO) {
		if cfg == nil {
			return
		}
		ext := ""
		if cfg.ExtractModelID != nil {
			ext = strings.TrimSpace(*cfg.ExtractModelID)
		}
		cmp := ""
		if cfg.ContextCompactModelID != nil {
			cmp = strings.TrimSpace(*cfg.ContextCompactModelID)
		}
		// Record expected values before calling .Set(...) so deferred inner ui.Watch
		// flushes recognize passive hydration and never emit redundant PATCH requests.
		syncedExtractID = ext
		syncedCompactID = cmp
		extractModelID.Set(ext)
		compactModelID.Set(cmp)
	})

	// Sparse PATCH: only send the changed slot pointer so updating one slot
	// never touches sibling slots unnecessarily.
	persistAuxModelSlot := func(req protocol.UpdateSystemSettingsRequest) {
		bgSaveSeq++
		mySeq := bgSaveSeq
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		bgErrNote.Set("")
		bgSavedNote.Set("")
		go func(r protocol.UpdateSystemSettingsRequest, seq uint64, uid string, reqCtx context.Context) {
			updated, sleepMeta, err := sh.App.Client.AdminUpdateSettingsWithHealthRefresh(reqCtx, r, nil)
			sh.App.RunOnUI(func() {
				if bgSaveSeq != seq || currentAccountID() != uid {
					return
				}
				if err != nil {
					if tabAlive.Load() {
						bgErrNote.Set("保存失败：" + formatAdminAPIError(err))
					}
					return
				}
				st := model.CloneSystemSettingsDTO(updated)
				sh.App.AdminSettings.Set(&st)
				if sleepMeta.MemorySleep != nil || sleepMeta.MemorySleepStatus != nil {
					sm := model.CloneSystemSettingsV25Meta(sleepMeta)
					sh.App.AdminMemorySleep.Set(&sm)
				}
				if tabAlive.Load() {
					bgErrNote.Set("")
					bgSavedNote.Set("已保存")
				}
			})
		}(req, mySeq, startUID, sessCtx)
	}

	extractWatchInit := false
	ui.Watch(extractModelID.Get, func(val, _ string) {
		if !extractWatchInit {
			extractWatchInit = true
			return
		}
		em := strings.TrimSpace(val)
		if em == syncedExtractID {
			return
		}
		syncedExtractID = em
		persistAuxModelSlot(protocol.UpdateSystemSettingsRequest{ExtractModelID: &em})
	})
	compactWatchInit := false
	ui.Watch(compactModelID.Get, func(val, _ string) {
		if !compactWatchInit {
			compactWatchInit = true
			return
		}
		cm := strings.TrimSpace(val)
		if cm == syncedCompactID {
			return
		}
		syncedCompactID = cm
		persistAuxModelSlot(protocol.UpdateSystemSettingsRequest{ContextCompactModelID: &cm})
	})

	invalidAuxSlotsMemo := ui.NewMemo(func() string {
		cfg := sh.App.AdminSettings.Get()
		if cfg == nil {
			return ""
		}
		adminModels := sh.App.AdminModels.Get()
		// Wait until the full admin model list (including inactive backup models) has loaded
		// before flagging dirty references, avoiding false positives when only user Models loaded.
		if len(adminModels) == 0 {
			return ""
		}
		existsChatModel := func(id string) bool {
			for _, m := range adminModels {
				if m.Provider != protocol.ProviderEmbedding && m.ID == id {
					return true
				}
			}
			return false
		}
		type slotRef struct {
			label string
			ptr   *string
		}
		refs := []slotRef{
			{label: "记忆提取模型", ptr: cfg.ExtractModelID},
			{label: "上下文压缩模型", ptr: cfg.ContextCompactModelID},
		}
		var invalid []string
		for _, r := range refs {
			if r.ptr == nil {
				continue
			}
			id := strings.TrimSpace(*r.ptr)
			if id != "" && !existsChatModel(id) {
				invalid = append(invalid, r.label)
			}
		}
		if len(invalid) == 0 {
			return ""
		}
		return fmt.Sprintf("当前「%s」指向的模型已不存在或不可用，运行时已自动安全降级；请重新选择有效模型或切回默认。", strings.Join(invalid, "、"))
	})

	// Build auxiliary model select without reading sig.Get() inside Dynamic (MyGo reactive hygiene)
	// and deduplicate unknown-ID fallback via Memo so saving one select never rebuilds sibling Select popups.
	buildBgModelSelect := func(sig *ui.Signal[string], label string, emptyLabelFn func(activeMainName string) string) {
		unknownIDMemo := ui.NewMemo(func() string {
			cfg := sh.App.AdminSettings.Get()
			if cfg == nil {
				return ""
			}
			adminModels := sh.App.AdminModels.Get()
			if len(adminModels) == 0 {
				return ""
			}
			var target string
			if sig == extractModelID && cfg.ExtractModelID != nil {
				target = strings.TrimSpace(*cfg.ExtractModelID)
			} else if sig == compactModelID && cfg.ContextCompactModelID != nil {
				target = strings.TrimSpace(*cfg.ContextCompactModelID)
			}
			if target == "" {
				return ""
			}
			for _, m := range adminModels {
				if m.Provider != protocol.ProviderEmbedding && m.ID == target {
					return ""
				}
			}
			return target
		})

		ui.Dynamic(func() {
			adminModels := sh.App.AdminModels.Get()
			activeName := ""
			for _, m := range adminModels {
				if m.Provider != protocol.ProviderEmbedding && m.IsEnabled {
					activeName = m.DisplayName
					break
				}
			}
			emptyLabel := emptyLabelFn(activeName)

			ids := []string{""}
			idToName := map[string]string{"": emptyLabel}
			seen := map[string]bool{"": true}
			for _, m := range adminModels {
				if m.Provider == protocol.ProviderEmbedding || seen[m.ID] {
					continue
				}
				ids = append(ids, m.ID)
				idToName[m.ID] = fmt.Sprintf("%s · %s", m.DisplayName, providerLabel(m.Provider))
				seen[m.ID] = true
			}
			// Fallback to user-visible Models list if AdminModels hasn't loaded yet
			if len(ids) == 1 {
				for _, m := range sh.App.Models.Get() {
					if m.Provider != protocol.ProviderEmbedding && !seen[m.ID] {
						ids = append(ids, m.ID)
						idToName[m.ID] = fmt.Sprintf("%s · %s", m.DisplayName, providerLabel(m.Provider))
						seen[m.ID] = true
					}
				}
			}
			if len(adminModels) > 0 {
				appendUnknown := func(id string) {
					if id == "" || seen[id] {
						return
					}
					ids = append(ids, id)
					seen[id] = true
					idToName[id] = "已移除模型"
				}
				appendUnknown(unknownIDMemo.Get())
				appendUnknown(sig.Peek())
			}

			ui.SelectNamed(sig, ids, func(v string) string {
				if name, ok := idToName[v]; ok {
					return name
				}
				return emptyLabel
			}).Label(label).Style(s.Width(384))
		})
	}

	// --- Group 3: Dedicated Decision Model Config (V2.15 inline Inset Grouped card) ---
	type decisionServerFingerprint struct {
		Present          bool
		Enabled          bool
		Protocol         string
		BaseURL          string
		HasAPIKey        bool
		APIKeyMasked     string
		ModelID          string
		DisplayName      string
		PriceInputMicros int64
		AllowPrivateIP   bool
		UpdatedAtUnix    int64
	}
	fingerprintDecisionConfig := func(cfg *protocol.DecisionConfigDTO) decisionServerFingerprint {
		if cfg == nil {
			return decisionServerFingerprint{}
		}
		var updatedUnix int64
		if cfg.UpdatedAt != nil {
			updatedUnix = cfg.UpdatedAt.UnixNano()
		}
		proto := strings.TrimSpace(string(cfg.Protocol))
		if proto == "" {
			proto = string(protocol.DecisionProtocolOpenAI)
		}
		return decisionServerFingerprint{
			Present:          true,
			Enabled:          cfg.Enabled,
			Protocol:         proto,
			BaseURL:          strings.TrimSpace(cfg.BaseURL),
			HasAPIKey:        cfg.HasAPIKey,
			APIKeyMasked:     strings.TrimSpace(cfg.APIKeyMasked),
			ModelID:          strings.TrimSpace(cfg.ModelID),
			DisplayName:      strings.TrimSpace(cfg.DisplayName),
			PriceInputMicros: cfg.PriceInputMicros,
			AllowPrivateIP:   cfg.AllowPrivateIP,
			UpdatedAtUnix:    updatedUnix,
		}
	}
	type decisionDraftSnapshot struct {
		Enabled      bool
		Protocol     string
		BaseURL      string
		APIKey       string
		ModelID      string
		PriceUSD     string
		AllowPrivate bool
	}

	initDecCfg := sh.App.AdminDecisionConfig.Peek()
	initDecEnabled := false
	initDecProtocol := string(protocol.DecisionProtocolOpenAI)
	initDecBaseURL := ""
	initDecModelID := ""
	initDecPriceUSD := "0.10"
	initDecAllowPrivate := false
	if initDecCfg != nil {
		initDecEnabled = initDecCfg.Enabled
		if initDecCfg.Protocol.IsValid() {
			initDecProtocol = string(initDecCfg.Protocol)
		}
		initDecBaseURL = strings.TrimSpace(initDecCfg.BaseURL)
		initDecModelID = strings.TrimSpace(initDecCfg.ModelID)
		initDecPriceUSD = formatUSDPerMillionInput(initDecCfg.PriceInputMicros)
		initDecAllowPrivate = initDecCfg.AllowPrivateIP
	}

	decEnabled := ui.NewSignal(initDecEnabled)
	decProtocol := ui.NewSignal(initDecProtocol)
	decBaseURL := ui.NewSignal(initDecBaseURL)
	decAPIKey := ui.NewSignal("")
	decModelID := ui.NewSignal(initDecModelID)
	decPriceUSD := ui.NewSignal(initDecPriceUSD)
	decAllowPrivate := ui.NewSignal(initDecAllowPrivate)
	decSaving := ui.NewSignal(false)
	decTesting := ui.NewSignal(false)
	decSavedNote := ui.NewSignal("")
	decSaveErrNote := ui.NewSignal("")
	decTestOKNote := ui.NewSignal("")
	decTestErrNote := ui.NewSignal("")
	var decSaveGen, decTestGen uint64

	lastDecServerFP := fingerprintDecisionConfig(initDecCfg)
	syncedDecProtocol := initDecProtocol
	lastDecDraftSnap := decisionDraftSnapshot{
		Enabled:      initDecEnabled,
		Protocol:     initDecProtocol,
		BaseURL:      initDecBaseURL,
		APIKey:       "",
		ModelID:      initDecModelID,
		PriceUSD:     initDecPriceUSD,
		AllowPrivate: initDecAllowPrivate,
	}

	// Passive server hydration using value-comparison guards (zero boolean suppress flags).
	ui.Watch(func() *protocol.DecisionConfigDTO { return sh.App.AdminDecisionConfig.Get() }, func(cfg, _ *protocol.DecisionConfigDTO) {
		fp := fingerprintDecisionConfig(cfg)
		if fp == lastDecServerFP {
			return
		}
		wasPresent := lastDecServerFP.Present
		lastDecServerFP = fp

		if cfg == nil {
			if wasPresent {
				// Account switched or logged out: reset form and clear any stale feedback banners.
				nextSnap := decisionDraftSnapshot{
					Enabled:      false,
					Protocol:     string(protocol.DecisionProtocolOpenAI),
					BaseURL:      "",
					APIKey:       "",
					ModelID:      "",
					PriceUSD:     "0.10",
					AllowPrivate: false,
				}
				syncedDecProtocol = nextSnap.Protocol
				lastDecDraftSnap = nextSnap
				decEnabled.Set(nextSnap.Enabled)
				decProtocol.Set(nextSnap.Protocol)
				decBaseURL.Set(nextSnap.BaseURL)
				decAPIKey.Set("")
				decModelID.Set(nextSnap.ModelID)
				decPriceUSD.Set(nextSnap.PriceUSD)
				decAllowPrivate.Set(nextSnap.AllowPrivate)
				decSavedNote.Set("")
				decSaveErrNote.Set("")
				decTestOKNote.Set("")
				decTestErrNote.Set("")
			}
			return
		}

		nextProto := string(protocol.DecisionProtocolOpenAI)
		if cfg.Protocol.IsValid() {
			nextProto = string(cfg.Protocol)
		}
		nextBaseURL := strings.TrimSpace(cfg.BaseURL)
		nextModelID := strings.TrimSpace(cfg.ModelID)
		nextPrice := formatUSDPerMillionInput(cfg.PriceInputMicros)
		nextSnap := decisionDraftSnapshot{
			Enabled:      cfg.Enabled,
			Protocol:     nextProto,
			BaseURL:      nextBaseURL,
			APIKey:       "",
			ModelID:      nextModelID,
			PriceUSD:     nextPrice,
			AllowPrivate: cfg.AllowPrivateIP,
		}
		// Record expected values BEFORE calling .Set(...) so deferred ui.Watch flushes
		// recognize passive hydration and never overwrite custom gateways or clear fresh save notes.
		syncedDecProtocol = nextProto
		lastDecDraftSnap = nextSnap
		decEnabled.Set(nextSnap.Enabled)
		decProtocol.Set(nextSnap.Protocol)
		decBaseURL.Set(nextSnap.BaseURL)
		decAPIKey.Set("")
		decModelID.Set(nextSnap.ModelID)
		decPriceUSD.Set(nextSnap.PriceUSD)
		decAllowPrivate.Set(nextSnap.AllowPrivate)
	})

	// Non-destructive protocol linkage: only swap Base URL when blank or one of the 3 official defaults.
	decProtoWatchInit := false
	ui.Watch(decProtocol.Get, func(val, _ string) {
		if !decProtoWatchInit {
			decProtoWatchInit = true
			return
		}
		p := strings.TrimSpace(val)
		if p == syncedDecProtocol {
			return
		}
		syncedDecProtocol = p
		if isOfficialDefaultDecisionBaseURL(decBaseURL.Peek()) {
			nextDefault := decisionProtocolDefaultBaseURL(protocol.DecisionProtocol(p))
			lastDecDraftSnap.Protocol = p
			lastDecDraftSnap.BaseURL = nextDefault
			decBaseURL.Set(nextDefault)
		}
		decTestOKNote.Set("")
		decTestErrNote.Set("")
		decSavedNote.Set("")
		decSaveErrNote.Set("")
	})

	// Clear stale test/save banners immediately whenever the admin edits any draft field.
	decDraftWatchInit := false
	ui.Watch(func() decisionDraftSnapshot {
		return decisionDraftSnapshot{
			Enabled:      decEnabled.Get(),
			Protocol:     decProtocol.Get(),
			BaseURL:      decBaseURL.Get(),
			APIKey:       decAPIKey.Get(),
			ModelID:      decModelID.Get(),
			PriceUSD:     decPriceUSD.Get(),
			AllowPrivate: decAllowPrivate.Get(),
		}
	}, func(snap, _ decisionDraftSnapshot) {
		if !decDraftWatchInit {
			decDraftWatchInit = true
			return
		}
		if snap == lastDecDraftSnap {
			return
		}
		lastDecDraftSnap = snap
		decTestOKNote.Set("")
		decTestErrNote.Set("")
		decSavedNote.Set("")
		decSaveErrNote.Set("")
	})

	// --- Group 4: Global Embedding Model Config Modal (480px) ---
	embModalOpen := ui.NewSignal(false)
	embProvider := ui.NewSignal(string(protocol.ProviderOpenAICompat))
	embBaseURL := ui.NewSignal("")
	embModelID := ui.NewSignal("")
	embDisplayName := ui.NewSignal("")
	embAPIKey := ui.NewSignal("")
	embDimensions := ui.NewSignal("1536")
	embPriceUSD := ui.NewSignal("0.13")
	embEnabled := ui.NewSignal(false)
	embErr := ui.NewSignal("")
	embSavedNote := ui.NewSignal("")
	embSaving := ui.NewSignal(false)
	embSwitchConfirmOpen := ui.NewSignal(false)
	var embModalGen uint64

	sh.BindBlockingModal(embModalOpen)
	sh.BindBlockingModal(embSwitchConfirmOpen)

	ui.OnCleanup(func() {
		tabAlive.Store(false)
		modalGen++
		discoverSeq++
		lookupSeq++
		bgSaveSeq++
		decSaveGen++
		decTestGen++
		embModalGen++
	})

	hydrateEmbForm := func(cfg *model.AdminEmbeddingConfigDTO) {
		if cfg == nil {
			embProvider.Set(string(protocol.ProviderOpenAICompat))
			embBaseURL.Set("")
			embModelID.Set("")
			embDisplayName.Set("")
			embAPIKey.Set("")
			embDimensions.Set("1536")
			embPriceUSD.Set("0.00")
			embEnabled.Set(false)
			return
		}
		if strings.TrimSpace(cfg.Provider) != "" {
			embProvider.Set(cfg.Provider)
		} else {
			embProvider.Set(string(protocol.ProviderOpenAICompat))
		}
		embBaseURL.Set(cfg.BaseURL)
		embModelID.Set(cfg.ProviderModelID)
		embDisplayName.Set(cfg.DisplayName)
		embAPIKey.Set("")
		if cfg.Dimensions > 0 {
			embDimensions.Set(strconv.Itoa(cfg.Dimensions))
		} else {
			embDimensions.Set("1536")
		}
		embPriceUSD.Set(formatUSDPerMillionInput(cfg.PriceInputMicros))
		embEnabled.Set(cfg.Enabled)
	}

	embModalOpenInit := false
	ui.Watch(embModalOpen.Get, func(on, _ bool) {
		if !embModalOpenInit {
			embModalOpenInit = true
			return
		}
		if !on {
			embModalGen++
			embAPIKey.Set("")
			embErr.Set("")
			embSaving.Set(false)
		}
	})

	openEmbModal := func() {
		embModalGen++
		hydrateEmbForm(sh.App.AdminEmbeddingConfig.Peek())
		embErr.Set("")
		embSaving.Set(false)
		embModalOpen.Set(true)
	}

	isEmbeddingSwitched := func(readReactive bool) bool {
		var orig *model.AdminEmbeddingConfigDTO
		var curProv, curMod, curDims string
		if readReactive {
			orig = sh.App.AdminEmbeddingConfig.Get()
			curProv = strings.TrimSpace(embProvider.Get())
			curMod = strings.TrimSpace(embModelID.Get())
			curDims = strings.TrimSpace(embDimensions.Get())
		} else {
			orig = sh.App.AdminEmbeddingConfig.Peek()
			curProv = strings.TrimSpace(embProvider.Peek())
			curMod = strings.TrimSpace(embModelID.Peek())
			curDims = strings.TrimSpace(embDimensions.Peek())
		}
		if orig == nil {
			return false
		}
		origProv := strings.TrimSpace(orig.Provider)
		origMod := strings.TrimSpace(orig.ProviderModelID)
		if origProv == "" && origMod == "" {
			return false
		}
		dimsChanged := orig.Dimensions > 0 && curDims != "" && curDims != strconv.Itoa(orig.Dimensions)
		return (origProv != "" && curProv != origProv) || (origMod != "" && curMod != origMod) || dimsChanged
	}

	commitEmbeddingSave := func(wasSwitched bool) {
		if embSaving.Peek() {
			return
		}
		embErr.Set("")
		embSavedNote.Set("")
		dimsStr := strings.TrimSpace(embDimensions.Peek())
		dims := 0
		if dimsStr != "" {
			v, err := strconv.Atoi(dimsStr)
			if err != nil || v <= 0 {
				embErr.Set("向量维度必须为正整数")
				return
			}
			dims = v
		}
		priceIn, err := parseUSDPerMillionToMicros(embPriceUSD.Peek())
		if err != nil {
			embErr.Set("输入单价必须为非负美元数值（$/1M）")
			return
		}
		req := model.UpdateAdminEmbeddingConfigRequest{
			Provider:         strings.TrimSpace(embProvider.Peek()),
			BaseURL:          strings.TrimSpace(embBaseURL.Peek()),
			ProviderModelID:  strings.TrimSpace(embModelID.Peek()),
			DisplayName:      strings.TrimSpace(embDisplayName.Peek()),
			APIKey:           strings.TrimSpace(embAPIKey.Peek()),
			Dimensions:       dims,
			PriceInputMicros: priceIn,
			Enabled:          embEnabled.Peek(),
		}
		embSaving.Set(true)
		myEmbGen := embModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		go func(r model.UpdateAdminEmbeddingConfigRequest, gen uint64, uid string, reqCtx context.Context) {
			_, err := sh.App.SaveAdminEmbeddingConfig(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || !embModalOpen.Peek() || embModalGen != gen || currentAccountID() != uid {
					return
				}
				embSaving.Set(false)
				if err != nil {
					embErr.Set("保存失败：" + formatAdminAPIError(err))
					return
				}
				embAPIKey.Set("")
				embModalOpen.Set(false)
				if wasSwitched {
					embSavedNote.Set("向量检索模型配置已更新（" + embeddingSwitchWarningText + "）")
				} else {
					embSavedNote.Set("向量检索模型配置已保存")
				}
			})
		}(req, myEmbGen, startUID, sessCtx)
	}

	// === Main Models Page Layout: 4 Independent Inset Groups (24px spacing, 0 full-width dividers) ===
	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text("模型").Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		// ===== Group 1: Chat Models (Multi-Saved, Single-Active) =====
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			sectionHeader("对话模型", func() {
				primaryActionBtn(sh, "+ 添加模型", nil, openAddModal)
			})

			ui.Show(func() bool { return errMsg.Get() != "" }, func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Background(dangerSoftColor()),
					s.Radius(10),
					s.Padding(9, 12),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(8),
				).Children(func() {
					ui.Text(errMsg).Style(s.FontSize(12), s.TextColor(s.Palette.Danger), s.Grow(1), s.LineHeight(1.45))
					renderIconButton(sh, "关闭错误提示", "关闭", "xmark", svgClose, 11, false, func() {
						errMsg.Set("")
					})
				})
			})

			insetGroup(func() {
				ui.Dynamic(func() {
					rawModels := sh.App.AdminModels.Get()
					busyID := activatingID.Get()
					var models []protocol.AdminModelDTO
					for _, m := range rawModels {
						if m.Provider == protocol.ProviderEmbedding {
							continue
						}
						models = append(models, m)
					}
					if len(models) == 0 {
						ui.Row().Style(s.Width(s.Fill), s.Padding(28, 16), s.Justify(s.Center)).Children(func() {
							ui.Text("尚未配置对话模型，请点击右上角「+ 添加模型」").Style(
								s.FontSize(12.5), s.TextColor(textTertiaryColor()),
							)
						})
						return
					}

					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						for idx, item := range models {
							m := item
							if idx > 0 {
								insetGroupDivider()
							}
							ui.Row().Style(
								s.Width(s.Fill),
								s.Padding(13, 16),
								s.Align(s.Center),
								s.Justify(s.SpaceBetween),
								s.Gap(12),
								s.Hover(s.Background(insetRowHoverColor())),
								ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
							).Children(func() {
								// Left: Radio indicator + DisplayName + neutral "使用中" pill + metadata line
								ui.Row().Style(s.Align(s.Center), s.Gap(12), s.Grow(1), s.MinWidth(0)).Children(func() {
									radioBtn := ui.ButtonBase().
										Label("切换主对话模型 " + m.DisplayName).
										Style(
											s.Size(18),
											s.Radius(999),
											s.Align(s.Center),
											s.Justify(s.Center),
											s.NoShrink(true),
										).
										OnClick(func() {
											if !m.IsEnabled {
												activateChatModel(m)
											}
										})
									if m.IsEnabled {
										radioBtn.Style(
											s.Background(s.Palette.Accent),
											s.BorderWidth(2),
											s.BorderColor(s.Palette.Accent),
										).Children(func() {
											ui.Box().Style(s.Size(6), s.Radius(999), s.Background(s.Palette.AccentText))
										})
									} else {
										radioBtn.Style(
											s.Background(s.Transparent),
											s.BorderWidth(1.5),
											s.BorderColor(s.Palette.BorderStrong),
											s.Hover(s.BorderColor(s.Palette.Accent)),
										)
									}

									ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
										ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
											ui.Text(m.DisplayName).Style(
												s.FontSize(14),
												s.FontWeight(s.Semibold),
												s.TextColor(s.Palette.Text),
												s.SingleLine(true),
											)
											if m.IsEnabled {
												statusPill("使用中", activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
											}
										})
										metaParts := []string{
											providerLabel(m.Provider),
											m.ProviderModelID,
										}
										if m.ContextWindow > 0 {
											metaParts = append(metaParts, "上下文 "+formatContextTokens(m.ContextWindow))
										}
										if m.SupportsVision {
											metaParts = append(metaParts, "支持看图")
										}
										metaParts = append(metaParts, fmt.Sprintf("输入 %s / 输出 %s per 1M",
											formatUSDMicros(m.PriceInputMicros),
											formatUSDMicros(m.PriceOutputMicros),
										))
										if strings.TrimSpace(m.APIKeyMasked) != "" {
											metaParts = append(metaParts, m.APIKeyMasked)
										} else if strings.TrimSpace(m.APIKeyRef) != "" {
											metaParts = append(metaParts, m.APIKeyRef)
										}
										ui.Text(strings.Join(metaParts, " · ")).Style(
											s.FontSize(12),
											s.TextColor(s.Palette.TextMuted),
											s.SingleLine(true),
											tnumAttr(),
										)
									})
								})

								// Right: Actions (启用 for inactive, 编辑, 删除)
								ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
									if !m.IsEnabled {
										label := "启用"
										if busyID == m.ID {
											label = "切换中…"
										}
										ghostActionBtn(sh, label, func() {
											activateChatModel(m)
										}).Label("启用 " + m.DisplayName)
									}
									textLinkBtn("编辑", s.Palette.Accent, func() {
										openEditModal(m)
									}).Label("编辑 " + m.DisplayName)
									delColor := s.Palette.Danger
									if m.IsEnabled {
										delColor = textTertiaryColor()
									}
									textLinkBtn("删除", delColor, func() {
										cp := m
										pendingDeleteModel.Set(&cp)
										deleteConfirmOpen.Set(true)
									}).Label("删除 " + m.DisplayName)
								})
							})
						}
					})
				})
			})
		})

		// ===== Group 2: Auxiliary Models (2 clean slots, 0 internal dividers) =====
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			sectionHeader("辅助模型", func() {
				ui.Show(func() bool { return bgSavedNote.Get() != "" }, func() {
					ui.Text(bgSavedNote).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Success))
				})
			})

			ui.Show(func() bool { return bgErrNote.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), bgErrNote)
			})

			ui.Show(func() bool { return invalidAuxSlotsMemo.Get() != "" }, func() {
				ui.Dynamic(func() {
					if msg := invalidAuxSlotsMemo.Get(); msg != "" {
						flatInlineNotice(reauthBadgeTextColor(), warnSoftColor(), msg)
					}
				})
			})

			insetGroup(func() {
				insetRow("记忆提取模型", "用于后台自动提炼记忆、睡眠整理，以及跨段检索查询改写（未启用独立决策模型时兼任空闲话题路由；查询改写与话题路由仅在显式指定模型时生效）", false, func() {
					buildBgModelSelect(extractModelID, "记忆提取模型", func(activeName string) string {
						if activeName != "" {
							return fmt.Sprintf("跟随当前主对话模型（%s）", activeName)
						}
						return "跟随当前主对话模型"
					})
				})
				insetRow("上下文压缩模型", "用于长对话上下文压缩、空闲话题摘要预热与归档总结", false, func() {
					buildBgModelSelect(compactModelID, "上下文压缩模型", func(string) string {
						return "未单独指定（压缩跟随主模型 / 后台摘要不回退主模型）"
					})
				})
			})
		})

		// ===== Group 3: Dedicated Decision Model (V2.15 Inline Inset Grouped Card) =====
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			sectionHeader("决策模型", func() {
				ui.Dynamic(func() {
					cfg := sh.App.AdminDecisionConfig.Get()
					if cfg != nil && cfg.Enabled && strings.TrimSpace(cfg.ModelID) != "" {
						statusPill("已启用 · "+decisionProtocolShortLabel(cfg.Protocol), activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
					} else if cfg != nil && strings.TrimSpace(cfg.ModelID) != "" {
						statusPill("已停用", mutedBadgeTextColor(), mutedBadgeBgColor())
					} else {
						statusPill("未启用", s.Palette.TextMuted, subtleFillColor())
					}
				})
			})

			ui.Text("专用于空闲话题路由判别（单次前向输出概率，超低延迟）；未启用时由已指定的记忆提取模型兼任，均未指定则自动跳过。").
				Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.45), s.Padding(0, 6))

			insetGroup(func() {
				// Segment A: Enable dedicated decision model switch row
				insetRow("启用独立决策模型", "开启后使用下方专用决策接口执行话题切段判断，不占用对话模型配额", false, func() {
					fairySwitch(decEnabled, "").Label("启用独立决策模型")
				})

				insetGroupDivider()

				// Segment B: Dedicated Decision API form
				ui.Column().Style(s.Width(s.Fill), s.Padding(14, 16), s.Gap(12)).Children(func() {
					// Row 1: Protocol format (full width)
					ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
						ui.Text("协议格式").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
						ui.SelectNamed(decProtocol, []string{
							string(protocol.DecisionProtocolOpenAI),
							string(protocol.DecisionProtocolSystemOne),
							string(protocol.DecisionProtocolGemini),
						}, func(v string) string {
							switch protocol.DecisionProtocol(v) {
							case protocol.DecisionProtocolSystemOne:
								return "System One (/v1/systemone · Jev / 阿里云百炼)"
							case protocol.DecisionProtocolGemini:
								return "Google Gemini Decisions (/v1beta/decisions)"
							default:
								return "OpenAI Decisions (/v1/decisions)"
							}
						}).Label("决策模型协议格式").Style(s.Width(s.Fill))
					})

					// Row 2: Base URL (full width, placeholder & System One hint driven by protocol only)
					ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
						ui.Text("Base URL").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
						ui.Dynamic(func() {
							proto := protocol.DecisionProtocol(strings.TrimSpace(decProtocol.Get()))
							ui.TextInput(decBaseURL).
								Placeholder(decisionProtocolDefaultBaseURL(proto)).
								Label("决策模型 Base URL").
								Style(s.Width(s.Fill))
							if proto == protocol.DecisionProtocolSystemOne {
								ui.Text("留空使用官方默认地址；阿里云百炼请填写 https://dashscope.aliyuncs.com/compatible-mode/v1").
									Style(s.FontSize(11), s.TextColor(textTertiaryColor()), s.LineHeight(1.35))
							}
						})
					})

					// Row 3: API Key (full width, masked password input, no clear button)
					ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
						ui.Text("API Key").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
						ui.Dynamic(func() {
							cfg := sh.App.AdminDecisionConfig.Get()
							ph := "输入 API Key"
							masked := ""
							if cfg != nil && cfg.HasAPIKey {
								ph = "已保存（留空保持不变）"
								masked = strings.TrimSpace(cfg.APIKeyMasked)
							}
							ui.TextInput(decAPIKey).
								Password(true).
								Placeholder(ph).
								Label("决策模型 API Key").
								Style(s.Width(s.Fill))
							if masked != "" {
								ui.Text(fmt.Sprintf("当前密钥：%s（留空保持不变；修改协议、Base URL 或内网开关后需重新填写）", masked)).
									Style(s.FontSize(11), s.TextColor(textTertiaryColor()), s.LineHeight(1.35), tnumAttr())
							}
						})
					})

					// Row 4: Two equal columns (Model ID + Input Price $/1M)
					ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Start), s.Wrap(true)).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
							ui.Text("模型 ID").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
							ui.Dynamic(func() {
								proto := protocol.DecisionProtocol(strings.TrimSpace(decProtocol.Get()))
								ui.TextInput(decModelID).
									Placeholder(decisionProtocolModelPlaceholder(proto)).
									Label("决策模型 ID").
									Style(s.Width(s.Fill))
							})
						})

						ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
							ui.Text("输入单价 ($/1M)").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
							ui.TextInput(decPriceUSD).
								Placeholder("0.10").
								Label("决策模型输入单价").
								Style(s.Width(s.Fill), tnumAttr())
							ui.Text("决策模型单次前向输出概率，无输出 Token 费用").
								Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.35))
						})
					})
				})

				insetGroupDivider()

				// Segment C: Allow private/local IP switch row
				insetRow("允许访问本地或内网地址", "开启后允许连接局域网或自建推理服务（如 http://10.x.x.x:8000/v1），仍自动拦截云元数据地址与重定向", false, func() {
					fairySwitch(decAllowPrivate, "").Label("允许决策模型访问本地或内网地址")
				})
			})

			// Inline test result banner (between insetGroup and bottom action bar)
			ui.Show(func() bool { return decTestOKNote.Get() != "" }, func() {
				ui.Box().Style(
					s.Width(s.Fill),
					s.Background(emeraldBadgeBgColor()),
					s.Radius(8),
					s.Padding(8, 12),
				).Children(func() {
					ui.Text(decTestOKNote).Style(
						s.FontSize(12),
						s.TextColor(emeraldBadgeTextColor()),
						s.LineHeight(1.45),
						tnumAttr(),
					)
				})
			})
			ui.Show(func() bool { return decTestErrNote.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), decTestErrNote)
			})

			// Bottom action bar: left save status + right [测试连接] [保存]
			ui.Row().Style(
				s.Width(s.Fill),
				s.PaddingTop(10),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(12),
			).Children(func() {
				ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Dynamic(func() {
						if errText := decSaveErrNote.Get(); errText != "" {
							ui.Text(errText).Style(s.FontSize(12), s.TextColor(s.Palette.Danger), s.LineHeight(1.4))
							return
						}
						if okText := decSavedNote.Get(); okText != "" {
							ui.Text(okText).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Success))
							return
						}
						ui.Box()
					})
				})

				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
					ui.ButtonBase().
						Label("测试连接").
						Disabled(func() bool { return decTesting.Get() || decSaving.Get() }).
						Style(
							s.Padding(6, 13),
							s.Radius(sh.PillRadius()),
							s.Background(elevatedSurfaceColor()),
							s.BorderWidth(1),
							s.BorderColor(btnBorderColor()),
							s.Hover(s.Background(hoverSurfaceColor())),
							s.Pressed(s.Scale(0.96)),
							s.Disabled(s.Opacity(0.55)),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
						).
						OnClick(func() {
							if decTesting.Peek() || decSaving.Peek() {
								return
							}
							decTestOKNote.Set("")
							decTestErrNote.Set("")
							decSavedNote.Set("")
							decSaveErrNote.Set("")

							modelID := strings.TrimSpace(decModelID.Peek())
							if modelID == "" {
								decTestErrNote.Set("请填写模型 ID")
								return
							}
							proto := protocol.DecisionProtocol(strings.TrimSpace(decProtocol.Peek()))
							if !proto.IsValid() {
								proto = protocol.DecisionProtocolOpenAI
							}
							allowPriv := decAllowPrivate.Peek()
							req := protocol.TestDecisionConfigRequest{
								Protocol:       proto,
								BaseURL:        strings.TrimSpace(decBaseURL.Peek()),
								APIKey:         strings.TrimSpace(decAPIKey.Peek()),
								ModelID:        modelID,
								AllowPrivateIP: &allowPriv,
							}
							decTestGen++
							myGen := decTestGen
							startUID := currentAccountID()
							sessCtx := sh.App.SessionContext()
							decTesting.Set(true)
							go func(r protocol.TestDecisionConfigRequest, gen uint64, uid string, reqCtx context.Context) {
								resp, err := sh.App.TestAdminDecisionConfig(reqCtx, r)
								sh.App.RunOnUI(func() {
									if !tabAlive.Load() || decTestGen != gen || currentAccountID() != uid {
										return
									}
									decTesting.Set(false)
									if err != nil {
										decTestErrNote.Set(formatAdminAPIError(err))
										return
									}
									if !resp.OK {
										msg := strings.TrimSpace(resp.Message)
										if msg == "" {
											msg = "连接失败：上游决策接口返回错误"
										}
										decTestErrNote.Set(msg)
										return
									}
									decTestOKNote.Set(fmt.Sprintf("✓ 连接正常（%d ms · 返回概率 %.2f）", resp.LatencyMs, resp.Probability))
								})
							}(req, myGen, startUID, sessCtx)
						}).
						Children(func() {
							ui.Dynamic(func() {
								lbl := "测试连接"
								if decTesting.Get() {
									lbl = "测试中…"
								}
								ui.Text(lbl).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
							})
						})

					ui.ButtonBase().
						Label("保存").
						Disabled(func() bool { return decSaving.Get() || decTesting.Get() }).
						Style(
							s.Padding(6.5, 15),
							s.Radius(sh.PillRadius()),
							s.Background(s.Palette.Accent),
							s.Hover(s.Background(s.Palette.AccentHover)),
							s.Pressed(s.Background(s.Palette.AccentPressed), s.Scale(0.96)),
							s.Disabled(s.Opacity(0.35)),
							ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
						).
						OnClick(func() {
							if decSaving.Peek() || decTesting.Peek() {
								return
							}
							decSavedNote.Set("")
							decSaveErrNote.Set("")

							enabled := decEnabled.Peek()
							modelID := strings.TrimSpace(decModelID.Peek())
							if enabled && modelID == "" {
								decSaveErrNote.Set("保存失败：请填写模型 ID")
								return
							}
							var priceInPtr *int64
							if rawPrice := strings.TrimSpace(decPriceUSD.Peek()); rawPrice != "" {
								priceIn, pErr := parseUSDPerMillionToMicros(rawPrice)
								if pErr != nil || priceIn < 0 {
									decSaveErrNote.Set("保存失败：输入单价必须为非负美元数值（$/1M）")
									return
								}
								priceInPtr = &priceIn
							}
							proto := protocol.DecisionProtocol(strings.TrimSpace(decProtocol.Peek()))
							if !proto.IsValid() {
								proto = protocol.DecisionProtocolOpenAI
							}
							req := protocol.UpdateDecisionConfigRequest{
								Enabled:          enabled,
								Protocol:         proto,
								BaseURL:          strings.TrimSpace(decBaseURL.Peek()),
								APIKey:           strings.TrimSpace(decAPIKey.Peek()),
								ModelID:          modelID,
								PriceInputMicros: priceInPtr,
								AllowPrivateIP:   decAllowPrivate.Peek(),
							}
							decSaveGen++
							myGen := decSaveGen
							startUID := currentAccountID()
							sessCtx := sh.App.SessionContext()
							decSaving.Set(true)
							go func(r protocol.UpdateDecisionConfigRequest, gen uint64, uid string, reqCtx context.Context) {
								_, err := sh.App.SaveAdminDecisionConfig(reqCtx, r)
								sh.App.RunOnUI(func() {
									if !tabAlive.Load() || decSaveGen != gen || currentAccountID() != uid {
										return
									}
									decSaving.Set(false)
									if err != nil {
										decSaveErrNote.Set("保存失败：" + formatAdminAPIError(err))
										return
									}
									lastDecDraftSnap.APIKey = ""
									decAPIKey.Set("")
									decSaveErrNote.Set("")
									decSavedNote.Set("已保存")
								})
							}(req, myGen, startUID, sessCtx)
						}).
						Children(func() {
							ui.Dynamic(func() {
								lbl := "保存"
								if decSaving.Get() {
									lbl = "保存中…"
								}
								ui.Text(lbl).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.AccentText))
							})
						})
				})
			})
		})

		// ===== Group 4: Global Embedding Model (isolated Inset Group + Modal) =====
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			sectionHeader("全局向量检索模型（Embedding）", nil)

			ui.Show(func() bool { return embSavedNote.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Success, subtleFillColor(), embSavedNote)
			})

			insetGroup(func() {
				ui.Dynamic(func() {
					cfg := sh.App.AdminEmbeddingConfig.Get()
					title := "未配置向量检索模型"
					sub := "点击右侧按钮配置全局语义检索向量模型"
					enabled := false
					if cfg != nil && (strings.TrimSpace(cfg.DisplayName) != "" || strings.TrimSpace(cfg.ProviderModelID) != "") {
						title = strings.TrimSpace(cfg.DisplayName)
						if title == "" {
							title = strings.TrimSpace(cfg.ProviderModelID)
						}
						enabled = cfg.Enabled
						parts := []string{providerLabel(protocol.ModelProvider(cfg.Provider))}
						if strings.TrimSpace(cfg.ProviderModelID) != "" {
							parts = append(parts, cfg.ProviderModelID)
						}
						if cfg.Dimensions > 0 {
							parts = append(parts, fmt.Sprintf("%d 维", cfg.Dimensions))
						}
						parts = append(parts, fmt.Sprintf("%s / 1M", formatUSDMicros(cfg.PriceInputMicros)))
						if cfg.HasAPIKey && strings.TrimSpace(cfg.APIKeyMasked) != "" {
							parts = append(parts, "密钥 "+cfg.APIKeyMasked)
						}
						sub = strings.Join(parts, " · ")
					}

					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(14, 16),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(12),
					).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
								ui.Text(title).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), s.SingleLine(true))
								if enabled {
									statusPill("已启用", activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
								} else {
									statusPill("未启用", s.Palette.TextMuted, subtleFillColor())
								}
							})
							ui.Text(sub).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), tnumAttr())
						})
						ghostActionBtn(sh, "编辑配置…", openEmbModal)
					})
				})
			})
		})
	})

	// === Delete Chat Model Confirmation Dialog (dynamic warning for active or bg-referenced models) ===
	deleteMsg := func() string {
		m := pendingDeleteModel.Get()
		if m == nil {
			return "删除后该模型将从可用列表移除。确认继续删除吗？"
		}
		if m.IsEnabled {
			return "当前模型正在作为全站主对话模型使用。请先启用其他对话模型后再删除当前主模型（继续提交将触发服务端 409 冲突保护）。"
		}
		if cfg := sh.App.AdminSettings.Get(); cfg != nil {
			var hits []string
			if cfg.ExtractModelID != nil && strings.TrimSpace(*cfg.ExtractModelID) == m.ID {
				hits = append(hits, "记忆提取模型")
			}
			if cfg.ContextCompactModelID != nil && strings.TrimSpace(*cfg.ContextCompactModelID) == m.ID {
				hits = append(hits, "上下文压缩模型")
			}
			if len(hits) > 0 {
				return fmt.Sprintf("该模型正被「辅助模型」中的%s引用，请先切换或清空对应槽位后再删除（直接删除将被服务端拦截）。", strings.Join(hits, "、"))
			}
		}
		return fmt.Sprintf("确认删除模型「%s」？删除后无法恢复。", m.DisplayName)
	}
	platformAlertDialog(
		sh,
		deleteConfirmOpen,
		"删除对话模型？",
		deleteMsg,
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认删除",
			Destructive: true,
			OnClick: func() {
				m := pendingDeleteModel.Peek()
				if m == nil {
					return
				}
				errMsg.Set("")
				startUID := currentAccountID()
				sessCtx := sh.App.SessionContext()
				go func(id, uid string, reqCtx context.Context) {
					if err := sh.App.DeleteAdminModel(reqCtx, id); err != nil {
						sh.App.RunOnUI(func() {
							if !tabAlive.Load() || currentAccountID() != uid {
								return
							}
							errMsg.Set(formatAdminAPIError(err))
						})
						return
					}
					refreshAdminAndUserModels(reqCtx, sh)
				}(m.ID, startUID, sessCtx)
			},
		},
	)

	// === Unified Add / Edit Chat Model Modal (480px) ===
	ui.Dialog(modalOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(480, 620))

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text(func() string {
				if modalMode.Get() == "edit" {
					return "编辑对话模型"
				}
				return "添加对话模型"
			}).Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			renderIconButton(sh, "关闭弹窗", "关闭", "xmark", svgClose, 13, false, func() {
				modalOpen.Set(false)
			})
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(470)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(2, 0)).Children(func() {
				// 1. Top Connection Subbox (Provider + Base URL + API Key + 拉取模型)
				insetSubbox(func() {
					ui.Dynamic(func() {
						if modalMode.Get() == "edit" {
							prov := modelProviderFromIndex(providerIdx.Get())
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
								ui.Text("供应商").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
								statusPill(providerLabel(prov), s.Palette.Text, elevatedSurfaceColor())
							})
							return
						}
						ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
							ui.Text("供应商").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
							ui.Segmented(providerIdx, "Anthropic", "OpenAI 兼容", "Gemini").
								Label("供应商").
								Style(s.Width(s.Fill))
						})
					})

					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("Base URL").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
							ui.Text(func() string {
								return "默认：" + providerDefaultBaseURL(modelProviderFromIndex(providerIdx.Get()))
							}).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), s.SingleLine(true))
						})
						ui.TextInput(baseURL).
							Placeholder("留空使用官方默认地址").
							Label("Base URL").
							Style(s.Width(s.Fill))
					})

					ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("API Key").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
							ui.Show(func() bool { return modalMode.Get() == "edit" && editHasAPIKey.Get() }, func() {
								ui.Text(func() string {
									if m := editAPIKeyMasked.Get(); m != "" {
										return "已保存 " + m + "（留空保持不变）"
									}
									return "已保存（留空保持不变）"
								}).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr())
							})
						})
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
							ui.TextInput(apiKey).
								Password(true).
								Placeholder("输入 API Key（编辑态留空保持不变）").
								Label("API Key").
								Style(s.Grow(1), s.MinWidth(0))

							discoverBtn := ui.ButtonBase().
								Label("拉取模型").
								Disabled(discoverLoading).
								Style(
									s.Padding(6.5, 12),
									s.Radius(sh.ControlRadius()),
									s.Background(elevatedSurfaceColor()),
									s.BorderWidth(1),
									s.BorderColor(btnBorderColor()),
									s.Hover(s.Background(hoverSurfaceColor())),
									s.Disabled(s.Opacity(0.5)),
									s.NoShrink(true),
								).
								OnClick(triggerDiscoverModels).
								Children(func() {
									ui.Text(func() string {
										if discoverLoading.Get() {
											return "拉取中…"
										}
										return "拉取模型"
									}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
								})
							_ = discoverBtn
						})
					})

					ui.Show(func() bool { return discoverErr.Get() != "" }, func() {
						flatInlineNoticeSig(memoryWarnColor(), warnSoftColor(), discoverErr)
					})
				})

				// 2. Model ID Selection (Discovered Select + One-Click Manual Input Fallback)
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("模型 ID").Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
						ui.Dynamic(func() {
							hasDiscovered := len(discoveredModels.Get()) > 0
							if !hasDiscovered {
								return
							}
							if manualModelMode.Get() {
								textLinkBtn("选择已拉取模型", s.Palette.Accent, func() {
									manualModelMode.Set(false)
								})
							} else {
								textLinkBtn("手动输入模型 ID", s.Palette.Accent, func() {
									manualModelMode.Set(true)
								})
							}
						})
					})

					ui.Dynamic(func() {
						dms := discoveredModels.Get()
						if !manualModelMode.Get() && len(dms) > 0 {
							ids := make([]string, 0, len(dms))
							labels := make(map[string]string, len(dms))
							for _, dm := range dms {
								ids = append(ids, dm.ID)
								if strings.TrimSpace(dm.DisplayName) != "" && dm.DisplayName != dm.ID {
									labels[dm.ID] = fmt.Sprintf("%s (%s)", dm.DisplayName, dm.ID)
								} else {
									labels[dm.ID] = dm.ID
								}
							}
							ui.SelectNamed(selectedDiscoveredID, ids, func(v string) string {
								if l, ok := labels[v]; ok {
									return l
								}
								return v
							}).Label("已拉取模型").Style(s.Width(s.Fill))
							return
						}

						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
							inp := ui.TextInput(modelID).
								Placeholder("例如：claude-sonnet-4-20250514 或 gpt-4o-mini").
								OnSubmit(func() {
									triggerCatalogLookup(modelProviderFromIndex(providerIdx.Peek()), modelID.Peek(), false)
								}).
								Label("模型 ID").
								Style(s.Grow(1), s.MinWidth(0))
							inp.OnFocusLeave(func() {
								triggerCatalogLookup(modelProviderFromIndex(providerIdx.Peek()), modelID.Peek(), false)
							})
							ghostActionBtn(sh, "查询参数", func() {
								triggerCatalogLookup(modelProviderFromIndex(providerIdx.Peek()), modelID.Peek(), true)
							}).Label("查询模型参数")
						})
					})
				})

				// 3. models.dev Lookup Summary & Collapsible Manual Parameter Tuning
				ui.Show(lookupLoading, func() {
					flatInlineNotice(s.Palette.TextMuted, insetGroupBgColor(), "正在查询模型参数…")
				})

				ui.Show(func() bool { return !lookupLoading.Get() && lookupMatched.Get() }, func() {
					insetSubbox(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("模型参数摘要").Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
							ui.ButtonBase().
								Label("切换手动微调参数").
								Style(s.Padding(2, 6), s.Radius(6), s.Hover(s.Background(insetRowHoverColor()))).
								OnClick(func() {
									tuningExpanded.Set(!tuningExpanded.Peek())
								}).
								Children(func() {
									ui.Text(func() string {
										if tuningExpanded.Get() {
											return "收起微调 ▾"
										}
										return "手动微调参数 ▸"
									}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
								})
						})

						ui.Text(func() string {
							cwVal, _ := strconv.Atoi(strings.TrimSpace(ctxWindow.Get()))
							moVal, _ := strconv.Atoi(strings.TrimSpace(maxOut.Get()))
							toolTxt := "不支持工具调用"
							if supportsTools.Get() {
								toolTxt = "支持工具调用"
							}
							visionTxt := "不支持看图"
							if supportsVision.Get() {
								visionTxt = "支持看图"
							}
							return fmt.Sprintf(
								"上下文 %s · 最大输出 %s · 输入 $%s / 输出 $%s / 缓存读 $%s / 缓存写 $%s (per 1M) · %s · %s",
								formatContextTokens(cwVal),
								formatContextTokens(moVal),
								strings.TrimSpace(pInUSD.Get()),
								strings.TrimSpace(pOutUSD.Get()),
								strings.TrimSpace(pCRUSD.Get()),
								strings.TrimSpace(pCWUSD.Get()),
								toolTxt,
								visionTxt,
							)
						}).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.LineHeight(1.5), tnumAttr())
					})
				})

				ui.Show(func() bool { return !lookupLoading.Get() && !lookupMatched.Get() && lookupMessage.Get() != "" }, func() {
					flatInlineNoticeSig(memoryWarnColor(), warnSoftColor(), lookupMessage)
				})

				ui.Show(func() bool { return !lookupLoading.Get() && !lookupMatched.Get() && !tuningExpanded.Get() }, func() {
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
						textLinkBtn("手动微调参数 ▸", s.Palette.Accent, func() {
							tuningExpanded.Set(true)
						})
					})
				})

				ui.Show(tuningExpanded, func() {
					insetSubbox(func() {
						ui.Text("手动微调参数").Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))

						ui.Field("展示名称（可选）", func() {
							ui.TextInput(displayName).Placeholder("留空默认使用模型 ID").Label("展示名称").Style(s.Width(s.Fill))
						})

						ui.Show(func() bool { return modelProviderFromIndex(providerIdx.Get()) == protocol.ProviderOpenAICompat }, func() {
							ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
								ui.Field("接口协议", func() {
									ui.SelectNamed(apiFormat, model.ModelAPIFormatOptionValues(), model.ModelAPIFormatOptionLabel).
										Label("选择接口协议").
										Style(s.Width(s.Fill))
								})
								ui.Text(model.ModelAPIFormatHelperText).Style(
									s.FontSize(11),
									s.TextColor(textTertiaryColor()),
									s.LineHeight(1.4),
								)
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field("上下文窗口", func() {
									ui.TextInput(ctxWindow).Label("上下文窗口").Style(s.Width(s.Fill), tnumAttr())
								})
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field("最大输出", func() {
									ui.TextInput(maxOut).Label("最大输出").Style(s.Width(s.Fill), tnumAttr())
								})
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field("输入单价 ($/1M)", func() {
									ui.TextInput(pInUSD).Label("输入单价").Style(s.Width(s.Fill), tnumAttr())
								})
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field("输出单价 ($/1M)", func() {
									ui.TextInput(pOutUSD).Label("输出单价").Style(s.Width(s.Fill), tnumAttr())
								})
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field("缓存读取 ($/1M)", func() {
									ui.TextInput(pCRUSD).Label("缓存读取").Style(s.Width(s.Fill), tnumAttr())
								})
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field("缓存写入 ($/1M)", func() {
									ui.TextInput(pCWUSD).Label("缓存写入").Style(s.Width(s.Fill), tnumAttr())
								})
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("支持工具调用").Style(s.FontSize(12.5), s.TextColor(s.Palette.Text))
							fairySwitch(supportsTools, "").Label("支持工具调用")
						})
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("支持图片输入").Style(s.FontSize(12.5), s.TextColor(s.Palette.Text))
							fairySwitch(supportsVision, "").Label("支持图片输入")
						})
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text("支持提示词缓存").Style(s.FontSize(12.5), s.TextColor(s.Palette.Text))
							fairySwitch(supportsCaching, "").Label("支持提示词缓存")
						})
						ui.Field("环境变量 Key 引用（可选）", func() {
							ui.TextInput(apiKeyRef).Placeholder("例如：ANTHROPIC_API_KEY").Label("API Key Ref").Style(s.Width(s.Fill))
						})
					})
				})

				ui.Show(func() bool { return modalErr.Get() != "" }, func() {
					flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), modalErr)
				})
			})
		})

		// Footer: Left activate checkbox + Right platform-ordered Cancel / Save
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(10),
			s.MarginTop(8),
		).Children(func() {
			lockActivate := func() bool {
				if modalMode.Get() == "edit" && editingWasActive.Get() {
					return true
				}
				if modalMode.Get() == "create" {
					n := 0
					for _, m := range sh.App.AdminModels.Get() {
						if m.Provider != protocol.ProviderEmbedding {
							n++
						}
					}
					return n == 0
				}
				return false
			}
			ui.Checkbox(activateOnSave, "保存后立即设为当前主对话模型").
				Disabled(lockActivate)

			saveDisabled := func() bool {
				return modalSaving.Get() || strings.TrimSpace(modelID.Get()) == ""
			}
			onSave := func() {
				if modalSaving.Peek() {
					return
				}
				pmID := strings.TrimSpace(modelID.Peek())
				if pmID == "" {
					modalErr.Set("请填写模型 ID")
					return
				}
				dn := strings.TrimSpace(displayName.Peek())
				if dn == "" {
					dn = pmID
				}
				cw := 128000
				if raw := strings.TrimSpace(ctxWindow.Peek()); raw != "" {
					v, err := strconv.Atoi(raw)
					if err != nil || v <= 0 {
						modalErr.Set("上下文窗口必须为正整数")
						return
					}
					cw = v
				}
				mo := 4096
				if raw := strings.TrimSpace(maxOut.Peek()); raw != "" {
					v, err := strconv.Atoi(raw)
					if err != nil || v <= 0 {
						modalErr.Set("最大输出必须为正整数")
						return
					}
					mo = v
				}
				inM, err := parseUSDPerMillionToMicros(pInUSD.Peek())
				if err != nil {
					modalErr.Set("输入单价必须为非负美元数值")
					return
				}
				outM, err := parseUSDPerMillionToMicros(pOutUSD.Peek())
				if err != nil {
					modalErr.Set("输出单价必须为非负美元数值")
					return
				}
				crM, err := parseUSDPerMillionToMicros(pCRUSD.Peek())
				if err != nil {
					modalErr.Set("缓存读取单价必须为非负美元数值")
					return
				}
				cwM, err := parseUSDPerMillionToMicros(pCWUSD.Peek())
				if err != nil {
					modalErr.Set("缓存写入单价必须为非负美元数值")
					return
				}

				modalErr.Set("")
				modalSaving.Set(true)
				mySaveGen := modalGen
				startUID := currentAccountID()
				sessCtx := sh.App.SessionContext()
				mode := modalMode.Peek()
				prov := modelProviderFromIndex(providerIdx.Peek())
				resolvedAPIFormat := string(model.ResolveModelAPIFormat(prov, apiFormat.Peek()))
				trimmedKey := strings.TrimSpace(apiKey.Peek())
				trimmedKeyRef := strings.TrimSpace(apiKeyRef.Peek())
				trimmedBaseURL := strings.TrimSpace(baseURL.Peek())
				wantActive := activateOnSave.Peek()
				tools := supportsTools.Peek()
				caching := supportsCaching.Peek()
				cachingTouched := supportsCachingTouched
				cachingFromCatalog := supportsCachingFromCatalog
				vision := supportsVision.Peek()

				if mode == "edit" {
					mid := editingID.Peek()
					wasActive := editingWasActive.Peek()
					apiFmtVal := resolvedAPIFormat
					req := protocol.UpdateModelRequest{
						DisplayName:           &dn,
						ProviderModelID:       &pmID,
						APIFormat:             &apiFmtVal,
						BaseURL:               &trimmedBaseURL,
						APIKeyRef:             &trimmedKeyRef,
						SupportsTools:         &tools,
						SupportsCaching:       &caching,
						SupportsVision:        &vision,
						ContextWindow:         &cw,
						MaxOutputTokens:       &mo,
						PriceInputMicros:      &inM,
						PriceCacheWriteMicros: &cwM,
						PriceCacheReadMicros:  &crM,
						PriceOutputMicros:     &outM,
					}
					if trimmedKey != "" {
						req.APIKey = &trimmedKey
					}
					if wantActive && !wasActive {
						t := true
						req.IsEnabled = &t
						req.IsDefault = &t
					}
					go func(id string, p protocol.ModelProvider, r protocol.UpdateModelRequest, gen uint64, uid string, reqCtx context.Context) {
						if _, err := sh.App.UpdateAdminModel(reqCtx, id, p, r); err != nil {
							sh.App.RunOnUI(func() {
								if !tabAlive.Load() || !modalOpen.Peek() || modalGen != gen || currentAccountID() != uid {
									return
								}
								modalSaving.Set(false)
								modalErr.Set(formatAdminAPIError(err))
							})
							return
						}
						refreshAdminAndUserModels(reqCtx, sh)
						sh.App.RunOnUI(func() {
							if !tabAlive.Load() || !modalOpen.Peek() || modalGen != gen || currentAccountID() != uid {
								return
							}
							modalSaving.Set(false)
							modalOpen.Set(false)
						})
					}(mid, prov, req, mySaveGen, startUID, sessCtx)
					return
				}

				var bURLPtr *string
				if trimmedBaseURL != "" {
					bURLPtr = &trimmedBaseURL
				}
				req := protocol.CreateModelRequest{
					Provider:              prov,
					ProviderModelID:       pmID,
					APIFormat:             resolvedAPIFormat,
					BaseURL:               bURLPtr,
					APIKey:                trimmedKey,
					APIKeyRef:             trimmedKeyRef,
					DisplayName:           dn,
					SupportsTools:         tools,
					SupportsCaching:       model.ResolveCreateSupportsCaching(caching, cachingTouched, cachingFromCatalog),
					SupportsVision:        vision,
					ContextWindow:         cw,
					MaxOutputTokens:       mo,
					PriceInputMicros:      inM,
					PriceCacheWriteMicros: cwM,
					PriceCacheReadMicros:  crM,
					PriceOutputMicros:     outM,
					IsDefault:             wantActive,
					IsEnabled:             wantActive,
				}
				go func(r protocol.CreateModelRequest, gen uint64, uid string, reqCtx context.Context) {
					if _, err := sh.App.CreateAdminModel(reqCtx, r); err != nil {
						sh.App.RunOnUI(func() {
							if !tabAlive.Load() || !modalOpen.Peek() || modalGen != gen || currentAccountID() != uid {
								return
							}
							modalSaving.Set(false)
							modalErr.Set(formatAdminAPIError(err))
						})
						return
					}
					refreshAdminAndUserModels(reqCtx, sh)
					sh.App.RunOnUI(func() {
						if !tabAlive.Load() || !modalOpen.Peek() || modalGen != gen || currentAccountID() != uid {
							return
						}
						modalSaving.Set(false)
						modalOpen.Set(false)
					})
				}(req, mySaveGen, startUID, sessCtx)
			}

			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
				if sh != nil && !sh.IsMacOS() {
					primaryActionBtn(sh, "保存", saveDisabled, onSave)
					ghostActionBtn(sh, "取消", func() { modalOpen.Set(false) })
				} else {
					ghostActionBtn(sh, "取消", func() { modalOpen.Set(false) })
					primaryActionBtn(sh, "保存", saveDisabled, onSave)
				}
			})
		})
	})

	// === Global Embedding Edit Modal (480px) ===
	ui.Dialog(embModalOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(480, 580))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("配置全局向量检索模型（Embedding）").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			renderIconButton(sh, "关闭向量模型弹窗", "关闭", "xmark", svgClose, 13, false, func() {
				embModalOpen.Set(false)
			})
		})

		ui.ScrollView().Style(s.Width(s.Fill), s.MaxHeight(430)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(2, 0)).Children(func() {
				insetSubbox(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						ui.Text("启用向量检索").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
						fairySwitch(embEnabled, "").Label("启用全局向量检索模型")
					})

					ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Field("服务商", func() {
								ui.SelectNamed(embProvider, []string{
									string(protocol.ProviderOpenAICompat),
									string(protocol.ProviderGemini),
								}, func(v string) string {
									return providerLabel(protocol.ModelProvider(v))
								}).Label("向量服务商").Style(s.Width(s.Fill))
							})
						})
						ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Field("向量模型名", func() {
								ui.TextInput(embModelID).Placeholder("text-embedding-3-small").Label("向量模型名").Style(s.Width(s.Fill))
							})
						})
					})

					ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Field("展示名称", func() {
								ui.TextInput(embDisplayName).Placeholder("OpenAI Embedding 3 Small").Label("向量展示名称").Style(s.Width(s.Fill))
							})
						})
						ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Field("Base URL", func() {
								ui.TextInput(embBaseURL).Placeholder("https://api.openai.com/v1").Label("向量 Base URL").Style(s.Width(s.Fill))
							})
						})
					})

					ui.Field("API Key", func() {
						ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
							ui.TextInput(embAPIKey).Password(true).Placeholder("已保存（留空保持不变）").Label("向量 API Key").Style(s.Width(s.Fill))
							ui.Dynamic(func() {
								cfg := sh.App.AdminEmbeddingConfig.Get()
								if cfg != nil && cfg.HasAPIKey && cfg.APIKeyMasked != "" {
									ui.Textf("当前密钥：%s（留空不修改）", cfg.APIKeyMasked).Style(
										s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr(),
									)
								}
							})
						})
					})

					ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Field("向量维度", func() {
								ui.TextInput(embDimensions).Placeholder("1536").Label("向量维度").Style(s.Width(s.Fill), tnumAttr())
							})
						})
						ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
							ui.Field("输入单价 ($/1M)", func() {
								ui.TextInput(embPriceUSD).Placeholder("0.13").Label("向量输入单价").Style(s.Width(s.Fill), tnumAttr())
							})
						})
					})
				})

				ui.Show(func() bool { return isEmbeddingSwitched(true) }, func() {
					flatInlineNotice(s.Palette.Warning, warnSoftColor(), embeddingSwitchWarningText)
				})
				ui.Show(func() bool { return embErr.Get() != "" }, func() {
					flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), embErr)
				})
			})
		})

		dialogFooter(sh,
			func() { ghostActionBtn(sh, "取消", func() { embModalOpen.Set(false) }) },
			func() {
				primaryActionBtn(sh, "保存向量模型配置", embSaving, func() {
					if isEmbeddingSwitched(false) {
						embSwitchConfirmOpen.Set(true)
						return
					}
					commitEmbeddingSave(false)
				})
			},
		)
	})

	// Confirm AlertDialog when switching an existing embedding provider/model/dimensions
	platformAlertDialog(
		sh,
		embSwitchConfirmOpen,
		"确认切换全局向量检索模型？",
		embeddingSwitchWarningText+"。确认继续保存新配置吗？",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label: "确认保存",
			OnClick: func() {
				commitEmbeddingSave(true)
			},
		},
	)
}

func renderAdminUsersTab(sh *ShellUI) {
	statusIdx := ui.NewSignal(0) // 0=全部, 1=待审核, 2=已激活, 3=已停用, 4=已拒绝
	searchQuery := ui.NewSignal("")
	actionErr := ui.NewSignal("")

	rejectConfirmOpen := ui.NewSignal(false)
	disableConfirmOpen := ui.NewSignal(false)
	targetUser := ui.NewSignalFunc[*protocol.UserDTO](nil, nil)

	// 380px Centered One-Time Reset Code Modal
	resetModalOpen := ui.NewSignal(false)
	resetModalUser := ui.NewSignalFunc[*protocol.UserDTO](nil, nil)
	resetModalLoading := ui.NewSignal(false)
	resetModalCode := ui.NewSignal("")
	resetModalExpires := ui.NewSignal("")
	resetModalErr := ui.NewSignal("")
	resetModalCopied := ui.NewSignal(false)
	var resetGen uint64

	resetModalInit := false
	ui.Watch(resetModalOpen.Get, func(on, _ bool) {
		if !resetModalInit {
			resetModalInit = true
			return
		}
		if !on {
			resetGen++
			resetModalLoading.Set(false)
			resetModalCode.Set("")
			resetModalExpires.Set("")
			resetModalErr.Set("")
			resetModalCopied.Set(false)
		}
	})

	openResetCodeModal := func(usr protocol.UserDTO) {
		cp := usr
		resetGen++
		myGen := resetGen
		resetModalUser.Set(&cp)
		resetModalCode.Set("")
		resetModalExpires.Set("")
		resetModalErr.Set("")
		resetModalCopied.Set(false)
		resetModalLoading.Set(true)
		resetModalOpen.Set(true)

		go func(id string, gen uint64) {
			resp, err := sh.App.Client.AdminGenerateResetCode(context.Background(), id)
			sh.App.RunOnUI(func() {
				if !resetModalOpen.Peek() || resetGen != gen {
					return
				}
				resetModalLoading.Set(false)
				if err != nil {
					resetModalErr.Set(formatAdminAPIError(err))
					return
				}
				resetModalCode.Set(resp.Code)
				resetModalExpires.Set(formatShortTime(resp.ExpiresAt))
			})
		}(usr.ID, myGen)
	}

	refreshUsers := func() {
		sessCtx := sh.App.SessionContext()
		go func() { _ = sh.App.LoadAdminAll(sessCtx) }()
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(20)).Children(func() {
		ui.Text("用户").Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		// Top toolbar: Segmented status filter + search input (0 full-width lines)
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12), s.Wrap(true)).Children(func() {
			ui.Segmented(statusIdx, "全部", "待审核", "已激活", "已停用", "已拒绝").
				Label("用户状态筛选").
				Style(s.MaxWidth(420))
			ui.TextInput(searchQuery).
				Placeholder("搜索昵称或邮箱…").
				Label("搜索用户").
				Style(s.Width(220))
		})

		ui.Show(func() bool { return actionErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), actionErr)
		})

		// User list inside single macOS Inset Group with 16px-indented dividers
		insetGroup(func() {
			ui.Dynamic(func() {
				users := sh.App.AdminUsers.Get()
				idx := statusIdx.Get()
				query := strings.ToLower(strings.TrimSpace(searchQuery.Get()))
				filterKeys := []string{"all", "pending", "active", "disabled", "rejected"}
				f := filterKeys[0]
				if idx >= 0 && idx < len(filterKeys) {
					f = filterKeys[idx]
				}

				var list []protocol.UserDTO
				for _, u := range users {
					if f != "all" && string(u.Status) != f {
						continue
					}
					if query != "" &&
						!strings.Contains(strings.ToLower(u.Nickname), query) &&
						!strings.Contains(strings.ToLower(u.Email), query) {
						continue
					}
					list = append(list, u)
				}
				if len(list) == 0 {
					ui.Row().Style(s.Width(s.Fill), s.Padding(28, 16), s.Justify(s.Center)).Children(func() {
						ui.Text("当前筛选条件下暂无用户").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
					})
					return
				}

				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					for i, item := range list {
						usr := item
						if i > 0 {
							insetGroupDivider()
						}
						ui.Row().Style(
							s.Width(s.Fill),
							s.Padding(13, 16),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Gap(12),
							s.Hover(s.Background(insetRowHoverColor())),
							ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
						).Children(func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(11), s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Box().Style(
									s.Size(34),
									s.Radius(999),
									s.Background(subtleFillColor()),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.NoShrink(true),
								).Children(func() {
									ui.Text(userAvatarInitial(usr.Nickname, usr.Email)).Style(
										s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text),
									)
								})

								ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
									ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
										if usr.Status == protocol.UserStatusPending {
											statusDot(s.Palette.Warning).Label("待审核")
										}
										ui.Text(usr.Nickname).Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
										if usr.Role.IsAdmin() {
											statusPill(roleLabel(usr.Role), s.Palette.TextMuted, subtleFillColor())
										}
										// Exception states only (no redundant "已激活" pill)
										if usr.Status == protocol.UserStatusDisabled || usr.Status == protocol.UserStatusRejected {
											statusPill(userStatusLabel(usr.Status), s.Palette.Danger, dangerSoftColor())
										}
									})
									meta := usr.Email
									if strings.TrimSpace(usr.SignupNote) != "" {
										meta += " · 「" + usr.SignupNote + "」"
									}
									ui.Text(meta).Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.SingleLine(true))
								})
							})

							ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
								switch usr.Status {
								case protocol.UserStatusPending:
									ghostActionBtn(sh, "拒绝", func() {
										cp := usr
										targetUser.Set(&cp)
										rejectConfirmOpen.Set(true)
									})
									primaryActionBtn(sh, "通过", nil, func() {
										go func() {
											if _, err := sh.App.Client.AdminApproveUser(context.Background(), usr.ID); err != nil {
												sh.App.RunOnUI(func() { actionErr.Set(formatAdminAPIError(err)) })
												return
											}
											refreshUsers()
										}()
									})
								case protocol.UserStatusActive:
									ghostActionBtn(sh, "重置口令…", func() {
										openResetCodeModal(usr)
									})
									if usr.Role != protocol.RoleOwner {
										dangerSoftBtn(sh, "停用", func() {
											cp := usr
											targetUser.Set(&cp)
											disableConfirmOpen.Set(true)
										})
									}
								case protocol.UserStatusDisabled:
									primaryActionBtn(sh, "恢复启用", nil, func() {
										go func() {
											if _, err := sh.App.Client.AdminRestoreUser(context.Background(), usr.ID); err != nil {
												sh.App.RunOnUI(func() { actionErr.Set(formatAdminAPIError(err)) })
												return
											}
											refreshUsers()
										}()
									})
								case protocol.UserStatusRejected:
									primaryActionBtn(sh, "恢复通过", nil, func() {
										go func() {
											if _, err := sh.App.Client.AdminRestoreUser(context.Background(), usr.ID); err != nil {
												sh.App.RunOnUI(func() { actionErr.Set(formatAdminAPIError(err)) })
												return
											}
											refreshUsers()
										}()
									})
								}
							})
						})
					}
				})
			})
		})
	})

	// 380px Centered One-Time Reset Code Modal
	ui.Dialog(resetModalOpen, func(el ui.Element) {
		el.Style(modalPanelStyle(380, 340))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			ui.Text("一次性重置口令").Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			renderIconButton(sh, "关闭重置口令弹窗", "关闭", "xmark", svgClose, 13, false, func() {
				resetModalOpen.Set(false)
			})
		})

		ui.Dynamic(func() {
			u := resetModalUser.Get()
			if u != nil {
				ui.Textf("目标账号：%s（%s）", u.Nickname, u.Email).Style(
					s.FontSize(12.5), s.TextColor(s.Palette.TextMuted),
				)
			}

			if resetModalLoading.Get() {
				ui.Row().Style(s.Width(s.Fill), s.Padding(20, 0), s.Justify(s.Center)).Children(func() {
					ui.Text("正在生成一次性重置口令…").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
				})
				return
			}

			if em := resetModalErr.Get(); em != "" {
				flatInlineNotice(s.Palette.Danger, dangerSoftColor(), em)
				return
			}

			code := resetModalCode.Get()
			exp := resetModalExpires.Get()
			if code != "" {
				insetSubbox(func() {
					ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(6, 0)).Children(func() {
						ui.Text(code).Selectable().Style(
							s.FontSize(20),
							s.FontWeight(s.Semibold),
							s.TextColor(s.Palette.Text),
							tnumAttr(),
						)
						if exp != "" {
							ui.Textf("单次有效 · 有效期至 %s", exp).Style(
								s.FontSize(11.5), s.TextColor(textTertiaryColor()), tnumAttr(),
							)
						}
					})
				})
				ui.Show(resetModalCopied, func() {
					ui.Text("已复制口令到剪贴板").Style(s.FontSize(12), s.TextColor(s.Palette.Success))
				})
			}
		})

		dialogFooter(sh,
			func() {
				ui.Show(func() bool { return resetModalCode.Get() != "" }, func() {
					ghostActionBtn(sh, "复制口令", func() {
						if cur := ui.Current(); cur != nil {
							cur.Clipboard().SetText(resetModalCode.Peek())
						}
						resetModalCopied.Set(true)
					})
				})
			},
			func() {
				primaryActionBtn(sh, "完成", nil, func() {
					resetModalOpen.Set(false)
				})
			},
		)
	})

	// Secondary confirmation for Rejecting a pending user
	platformAlertDialog(
		sh,
		rejectConfirmOpen,
		"拒绝该注册申请？",
		"拒绝后该用户将无法进入 Fairy，后续可在「已拒绝」列表中随时恢复通过。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认拒绝",
			Destructive: true,
			OnClick: func() {
				u := targetUser.Peek()
				if u == nil {
					return
				}
				go func(id string) {
					if _, err := sh.App.Client.AdminRejectUser(context.Background(), id); err != nil {
						sh.App.RunOnUI(func() { actionErr.Set(formatAdminAPIError(err)) })
						return
					}
					refreshUsers()
				}(u.ID)
			},
		},
	)

	// Secondary confirmation for Disabling an active user
	platformAlertDialog(
		sh,
		disableConfirmOpen,
		"停用该用户账号？",
		"停用后该用户将被立即登出并撤销令牌，停用期间无法登录或对话。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "确认停用",
			Destructive: true,
			OnClick: func() {
				u := targetUser.Peek()
				if u == nil {
					return
				}
				go func(id string) {
					if _, err := sh.App.Client.AdminDisableUser(context.Background(), id); err != nil {
						sh.App.RunOnUI(func() { actionErr.Set(formatAdminAPIError(err)) })
						return
					}
					refreshUsers()
				}(u.ID)
			},
		},
	)
}

func webSearchProviderOptionLabel(v string) string {
	switch protocol.WebSearchProvider(v) {
	case protocol.WebSearchProviderBrave:
		return "Brave"
	case protocol.WebSearchProviderSerper:
		return "Serper"
	case protocol.WebSearchProviderSearXNG:
		return "SearXNG（自托管）"
	default:
		return "Tavily（默认推荐）"
	}
}

func webSearchProviderShortLabel(p protocol.WebSearchProvider) string {
	switch p {
	case protocol.WebSearchProviderBrave:
		return "Brave"
	case protocol.WebSearchProviderSerper:
		return "Serper"
	case protocol.WebSearchProviderSearXNG:
		return "SearXNG"
	default:
		return "Tavily"
	}
}

func currentWebSearchConfig(sh *ShellUI, peek bool) *protocol.WebSearchConfigDTO {
	if sh == nil || sh.App == nil {
		return nil
	}
	var cfg *protocol.WebSearchConfigDTO
	if peek {
		if sh.App.AdminWebSearchConfig != nil {
			cfg = sh.App.AdminWebSearchConfig.Peek()
		}
		if cfg == nil && sh.App.AdminSettings != nil {
			if st := sh.App.AdminSettings.Peek(); st != nil {
				cfg = st.WebSearch
			}
		}
	} else {
		if sh.App.AdminWebSearchConfig != nil {
			cfg = sh.App.AdminWebSearchConfig.Get()
		}
		if cfg == nil && sh.App.AdminSettings != nil {
			if st := sh.App.AdminSettings.Get(); st != nil {
				cfg = st.WebSearch
			}
		}
	}
	return cfg
}

func isWebSearchConfigured(cfg *protocol.WebSearchConfigDTO) bool {
	if cfg == nil {
		return false
	}
	if cfg.Provider == protocol.WebSearchProviderSearXNG {
		return strings.TrimSpace(cfg.BaseURL) != ""
	}
	return cfg.HasAPIKey
}

func currentAttachmentStorageConfig(sh *ShellUI, peek bool) *protocol.AttachmentStorageConfigDTO {
	if sh == nil || sh.App == nil || sh.App.AdminSettings == nil {
		return nil
	}
	var st *protocol.SystemSettingsDTO
	if peek {
		st = sh.App.AdminSettings.Peek()
	} else {
		st = sh.App.AdminSettings.Get()
	}
	if st == nil {
		return nil
	}
	return st.AttachmentStorage
}

func normalizeAttachmentEndpointCompare(raw string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(raw)), "/")
}

type attStorageServerFingerprint struct {
	Present         bool
	Driver          protocol.AttachmentStorageDriver
	Source          protocol.AttachmentStorageSource
	HasS3           bool
	Endpoint        string
	Region          string
	Bucket          string
	AccessKeyID     string
	HasSecretKey    bool
	SecretKeyMasked string
	KeyPrefix       string
	PathStyle       bool
	AllowPrivate    bool
	UpdatedAtUnix   int64
}

func fingerprintAttachmentStorage(cfg *protocol.AttachmentStorageConfigDTO) attStorageServerFingerprint {
	if cfg == nil {
		return attStorageServerFingerprint{}
	}
	fp := attStorageServerFingerprint{
		Present: true,
		Driver:  model.NormalizeAttachmentStorageDriver(cfg.Driver),
		Source:  cfg.Source,
	}
	if cfg.UpdatedAt != nil {
		fp.UpdatedAtUnix = cfg.UpdatedAt.UnixNano()
	}
	if cfg.S3 != nil {
		fp.HasS3 = true
		fp.Endpoint = cfg.S3.Endpoint
		fp.Region = cfg.S3.Region
		fp.Bucket = cfg.S3.Bucket
		fp.AccessKeyID = cfg.S3.AccessKeyID
		fp.HasSecretKey = cfg.S3.HasSecretKey
		fp.SecretKeyMasked = cfg.S3.SecretKeyMasked
		fp.KeyPrefix = cfg.S3.KeyPrefix
		fp.PathStyle = cfg.S3.PathStyle
		fp.AllowPrivate = cfg.S3.AllowPrivateEndpoint
	}
	return fp
}

func renderAdminSettingsTab(sh *ShellUI) {
	tabAlive := true
	var ssrfTabAlive atomic.Bool
	ssrfTabAlive.Store(true)
	var attTabAlive atomic.Bool
	attTabAlive.Store(true)
	var saveGen uint64
	var sleepSaveGen uint64
	var wsSaveGen uint64
	var wsTestGen uint64
	var ssrfSaveGen uint64
	var attSaveGen uint64
	var attTestGen uint64
	ui.OnCleanup(func() {
		tabAlive = false
		ssrfTabAlive.Store(false)
		attTabAlive.Store(false)
		saveGen++
		sleepSaveGen++
		wsSaveGen++
		wsTestGen++
		ssrfSaveGen++
		attSaveGen++
		attTestGen++
	})
	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	initHotTokens := "2500"
	initHotCount := "100"
	initSoftRatio := "0.20"
	initMaxActiveSchedules := strconv.Itoa(protocol.DefaultMaxActiveSchedulesPerUser)
	if cfg := sh.App.AdminSettings.Peek(); cfg != nil {
		if cfg.MemoryBudget.HotMaxTokens > 0 {
			initHotTokens = strconv.Itoa(cfg.MemoryBudget.HotMaxTokens)
		}
		if cfg.MemoryBudget.HotMaxCount > 0 {
			initHotCount = strconv.Itoa(cfg.MemoryBudget.HotMaxCount)
		}
		if cfg.MemoryBudget.SoftBufferRatio > 0 {
			initSoftRatio = fmt.Sprintf("%.2f", cfg.MemoryBudget.SoftBufferRatio)
		}
		if cfg.SchedulePolicy.MaxActivePerUser > 0 {
			initMaxActiveSchedules = strconv.Itoa(cfg.SchedulePolicy.MaxActivePerUser)
		}
	}
	hotTokensSig := ui.NewSignal(initHotTokens)
	hotCountSig := ui.NewSignal(initHotCount)
	softRatioSig := ui.NewSignal(initSoftRatio)
	maxActiveSchedSig := ui.NewSignal(initMaxActiveSchedules)
	initSleepEnabled := true
	if sm := sh.App.AdminMemorySleep.Peek(); sm != nil && sm.MemorySleep != nil {
		initSleepEnabled = sm.MemorySleep.Enabled
	}
	memorySleepEnabledSig := ui.NewSignal(initSleepEnabled)
	memorySleepSaving := ui.NewSignal(false)
	lastSyncedMemorySleepEnabled := initSleepEnabled
	savedNote := ui.NewSignal("")
	errNote := ui.NewSignal("")
	saving := ui.NewSignal(false)

	// Web search configuration signals (V2.4-A: 4 providers + masked key + test search)
	initWSEnabled := false
	initWSProvider := string(protocol.WebSearchProviderTavily)
	initWSBaseURL := ""
	initWSTimeout := "12"
	if wsc := currentWebSearchConfig(sh, true); wsc != nil {
		initWSEnabled = wsc.Enabled
		if wsc.Provider.IsValid() {
			initWSProvider = string(wsc.Provider)
		}
		initWSBaseURL = wsc.BaseURL
		if wsc.TimeoutSeconds > 0 {
			initWSTimeout = strconv.Itoa(wsc.TimeoutSeconds)
		}
	}
	wsEnabledSig := ui.NewSignal(initWSEnabled)
	wsProviderSig := ui.NewSignal(initWSProvider)
	wsAPIKeySig := ui.NewSignal("")
	wsClearKeySig := ui.NewSignal(false)
	wsBaseURLSig := ui.NewSignal(initWSBaseURL)
	wsTimeoutSig := ui.NewSignal(initWSTimeout)
	wsTestQuerySig := ui.NewSignal("")
	wsSaving := ui.NewSignal(false)
	wsTesting := ui.NewSignal(false)
	wsSavedNote := ui.NewSignal("")
	wsTestNote := ui.NewSignal("")
	wsErrNote := ui.NewSignal("")

	// Outbound network SSRF protection signals (V2.6.1: 3 tiers + conditional Fake-IP CIDRs)
	initSSRFMode := protocol.OutboundSSRFModeStrict
	initSSRFCIDRs := protocol.DefaultOutboundSSRFFakeIPCIDRs
	if cfg := sh.App.AdminSettings.Peek(); cfg != nil {
		if cfg.OutboundSSRFMode.IsValid() {
			initSSRFMode = cfg.OutboundSSRFMode
		}
		if strings.TrimSpace(cfg.OutboundSSRFFakeIPCIDRs) != "" {
			initSSRFCIDRs = strings.TrimSpace(cfg.OutboundSSRFFakeIPCIDRs)
		}
	}
	ssrfModeSig := ui.NewSignal(initSSRFMode)
	ssrfCIDRsSig := ui.NewSignal(initSSRFCIDRs)
	ssrfSaving := ui.NewSignal(false)
	ssrfSavedNote := ui.NewSignal("")
	ssrfErrNote := ui.NewSignal("")

	// Attachment storage configuration signals (V2.10 D5: Local disk + S3/Qiniu/R2/OSS/MinIO)
	initAttCfg := currentAttachmentStorageConfig(sh, true)
	initAttDriver := protocol.AttachmentStorageDriverLocal
	initAttEndpoint := ""
	initAttRegion := ""
	initAttBucket := ""
	initAttAccessKey := ""
	initAttKeyPrefix := ""
	initAttPathStyle := false
	initAttAllowPrivate := false
	if initAttCfg != nil {
		initAttDriver = model.NormalizeAttachmentStorageDriver(initAttCfg.Driver)
		if initAttCfg.S3 != nil {
			initAttEndpoint = initAttCfg.S3.Endpoint
			initAttRegion = initAttCfg.S3.Region
			initAttBucket = initAttCfg.S3.Bucket
			initAttAccessKey = initAttCfg.S3.AccessKeyID
			initAttKeyPrefix = initAttCfg.S3.KeyPrefix
			initAttPathStyle = initAttCfg.S3.PathStyle
			initAttAllowPrivate = initAttCfg.S3.AllowPrivateEndpoint
		}
	}
	attDriverSig := ui.NewSignal(initAttDriver)
	attEndpointSig := ui.NewSignal(initAttEndpoint)
	attRegionSig := ui.NewSignal(initAttRegion)
	attBucketSig := ui.NewSignal(initAttBucket)
	attAccessKeySig := ui.NewSignal(initAttAccessKey)
	attSecretKeySig := ui.NewSignal("")
	attKeyPrefixSig := ui.NewSignal(initAttKeyPrefix)
	attPathStyleSig := ui.NewSignal(initAttPathStyle)
	attAllowPrivateSig := ui.NewSignal(initAttAllowPrivate)
	attTesting := ui.NewSignal(false)
	attSaving := ui.NewSignal(false)
	attTestPassedSig := ui.NewSignal(false)
	attTestSuccessMsg := ui.NewSignal("")
	attTestErrMsg := ui.NewSignal("")
	attSavedNote := ui.NewSignal("")
	attErrNote := ui.NewSignal("")
	attConfirmUnverified := ui.NewSignal(false)
	type attS3DraftSnapshot struct {
		Endpoint     string
		Region       string
		Bucket       string
		AccessKey    string
		SecretKey    string
		KeyPrefix    string
		PathStyle    bool
		AllowPrivate bool
	}
	lastSyncedAttDraft := attS3DraftSnapshot{
		Endpoint:     initAttEndpoint,
		Region:       initAttRegion,
		Bucket:       initAttBucket,
		AccessKey:    initAttAccessKey,
		SecretKey:    "",
		KeyPrefix:    initAttKeyPrefix,
		PathStyle:    initAttPathStyle,
		AllowPrivate: initAttAllowPrivate,
	}
	lastAppliedAttFP := fingerprintAttachmentStorage(initAttCfg)

	applyAttachmentStorageConfig := func(cfg *protocol.AttachmentStorageConfigDTO, force bool) {
		if cfg == nil {
			return
		}
		fp := fingerprintAttachmentStorage(cfg)
		if !force && fp == lastAppliedAttFP {
			return
		}
		lastAppliedAttFP = fp
		nextSnap := attS3DraftSnapshot{}
		if cfg.S3 != nil {
			nextSnap = attS3DraftSnapshot{
				Endpoint:     cfg.S3.Endpoint,
				Region:       cfg.S3.Region,
				Bucket:       cfg.S3.Bucket,
				AccessKey:    cfg.S3.AccessKeyID,
				SecretKey:    "",
				KeyPrefix:    cfg.S3.KeyPrefix,
				PathStyle:    cfg.S3.PathStyle,
				AllowPrivate: cfg.S3.AllowPrivateEndpoint,
			}
		}
		lastSyncedAttDraft = nextSnap
		attDriverSig.Set(model.NormalizeAttachmentStorageDriver(cfg.Driver))
		attEndpointSig.Set(nextSnap.Endpoint)
		attRegionSig.Set(nextSnap.Region)
		attBucketSig.Set(nextSnap.Bucket)
		attAccessKeySig.Set(nextSnap.AccessKey)
		attKeyPrefixSig.Set(nextSnap.KeyPrefix)
		attPathStyleSig.Set(nextSnap.PathStyle)
		attAllowPrivateSig.Set(nextSnap.AllowPrivate)
		attSecretKeySig.Set(nextSnap.SecretKey)
	}

	applySettings := func(cfg *protocol.SystemSettingsDTO) {
		if cfg == nil {
			return
		}
		if cfg.MemoryBudget.HotMaxTokens > 0 {
			hotTokensSig.Set(strconv.Itoa(cfg.MemoryBudget.HotMaxTokens))
		}
		if cfg.MemoryBudget.HotMaxCount > 0 {
			hotCountSig.Set(strconv.Itoa(cfg.MemoryBudget.HotMaxCount))
		}
		if cfg.MemoryBudget.SoftBufferRatio > 0 {
			softRatioSig.Set(fmt.Sprintf("%.2f", cfg.MemoryBudget.SoftBufferRatio))
		}
		if cfg.SchedulePolicy.MaxActivePerUser > 0 {
			maxActiveSchedSig.Set(strconv.Itoa(cfg.SchedulePolicy.MaxActivePerUser))
		}
		if cfg.OutboundSSRFMode.IsValid() {
			ssrfModeSig.Set(cfg.OutboundSSRFMode)
		}
		if strings.TrimSpace(cfg.OutboundSSRFFakeIPCIDRs) != "" {
			ssrfCIDRsSig.Set(strings.TrimSpace(cfg.OutboundSSRFFakeIPCIDRs))
		}
	}

	applyWebSearchConfig := func(cfg *protocol.WebSearchConfigDTO) {
		if cfg == nil {
			return
		}
		wsEnabledSig.Set(cfg.Enabled)
		if cfg.Provider.IsValid() {
			wsProviderSig.Set(string(cfg.Provider))
		} else {
			wsProviderSig.Set(string(protocol.WebSearchProviderTavily))
		}
		wsBaseURLSig.Set(cfg.BaseURL)
		if cfg.TimeoutSeconds > 0 {
			wsTimeoutSig.Set(strconv.Itoa(cfg.TimeoutSeconds))
		} else {
			wsTimeoutSig.Set("12")
		}
		wsClearKeySig.Set(false)
	}

	ui.Watch(func() *protocol.SystemSettingsDTO { return sh.App.AdminSettings.Get() }, func(cfg, _ *protocol.SystemSettingsDTO) {
		applySettings(cfg)
		if cfg != nil && cfg.WebSearch != nil && (sh.App.AdminWebSearchConfig == nil || sh.App.AdminWebSearchConfig.Peek() == nil) {
			applyWebSearchConfig(cfg.WebSearch)
		}
		if cfg != nil && cfg.AttachmentStorage != nil {
			applyAttachmentStorageConfig(cfg.AttachmentStorage, false)
		}
	})

	attS3DraftWatchInit := false
	ui.Watch(func() attS3DraftSnapshot {
		return attS3DraftSnapshot{
			Endpoint:     attEndpointSig.Get(),
			Region:       attRegionSig.Get(),
			Bucket:       attBucketSig.Get(),
			AccessKey:    attAccessKeySig.Get(),
			SecretKey:    attSecretKeySig.Get(),
			KeyPrefix:    attKeyPrefixSig.Get(),
			PathStyle:    attPathStyleSig.Get(),
			AllowPrivate: attAllowPrivateSig.Get(),
		}
	}, func(cur, prev attS3DraftSnapshot) {
		if !attS3DraftWatchInit {
			attS3DraftWatchInit = true
			return
		}
		if cur == lastSyncedAttDraft || cur == prev {
			return
		}
		lastSyncedAttDraft = cur
		attTestPassedSig.Set(false)
		attTestSuccessMsg.Set("")
		attTestErrMsg.Set("")
		attConfirmUnverified.Set(false)
		attSavedNote.Set("")
		attErrNote.Set("")
	})

	ui.Watch(func() *protocol.WebSearchConfigDTO {
		if sh.App.AdminWebSearchConfig == nil {
			return nil
		}
		return sh.App.AdminWebSearchConfig.Get()
	}, func(cfg, _ *protocol.WebSearchConfigDTO) {
		applyWebSearchConfig(cfg)
	})

	ui.Watch(func() *model.SystemSettingsV25Meta {
		if sh.App.AdminMemorySleep == nil {
			return nil
		}
		return sh.App.AdminMemorySleep.Get()
	}, func(meta, _ *model.SystemSettingsV25Meta) {
		if meta != nil && meta.MemorySleep != nil {
			lastSyncedMemorySleepEnabled = meta.MemorySleep.Enabled
			memorySleepEnabledSig.Set(meta.MemorySleep.Enabled)
		}
	})

	sleepSwitchInit := false
	ui.Watch(memorySleepEnabledSig.Get, func(on, prev bool) {
		if !sleepSwitchInit {
			sleepSwitchInit = true
			return
		}
		if on == lastSyncedMemorySleepEnabled || on == prev {
			return
		}
		lastSyncedMemorySleepEnabled = on
		sleepCfg := model.DefaultMemorySleepPolicy()
		if sh.App.AdminMemorySleep != nil {
			if cur := sh.App.AdminMemorySleep.Peek(); cur != nil && cur.MemorySleep != nil {
				sleepCfg = *cur.MemorySleep
			}
		}
		sleepCfg.Enabled = on
		sleepSaveGen++
		gen := sleepSaveGen
		startUID := currentAccountID()
		memorySleepSaving.Set(true)
		errNote.Set("")
		savedNote.Set("")
		go func(cfg model.MemorySleepPolicyConfig, prevVal bool) {
			_, err := sh.App.UpdateAdminMemorySleep(context.Background(), cfg)
			sh.App.RunOnUI(func() {
				if !tabAlive || sleepSaveGen != gen || currentAccountID() != startUID {
					return
				}
				memorySleepSaving.Set(false)
				if err != nil {
					lastSyncedMemorySleepEnabled = prevVal
					memorySleepEnabledSig.Set(prevVal)
					errNote.Set("更新夜间记忆自动整理失败：" + formatAdminAPIError(err))
					return
				}
				savedNote.Set("记忆长期治理设置已更新")
			})
		}(sleepCfg, prev)
	})

	userWatchInit := false
	ui.Watch(sh.App.CurrentUser.Get, func(_, _ *protocol.UserDTO) {
		if !userWatchInit {
			userWatchInit = true
			return
		}
		saveGen++
		wsSaveGen++
		wsTestGen++
		ssrfSaveGen++
		attSaveGen++
		attTestGen++
		saving.Set(false)
		wsSaving.Set(false)
		wsTesting.Set(false)
		ssrfSaving.Set(false)
		attSaving.Set(false)
		attTesting.Set(false)
		errNote.Set("")
		savedNote.Set("")
		wsErrNote.Set("")
		wsSavedNote.Set("")
		wsTestNote.Set("")
		wsAPIKeySig.Set("")
		wsClearKeySig.Set(false)
		ssrfErrNote.Set("")
		ssrfSavedNote.Set("")
		attSecretKeySig.Set("")
		attTestPassedSig.Set(false)
		attTestSuccessMsg.Set("")
		attTestErrMsg.Set("")
		attSavedNote.Set("")
		attErrNote.Set("")
		attConfirmUnverified.Set(false)
	})

	// Pure system technical parameters ONLY (background models live in Models tab; exchange rate removed)
	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text("系统").Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Column().Style(s.Width(s.Fill), s.Gap(20)).Children(func() {
			// --- V2.11 Global System Prompt Editor (V5.6 Native Monochrome, Top of System Tab) ---
			renderAdminSystemPromptSection(sh)

			// --- Web Search Configuration (V2.4-A: Tavily / Brave / Serper / SearXNG + Test Search) ---
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("联网搜索", func() {
					ui.Dynamic(func() {
						cfg := currentWebSearchConfig(sh, false)
						if cfg != nil && cfg.Enabled && isWebSearchConfigured(cfg) {
							statusPill("已启用 · "+webSearchProviderShortLabel(cfg.Provider), activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
							return
						}
						if cfg != nil && !cfg.Enabled && isWebSearchConfigured(cfg) {
							statusPill("已停用", mutedBadgeTextColor(), mutedBadgeBgColor())
							return
						}
						statusPill("未配置联网搜索", s.Palette.Warning, warnSoftColor())
					})
				})

				insetGroup(func() {
					insetRow(
						"启用联网搜索",
						"启用后助手可主动检索最新网络资讯并在气泡底部附带来源链接；未配置或停用时对用户静默隐藏",
						false,
						func() {
							fairySwitch(wsEnabledSig, "").Label("启用联网搜索")
						},
					)
					insetRow(
						"搜索服务商",
						"默认推荐 Tavily；也支持 Brave、Serper 或自托管 SearXNG",
						false,
						func() {
							ui.SelectNamed(wsProviderSig, []string{
								string(protocol.WebSearchProviderTavily),
								string(protocol.WebSearchProviderBrave),
								string(protocol.WebSearchProviderSerper),
								string(protocol.WebSearchProviderSearXNG),
							}, webSearchProviderOptionLabel).Label("联网搜索服务商").Style(s.Width(220))
						},
					)
					ui.Dynamic(func() {
						provider := protocol.WebSearchProvider(wsProviderSig.Get())
						cfg := currentWebSearchConfig(sh, false)
						hasSavedKey := cfg != nil && cfg.HasAPIKey
						maskedKey := ""
						if cfg != nil {
							maskedKey = cfg.APIKeyMasked
						}
						willClear := wsClearKeySig.Get()

						keySubtitle := "仅加密保存，绝不回显明文；留空将保持已保存密钥不变"
						if provider == protocol.WebSearchProviderSearXNG {
							keySubtitle = "可选；若自托管 SearXNG 实例需要鉴权令牌可在此填写"
						}
						keyPlaceholder := "输入 API Key"
						if hasSavedKey && !willClear {
							if maskedKey != "" {
								keyPlaceholder = "已保存 " + maskedKey + "（留空保持不变）"
							} else {
								keyPlaceholder = "已保存（留空保持不变）"
							}
						} else if willClear {
							keyPlaceholder = "已标记清除（保存后生效）"
						}

						insetRow("API Key", keySubtitle, false, func() {
							ui.Column().Style(s.Width(280), s.Gap(6), s.Align(s.End)).Children(func() {
								ui.TextInput(wsAPIKeySig).
									Password(true).
									Placeholder(keyPlaceholder).
									Label("联网搜索 API Key").
									Style(s.Width(s.Fill))
								if hasSavedKey {
									ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
										if willClear {
											ui.Text("保存后将清除已存密钥").Style(s.FontSize(11), s.TextColor(s.Palette.Warning))
										} else if maskedKey != "" {
											ui.Textf("当前密钥：%s", maskedKey).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), tnumAttr())
										} else {
											ui.Text("当前已保存密钥").Style(s.FontSize(11), s.TextColor(textTertiaryColor()))
										}
										btnLabel := "清除密钥"
										if willClear {
											btnLabel = "撤销清除"
										}
										ui.Button(btnLabel).
											Style(
												s.Height(22),
												s.Padding(0, 8),
												s.Radius(5),
												s.FontSize(11),
												s.Background(s.Transparent),
												s.TextColor(s.Palette.TextMuted),
												s.Hover(s.Background(hoverSurfaceColor()), s.TextColor(s.Palette.Text)),
											).
											OnClick(func() {
												next := !wsClearKeySig.Peek()
												wsClearKeySig.Set(next)
												if next {
													wsAPIKeySig.Set("")
												}
											})
									})
								}
							})
						})

						baseURLSubtitle := "可选；默认使用服务商官方接口，留空即可"
						baseURLPlaceholder := "留空使用默认官方地址"
						if provider == protocol.WebSearchProviderSearXNG {
							baseURLSubtitle = "必填：自托管 SearXNG 地址（支持内网/容器地址，例如 http://searxng:8080）"
							baseURLPlaceholder = "http://searxng:8080"
						}
						insetRow("Base URL", baseURLSubtitle, false, func() {
							ui.TextInput(wsBaseURLSig).
								Placeholder(baseURLPlaceholder).
								Label("联网搜索 Base URL").
								Style(s.Width(280))
						})
					})
					insetRow("请求超时（秒）", "单次联网搜索请求超时上限（默认 12 秒，范围 3–60 秒）", false, func() {
						ui.TextInput(wsTimeoutSig).Label("联网搜索超时时间").Style(s.Width(120), tnumAttr())
					})
					insetRow("测试查询词", "可选；点击「测试搜索」将使用当前表单配置发起一次实时连通性测试", true, func() {
						ui.TextInput(wsTestQuerySig).
							Placeholder("Fairy AI").
							Label("联网搜索测试查询词").
							Style(s.Width(220))
					})
				})

				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.PaddingTop(10),
					s.Gap(12),
				).Children(func() {
					ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Dynamic(func() {
							if en := wsErrNote.Get(); en != "" {
								ui.Text(en).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
								return
							}
							if tn := wsTestNote.Get(); tn != "" {
								ui.Text(tn).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
								return
							}
							if sn := wsSavedNote.Get(); sn != "" {
								ui.Text(sn).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
								return
							}
							ui.Box()
						})
					})
					ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
						ui.Button("测试搜索").
							Label("测试搜索").
							Style(
								s.Height(32),
								s.Padding(0, 14),
								s.Radius(7),
								s.FontSize(13),
								s.FontWeight(s.Medium),
								s.Background(s.Transparent),
								s.TextColor(s.Palette.Text),
								s.BorderWidth(1),
								s.BorderColor(btnBorderColor()),
								s.Hover(s.Background(hoverSurfaceColor())),
								s.Dynamic(func() s.Attr {
									if wsTesting.Get() {
										return s.Opacity(0.55)
									}
									return s.Of()
								}),
							).
							OnClick(func() {
								if wsTesting.Peek() {
									return
								}
								wsErrNote.Set("")
								wsTestNote.Set("")
								wsSavedNote.Set("")

								provider := protocol.WebSearchProvider(strings.TrimSpace(wsProviderSig.Peek()))
								if !provider.IsValid() {
									provider = protocol.WebSearchProviderTavily
								}
								baseURL := strings.TrimSpace(wsBaseURLSig.Peek())
								if provider == protocol.WebSearchProviderSearXNG && baseURL == "" {
									wsErrNote.Set("使用 SearXNG 时请先填写自托管 Base URL")
									return
								}
								timeoutSec := 12
								if rawTimeout := strings.TrimSpace(wsTimeoutSig.Peek()); rawTimeout != "" {
									parsed, err := strconv.Atoi(rawTimeout)
									if err != nil || parsed < 3 || parsed > 60 {
										wsErrNote.Set("请求超时需为 3 到 60 之间的整数（秒）")
										return
									}
									timeoutSec = parsed
								}
								req := protocol.TestWebSearchRequest{
									Query:          strings.TrimSpace(wsTestQuerySig.Peek()),
									Provider:       provider,
									BaseURL:        baseURL,
									APIKey:         strings.TrimSpace(wsAPIKeySig.Peek()),
									TimeoutSeconds: timeoutSec,
								}
								wsTestGen++
								gen := wsTestGen
								startUID := currentAccountID()
								wsTesting.Set(true)
								go func() {
									resp, err := sh.App.TestAdminWebSearch(context.Background(), req)
									sh.App.RunOnUI(func() {
										if !tabAlive || wsTestGen != gen || currentAccountID() != startUID {
											return
										}
										wsTesting.Set(false)
										if err != nil {
											wsErrNote.Set("测试搜索失败：" + formatAdminAPIError(err))
											return
										}
										if !resp.OK {
											msg := strings.TrimSpace(resp.Message)
											if msg == "" {
												msg = "搜索服务未返回有效结果"
											}
											wsErrNote.Set("测试搜索失败：" + msg)
											return
										}
										provName := webSearchProviderShortLabel(protocol.WebSearchProvider(resp.Provider))
										if strings.TrimSpace(resp.Provider) == "" {
											provName = webSearchProviderShortLabel(provider)
										}
										wsErrNote.Set("")
										wsTestNote.Set(fmt.Sprintf("测试成功（%s · %dms · 命中 %d 条结果）", provName, resp.LatencyMs, resp.Count))
									})
								}()
							})

						primaryActionBtn(sh, "保存联网搜索配置", wsSaving, func() {
							if wsSaving.Peek() {
								return
							}
							wsErrNote.Set("")
							wsTestNote.Set("")
							wsSavedNote.Set("")

							enabled := wsEnabledSig.Peek()
							provider := protocol.WebSearchProvider(strings.TrimSpace(wsProviderSig.Peek()))
							if !provider.IsValid() {
								wsErrNote.Set("请选择有效的联网搜索服务商")
								return
							}
							baseURL := strings.TrimSpace(wsBaseURLSig.Peek())
							apiKey := strings.TrimSpace(wsAPIKeySig.Peek())
							clearKey := wsClearKeySig.Peek() && apiKey == ""
							if enabled && provider == protocol.WebSearchProviderSearXNG && baseURL == "" {
								wsErrNote.Set("启用 SearXNG 时必须填写自托管 Base URL")
								return
							}
							timeoutSec, err := strconv.Atoi(strings.TrimSpace(wsTimeoutSig.Peek()))
							if err != nil || timeoutSec < 3 || timeoutSec > 60 {
								wsErrNote.Set("请求超时需为 3 到 60 之间的整数（秒）")
								return
							}

							req := protocol.UpdateWebSearchConfigRequest{
								Enabled:        enabled,
								Provider:       provider,
								BaseURL:        baseURL,
								APIKey:         apiKey,
								ClearAPIKey:    clearKey,
								TimeoutSeconds: timeoutSec,
							}
							wsSaveGen++
							gen := wsSaveGen
							startUID := currentAccountID()
							wsSaving.Set(true)
							go func() {
								updated, err := sh.App.UpdateAdminWebSearchConfig(context.Background(), req)
								sh.App.RunOnUI(func() {
									if !tabAlive || wsSaveGen != gen || currentAccountID() != startUID {
										return
									}
									wsSaving.Set(false)
									if err != nil {
										wsErrNote.Set("保存失败：" + formatAdminAPIError(err))
										return
									}
									wsAPIKeySig.Set("")
									wsClearKeySig.Set(false)
									applyWebSearchConfig(&updated)
									wsErrNote.Set("")
									wsSavedNote.Set("联网搜索配置已保存")
								})
							}()
						})
					})
				})
			})

			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("热记忆预算与容量", nil)
				insetGroup(func() {
					insetRow("热记忆 Token 上限", "单作用域常驻上下文的热记忆最大 Token 数", false, func() {
						ui.TextInput(hotTokensSig).Label("热记忆 Token 上限").Style(s.Width(160), tnumAttr())
					})
					insetRow("热记忆条数上限", "单作用域常驻上下文的热记忆最大条数", false, func() {
						ui.TextInput(hotCountSig).Label("热记忆条数上限").Style(s.Width(160), tnumAttr())
					})
					insetRow("软缓冲比例", "超出预算后的柔性缓冲比例（0 到 1 之间）", false, func() {
						ui.TextInput(softRatioSig).Label("软缓冲比例").Style(s.Width(160), tnumAttr())
					})
				})
			})

			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("定时任务策略", nil)
				insetGroup(func() {
					insetRow(
						"每人最多活跃定时提醒数",
						"单用户同时启用的活跃提醒上限（默认 20，范围 1–200；内置最短重复间隔 1 小时、重启补跑窗口 15 分钟）",
						false,
						func() {
							ui.TextInput(maxActiveSchedSig).Label("每人最多活跃定时提醒数").Style(s.Width(160), tnumAttr())
						},
					)
				})
			})

			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.PaddingTop(4),
			).Children(func() {
				ui.Dynamic(func() {
					if en := errNote.Get(); en != "" {
						ui.Text(en).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
						return
					}
					if sn := savedNote.Get(); sn != "" {
						ui.Text(sn).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
						return
					}
					ui.Box()
				})
				primaryActionBtn(sh, "保存系统设置", saving, func() {
					if saving.Peek() {
						return
					}
					errNote.Set("")
					savedNote.Set("")

					ht, err := strconv.Atoi(strings.TrimSpace(hotTokensSig.Peek()))
					if err != nil || ht <= 0 {
						errNote.Set("请输入有效的热记忆 Token 上限（正整数）")
						return
					}
					hc, err := strconv.Atoi(strings.TrimSpace(hotCountSig.Peek()))
					if err != nil || hc <= 0 {
						errNote.Set("请输入有效的热记忆条数上限（正整数）")
						return
					}
					sr, err := strconv.ParseFloat(strings.TrimSpace(softRatioSig.Peek()), 64)
					if err != nil || sr < 0 || sr > 1 {
						errNote.Set("请输入有效的软缓冲比例（0 到 1 之间）")
						return
					}
					maxActive, err := strconv.Atoi(strings.TrimSpace(maxActiveSchedSig.Peek()))
					if err != nil || maxActive < protocol.MinSchedulePolicyMaxActive || maxActive > protocol.MaxSchedulePolicyMaxActive {
						errNote.Set(fmt.Sprintf("请输入有效的每人最多活跃定时提醒数（%d 到 %d 之间的整数）",
							protocol.MinSchedulePolicyMaxActive, protocol.MaxSchedulePolicyMaxActive))
						return
					}

					schedPolicy := protocol.DefaultSchedulePolicy()
					if cur := sh.App.AdminSettings.Peek(); cur != nil {
						if cur.SchedulePolicy.CatchupWindowMinutes > 0 {
							schedPolicy.CatchupWindowMinutes = cur.SchedulePolicy.CatchupWindowMinutes
						}
						if cur.SchedulePolicy.OnceLateNoticeMaxHours > 0 {
							schedPolicy.OnceLateNoticeMaxHours = cur.SchedulePolicy.OnceLateNoticeMaxHours
						}
						if cur.SchedulePolicy.MaxConsecutiveFailures > 0 {
							schedPolicy.MaxConsecutiveFailures = cur.SchedulePolicy.MaxConsecutiveFailures
						}
					}
					schedPolicy.MaxActivePerUser = maxActive

					req := protocol.UpdateSystemSettingsRequest{
						MemoryBudget: &protocol.MemoryBudgetConfig{
							HotMaxTokens:    ht,
							HotMaxCount:     hc,
							SoftBufferRatio: sr,
						},
						SchedulePolicy: &schedPolicy,
					}
					sleepCfg := model.DefaultMemorySleepPolicy()
					if sh.App.AdminMemorySleep != nil {
						if cur := sh.App.AdminMemorySleep.Peek(); cur != nil && cur.MemorySleep != nil {
							sleepCfg = *cur.MemorySleep
						}
					}
					sleepCfg.Enabled = memorySleepEnabledSig.Peek()

					saveGen++
					gen := saveGen
					startUID := currentAccountID()
					saving.Set(true)
					go func() {
						updated, sleepMeta, err := sh.App.Client.AdminUpdateSettingsV25(context.Background(), req, &sleepCfg)
						sh.App.RunOnUI(func() {
							if !tabAlive || saveGen != gen || currentAccountID() != startUID {
								return
							}
							saving.Set(false)
							if err != nil {
								errNote.Set("保存失败：" + formatAdminAPIError(err))
								return
							}
							st := model.CloneSystemSettingsDTO(updated)
							sh.App.AdminSettings.Set(&st)
							if sleepMeta.MemorySleep == nil {
								cp := sleepCfg
								sleepMeta.MemorySleep = &cp
							}
							sm := model.CloneSystemSettingsV25Meta(sleepMeta)
							sh.App.AdminMemorySleep.Set(&sm)
							errNote.Set("")
							savedNote.Set("系统设置已更新")
						})
					}()
				})
			})

			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("记忆长期治理", nil)
				insetGroup(func() {
					insetRow(
						"夜间记忆自动整理",
						"每日凌晨按用户本地时区自动归并冗余记忆与归档过期项（置顶与「不再记住」项始终豁免）",
						false,
						func() {
							ui.Row().Style(s.Align(s.Center), s.Gap(12)).Children(func() {
								ui.Text(func() string {
									var ov *model.MemorySleepOverviewDTO
									if sh.App.AdminMemorySleep != nil {
										if sm := sh.App.AdminMemorySleep.Get(); sm != nil {
											ov = sm.MemorySleepStatus
										}
									}
									return model.FormatMemorySleepOverview(ov, model.LoadLocationOrLocal(sh.App.LocalTimezone()), time.Now())
								}).Style(
									s.FontSize(12),
									s.TextColor(s.Palette.TextMuted),
									s.SingleLine(true),
									tnumAttr(),
								)
								sw := fairySwitch(memorySleepEnabledSig, "").Label("夜间记忆自动整理")
								sw.Disabled(memorySleepSaving.Get)
							})
						},
					)
					insetGroupDivider()
					renderMemoryExtractHealthRow(sh)
				})
			})

			// --- Attachment Storage Configuration (V2.10 D5: Local disk + S3 / Qiniu Kodo / R2 / OSS / MinIO) ---
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				buildAttS3Draft := func() *protocol.UpdateAttachmentStorageS3Request {
					return &protocol.UpdateAttachmentStorageS3Request{
						Endpoint:             strings.TrimSpace(attEndpointSig.Peek()),
						Region:               strings.TrimSpace(attRegionSig.Peek()),
						Bucket:               strings.TrimSpace(attBucketSig.Peek()),
						AccessKeyID:          strings.TrimSpace(attAccessKeySig.Peek()),
						SecretAccessKey:      strings.TrimSpace(attSecretKeySig.Peek()),
						KeyPrefix:            strings.TrimSpace(attKeyPrefixSig.Peek()),
						PathStyle:            attPathStyleSig.Peek(),
						AllowPrivateEndpoint: attAllowPrivateSig.Peek(),
					}
				}

				validateAttS3Draft := func(draft *protocol.UpdateAttachmentStorageS3Request, requireSecret bool) string {
					if draft.Endpoint == "" {
						return "请填写对象存储端点地址"
					}
					if draft.Bucket == "" {
						return "请填写存储空间（Bucket）"
					}
					if draft.AccessKeyID == "" {
						return "请填写 Access Key"
					}
					if requireSecret && draft.SecretAccessKey == "" {
						saved := currentAttachmentStorageConfig(sh, true)
						if saved == nil || saved.S3 == nil || !saved.S3.HasSecretKey {
							return "请填写 Secret Key"
						}
					}
					return ""
				}

				runAttachmentStorageTest := func() {
					if attTesting.Peek() || attSaving.Peek() {
						return
					}
					attConfirmUnverified.Set(false)
					attErrNote.Set("")
					attSavedNote.Set("")
					attTestSuccessMsg.Set("")
					attTestErrMsg.Set("")
					attTestPassedSig.Set(false)

					draft := buildAttS3Draft()
					if msg := validateAttS3Draft(draft, true); msg != "" {
						attTestErrMsg.Set(msg)
						return
					}

					attTestGen++
					gen := attTestGen
					startUID := currentAccountID()
					sessCtx := sh.App.SessionContext()
					attTesting.Set(true)
					go func() {
						resp, err := sh.App.TestAdminAttachmentStorage(sessCtx, protocol.TestAttachmentStorageRequest{S3: draft})
						sh.App.RunOnUI(func() {
							if !attTabAlive.Load() || attTestGen != gen || currentAccountID() != startUID {
								return
							}
							attTesting.Set(false)
							if err != nil {
								attTestPassedSig.Set(false)
								attTestErrMsg.Set(formatAdminAPIError(err))
								return
							}
							if !resp.OK {
								attTestPassedSig.Set(false)
								msg := strings.TrimSpace(resp.Message)
								if msg == "" {
									msg = "连接测试失败，请检查端点与凭证配置"
								}
								attTestErrMsg.Set(msg)
								return
							}
							attTestPassedSig.Set(true)
							attTestErrMsg.Set("")
							attTestSuccessMsg.Set(fmt.Sprintf("连接正常（%d ms）：读写删探针已通过", resp.LatencyMs))
						})
					}()
				}

				runAttachmentStorageSave := func() {
					if attSaving.Peek() || attTesting.Peek() {
						return
					}
					attConfirmUnverified.Set(false)
					attErrNote.Set("")
					attSavedNote.Set("")

					driver := attDriverSig.Peek()
					if !driver.IsValid() {
						driver = protocol.AttachmentStorageDriverLocal
					}
					req := protocol.UpdateAttachmentStorageRequest{Driver: driver}
					if driver == protocol.AttachmentStorageDriverS3 {
						draft := buildAttS3Draft()
						if msg := validateAttS3Draft(draft, true); msg != "" {
							attErrNote.Set(msg)
							return
						}
						req.S3 = draft
					}

					attSaveGen++
					gen := attSaveGen
					startUID := currentAccountID()
					sessCtx := sh.App.SessionContext()
					attSaving.Set(true)
					go func() {
						updated, err := sh.App.UpdateAdminAttachmentStorage(sessCtx, req)
						sh.App.RunOnUI(func() {
							if !attTabAlive.Load() || attSaveGen != gen || currentAccountID() != startUID {
								return
							}
							attSaving.Set(false)
							if err != nil {
								attErrNote.Set("保存失败：" + formatAdminAPIError(err))
								return
							}
							applyAttachmentStorageConfig(&updated, true)
							attErrNote.Set("")
							attSavedNote.Set("附件存储配置已保存并生效")
						})
					}()
				}

				sectionHeader("附件存储", func() {
					ui.Dynamic(func() {
						label, tone := model.AttachmentStorageStatusBadge(currentAttachmentStorageConfig(sh, false))
						if tone == "muted" {
							statusPill(label, mutedBadgeTextColor(), mutedBadgeBgColor())
							return
						}
						statusPill(label, activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
					})
				})
				ui.Text("控制新上传图片与文档的存储位置；切换驱动不影响历史文件读取。").Style(
					s.FontSize(12),
					s.TextColor(s.Palette.TextMuted),
					s.Padding(0, 6),
					s.MarginBottom(8),
				)

				type attDriverOption struct {
					driver protocol.AttachmentStorageDriver
					title  string
					desc   string
				}
				attDriverOptions := []attDriverOption{
					{
						driver: protocol.AttachmentStorageDriverLocal,
						title:  "本地磁盘存储",
						desc:   "将附件保存在服务端本地目录，适合单机部署",
					},
					{
						driver: protocol.AttachmentStorageDriverS3,
						title:  "对象存储（S3 兼容 / 七牛云）",
						desc:   "支持七牛云 Kodo、Cloudflare R2、AWS S3、阿里云 OSS 与 MinIO，兼容只读容器",
					},
				}

				insetGroup(func() {
					for idx, opt := range attDriverOptions {
						opt := opt
						if idx > 0 {
							insetGroupDivider()
						}
						ui.ButtonBase().
							Label("附件存储：" + opt.title).
							Style(
								s.Width(s.Fill),
								s.Padding(12, 16),
								s.Background(s.Transparent),
								s.Hover(s.Background(insetRowHoverColor())),
								ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
							).
							OnClick(func() {
								if attDriverSig.Peek() == opt.driver {
									return
								}
								attDriverSig.Set(opt.driver)
								attConfirmUnverified.Set(false)
								attErrNote.Set("")
								attSavedNote.Set("")
								attTestErrMsg.Set("")
								if opt.driver == protocol.AttachmentStorageDriverLocal {
									attTestPassedSig.Set(false)
									attTestSuccessMsg.Set("")
								}
							}).
							Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(12)).Children(func() {
									ui.Box().Style(
										s.Size(18),
										s.MarginTop(2),
										s.Radius(999),
										s.Align(s.Center),
										s.Justify(s.Center),
										s.NoShrink(true),
										s.Dynamic(func() s.Attr {
											if attDriverSig.Get() == opt.driver {
												return s.Of(
													s.Background(s.Palette.Accent),
													s.BorderWidth(2),
													s.BorderColor(s.Palette.Accent),
												)
											}
											return s.Of(
												s.Background(s.Transparent),
												s.BorderWidth(1.5),
												s.BorderColor(s.Palette.BorderStrong),
											)
										}),
									).Children(func() {
										ui.Show(func() bool { return attDriverSig.Get() == opt.driver }, func() {
											ui.Box().Style(s.Size(6), s.Radius(999), s.Background(s.Palette.AccentText))
										})
									})

									ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
										ui.Text(opt.title).Style(
											s.FontSize(13),
											s.FontWeight(s.Semibold),
											s.TextColor(s.Palette.Text),
										)
										ui.Text(opt.desc).Style(
											s.FontSize(12),
											s.TextColor(s.Palette.TextMuted),
										)
									})
								})
							})
					}

					ui.Show(func() bool {
						return attDriverSig.Get() == protocol.AttachmentStorageDriverS3
					}, func() {
						insetGroupDivider()
						ui.Column().Style(s.Width(s.Fill), s.Padding(14, 16), s.Gap(12)).Children(func() {
							// Row 1: Endpoint (full width)
							ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
								ui.Text("端点地址").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
								ui.TextInput(attEndpointSig).
									Placeholder("https://s3.cn-east-1.qiniucs.com").
									Label("对象存储端点地址").
									Style(s.Width(s.Fill))
							})

							// Row 2: Bucket & Region (2-column wrapping)
							ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(12)).Children(func() {
								ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
									ui.Text("存储空间（Bucket）").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
									ui.TextInput(attBucketSig).
										Placeholder("fairy-attachments").
										Label("对象存储 Bucket").
										Style(s.Width(s.Fill))
								})
								ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
									ui.Text("区域（Region）").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
									ui.TextInput(attRegionSig).
										Placeholder("cn-east-1").
										Label("对象存储 Region").
										Style(s.Width(s.Fill))
								})
							})

							// Row 3: Access Key & Secret Key (2-column wrapping, masked placeholder only)
							ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(12)).Children(func() {
								ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
									ui.Text("Access Key").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
									ui.TextInput(attAccessKeySig).
										Placeholder("输入 Access Key ID").
										Label("对象存储 Access Key").
										Style(s.Width(s.Fill))
								})
								ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
									ui.Text("Secret Key").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
									ui.Dynamic(func() {
										var hasSecret bool
										var masked string
										if cfg := currentAttachmentStorageConfig(sh, false); cfg != nil && cfg.S3 != nil {
											hasSecret = cfg.S3.HasSecretKey
											masked = cfg.S3.SecretKeyMasked
										}
										placeholder := model.FormatAttachmentStorageSecretPlaceholder(hasSecret, masked)
										ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
											ui.TextInput(attSecretKeySig).
												Password(true).
												Placeholder(placeholder).
												Label("对象存储 Secret Key").
												Style(s.Width(s.Fill))
											if hasSecret {
												ui.Text(placeholder).Style(
													s.FontSize(11),
													s.TextColor(textTertiaryColor()),
													tnumAttr(),
												)
											}
										})
									})
								})
							})

							// Row 4: Optional Key Prefix (full width)
							ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
								ui.Text("路径前缀（可选）").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
								ui.TextInput(attKeyPrefixSig).
									Placeholder("fairy/attachments").
									Label("对象存储路径前缀").
									Style(s.Width(s.Fill))
							})
						})

						insetGroupDivider()
						insetRow(
							"路径风格（Path-Style）",
							"七牛云 / R2 / AWS 通常保持关闭；自建 MinIO 请开启",
							false,
							func() {
								fairySwitch(attPathStyleSig, "").Label("路径风格（Path-Style）")
							},
						)
						insetGroupDivider()
						insetRow(
							"允许访问本地或内网端点",
							"仅自建内网 MinIO 或内网对象存储时开启，仍禁止访问云元数据地址",
							false,
							func() {
								fairySwitch(attAllowPrivateSig, "").Label("允许访问本地或内网端点")
							},
						)
					})
				})

				// Dual-scenario gentle notices (s3 -> local, or s3 bucket/endpoint change)
				ui.Dynamic(func() {
					saved := currentAttachmentStorageConfig(sh, false)
					if saved == nil || saved.Driver != protocol.AttachmentStorageDriverS3 {
						ui.Box()
						return
					}
					draftDriver := attDriverSig.Get()
					if draftDriver == protocol.AttachmentStorageDriverLocal {
						ui.Box().Style(s.Width(s.Fill), s.PaddingTop(10)).Children(func() {
							flatInlineNotice(
								s.Palette.TextMuted,
								mutedBadgeBgColor(),
								"仅影响此后新上传的附件，历史已存储在对象存储中的文件仍可正常打开。",
							)
						})
						return
					}
					if draftDriver == protocol.AttachmentStorageDriverS3 && saved.S3 != nil {
						curBucket := strings.TrimSpace(attBucketSig.Get())
						curEndpoint := normalizeAttachmentEndpointCompare(attEndpointSig.Get())
						savedBucket := strings.TrimSpace(saved.S3.Bucket)
						savedEndpoint := normalizeAttachmentEndpointCompare(saved.S3.Endpoint)
						if (curBucket != "" && curBucket != savedBucket) || (curEndpoint != "" && curEndpoint != savedEndpoint) {
							ui.Box().Style(s.Width(s.Fill), s.PaddingTop(10)).Children(func() {
								flatInlineNotice(
									reauthBadgeTextColor(),
									warnSoftColor(),
									"更换存储位置仅影响此后新上传的附件，历史文件仍按原位置读取，请勿立即删除旧空间中的文件。",
								)
							})
							return
						}
					}
					ui.Box()
				})

				// Inline test feedback banner (emerald pass / danger fail)
				ui.Dynamic(func() {
					if okMsg := attTestSuccessMsg.Get(); okMsg != "" {
						ui.Box().Style(s.Width(s.Fill), s.PaddingTop(10)).Children(func() {
							ui.Box().Style(
								s.Width(s.Fill),
								s.Background(emeraldBadgeBgColor()),
								s.Radius(8),
								s.Padding(8, 12),
							).Children(func() {
								ui.Text(okMsg).Style(s.FontSize(12), s.TextColor(emeraldBadgeTextColor()), s.LineHeight(1.45), tnumAttr())
							})
						})
						return
					}
					if failMsg := attTestErrMsg.Get(); failMsg != "" {
						ui.Box().Style(s.Width(s.Fill), s.PaddingTop(10)).Children(func() {
							flatInlineNotice(s.Palette.Danger, dangerSoftColor(), failMsg)
						})
						return
					}
					ui.Box()
				})

				// D5 Option A: gentle inline confirmation when saving unverified S3 draft
				ui.Show(attConfirmUnverified.Get, func() {
					ui.Box().Style(s.Width(s.Fill), s.PaddingTop(10)).Children(func() {
						ui.Row().Style(
							s.Width(s.Fill),
							s.Background(warnSoftColor()),
							s.BorderWidth(1),
							s.BorderColor(reauthBadgeBgColor()),
							s.Radius(10),
							s.Padding(10, 14),
							s.Align(s.Center),
							s.Justify(s.SpaceBetween),
							s.Wrap(true),
							s.Gap(10),
						).Children(func() {
							ui.Text("当前对象存储配置尚未测试通过，仍要保存吗？").Style(
								s.FontSize(12.5),
								s.FontWeight(s.Medium),
								s.TextColor(reauthBadgeTextColor()),
							)
							ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
								ghostActionBtn(sh, "先测试连接", func() {
									runAttachmentStorageTest()
								})
								primaryActionBtn(sh, "仍要保存", func() bool {
									return attSaving.Get() || attTesting.Get()
								}, func() {
									runAttachmentStorageSave()
								})
							})
						})
					})
				})

				// Bottom Action Bar
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.PaddingTop(10),
					s.Gap(12),
				).Children(func() {
					ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Dynamic(func() {
							if en := attErrNote.Get(); en != "" {
								ui.Text(en).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
								return
							}
							if sn := attSavedNote.Get(); sn != "" {
								ui.Text(sn).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
								return
							}
							ui.Box()
						})
					})
					ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
						ui.Show(func() bool {
							return attDriverSig.Get() == protocol.AttachmentStorageDriverS3
						}, func() {
							testBtn := ui.ButtonBase().
								Label("测试连接").
								Style(
									s.Padding(6, 13),
									s.Radius(sh.PillRadius()),
									s.Background(elevatedSurfaceColor()),
									s.BorderWidth(1),
									s.BorderColor(btnBorderColor()),
									s.Hover(s.Background(hoverSurfaceColor())),
									s.Pressed(s.Scale(0.96)),
									s.Disabled(s.Opacity(0.45)),
									ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
								).
								OnClick(func() {
									runAttachmentStorageTest()
								}).
								Children(func() {
									ui.Text(func() string {
										if attTesting.Get() {
											return "测试中…"
										}
										return "测试连接"
									}).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
								})
							testBtn.Disabled(func() bool { return attTesting.Get() || attSaving.Get() })
						})

						saveBtn := ui.ButtonBase().
							Label("保存配置").
							Style(
								s.Padding(6.5, 15),
								s.Radius(sh.PillRadius()),
								s.Background(s.Palette.Accent),
								s.Hover(s.Background(s.Palette.AccentHover)),
								s.Pressed(s.Background(s.Palette.AccentPressed), s.Scale(0.96)),
								s.Disabled(s.Opacity(0.35)),
								ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
							).
							OnClick(func() {
								if attSaving.Peek() || attTesting.Peek() {
									return
								}
								attErrNote.Set("")
								attSavedNote.Set("")
								if attDriverSig.Peek() == protocol.AttachmentStorageDriverS3 {
									draft := buildAttS3Draft()
									if msg := validateAttS3Draft(draft, true); msg != "" {
										attErrNote.Set(msg)
										return
									}
									if !attTestPassedSig.Peek() {
										attConfirmUnverified.Set(true)
										return
									}
								}
								runAttachmentStorageSave()
							}).
							Children(func() {
								ui.Text(func() string {
									if attSaving.Get() {
										return "保存中…"
									}
									return "保存配置"
								}).Style(
									s.FontSize(12.5),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.AccentText),
								)
							})
						saveBtn.Disabled(func() bool { return attSaving.Get() || attTesting.Get() })
					})
				})
			})

			// --- Outbound Network SSRF Protection (V2.6.1: 3-tier mode + conditional Fake-IP CIDRs) ---
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("出站网络防护", func() {
					ui.Dynamic(func() {
						activeMode := protocol.OutboundSSRFModeStrict
						if cfg := sh.App.AdminSettings.Get(); cfg != nil && cfg.OutboundSSRFMode.IsValid() {
							activeMode = cfg.OutboundSSRFMode
						}
						switch activeMode {
						case protocol.OutboundSSRFModeTransparentProxy:
							statusPill("兼容透明代理（Fake-IP）", activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
						case protocol.OutboundSSRFModeBasic:
							statusPill("基础防护", s.Palette.Warning, warnSoftColor())
						default:
							statusPill("严格防护", activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
						}
					})
				})

				type ssrfModeOption struct {
					mode  protocol.OutboundSSRFMode
					title string
					desc  string
				}
				ssrfOptions := []ssrfModeOption{
					{
						mode:  protocol.OutboundSSRFModeStrict,
						title: "严格防护（默认）",
						desc:  "拦截所有私网、本机回环与云元数据地址，适合公网直连服务器。",
					},
					{
						mode:  protocol.OutboundSSRFModeTransparentProxy,
						title: "兼容透明代理（Fake-IP）",
						desc:  "允许外部域名解析到透明代理 Fake-IP 网段（适配 sing-box / Clash / Mihomo），同时继续拦截本机、局域网与云元数据地址。",
					},
					{
						mode:  protocol.OutboundSSRFModeBasic,
						title: "基础防护",
						desc:  "仅拦截云元数据、非 HTTP/HTTPS 协议及高危数据库/SSH 端口，适合由代理或防火墙统一管控网络边界的自托管环境。",
					},
				}

				insetGroup(func() {
					for idx, opt := range ssrfOptions {
						opt := opt
						if idx > 0 {
							insetGroupDivider()
						}
						ui.ButtonBase().
							Label("出站网络防护：" + opt.title).
							Style(
								s.Width(s.Fill),
								s.Padding(12, 16),
								s.Background(s.Transparent),
								s.Hover(s.Background(insetRowHoverColor())),
								ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
							).
							OnClick(func() {
								ssrfModeSig.Set(opt.mode)
								ssrfErrNote.Set("")
								ssrfSavedNote.Set("")
							}).
							Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(12)).Children(func() {
									ui.Box().Style(
										s.Size(18),
										s.MarginTop(2),
										s.Radius(999),
										s.Align(s.Center),
										s.Justify(s.Center),
										s.NoShrink(true),
										s.Dynamic(func() s.Attr {
											if ssrfModeSig.Get() == opt.mode {
												return s.Of(
													s.Background(s.Palette.Accent),
													s.BorderWidth(2),
													s.BorderColor(s.Palette.Accent),
												)
											}
											return s.Of(
												s.Background(s.Transparent),
												s.BorderWidth(1.5),
												s.BorderColor(s.Palette.BorderStrong),
											)
										}),
									).Children(func() {
										ui.Show(func() bool { return ssrfModeSig.Get() == opt.mode }, func() {
											ui.Box().Style(s.Size(6), s.Radius(999), s.Background(s.Palette.AccentText))
										})
									})

									ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
										ui.Text(opt.title).Style(
											s.FontSize(13),
											s.FontWeight(s.Semibold),
											s.TextColor(s.Palette.Text),
										)
										ui.Text(opt.desc).Style(
											s.FontSize(12),
											s.TextColor(s.Palette.TextMuted),
										)
									})
								})
							})
					}

					ui.Show(func() bool {
						return ssrfModeSig.Get() == protocol.OutboundSSRFModeTransparentProxy
					}, func() {
						insetGroupDivider()
						ui.Column().Style(s.Width(s.Fill), s.Padding(12, 16), s.Gap(6)).Children(func() {
							ui.Text("代理 Fake-IP 网段（CIDR）").Style(
								s.FontSize(13),
								s.FontWeight(s.Medium),
								s.TextColor(s.Palette.Text),
							)
							ui.TextInput(ssrfCIDRsSig).
								Placeholder(protocol.DefaultOutboundSSRFFakeIPCIDRs).
								Label("代理 Fake-IP 网段（CIDR）").
								Style(s.Width(s.Fill))
							ui.Text("多个网段用英文逗号分隔；默认已覆盖 sing-box / Clash / Mihomo 常用网段").Style(
								s.FontSize(11),
								s.TextColor(textTertiaryColor()),
							)
						})
					})
				})

				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.PaddingTop(10),
					s.Gap(12),
				).Children(func() {
					ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Dynamic(func() {
							if en := ssrfErrNote.Get(); en != "" {
								ui.Text(en).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
								return
							}
							if sn := ssrfSavedNote.Get(); sn != "" {
								ui.Text(sn).Style(s.FontSize(12), s.TextColor(s.Palette.Success))
								return
							}
							ui.Box()
						})
					})
					primaryActionBtn(sh, "保存", ssrfSaving, func() {
						if ssrfSaving.Peek() {
							return
						}
						ssrfErrNote.Set("")
						ssrfSavedNote.Set("")

						mode := ssrfModeSig.Peek()
						if !mode.IsValid() {
							ssrfErrNote.Set("请选择有效的出站网络防护模式")
							return
						}
						var cidrsPtr *string
						if mode == protocol.OutboundSSRFModeTransparentProxy {
							rawCIDRs := strings.TrimSpace(ssrfCIDRsSig.Peek())
							if rawCIDRs == "" {
								ssrfErrNote.Set("代理 Fake-IP 网段不能为空")
								return
							}
							cidrsPtr = &rawCIDRs
						}

						ssrfSaveGen++
						gen := ssrfSaveGen
						startUID := currentAccountID()
						sessCtx := sh.App.SessionContext()
						ssrfSaving.Set(true)
						go func() {
							updated, err := sh.App.UpdateAdminOutboundSSRF(sessCtx, mode, cidrsPtr)
							sh.App.RunOnUI(func() {
								if !ssrfTabAlive.Load() || ssrfSaveGen != gen || currentAccountID() != startUID {
									return
								}
								ssrfSaving.Set(false)
								if err != nil {
									ssrfErrNote.Set("保存失败：" + formatAdminAPIError(err))
									return
								}
								if updated.OutboundSSRFMode.IsValid() {
									ssrfModeSig.Set(updated.OutboundSSRFMode)
								}
								if strings.TrimSpace(updated.OutboundSSRFFakeIPCIDRs) != "" {
									ssrfCIDRsSig.Set(strings.TrimSpace(updated.OutboundSSRFFakeIPCIDRs))
								}
								ssrfErrNote.Set("")
								ssrfSavedNote.Set("已保存并生效")
							})
						}()
					}).Label("保存出站网络防护")
				})
			})
		})
	})
}

func parseAdminUsageDateRange(fromStr, toStr string) (*time.Time, *time.Time, error) {
	parseOne := func(raw string, endOfDay bool) (*time.Time, error) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return nil, nil
		}
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			u := t.UTC()
			return &u, nil
		}
		if t, err := time.Parse("2006-01-02", raw); err == nil {
			if endOfDay {
				t = t.Add(23*time.Hour + 59*time.Minute + 59*time.Second)
			}
			u := t.UTC()
			return &u, nil
		}
		return nil, fmt.Errorf("日期格式无效，请使用 YYYY-MM-DD（例如 2026-01-01）")
	}

	fromTime, err := parseOne(fromStr, false)
	if err != nil {
		return nil, nil, err
	}
	toTime, err := parseOne(toStr, true)
	if err != nil {
		return nil, nil, err
	}
	if fromTime != nil && toTime != nil && fromTime.After(*toTime) {
		return nil, nil, fmt.Errorf("开始日期不能晚于结束日期")
	}
	return fromTime, toTime, nil
}

func totalTokensFromSummary(sum protocol.TokenUsageSummary) int64 {
	return sum.InputTokens + sum.OutputTokens + sum.CacheReadTokens + sum.CacheWriteTokens
}

// renderMemoryExtractHealthRow renders the D6 single-row "记忆提炼运行状态" indicator
// inside the Admin -> 系统 -> 记忆长期治理 insetGroup (strictly admin-only).
func renderMemoryExtractHealthRow(sh *ShellUI) {
	healthMemo := ui.NewMemo(func() model.MemoryExtractHealthPresentation {
		var health *protocol.MemoryExtractHealthDTO
		if sh != nil && sh.App != nil && sh.App.AdminSettings != nil {
			if cfg := sh.App.AdminSettings.Get(); cfg != nil {
				health = cfg.MemoryExtractHealth
			}
		}
		loc := time.Local
		if sh != nil && sh.App != nil {
			loc = model.LoadLocationOrLocal(sh.App.LocalTimezone())
		}
		return model.FormatMemoryExtractHealth(health, loc, time.Now())
	})

	ui.Row().Style(
		s.Width(s.Fill),
		s.MinHeight(48),
		s.Padding(11, 16),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(14),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
			ui.Text("记忆提炼运行状态").Style(
				s.FontSize(13.5),
				s.FontWeight(s.Medium),
				s.TextColor(s.Palette.Text),
			)
			ui.Show(func() bool {
				p := healthMemo.Get()
				return p.State == model.MemoryExtractHealthStateDegraded && p.Reason != ""
			}, func() {
				ui.Box().
					Label("记忆提炼失败原因").
					Tooltip(func() string {
						return healthMemo.Get().Reason
					}).
					Style(s.Width(s.Fill), s.MinWidth(0)).
					Children(func() {
						ui.Text(func() string {
							return healthMemo.Get().Reason
						}).Style(
							s.FontSize(12),
							s.TextColor(reauthBadgeTextColor()),
							s.LineHeight(1.4),
							s.MaxLines(2),
						)
					})
			})
		})

		ui.Row().Style(s.Align(s.Center), s.Justify(s.End), s.Gap(7), s.NoShrink(true)).Children(func() {
			statusDot(textTertiaryColor()).Style(s.Dynamic(func() s.Attr {
				switch healthMemo.Get().State {
				case model.MemoryExtractHealthStateOK:
					return s.Background(memoryHealthOKDotColor())
				case model.MemoryExtractHealthStateDegraded:
					return s.Background(s.Palette.Warning)
				default:
					return s.Background(textTertiaryColor())
				}
			}))
			ui.Text(func() string {
				return healthMemo.Get().StatusText
			}).Style(
				s.FontSize(12),
				s.SingleLine(true),
				tnumAttr(),
				s.Dynamic(func() s.Attr {
					if healthMemo.Get().State == model.MemoryExtractHealthStateDegraded {
						return s.Of(s.FontWeight(s.Medium), s.TextColor(reauthBadgeTextColor()))
					}
					return s.TextColor(s.Palette.TextMuted)
				}),
			)
		})
	})
}

func renderAdminUsageTab(sh *ShellUI) {
	tabAlive := true
	var queryGen uint64
	ui.OnCleanup(func() {
		tabAlive = false
		queryGen++
	})
	currentAccountID := func() string {
		if u := sh.App.CurrentUser.Peek(); u != nil {
			return u.ID
		}
		return ""
	}

	quickPeriodIdx := ui.NewSignal(3) // 0=今日, 1=近 7 天, 2=本月, 3=累计
	rankTabIdx := ui.NewSignal(0)     // 0=按用户, 1=按模型
	fromInput := ui.NewSignal("")
	toInput := ui.NewSignal("")
	filterErr := ui.NewSignal("")
	loading := ui.NewSignal(false)

	userWatchInit := false
	ui.Watch(sh.App.CurrentUser.Get, func(_, _ *protocol.UserDTO) {
		if !userWatchInit {
			userWatchInit = true
			return
		}
		queryGen++
		loading.Set(false)
		filterErr.Set("")
	})

	runQuery := func() {
		fromTime, toTime, err := parseAdminUsageDateRange(fromInput.Peek(), toInput.Peek())
		if err != nil {
			filterErr.Set(err.Error())
			return
		}
		filterErr.Set("")
		queryGen++
		gen := queryGen
		startUID := currentAccountID()
		loading.Set(true)
		go func() {
			err := sh.App.LoadAdminUsage(context.Background(), fromTime, toTime)
			sh.App.RunOnUI(func() {
				if !tabAlive || queryGen != gen || currentAccountID() != startUID {
					return
				}
				loading.Set(false)
				if err != nil {
					filterErr.Set("查询失败：" + formatAdminAPIError(err))
				}
			})
		}()
	}

	quickPeriodInit := false
	ui.Watch(quickPeriodIdx.Get, func(idx, prev int) {
		if !quickPeriodInit {
			quickPeriodInit = true
			return
		}
		if idx == prev {
			return
		}
		now := time.Now()
		todayStr := now.Format("2006-01-02")
		switch idx {
		case 0: // 今日
			fromInput.Set(todayStr)
			toInput.Set(todayStr)
		case 1: // 近 7 天
			fromInput.Set(now.AddDate(0, 0, -6).Format("2006-01-02"))
			toInput.Set(todayStr)
		case 2: // 本月
			first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
			fromInput.Set(first.Format("2006-01-02"))
			toInput.Set(todayStr)
		default: // 累计
			fromInput.Set("")
			toInput.Set("")
		}
		runQuery()
	})

	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12), s.Wrap(true)).Children(func() {
			ui.Text("全站用量").Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
			ui.Segmented(quickPeriodIdx, "今日", "近 7 天", "本月", "累计").
				Label("统计周期").
				Style(s.Width(280))
		})

		// Compact Date Range Filter inside Inset Group
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			insetGroup(func() {
				ui.Row().Style(s.Width(s.Fill), s.Padding(12, 16), s.Align(s.End), s.Gap(10), s.Wrap(true)).Children(func() {
					ui.Box().Style(s.Width(180)).Children(func() {
						ui.Field("开始日期 (from)", func() {
							ui.TextInput(fromInput).Placeholder("YYYY-MM-DD").Label("开始日期 (from)").Style(s.Width(s.Fill), tnumAttr())
						})
					})
					ui.Box().Style(s.Width(180)).Children(func() {
						ui.Field("结束日期 (to)", func() {
							ui.TextInput(toInput).Placeholder("YYYY-MM-DD").Label("结束日期 (to)").Style(s.Width(s.Fill), tnumAttr())
						})
					})
					primaryActionBtn(sh, "查询", loading, runQuery)
					ghostActionBtn(sh, "重置", func() {
						fromInput.Set("")
						toInput.Set("")
						filterErr.Set("")
						runQuery()
					})
				})
			})
			ui.Show(func() bool { return filterErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), filterErr)
			})
		})

		ui.Dynamic(func() {
			au := sh.App.AdminUsage.Get()
			if au == nil {
				insetGroup(func() {
					ui.Row().Style(s.Width(s.Fill), s.Padding(28, 16), s.Justify(s.Center)).Children(func() {
						ui.Text("暂无全站用量数据").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
					})
				})
				return
			}

			totalTok := totalTokensFromSummary(au.Total)

			// Group 1: Core Technical Summary (Pure USD, 4 KPI columns inside Inset Group)
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("核心汇总（USD）", nil)
				insetGroup(func() {
					ui.Row().Style(s.Width(s.Fill), s.Padding(14, 16), s.Gap(16)).Children(func() {
						renderAdminKPICell("总费用", formatUSDMicros(au.Total.CostUSDMicros), "全站美元结算")
						renderAdminKPICell("总 Tokens", formatTokenCount(totalTok), fmt.Sprintf("读取 %s", formatTokenCount(au.Total.CacheReadTokens)))
						renderAdminKPICell("缓存命中率", formatPercent(au.Total.CacheHitRate), "Prompt Cache")
						renderAdminKPICell("总请求数", fmt.Sprintf("%d", au.Total.RequestCount), fmt.Sprintf("活跃用户 %d", len(au.ByUser)))
					})
				})
			})

			// Group 2: 4-Dimensional Token Breakdown + Call Type / Call Group Breakdown
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("4 维 Token 明细", nil)
				insetGroup(func() {
					ui.Column().Style(s.Width(s.Fill), s.Padding(14, 16), s.Gap(10)).Children(func() {
						dims := []struct {
							Label string
							Val   int64
							Col   s.Color
						}{
							{"输入", au.Total.InputTokens, chartToneColor("violet", 3)},
							{"输出", au.Total.OutputTokens, chartToneColor("cobalt", 1)},
							{"缓存读取", au.Total.CacheReadTokens, s.Palette.Success},
							{"缓存写入", au.Total.CacheWriteTokens, s.Palette.Warning},
						}
						for _, d := range dims {
							pct := float32(0)
							if totalTok > 0 {
								pct = float32(d.Val) * 100 / float32(totalTok)
							}
							renderProportionBarRow(d.Label, pct, d.Col, formatTokenCount(d.Val), fmt.Sprintf("%.0f%%", pct))
						}
					})
				})
			})

			if len(au.ByCallType) > 0 || len(au.ByCallGroup) > 0 {
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					sectionHeader("按调用分类", nil)
					insetGroup(func() {
						ui.Column().Style(s.Width(s.Fill), s.Padding(14, 16), s.Gap(10)).Children(func() {
							if len(au.ByCallType) > 0 {
								var totalM int64
								for _, ct := range au.ByCallType {
									totalM += ct.Summary.CostUSDMicros
								}
								for _, ct := range au.ByCallType {
									pct := float32(0)
									if totalM > 0 {
										pct = float32(ct.Summary.CostUSDMicros) * 100 / float32(totalM)
									}
									col := chartToneColor("cobalt", 1)
									switch ct.CallType {
									case protocol.CallTypeTopicRouting, protocol.CallTypeMemoryRewrite:
										col = chartToneColor("cyan", 4)
									case protocol.CallTypeMemoryExtract, protocol.CallTypeMemorySleep:
										col = s.Palette.Warning
									case protocol.CallTypeContextCompact:
										col = s.LightDark(s.Hex("#7B5CE8"), s.Hex("#9E82FF"))
									case protocol.CallTypeMemoryEmbedding:
										col = s.Palette.Success
									case protocol.CallTypeScheduledRun:
										col = s.LightDark(s.Hex("#0F9B8E"), s.Hex("#25C4B5"))
									}
									renderProportionBarRow(
										callTypeLabel(ct.CallType),
										pct,
										col,
										formatUSDMicros(ct.Summary.CostUSDMicros),
										fmt.Sprintf("%d 次", ct.Summary.RequestCount),
									)
								}
								return
							}
							var totalM int64
							for _, g := range au.ByCallGroup {
								totalM += g.Summary.CostUSDMicros
							}
							for _, g := range au.ByCallGroup {
								pct := float32(0)
								if totalM > 0 {
									pct = float32(g.Summary.CostUSDMicros) * 100 / float32(totalM)
								}
								col := chartToneColor("cobalt", 1)
								if g.Group == protocol.CallGroupBackgroundMemory {
									col = s.Palette.Warning
								} else if g.Group == protocol.CallGroupEmbedding {
									col = s.Palette.Success
								} else if g.Group == protocol.CallGroupScheduled {
									col = s.LightDark(s.Hex("#0F9B8E"), s.Hex("#25C4B5"))
								}
								renderProportionBarRow(
									callGroupLabel(g.Group),
									pct,
									col,
									formatUSDMicros(g.Summary.CostUSDMicros),
									fmt.Sprintf("%.0f%%", pct),
								)
							}
						})
					})
				})
			}

			// Group 3: Detailed Ranking (Segmented 按用户 | 按模型, pure USD)
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader("明细排行", func() {
					ui.Segmented(rankTabIdx, "按用户", "按模型").
						Label("明细排行维度").
						Style(s.Width(176))
				})

				insetGroup(func() {
					ui.Dynamic(func() {
						if rankTabIdx.Get() == 1 {
							if len(au.ByModel) == 0 {
								ui.Row().Style(s.Width(s.Fill), s.Padding(24, 16), s.Justify(s.Center)).Children(func() {
									ui.Text("暂无按模型记录").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
								})
								return
							}
							ui.Row().Style(s.Width(s.Fill), s.Padding(10, 16), s.Gap(8)).Children(func() {
								ui.Text("模型").Style(s.Grow(1), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
								ui.Text("供应商").Style(s.Width(100), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
								ui.Text("请求").Style(s.Width(64), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
								ui.Text("Tokens").Style(s.Width(84), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
								ui.Text("费用 (USD)").Style(s.Width(90), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
							})
							for _, r := range au.ByModel {
								insetGroupDivider()
								ui.Row().Style(
									s.Width(s.Fill),
									s.Padding(12, 16),
									s.Align(s.Center),
									s.Gap(8),
									s.Hover(s.Background(insetRowHoverColor())),
									ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
								).Children(func() {
									ui.Text(r.ModelName).Style(s.Grow(1), s.FontSize(13), s.FontWeight(s.Medium), s.SingleLine(true))
									ui.Text(providerLabel(protocol.ModelProvider(r.Provider))).Style(s.Width(100), s.FontSize(12), s.TextColor(s.Palette.TextMuted))
									ui.Textf("%d", r.Summary.RequestCount).Style(s.Width(64), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
									ui.Text(formatTokenCount(totalTokensFromSummary(r.Summary))).Style(s.Width(84), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
									ui.Text(formatUSDMicros(r.Summary.CostUSDMicros)).Style(s.Width(90), s.FontSize(13), s.FontWeight(s.Medium), s.TextAlign(s.End), tnumAttr())
								})
							}
							return
						}

						if len(au.ByUser) == 0 {
							ui.Row().Style(s.Width(s.Fill), s.Padding(24, 16), s.Justify(s.Center)).Children(func() {
								ui.Text("暂无按用户记录").Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
							})
							return
						}
						ui.Row().Style(s.Width(s.Fill), s.Padding(10, 16), s.Gap(8)).Children(func() {
							ui.Text("用户").Style(s.Grow(1), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
							ui.Text("请求").Style(s.Width(64), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
							ui.Text("Tokens").Style(s.Width(84), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
							ui.Text("缓存命中").Style(s.Width(76), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
							ui.Text("费用 (USD)").Style(s.Width(90), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
						})
						for _, r := range au.ByUser {
							insetGroupDivider()
							ui.Row().Style(
								s.Width(s.Fill),
								s.Padding(12, 16),
								s.Align(s.Center),
								s.Gap(8),
								s.Hover(s.Background(insetRowHoverColor())),
								ui.Animate(&ui.Transition{Colors: true, Animation: animPress120}),
							).Children(func() {
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
									ui.Text(r.Nickname).Style(s.FontSize(13), s.FontWeight(s.Medium), s.SingleLine(true))
									ui.Text(r.Email).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()), s.SingleLine(true))
								})
								ui.Textf("%d", r.Summary.RequestCount).Style(s.Width(64), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
								ui.Text(formatTokenCount(totalTokensFromSummary(r.Summary))).Style(s.Width(84), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
								ui.Text(formatPercent(r.Summary.CacheHitRate)).Style(s.Width(76), s.FontSize(12.5), s.TextAlign(s.End), tnumAttr())
								ui.Text(formatUSDMicros(r.Summary.CostUSDMicros)).Style(s.Width(90), s.FontSize(13), s.FontWeight(s.Medium), s.TextAlign(s.End), tnumAttr())
							})
						}
					})
				})
			})
		})
	})
}

func renderAdminKPICell(label, value, sub string) {
	ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(3)).Children(func() {
		ui.Text(label).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		ui.Text(value).Style(s.FontSize(22), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text), tnumAttr())
		if sub != "" {
			ui.Text(sub).Style(s.FontSize(11.5), s.TextColor(textTertiaryColor()), tnumAttr())
		}
	})
}

func decisionProtocolShortLabel(p protocol.DecisionProtocol) string {
	switch p {
	case protocol.DecisionProtocolSystemOne:
		return "System One"
	case protocol.DecisionProtocolGemini:
		return "Gemini 决策"
	default:
		return "OpenAI 决策"
	}
}

func decisionProtocolDefaultBaseURL(p protocol.DecisionProtocol) string {
	switch p {
	case protocol.DecisionProtocolSystemOne:
		return "https://api.typesafe.ai/v1"
	case protocol.DecisionProtocolGemini:
		return "https://generativelanguage.googleapis.com/v1beta"
	default:
		return "https://api.openai.com/v1"
	}
}

func isOfficialDefaultDecisionBaseURL(raw string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	return trimmed == "" ||
		trimmed == "https://api.openai.com/v1" ||
		trimmed == "https://api.typesafe.ai/v1" ||
		trimmed == "https://generativelanguage.googleapis.com/v1beta"
}

func decisionProtocolModelPlaceholder(p protocol.DecisionProtocol) string {
	switch p {
	case protocol.DecisionProtocolSystemOne:
		return "jev-latest"
	case protocol.DecisionProtocolGemini:
		return "gemini-decision-1"
	default:
		return "gpt-6-luna"
	}
}
