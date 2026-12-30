package main

import (
	"context"
	"encoding/json"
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

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/prompttmpl"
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
// Gate 2: AST Zero Bare Han Literals across ALL 6 subpackages under desktop/
// -----------------------------------------------------------------------------

func TestV32_ASTZeroBareHanLiterals(t *testing.T) {
	// Strict, minimal whitelist of translation catalog files and non-UI NLP heuristics.
	allowedFiles := map[string]bool{
		// Bilingual translation catalogs themselves (pure-data maps only).
		"l10n_catalog.go":             true,
		"model/l10n_catalog.go":       true,
		"clienttools/l10n_catalog.go": true,
		// Chinese LLM no-output / filler detection patterns (protocol/NLP heuristic, never rendered as UI).
		"model/nooutput.go": true,
	}
	allowedLiteralsByFile := map[string]map[string]bool{
		// Non-UI error-text classifier for macOS Screen Recording permission error strings.
		"quickchat_panel.go": {
			"权限": true,
		},
		// Non-UI OS privacy window title / app name matchers (never rendered to users).
		"quickchat/sanitize.go": {
			"钥匙串":   true,
			"密码":    true,
			"无痕":    true,
			"私人浏览":  true,
			"隐私窗口":  true,
			"隐私浏览":  true,
			"私密浏览":  true,
			"钥匙串访问": true,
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

	fset := token.NewFileSet()
	scannedPkgs := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			base := d.Name()
			if base != "." && (strings.HasPrefix(base, ".") || base == "assets" || base == "locales" || base == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel := filepath.ToSlash(filepath.Clean(path))
		pkgDir := filepath.ToSlash(filepath.Dir(rel))
		scannedPkgs[pkgDir] = true
		if allowedFiles[rel] {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			// Skip only the read-only 3D shader source literal in bot_avatar_3d.go
			// (shaders must not be modified; all other string literals in bot_avatar_3d.go are scanned).
			if rel == "bot_avatar_3d.go" {
				if vs, ok := n.(*ast.ValueSpec); ok {
					for _, id := range vs.Names {
						if id.Name == "botAvatar3DKage" {
							return false
						}
					}
				}
			}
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
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(desktop): %v", err)
	}
	for _, wantPkg := range []string{".", "model", "clienttools", "quickchat", "rearview", "buildinfo"} {
		if !scannedPkgs[wantPkg] {
			t.Errorf("expected AST gate to scan desktop subpackage %q, scanned=%v", wantPkg, scannedPkgs)
		}
	}
}

// -----------------------------------------------------------------------------
// Gate 2b: AST Call-Site Key Existence, Format Verb Arity, Zero Dead Keys,
// and Zero FuncDecl in all 3 l10n_catalog.go files
// -----------------------------------------------------------------------------

func TestV32_ASTCallSitesCatalogHygieneAndZeroFuncDecl(t *testing.T) {
	// 1. All 3 l10n_catalog.go files must remain pure-data (zero *ast.FuncDecl).
	fset := token.NewFileSet()
	for _, catFile := range []string{"l10n_catalog.go", "model/l10n_catalog.go", "clienttools/l10n_catalog.go"} {
		f, err := parser.ParseFile(fset, catFile, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", catFile, err)
		}
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				t.Errorf("pure-data catalog %s must not contain FuncDecl %q", catFile, fn.Name.Name)
			}
		}
	}

	uiZh := uiCatalogZhMap()
	modelZh := model.ModelCatalogZh()
	ctZh, _ := clienttools.CatalogKeys()

	verbRe := regexp.MustCompile(`%(?:\[\d+\])?[-+# 0]*(?:\*|\d+)?(?:\.(?:\*|\d+))?([vTtbcdoqxXUeEfFgGsp%])`)
	countVerbs := func(tmpl string) int {
		n := 0
		for _, m := range verbRe.FindAllStringSubmatch(tmpl, -1) {
			if m[1] != "%" {
				n++
			}
		}
		return n
	}

	type callSpec struct {
		keyIdx     int
		keyIdx2    int // >=0 for plural helpers (oneKey, otherKey)
		argsStart  int // >=0 when format args follow
		lookupKind string
	}
	desktopCalls := map[string]callSpec{
		"tr":          {keyIdx: 1, keyIdx2: -1, argsStart: -1, lookupKind: "ui_or_model"},
		"trLive":      {keyIdx: 1, keyIdx2: -1, argsStart: -1, lookupKind: "ui_or_model"},
		"trFn":        {keyIdx: 1, keyIdx2: -1, argsStart: -1, lookupKind: "ui_or_model"},
		"trPeek":      {keyIdx: 1, keyIdx2: -1, argsStart: -1, lookupKind: "ui_or_model"},
		"trLang":      {keyIdx: 1, keyIdx2: -1, argsStart: -1, lookupKind: "ui_or_model"},
		"tUI":         {keyIdx: 0, keyIdx2: -1, argsStart: -1, lookupKind: "ui_or_model"},
		"trf":         {keyIdx: 1, keyIdx2: -1, argsStart: 2, lookupKind: "ui_or_model"},
		"trfLive":     {keyIdx: 1, keyIdx2: -1, argsStart: 2, lookupKind: "ui_or_model"},
		"trfFn":       {keyIdx: 1, keyIdx2: -1, argsStart: 2, lookupKind: "ui_or_model"},
		"trfPeek":     {keyIdx: 1, keyIdx2: -1, argsStart: 2, lookupKind: "ui_or_model"},
		"trfLang":     {keyIdx: 1, keyIdx2: -1, argsStart: 2, lookupKind: "ui_or_model"},
		"tUIf":        {keyIdx: 0, keyIdx2: -1, argsStart: 1, lookupKind: "ui_or_model"},
		"trCount":     {keyIdx: 2, keyIdx2: 3, argsStart: 4, lookupKind: "ui_or_model"},
		"trCountLive": {keyIdx: 2, keyIdx2: 3, argsStart: 4, lookupKind: "ui_or_model"},
		"trCountLang": {keyIdx: 2, keyIdx2: 3, argsStart: 4, lookupKind: "ui_or_model"},
		"tUICount":    {keyIdx: 1, keyIdx2: 2, argsStart: 3, lookupKind: "ui_or_model"},
	}
	modelCalls := map[string]callSpec{
		"T":       {keyIdx: 0, keyIdx2: -1, argsStart: -1, lookupKind: "model"},
		"TrLang":  {keyIdx: 1, keyIdx2: -1, argsStart: -1, lookupKind: "model"},
		"Tf":      {keyIdx: 0, keyIdx2: -1, argsStart: 1, lookupKind: "model"},
		"TrfLang": {keyIdx: 1, keyIdx2: -1, argsStart: 2, lookupKind: "model"},
		"TCount":  {keyIdx: 1, keyIdx2: 2, argsStart: 3, lookupKind: "model"},
	}
	ctCalls := map[string]callSpec{
		"ctT":       {keyIdx: 0, keyIdx2: -1, argsStart: -1, lookupKind: "ct"},
		"ctTf":      {keyIdx: 0, keyIdx2: -1, argsStart: 1, lookupKind: "ct"},
		"ctWrapErr": {keyIdx: 0, keyIdx2: -1, argsStart: 1, lookupKind: "ct"},
		"ctPlural":  {keyIdx: 0, keyIdx2: 1, argsStart: 2, lookupKind: "ct"},
	}

	lookup := func(kind, key string) (string, bool) {
		switch kind {
		case "ui_or_model":
			if v, ok := uiZh[key]; ok {
				return v, true
			}
			v, ok := modelZh[key]
			return v, ok
		case "model":
			v, ok := modelZh[key]
			return v, ok
		case "ct":
			v, ok := ctZh[key]
			return v, ok
		}
		return "", false
	}

	usedUI := map[string]bool{}
	usedModel := map[string]bool{}
	usedCT := map[string]bool{}

	err := filepath.WalkDir(".", func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			base := d.Name()
			if base != "." && (strings.HasPrefix(base, ".") || base == "assets" || base == "locales" || base == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel := filepath.ToSlash(filepath.Clean(path))
		if rel == "l10n_catalog.go" || rel == "model/l10n_catalog.go" || rel == "clienttools/l10n_catalog.go" {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		pkgDir := filepath.ToSlash(filepath.Dir(rel))

		ast.Inspect(f, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if val, err := strconv.Unquote(lit.Value); err == nil {
					if pkgDir == "." {
						usedUI[val] = true
						usedModel[val] = true
					} else if pkgDir == "model" {
						usedModel[val] = true
					} else if pkgDir == "clienttools" {
						usedCT[val] = true
					} else {
						usedModel[val] = true
					}
				}
				return true
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var spec callSpec
			var matched bool
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				if pkgDir == "." {
					spec, matched = desktopCalls[fn.Name]
				} else if pkgDir == "model" {
					spec, matched = modelCalls[fn.Name]
				} else if pkgDir == "clienttools" {
					spec, matched = ctCalls[fn.Name]
				}
			case *ast.SelectorExpr:
				if pkgIdent, ok := fn.X.(*ast.Ident); ok && pkgIdent.Name == "model" {
					spec, matched = modelCalls[fn.Sel.Name]
				}
			}
			if !matched {
				return true
			}
			checkKeyArg := func(argIdx int) {
				if argIdx < 0 || argIdx >= len(call.Args) {
					return
				}
				lit, ok := call.Args[argIdx].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return
				}
				key, err := strconv.Unquote(lit.Value)
				if err != nil {
					return
				}
				pos := fset.Position(call.Pos())
				tmpl, exists := lookup(spec.lookupKind, key)
				if !exists {
					t.Errorf("missing l10n key %q at %s:%d", key, rel, pos.Line)
					return
				}
				if spec.argsStart >= 0 && !call.Ellipsis.IsValid() {
					gotArgs := len(call.Args) - spec.argsStart
					wantVerbs := countVerbs(tmpl)
					if gotArgs != wantVerbs {
						t.Errorf("format verb/arg mismatch for key %q at %s:%d: got %d args, template %q expects %d",
							key, rel, pos.Line, gotArgs, tmpl, wantVerbs)
					}
				}
			}
			checkKeyArg(spec.keyIdx)
			if spec.keyIdx2 >= 0 {
				checkKeyArg(spec.keyIdx2)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir: %v", err)
	}

	// 2. Zero dead keys across all 3 catalogs (allowing only dynamically constructed symbol.* keys).
	for k := range uiZh {
		if strings.HasPrefix(k, "symbol.") {
			continue
		}
		if !usedUI[k] {
			t.Errorf("dead unreferenced key in desktop/l10n_catalog.go: %q", k)
		}
	}
	for k := range modelZh {
		if !usedModel[k] {
			t.Errorf("dead unreferenced key in desktop/model/l10n_catalog.go: %q", k)
		}
	}
	for k := range ctZh {
		if !usedCT[k] {
			t.Errorf("dead unreferenced key in desktop/clienttools/l10n_catalog.go: %q", k)
		}
	}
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

// -----------------------------------------------------------------------------
// Wave 3 R2 Behavioral Verification Gates (P0-1, P1-2, P1-3, P1-4, P1-7, P2-4)
// -----------------------------------------------------------------------------

func TestV32_R2_P0_1_MyGoLocaleOverrideSystemReset(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)

	var applied []string
	sh.App.OnLocaleChanged = func(_ string) {
		applied = append(applied, sh.App.MyGoLocaleOverride())
	}

	// Startup under "system" returns "" so MyGo follows host OS locale.
	if got := sh.App.MyGoLocaleOverride(); got != "" {
		t.Fatalf("startup system override = %q, want empty string", got)
	}

	// Explicit zh-CN -> "zh-Hans"
	if err := sh.App.SetUILanguage(model.UILanguageZhCN); err != nil {
		t.Fatalf("SetUILanguage(zh-CN): %v", err)
	}
	// Switch zh-CN -> system while OS is still zh-CN (prev == resolved == "zh-Hans"):
	// OnLocaleChanged MUST still fire so MyGo SetLocale("") resets override.
	if err := sh.App.SetUILanguage(model.UILanguageSystem); err != nil {
		t.Fatalf("SetUILanguage(system): %v", err)
	}
	// Explicit en -> "en"
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	// Switch en -> system -> ""
	if err := sh.App.SetUILanguage(model.UILanguageSystem); err != nil {
		t.Fatalf("SetUILanguage(system from en): %v", err)
	}

	want := []string{model.LangZhHans, "", model.LangEn, ""}
	if strings.Join(applied, "|") != strings.Join(want, "|") {
		t.Fatalf("MyGo locale override sequence = %v, want %v", applied, want)
	}
}

func TestV32_R2_P1_2_ApprovalsAndReceiptsEnglishZeroHan(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}

	approvals := []protocol.ToolApprovalDTO{
		{
			ID: "ap-fw", ToolName: "file_write", Status: protocol.ToolApprovalPending,
			HumanTitle: "Write app.go",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "Path", Value: "/workspace/app.go"},
				{Label: "Diff", Value: "+package main\n+func main(){}\n"},
			},
		},
		{
			ID: "ap-fe", ToolName: "file_edit", Status: protocol.ToolApprovalPending,
			HumanTitle: "Edit app.go",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "Path", Value: "/workspace/app.go"},
				{Label: "Diff", Value: "-old\n+new\n"},
			},
		},
		{
			ID: "ap-sh", ToolName: "shell_exec", Status: protocol.ToolApprovalPending,
			HumanTitle: "Run command",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "Command", Value: "go test ./..."},
				{Label: "Directory", Value: "/workspace"},
			},
		},
		{
			ID: "ap-cb", ToolName: "clipboard_write", Status: protocol.ToolApprovalPending,
			HumanTitle: "Write clipboard",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "Content", Value: "hello world"},
			},
		},
		{
			ID: "ap-or", ToolName: "open_resource", Status: protocol.ToolApprovalPending,
			HumanTitle: "Open resource",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "Target", Value: "https://example.com"},
			},
		},
	}

	for _, ap := range approvals {
		a := ap
		tt := ui.NewTester(func() {
			renderToolApprovalCard(sh, a, nil)
		}, 520, 420)
		tt.Frame()
		assertNoLeakedHanInEnglishTexts(t, "Approval/"+a.ToolName, tt.Texts())
		assertReactiveClean(t, tt, "Approval/"+a.ToolName)
	}

	receipts := []protocol.ToolApprovalDTO{
		{
			ID: "rc-fw", ToolName: "file_write", Status: protocol.ToolApprovalSucceeded,
			HumanTitle: "Write notes.md",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "Path", Value: "/workspace/notes.md"},
			},
			ResultSummary: "Wrote notes.md",
		},
		{
			ID: "rc-cb", ToolName: "clipboard_write", Status: protocol.ToolApprovalSucceeded,
			HumanTitle: "Write clipboard",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "Content", Value: "hello"},
			},
			ResultSummary: "Copied to clipboard",
		},
		{
			ID: "rc-or", ToolName: "open_resource", Status: protocol.ToolApprovalSucceeded,
			HumanTitle: "Open resource",
			HumanFields: []protocol.ToolApprovalFieldDTO{
				{Label: "Target", Value: "https://example.com"},
			},
			ResultSummary: "Opened https://example.com",
		},
	}
	for _, rc := range receipts {
		r := rc
		tt := ui.NewTester(func() {
			renderToolApprovalCard(sh, r, nil)
		}, 520, 260)
		tt.Frame()
		assertNoLeakedHanInEnglishTexts(t, "Receipt/"+r.ToolName, tt.Texts())
		assertReactiveClean(t, tt, "Receipt/"+r.ToolName)
	}
}

