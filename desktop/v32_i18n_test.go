package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestMain(m *testing.M) {
	// Pin default OS locale to zh-CN during unit/render tests so pre-V3.2 tests
	// that do not explicitly set a UI language remain deterministic regardless of
	// host OS locale. V3.2 i18n tests explicitly switch languages and restore zh-CN.
	model.SetOSLocaleOverride("zh-CN")
	model.SetActiveLang(model.LangZhHans)
	code := m.Run()
	model.SetOSLocaleOverride("")
	os.Exit(code)
}

func containsHanRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func assertNoLeakedHanInEnglishTexts(t *testing.T, scope string, texts []string, allowedSubstrings ...string) {
	t.Helper()
	for _, raw := range texts {
		cleaned := strings.ReplaceAll(raw, "简体中文", "")
		for _, allow := range allowedSubstrings {
			if allow != "" {
				cleaned = strings.ReplaceAll(cleaned, allow, "")
			}
		}
		if containsHanRune(cleaned) {
			t.Errorf("[%s] leaked Han characters in English UI text: %q (remaining=%q)", scope, raw, cleaned)
		}
	}
}

func newV32TestShell(t *testing.T, extraHandler http.HandlerFunc) (*ShellUI, *[]string, *sync.Mutex) {
	t.Helper()
	prevOverride := model.OSLocaleOverride()
	t.Cleanup(func() {
		model.SetOSLocaleOverride(prevOverride)
		model.SetActiveLang(model.LangZhHans)
	})
	model.SetOSLocaleOverride("zh-CN")
	model.SetActiveLang(model.LangZhHans)

	var mu sync.Mutex
	var acceptLangs []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/bots") {
			mu.Lock()
			acceptLangs = append(acceptLangs, r.Header.Get("Accept-Language"))
			mu.Unlock()
		}
		if extraHandler != nil {
			extraHandler(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	st, err := model.OpenLocalStore(filepath.Join(t.TempDir(), "v32.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sec := model.NewMemorySecretStore()
	_ = sec.Set("access_token", "v32-test-token")
	cli := model.NewClient(srv.URL, "dev-v32", sec, srv.Client())
	app := model.NewAppState(st, cli, sec)
	app.Gate.Set(model.GateReady)
	app.CurrentUser.Set(&protocol.UserDTO{
		ID:       "u-owner",
		Email:    "owner@fairy.test",
		Nickname: "Alex",
		Role:     protocol.RoleOwner,
		Status:   protocol.UserStatusActive,
	})
	now := time.Now().UTC()
	bots := []protocol.BotDTO{
		{
			ID:          "bot-fairy",
			Name:        "Fairy",
			AvatarColor: "graphite",
			AvatarIcon:  "spark",
			IsDefault:   true,
			UpdatedAt:   now,
		},
		{
			ID:          "bot-dev",
			Name:        "Coder",
			AvatarColor: "sky",
			AvatarIcon:  "terminal",
			UpdatedAt:   now,
		},
	}
	app.Bots.Set(bots)
	app.SelectedBotID.Set("bot-fairy")

	sh := NewShellUI(app)
	return sh, &acceptLangs, &mu
}

// -----------------------------------------------------------------------------
// Gate 1: Desktop UI catalog parity, placeholder format verbs, and Endonym rule
// -----------------------------------------------------------------------------

func TestV32_CatalogParityPlaceholdersAndEndonymRule(t *testing.T) {
	zh := uiCatalogZhMap()
	en := uiCatalogEnMap()

	if len(zh) == 0 || len(en) == 0 {
		t.Fatalf("desktop UI catalogs must not be empty: zh=%d en=%d", len(zh), len(en))
	}

	// Endonym iron rule in BOTH catalogs
	if zh["lang.zh_cn"] != "简体中文" || en["lang.zh_cn"] != "简体中文" {
		t.Fatalf("Endonym violation for lang.zh_cn: zh=%q en=%q", zh["lang.zh_cn"], en["lang.zh_cn"])
	}
	if zh["lang.en"] != "English" || en["lang.en"] != "English" {
		t.Fatalf("Endonym violation for lang.en: zh=%q en=%q", zh["lang.en"], en["lang.en"])
	}
	if zh["lang.system"] != "跟随系统" || en["lang.system"] != "System" {
		t.Fatalf("System label mismatch: zh=%q en=%q", zh["lang.system"], en["lang.system"])
	}
	if got := languagePrefValues(); strings.Join(got, ",") != "system,zh-CN,en" {
		t.Fatalf("languagePrefValues = %v, want [system zh-CN en]", got)
	}

	verbRe := regexp.MustCompile(`%(?:\[\d+\])?[-+# 0]*(?:\*|\d+)?(?:\.(?:\*|\d+))?([vTtbcdoqxXUeEfFgGsp%])`)
	extractVerbs := func(s string) []string {
		all := verbRe.FindAllStringSubmatch(s, -1)
		var out []string
		for _, m := range all {
			if m[1] == "%" {
				continue
			}
			out = append(out, "%"+m[1])
		}
		return out
	}

	keys := make([]string, 0, len(zh))
	for k := range zh {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		zv := zh[k]
		if strings.TrimSpace(zv) == "" {
			t.Errorf("uiCatalogZh[%q] is empty", k)
		}
		ev, ok := en[k]
		if !ok {
			t.Errorf("key %q missing in uiCatalogEn", k)
			continue
		}
		if strings.TrimSpace(ev) == "" {
			t.Errorf("uiCatalogEn[%q] is empty", k)
		}
		// Zero Han in English catalog except Endonym "简体中文"
		if k != "lang.zh_cn" && containsHanRune(ev) {
			t.Errorf("uiCatalogEn[%q] contains non-whitelisted Han characters: %q", k, ev)
		}
		zVerbs := extractVerbs(zv)
		eVerbs := extractVerbs(ev)
		if strings.Join(zVerbs, ",") != strings.Join(eVerbs, ",") {
			t.Errorf("fmt placeholder mismatch for %q: zh=%v en=%v (zh=%q en=%q)", k, zVerbs, eVerbs, zv, ev)
		}
	}
	for k := range en {
		if _, ok := zh[k]; !ok {
			t.Errorf("key %q exists in uiCatalogEn but missing in uiCatalogZh", k)
		}
	}
}

// -----------------------------------------------------------------------------
// Gate 2: AST Zero Bare Han Literals across desktop/*.go & desktop/model/*.go
// -----------------------------------------------------------------------------

func TestV32_ASTZeroBareHanLiterals(t *testing.T) {
	// Strict, minimal whitelist of non-UI / legacy protocol-compat / forbidden-file literals.
	allowedFiles := map[string]bool{
		// Spec-forbidden read-only file (desktop/bot_avatar*.go must not be touched).
		"bot_avatar_3d.go": true,
		// Bilingual translation catalogs themselves.
		"l10n_catalog.go":       true,
		"model/l10n_catalog.go": true,
		// Chinese LLM no-output / filler detection patterns (protocol/NLP heuristic, never rendered as UI).
		"model/nooutput.go": true,
	}
	allowedLiteralsByFile := map[string]map[string]bool{
		// Non-UI error-text classifier for macOS Screen Recording permission error strings.
		"quickchat_panel.go": {
			"权限": true,
		},
		// Exported legacy compatibility constants verified by pre-V3.2 unit tests.
		"model/attachments.go": {
			"暂不支持上传文件夹，请选择具体图片或文档文件": true,
			"单条消息最多附带 5 个附件":           true,
		},
		// Protocol default thinking sentinel & rate-limit error text classifiers.
		"model/state.go": {
			"思考中…": true,
			"限流":   true,
			"频率":   true,
		},
		// Exported legacy compatibility constants verified by pre-V3.2 unit tests.
		"model/v26_protocol.go": {
			"已移除 SSE 连接方式，请确认服务端支持 Streamable HTTP 后重新测试并启用": true,
		},
		"model/v27_admin_models.go": {
			"默认自动探测，对支持 Responses API 的模型优先使用并可自动回退": true,
		},
	}

	scanDir := func(dir, relPrefix string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", dir, err)
		}
		fset := token.NewFileSet()
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			rel := name
			if relPrefix != "" {
				rel = relPrefix + "/" + name
			}
			if allowedFiles[rel] {
				continue
			}
			fullPath := filepath.Join(dir, name)
			f, err := parser.ParseFile(fset, fullPath, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", rel, err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					val = lit.Value
				}
				if !containsHanRune(val) {
					return true
				}
				if allowedLiteralsByFile[rel][val] {
					return true
				}
				pos := fset.Position(lit.Pos())
				t.Errorf("unlocalized bare Han literal at %s:%d: %s", rel, pos.Line, lit.Value)
				return true
			})
		}
	}

	scanDir(".", "")
	scanDir("model", "model")
}

