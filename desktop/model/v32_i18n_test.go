package model

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestMain(m *testing.M) {
	// Pin default OS locale to zh-CN during unit tests so pre-V3.2 tests that do not
	// explicitly set a UI language remain deterministic regardless of host OS locale.
	// V3.2 i18n tests explicitly override and restore OS locale via SetOSLocaleOverride.
	SetOSLocaleOverride("zh-CN")
	SetActiveLang(LangZhHans)
	code := m.Run()
	SetOSLocaleOverride("")
	os.Exit(code)
}

func TestV32_ResolveUILanguage(t *testing.T) {
	cases := []struct {
		name     string
		pref     string
		osLocale string
		wantLang string
		wantHdr  string
	}{
		{"explicit_zh", UILanguageZhCN, "en-US", LangZhHans, "zh-CN"},
		{"explicit_zh_hans", "zh-Hans", "en-US", LangZhHans, "zh-CN"},
		{"explicit_en", UILanguageEn, "zh-CN", LangEn, "en"},
		{"explicit_en_us", "en-US", "zh-CN", LangEn, "en"},
		{"system_zh_cn", UILanguageSystem, "zh-CN", LangZhHans, "zh-CN"},
		{"system_zh_hans_sg", UILanguageSystem, "zh-Hans-SG", LangZhHans, "zh-CN"},
		{"system_zh_tw", UILanguageSystem, "zh-Hant-TW", LangZhHans, "zh-CN"},
		{"system_zh_underscore", UILanguageSystem, "zh_CN.UTF-8", LangZhHans, "zh-CN"},
		{"system_en_us", UILanguageSystem, "en-US", LangEn, "en"},
		{"system_ja_jp", UILanguageSystem, "ja-JP", LangEn, "en"},
		{"system_fr_fr", UILanguageSystem, "fr-FR", LangEn, "en"},
		{"system_empty_fallback_en", UILanguageSystem, "", LangEn, "en"},
		{"unknown_pref_uses_os_zh", "klingon", "zh-CN", LangZhHans, "zh-CN"},
		{"unknown_pref_uses_os_en", "klingon", "de-DE", LangEn, "en"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveUILanguage(tc.pref, tc.osLocale)
			if got != tc.wantLang {
				t.Fatalf("ResolveUILanguage(%q, %q) = %q, want %q", tc.pref, tc.osLocale, got, tc.wantLang)
			}
			if hdr := AcceptLanguageHeader(got); hdr != tc.wantHdr {
				t.Fatalf("AcceptLanguageHeader(%q) = %q, want %q", got, hdr, tc.wantHdr)
			}
		})
	}
}

func TestV32_LocalPrefsUILanguagePersistence(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "fairy.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	// Default should be "system".
	prefs, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs: %v", err)
	}
	if prefs.UILanguage != UILanguageSystem {
		t.Fatalf("default UILanguage = %q, want %q", prefs.UILanguage, UILanguageSystem)
	}

	// Save "en" and reload.
	prefs.UILanguage = UILanguageEn
	if err := st.SavePrefs(prefs); err != nil {
		t.Fatalf("SavePrefs(en): %v", err)
	}
	if got, _ := st.LoadPrefs(); got.UILanguage != UILanguageEn {
		t.Fatalf("reloaded UILanguage = %q, want %q", got.UILanguage, UILanguageEn)
	}

	// Save "zh-CN" and reload.
	prefs.UILanguage = UILanguageZhCN
	if err := st.SavePrefs(prefs); err != nil {
		t.Fatalf("SavePrefs(zh-CN): %v", err)
	}
	if got, _ := st.LoadPrefs(); got.UILanguage != UILanguageZhCN {
		t.Fatalf("reloaded UILanguage = %q, want %q", got.UILanguage, UILanguageZhCN)
	}

	// Invalid value normalizes to "system".
	prefs.UILanguage = "invalid-lang"
	if err := st.SavePrefs(prefs); err != nil {
		t.Fatalf("SavePrefs(invalid): %v", err)
	}
	if got, _ := st.LoadPrefs(); got.UILanguage != UILanguageSystem {
		t.Fatalf("reloaded normalized UILanguage = %q, want %q", got.UILanguage, UILanguageSystem)
	}
}