func TestV32_R2_P1_3_HugeMessageModalLiveHotSwitch(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)
	bigText := strings.Repeat("Lorem ipsum dolor sit amet. ", 120)
	sh.HugeMsgModal.ShowKey("huge.full_content_title", bigText)

	tt := ui.NewTester(func() {
		renderHugeMessageModal(sh)
	}, 900, 680)
	tt.Frame()
	if !tt.HasText("完整消息内容") || !tt.HasText("复制全文") {
		t.Fatalf("expected Chinese HugeMessageModal before switch, texts=%v", tt.Texts())
	}

	// Hot-switch to English while modal stays open
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	tt.Frame()
	assertNoLeakedHanInEnglishTexts(t, "HugeMessageModal/En", tt.Texts())
	if !tt.HasText("Full Message Content") || !tt.HasText("Copy All") || !tt.HasText("Close") {
		t.Fatalf("HugeMessageModal did not hot-switch live to English, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt, "HugeMessageModal/LiveHotSwitch")
}

func TestV32_R2_P1_4_HotSwitchPreservesDraftRecorderAndTimeline(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)
	now := time.Now().UTC()
	seedMsgs := []protocol.MessageDTO{
		{ID: "m-1", BotID: "bot-fairy", Seq: 1, Role: protocol.MessageRoleUser, Status: protocol.MessageStatusCompleted, Content: "Hello", CreatedAt: now},
	}
	sh.App.Messages.Set(seedMsgs)
	sh.App.BotState("bot-fairy").Messages.Set(seedMsgs)

	// 1. QuickChat draft survives zh -> en -> zh hot-switch without unmounting TextAreaBase
	qc := NewQuickChatManager(sh)
	qc.BotID.Set("bot-fairy")
	qc.InputText.Set("Draft preserved across switch")

	ttQC := ui.NewTester(func() {
		renderQuickChatPanel(sh, qc)
	}, 640, 360)
	ttQC.Frame()
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	ttQC.Frame()
	if got := qc.InputText.Peek(); got != "Draft preserved across switch" {
		t.Fatalf("QuickChat draft lost after zh->en switch: got %q", got)
	}
	assertNoLeakedHanInEnglishTexts(t, "QuickChat/PreserveDraft", ttQC.Texts())
	assertReactiveClean(t, ttQC, "QuickChat/PreserveDraft")

	// 2. Settings active shortcut recorder survives en -> zh -> en switch
	activeRec := ui.NewSignal("qc-rec")
	recSig := ui.NewSignal(ui.KeyShortcut{})
	ttRec := ui.NewTester(func() {
		renderShortcutSettingRow(shortcutSettingRowOpts{
			sh:              sh,
			id:              "qc-rec",
			titleKey:        "settings.shortcuts.qc_title",
			subKey:          "settings.shortcuts.qc_sub",
			sig:             recSig,
			defaultShortcut: defaultQuickChatKeyShortcutForPlatform("darwin"),
			defaultAcc:      defaultQuickChatKeyShortcutForPlatform("darwin").Accelerator(),
			platformName:    "darwin",
			activeRecorder:  activeRec,
		})
	}, 580, 120)
	ttRec.Frame()
	if !ttRec.HasText("Press keys…") {
		t.Fatalf("expected active English recording state, texts=%v", ttRec.Texts())
	}
	_ = sh.App.SetUILanguage(model.UILanguageZhCN)
	ttRec.Frame()
	if activeRec.Peek() != "qc-rec" || !ttRec.HasText("请按下快捷键…") {
		t.Fatalf("active shortcut recorder did not survive en->zh switch: active=%q texts=%v", activeRec.Peek(), ttRec.Texts())
	}
	_ = sh.App.SetUILanguage(model.UILanguageEn)
	ttRec.Frame()
	if activeRec.Peek() != "qc-rec" || !ttRec.HasText("Press keys…") {
		t.Fatalf("active shortcut recorder did not survive zh->en switch: active=%q texts=%v", activeRec.Peek(), ttRec.Texts())
	}
	assertNoLeakedHanInEnglishTexts(t, "ShortcutRecorder/LiveSwitch", ttRec.Texts())
	assertReactiveClean(t, ttRec, "ShortcutRecorder/LiveSwitch")

	// 3. Main window chat date separator updates live without rebuilding timeline rows
	sh.ActiveRoute.Set(RouteChat)
	ttMain := ui.NewTester(func() {
		renderRootView(sh)
	}, 1280, 800)
	ttMain.Frame()
	if !ttMain.HasText("Today") {
		t.Fatalf("expected English 'Today' date separator, texts=%v", ttMain.Texts())
	}
	_ = sh.App.SetUILanguage(model.UILanguageZhCN)
	ttMain.Frame()
	if !ttMain.HasText("今天") {
		t.Fatalf("expected Chinese '今天' date separator after en->zh hot-switch, texts=%v", ttMain.Texts())
	}
	_ = sh.App.SetUILanguage(model.UILanguageEn)
	ttMain.Frame()
	assertNoLeakedHanInEnglishTexts(t, "MainChat/TimelineLiveSwitch", ttMain.Texts())
	assertReactiveClean(t, ttMain, "MainChat/TimelineLiveSwitch")
}