// -----------------------------------------------------------------------------
// Gate 3: 0-Restart Live Hot-Switch across all 5 desktop surfaces + Accept-Language
// -----------------------------------------------------------------------------

func TestV32_LiveHotSwitchAllFiveSurfacesZeroRestart(t *testing.T) {
	sh, acceptLangs, mu := newV32TestShell(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/messages") {
			_, _ = w.Write([]byte(`{"messages":[{"id":"msg-sys-rem","bot_id":"bot-fairy","seq":1,"role":"system_event","status":"completed","system_event":{"type":"schedule_changed","action":"created","title":"Daily standup"},"created_at":"2026-12-30T10:00:00Z"},{"id":"msg-user-1","bot_id":"bot-fairy","seq":2,"role":"user","status":"completed","content":"Hello Fairy","created_at":"2026-12-30T10:01:00Z"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"bots":[]}`))
	})

	// Seed rich data for Main Chat, Inspector, Settings, and Admin (ASCII user content so Han check is airtight).
	now := time.Now().UTC()
	seedMsgs := []protocol.MessageDTO{
		{
			ID:     "msg-sys-rem",
			BotID:  "bot-fairy",
			Seq:    1,
			Role:   protocol.MessageRoleSystemEvent,
			Status: protocol.MessageStatusCompleted,
			SystemEvent: &protocol.SystemEventDTO{
				Type:   protocol.SystemEventScheduleChanged,
				Action: protocol.ScheduleEventCreated,
				Title:  "Daily standup",
			},
			CreatedAt: now,
		},
		{
			ID:        "msg-user-1",
			BotID:     "bot-fairy",
			Seq:       2,
			Role:      protocol.MessageRoleUser,
			Status:    protocol.MessageStatusCompleted,
			Content:   "Hello Fairy",
			CreatedAt: now,
		},
	}
	sh.App.Messages.Set(seedMsgs)
	sh.App.BotState("bot-fairy").Messages.Set(seedMsgs)
	sh.App.AdminModels.Set([]protocol.AdminModelDTO{
		{
			ModelDTO: protocol.ModelDTO{
				ID:              "m-1",
				DisplayName:     "Claude Sonnet 4",
				Provider:        protocol.ProviderAnthropic,
				ProviderModelID: "claude-sonnet-4",
				ContextWindow:   200000,
				IsDefault:       true,
				IsEnabled:       true,
				SupportsVision:  true,
			},
		},
	})
	sh.App.AdminUsers.Set([]protocol.UserDTO{
		{ID: "u-owner", Email: "owner@fairy.test", Nickname: "Alex", Role: protocol.RoleOwner, Status: protocol.UserStatusActive},
	})

	// Wire desktop shell for Native App Menu & Tray Menu verification (Surfaces 4 & 5)
	ds := NewDesktopShell(sh)
	ds.SetPlatformOS("darwin")
	ds.SetTrayAvailable(true)
	var lastMenu *mygo.Menu
	ds.SetAppMenuBuilders(
		func() *mygo.Menu { return buildNativeAppMenu(sh) },
		buildRecordingSafeAppMenu,
	)
	ds.SetAppMenuHook(func(m *mygo.Menu) { lastMenu = m })
	ds.mu.Lock()
	ds.trayUnreadCount = 3
	ds.mu.Unlock()
	sh.App.OnLocaleChanged = func(_ string) {
		ds.InstallNativeAppMenu()
		ds.RebuildTrayMenu()
	}

	// Surface 1: Main Window (Chat + Sidebar + Inspector + Settings + Admin)
	var mainCtx *ui.Context
	ttMain := ui.NewTester(func() {
		if mainCtx == nil {
			mainCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { mainCtx.Post(fn) })
		}
		renderRootView(sh)
	}, 1280, 820)

	// Surface 2: Standalone Single-Bot Window
	ttStandalone := ui.NewTester(func() {
		renderStandaloneBotView(sh, "bot-dev", ui.NewSignal(false), ui.NewSignal(InspectorTabMemory), ui.NewSignal(false), nil)
	}, 920, 720)

	lastAcceptLang := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(*acceptLangs) == 0 {
			return ""
		}
		return (*acceptLangs)[len(*acceptLangs)-1]
	}

	// Initially zh-Hans -> HTTP sends Accept-Language: zh-CN
	_, _ = sh.App.Client.ListBots(context.Background(), "")
	if got := lastAcceptLang(); got != "zh-CN" {
		t.Fatalf("initial Accept-Language = %q, want zh-CN", got)
	}
	sh.InspectorOpen.Set(true)
	sh.ActiveRoute.Set(RouteChat)
	ttMain.Frame()
	ttStandalone.Frame()
	if !ttMain.HasText("记忆") || !ttMain.HasText("提醒") {
		t.Fatalf("expected initial Chinese Inspector tabs, texts=%v", ttMain.Texts())
	}

	// Hot-switch to English (0-restart!)
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	_, _ = sh.App.Client.ListBots(context.Background(), "")
	if got := lastAcceptLang(); got != "en" {
		t.Fatalf("Accept-Language after zh->en switch = %q, want en", got)
	}
	ttMain.Frame()
	ttStandalone.Frame()

	// Verify Surface 1: Chat + Sidebar + Inspector (all 3 tabs)
	for _, tab := range []int{InspectorTabMemory, InspectorTabSchedules, InspectorTabConfig} {
		sh.InspectorTab.Set(tab)
		ttMain.Frame()
		assertNoLeakedHanInEnglishTexts(t, "MainChat/Inspector", ttMain.Texts())
	}
	if !ttMain.HasText("Memory") || !ttMain.HasText("Reminders") || !ttMain.HasText("Settings") {
		t.Fatalf("MainChat Inspector did not hot-switch to English: %v", ttMain.Texts())
	}
	if !ttMain.HasText("Created reminder") {
		t.Fatalf("expected English structured reminder event row, texts=%v", ttMain.Texts())
	}

	// Verify Surface 1: Settings all 5 tabs + Language Select Endonyms + Appearance Segmented
	sh.ActiveRoute.Set(RouteSettings)
	for _, tab := range []int{SettingsTabGeneral, SettingsTabAccount, SettingsTabProfile, SettingsTabUsage, SettingsTabLocalTools} {
		sh.SettingsTab.Set(tab)
		ttMain.Frame()
		assertNoLeakedHanInEnglishTexts(t, "Settings/"+strconv.Itoa(tab), ttMain.Texts())
	}
	sh.SettingsTab.Set(SettingsTabGeneral)
	ttMain.Frame()
	for _, want := range []string{"General", "Account", "Memory", "Usage", "Permissions", "Appearance", "Auto", "Light", "Dark", "Language"} {
		if !ttMain.HasText(want) {
			t.Errorf("Settings->General missing %q after live switch to English; texts=%v", want, ttMain.Texts())
		}
	}

	// Verify Surface 1: Admin all 5 tabs + Segmented controls
	sh.ActiveRoute.Set(RouteAdmin)
	for _, tab := range []int{AdminTabModels, AdminTabConnections, AdminTabUsers, AdminTabSystem, AdminTabUsage} {
		sh.AdminTab.Set(tab)
		ttMain.Frame()
		assertNoLeakedHanInEnglishTexts(t, "Admin/"+strconv.Itoa(tab), ttMain.Texts())
	}
	for _, want := range []string{"Models", "Connections", "Users", "System", "Usage"} {
		if !ttMain.HasText(want) {
			t.Errorf("Admin left rail missing %q after live switch to English; texts=%v", want, ttMain.Texts())
		}
	}

	// Verify Surface 2: Standalone Window hot-switched with 0 leaked Han
	assertNoLeakedHanInEnglishTexts(t, "StandaloneWindow", ttStandalone.Texts())

	// Verify Surface 4: Native App Menu normal & recording-safe modes
	if lastMenu == nil {
		t.Fatalf("expected InstallNativeAppMenu to rebuild menu on language change")
	}
	if ds.IsAppMenuSwappedForRecording() {
		t.Fatalf("app menu should not be in recording-safe mode before recording starts")
	}
	// Enter shortcut recording -> recording-safe menu swaps in and stays active across locale switch
	ds.SetShortcutsPaused(true)
	if !ds.IsAppMenuSwappedForRecording() {
		t.Fatalf("expected recording-safe app menu while shortcuts paused")
	}
	ds.InstallNativeAppMenu()
	if !ds.IsAppMenuSwappedForRecording() {
		t.Fatalf("InstallNativeAppMenu during recording must preserve recording-safe interception!")
	}
	ds.SetShortcutsPaused(false)
	if ds.IsAppMenuSwappedForRecording() {
		t.Fatalf("expected normal app menu restored after recording ends")
	}

	// Verify Surface 5: Tray menu label & unread count live-localized
	if got := formatTrayShowMainLabel(3); got != "Show Fairy (3 unread)" {
		t.Fatalf("English tray label = %q, want %q", got, "Show Fairy (3 unread)")
	}
	if trayMenu := ds.RebuildTrayMenu(); trayMenu == nil {
		t.Fatalf("RebuildTrayMenu returned nil in English mode")
	}

	// Hot-switch BACK to Chinese (0-restart!)
	if err := sh.App.SetUILanguage(model.UILanguageZhCN); err != nil {
		t.Fatalf("SetUILanguage(zh-CN): %v", err)
	}
	_, _ = sh.App.Client.ListBots(context.Background(), "")
	if got := lastAcceptLang(); got != "zh-CN" {
		t.Fatalf("Accept-Language after en->zh switch = %q, want zh-CN", got)
	}
	sh.ActiveRoute.Set(RouteSettings)
	sh.SettingsTab.Set(SettingsTabGeneral)
	ttMain.Frame()
	if !ttMain.HasText("通用") || !ttMain.HasText("自动") || !ttMain.HasText("语言") {
		t.Fatalf("Settings->General did not hot-switch back to Chinese; texts=%v", ttMain.Texts())
	}
	if got := formatTrayShowMainLabel(3); got != "显示 Fairy 主窗口（3 条未读）" {
		t.Fatalf("Chinese tray label = %q, want %q", got, "显示 Fairy 主窗口（3 条未读）")
	}

	// Zero Untracked reactive reads on both windows
	if u := ttMain.Untracked(); len(u) > 0 {
		t.Errorf("MainWindow hot-switch reported Untracked reads: %v", u)
	}
	if u := ttStandalone.Untracked(); len(u) > 0 {
		t.Errorf("StandaloneWindow hot-switch reported Untracked reads: %v", u)
	}
}