func TestV32_AcceptLanguageDynamicHeaderInjection(t *testing.T) {
	prevOverride := OSLocaleOverride()
	t.Cleanup(func() {
		SetOSLocaleOverride(prevOverride)
		SetActiveLang(LangZhHans)
	})
	SetOSLocaleOverride("zh-CN")

	var mu sync.Mutex
	var gotHeaders []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotHeaders = append(gotHeaders, r.Header.Get("Accept-Language"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"bots":[]}`))
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	sec := NewMemorySecretStore()
	app := NewAppState(st, NewClient(srv.URL, "dev-test", sec, srv.Client()), sec)
	var notified []string
	app.OnLocaleChanged = func(lang string) {
		notified = append(notified, lang)
	}

	// Initial state: system + zh-CN OS => zh-Hans => Accept-Language: zh-CN
	if app.ResolvedLang.Peek() != LangZhHans {
		t.Fatalf("initial ResolvedLang = %q, want %q", app.ResolvedLang.Peek(), LangZhHans)
	}
	_, _ = app.Client.ListBots(context.Background(), "")

	// Switch to English -> immediately sends Accept-Language: en
	if err := app.SetUILanguage(UILanguageEn); err != nil {
		t.Fatalf("SetUILanguage(en): %v", err)
	}
	if app.ResolvedLang.Peek() != LangEn {
		t.Fatalf("ResolvedLang after switch = %q, want %q", app.ResolvedLang.Peek(), LangEn)
	}
	_, _ = app.Client.ListBots(context.Background(), "")

	// Switch back to system with en-US OS -> stays en; then OS changes to zh-CN -> switches to zh-Hans
	SetOSLocaleOverride("en-US")
	if err := app.SetUILanguage(UILanguageSystem); err != nil {
		t.Fatalf("SetUILanguage(system): %v", err)
	}
	if app.ResolvedLang.Peek() != LangEn {
		t.Fatalf("ResolvedLang under system+en-US = %q, want %q", app.ResolvedLang.Peek(), LangEn)
	}
	app.SyncSystemLocale("zh-CN")
	if app.ResolvedLang.Peek() != LangZhHans {
		t.Fatalf("ResolvedLang after SyncSystemLocale(zh-CN) = %q, want %q", app.ResolvedLang.Peek(), LangZhHans)
	}
	_, _ = app.Client.ListBots(context.Background(), "")

	mu.Lock()
	headers := append([]string(nil), gotHeaders...)
	mu.Unlock()
	if len(headers) != 3 {
		t.Fatalf("expected 3 HTTP requests, got %d (%v)", len(headers), headers)
	}
	if headers[0] != "zh-CN" || headers[1] != "en" || headers[2] != "zh-CN" {
		t.Fatalf("Accept-Language sequence = %v, want [zh-CN en zh-CN]", headers)
	}
	if len(notified) < 2 || notified[0] != LangEn || notified[len(notified)-1] != LangZhHans {
		t.Fatalf("OnLocaleChanged sequence = %v, want [en ... zh-Hans]", notified)
	}
}

func TestV32_AllProtocolErrorCodesLocalized(t *testing.T) {
	hanRe := regexp.MustCompile(`[\x{4e00}-\x{9fff}]`)
	codes := AllProtocolErrorCodes
	if len(codes) != 20 {
		t.Fatalf("expected 20 protocol error codes, got %d", len(codes))
	}
	for _, code := range codes {
		zhMsg := LocalizeAPIError(LangZhHans, code, 400, "服务端默认中文兜底")
		enMsg := LocalizeAPIError(LangEn, code, 400, "服务端默认中文兜底")
		if strings.TrimSpace(zhMsg) == "" {
			t.Errorf("empty zh message for ErrorCode %q", code)
		}
		if strings.TrimSpace(enMsg) == "" {
			t.Errorf("empty en message for ErrorCode %q", code)
		}
		if hanRe.MatchString(enMsg) {
			t.Errorf("English message for ErrorCode %q contains Han characters: %q", code, enMsg)
		}
	}

	// Unknown error code with Chinese server fallback must NOT leak Chinese in English mode.
	enFallback := LocalizeAPIError(LangEn, protocol.ErrorCode("UNKNOWN_FUTURE_CODE"), http.StatusBadGateway, "服务器内部中文错误")
	if hanRe.MatchString(enFallback) {
		t.Fatalf("English fallback leaked Chinese server message: %q", enFallback)
	}
	// FormatMemoryActionErrorLang in English mode must not contain Chinese.
	memErr := FormatMemoryActionErrorLang(LangEn, &APIError{
		StatusCode: http.StatusConflict,
		Code:       protocol.ErrConflict,
		Message:    "记忆已被修改",
	})
	if hanRe.MatchString(memErr) {
		t.Fatalf("FormatMemoryActionErrorLang(en) leaked Han: %q", memErr)
	}
	if got := LocalizeError(LangEn, errors.New("connection refused")); got == "" || hanRe.MatchString(got) {
		t.Fatalf("LocalizeError(en, network err) = %q", got)
	}
}

func TestV32_ModelCatalogParityAndNoHanInEnglish(t *testing.T) {
	zh := ModelCatalogZh()
	en := ModelCatalogEn()
	hanRe := regexp.MustCompile(`[\x{4e00}-\x{9fff}]`)
	verbRe := regexp.MustCompile(`%(?:\[\d+\])?[-+# 0]*(?:\*|\d+)?(?:\.(?:\*|\d+))?[vTtbcdoqxXUeEfFgGsp%]`)

	extractVerbs := func(s string) []string {
		all := verbRe.FindAllString(s, -1)
		var out []string
		for _, m := range all {
			if m == "%%" {
				continue
			}
			out = append(out, m)
		}
		return out
	}

	for k, v := range zh {
		if strings.TrimSpace(v) == "" {
			t.Errorf("modelCatalogZh[%q] is empty", k)
		}
		ev, ok := en[k]
		if !ok {
			t.Errorf("key %q missing in modelCatalogEn", k)
			continue
		}
		if strings.TrimSpace(ev) == "" {
			t.Errorf("modelCatalogEn[%q] is empty", k)
		}
		if hanRe.MatchString(ev) {
			t.Errorf("modelCatalogEn[%q] contains Han characters: %q", k, ev)
		}
		zv := extractVerbs(v)
		env := extractVerbs(ev)
		if strings.Join(zv, ",") != strings.Join(env, ",") {
			t.Errorf("placeholder mismatch for key %q: zh=%v en=%v", k, zv, env)
		}
	}
	for k := range en {
		if _, ok := zh[k]; !ok {
			t.Errorf("key %q exists in modelCatalogEn but missing in modelCatalogZh", k)
		}
	}
}

func TestV32_R2_P0_1_MyGoLocaleOverrideAndAlwaysNotifies(t *testing.T) {
	prev := OSLocaleOverride()
	t.Cleanup(func() {
		SetOSLocaleOverride(prev)
		SetActiveLang(LangZhHans)
	})
	SetOSLocaleOverride("zh-CN")

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p01.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	sec := NewMemorySecretStore()
	app := NewAppState(st, NewClient("http://127.0.0.1:0", "dev-p01", sec, nil), sec)
	if got := app.MyGoLocaleOverride(); got != "" {
		t.Fatalf("initial MyGoLocaleOverride() = %q, want empty string for system", got)
	}

	var calls []string
	app.OnLocaleChanged = func(_ string) {
		calls = append(calls, app.MyGoLocaleOverride())
	}
	if err := app.SetUILanguage(UILanguageZhCN); err != nil {
		t.Fatalf("SetUILanguage(zh-CN): %v", err)
	}
	// Switching back to "system" while OS is still zh-CN keeps resolvedLang == "zh-Hans",
	// yet MUST still fire OnLocaleChanged so MyGo receives SetLocale("").
	if err := app.SetUILanguage(UILanguageSystem); err != nil {
		t.Fatalf("SetUILanguage(system): %v", err)
	}
	if len(calls) != 2 || calls[0] != LangZhHans || calls[1] != "" {
		t.Fatalf("OnLocaleChanged override sequence = %v, want [zh-Hans '']", calls)
	}
}

func TestV32_R2_P0_2_ConcurrentLangSwitchNoRace(t *testing.T) {
	prev := OSLocaleOverride()
	t.Cleanup(func() {
		SetOSLocaleOverride(prev)
		SetActiveLang(LangZhHans)
	})
	SetOSLocaleOverride("zh-CN")

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p02.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	sec := NewMemorySecretStore()
	app := NewAppState(st, NewClient("http://127.0.0.1:0", "dev-p02", sec, nil), sec)

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				if (i+id)%2 == 0 {
					_ = app.SetUILanguage(UILanguageEn)
				} else {
					_ = app.SetUILanguage(UILanguageZhCN)
				}
				_ = AcceptLanguageHeader(ActiveLang())
				_ = app.MyGoLocaleOverride()
			}
		}(g)
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 120; i++ {
				lang := ActiveLang()
				_ = LocalizeAPIError(lang, protocol.ErrInternal, 500, "db error")
				_ = FormatAttachmentSize(1024 * 256)
				_ = TCount(i%2, "conn.cap_connected_count_one", "conn.cap_connected_count", i%2)
			}
		}()
	}
	wg.Wait()
}