func TestV32_R2_P1_7_BotAvatar3DShapesAndColorsEnglish(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	if len(bot3DShapePresets) != 14 {
		t.Fatalf("expected 14 3D shape presets, got %d", len(bot3DShapePresets))
	}
	for _, shape := range bot3DShapePresets {
		name := shape.DisplayName()
		if name == "" || containsHanRune(name) {
			t.Errorf("shape %q DisplayName() in English leaked Han or empty: %q", shape.ID, name)
		}
	}
	if len(botColorPresets) != 11 {
		t.Fatalf("expected 11 color presets, got %d", len(botColorPresets))
	}
	for _, col := range botColorPresets {
		name := col.DisplayName()
		if name == "" || containsHanRune(name) {
			t.Errorf("color %q DisplayName() in English leaked Han or empty: %q", col.ID, name)
		}
	}

	selShape := ui.NewSignal("spark")
	selCol := ui.NewSignal("graphite")
	tt := ui.NewTester(func() {
		renderBot3DAppearancePicker(selShape, selCol, false, nil, bot3DPickerSurfaceBg(), nil)
	}, 420, 260)
	tt.Frame()
	assertNoLeakedHanInEnglishTexts(t, "BotAvatar3DPicker/En", tt.Texts())
	if !tt.HasText("Avatar Blob") || !tt.HasText("Color Graphite") {
		t.Fatalf("expected English Avatar/Color A11y labels in 3D picker, texts=%v", tt.Texts())
	}
}

