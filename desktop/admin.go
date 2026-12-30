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

func embeddingSwitchWarningText() string {
	return tUI("admin.emb_switch_warn")
}

func secretInputPlaceholder(hasSaved bool, masked, emptyPlaceholder string) string {
	if !hasSaved {
		return emptyPlaceholder
	}
	if m := strings.TrimSpace(masked); m != "" {
		return tUIf("admin.secret_saved_masked", m)
	}
	return tUI("admin.secret_saved_plain")
}

func isDecisionConfigConfigured(cfg *protocol.DecisionConfigDTO) bool {
	if cfg == nil {
		return false
	}
	return strings.TrimSpace(cfg.ModelID) != "" && (cfg.HasAPIKey || cfg.AllowPrivateIP)
}

func isEmbeddingConfigConfigured(cfg *model.AdminEmbeddingConfigDTO) bool {
	if cfg == nil {
		return false
	}
	return strings.TrimSpace(cfg.ProviderModelID) != "" && cfg.HasAPIKey
}

func isWebSearchConfigured(cfg *protocol.WebSearchConfigDTO) bool {
	return cfg != nil && cfg.HasAPIKey
}

func exaSearchTypeOptionLabel(v string) string {
	switch protocol.ExaSearchType(v) {
	case protocol.ExaSearchTypeLite:
		return tUI("admin.exa.type_lite")
	case protocol.ExaSearchTypeDeepLite:
		return tUI("admin.exa.type_deep_lite")
	case protocol.ExaSearchTypeDeep:
		return tUI("admin.exa.type_deep")
	default:
		return tUI("admin.exa.type_auto")
	}
}

func exaContentModeOptionLabel(v string) string {
	switch protocol.ExaContentMode(v) {
	case protocol.ExaContentModeText:
		return tUI("admin.exa.content_text")
	default:
		return tUI("admin.exa.content_highlights")
	}
}

func exaMaxAgeOptionLabel(v string) string {
	switch strings.TrimSpace(v) {
	case "24":
		return tUI("admin.exa.age_24")
	case "1":
		return tUI("admin.exa.age_1")
	case "0":
		return tUI("admin.exa.age_0")
	default:
		return tUI("admin.exa.age_default")
	}
}

func scheduleTransientSavedNote(sh *ShellUI, alive *atomic.Bool, gen *atomic.Uint64, sig *ui.Signal[string], text string) {
	if sig == nil {
		return
	}
	myGen := gen.Add(1)
	sig.Set(text)
	time.AfterFunc(3*time.Second, func() {
		if sh == nil || sh.App == nil {
			return
		}
		sh.App.RunOnUI(func() {
			if alive != nil && !alive.Load() {
				return
			}
			if gen.Load() != myGen {
				return
			}
			sig.Set("")
		})
	})
}

func renderModalTestSuccessBanner(msgSig *ui.Signal[string]) {
	ui.Show(func() bool { return msgSig.Get() != "" }, func() {
		ui.Box().Style(
			s.Width(s.Fill),
			s.Background(emeraldBadgeBgColor()),
			s.Radius(8),
			s.Padding(8, 12),
		).Children(func() {
			ui.Text(msgSig).Style(
				s.FontSize(12),
				s.TextColor(emeraldBadgeTextColor()),
				s.LineHeight(1.45),
				tnumAttr(),
			)
		})
	})
}