func TestV32_R2_P1_6_ErrInternalNeverLeaksRawDetail(t *testing.T) {
	rawDBErr := "pq: deadlock detected on relation messages"
	zh := LocalizeAPIError(LangZhHans, protocol.ErrInternal, http.StatusInternalServerError, rawDBErr)
	en := LocalizeAPIError(LangEn, protocol.ErrInternal, http.StatusInternalServerError, rawDBErr)

	if strings.Contains(zh, "pq:") || strings.Contains(zh, "deadlock") {
		t.Fatalf("LocalizeAPIError(zh, ERR_INTERNAL) leaked raw detail: %q", zh)
	}
	if strings.Contains(en, "pq:") || strings.Contains(en, "deadlock") {
		t.Fatalf("LocalizeAPIError(en, ERR_INTERNAL) leaked raw detail: %q", en)
	}
	if zh != TrLang(LangZhHans, "err.code.ERR_INTERNAL") {
		t.Fatalf("zh ERR_INTERNAL = %q, want %q", zh, TrLang(LangZhHans, "err.code.ERR_INTERNAL"))
	}
	if en != TrLang(LangEn, "err.code.ERR_INTERNAL") {
		t.Fatalf("en ERR_INTERNAL = %q, want %q", en, TrLang(LangEn, "err.code.ERR_INTERNAL"))
	}
}