func TestV32_R2_P2_4_TerminologyAndSingularPlural(t *testing.T) {
	if got := uiCatalogZh["role.user"]; got != "普通用户" {
		t.Fatalf("uiCatalogZh[role.user] = %q, want 普通用户", got)
	}
	for _, k := range []string{"admin.users.disable_msg", "admin.users.disable_msg_mail"} {
		v := uiCatalogEn[k]
		if strings.Contains(strings.ToLower(v), "log in") || !strings.Contains(strings.ToLower(v), "sign in") {
			t.Fatalf("uiCatalogEn[%q] should use 'sign in' instead of 'log in': %q", k, v)
		}
	}
	if got := trCountLang(model.LangEn, 1, "admin.usage.call_count_one", "admin.usage.call_count", 1); got != "1 call" {
		t.Fatalf("singular call_count = %q, want '1 call'", got)
	}
	if got := trCountLang(model.LangEn, 2, "admin.usage.call_count_one", "admin.usage.call_count", 2); got != "2 calls" {
		t.Fatalf("plural call_count = %q, want '2 calls'", got)
	}
	if got := trCountLang(model.LangEn, 1, "memory.count_one", "memory.count", 1); got != "1 memory" {
		t.Fatalf("singular memory.count = %q, want '1 memory'", got)
	}
	if got := trCountLang(model.LangEn, 3, "memory.count_one", "memory.count", 3); got != "3 memories" {
		t.Fatalf("plural memory.count = %q, want '3 memories'", got)
	}
}