// -----------------------------------------------------------------------------
// Gate 4: QuickChat Hot-Switch Preserves Draft Text & Attached Context Chips
// -----------------------------------------------------------------------------

func TestV32_QuickChatHotSwitchPreservesDraftAndChips(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)
	qc := NewQuickChatManager(sh)
	t.Cleanup(qc.Close)

	const draftText = "Please explain this panic stack trace"
	qc.BotID.Set("bot-fairy")
	qc.InputText.Set(draftText)
	qc.FrontCtx.Set(quickchat.FrontContext{
		AppName:      "Xcode",
		SelectedText: "fatal error: nil pointer dereference",
	})
	qc.ScreenshotJPEG.Set([]byte{0xFF, 0xD8, 0xFF, 0xD9})
	qc.ScreenshotDismissed.Set(false)
	qc.AppChipDismissed.Set(false)
	qc.SelectedChipDismissed.Set(false)

	tt := ui.NewTester(func() {
		renderQuickChatPanel(sh, qc)
	}, 640, 440)
	tt.Frame()

	// Verify initial Chinese state shows draft & chips
	if !tt.HasText("Xcode") || !tt.HasText("当前画面") || !tt.HasText("已选文字（36 字）") {
		t.Fatalf("expected Chinese QuickChat chips before switch, texts=%v", tt.Texts())
	}

	// Switch to English -> chrome updates live, 0 leaked Han, draft & chips 100% preserved!
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	tt.Frame()

	assertNoLeakedHanInEnglishTexts(t, "QuickChat(en)", tt.Texts())
	if !tt.HasText("Xcode") || !tt.HasText("Current Screen") {
		t.Fatalf("expected English QuickChat chips after hot-switch, texts=%v", tt.Texts())
	}
	if got := qc.InputText.Peek(); got != draftText {
		t.Fatalf("QuickChat InputText lost on zh->en switch: got %q, want %q", got, draftText)
	}
	if got := qc.FrontCtx.Peek().AppName; got != "Xcode" {
		t.Fatalf("QuickChat AppName lost on zh->en switch: got %q", got)
	}
	if got := qc.FrontCtx.Peek().SelectedText; got != "fatal error: nil pointer dereference" {
		t.Fatalf("QuickChat SelectedText lost on zh->en switch: got %q", got)
	}
	if len(qc.ScreenshotJPEG.Peek()) != 4 || qc.ScreenshotDismissed.Peek() {
		t.Fatalf("QuickChat Screenshot chip lost on zh->en switch")
	}

	// Switch back to Chinese -> draft & chips STILL 100% preserved!
	if err := sh.App.SetUILanguage(model.UILanguageZhCN); err != nil {
		t.Fatalf("SetUILanguage(zh-CN): %v", err)
	}
	tt.Frame()

	if !tt.HasText("当前画面") {
		t.Fatalf("expected Chinese QuickChat chip after en->zh switch, texts=%v", tt.Texts())
	}
	if got := qc.InputText.Peek(); got != draftText {
		t.Fatalf("QuickChat InputText lost on en->zh switch: got %q, want %q", got, draftText)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("QuickChat hot-switch reported Untracked reads: %v", u)
	}
}