func renderSingleInstanceConfigCard(
	sh *ShellUI,
	sectionTitleKey string,
	savedNote *ui.Signal[string],
	pageErr *ui.Signal[string],
	toggleSig *ui.Signal[bool],
	toggleBusy *ui.Signal[bool],
	onOpenModal func(),
	describe func() (configured bool, primary, secondary string),
) {
	ui.Dynamic(func() {
		_ = activeUILang(sh)
		sectionTitle := tr(sh, sectionTitleKey)
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			sectionHeader(sectionTitle, func() {
				ui.Show(func() bool { return savedNote != nil && savedNote.Get() != "" }, func() {
					ui.Text(savedNote).Style(s.FontSize(12), s.TextColor(emeraldBadgeTextColor()))
				})
			})

			ui.Show(func() bool { return pageErr != nil && pageErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), pageErr)
			})

			insetGroup(func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					configured, primary, secondary := describe()
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(14, 16),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(12),
					).Children(func() {
						if !configured {
							ui.Text(tr(sh, "admin.single_unconfigured")).Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
							ghostActionBtn(sh, tr(sh, "admin.single_configure_btn"), onOpenModal).Label(trf(sh, "admin.single_configure_a11y", sectionTitle))
							return
						}
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
							ui.Text(primary).Style(
								s.FontSize(14),
								s.FontWeight(s.Semibold),
								s.TextColor(s.Palette.Text),
								s.SingleLine(true),
							)
							if strings.TrimSpace(secondary) != "" {
								ui.Text(secondary).Style(
									s.FontSize(12),
									s.TextColor(s.Palette.TextMuted),
									s.SingleLine(true),
									tnumAttr(),
								)
							}
						})
						ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
							sw := fairySwitch(toggleSig, "").Label(trf(sh, "admin.single_enable_a11y", sectionTitle))
							if toggleBusy != nil {
								sw.Disabled(toggleBusy.Get)
							}
							ghostActionBtn(sh, tr(sh, "common.edit"), onOpenModal).Label(trf(sh, "admin.single_edit_a11y", sectionTitle))
						})
					})
				})
			})
		})
	})
}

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
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Column().Style(
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Gap(12),
				).Children(func() {
					ui.Text(tr(sh, "admin.no_access")).Style(s.FontSize(16), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Danger))
					ghostActionBtn(sh, tr(sh, "settings.back_to_chat"), func() { sh.ActiveRoute.Set(RouteChat) })
				})
			})
		})
		return
	}

	ctx := ui.Current()
	isMac := sh.IsMacOS()

	ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		// Left 208px Admin Navigation Rail (vibrancy-aware with opaque fallback)
		ui.Column().Style(
			s.Width(208),
			s.NoShrink(true),
			s.Height(s.Fill),
			sidebarSurfaceAttr(),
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

			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(6, 12, 12, 12),
					s.Align(s.Center),
					s.Gap(10),
				).Children(func() {
					renderBorderlessIconBtn(sh, tr(sh, "common.back"), tr(sh, "settings.back_to_chat"), "arrow.left", svgArrowLeft, 26, 7, 14, false, func() {
						sh.ActiveRoute.Set(RouteChat)
					})
					ui.Text(tr(sh, "admin.title")).Style(typoSubheadline(), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
				})
			})

			ui.Column().Style(s.Width(s.Fill), s.Padding(2, 10), s.Gap(3)).Children(func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
					active := sh.AdminTab.Get()
					pending := pendingUserCount(sh.App.AdminUsers.Get())
					renderNavSidebarItem(sh, tr(sh, "admin.tab.models"), active == AdminTabModels, 0, func() {
						sh.AdminTab.Set(AdminTabModels)
						if sh.App != nil && sh.App.Client != nil && sh.App.AdminDecisionConfig.Peek() == nil {
							go func() { _, _ = sh.App.LoadAdminDecisionConfig(sh.App.SessionContext()) }()
						}
					})
					renderNavSidebarItem(sh, tr(sh, "admin.tab.connections"), active == AdminTabConnections, 0, func() {
						sh.AdminTab.Set(AdminTabConnections)
						go func() { _ = sh.App.LoadAdminConnections(sh.App.SessionContext()) }()
					})
					renderNavSidebarItem(sh, tr(sh, "admin.tab.users"), active == AdminTabUsers, pending, func() {
						sh.AdminTab.Set(AdminTabUsers)
					})
					renderNavSidebarItem(sh, tr(sh, "admin.tab.system"), active == AdminTabSystem, 0, func() {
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
					renderNavSidebarItem(sh, tr(sh, "admin.tab.usage"), active == AdminTabUsage, 0, func() {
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
		if !on && !modalSaving.Peek() {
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
					lookupMessage.Set(tr(sh, "admin.models.lookup_miss"))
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
					msg = tr(sh, "admin.models.lookup_miss")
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
					discoverErr.Set(trf(sh, "admin.models.discover_fail", formatAdminAPIError(err)))
					discoveredModels.Set(nil)
					manualModelMode.Set(true)
					return
				}
				if len(resp.Models) == 0 {
					discoverErr.Set(tr(sh, "admin.models.discover_empty"))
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
						bgErrNote.Set(trf(sh, "admin.models.save_failed", formatAdminAPIError(err)))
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
					bgSavedNote.Set(tr(sh, "common.saved"))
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
		_ = activeUILang(sh)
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
			{label: trLive(sh, "admin.models.slot_extract"), ptr: cfg.ExtractModelID},
			{label: trLive(sh, "admin.models.slot_compact"), ptr: cfg.ContextCompactModelID},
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
		return trfLive(sh, "admin.models.invalid_aux_warn", strings.Join(invalid, trLive(sh, "admin.models.slot_sep")))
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
			_ = activeUILang(sh)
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
					idToName[id] = tr(sh, "admin.models.removed_model")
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

	// --- Group 3: Dedicated Decision Model Config (V2.18 Single-Instance Summary + 480px Modal) ---
	type decisionDraftSnapshot struct {
		Protocol     string
		BaseURL      string
		APIKey       string
		ModelID      string
		PriceUSD     string
		AllowPrivate bool
	}

	initDecCfg := sh.App.AdminDecisionConfig.Peek()
	initDecEnabled := initDecCfg != nil && initDecCfg.Enabled
	decToggleSig := ui.NewSignal(initDecEnabled)
	decToggleBusy := ui.NewSignal(false)
	decPageErr := ui.NewSignal("")
	decSavedNote := ui.NewSignal("")
	var decSavedNoteGen atomic.Uint64
	lastSyncedDecEnabled := initDecEnabled

	decModalOpen := ui.NewSignal(false)
	decModalWasConfigured := ui.NewSignal(false)
	decProtocol := ui.NewSignal(string(protocol.DecisionProtocolOpenAI))
	decBaseURL := ui.NewSignal("")
	decAPIKey := ui.NewSignal("")
	decModelID := ui.NewSignal("")
	decPriceUSD := ui.NewSignal("0.10")
	decAllowPrivate := ui.NewSignal(false)
	decSaving := ui.NewSignal(false)
	decTesting := ui.NewSignal(false)
	decModalErr := ui.NewSignal("")
	decTestOKNote := ui.NewSignal("")
	var decModalGen, decToggleGen uint64

	syncedDecProtocol := string(protocol.DecisionProtocolOpenAI)
	lastDecDraftSnap := decisionDraftSnapshot{
		Protocol: string(protocol.DecisionProtocolOpenAI),
		PriceUSD: "0.10",
	}

	hydrateDecModal := func(cfg *protocol.DecisionConfigDTO) {
		nextProto := string(protocol.DecisionProtocolOpenAI)
		nextBaseURL := ""
		nextModelID := ""
		nextPrice := "0.10"
		nextAllowPriv := false
		if cfg != nil {
			if cfg.Protocol.IsValid() {
				nextProto = string(cfg.Protocol)
			}
			nextBaseURL = strings.TrimSpace(cfg.BaseURL)
			nextModelID = strings.TrimSpace(cfg.ModelID)
			nextPrice = formatUSDPerMillionInput(cfg.PriceInputMicros)
			nextAllowPriv = cfg.AllowPrivateIP
		}
		nextSnap := decisionDraftSnapshot{
			Protocol:     nextProto,
			BaseURL:      nextBaseURL,
			APIKey:       "",
			ModelID:      nextModelID,
			PriceUSD:     nextPrice,
			AllowPrivate: nextAllowPriv,
		}
		syncedDecProtocol = nextProto
		lastDecDraftSnap = nextSnap
		decProtocol.Set(nextProto)
		decBaseURL.Set(nextBaseURL)
		decAPIKey.Set("")
		decModelID.Set(nextModelID)
		decPriceUSD.Set(nextPrice)
		decAllowPrivate.Set(nextAllowPriv)
	}

	// Sync summary row switch with passive server hydration.
	ui.Watch(func() *protocol.DecisionConfigDTO { return sh.App.AdminDecisionConfig.Get() }, func(cfg, _ *protocol.DecisionConfigDTO) {
		if decToggleBusy.Peek() {
			return
		}
		nextEnabled := cfg != nil && cfg.Enabled
		if nextEnabled != lastSyncedDecEnabled {
			lastSyncedDecEnabled = nextEnabled
			decToggleSig.Set(nextEnabled)
		}
	})

	// Summary row direct toggle switch (value-comparison guard, rollback on error).
	decToggleWatchInit := false
	ui.Watch(decToggleSig.Get, func(on, prev bool) {
		if !decToggleWatchInit {
			decToggleWatchInit = true
			return
		}
		if on == lastSyncedDecEnabled || on == prev {
			return
		}
		if decToggleBusy.Peek() {
			decToggleSig.Set(lastSyncedDecEnabled)
			return
		}
		cfg := sh.App.AdminDecisionConfig.Peek()
		if !isDecisionConfigConfigured(cfg) {
			decToggleSig.Set(lastSyncedDecEnabled)
			return
		}
		lastSyncedDecEnabled = on
		decToggleBusy.Set(true)
		decPageErr.Set("")
		decToggleGen++
		gen := decToggleGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		priceIn := cfg.PriceInputMicros
		proto := cfg.Protocol
		if !proto.IsValid() {
			proto = protocol.DecisionProtocolOpenAI
		}
		req := protocol.UpdateDecisionConfigRequest{
			Enabled:          on,
			Protocol:         proto,
			BaseURL:          strings.TrimSpace(cfg.BaseURL),
			APIKey:           "",
			ModelID:          strings.TrimSpace(cfg.ModelID),
			DisplayName:      strings.TrimSpace(cfg.DisplayName),
			PriceInputMicros: &priceIn,
			AllowPrivateIP:   cfg.AllowPrivateIP,
		}
		go func(r protocol.UpdateDecisionConfigRequest, prevVal bool, g uint64, uid string, reqCtx context.Context) {
			updated, err := sh.App.SaveAdminDecisionConfig(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || decToggleGen != g || currentAccountID() != uid {
					return
				}
				decToggleBusy.Set(false)
				if err != nil {
					lastSyncedDecEnabled = prevVal
					decToggleSig.Set(prevVal)
					decPageErr.Set(formatAdminAPIError(err))
					return
				}
				lastSyncedDecEnabled = updated.Enabled
				decToggleSig.Set(updated.Enabled)
				decPageErr.Set("")
			})
		}(req, prev, gen, startUID, sessCtx)
	})

	decModalOpenInit := false
	ui.Watch(decModalOpen.Get, func(on, _ bool) {
		if !decModalOpenInit {
			decModalOpenInit = true
			return
		}
		if !on && !decSaving.Peek() {
			decModalGen++
			decAPIKey.Set("")
			decModalErr.Set("")
			decTestOKNote.Set("")
			decSaving.Set(false)
			decTesting.Set(false)
		}
	})

	openDecModal := func() {
		decModalGen++
		cfg := sh.App.AdminDecisionConfig.Peek()
		decModalWasConfigured.Set(isDecisionConfigConfigured(cfg))
		hydrateDecModal(cfg)
		decModalErr.Set("")
		decTestOKNote.Set("")
		decPageErr.Set("")
		decSavedNote.Set("")
		decSaving.Set(false)
		decTesting.Set(false)
		decModalOpen.Set(true)
	}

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
		decModalErr.Set("")
	})

	// Clear stale test/save banners immediately whenever the admin edits any draft field.
	decDraftWatchInit := false
	ui.Watch(func() decisionDraftSnapshot {
		return decisionDraftSnapshot{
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
		decModalErr.Set("")
	})

	// --- Group 4: Embedding Model Config (V2.18 Single-Instance Summary + 480px Modal) ---
	type embeddingDraftSnapshot struct {
		Provider    string
		BaseURL     string
		ModelID     string
		DisplayName string
		APIKey      string
		Dimensions  string
		PriceUSD    string
	}

	initEmbCfg := sh.App.AdminEmbeddingConfig.Peek()
	initEmbEnabled := initEmbCfg != nil && initEmbCfg.Enabled
	embToggleSig := ui.NewSignal(initEmbEnabled)
	embToggleBusy := ui.NewSignal(false)
	embPageErr := ui.NewSignal("")
	embSavedNote := ui.NewSignal("")
	var embSavedNoteGen atomic.Uint64
	lastSyncedEmbEnabled := initEmbEnabled

	embModalOpen := ui.NewSignal(false)
	embModalWasConfigured := ui.NewSignal(false)
	embProvider := ui.NewSignal(string(protocol.ProviderOpenAICompat))
	embBaseURL := ui.NewSignal("")
	embModelID := ui.NewSignal("")
	embDisplayName := ui.NewSignal("")
	embAPIKey := ui.NewSignal("")
	embDimensions := ui.NewSignal("1536")
	embPriceUSD := ui.NewSignal("0.13")
	embErr := ui.NewSignal("")
	embTestOKNote := ui.NewSignal("")
	embSaving := ui.NewSignal(false)
	embTesting := ui.NewSignal(false)
	embSwitchConfirmOpen := ui.NewSignal(false)
	var embModalGen, embToggleGen uint64

	lastEmbDraftSnap := embeddingDraftSnapshot{
		Provider:   string(protocol.ProviderOpenAICompat),
		Dimensions: "1536",
		PriceUSD:   "0.13",
	}

	ui.OnCleanup(func() {
		tabAlive.Store(false)
		modalGen++
		discoverSeq++
		lookupSeq++
		bgSaveSeq++
		decModalGen++
		decToggleGen++
		decSavedNoteGen.Add(1)
		embModalGen++
		embToggleGen++
		embSavedNoteGen.Add(1)
	})

	modelsUserWatchInit := false
	ui.Watch(sh.App.CurrentUser.Get, func(_, _ *protocol.UserDTO) {
		if !modelsUserWatchInit {
			modelsUserWatchInit = true
			return
		}
		decModalGen++
		decToggleGen++
		decSavedNoteGen.Add(1)
		decAPIKey.Set("")
		decModalErr.Set("")
		decTestOKNote.Set("")
		decPageErr.Set("")
		decSavedNote.Set("")
		decSaving.Set(false)
		decTesting.Set(false)
		decToggleBusy.Set(false)
		decModalOpen.Set(false)

		embModalGen++
		embToggleGen++
		embSavedNoteGen.Add(1)
		embAPIKey.Set("")
		embErr.Set("")
		embTestOKNote.Set("")
		embPageErr.Set("")
		embSavedNote.Set("")
		embSaving.Set(false)
		embTesting.Set(false)
		embToggleBusy.Set(false)
		embModalOpen.Set(false)
		embSwitchConfirmOpen.Set(false)
	})

	ui.Watch(func() *model.AdminEmbeddingConfigDTO { return sh.App.AdminEmbeddingConfig.Get() }, func(cfg, _ *model.AdminEmbeddingConfigDTO) {
		if embToggleBusy.Peek() {
			return
		}
		nextEnabled := cfg != nil && cfg.Enabled
		if nextEnabled != lastSyncedEmbEnabled {
			lastSyncedEmbEnabled = nextEnabled
			embToggleSig.Set(nextEnabled)
		}
	})

	embToggleWatchInit := false
	ui.Watch(embToggleSig.Get, func(on, prev bool) {
		if !embToggleWatchInit {
			embToggleWatchInit = true
			return
		}
		if on == lastSyncedEmbEnabled || on == prev {
			return
		}
		if embToggleBusy.Peek() {
			embToggleSig.Set(lastSyncedEmbEnabled)
			return
		}
		cfg := sh.App.AdminEmbeddingConfig.Peek()
		if !isEmbeddingConfigConfigured(cfg) {
			embToggleSig.Set(lastSyncedEmbEnabled)
			return
		}
		lastSyncedEmbEnabled = on
		embToggleBusy.Set(true)
		embPageErr.Set("")
		embToggleGen++
		gen := embToggleGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		req := model.UpdateAdminEmbeddingConfigRequest{
			Provider:         strings.TrimSpace(cfg.Provider),
			BaseURL:          strings.TrimSpace(cfg.BaseURL),
			ProviderModelID:  strings.TrimSpace(cfg.ProviderModelID),
			DisplayName:      strings.TrimSpace(cfg.DisplayName),
			APIKey:           "",
			Dimensions:       cfg.Dimensions,
			PriceInputMicros: cfg.PriceInputMicros,
			Enabled:          on,
		}
		go func(r model.UpdateAdminEmbeddingConfigRequest, prevVal bool, g uint64, uid string, reqCtx context.Context) {
			updated, err := sh.App.SaveAdminEmbeddingConfig(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || embToggleGen != g || currentAccountID() != uid {
					return
				}
				embToggleBusy.Set(false)
				if err != nil {
					lastSyncedEmbEnabled = prevVal
					embToggleSig.Set(prevVal)
					embPageErr.Set(formatAdminAPIError(err))
					return
				}
				lastSyncedEmbEnabled = updated.Enabled
				embToggleSig.Set(updated.Enabled)
				embPageErr.Set("")
			})
		}(req, prev, gen, startUID, sessCtx)
	})

	hydrateEmbForm := func(cfg *model.AdminEmbeddingConfigDTO) {
		nextSnap := embeddingDraftSnapshot{
			Provider:    string(protocol.ProviderOpenAICompat),
			BaseURL:     "",
			ModelID:     "",
			DisplayName: "",
			APIKey:      "",
			Dimensions:  "1536",
			PriceUSD:    "0.00",
		}
		if cfg != nil {
			if strings.TrimSpace(cfg.Provider) != "" {
				nextSnap.Provider = cfg.Provider
			}
			nextSnap.BaseURL = cfg.BaseURL
			nextSnap.ModelID = cfg.ProviderModelID
			nextSnap.DisplayName = cfg.DisplayName
			if cfg.Dimensions > 0 {
				nextSnap.Dimensions = strconv.Itoa(cfg.Dimensions)
			}
			nextSnap.PriceUSD = formatUSDPerMillionInput(cfg.PriceInputMicros)
		}
		lastEmbDraftSnap = nextSnap
		embProvider.Set(nextSnap.Provider)
		embBaseURL.Set(nextSnap.BaseURL)
		embModelID.Set(nextSnap.ModelID)
		embDisplayName.Set(nextSnap.DisplayName)
		embAPIKey.Set("")
		embDimensions.Set(nextSnap.Dimensions)
		embPriceUSD.Set(nextSnap.PriceUSD)
	}

	embModalOpenInit := false
	ui.Watch(embModalOpen.Get, func(on, _ bool) {
		if !embModalOpenInit {
			embModalOpenInit = true
			return
		}
		if !on && !embSaving.Peek() {
			embModalGen++
			embAPIKey.Set("")
			embErr.Set("")
			embTestOKNote.Set("")
			embSaving.Set(false)
			embTesting.Set(false)
		}
	})

	embDraftWatchInit := false
	ui.Watch(func() embeddingDraftSnapshot {
		return embeddingDraftSnapshot{
			Provider:    embProvider.Get(),
			BaseURL:     embBaseURL.Get(),
			ModelID:     embModelID.Get(),
			DisplayName: embDisplayName.Get(),
			APIKey:      embAPIKey.Get(),
			Dimensions:  embDimensions.Get(),
			PriceUSD:    embPriceUSD.Get(),
		}
	}, func(snap, _ embeddingDraftSnapshot) {
		if !embDraftWatchInit {
			embDraftWatchInit = true
			return
		}
		if snap == lastEmbDraftSnap {
			return
		}
		lastEmbDraftSnap = snap
		embTestOKNote.Set("")
		embErr.Set("")
	})

	openEmbModal := func() {
		embModalGen++
		embSavedNoteGen.Add(1)
		cfg := sh.App.AdminEmbeddingConfig.Peek()
		embModalWasConfigured.Set(isEmbeddingConfigConfigured(cfg))
		hydrateEmbForm(cfg)
		embErr.Set("")
		embTestOKNote.Set("")
		embSavedNote.Set("")
		embPageErr.Set("")
		embSaving.Set(false)
		embTesting.Set(false)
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

	testEmbeddingDraft := func() {
		if embTesting.Peek() || embSaving.Peek() {
			return
		}
		embErr.Set("")
		embTestOKNote.Set("")
		modelIDStr := strings.TrimSpace(embModelID.Peek())
		if modelIDStr == "" {
			embErr.Set(tr(sh, "admin.models.emb_id_req"))
			return
		}
		dims := 0
		if dimsStr := strings.TrimSpace(embDimensions.Peek()); dimsStr != "" {
			v, err := strconv.Atoi(dimsStr)
			if err != nil || v <= 0 {
				embErr.Set(tr(sh, "admin.models.emb_dims_pos"))
				return
			}
			dims = v
		}
		req := protocol.TestEmbeddingConfigRequest{
			Provider:        protocol.ModelProvider(strings.TrimSpace(embProvider.Peek())),
			BaseURL:         strings.TrimSpace(embBaseURL.Peek()),
			ProviderModelID: modelIDStr,
			APIKey:          strings.TrimSpace(embAPIKey.Peek()),
			Dimensions:      dims,
		}
		embTesting.Set(true)
		myEmbGen := embModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		go func(r protocol.TestEmbeddingConfigRequest, gen uint64, uid string, reqCtx context.Context) {
			resp, err := sh.App.TestAdminEmbeddingConfig(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || !embModalOpen.Peek() || embModalGen != gen || currentAccountID() != uid {
					return
				}
				embTesting.Set(false)
				if err != nil {
					embErr.Set(formatAdminAPIError(err))
					return
				}
				if !resp.OK {
					msg := strings.TrimSpace(resp.Message)
					if msg == "" {
						msg = tr(sh, "admin.models.emb_test_fail")
					}
					embErr.Set(msg)
					return
				}
				embTestOKNote.Set(trf(sh, "admin.models.emb_test_ok", resp.LatencyMs, resp.Dimensions))
			})
		}(req, myEmbGen, startUID, sessCtx)
	}

	commitEmbeddingSave := func(_ bool) {
		if embSaving.Peek() || embTesting.Peek() {
			return
		}
		embErr.Set("")
		embTestOKNote.Set("")
		modelIDStr := strings.TrimSpace(embModelID.Peek())
		if modelIDStr == "" {
			embErr.Set(tr(sh, "admin.models.emb_id_req"))
			return
		}
		dimsStr := strings.TrimSpace(embDimensions.Peek())
		dims := 0
		if dimsStr != "" {
			v, err := strconv.Atoi(dimsStr)
			if err != nil || v <= 0 {
				embErr.Set(tr(sh, "admin.models.emb_dims_pos"))
				return
			}
			dims = v
		}
		priceIn, err := parseUSDPerMillionToMicros(embPriceUSD.Peek())
		if err != nil {
			embErr.Set(tr(sh, "admin.models.price_in_nonneg"))
			return
		}
		// First-time save auto-enables; editing already-configured preserves current server enabled state.
		nextEnabled := true
		if embModalWasConfigured.Peek() {
			if cur := sh.App.AdminEmbeddingConfig.Peek(); cur != nil {
				nextEnabled = cur.Enabled
			}
		}
		req := model.UpdateAdminEmbeddingConfigRequest{
			Provider:         strings.TrimSpace(embProvider.Peek()),
			BaseURL:          strings.TrimSpace(embBaseURL.Peek()),
			ProviderModelID:  modelIDStr,
			DisplayName:      strings.TrimSpace(embDisplayName.Peek()),
			APIKey:           strings.TrimSpace(embAPIKey.Peek()),
			Dimensions:       dims,
			PriceInputMicros: priceIn,
			Enabled:          nextEnabled,
		}
		embSaving.Set(true)
		myEmbGen := embModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		go func(r model.UpdateAdminEmbeddingConfigRequest, gen uint64, uid string, reqCtx context.Context) {
			updated, err := sh.App.SaveAdminEmbeddingConfig(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || !embModalOpen.Peek() || embModalGen != gen || currentAccountID() != uid {
					return
				}
				embSaving.Set(false)
				if err != nil {
					embErr.Set(trf(sh, "admin.models.save_failed", formatAdminAPIError(err)))
					return
				}
				lastSyncedEmbEnabled = updated.Enabled
				embToggleSig.Set(updated.Enabled)
				embAPIKey.Set("")
				embModalOpen.Set(false)
				scheduleTransientSavedNote(sh, &tabAlive, &embSavedNoteGen, embSavedNote, tr(sh, "common.saved"))
			})
		}(req, myEmbGen, startUID, sessCtx)
	}

	// === Main Models Page Layout: 4 Independent Inset Groups (24px spacing, 0 full-width dividers) ===
	ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
		ui.Text(func() string { return trLive(sh, "admin.tab.models") }).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		// ===== Group 1: Chat Models (Multi-Saved, Single-Active) =====
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				sectionHeader(tr(sh, "admin.models.sec_chat"), func() {
					primaryActionBtn(sh, tr(sh, "admin.models.add_btn"), nil, openAddModal)
				})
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
					renderIconButton(sh, trFn(sh, "admin.models.dismiss_err_a11y"), trFn(sh, "common.close"), "xmark", svgClose, 11, false, func() {
						errMsg.Set("")
					})
				})
			})

			insetGroup(func() {
				ui.Dynamic(func() {
					_ = activeUILang(sh)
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
							ui.Text(tr(sh, "admin.models.empty_chat")).Style(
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
										Label(trf(sh, "admin.models.switch_main_a11y", m.DisplayName)).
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
												statusPill(tr(sh, "admin.models.pill_in_use"), activeNeutralBadgeTextColor(), activeNeutralBadgeBgColor())
											}
										})
										metaParts := []string{
											providerLabel(m.Provider),
											m.ProviderModelID,
										}
										if m.ContextWindow > 0 {
											metaParts = append(metaParts, trf(sh, "admin.models.meta_ctx", formatContextTokens(m.ContextWindow)))
										}
										if m.SupportsVision {
											metaParts = append(metaParts, tr(sh, "admin.models.meta_vision"))
										}
										metaParts = append(metaParts, trf(sh, "admin.models.meta_price",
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
										label := tr(sh, "common.enable")
										if busyID == m.ID {
											label = tr(sh, "admin.models.switching")
										}
										ghostActionBtn(sh, label, func() {
											activateChatModel(m)
										}).Label(trf(sh, "admin.models.enable_a11y", m.DisplayName))
									}
									textLinkBtn(tr(sh, "common.edit"), s.Palette.Accent, func() {
										openEditModal(m)
									}).Label(trf(sh, "admin.models.edit_a11y", m.DisplayName))
									delColor := s.Palette.Danger
									if m.IsEnabled {
										delColor = textTertiaryColor()
									}
									textLinkBtn(tr(sh, "common.delete"), delColor, func() {
										cp := m
										pendingDeleteModel.Set(&cp)
										deleteConfirmOpen.Set(true)
									}).Label(trf(sh, "admin.models.delete_a11y", m.DisplayName))
								})
							})
						}
					})
				})
			})
		})

		// ===== Group 2: Auxiliary Models (2 clean slots, 0 internal dividers) =====
		ui.Dynamic(func() {
			_ = activeUILang(sh)
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				sectionHeader(tr(sh, "admin.models.sec_aux"), func() {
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
					insetRow(tr(sh, "admin.models.slot_extract"), "", false, func() {
						buildBgModelSelect(extractModelID, tr(sh, "admin.models.slot_extract"), func(string) string {
							return tr(sh, "admin.models.follow_main")
						})
					})
					insetRow(tr(sh, "admin.models.slot_compact"), "", false, func() {
						buildBgModelSelect(compactModelID, tr(sh, "admin.models.slot_compact"), func(string) string {
							return tr(sh, "admin.models.not_specified")
						})
					})
				})
			})
		})

		// ===== Group 3: Dedicated Decision Model (V2.18 Single-Instance Collapsed Card) =====
		renderSingleInstanceConfigCard(
			sh,
			"admin.models.sec_decision",
			decSavedNote,
			decPageErr,
			decToggleSig,
			decToggleBusy,
			openDecModal,
			func() (bool, string, string) {
				cfg := sh.App.AdminDecisionConfig.Get()
				if !isDecisionConfigConfigured(cfg) {
					return false, "", ""
				}
				return true, strings.TrimSpace(cfg.ModelID), decisionProtocolShortLabel(cfg.Protocol)
			},
		)

		// ===== Group 4: Embedding Model (V2.18 Single-Instance Collapsed Card) =====
		renderSingleInstanceConfigCard(
			sh,
			"admin.models.sec_embedding",
			embSavedNote,
			embPageErr,
			embToggleSig,
			embToggleBusy,
			openEmbModal,
			func() (bool, string, string) {
				cfg := sh.App.AdminEmbeddingConfig.Get()
				if !isEmbeddingConfigConfigured(cfg) {
					return false, "", ""
				}
				display := strings.TrimSpace(cfg.DisplayName)
				modelID := strings.TrimSpace(cfg.ProviderModelID)
				primary := display
				if primary == "" {
					primary = modelID
				}
				var parts []string
				if display != "" && modelID != "" && display != modelID {
					parts = append(parts, modelID)
				}
				if cfg.Dimensions > 0 {
					parts = append(parts, trf(sh, "admin.models.dims_fmt", cfg.Dimensions))
				}
				if len(parts) == 0 {
					parts = append(parts, providerLabel(protocol.ModelProvider(cfg.Provider)))
				}
				return true, primary, strings.Join(parts, " · ")
			},
		)
	})

	// === Delete Chat Model Confirmation Alert (C-02: single-button "知道了" when active or auxiliary-referenced) ===
	isDeleteBlocked := func() bool {
		m := pendingDeleteModel.Get()
		if m == nil {
			return false
		}
		if m.IsEnabled {
			return true
		}
		if cfg := sh.App.AdminSettings.Get(); cfg != nil {
			if cfg.ExtractModelID != nil && strings.TrimSpace(*cfg.ExtractModelID) == m.ID {
				return true
			}
			if cfg.ContextCompactModelID != nil && strings.TrimSpace(*cfg.ContextCompactModelID) == m.ID {
				return true
			}
		}
		return false
	}
	deleteTitle := func() string {
		m := pendingDeleteModel.Get()
		if m != nil && strings.TrimSpace(m.DisplayName) != "" {
			if isDeleteBlocked() {
				return trfLive(sh, "admin.models.del_blocked_title", m.DisplayName)
			}
			return trfLive(sh, "admin.models.del_title_named", m.DisplayName)
		}
		return trLive(sh, "admin.models.del_title")
	}
	deleteMsg := func() string {
		m := pendingDeleteModel.Get()
		if m == nil {
			return trLive(sh, "admin.models.del_msg_default")
		}
		if m.IsEnabled {
			return trLive(sh, "admin.models.del_msg_active")
		}
		if cfg := sh.App.AdminSettings.Get(); cfg != nil {
			var hits []string
			if cfg.ExtractModelID != nil && strings.TrimSpace(*cfg.ExtractModelID) == m.ID {
				hits = append(hits, trLive(sh, "admin.models.slot_extract"))
			}
			if cfg.ContextCompactModelID != nil && strings.TrimSpace(*cfg.ContextCompactModelID) == m.ID {
				hits = append(hits, trLive(sh, "admin.models.slot_compact"))
			}
			if len(hits) > 0 {
				return trfLive(sh, "admin.models.del_msg_aux_ref", strings.Join(hits, trLive(sh, "admin.models.slot_sep")))
			}
		}
		return trfLive(sh, "admin.models.del_msg_named", m.DisplayName)
	}
	fairyAlert(sh, AlertSpec{
		Open:                deleteConfirmOpen,
		Severity:            AlertDestructive,
		Icon:                svgTrash,
		Title:               deleteTitle,
		Message:             deleteMsg,
		SingleButtonFn:      isDeleteBlocked,
		SingleButtonLabelFn: func() string { return trLive(sh, "common.got_it") },
		CancelLabelFn:       func() string { return trLive(sh, "common.cancel") },
		PrimaryLabelFn:      func() string { return trLive(sh, "admin.models.del_btn") },
		OnPrimary: func() {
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
	})

	// === Unified Add / Edit Chat Model Modal (C-01: V6.1 LG 560px) ===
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
	saveDisabled := func() bool {
		return modalSaving.Get() || strings.TrimSpace(modelID.Get()) == ""
	}
	onSaveChatModel := func() {
		if modalSaving.Peek() {
			return
		}
		pmID := strings.TrimSpace(modelID.Peek())
		if pmID == "" {
			modalErr.Set(tr(sh, "admin.models.err_id_req"))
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
				modalErr.Set(tr(sh, "admin.models.err_ctx_pos"))
				return
			}
			cw = v
		}
		mo := 4096
		if raw := strings.TrimSpace(maxOut.Peek()); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				modalErr.Set(tr(sh, "admin.models.err_maxout_pos"))
				return
			}
			mo = v
		}
		inM, err := parseUSDPerMillionToMicros(pInUSD.Peek())
		if err != nil {
			modalErr.Set(tr(sh, "admin.models.err_pin_nonneg"))
			return
		}
		outM, err := parseUSDPerMillionToMicros(pOutUSD.Peek())
		if err != nil {
			modalErr.Set(tr(sh, "admin.models.err_pout_nonneg"))
			return
		}
		crM, err := parseUSDPerMillionToMicros(pCRUSD.Peek())
		if err != nil {
			modalErr.Set(tr(sh, "admin.models.err_pcr_nonneg"))
			return
		}
		cwM, err := parseUSDPerMillionToMicros(pCWUSD.Peek())
		if err != nil {
			modalErr.Set(tr(sh, "admin.models.err_pcw_nonneg"))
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

	fairyModal(sh, ModalSpec{
		Open:       modalOpen,
		Size:       ModalSizeLG,
		Scrollable: true,
		Saving:     modalSaving,
		A11yLabel:  trFn(sh, "admin.models.chat_modal_a11y"),
		Title: func() string {
			if modalMode.Get() == "edit" {
				return trLive(sh, "admin.models.chat_modal_edit")
			}
			return trLive(sh, "admin.models.chat_modal_create")
		},
		Body: func(_ ui.Element) {
			didFocusBaseURL := false
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				// 1. Connection & Credentials Block
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					modalSectionCaption(tr(sh, "admin.models.sec_conn_cred"))
					modalWell(func() {
						ui.Dynamic(func() {
							_ = activeUILang(sh)
							if modalMode.Get() == "edit" {
								prov := modelProviderFromIndex(providerIdx.Get())
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
									ui.Text(tr(sh, "admin.models.field_provider")).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.TextMuted))
									ui.Text(providerLabel(prov)).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
								})
								return
							}
							ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
								ui.Text(tr(sh, "admin.models.field_provider")).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(modalLabelColor()))
								ui.Segmented(providerIdx, "Anthropic", tr(sh, "provider.openai_compat"), "Gemini").
									Label(tr(sh, "admin.models.field_provider")).
									Style(s.Width(s.Fill))
							})
						})

						ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
								ui.Text("Base URL").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(modalLabelColor()))
								ui.Text(func() string {
									return trfLive(sh, "admin.models.default_prefix", providerDefaultBaseURL(modelProviderFromIndex(providerIdx.Get())))
								}).Style(s.FontSize(11), s.TextColor(textTertiaryColor()), s.SingleLine(true))
							})
							baseURLInput := fairyTextInput(baseURL).
								Placeholder(tr(sh, "admin.models.base_url_ph")).
								Label("Base URL").
								Style(s.Width(s.Fill))
							if !didFocusBaseURL {
								didFocusBaseURL = true
								baseURLInput.Focus()
							}
						})

						ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
							ui.Text("API Key").Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(modalLabelColor()))
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
								ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
									ui.Dynamic(func() {
										_ = activeUILang(sh)
										ph := secretInputPlaceholder(
											modalMode.Get() == "edit" && editHasAPIKey.Get(),
											editAPIKeyMasked.Get(),
											tr(sh, "admin.models.api_key_ph"),
										)
										fairyTextInput(apiKey).
											Password(true).
											Placeholder(ph).
											Label("API Key").
											Style(s.Width(s.Fill))
									})
								})

								discoverBtn := ui.ButtonBase().
									Label(tr(sh, "admin.models.discover_btn")).
									Disabled(discoverLoading).
									Style(
										s.MinHeight(28),
										s.Padding(5, 12),
										s.Radius(7),
										s.Align(s.Center),
										s.Justify(s.Center),
										s.Background(elevatedSurfaceColor()),
										s.BorderWidth(0.5),
										s.BorderColor(btnBorderColor()),
										elevation1Shadow(),
										s.Hover(s.Background(hoverSurfaceColor())),
										pressScaleAttr(),
										s.Disabled(s.Opacity(0.5)),
										s.NoShrink(true),
										ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
									).
									OnClick(triggerDiscoverModels).
									Children(func() {
										ui.Text(func() string {
											if discoverLoading.Get() {
												return trLive(sh, "admin.models.discovering")
											}
											return trLive(sh, "admin.models.discover_btn")
										}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
									})
								_ = discoverBtn
							})
						})

						ui.Show(func() bool { return discoverErr.Get() != "" }, func() {
							flatInlineNoticeSig(memoryWarnColor(), warnSoftColor(), discoverErr)
						})
					})
				})

				// 2. Model ID Selection (Discovered Select + One-Click Manual Input Fallback)
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
						modalSectionCaption(tr(sh, "admin.models.sec_model_id"))
						ui.Dynamic(func() {
							_ = activeUILang(sh)
							hasDiscovered := len(discoveredModels.Get()) > 0
							if !hasDiscovered {
								return
							}
							if manualModelMode.Get() {
								textLinkBtn(tr(sh, "admin.models.pick_discovered"), s.Palette.Accent, func() {
									manualModelMode.Set(false)
								})
							} else {
								textLinkBtn(tr(sh, "admin.models.manual_model_id"), s.Palette.Accent, func() {
									manualModelMode.Set(true)
								})
							}
						})
					})

					ui.Dynamic(func() {
						_ = activeUILang(sh)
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
							}).Label(tr(sh, "admin.models.discovered_a11y")).Style(s.Width(s.Fill))
							return
						}

						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
							inp := fairyTextInput(modelID).
								Placeholder(tr(sh, "admin.models.model_id_ph")).
								OnSubmit(func() {
									triggerCatalogLookup(modelProviderFromIndex(providerIdx.Peek()), modelID.Peek(), false)
								}).
								Label(tr(sh, "admin.models.field_model_id")).
								Style(s.Grow(1), s.MinWidth(0))
							inp.OnFocusLeave(func() {
								triggerCatalogLookup(modelProviderFromIndex(providerIdx.Peek()), modelID.Peek(), false)
							})
							ghostActionBtn(sh, tr(sh, "admin.models.lookup_btn"), func() {
								triggerCatalogLookup(modelProviderFromIndex(providerIdx.Peek()), modelID.Peek(), true)
							}).Label(tr(sh, "admin.models.lookup_a11y"))
						})
					})
				})

				// 3. models.dev Lookup Summary & Collapsible Manual Parameter Tuning
				ui.Show(lookupLoading, func() {
					flatInlineNotice(s.Palette.TextMuted, modalWellBgColor(), tr(sh, "admin.models.looking_up"))
				})

				ui.Show(func() bool { return !lookupLoading.Get() && lookupMatched.Get() }, func() {
					modalWell(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text(tr(sh, "admin.models.params_summary")).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
							ui.ButtonBase().
								Label(tr(sh, "admin.models.toggle_tuning")).
								Style(s.Padding(2, 6), s.Radius(6), s.Hover(s.Background(insetRowHoverColor()))).
								OnClick(func() {
									tuningExpanded.Set(!tuningExpanded.Peek())
								}).
								Children(func() {
									ui.Text(func() string {
										if tuningExpanded.Get() {
											return trLive(sh, "admin.models.collapse_tuning")
										}
										return trLive(sh, "admin.models.expand_tuning")
									}).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(s.Palette.Accent))
								})
						})

						ui.Text(func() string {
							cwVal, _ := strconv.Atoi(strings.TrimSpace(ctxWindow.Get()))
							moVal, _ := strconv.Atoi(strings.TrimSpace(maxOut.Get()))
							toolTxt := trLive(sh, "admin.models.no_tools")
							if supportsTools.Get() {
								toolTxt = trLive(sh, "admin.models.has_tools")
							}
							visionTxt := trLive(sh, "admin.models.no_vision")
							if supportsVision.Get() {
								visionTxt = trLive(sh, "admin.models.has_vision")
							}
							return trfLive(
								sh,
								"admin.models.summary_fmt",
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
						textLinkBtn(tr(sh, "admin.models.expand_tuning"), s.Palette.Accent, func() {
							tuningExpanded.Set(true)
						})
					})
				})

				ui.Show(tuningExpanded, func() {
					modalWell(func() {
						modalSectionCaption(tr(sh, "admin.models.sec_tuning"))

						ui.Field(tr(sh, "admin.models.field_dn_opt"), func() {
							fairyTextInput(displayName).Placeholder(tr(sh, "admin.models.field_dn_ph")).Label(tr(sh, "admin.models.field_dn")).Style(s.Width(s.Fill))
						})

						ui.Show(func() bool { return modelProviderFromIndex(providerIdx.Get()) == protocol.ProviderOpenAICompat }, func() {
							ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
								ui.Field(tr(sh, "admin.models.field_api_fmt"), func() {
									ui.SelectNamed(apiFormat, model.ModelAPIFormatOptionValues(), model.ModelAPIFormatOptionLabel).
										Label(tr(sh, "admin.models.field_api_a11y")).
										Style(s.Width(s.Fill))
								})
								ui.Text(func() string {
									_ = activeUILang(sh)
									return model.ModelAPIFormatHelperTextLocalized()
								}).Style(
									s.FontSize(11),
									s.TextColor(textTertiaryColor()),
									s.LineHeight(1.4),
								)
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field(tr(sh, "admin.models.field_ctx"), func() {
									fairyTextInput(ctxWindow).Label(tr(sh, "admin.models.field_ctx")).Style(s.Width(s.Fill), tnumAttr())
								})
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field(tr(sh, "admin.models.field_maxout"), func() {
									fairyTextInput(maxOut).Label(tr(sh, "admin.models.field_maxout")).Style(s.Width(s.Fill), tnumAttr())
								})
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field(tr(sh, "admin.models.field_pin"), func() {
									fairyTextInput(pInUSD).Label(tr(sh, "admin.models.field_pin_a11y")).Style(s.Width(s.Fill), tnumAttr())
								})
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field(tr(sh, "admin.models.field_pout"), func() {
									fairyTextInput(pOutUSD).Label(tr(sh, "admin.models.field_pout_a11y")).Style(s.Width(s.Fill), tnumAttr())
								})
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field(tr(sh, "admin.models.field_pcr"), func() {
									fairyTextInput(pCRUSD).Label(tr(sh, "admin.models.field_pcr_a11y")).Style(s.Width(s.Fill), tnumAttr())
								})
							})
							ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
								ui.Field(tr(sh, "admin.models.field_pcw"), func() {
									fairyTextInput(pCWUSD).Label(tr(sh, "admin.models.field_pcw_a11y")).Style(s.Width(s.Fill), tnumAttr())
								})
							})
						})

						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text(tr(sh, "admin.models.cap_tools")).Style(s.FontSize(12.5), s.TextColor(s.Palette.Text))
							fairySwitch(supportsTools, "").Label(tr(sh, "admin.models.cap_tools"))
						})
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text(tr(sh, "admin.models.cap_vision")).Style(s.FontSize(12.5), s.TextColor(s.Palette.Text))
							fairySwitch(supportsVision, "").Label(tr(sh, "admin.models.cap_vision"))
						})
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
							ui.Text(tr(sh, "admin.models.cap_caching")).Style(s.FontSize(12.5), s.TextColor(s.Palette.Text))
							fairySwitch(supportsCaching, "").Label(tr(sh, "admin.models.cap_caching"))
						})
						ui.Field(tr(sh, "admin.models.field_key_ref"), func() {
							fairyTextInput(apiKeyRef).Placeholder(tr(sh, "admin.models.field_key_ref_ph")).Label("API Key Ref").Style(s.Width(s.Fill))
						})
					})
				})
			})
		},
		Banners: func() {
			ui.Show(func() bool { return modalErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), modalErr)
			})
		},
		FooterLeft: func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Checkbox(activateOnSave, tr(sh, "admin.models.set_active_chat")).
					Disabled(lockActivate)
			})
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, tr(sh, "common.cancel"), func() string { return trLive(sh, "common.cancel") }, modalSaving, func() { modalOpen.Set(false) })
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, tr(sh, "common.save"), func() string {
				if modalSaving.Get() {
					return trLive(sh, "common.saving")
				}
				return trLive(sh, "common.save")
			}, saveDisabled, onSaveChatModel)
		},
	})

	// === Decision Model Unified Modal (C-03: V6.1 MD 480px) ===
	decActionBusy := func() bool {
		return decTesting.Get() || decSaving.Get()
	}
	onTestDec := func() {
		if decTesting.Peek() || decSaving.Peek() {
			return
		}
		decTestOKNote.Set("")
		decModalErr.Set("")
		mID := strings.TrimSpace(decModelID.Peek())
		if mID == "" {
			decModalErr.Set(tr(sh, "admin.models.err_id_req"))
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
			ModelID:        mID,
			AllowPrivateIP: &allowPriv,
		}
		decTesting.Set(true)
		myGen := decModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		go func(r protocol.TestDecisionConfigRequest, gen uint64, uid string, reqCtx context.Context) {
			resp, err := sh.App.TestAdminDecisionConfig(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || !decModalOpen.Peek() || decModalGen != gen || currentAccountID() != uid {
					return
				}
				decTesting.Set(false)
				if err != nil {
					decModalErr.Set(formatAdminAPIError(err))
					return
				}
				if !resp.OK {
					msg := strings.TrimSpace(resp.Message)
					if msg == "" {
						msg = tr(sh, "admin.models.dec_test_fail")
					}
					decModalErr.Set(msg)
					return
				}
				decTestOKNote.Set(trf(sh, "admin.models.dec_test_ok", resp.LatencyMs, resp.Probability))
			})
		}(req, myGen, startUID, sessCtx)
	}
	onSaveDec := func() {
		if decSaving.Peek() || decTesting.Peek() {
			return
		}
		decModalErr.Set("")
		decTestOKNote.Set("")
		mID := strings.TrimSpace(decModelID.Peek())
		if mID == "" {
			decModalErr.Set(tr(sh, "admin.models.err_id_req"))
			return
		}
		var priceInPtr *int64
		if rawPrice := strings.TrimSpace(decPriceUSD.Peek()); rawPrice != "" {
			priceIn, pErr := parseUSDPerMillionToMicros(rawPrice)
			if pErr != nil || priceIn < 0 {
				decModalErr.Set(tr(sh, "admin.models.price_in_nonneg"))
				return
			}
			priceInPtr = &priceIn
		}
		proto := protocol.DecisionProtocol(strings.TrimSpace(decProtocol.Peek()))
		if !proto.IsValid() {
			proto = protocol.DecisionProtocolOpenAI
		}
		nextEnabled := true
		if decModalWasConfigured.Peek() {
			if cur := sh.App.AdminDecisionConfig.Peek(); cur != nil {
				nextEnabled = cur.Enabled
			}
		}
		req := protocol.UpdateDecisionConfigRequest{
			Enabled:          nextEnabled,
			Protocol:         proto,
			BaseURL:          strings.TrimSpace(decBaseURL.Peek()),
			APIKey:           strings.TrimSpace(decAPIKey.Peek()),
			ModelID:          mID,
			PriceInputMicros: priceInPtr,
			AllowPrivateIP:   decAllowPrivate.Peek(),
		}
		decSaving.Set(true)
		myGen := decModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		go func(r protocol.UpdateDecisionConfigRequest, gen uint64, uid string, reqCtx context.Context) {
			updated, err := sh.App.SaveAdminDecisionConfig(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive.Load() || !decModalOpen.Peek() || decModalGen != gen || currentAccountID() != uid {
					return
				}
				decSaving.Set(false)
				if err != nil {
					decModalErr.Set(trf(sh, "admin.models.save_failed", formatAdminAPIError(err)))
					return
				}
				lastSyncedDecEnabled = updated.Enabled
				decToggleSig.Set(updated.Enabled)
				decAPIKey.Set("")
				decModalOpen.Set(false)
				scheduleTransientSavedNote(sh, &tabAlive, &decSavedNoteGen, decSavedNote, tr(sh, "common.saved"))
			})
		}(req, myGen, startUID, sessCtx)
	}
	fairyModal(sh, ModalSpec{
		Open:       decModalOpen,
		Size:       ModalSizeMD,
		Scrollable: true,
		Saving:     decSaving,
		A11yLabel:  trFn(sh, "admin.models.dec_modal_a11y"),
		Title: func() string {
			if decModalWasConfigured.Get() {
				return trLive(sh, "admin.models.dec_modal_edit")
			}
			return trLive(sh, "admin.models.dec_modal_create")
		},
		Body: func(_ ui.Element) {
			didFocusDec := false
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Field(tr(sh, "admin.models.field_protocol"), func() {
					ui.SelectNamed(decProtocol, []string{
						string(protocol.DecisionProtocolOpenAI),
						string(protocol.DecisionProtocolSystemOne),
						string(protocol.DecisionProtocolGemini),
					}, func(v string) string {
						switch protocol.DecisionProtocol(v) {
						case protocol.DecisionProtocolSystemOne:
							return tr(sh, "admin.models.dec_proto_sys1")
						case protocol.DecisionProtocolGemini:
							return "Google Gemini Decisions (/v1beta/decisions)"
						default:
							return "OpenAI Decisions (/v1/decisions)"
						}
					}).Label(tr(sh, "admin.models.dec_proto_a11y")).Style(s.Width(s.Fill))
				})

				ui.Field("Base URL", func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						proto := protocol.DecisionProtocol(strings.TrimSpace(decProtocol.Get()))
						inp := fairyTextInput(decBaseURL).
							Placeholder(decisionProtocolDefaultBaseURL(proto)).
							Label(tr(sh, "admin.models.dec_baseurl_a11y")).
							Style(s.Width(s.Fill))
						if !didFocusDec {
							didFocusDec = true
							inp.Focus()
						}
					})
				})

				ui.Field("API Key", func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						cfg := sh.App.AdminDecisionConfig.Get()
						hasKey := cfg != nil && cfg.HasAPIKey
						masked := ""
						if cfg != nil {
							masked = cfg.APIKeyMasked
						}
						fairyTextInput(decAPIKey).
							Password(true).
							Placeholder(secretInputPlaceholder(hasKey, masked, tr(sh, "admin.models.api_key_ph"))).
							Label(tr(sh, "admin.models.dec_apikey_a11y")).
							Style(s.Width(s.Fill))
					})
				})

				ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.models.field_model_id"), func() {
							ui.Dynamic(func() {
								_ = activeUILang(sh)
								proto := protocol.DecisionProtocol(strings.TrimSpace(decProtocol.Get()))
								fairyTextInput(decModelID).
									Placeholder(decisionProtocolModelPlaceholder(proto)).
									Label(tr(sh, "admin.models.dec_id_a11y")).
									Style(s.Width(s.Fill))
							})
						})
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.models.field_pin"), func() {
							fairyTextInput(decPriceUSD).
								Placeholder("0.10").
								Label(tr(sh, "admin.models.dec_price_a11y")).
								Style(s.Width(s.Fill), tnumAttr())
						})
					})
				})

				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Padding(2, 0)).Children(func() {
					ui.Text(tr(sh, "admin_conn.allow_priv_title")).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
					fairySwitch(decAllowPrivate, "").Label(tr(sh, "admin_conn.allow_priv_title"))
				})
			})
		},
		Banners: func() {
			renderModalTestSuccessBanner(decTestOKNote)
			ui.Show(func() bool { return decModalErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), decModalErr)
			})
		},
		FooterLeft: func() {
			ghostActionBtnDisabled(sh, tr(sh, "mcp.test_btn"), func() string {
				if decTesting.Get() {
					return trLive(sh, "common.testing")
				}
				return trLive(sh, "mcp.test_btn")
			}, decActionBusy, onTestDec)
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, tr(sh, "common.cancel"), func() string { return trLive(sh, "common.cancel") }, decSaving, func() { decModalOpen.Set(false) })
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, tr(sh, "common.save"), func() string {
				if decSaving.Get() {
					return trLive(sh, "common.saving")
				}
				return trLive(sh, "common.save")
			}, decActionBusy, onSaveDec)
		},
	})

	// === Embedding Model Unified Modal (C-04: V6.1 LG 560px so Base URL never truncates) ===
	embActionBusy := func() bool {
		return embTesting.Get() || embSaving.Get()
	}
	fairyModal(sh, ModalSpec{
		Open:       embModalOpen,
		Size:       ModalSizeLG,
		Scrollable: true,
		Saving:     embSaving,
		A11yLabel:  trFn(sh, "admin.models.emb_modal_a11y"),
		Title: func() string {
			if embModalWasConfigured.Get() {
				return trLive(sh, "admin.models.emb_modal_edit")
			}
			return trLive(sh, "admin.models.emb_modal_create")
		},
		Body: func(_ ui.Element) {
			didFocusEmb := false
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.models.field_emb_prov"), func() {
							ui.SelectNamed(embProvider, []string{
								string(protocol.ProviderOpenAICompat),
								string(protocol.ProviderGemini),
							}, func(v string) string {
								return providerLabel(protocol.ModelProvider(v))
							}).Label(tr(sh, "admin.models.emb_prov_a11y")).Style(s.Width(s.Fill))
						})
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.models.field_emb_model"), func() {
							embModelInput := fairyTextInput(embModelID).Placeholder("text-embedding-3-small").Label(tr(sh, "admin.models.field_emb_model")).Style(s.Width(s.Fill))
							if !didFocusEmb {
								didFocusEmb = true
								embModelInput.Focus()
							}
						})
					})
				})

				ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.models.field_dn"), func() {
							fairyTextInput(embDisplayName).Placeholder("OpenAI Embedding 3 Small").Label(tr(sh, "admin.models.emb_dn_a11y")).Style(s.Width(s.Fill))
						})
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field("Base URL", func() {
							fairyTextInput(embBaseURL).Placeholder("https://api.openai.com/v1").Label(tr(sh, "admin.models.emb_url_a11y")).Style(s.Width(s.Fill))
						})
					})
				})

				ui.Field("API Key", func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						cfg := sh.App.AdminEmbeddingConfig.Get()
						hasKey := cfg != nil && cfg.HasAPIKey
						masked := ""
						if cfg != nil {
							masked = cfg.APIKeyMasked
						}
						fairyTextInput(embAPIKey).
							Password(true).
							Placeholder(secretInputPlaceholder(hasKey, masked, tr(sh, "admin.models.api_key_ph"))).
							Label(tr(sh, "admin.models.emb_key_a11y")).
							Style(s.Width(s.Fill))
					})
				})

				ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.models.field_emb_dims"), func() {
							fairyTextInput(embDimensions).Placeholder("1536").Label(tr(sh, "admin.models.field_emb_dims")).Style(s.Width(s.Fill), tnumAttr())
						})
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.models.field_pin"), func() {
							fairyTextInput(embPriceUSD).Placeholder("0.13").Label(tr(sh, "admin.models.emb_price_a11y")).Style(s.Width(s.Fill), tnumAttr())
						})
					})
				})

				ui.Show(func() bool { return isEmbeddingSwitched(true) }, func() {
					flatInlineNotice(memoryWarnColor(), warnSoftColor(), embeddingSwitchWarningText())
				})
			})
		},
		Banners: func() {
			renderModalTestSuccessBanner(embTestOKNote)
			ui.Show(func() bool { return embErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), embErr)
			})
		},
		FooterLeft: func() {
			ghostActionBtnDisabled(sh, tr(sh, "mcp.test_btn"), func() string {
				if embTesting.Get() {
					return trLive(sh, "common.testing")
				}
				return trLive(sh, "mcp.test_btn")
			}, embActionBusy, testEmbeddingDraft)
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, tr(sh, "common.cancel"), func() string { return trLive(sh, "common.cancel") }, embSaving, func() { embModalOpen.Set(false) })
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, tr(sh, "common.save"), func() string {
				if embSaving.Get() {
					return trLive(sh, "common.saving")
				}
				return trLive(sh, "common.save")
			}, embActionBusy, func() {
				if isEmbeddingSwitched(false) {
					embSwitchConfirmOpen.Set(true)
					return
				}
				commitEmbeddingSave(false)
			})
		},
	})

	// Nested Warning Alert when switching an existing embedding provider/model/dimensions (C-05)
	fairyAlert(sh, AlertSpec{
		Open:           embSwitchConfirmOpen,
		Severity:       AlertWarning,
		IsNested:       true,
		Title:          func() string { return trLive(sh, "admin.models.emb_switch_title") },
		Message:        func() string { return trfLive(sh, "admin.models.emb_switch_msg", embeddingSwitchWarningText()) },
		CancelLabelFn:  func() string { return trLive(sh, "common.cancel") },
		PrimaryLabelFn: func() string { return trLive(sh, "admin.models.confirm_save") },
		OnPrimary: func() {
			commitEmbeddingSave(true)
		},
	})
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
		ui.Dynamic(func() {
			_ = activeUILang(sh)
			ui.Column().Style(s.Width(s.Fill), s.Gap(20)).Children(func() {
				ui.Text(tr(sh, "admin.tab.users")).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

				// Top toolbar: Segmented status filter + search input (0 full-width lines)
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12), s.Wrap(true)).Children(func() {
					ui.Segmented(
						statusIdx,
						tr(sh, "common.all"),
						tr(sh, "user_status.pending"),
						tr(sh, "user_status.active"),
						tr(sh, "user_status.disabled"),
						tr(sh, "user_status.rejected"),
					).
						Label(tr(sh, "admin.users.filter_a11y")).
						Style(s.MaxWidth(420))
					fairyTextInput(searchQuery).
						Placeholder(tr(sh, "admin.users.search_ph")).
						Label(tr(sh, "admin.users.search_a11y")).
						Style(s.Width(220))
				})
			})
		})

		ui.Show(func() bool { return actionErr.Get() != "" }, func() {
			flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), actionErr)
		})

		// User list inside single macOS Inset Group with 16px-indented dividers
		insetGroup(func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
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
						ui.Text(tr(sh, "admin.users.empty")).Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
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
											statusDot(s.Palette.Warning).Label(tr(sh, "user_status.pending"))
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
										if activeUILang(sh) == model.LangEn {
											meta += fmt.Sprintf(" · \"%s\"", usr.SignupNote)
										} else {
											meta += " · 「" + usr.SignupNote + "」"
										}
									}
									ui.Text(meta).Style(s.FontSize(12), s.TextColor(textTertiaryColor()), s.SingleLine(true))
								})
							})

							ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
								switch usr.Status {
								case protocol.UserStatusPending:
									ghostActionBtn(sh, tr(sh, "admin.users.btn_reject"), func() {
										cp := usr
										targetUser.Set(&cp)
										rejectConfirmOpen.Set(true)
									})
									primaryActionBtn(sh, tr(sh, "admin.users.btn_approve"), nil, func() {
										go func() {
											if _, err := sh.App.Client.AdminApproveUser(context.Background(), usr.ID); err != nil {
												sh.App.RunOnUI(func() { actionErr.Set(formatAdminAPIError(err)) })
												return
											}
											refreshUsers()
										}()
									})
								case protocol.UserStatusActive:
									ghostActionBtn(sh, tr(sh, "admin.users.btn_reset_code"), func() {
										openResetCodeModal(usr)
									})
									if usr.Role != protocol.RoleOwner {
										dangerSoftBtn(sh, tr(sh, "admin.users.btn_disable"), func() {
											cp := usr
											targetUser.Set(&cp)
											disableConfirmOpen.Set(true)
										})
									}
								case protocol.UserStatusDisabled:
									primaryActionBtn(sh, tr(sh, "admin.users.btn_restore"), nil, func() {
										go func() {
											if _, err := sh.App.Client.AdminRestoreUser(context.Background(), usr.ID); err != nil {
												sh.App.RunOnUI(func() { actionErr.Set(formatAdminAPIError(err)) })
												return
											}
											refreshUsers()
										}()
									})
								case protocol.UserStatusRejected:
									primaryActionBtn(sh, tr(sh, "admin.users.btn_reapprove"), nil, func() {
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

	// V6.1 SM (400px) One-Time Reset Code Modal (C-06: auto BindBlockingModal, monospace well, green copy)
	fairyModal(sh, ModalSpec{
		Open:      resetModalOpen,
		Size:      ModalSizeSM,
		Title:     func() string { return trLive(sh, "admin.users.reset_title") },
		A11yLabel: trFn(sh, "admin.users.reset_a11y"),
		Subtitle: func() string {
			if u := resetModalUser.Get(); u != nil {
				return trfLive(sh, "admin.users.reset_target", u.Nickname, u.Email)
			}
			return ""
		},
		Body: func(_ ui.Element) {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				if resetModalLoading.Get() {
					ui.Row().Style(s.Width(s.Fill), s.Padding(20, 0), s.Justify(s.Center)).Children(func() {
						ui.Text(tr(sh, "admin.users.reset_generating")).Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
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
					modalWell(func() {
						ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(6, 0)).Children(func() {
							ui.Text(code).Selectable().Style(
								s.Font("monospace"),
								s.FontSize(20),
								s.FontWeight(s.Semibold),
								s.TextColor(s.Palette.Text),
								tnumAttr(),
							)
							if exp != "" {
								ui.Text(trf(sh, "admin.users.reset_valid_til", exp)).Style(
									s.FontSize(11.5), s.TextColor(textTertiaryColor()), tnumAttr(),
								)
							}
						})
					})
				}
			})
		},
		FooterLeft: func() {
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Show(func() bool { return resetModalCode.Get() != "" }, func() {
					modalCopyButton(sh, tr(sh, "admin.users.reset_copy"), func() string {
						return resetModalCode.Peek()
					}, false)
				})
			})
		},
		FooterPrimary: func() {
			ghostActionBtnDisabled(sh, tr(sh, "common.close"), func() string { return trLive(sh, "common.close") }, false, func() {
				resetModalOpen.Set(false)
			})
		},
	})

	// Destructive confirmation for Rejecting a pending user (C-07: auto BindBlockingModal + concrete user name/email)
	fairyAlert(sh, AlertSpec{
		Open:     rejectConfirmOpen,
		Severity: AlertDestructive,
		Icon:     svgTrash,
		Title: func() string {
			if u := targetUser.Get(); u != nil {
				label := strings.TrimSpace(u.Nickname)
				if label == "" {
					label = strings.TrimSpace(u.Email)
				}
				if label != "" {
					return trfLive(sh, "admin.users.reject_named", label)
				}
			}
			return trLive(sh, "admin.users.reject_default")
		},
		Message: func() string {
			if u := targetUser.Get(); u != nil && strings.TrimSpace(u.Email) != "" {
				return trfLive(sh, "admin.users.reject_msg_email", u.Email)
			}
			return trLive(sh, "admin.users.reject_msg")
		},
		CancelLabelFn:  func() string { return trLive(sh, "common.cancel") },
		PrimaryLabelFn: func() string { return trLive(sh, "admin.users.reject_confirm") },
		OnPrimary: func() {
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
	})

	// Destructive confirmation for Disabling an active user (C-08: auto BindBlockingModal + concrete user name/email)
	fairyAlert(sh, AlertSpec{
		Open:     disableConfirmOpen,
		Severity: AlertDestructive,
		Icon:     svgAlert,
		Title: func() string {
			if u := targetUser.Get(); u != nil {
				label := strings.TrimSpace(u.Nickname)
				if label == "" {
					label = strings.TrimSpace(u.Email)
				}
				if label != "" {
					return trfLive(sh, "admin.users.disable_named", label)
				}
			}
			return trLive(sh, "admin.users.disable_default")
		},
		Message: func() string {
			if u := targetUser.Get(); u != nil && strings.TrimSpace(u.Email) != "" {
				return trfLive(sh, "admin.users.disable_msg_mail", u.Email)
			}
			return trLive(sh, "admin.users.disable_msg")
		},
		CancelLabelFn:  func() string { return trLive(sh, "common.cancel") },
		PrimaryLabelFn: func() string { return trLive(sh, "admin.users.disable_confirm") },
		OnPrimary: func() {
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
	})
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
	var settingsTabAlive atomic.Bool
	settingsTabAlive.Store(true)
	var ssrfTabAlive atomic.Bool
	ssrfTabAlive.Store(true)
	var attTabAlive atomic.Bool
	attTabAlive.Store(true)
	var saveGen uint64
	var sleepSaveGen uint64
	var wsModalGen uint64
	var wsToggleGen uint64
	var wsSavedNoteGen atomic.Uint64
	var ssrfSaveGen uint64
	var attSaveGen uint64
	var attTestGen uint64
	ui.OnCleanup(func() {
		tabAlive = false
		settingsTabAlive.Store(false)
		ssrfTabAlive.Store(false)
		attTabAlive.Store(false)
		saveGen++
		sleepSaveGen++
		wsModalGen++
		wsToggleGen++
		wsSavedNoteGen.Add(1)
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

	// Web search configuration signals (V2.18 Pure Exa single-instance summary + 480px modal)
	type wsDraftSnapshot struct {
		APIKey        string
		SearchType    string
		ContentMode   string
		NumResults    string
		MaxCharacters string
		MaxAgeHours   string
		BaseURL       string
		Timeout       string
	}
	initWSCfg := currentWebSearchConfig(sh, true)
	initWSEnabled := initWSCfg != nil && initWSCfg.Enabled
	wsToggleSig := ui.NewSignal(initWSEnabled)
	wsToggleBusy := ui.NewSignal(false)
	wsPageErr := ui.NewSignal("")
	wsSavedNote := ui.NewSignal("")
	lastSyncedWSEnabled := initWSEnabled

	wsModalOpen := ui.NewSignal(false)
	wsModalWasConfigured := ui.NewSignal(false)
	wsAPIKeySig := ui.NewSignal("")
	wsSearchTypeSig := ui.NewSignal(string(protocol.ExaSearchTypeAuto))
	wsContentModeSig := ui.NewSignal(string(protocol.ExaContentModeHighlights))
	wsNumResultsSig := ui.NewSignal("5")
	wsMaxCharsSig := ui.NewSignal("2000")
	wsMaxAgeHoursSig := ui.NewSignal("-1")
	wsBaseURLSig := ui.NewSignal("")
	wsTimeoutSig := ui.NewSignal("15")
	wsSaving := ui.NewSignal(false)
	wsTesting := ui.NewSignal(false)
	wsTestNote := ui.NewSignal("")
	wsModalErr := ui.NewSignal("")

	lastWSDraftSnap := wsDraftSnapshot{
		SearchType:    string(protocol.ExaSearchTypeAuto),
		ContentMode:   string(protocol.ExaContentModeHighlights),
		NumResults:    "5",
		MaxCharacters: "2000",
		MaxAgeHours:   "-1",
		Timeout:       "15",
	}

	normalizeWSFreshnessOption := func(v int) string {
		switch v {
		case 24:
			return "24"
		case 1:
			return "1"
		case 0:
			return "0"
		default:
			return "-1"
		}
	}

	hydrateWSModal := func(cfg *protocol.WebSearchConfigDTO) {
		snap := wsDraftSnapshot{
			APIKey:        "",
			SearchType:    string(protocol.ExaSearchTypeAuto),
			ContentMode:   string(protocol.ExaContentModeHighlights),
			NumResults:    "5",
			MaxCharacters: "2000",
			MaxAgeHours:   "-1",
			BaseURL:       "",
			Timeout:       "15",
		}
		if cfg != nil {
			if cfg.SearchType.IsValid() {
				snap.SearchType = string(cfg.SearchType)
			}
			if cfg.ContentMode.IsValid() {
				snap.ContentMode = string(cfg.ContentMode)
			}
			if cfg.NumResults > 0 {
				snap.NumResults = strconv.Itoa(cfg.NumResults)
			}
			if cfg.MaxCharacters > 0 {
				snap.MaxCharacters = strconv.Itoa(cfg.MaxCharacters)
			}
			snap.MaxAgeHours = normalizeWSFreshnessOption(cfg.MaxAgeHours)
			snap.BaseURL = strings.TrimSpace(cfg.BaseURL)
			if cfg.TimeoutSeconds > 0 {
				snap.Timeout = strconv.Itoa(cfg.TimeoutSeconds)
			}
		}
		lastWSDraftSnap = snap
		wsAPIKeySig.Set("")
		wsSearchTypeSig.Set(snap.SearchType)
		wsContentModeSig.Set(snap.ContentMode)
		wsNumResultsSig.Set(snap.NumResults)
		wsMaxCharsSig.Set(snap.MaxCharacters)
		wsMaxAgeHoursSig.Set(snap.MaxAgeHours)
		wsBaseURLSig.Set(snap.BaseURL)
		wsTimeoutSig.Set(snap.Timeout)
	}

	openWSModal := func() {
		wsModalGen++
		wsSavedNoteGen.Add(1)
		cfg := currentWebSearchConfig(sh, true)
		wsModalWasConfigured.Set(isWebSearchConfigured(cfg))
		hydrateWSModal(cfg)
		wsModalErr.Set("")
		wsTestNote.Set("")
		wsSavedNote.Set("")
		wsPageErr.Set("")
		wsSaving.Set(false)
		wsTesting.Set(false)
		wsModalOpen.Set(true)
	}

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

	syncWebSearchToggle := func(cfg *protocol.WebSearchConfigDTO) {
		if wsToggleBusy.Peek() {
			return
		}
		nextEnabled := cfg != nil && cfg.Enabled
		if nextEnabled != lastSyncedWSEnabled {
			lastSyncedWSEnabled = nextEnabled
			wsToggleSig.Set(nextEnabled)
		}
	}

	ui.Watch(func() *protocol.SystemSettingsDTO { return sh.App.AdminSettings.Get() }, func(cfg, _ *protocol.SystemSettingsDTO) {
		applySettings(cfg)
		if cfg != nil && cfg.WebSearch != nil && (sh.App.AdminWebSearchConfig == nil || sh.App.AdminWebSearchConfig.Peek() == nil) {
			syncWebSearchToggle(cfg.WebSearch)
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
		if wsToggleBusy.Peek() || cfg == nil {
			return
		}
		syncWebSearchToggle(cfg)
	})

	wsToggleWatchInit := false
	ui.Watch(wsToggleSig.Get, func(on, prev bool) {
		if !wsToggleWatchInit {
			wsToggleWatchInit = true
			return
		}
		if on == lastSyncedWSEnabled || on == prev {
			return
		}
		if wsToggleBusy.Peek() {
			wsToggleSig.Set(lastSyncedWSEnabled)
			return
		}
		cfg := currentWebSearchConfig(sh, true)
		if !isWebSearchConfigured(cfg) {
			wsToggleSig.Set(lastSyncedWSEnabled)
			return
		}
		lastSyncedWSEnabled = on
		wsToggleBusy.Set(true)
		wsPageErr.Set("")
		wsToggleGen++
		gen := wsToggleGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		st := cfg.SearchType
		if !st.IsValid() {
			st = protocol.ExaSearchTypeAuto
		}
		cm := cfg.ContentMode
		if !cm.IsValid() {
			cm = protocol.ExaContentModeHighlights
		}
		numRes := cfg.NumResults
		if numRes <= 0 {
			numRes = 5
		}
		maxChars := cfg.MaxCharacters
		if maxChars <= 0 {
			maxChars = 2000
		}
		timeoutSec := cfg.TimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = 15
		}
		maxAge := cfg.MaxAgeHours
		req := protocol.UpdateWebSearchConfigRequest{
			Enabled:        on,
			Provider:       protocol.WebSearchProviderExa,
			BaseURL:        strings.TrimSpace(cfg.BaseURL),
			APIKey:         "",
			TimeoutSeconds: timeoutSec,
			SearchType:     st,
			ContentMode:    cm,
			NumResults:     numRes,
			MaxCharacters:  maxChars,
			MaxAgeHours:    &maxAge,
		}
		go func(r protocol.UpdateWebSearchConfigRequest, prevVal bool, g uint64, uid string, reqCtx context.Context) {
			updated, err := sh.App.UpdateAdminWebSearchConfig(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive || wsToggleGen != g || currentAccountID() != uid {
					return
				}
				wsToggleBusy.Set(false)
				if err != nil {
					lastSyncedWSEnabled = prevVal
					wsToggleSig.Set(prevVal)
					wsPageErr.Set(formatAdminAPIError(err))
					return
				}
				lastSyncedWSEnabled = updated.Enabled
				wsToggleSig.Set(updated.Enabled)
				wsPageErr.Set("")
			})
		}(req, prev, gen, startUID, sessCtx)
	})

	wsModalOpenInit := false
	ui.Watch(wsModalOpen.Get, func(on, _ bool) {
		if !wsModalOpenInit {
			wsModalOpenInit = true
			return
		}
		if !on && !wsSaving.Peek() {
			wsModalGen++
			wsAPIKeySig.Set("")
			wsModalErr.Set("")
			wsTestNote.Set("")
			wsSaving.Set(false)
			wsTesting.Set(false)
		}
	})

	wsDraftWatchInit := false
	ui.Watch(func() wsDraftSnapshot {
		return wsDraftSnapshot{
			APIKey:        wsAPIKeySig.Get(),
			SearchType:    wsSearchTypeSig.Get(),
			ContentMode:   wsContentModeSig.Get(),
			NumResults:    wsNumResultsSig.Get(),
			MaxCharacters: wsMaxCharsSig.Get(),
			MaxAgeHours:   wsMaxAgeHoursSig.Get(),
			BaseURL:       wsBaseURLSig.Get(),
			Timeout:       wsTimeoutSig.Get(),
		}
	}, func(snap, _ wsDraftSnapshot) {
		if !wsDraftWatchInit {
			wsDraftWatchInit = true
			return
		}
		if snap == lastWSDraftSnap {
			return
		}
		lastWSDraftSnap = snap
		wsTestNote.Set("")
		wsModalErr.Set("")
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
					errNote.Set(trf(sh, "admin.sys.sleep_update_fail", formatAdminAPIError(err)))
					return
				}
				savedNote.Set(tr(sh, "admin.sys.sleep_updated"))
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
		wsModalGen++
		wsToggleGen++
		wsSavedNoteGen.Add(1)
		ssrfSaveGen++
		attSaveGen++
		attTestGen++
		saving.Set(false)
		wsSaving.Set(false)
		wsTesting.Set(false)
		wsToggleBusy.Set(false)
		wsModalOpen.Set(false)
		ssrfSaving.Set(false)
		attSaving.Set(false)
		attTesting.Set(false)
		errNote.Set("")
		savedNote.Set("")
		wsModalErr.Set("")
		wsPageErr.Set("")
		wsSavedNote.Set("")
		wsTestNote.Set("")
		wsAPIKeySig.Set("")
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
		ui.Text(func() string { return trLive(sh, "admin.tab.system") }).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))

		ui.Column().Style(s.Width(s.Fill), s.Gap(20)).Children(func() {
			// --- V2.11 Global System Prompt Editor (V5.6 Native Monochrome, Top of System Tab) ---
			renderAdminSystemPromptSection(sh)

			// --- Web Search Configuration (V2.18 Pure Exa Single-Instance Summary Card) ---
			renderSingleInstanceConfigCard(
				sh,
				"admin.sys.sec_websearch",
				wsSavedNote,
				wsPageErr,
				wsToggleSig,
				wsToggleBusy,
				openWSModal,
				func() (bool, string, string) {
					cfg := currentWebSearchConfig(sh, false)
					if !isWebSearchConfigured(cfg) {
						return false, "", ""
					}
					st := cfg.SearchType
					if !st.IsValid() {
						st = protocol.ExaSearchTypeAuto
					}
					cm := cfg.ContentMode
					if !cm.IsValid() {
						cm = protocol.ExaContentModeHighlights
					}
					numRes := cfg.NumResults
					if numRes <= 0 {
						numRes = 5
					}
					return true, "Exa", trCount(sh, numRes, "admin.sys.ws_summary_fmt_one", "admin.sys.ws_summary_fmt", st, cm, numRes)
				},
			)

			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Column().Style(s.Width(s.Fill), s.Gap(20)).Children(func() {
					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						sectionHeader(tr(sh, "admin.sys.sec_mem_budget"), nil)
						insetGroup(func() {
							insetRow(tr(sh, "admin.sys.field_hot_tokens"), "", false, func() {
								fairyTextInput(hotTokensSig).Label(tr(sh, "admin.sys.field_hot_tokens")).Style(s.Width(160), tnumAttr())
							})
							insetRow(tr(sh, "admin.sys.field_hot_count"), "", false, func() {
								fairyTextInput(hotCountSig).Label(tr(sh, "admin.sys.field_hot_count")).Style(s.Width(160), tnumAttr())
							})
							insetRow(tr(sh, "admin.sys.field_soft_ratio"), "", false, func() {
								fairyTextInput(softRatioSig).Placeholder("0–1").Label(tr(sh, "admin.sys.field_soft_ratio")).Style(s.Width(160), tnumAttr())
							})
						})
					})

					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						sectionHeader(tr(sh, "admin.sys.sec_schedules"), nil)
						insetGroup(func() {
							insetRow(
								tr(sh, "admin.sys.field_max_active"),
								"",
								false,
								func() {
									fairyTextInput(maxActiveSchedSig).Placeholder("1–200").Label(tr(sh, "admin.sys.field_max_active")).Style(s.Width(160), tnumAttr())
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
						primaryActionBtn(sh, tr(sh, "admin.sys.save_sys_btn"), saving, func() {
							if saving.Peek() {
								return
							}
							errNote.Set("")
							savedNote.Set("")

							ht, err := strconv.Atoi(strings.TrimSpace(hotTokensSig.Peek()))
							if err != nil || ht <= 0 {
								errNote.Set(tr(sh, "admin.sys.err_hot_tokens"))
								return
							}
							hc, err := strconv.Atoi(strings.TrimSpace(hotCountSig.Peek()))
							if err != nil || hc <= 0 {
								errNote.Set(tr(sh, "admin.sys.err_hot_count"))
								return
							}
							sr, err := strconv.ParseFloat(strings.TrimSpace(softRatioSig.Peek()), 64)
							if err != nil || sr < 0 || sr > 1 {
								errNote.Set(tr(sh, "admin.sys.err_soft_ratio"))
								return
							}
							maxActive, err := strconv.Atoi(strings.TrimSpace(maxActiveSchedSig.Peek()))
							if err != nil || maxActive < protocol.MinSchedulePolicyMaxActive || maxActive > protocol.MaxSchedulePolicyMaxActive {
								errNote.Set(trf(sh, "admin.sys.err_max_active",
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
										errNote.Set(trf(sh, "admin.models.save_failed", formatAdminAPIError(err)))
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
									savedNote.Set(tr(sh, "admin.sys.sys_updated"))
								})
							}()
						})
					})

					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						sectionHeader(tr(sh, "admin.sys.sec_mem_maint"), nil)
						insetGroup(func() {
							insetRow(
								tr(sh, "admin.sys.field_nightly_sleep"),
								"",
								false,
								func() {
									ui.Row().Style(s.Align(s.Center), s.Gap(12)).Children(func() {
										ui.Text(func() string {
											_ = activeUILang(sh)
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
										sw := fairySwitch(memorySleepEnabledSig, "").Label(tr(sh, "admin.sys.field_nightly_sleep"))
										sw.Disabled(memorySleepSaving.Get)
									})
								},
							)
							insetGroupDivider()
							renderMemoryExtractHealthRow(sh)
						})
					})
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
						return tr(sh, "admin.sys.att_err_endpoint")
					}
					if draft.Bucket == "" {
						return tr(sh, "admin.sys.att_err_bucket")
					}
					if draft.AccessKeyID == "" {
						return tr(sh, "admin.sys.att_err_ak")
					}
					if requireSecret && draft.SecretAccessKey == "" {
						saved := currentAttachmentStorageConfig(sh, true)
						if saved == nil || saved.S3 == nil || !saved.S3.HasSecretKey {
							return tr(sh, "admin.sys.att_err_sk")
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
									msg = tr(sh, "admin.sys.att_test_fail")
								}
								attTestErrMsg.Set(msg)
								return
							}
							attTestPassedSig.Set(true)
							attTestErrMsg.Set("")
							attTestSuccessMsg.Set(trf(sh, "admin.sys.att_test_ok", resp.LatencyMs))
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
								attErrNote.Set(trf(sh, "admin.models.save_failed", formatAdminAPIError(err)))
								return
							}
							applyAttachmentStorageConfig(&updated, true)
							attErrNote.Set("")
							attSavedNote.Set(tr(sh, "admin.sys.att_saved"))
						})
					}()
				}

				ui.Dynamic(func() {
					_ = activeUILang(sh)
					sectionHeader(tr(sh, "admin.sys.sec_att_storage"), nil)

					type attDriverOption struct {
						driver protocol.AttachmentStorageDriver
						title  string
						desc   string
					}
					attDriverOptions := []attDriverOption{
						{
							driver: protocol.AttachmentStorageDriverLocal,
							title:  tr(sh, "admin.sys.att_driver_local"),
						},
						{
							driver: protocol.AttachmentStorageDriverS3,
							title:  tr(sh, "admin.sys.att_driver_s3"),
						},
					}

					insetGroup(func() {
						for idx, opt := range attDriverOptions {
							opt := opt
							if idx > 0 {
								insetGroupDivider()
							}
							ui.ButtonBase().
								Label(trf(sh, "admin.sys.att_driver_a11y", opt.title)).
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
											if strings.TrimSpace(opt.desc) != "" {
												ui.Text(opt.desc).Style(
													s.FontSize(12),
													s.TextColor(s.Palette.TextMuted),
												)
											}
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
									ui.Text(tr(sh, "admin.sys.att_field_endpoint")).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
									fairyTextInput(attEndpointSig).
										Placeholder("https://s3.cn-east-1.qiniucs.com").
										Label(tr(sh, "admin.sys.att_endpoint_a11y")).
										Style(s.Width(s.Fill))
								})

								// Row 2: Bucket & Region (2-column wrapping)
								ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(12)).Children(func() {
									ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
										ui.Text(tr(sh, "admin.sys.att_field_bucket")).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
										fairyTextInput(attBucketSig).
											Placeholder("fairy-attachments").
											Label(tr(sh, "admin.sys.att_bucket_a11y")).
											Style(s.Width(s.Fill))
									})
									ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
										ui.Text(tr(sh, "admin.sys.att_field_region")).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
										fairyTextInput(attRegionSig).
											Placeholder("cn-east-1").
											Label(tr(sh, "admin.sys.att_region_a11y")).
											Style(s.Width(s.Fill))
									})
								})

								// Row 3: Access Key & Secret Key (2-column wrapping, masked placeholder only)
								ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(12)).Children(func() {
									ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
										ui.Text("Access Key").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
										fairyTextInput(attAccessKeySig).
											Placeholder(tr(sh, "admin.sys.att_ak_ph")).
											Label(tr(sh, "admin.sys.att_ak_a11y")).
											Style(s.Width(s.Fill))
									})
									ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(5)).Children(func() {
										ui.Text("Secret Key").Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
										ui.Dynamic(func() {
											_ = activeUILang(sh)
											var hasSecret bool
											var masked string
											if cfg := currentAttachmentStorageConfig(sh, false); cfg != nil && cfg.S3 != nil {
												hasSecret = cfg.S3.HasSecretKey
												masked = cfg.S3.SecretKeyMasked
											}
											placeholder := model.FormatAttachmentStorageSecretPlaceholder(hasSecret, masked)
											fairyTextInput(attSecretKeySig).
												Password(true).
												Placeholder(placeholder).
												Label(tr(sh, "admin.sys.att_sk_a11y")).
												Style(s.Width(s.Fill))
										})
									})
								})

								// Row 4: Optional Key Prefix (full width)
								ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
									ui.Text(tr(sh, "admin.sys.att_field_prefix")).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
									fairyTextInput(attKeyPrefixSig).
										Placeholder("fairy/attachments").
										Label(tr(sh, "admin.sys.att_prefix_a11y")).
										Style(s.Width(s.Fill))
								})
							})

							insetGroupDivider()
							insetRow(
								tr(sh, "admin.sys.att_path_style"),
								"",
								false,
								func() {
									fairySwitch(attPathStyleSig, "").Label(tr(sh, "admin.sys.att_path_style"))
								},
							)
							insetGroupDivider()
							insetRow(
								tr(sh, "admin.sys.att_allow_priv"),
								"",
								false,
								func() {
									fairySwitch(attAllowPrivateSig, "").Label(tr(sh, "admin.sys.att_allow_priv"))
								},
							)
						})
					})
				})

				// Dual-scenario gentle notices (s3 -> local, or s3 bucket/endpoint change)
				ui.Dynamic(func() {
					_ = activeUILang(sh)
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
								tr(sh, "admin.sys.att_notice_to_local"),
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
									tr(sh, "admin.sys.att_notice_s3_move"),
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
								Label(tr(sh, "mcp.test_btn")).
								Style(
									s.MinHeight(28),
									s.Padding(5, 12),
									s.Radius(7),
									s.Align(s.Center),
									s.Justify(s.Center),
									s.Background(elevatedSurfaceColor()),
									s.BorderWidth(0.5),
									s.BorderColor(btnBorderColor()),
									elevation1Shadow(),
									s.Hover(s.Background(hoverSurfaceColor())),
									pressScaleAttr(),
									s.Disabled(s.Opacity(0.45)),
									ui.Animate(&ui.Transition{Colors: true, Opacity: true, Pose: true, Animation: animPress120}),
								).
								OnClick(func() {
									runAttachmentStorageTest()
								}).
								Children(func() {
									ui.Text(func() string {
										if attTesting.Get() {
											return trLive(sh, "common.testing")
										}
										return trLive(sh, "mcp.test_btn")
									}).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(s.Palette.Text))
								})
							testBtn.Disabled(func() bool { return attTesting.Get() || attSaving.Get() })
						})

						saveBtn := ui.ButtonBase().
							Label(tr(sh, "admin.sys.att_save_btn")).
							Style(
								s.MinHeight(28),
								s.Padding(5, 13),
								s.Radius(7),
								s.Align(s.Center),
								s.Justify(s.Center),
								s.Background(s.Palette.Accent),
								elevation1Shadow(),
								s.Hover(s.Background(s.Palette.AccentHover)),
								s.Pressed(s.Background(s.Palette.AccentPressed)),
								pressScaleAttr(),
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
										return trLive(sh, "common.saving")
									}
									return trLive(sh, "admin.sys.att_save_btn")
								}).Style(
									s.FontSize(12.5),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.AccentText),
								)
							})
						saveBtn.Disabled(func() bool { return attSaving.Get() || attTesting.Get() })
					})
				})

				// C-17: Unverified S3 Storage Warning Alert (upgraded from inline amber bar to unified fairyAlert Warning)
				fairyAlert(sh, AlertSpec{
					Open:              attConfirmUnverified,
					Severity:          AlertWarning,
					A11yLabel:         trFn(sh, "admin.sys.att_unverified_a11y"),
					Title:             func() string { return trLive(sh, "admin.sys.att_unverified_ttl") },
					Message:           func() string { return trLive(sh, "admin.sys.att_unverified_msg") },
					LeftActionLabelFn: func() string { return trLive(sh, "admin.sys.att_test_first") },
					OnLeftAction: func() {
						runAttachmentStorageTest()
					},
					CancelLabelFn:  func() string { return trLive(sh, "common.cancel") },
					PrimaryLabelFn: func() string { return trLive(sh, "admin.sys.att_save_anyway") },
					PrimaryDisabled: func() bool {
						return attSaving.Get() || attTesting.Get()
					},
					OnPrimary: func() {
						runAttachmentStorageSave()
					},
				})
			})

			// --- Outbound Network SSRF Protection (V2.6.1: 3-tier mode + conditional Fake-IP CIDRs) ---
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					sectionHeader(tr(sh, "admin.sys.sec_ssrf"), nil)

					type ssrfModeOption struct {
						mode  protocol.OutboundSSRFMode
						title string
						desc  string
					}
					ssrfOptions := []ssrfModeOption{
						{
							mode:  protocol.OutboundSSRFModeStrict,
							title: tr(sh, "admin.sys.ssrf_strict"),
							desc:  tr(sh, "admin.sys.ssrf_strict_desc"),
						},
						{
							mode:  protocol.OutboundSSRFModeTransparentProxy,
							title: tr(sh, "admin.sys.ssrf_proxy"),
							desc:  tr(sh, "admin.sys.ssrf_proxy_desc"),
						},
						{
							mode:  protocol.OutboundSSRFModeBasic,
							title: tr(sh, "admin.sys.ssrf_basic"),
							desc:  tr(sh, "admin.sys.ssrf_basic_desc"),
						},
					}

					insetGroup(func() {
						for idx, opt := range ssrfOptions {
							opt := opt
							if idx > 0 {
								insetGroupDivider()
							}
							ui.ButtonBase().
								Label(trf(sh, "admin.sys.ssrf_a11y", opt.title)).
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
											if strings.TrimSpace(opt.desc) != "" {
												ui.Text(opt.desc).Style(
													s.FontSize(12),
													s.TextColor(s.Palette.TextMuted),
												)
											}
										})
									})
								})
						}

						ui.Show(func() bool {
							return ssrfModeSig.Get() == protocol.OutboundSSRFModeTransparentProxy
						}, func() {
							insetGroupDivider()
							ui.Column().Style(s.Width(s.Fill), s.Padding(12, 16), s.Gap(6)).Children(func() {
								ui.Text(tr(sh, "admin.sys.ssrf_cidrs")).Style(
									s.FontSize(13),
									s.FontWeight(s.Medium),
									s.TextColor(s.Palette.Text),
								)
								fairyTextInput(ssrfCIDRsSig).
									Placeholder(protocol.DefaultOutboundSSRFFakeIPCIDRs).
									Label(tr(sh, "admin.sys.ssrf_cidrs")).
									Style(s.Width(s.Fill))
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
						primaryActionBtn(sh, tr(sh, "common.save"), ssrfSaving, func() {
							if ssrfSaving.Peek() {
								return
							}
							ssrfErrNote.Set("")
							ssrfSavedNote.Set("")

							mode := ssrfModeSig.Peek()
							if !mode.IsValid() {
								ssrfErrNote.Set(tr(sh, "admin.sys.ssrf_err_mode"))
								return
							}
							var cidrsPtr *string
							if mode == protocol.OutboundSSRFModeTransparentProxy {
								rawCIDRs := strings.TrimSpace(ssrfCIDRsSig.Peek())
								if rawCIDRs == "" {
									ssrfErrNote.Set(tr(sh, "admin.sys.ssrf_err_cidrs"))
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
										ssrfErrNote.Set(trf(sh, "admin.models.save_failed", formatAdminAPIError(err)))
										return
									}
									if updated.OutboundSSRFMode.IsValid() {
										ssrfModeSig.Set(updated.OutboundSSRFMode)
									}
									if strings.TrimSpace(updated.OutboundSSRFFakeIPCIDRs) != "" {
										ssrfCIDRsSig.Set(strings.TrimSpace(updated.OutboundSSRFFakeIPCIDRs))
									}
									ssrfErrNote.Set("")
									ssrfSavedNote.Set(tr(sh, "admin.sys.ssrf_saved"))
								})
							}()
						}).Label(tr(sh, "admin.sys.ssrf_save_a11y"))
					})
				})
			})
		})
	})

	// === Pure Exa Web Search Unified Modal (480px) ===
	parseExaDraft := func() (st protocol.ExaSearchType, cm protocol.ExaContentMode, numRes, maxChars, maxAge, timeoutSec int, errMsg string) {
		st = protocol.ExaSearchType(strings.TrimSpace(wsSearchTypeSig.Peek()))
		if !st.IsValid() {
			st = protocol.ExaSearchTypeAuto
		}
		cm = protocol.ExaContentMode(strings.TrimSpace(wsContentModeSig.Peek()))
		if !cm.IsValid() {
			cm = protocol.ExaContentModeHighlights
		}
		numRes = 5
		if raw := strings.TrimSpace(wsNumResultsSig.Peek()); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 1 || v > 20 {
				return st, cm, 0, 0, 0, 0, tr(sh, "admin.sys.ws_err_num_results")
			}
			numRes = v
		}
		maxChars = 2000
		if raw := strings.TrimSpace(wsMaxCharsSig.Peek()); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 500 || v > 10000 {
				return st, cm, 0, 0, 0, 0, tr(sh, "admin.sys.ws_err_max_chars")
			}
			maxChars = v
		}
		maxAge = -1
		if raw := strings.TrimSpace(wsMaxAgeHoursSig.Peek()); raw != "" {
			v, err := strconv.Atoi(raw)
			if err == nil && (v == -1 || v == 0 || v == 1 || v == 24) {
				maxAge = v
			}
		}
		timeoutSec = 15
		if raw := strings.TrimSpace(wsTimeoutSig.Peek()); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 3 || v > 60 {
				return st, cm, 0, 0, 0, 0, tr(sh, "admin.sys.ws_err_timeout")
			}
			timeoutSec = v
		}
		return st, cm, numRes, maxChars, maxAge, timeoutSec, ""
	}

	// C-09: Web Search Configuration Modal (V6.1 MD 480px)
	wsActionBusy := func() bool {
		return wsTesting.Get() || wsSaving.Get()
	}
	onTestWS := func() {
		if wsTesting.Peek() || wsSaving.Peek() {
			return
		}
		wsModalErr.Set("")
		wsTestNote.Set("")
		st, cm, _, maxChars, maxAge, timeoutSec, errText := parseExaDraft()
		if errText != "" {
			wsModalErr.Set(errText)
			return
		}
		req := protocol.TestWebSearchRequest{
			BaseURL:        strings.TrimSpace(wsBaseURLSig.Peek()),
			APIKey:         strings.TrimSpace(wsAPIKeySig.Peek()),
			TimeoutSeconds: timeoutSec,
			SearchType:     st,
			ContentMode:    cm,
			MaxCharacters:  maxChars,
			MaxAgeHours:    &maxAge,
		}
		wsTesting.Set(true)
		myGen := wsModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		go func(r protocol.TestWebSearchRequest, gen uint64, uid string, reqCtx context.Context) {
			resp, err := sh.App.TestAdminWebSearch(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive || !wsModalOpen.Peek() || wsModalGen != gen || currentAccountID() != uid {
					return
				}
				wsTesting.Set(false)
				if err != nil {
					wsModalErr.Set(formatAdminAPIError(err))
					return
				}
				if !resp.OK {
					msg := strings.TrimSpace(resp.Message)
					if msg == "" {
						msg = tr(sh, "admin.sys.ws_test_fail")
					}
					wsModalErr.Set(msg)
					return
				}
				wsTestNote.Set(trf(sh, "admin.sys.ws_test_ok", resp.LatencyMs))
			})
		}(req, myGen, startUID, sessCtx)
	}
	onSaveWS := func() {
		if wsSaving.Peek() || wsTesting.Peek() {
			return
		}
		wsModalErr.Set("")
		wsTestNote.Set("")
		st, cm, numRes, maxChars, maxAge, timeoutSec, errText := parseExaDraft()
		if errText != "" {
			wsModalErr.Set(errText)
			return
		}
		apiKey := strings.TrimSpace(wsAPIKeySig.Peek())
		cur := currentWebSearchConfig(sh, true)
		if apiKey == "" && (cur == nil || !cur.HasAPIKey) {
			wsModalErr.Set(tr(sh, "admin.sys.ws_err_apikey"))
			return
		}
		nextEnabled := true
		if wsModalWasConfigured.Peek() && cur != nil {
			nextEnabled = cur.Enabled
		}
		req := protocol.UpdateWebSearchConfigRequest{
			Enabled:        nextEnabled,
			Provider:       protocol.WebSearchProviderExa,
			BaseURL:        strings.TrimSpace(wsBaseURLSig.Peek()),
			APIKey:         apiKey,
			TimeoutSeconds: timeoutSec,
			SearchType:     st,
			ContentMode:    cm,
			NumResults:     numRes,
			MaxCharacters:  maxChars,
			MaxAgeHours:    &maxAge,
		}
		wsSaving.Set(true)
		myGen := wsModalGen
		startUID := currentAccountID()
		sessCtx := sh.App.SessionContext()
		go func(r protocol.UpdateWebSearchConfigRequest, gen uint64, uid string, reqCtx context.Context) {
			updated, err := sh.App.UpdateAdminWebSearchConfig(reqCtx, r)
			sh.App.RunOnUI(func() {
				if !tabAlive || !wsModalOpen.Peek() || wsModalGen != gen || currentAccountID() != uid {
					return
				}
				wsSaving.Set(false)
				if err != nil {
					wsModalErr.Set(trf(sh, "admin.models.save_failed", formatAdminAPIError(err)))
					return
				}
				lastSyncedWSEnabled = updated.Enabled
				wsToggleSig.Set(updated.Enabled)
				wsAPIKeySig.Set("")
				wsModalOpen.Set(false)
				scheduleTransientSavedNote(sh, &settingsTabAlive, &wsSavedNoteGen, wsSavedNote, tr(sh, "common.saved"))
			})
		}(req, myGen, startUID, sessCtx)
	}
	fairyModal(sh, ModalSpec{
		Open:       wsModalOpen,
		Size:       ModalSizeMD,
		Scrollable: true,
		Saving:     wsSaving,
		A11yLabel:  trFn(sh, "admin.sys.ws_modal_a11y"),
		Title: func() string {
			if wsModalWasConfigured.Get() {
				return trLive(sh, "admin.sys.ws_modal_edit")
			}
			return trLive(sh, "admin.sys.ws_modal_create")
		},
		Body: func(_ ui.Element) {
			didFocusWS := false
			ui.Dynamic(func() {
				_ = activeUILang(sh)
				// Row 1: API Key (full width, single placeholder)
				ui.Field("API Key", func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						cfg := currentWebSearchConfig(sh, false)
						hasKey := cfg != nil && cfg.HasAPIKey
						masked := ""
						if cfg != nil {
							masked = cfg.APIKeyMasked
						}
						inp := fairyTextInput(wsAPIKeySig).
							Password(true).
							Placeholder(secretInputPlaceholder(hasKey, masked, tr(sh, "admin.sys.ws_apikey_ph"))).
							Label(tr(sh, "admin.sys.ws_apikey_a11y")).
							Style(s.Width(s.Fill))
						if !didFocusWS {
							didFocusWS = true
							inp.Focus()
						}
					})
				})

				// Row 2: Search Mode + Content Mode
				ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.sys.ws_search_mode"), func() {
							ui.SelectNamed(wsSearchTypeSig, []string{
								string(protocol.ExaSearchTypeAuto),
								string(protocol.ExaSearchTypeLite),
								string(protocol.ExaSearchTypeDeepLite),
								string(protocol.ExaSearchTypeDeep),
							}, exaSearchTypeOptionLabel).Label(tr(sh, "admin.sys.ws_search_a11y")).Style(s.Width(s.Fill))
						})
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.sys.ws_content_mode"), func() {
							ui.SelectNamed(wsContentModeSig, []string{
								string(protocol.ExaContentModeHighlights),
								string(protocol.ExaContentModeText),
							}, exaContentModeOptionLabel).Label(tr(sh, "admin.sys.ws_content_a11y")).Style(s.Width(s.Fill))
						})
					})
				})

				// Row 3: Default Num Results + Max Characters
				ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.sys.ws_num_results"), func() {
							fairyTextInput(wsNumResultsSig).
								Placeholder("5").
								Label(tr(sh, "admin.sys.ws_num_results")).
								Style(s.Width(s.Fill), tnumAttr())
						})
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.sys.ws_max_chars"), func() {
							fairyTextInput(wsMaxCharsSig).
								Placeholder("2000").
								Label(tr(sh, "admin.sys.ws_max_chars")).
								Style(s.Width(s.Fill), tnumAttr())
						})
					})
				})

				// Row 4: Content Freshness (disabled + dimmed under lite mode while preserving selected value)
				isLiteMode := func() bool {
					return wsSearchTypeSig.Get() == string(protocol.ExaSearchTypeLite)
				}
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Field(tr(sh, "admin.sys.ws_freshness"), func() {
						sel := ui.SelectNamed(wsMaxAgeHoursSig, []string{"-1", "24", "1", "0"}, exaMaxAgeOptionLabel).
							Label(tr(sh, "admin.sys.ws_freshness_a11y")).
							Style(
								s.Width(s.Fill),
								s.Disabled(s.Opacity(0.45)),
							)
						sel.Disabled(isLiteMode)
					})
					ui.Show(isLiteMode, func() {
						ui.Text(tr(sh, "admin.sys.ws_lite_note")).Style(
							s.FontSize(11.5),
							s.TextColor(s.Palette.TextMuted),
							s.LineHeight(1.4),
						)
					})
				})

				// Row 5: Base URL (Grow 2) + Timeout Seconds (Grow 1)
				ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
					ui.Column().Style(s.Grow(2), s.MinWidth(0)).Children(func() {
						ui.Field("Base URL", func() {
							fairyTextInput(wsBaseURLSig).
								Placeholder("https://api.exa.ai").
								Label(tr(sh, "admin.sys.ws_baseurl_a11y")).
								Style(s.Width(s.Fill))
						})
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Field(tr(sh, "admin.sys.ws_timeout"), func() {
							fairyTextInput(wsTimeoutSig).
								Placeholder("15").
								Label(tr(sh, "admin.sys.ws_timeout")).
								Style(s.Width(s.Fill), tnumAttr())
						})
					})
				})
			})
		},
		Banners: func() {
			renderModalTestSuccessBanner(wsTestNote)
			ui.Show(func() bool { return wsModalErr.Get() != "" }, func() {
				flatInlineNoticeSig(s.Palette.Danger, dangerSoftColor(), wsModalErr)
			})
		},
		FooterLeft: func() {
			ghostActionBtnDisabled(sh, tr(sh, "admin.sys.ws_test_btn"), func() string {
				if wsTesting.Get() {
					return trLive(sh, "common.testing")
				}
				return trLive(sh, "admin.sys.ws_test_btn")
			}, wsActionBusy, onTestWS)
		},
		FooterSecondary: func() {
			ghostActionBtnDisabled(sh, tr(sh, "common.cancel"), func() string { return trLive(sh, "common.cancel") }, wsSaving, func() { wsModalOpen.Set(false) })
		},
		FooterPrimary: func() {
			primaryActionBtnDyn(sh, tr(sh, "common.save"), func() string {
				if wsSaving.Get() {
					return trLive(sh, "common.saving")
				}
				return trLive(sh, "common.save")
			}, wsActionBusy, onSaveWS)
		},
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
		return nil, fmt.Errorf("%s", tUI("admin.usage.err_date_fmt"))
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
		return nil, nil, fmt.Errorf("%s", tUI("admin.usage.err_date_order"))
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
		_ = activeUILang(sh)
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
			ui.Text(func() string { return trLive(sh, "admin.sys.field_extract_state") }).Style(
				s.FontSize(13.5),
				s.FontWeight(s.Medium),
				s.TextColor(s.Palette.Text),
			)
			ui.Show(func() bool {
				p := healthMemo.Get()
				return p.State == model.MemoryExtractHealthStateDegraded && p.Reason != ""
			}, func() {
				ui.Box().
					Label(trFn(sh, "admin.sys.extract_err_a11y")).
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
					filterErr.Set(trf(sh, "admin.usage.query_failed", formatAdminAPIError(err)))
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
		ui.Dynamic(func() {
			_ = activeUILang(sh)
			ui.Column().Style(s.Width(s.Fill), s.Gap(24)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(12), s.Wrap(true)).Children(func() {
					ui.Text(tr(sh, "admin.tab.usage")).Style(s.FontSize(20), s.FontWeight(s.Semibold), s.TextColor(s.Palette.Text))
					ui.Segmented(
						quickPeriodIdx,
						tr(sh, "admin.usage.period_today"),
						tr(sh, "admin.usage.period_7d"),
						tr(sh, "admin.usage.period_month"),
						tr(sh, "admin.usage.period_all"),
					).
						Label(tr(sh, "admin.usage.period_a11y")).
						Style(s.Width(280))
				})

				// Compact Date Range Filter inside Inset Group
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					insetGroup(func() {
						ui.Row().Style(s.Width(s.Fill), s.Padding(12, 16), s.Align(s.End), s.Gap(10), s.Wrap(true)).Children(func() {
							ui.Box().Style(s.Width(180)).Children(func() {
								ui.Field(tr(sh, "admin.usage.field_from"), func() {
									fairyTextInput(fromInput).Placeholder("YYYY-MM-DD").Label(tr(sh, "admin.usage.field_from")).Style(s.Width(s.Fill), tnumAttr())
								})
							})
							ui.Box().Style(s.Width(180)).Children(func() {
								ui.Field(tr(sh, "admin.usage.field_to"), func() {
									fairyTextInput(toInput).Placeholder("YYYY-MM-DD").Label(tr(sh, "admin.usage.field_to")).Style(s.Width(s.Fill), tnumAttr())
								})
							})
							primaryActionBtn(sh, tr(sh, "admin.usage.query_btn"), loading, runQuery)
							ghostActionBtn(sh, tr(sh, "common.reset"), func() {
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
			})
		})

		ui.Dynamic(func() {
			_ = activeUILang(sh)
			au := sh.App.AdminUsage.Get()
			if au == nil {
				insetGroup(func() {
					ui.Row().Style(s.Width(s.Fill), s.Padding(28, 16), s.Justify(s.Center)).Children(func() {
						ui.Text(tr(sh, "admin.usage.empty")).Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
					})
				})
				return
			}

			totalTok := totalTokensFromSummary(au.Total)

			// Group 1: Core Technical Summary (Pure USD, 4 KPI columns inside Inset Group)
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader(tr(sh, "admin.usage.sec_summary"), nil)
				insetGroup(func() {
					ui.Row().Style(s.Width(s.Fill), s.Padding(14, 16), s.Gap(16)).Children(func() {
						renderAdminKPICell(tr(sh, "admin.usage.kpi_cost"), formatUSDMicros(au.Total.CostUSDMicros), tr(sh, "admin.usage.kpi_cost_sub"))
						renderAdminKPICell(tr(sh, "admin.usage.kpi_tokens"), formatTokenCount(totalTok), trf(sh, "admin.usage.kpi_read_sub", formatTokenCount(au.Total.CacheReadTokens)))
						renderAdminKPICell(tr(sh, "admin.usage.kpi_cache_hit"), formatPercent(au.Total.CacheHitRate), "Prompt Cache")
						renderAdminKPICell(tr(sh, "admin.usage.kpi_requests"), fmt.Sprintf("%d", au.Total.RequestCount), trCount(sh, len(au.ByUser), "admin.usage.kpi_users_sub_one", "admin.usage.kpi_users_sub", len(au.ByUser)))
					})
				})
			})

			// Group 2: 4-Dimensional Token Breakdown + Call Type / Call Group Breakdown
			ui.Column().Style(s.Width(s.Fill)).Children(func() {
				sectionHeader(tr(sh, "admin.usage.sec_4dim"), nil)
				insetGroup(func() {
					ui.Column().Style(s.Width(s.Fill), s.Padding(14, 16), s.Gap(10)).Children(func() {
						dims := []struct {
							Label string
							Val   int64
							Col   s.Color
						}{
							{tr(sh, "admin.usage.dim_input"), au.Total.InputTokens, chartToneColor("violet", 3)},
							{tr(sh, "admin.usage.dim_output"), au.Total.OutputTokens, chartToneColor("cobalt", 1)},
							{tr(sh, "admin.usage.dim_cache_read"), au.Total.CacheReadTokens, s.Palette.Success},
							{tr(sh, "admin.usage.dim_cache_write"), au.Total.CacheWriteTokens, s.Palette.Warning},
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
					sectionHeader(tr(sh, "admin.usage.sec_by_call"), nil)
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
										trCount(sh, int(ct.Summary.RequestCount), "admin.usage.call_count_one", "admin.usage.call_count", ct.Summary.RequestCount),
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
				sectionHeader(tr(sh, "admin.usage.sec_ranking"), func() {
					ui.Segmented(rankTabIdx, tr(sh, "admin.usage.rank_by_user"), tr(sh, "admin.usage.rank_by_model")).
						Label(tr(sh, "admin.usage.rank_a11y")).
						Style(s.Width(176))
				})

				insetGroup(func() {
					ui.Dynamic(func() {
						_ = activeUILang(sh)
						if rankTabIdx.Get() == 1 {
							if len(au.ByModel) == 0 {
								ui.Row().Style(s.Width(s.Fill), s.Padding(24, 16), s.Justify(s.Center)).Children(func() {
									ui.Text(tr(sh, "admin.usage.empty_model")).Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
								})
								return
							}
							ui.Row().Style(s.Width(s.Fill), s.Padding(10, 16), s.Gap(8)).Children(func() {
								ui.Text(tr(sh, "admin.usage.col_model")).Style(s.Grow(1), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
								ui.Text(tr(sh, "admin.usage.col_provider")).Style(s.Width(100), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
								ui.Text(tr(sh, "admin.usage.col_requests")).Style(s.Width(64), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
								ui.Text("Tokens").Style(s.Width(84), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
								ui.Text(tr(sh, "admin.usage.col_cost")).Style(s.Width(90), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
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
								ui.Text(tr(sh, "admin.usage.empty_user")).Style(s.FontSize(12.5), s.TextColor(textTertiaryColor()))
							})
							return
						}
						ui.Row().Style(s.Width(s.Fill), s.Padding(10, 16), s.Gap(8)).Children(func() {
							ui.Text(tr(sh, "admin.usage.col_user")).Style(s.Grow(1), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()))
							ui.Text(tr(sh, "admin.usage.col_requests")).Style(s.Width(64), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
							ui.Text("Tokens").Style(s.Width(84), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
							ui.Text(tr(sh, "admin.usage.col_cache_hit")).Style(s.Width(76), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
							ui.Text(tr(sh, "admin.usage.col_cost")).Style(s.Width(90), s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(textTertiaryColor()), s.TextAlign(s.End))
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
		return "Gemini Decisions"
	default:
		return "OpenAI Decisions"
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