// -----------------------------------------------------------------------------
// Wave 3 R3 Behavioral Regression Tests (R2-P1-1, R2-P1-2, R2-P2-1, R2-P2-3)
// -----------------------------------------------------------------------------

func TestV32_R3_P1_1_ConnectionsDestructiveAlertsHotSwitch(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)
	sh.App.ConnectionsOverview.Set(&protocol.ConnectionsOverviewResponse{
		OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
			{
				AppID:       "app-linear",
				Name:        "Linear",
				Description: "Issue tracking",
				Status:      protocol.OAuthStatusConnected,
			},
		},
		PersonalMCPServers: []protocol.MCPServerDTO{
			{
				ID:        "mcp-local-git",
				Name:      "LocalGit",
				IsEnabled: true,
				ToolCount: 3,
			},
		},
		TotalPersonalMCPCount: 1,
		PersonalPolicy: protocol.PersonalMCPPolicyDTO{
			AllowPersonalMCP: true,
			MaxPerUser:       5,
		},
	})
	sh.ConnectionsModalOpen.Set(true)

	// 1. Mount renderConnectionsModal in Chinese first.
	tt := ui.NewTester(func() {
		renderConnectionsModal(sh)
	}, 1040, 760)
	tt.Frame()
	if !tt.HasText("连接") || !tt.HasText("断开") || !tt.HasText("删除") {
		t.Fatalf("expected Chinese Connections modal before hot-switch, texts=%v", tt.Texts())
	}

	// 2. Hot-switch to English while modal remains mounted.
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	tt.Frame()
	assertNoLeakedHanInEnglishTexts(t, "ConnectionsModal/En", tt.Texts())

	// 3. Open disconnectOpen alert and verify title, body, cancel, and confirm button are strictly English.
	if err := tt.Click("Disconnect"); err != nil {
		t.Fatalf("click Disconnect: %v (texts=%v)", err, tt.Texts())
	}
	tt.Frame()
	assertNoLeakedHanInEnglishTexts(t, "ConnectionsModal/DisconnectAlertEn", tt.Texts())
	for _, want := range []string{
		trfLang(model.LangEn, "conn.disconnect_title_named", "Linear"),
		trLang(model.LangEn, "conn.disconnect_msg"),
		trLang(model.LangEn, "common.cancel"),
		trLang(model.LangEn, "conn.disconnect_confirm"),
	} {
		if !tt.HasText(want) {
			t.Errorf("disconnect alert missing English text %q; texts=%v", want, tt.Texts())
		}
	}
	if err := tt.Click(trLang(model.LangEn, "common.cancel")); err != nil {
		t.Fatalf("close disconnect alert via Cancel: %v", err)
	}
	tt.Frame()

	// 4. Open deleteMCPOpen alert and verify title, body, cancel, and confirm button are strictly English.
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("click Delete personal MCP: %v (texts=%v)", err, tt.Texts())
	}
	tt.Frame()
	assertNoLeakedHanInEnglishTexts(t, "ConnectionsModal/DeleteMCPAlertEn", tt.Texts())
	for _, want := range []string{
		trfLang(model.LangEn, "conn.delete_custom_title_named", "LocalGit"),
		trLang(model.LangEn, "conn.delete_custom_msg"),
		trLang(model.LangEn, "common.cancel"),
		trLang(model.LangEn, "conn.delete_custom_confirm"),
	} {
		if !tt.HasText(want) {
			t.Errorf("delete MCP alert missing English text %q; texts=%v", want, tt.Texts())
		}
	}
	assertReactiveClean(t, tt, "ConnectionsModal/DestructiveAlertsHotSwitch")
}