// -----------------------------------------------------------------------------
// Gate 5: D-1 ~ D-6 English Anti-Truncation & Zero-Jitter Guardrails
// -----------------------------------------------------------------------------

func TestV32_AntiTruncationGuardrailsD1ToD6(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}

	// D-1: MinInspectorWidth >= 264px and 3-tab segmented (Memory | Reminders | Settings) fits cleanly at 264px
	if model.MinInspectorWidth < 264 {
		t.Fatalf("D-1 violation: MinInspectorWidth = %v, want >= 264", model.MinInspectorWidth)
	}
	t.Run("D1_Inspector264pxSegmented", func(t *testing.T) {
		widthSig := ui.NewSignal[float32](264)
		widthMemo := ui.NewMemo(func() float32 { return widthSig.Get() })
		dragging := ui.NewSignal(false)
		tt := ui.NewTester(func() {
			renderInspector(sh, false, widthMemo, dragging)
		}, 264, 720)
		tt.Frame()
		assertNoLeakedHanInEnglishTexts(t, "D1_Inspector", tt.Texts())
		rMem, ok1 := tt.Find("Assistant Memory")
		rRem, ok2 := tt.Find("Assistant Reminders")
		rSet, ok3 := tt.Find("Assistant Settings")
		if !ok1 || !ok2 || !ok3 {
			t.Fatalf("D-1: missing Inspector tab rects: ok=(%v,%v,%v) texts=%v", ok1, ok2, ok3, tt.Texts())
		}
		if rMem.W <= 0 || rRem.W <= 0 || rSet.W <= 0 {
			t.Fatalf("D-1: zero-width tab rects: mem=%+v rem=%+v set=%+v", rMem, rRem, rSet)
		}
		if rMem.X+rMem.W > rRem.X+1 || rRem.X+rRem.W > rSet.X+1 || rSet.X+rSet.W > 265 {
			t.Fatalf("D-1: Inspector tabs overlap or overflow 264px rail: mem=%+v rem=%+v set=%+v", rMem, rRem, rSet)
		}
		if rMem.H > 36 || rRem.H > 36 || rSet.H > 36 {
			t.Fatalf("D-1: Inspector tab wrapped vertically: mem=%+v rem=%+v set=%+v", rMem, rRem, rSet)
		}
	})

	// D-2: Approval card checkbox "Allow similar this turn" & 120px field label column ("Working directory")
	t.Run("D2_ApprovalCardFooterAndFields", func(t *testing.T) {
		ap := protocol.ToolApprovalDTO{
			ID:         "ap-d2",
			ToolName:   "local_write_file",
			HumanTitle: "Write config.yaml",
			Status:     protocol.ToolApprovalPending,
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "Working directory", Value: "/Users/alex/workspace/fairy"},
			},
			AllowRememberForTurn: true,
		}
		tt := ui.NewTester(func() {
			renderToolApprovalCard(sh, ap, nil)
		}, 460, 360)
		tt.Frame()
		assertNoLeakedHanInEnglishTexts(t, "D2_Approval", tt.Texts())
		if !tt.HasText("Allow similar this turn") {
			t.Fatalf("D-2: missing exact English checkbox text 'Allow similar this turn'; texts=%v", tt.Texts())
		}
		if !tt.HasText("Working directory") {
			t.Fatalf("D-2: missing 'Working directory' field label; texts=%v", tt.Texts())
		}
		if !tt.HasText("Cancel") {
			t.Fatalf("D-2: missing Cancel action button; texts=%v", tt.Texts())
		}
	})

	// D-3: Questions card multi-item pagination ("Skip", "Next (1/2)", "Submit", "Or reply in chat")
	t.Run("D3_QuestionsCardPagination", func(t *testing.T) {
		q := protocol.ToolQuestionDTO{
			ID:     "q-d3",
			Status: protocol.ToolQuestionPending,
			Questions: []protocol.ToolQuestionItemDTO{
				{
					ID:     "item-1",
					Prompt: "Target platform?",
					Options: []protocol.ToolQuestionOptionDTO{
						{ID: "opt-mac", Label: "macOS"},
						{ID: "opt-win", Label: "Windows"},
					},
				},
				{
					ID:     "item-2",
					Prompt: "Enable auto-updates?",
					Options: []protocol.ToolQuestionOptionDTO{
						{ID: "opt-yes", Label: "Yes"},
						{ID: "opt-no", Label: "No"},
					},
				},
			},
		}
		tt := ui.NewTester(func() {
			renderToolQuestionCard(sh, protocol.BotDTO{ID: "bot-fairy", Name: "Fairy"}, q)
		}, 460, 420)
		tt.Frame()
		assertNoLeakedHanInEnglishTexts(t, "D3_Questions", tt.Texts())
		for _, want := range []string{"Skip", "Or reply in chat", "Submit"} {
			if !tt.HasText(want) {
				t.Errorf("D-3: missing %q in Questions card; texts=%v", want, tt.Texts())
			}
		}
	})

	// D-4: Shortcut recorder capsule MinWidth >= 136px, "Not set" / "Press keys…", 0px horizontal jitter
	t.Run("D4_ShortcutRecorderZeroJitter", func(t *testing.T) {
		sig := ui.NewSignal(ui.KeyShortcut{})
		activeRec := ui.NewSignal("")
		tt := ui.NewTester(func() {
			renderShortcutSettingRow(shortcutSettingRowOpts{
				sh:              sh,
				id:              "d4-quickchat",
				title:           "Quick Chat",
				sub:             "Summon floating window",
				sig:             sig,
				defaultShortcut: defaultQuickChatKeyShortcutForPlatform("darwin"),
				defaultAcc:      defaultQuickChatKeyShortcutForPlatform("darwin").Accelerator(),
				platformName:    "darwin",
				activeRecorder:  activeRec,
			})
		}, 560, 120)
		tt.Frame()
		assertNoLeakedHanInEnglishTexts(t, "D4_ShortcutIdle", tt.Texts())
		if !tt.HasText("Not set") {
			t.Fatalf("D-4: expected 'Not set' idle capsule text; texts=%v", tt.Texts())
		}
		idleRect, ok := tt.Find("Quick Chat shortcut")
		if !ok {
			t.Fatalf("D-4: missing shortcut capsule rect")
		}
		if idleRect.W < 136 {
			t.Fatalf("D-4: capsule width %.1f < 136px", idleRect.W)
		}

		// Enter recording state
		activeRec.Set("d4-quickchat")
		tt.Frame()
		assertNoLeakedHanInEnglishTexts(t, "D4_ShortcutRecording", tt.Texts())
		if !tt.HasText("Press keys…") || !tt.HasText("Reset") {
			t.Fatalf("D-4: expected English recording labels; texts=%v", tt.Texts())
		}
		if uiCatalogEn["shortcut.recording_hint"] != "Esc to cancel · Backspace to clear" {
			t.Fatalf("D-4: shortcut.recording_hint = %q, want %q", uiCatalogEn["shortcut.recording_hint"], "Esc to cancel · Backspace to clear")
		}
		recRect, ok := tt.Find("Quick Chat shortcut")
		if !ok {
			t.Fatalf("D-4: missing recording capsule rect")
		}
		if recRect.X != idleRect.X || recRect.W < 136 {
			t.Fatalf("D-4: horizontal jitter detected between idle %+v and recording %+v", idleRect, recRect)
		}
	})

	// D-5: Settings & Admin 208px left nav single-word English labels, single-line height
	t.Run("D5_SettingsAndAdmin208pxRails", func(t *testing.T) {
		sh.ActiveRoute.Set(RouteSettings)
		sh.SettingsTab.Set(SettingsTabGeneral)
		ttS := ui.NewTester(func() { renderSettingsView(sh) }, 1040, 760)
		ttS.Frame()
		for _, lbl := range []string{"General", "Account", "Memory", "Usage", "Permissions"} {
			r, ok := ttS.Find(lbl)
			if !ok {
				t.Fatalf("D-5 Settings rail missing %q", lbl)
			}
			if r.X+r.W > 209 || r.H > 40 {
				t.Errorf("D-5 Settings rail item %q overflow/wrapped: %+v", lbl, r)
			}
		}

		sh.ActiveRoute.Set(RouteAdmin)
		sh.AdminTab.Set(AdminTabModels)
		ttA := ui.NewTester(func() { renderAdminView(sh) }, 1040, 760)
		ttA.Frame()
		for _, lbl := range []string{"Models", "Connections", "Users", "System", "Usage"} {
			r, ok := ttA.Find(lbl)
			if !ok {
				t.Fatalf("D-5 Admin rail missing %q", lbl)
			}
			if r.X+r.W > 209 || r.H > 40 {
				t.Errorf("D-5 Admin rail item %q overflow/wrapped: %+v", lbl, r)
			}
		}
	})

	// D-6: SM 400px modal footer fits cleanly with short English verbs & non-overlapping slots
	t.Run("D6_SM400pxModalFooter", func(t *testing.T) {
		open := ui.NewSignal(true)
		tt := ui.NewTester(func() {
			fairyModal(sh, ModalSpec{
				Open:      open,
				Size:      ModalSizeSM,
				Title:     "Delete Assistant",
				A11yLabel: "Delete Assistant",
				Body: func(_ ui.Element) {
					ui.Text("This action cannot be undone.")
				},
				FooterLeft: func() {
					ghostActionBtn(sh, "Reset", func() {})
				},
				FooterSecondary: func() {
					ghostActionBtn(sh, "Cancel", func() {})
				},
				FooterPrimary: func() {
					dangerSolidBtnDyn(sh, "Delete", func() string { return "Delete" }, false, func() {})
				},
			})
		}, 600, 480)
		tt.Frame()
		assertNoLeakedHanInEnglishTexts(t, "D6_ModalSM", tt.Texts())
		rReset, ok1 := tt.Find("Reset")
		rCancel, ok2 := tt.Find("Cancel")
		rDel, ok3 := tt.Find("Delete")
		if !ok1 || !ok2 || !ok3 {
			t.Fatalf("D-6: missing SM modal footer button rects ok=(%v,%v,%v)", ok1, ok2, ok3)
		}
		if rReset.X+rReset.W > rCancel.X+1 || rCancel.X+rCancel.W > rDel.X+1 {
			t.Fatalf("D-6: SM modal footer buttons overlap: reset=%+v cancel=%+v del=%+v", rReset, rCancel, rDel)
		}
		if (rDel.X+rDel.W)-rReset.X > 400 {
			t.Fatalf("D-6: SM modal footer exceeds 400px width: reset=%+v del=%+v", rReset, rDel)
		}
	})
}