func TestV32_R3_P1_2_AdminSystemPromptHotSwitchPreservesDraft(t *testing.T) {
	now := time.Now().UTC()
	sh, _, _ := newV32TestShell(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/admin/system-prompt" && r.Method == http.MethodPut {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"code":    "ERR_CONFLICT",
					"message": "version mismatch",
					"details": map[string]any{"current_version": 4},
				},
			})
			return
		}
		if r.URL.Path == "/v1/admin/system-prompt" && r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(protocol.AdminSystemPromptDTO{
				Template:        prompttmpl.DefaultSystemPromptTemplate,
				DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
				IsDefault:       true,
				Version:         4,
				UpdatedByName:   "Owner",
				UpdatedAt:       &now,
				Placeholders:    prompttmpl.SupportedPlaceholders(),
				Validation:      prompttmpl.ValidateTemplate(prompttmpl.DefaultSystemPromptTemplate),
			})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	sh.App.AdminSystemPrompt.Set(&protocol.AdminSystemPromptDTO{
		Template:        prompttmpl.DefaultSystemPromptTemplate,
		DefaultTemplate: prompttmpl.DefaultSystemPromptTemplate,
		IsDefault:       true,
		Version:         3,
		UpdatedByName:   "Owner",
		UpdatedAt:       &now,
		Placeholders:    prompttmpl.SupportedPlaceholders(),
		Validation:      prompttmpl.ValidateTemplate(prompttmpl.DefaultSystemPromptTemplate),
	})
	sh.ActiveRoute.Set(RouteAdmin)
	sh.AdminTab.Set(AdminTabSystem)

	var uiCtx *ui.Context
	tt := ui.NewTester(func() {
		if uiCtx == nil {
			uiCtx = ui.Current()
			sh.App.SetDispatch(func(fn func()) { uiCtx.Post(fn) })
		}
		renderAdminSystemPromptSection(sh)
	}, 960, 1200)
	tt.Frame()

	// 1. Verify initial Chinese controls, capture editor AccessInfo ID/Placeholder, and enter a draft into persistent promptEditorEl.
	for _, want := range []string{"系统提示词", "预览渲染效果", "立即对活跃会话生效"} {
		if !tt.HasText(want) {
			t.Fatalf("expected Chinese AdminSystemPrompt control %q before switch, texts=%v", want, tt.Texts())
		}
	}
	editorBefore, ok := tt.AccessNamed(trLang(model.LangZhHans, "admin_prompt.editor_a11y"))
	if !ok {
		t.Fatalf("missing Chinese promptEditorEl AccessInfo before switch")
	}
	if editorBefore.Placeholder != trLang(model.LangZhHans, "admin_prompt.editor_ph") {
		t.Fatalf("Chinese promptEditorEl placeholder = %q, want %q", editorBefore.Placeholder, trLang(model.LangZhHans, "admin_prompt.editor_ph"))
	}
	if err := tt.Click(trLang(model.LangZhHans, "admin_prompt.editor_a11y")); err != nil {
		t.Fatalf("focus prompt editor: %v", err)
	}
	const draftMarker = "R3_PRESERVED_DRAFT_TOKEN"
	tt.Type(draftMarker)
	tt.Frame()
	if !tt.HasText("未保存更改") {
		t.Fatalf("expected dirty indicator after typing draft, texts=%v", tt.Texts())
	}

	// Trigger 409 conflict banner so the conflict Load Latest button is also mounted.
	if err := tt.Click(trLang(model.LangZhHans, "admin_prompt.save_btn")); err != nil {
		t.Fatalf("click Save to trigger 409: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText(trLang(model.LangZhHans, "admin_prompt.load_latest_btn")) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !tt.HasText(trLang(model.LangZhHans, "admin_prompt.load_latest_btn")) {
		t.Fatalf("expected Chinese 409 Load Latest button before switch, texts=%v", tt.Texts())
	}

	// 2. Hot-switch to English while staying on AdminTabSystem with draft active.
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	tt.Frame()

	assertNoLeakedHanInEnglishTexts(t, "AdminSystemPrompt/En", tt.Texts())

	// Verify visible controls updated live to English.
	for _, want := range []string{
		trLang(model.LangEn, "admin_prompt.section_title"),
		trLang(model.LangEn, "admin_prompt.preview_btn"),
		trLang(model.LangEn, "admin_prompt.apply_now_label"),
		trLang(model.LangEn, "admin_prompt.load_latest_btn"),
		trLang(model.LangEn, "admin_prompt.unsaved_changes"),
	} {
		if !tt.HasText(want) {
			t.Errorf("AdminSystemPrompt missing hot-switched English control %q; texts=%v", want, tt.Texts())
		}
	}

	// Verify all 5 A11y labels updated live to English.
	for _, a11yWant := range []string{
		trLang(model.LangEn, "admin_prompt.reset_default_btn"),
		trfLang(model.LangEn, "admin_prompt.insert_ph_a11y", "{{timezone}}"),
		trLang(model.LangEn, "admin_prompt.editor_a11y"),
		trLang(model.LangEn, "admin_prompt.apply_now_label"),
		trLang(model.LangEn, "admin_prompt.save_btn"),
	} {
		if _, ok := tt.Find(a11yWant); !ok {
			t.Errorf("AdminSystemPrompt missing hot-switched English A11y label %q", a11yWant)
		}
	}

	// Verify persistent promptEditorEl was NEVER unmounted (same node ID), updated its Placeholder live,
	// and preserved the user's draft 100% intact.
	editorAfter, ok := tt.AccessNamed(trLang(model.LangEn, "admin_prompt.editor_a11y"))
	if !ok {
		t.Fatalf("missing English promptEditorEl AccessInfo after switch")
	}
	if editorAfter.ID != editorBefore.ID {
		t.Fatalf("promptEditorEl was unmounted/recreated on language switch: before ID=%d, after ID=%d", editorBefore.ID, editorAfter.ID)
	}
	if editorAfter.Placeholder != trLang(model.LangEn, "admin_prompt.editor_ph") {
		t.Fatalf("English promptEditorEl placeholder = %q, want %q", editorAfter.Placeholder, trLang(model.LangEn, "admin_prompt.editor_ph"))
	}
	if !strings.Contains(editorAfter.Value, draftMarker) {
		t.Fatalf("promptEditorEl draft %q was lost after language hot-switch; value=%q", draftMarker, editorAfter.Value)
	}
	assertReactiveClean(t, tt, "AdminSystemPrompt/HotSwitchWithDraft")
}

func TestV32_R3_P2_1_LightboxErrorRelocalizesOnHotSwitch(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)
	sh.MainLightbox.open.Set(true)
	sh.MainLightbox.items.Set([]protocol.AttachmentDTO{{ID: "att-1", Filename: "photo.png"}})
	sh.MainLightbox.errMsg.Set(trPeek(sh, "att.err_load_original"))

	tt := ui.NewTester(func() {
		renderLightboxOverlay(sh, sh.MainLightbox)
	}, 960, 680)
	tt.Frame()
	if !tt.HasText(trLang(model.LangZhHans, "att.err_load_original")) {
		t.Fatalf("expected Chinese lightbox load error before switch, texts=%v", tt.Texts())
	}

	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	tt.Frame()
	assertNoLeakedHanInEnglishTexts(t, "Lightbox/LoadErrEn", tt.Texts())
	if !tt.HasText(trLang(model.LangEn, "att.err_load_original")) {
		t.Fatalf("expected English lightbox load error after switch, texts=%v", tt.Texts())
	}

	// Switch error to decode error in English, then hot-switch back to Chinese.
	sh.MainLightbox.errMsg.Set(trPeek(sh, "att.err_decode_image"))
	tt.Frame()
	if !tt.HasText(trLang(model.LangEn, "att.err_decode_image")) {
		t.Fatalf("expected English lightbox decode error, texts=%v", tt.Texts())
	}
	if err := sh.App.SetUILanguage(model.UILanguageZhCN); err != nil {
		t.Fatalf("SetUILanguage(zh-CN): %v", err)
	}
	tt.Frame()
	if !tt.HasText(trLang(model.LangZhHans, "att.err_decode_image")) {
		t.Fatalf("expected Chinese lightbox decode error after en->zh switch, texts=%v", tt.Texts())
	}
	assertReactiveClean(t, tt, "Lightbox/ErrorRelocalize")
}

func TestV32_R3_P2_3_ApprovalFailedAndFriendlyAuthErrorLang(t *testing.T) {
	sh, _, _ := newV32TestShell(t, nil)
	if err := sh.App.SetUILanguage(model.UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}

	failedCards := []protocol.ToolApprovalDTO{
		{
			ID:           "ap-fail-fw",
			ToolName:     "file_write",
			Status:       protocol.ToolApprovalFailed,
			HumanTitle:   "Write file",
			ErrorMessage: "写入文件失败：权限不足",
		},
		{
			ID:           "ap-fail-sh",
			ToolName:     "shell_exec",
			Status:       protocol.ToolApprovalFailed,
			HumanTitle:   "Run command",
			ErrorMessage: "命令执行失败：超时",
		},
		{
			ID:           "ap-fail-cb",
			ToolName:     "clipboard_write",
			Status:       protocol.ToolApprovalFailed,
			HumanTitle:   "Write clipboard",
			ErrorMessage: "剪贴板写入失败",
		},
	}
	for _, ap := range failedCards {
		a := ap
		tt := ui.NewTester(func() {
			renderToolApprovalCard(sh, a, nil)
		}, 520, 260)
		tt.Frame()
		assertNoLeakedHanInEnglishTexts(t, "ApprovalFailed/"+a.ToolName, tt.Texts())
		assertReactiveClean(t, tt, "ApprovalFailed/"+a.ToolName)
	}

	// Explicit lang parameter on friendlyAuthErrorLang must ignore process-global ActiveLang.
	model.SetActiveLang(model.LangZhHans)
	if got := friendlyAuthErrorLang("invalid email or password", model.LangEn); got != trLang(model.LangEn, "auth.err_bad_credentials") {
		t.Fatalf("friendlyAuthErrorLang(en) = %q, want %q", got, trLang(model.LangEn, "auth.err_bad_credentials"))
	}
	if got := friendlyAuthErrorLang("服务处理异常", model.LangEn); got != model.TrLang(model.LangEn, "err.request_failed") {
		t.Fatalf("friendlyAuthErrorLang(han, en) = %q, want %q", got, model.TrLang(model.LangEn, "err.request_failed"))
	}
	if got := localizeAuthErrorMessage(model.LangEn, "invalid credentials"); got != trLang(model.LangEn, "auth.err_bad_credentials") {
		t.Fatalf("localizeAuthErrorMessage(en) = %q, want %q", got, trLang(model.LangEn, "auth.err_bad_credentials"))
	}
	model.SetActiveLang(model.LangEn)
	if got := friendlyAuthErrorLang("invalid email or password", model.LangZhHans); got != trLang(model.LangZhHans, "auth.err_bad_credentials") {
		t.Fatalf("friendlyAuthErrorLang(zh) = %q, want %q", got, trLang(model.LangZhHans, "auth.err_bad_credentials"))
	}
	model.SetActiveLang(model.LangZhHans)
}
