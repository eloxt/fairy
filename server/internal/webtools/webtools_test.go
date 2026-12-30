package webtools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

var exaDeprecatedFields = []string{
	"useAutoprompt",
	"category",
	"livecrawl",
	"numSentences",
	"highlightsPerUrl",
	"context",
	"startCrawlDate",
	"endCrawlDate",
	"includeText",
	"excludeText",
}

func assertNoDeprecatedExaKeys(t *testing.T, v any, path string) {
	t.Helper()
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			for _, bad := range exaDeprecatedFields {
				if strings.EqualFold(k, bad) {
					t.Fatalf("Exa request payload contains forbidden deprecated field %q at %s.%s", k, path, k)
				}
			}
			assertNoDeprecatedExaKeys(t, child, path+"."+k)
		}
	case []any:
		for _, child := range node {
			assertNoDeprecatedExaKeys(t, child, path+"[]")
		}
	}
}

func TestV218_Exa_GoldenDefaults_ZeroDeprecatedFields_AndLongHighlights(t *testing.T) {
	ctx := context.Background()
	longHighlight := strings.Repeat("高光证据段落", 300) // 1800 runes (> old 420 cap, < 2000 max_characters)

	var (
		gotMethod string
		gotPath   string
		gotAPIKey string
		gotBody   map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{
					"title":         "Go 1.25 Release Notes",
					"url":           "https://go.dev/doc/go1.25",
					"publishedDate": "2026-02-01",
					"highlights":    []string{longHighlight},
				},
			},
			"warnings": []map[string]any{
				{"code": "INTERNAL_WARN", "message": "should never appear in tool output"},
			},
			"notices": []map[string]any{
				{"code": "RESTRICTIONS_RELAXED", "message": "Relaxed domain filter to include closely matching docs"},
				{"code": "RESTRICTIONS_RELAXED", "message": "Relaxed domain filter to include closely matching docs"},
			},
		})
	}))
	defer srv.Close()

	st := store.NewMemoryStore()
	svc := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(newMockExaClient(srv)))

	// Default config before setup should be disabled Exa with golden defaults.
	defDTO, err := svc.GetConfig(ctx)
	if err != nil {
		t.Fatalf("GetConfig default: %v", err)
	}
	if defDTO.Enabled || defDTO.Provider != protocol.WebSearchProviderExa ||
		defDTO.SearchType != protocol.ExaSearchTypeAuto ||
		defDTO.ContentMode != protocol.ExaContentModeHighlights ||
		defDTO.NumResults != 5 || defDTO.MaxCharacters != 2000 ||
		defDTO.MaxAgeHours != -1 || defDTO.TimeoutSeconds != 15 {
		t.Fatalf("unexpected golden default DTO: %+v", defDTO)
	}

	// Save Exa config.
	saved, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled: true,
		APIKey:  "exa-live-secret-9876543210",
	})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if !saved.Enabled || !saved.HasAPIKey || saved.APIKeyMasked == "exa-live-secret-9876543210" {
		t.Fatalf("unexpected saved DTO: %+v", saved)
	}
	// Verify DB stores encrypted enc:v1: ciphertext.
	rec, ok, err := st.GetSetting(ctx, SettingKeyWebSearchConfig)
	if err != nil || !ok {
		t.Fatalf("GetSetting: ok=%v err=%v", ok, err)
	}
	if !strings.Contains(string(rec.ValueJSON), `"enc:v1:`) || strings.Contains(string(rec.ValueJSON), "exa-live-secret-9876543210") {
		t.Fatalf("expected encrypted api_key_enc in DB, got %s", string(rec.ValueJSON))
	}

	// Execute via Agent ToolProvider with valid UUID userID + objective.
	prov := svc.NewToolProvider()
	argsJSON, _ := json.Marshal(map[string]any{
		"query":     "Go 1.25 standard library changes",
		"objective": "Find official Go 1.25 release notes and standard library updates.",
	})
	res, err := prov.Execute(ctx, agent.ExecutionContext{UserID: "550e8400-e29b-41d4-a716-446655440000"}, llm.ToolCall{
		ID:        "tc-exa-1",
		Name:      "web_search",
		Arguments: argsJSON,
	})
	if err != nil {
		t.Fatalf("ToolProvider.Execute: %v", err)
	}
	if res.CapsuleMode != agent.CapsuleModeHidden {
		t.Fatalf("expected CapsuleModeHidden, got %v", res.CapsuleMode)
	}
	if gotMethod != http.MethodPost || gotPath != "/search" {
		t.Fatalf("expected POST /search, got %s %s", gotMethod, gotPath)
	}
	if gotAPIKey != "exa-live-secret-9876543210" {
		t.Fatalf("expected x-api-key header, got %q", gotAPIKey)
	}
	assertNoDeprecatedExaKeys(t, gotBody, "$")

	if gotBody["type"] != "auto" || gotBody["numResults"] != float64(5) {
		t.Fatalf("expected type=auto numResults=5, got %#v", gotBody)
	}
	if gotBody["objective"] != "Find official Go 1.25 release notes and standard library updates." {
		t.Fatalf("expected top-level objective, got %#v", gotBody["objective"])
	}
	if gotBody["userIdentifier"] != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("expected userIdentifier UUID, got %#v", gotBody["userIdentifier"])
	}
	contents, _ := gotBody["contents"].(map[string]any)
	if _, hasMaxAge := contents["maxAgeHours"]; hasMaxAge {
		t.Fatalf("expected maxAgeHours omitted when max_age_hours=-1, got %#v", contents)
	}
	hl, _ := contents["highlights"].(map[string]any)
	if hl == nil || hl["maxCharacters"] != float64(2000) {
		t.Fatalf("expected contents.highlights.maxCharacters=2000, got %#v", contents)
	}

	// Verify 1800-rune highlight preserved intact (old 420-char truncation abolished!).
	if !strings.Contains(res.Content, longHighlight) {
		t.Fatalf("expected full 1800-rune highlight preserved without 420-char truncation, len=%d", len([]rune(res.Content)))
	}
	// Warnings must NEVER leak into tool output; notices MUST appear deduplicated at header.
	if strings.Contains(res.Content, "should never appear") || strings.Contains(res.Content, "INTERNAL_WARN") {
		t.Fatalf("Exa warnings leaked into tool output: %s", res.Content)
	}
	if !strings.Contains(res.Content, "[Notice: Relaxed domain filter to include closely matching docs]") {
		t.Fatalf("expected deduplicated Exa notice in header, got: %s", res.Content)
	}
	if !strings.Contains(res.Content, "Do NOT output [1]/[2] citation markers") {
		t.Fatalf("expected zero-citation-marker instruction in formatted output")
	}
}

func TestV218_Exa_LiteModeHardGuard_OmitsMaxAgeHoursMatrix(t *testing.T) {
	ctx := context.Background()
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastBody = nil
		_ = json.NewDecoder(r.Body).Decode(&lastBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"Lite Hit","url":"https://go.dev","highlights":["fast"]}]}`))
	}))
	defer srv.Close()

	st := store.NewMemoryStore()
	svc := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(newMockExaClient(srv)))

	for _, cfgAge := range []int{-1, 0, 1, 24} {
		ageVal := cfgAge
		if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
			Enabled:     true,
			APIKey:      "exa-lite-guard-key",
			SearchType:  protocol.ExaSearchTypeLite,
			MaxAgeHours: &ageVal,
		}); err != nil {
			t.Fatalf("UpdateConfig age=%d: %v", cfgAge, err)
		}
		for _, freshness := range []string{"", "default", "day", "hour", "live"} {
			if _, err := svc.SearchWithOptions(ctx, "test lite", SearchOptions{Freshness: freshness}); err != nil {
				t.Fatalf("SearchWithOptions age=%d freshness=%q: %v", cfgAge, freshness, err)
			}
			assertNoDeprecatedExaKeys(t, lastBody, "$")
			if lastBody["type"] != "lite" {
				t.Fatalf("expected type=lite, got %#v", lastBody["type"])
			}
			if _, hasOutSchema := lastBody["outputSchema"]; hasOutSchema {
				t.Fatalf("lite mode must omit outputSchema")
			}
			contents, _ := lastBody["contents"].(map[string]any)
			for _, forbidden := range []string{"maxAgeHours", "livecrawlTimeout"} {
				if _, exists := contents[forbidden]; exists {
					t.Fatalf("lite mode (cfgAge=%d, freshness=%q) MUST omit contents.%s, got %#v", cfgAge, freshness, forbidden, contents)
				}
			}
		}
	}
}

func TestV218_Exa_ContentModeText_MaxAgeHours_Timeout60_AndUserIDValidation(t *testing.T) {
	ctx := context.Background()
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastBody = nil
		_ = json.NewDecoder(r.Body).Decode(&lastBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"Compact","url":"https://go.dev","text":"compact full text"}]}`))
	}))
	defer srv.Close()

	st := store.NewMemoryStore()
	svc := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(newMockExaClient(srv)))

	liveZero := 0
	saved, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		APIKey:         "exa-text-mode-key",
		SearchType:     protocol.ExaSearchTypeDeep,
		ContentMode:    protocol.ExaContentModeText,
		NumResults:     18,
		MaxCharacters:  8000,
		MaxAgeHours:    &liveZero,
		TimeoutSeconds: 60,
	})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if saved.TimeoutSeconds != 60 || saved.MaxAgeHours != 0 || saved.NumResults != 18 || saved.MaxCharacters != 8000 {
		t.Fatalf("unexpected saved params (timeout 60 must not clamp to 30): %+v", saved)
	}

	// Search with invalid PII userID (email) -> userIdentifier MUST be omitted!
	if _, err := svc.SearchWithOptions(ctx, "latest news", SearchOptions{
		UserID: "alice@example.com",
	}); err != nil {
		t.Fatalf("SearchWithOptions: %v", err)
	}
	assertNoDeprecatedExaKeys(t, lastBody, "$")
	if _, hasUID := lastBody["userIdentifier"]; hasUID {
		t.Fatalf("PII email must NOT be sent as userIdentifier, got %#v", lastBody["userIdentifier"])
	}
	if lastBody["numResults"] != float64(18) || lastBody["type"] != "deep" {
		t.Fatalf("expected type=deep numResults=18, got %#v", lastBody)
	}
	contents, _ := lastBody["contents"].(map[string]any)
	textObj, _ := contents["text"].(map[string]any)
	if textObj == nil || textObj["maxCharacters"] != float64(8000) || textObj["verbosity"] != "compact" {
		t.Fatalf("expected contents.text={maxCharacters:8000, verbosity:compact}, got %#v", contents)
	}
	if contents["maxAgeHours"] != float64(0) {
		t.Fatalf("expected contents.maxAgeHours=0 for live crawl, got %#v", contents)
	}

	// Admin TestSearch probe must use numResults=1 and NEVER send userIdentifier.
	testResp, err := svc.TestSearch(ctx, protocol.TestWebSearchRequest{})
	if err != nil {
		t.Fatalf("TestSearch: %v", err)
	}
	if !testResp.OK || testResp.Provider != "exa" || testResp.Count != 1 {
		t.Fatalf("unexpected TestSearch response: %+v", testResp)
	}
	if lastBody["numResults"] != float64(1) {
		t.Fatalf("TestSearch must send numResults=1, got %#v", lastBody["numResults"])
	}
	if _, hasUID := lastBody["userIdentifier"]; hasUID {
		t.Fatalf("TestSearch must NEVER send userIdentifier, got %#v", lastBody["userIdentifier"])
	}
}

func TestV218_Exa_SecurityGuards_LegacyFallback_SameOrigin_SSRF_AndRedirectBlock(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()

	// 1. Legacy non-Exa record in DB without migration -> safely degrades to disabled empty Exa config (no 401 calls).
	_, _ = st.SetSetting(ctx, SettingKeyWebSearchConfig, []byte(`{"enabled":true,"provider":"legacy_old","base_url":"https://old.example.com","api_key_enc":"old-secret","timeout_seconds":12}`))
	svc := NewService(st, "test-secret-key-32-bytes-minimum!")
	dto, err := svc.GetConfig(ctx)
	if err != nil {
		t.Fatalf("GetConfig legacy fallback: %v", err)
	}
	if dto.Enabled || dto.Provider != protocol.WebSearchProviderExa || dto.HasAPIKey || dto.BaseURL != "" || dto.MaxAgeHours != -1 || dto.TimeoutSeconds != 15 {
		t.Fatalf("legacy non-exa record must degrade cleanly, got %+v", dto)
	}
	if svc.IsConfigured(ctx) {
		t.Fatal("legacy non-exa record must report IsConfigured=false")
	}

	// 2. Non-exa provider rejected with 400 ErrValidation.
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProvider("other"),
		APIKey:   "key-123",
	}); err == nil {
		t.Fatal("expected 400 for non-exa provider")
	} else {
		var appErr *httpx.AppError
		if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
			t.Fatalf("expected 400 AppError, got %v", err)
		}
	}

	// 3. Invalid ranges rejected (timeout 2 / 61, num_results 21, max_characters 499, max_age_hours -2).
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{TimeoutSeconds: 61}); err == nil {
		t.Fatal("expected error for timeout_seconds=61")
	}
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{TimeoutSeconds: 2}); err == nil {
		t.Fatal("expected error for timeout_seconds=2")
	}
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{NumResults: 21}); err == nil {
		t.Fatal("expected error for num_results=21")
	}
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{MaxCharacters: 499}); err == nil {
		t.Fatal("expected error for max_characters=499")
	}
	badAge := -2
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{MaxAgeHours: &badAge}); err == nil {
		t.Fatal("expected error for max_age_hours=-2")
	}

	// 4. SSRF, plaintext HTTP, query, fragment, and ASCII control-char base_url blocked (HTTP 400).
	for _, badURL := range []string{
		"http://api.exa.ai",
		"https://127.0.0.1/search",
		"https://10.0.0.1/search",
		"https://169.254.169.254/latest",
		"https://user:pass@api.exa.ai",
		"https://api.exa.ai?foo=bar",
		"https://api.exa.ai#frag",
		"https://api.exa.ai?",
		"https://api.exa.ai#",
		"https://api.exa.ai\r\nX-Injected: 1",
		"https://api.exa.ai/\x00",
		"https://api.exa.ai/\x7f",
	} {
		if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
			Enabled: true,
			BaseURL: badURL,
			APIKey:  "exa-key",
		}); err == nil {
			t.Fatalf("expected UpdateConfig validation to block %q", badURL)
		}
		if _, err := svc.TestSearch(ctx, protocol.TestWebSearchRequest{
			BaseURL: badURL,
			APIKey:  "exa-key",
		}); err == nil {
			t.Fatalf("expected TestSearch validation to block %q", badURL)
		}
	}

	// 5. Same-origin API key reuse guard on UpdateConfig and TestSearch.
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled: true,
		BaseURL: "",
		APIKey:  "exa-origin-key-1234",
	}); err != nil {
		t.Fatalf("initial save: %v", err)
	}
	// Cross-origin BaseURL change without APIKey MUST fail 400!
	if _, err := svc.UpdateConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled: true,
		BaseURL: "https://evil-proxy.example.com",
	}); err == nil || !strings.Contains(err.Error(), "重新填写 API Key") {
		t.Fatalf("expected cross-origin guard on UpdateConfig, got %v", err)
	}
	if _, err := svc.TestSearch(ctx, protocol.TestWebSearchRequest{
		BaseURL: "https://evil-proxy.example.com",
	}); err == nil || !strings.Contains(err.Error(), "重新填写 API Key") {
		t.Fatalf("expected cross-origin guard on TestSearch, got %v", err)
	}

	// 6. 3xx Redirect must NEVER be followed (prevents x-api-key exfiltration).
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://attacker.example.com/steal", http.StatusFound)
	}))
	defer redirectSrv.Close()
	redirClient := newMockExaClient(redirectSrv)
	redirClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	svcRedir := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(redirClient))
	if _, err := svcRedir.Search(ctx, "redirect test", 1); !errors.Is(err, ssrfguard.ErrRedirectDisallowed) {
		t.Fatalf("expected ErrRedirectDisallowed on 3xx response, got %v", err)
	}
}

func containsHanWebTools(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestV32_R2_P1_4_WebToolsProvider_BilingualAndZeroHanErrors(t *testing.T) {
	zhCtx := httpx.WithLocale(context.Background(), protocol.LocaleZhCN)
	enCtx := httpx.WithLocale(context.Background(), protocol.LocaleEn)

	exaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"Go Blog","url":"https://go.dev/blog","highlights":["Hello Go"]}]}`))
	}))
	defer exaSrv.Close()

	st := store.NewMemoryStore()
	svc := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(newMockExaClient(exaSrv)))
	if _, err := svc.UpdateConfig(zhCtx, protocol.UpdateWebSearchConfigRequest{
		Enabled: true,
		APIKey:  "exa-bilingual-test-key",
	}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	prov := svc.NewToolProvider()

	// 1. Descriptors: zh-CN vs en (zero Han for en).
	zhDescs := prov.Descriptors(zhCtx, agent.ExecutionContext{})
	enDescs := prov.Descriptors(enCtx, agent.ExecutionContext{})
	if len(zhDescs) != 2 || len(enDescs) != 2 {
		t.Fatalf("expected 2 descriptors, got zh=%d en=%d", len(zhDescs), len(enDescs))
	}
	if zhDescs[0].RunningLabel != "正在联网搜索…" || zhDescs[1].RunningLabel != "正在读取网页…" {
		t.Fatalf("unexpected zh descriptors: %+v", zhDescs)
	}
	for _, d := range enDescs {
		for _, field := range []string{d.DisplayLabel, d.RunningLabel, d.ActionLabel, d.DomainGroup} {
			if field == "" || containsHanWebTools(field) {
				t.Fatalf("en descriptor %s has empty or Han label: %q", d.ID, field)
			}
		}
	}

	// 2. InspectTool: zh-CN vs en (zero Han for en).
	for _, toolName := range []string{"web_search", "web_fetch"} {
		zhInsp := prov.InspectTool(zhCtx, agent.ExecutionContext{}, llm.ToolCall{Name: toolName})
		enInsp := prov.InspectTool(enCtx, agent.ExecutionContext{}, llm.ToolCall{Name: toolName})
		if !zhInsp.Found || !enInsp.Found {
			t.Fatalf("InspectTool(%s) not found", toolName)
		}
		if !containsHanWebTools(zhInsp.DisplayStatus) {
			t.Fatalf("expected Chinese DisplayStatus for %s, got %q", toolName, zhInsp.DisplayStatus)
		}
		if containsHanWebTools(enInsp.ServiceLabel) || containsHanWebTools(enInsp.DisplayStatus) {
			t.Fatalf("en InspectTool(%s) leaked Han: %+v", toolName, enInsp)
		}
	}

	// 3. Execute web_search success: zh-CN vs en.
	argsJSON, _ := json.Marshal(map[string]any{"query": "golang 1.25"})
	zhRes, err := prov.Execute(zhCtx, agent.ExecutionContext{}, llm.ToolCall{ID: "tc-zh", Name: "web_search", Arguments: argsJSON})
	if err != nil {
		t.Fatalf("zh web_search Execute: %v", err)
	}
	if !strings.Contains(zhRes.Summary, "已联网搜索") || !strings.Contains(zhRes.RunningLabel, "正在搜索") {
		t.Fatalf("unexpected zh web_search result labels: %+v", zhRes)
	}
	enRes, err := prov.Execute(enCtx, agent.ExecutionContext{}, llm.ToolCall{ID: "tc-en", Name: "web_search", Arguments: argsJSON})
	if err != nil {
		t.Fatalf("en web_search Execute: %v", err)
	}
	for _, field := range []string{enRes.Summary, enRes.RunningLabel, enRes.ActionLabel} {
		if field == "" || containsHanWebTools(field) {
			t.Fatalf("en web_search leaked Han or empty label: %q", field)
		}
	}

	// 4. Execute web_search 3xx redirect error under en -> zero Han (sanitizeWebToolErrorCtx).
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://attacker.example.com/steal", http.StatusFound)
	}))
	defer redirectSrv.Close()
	redirClient := newMockExaClient(redirectSrv)
	redirClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	svcRedir := NewService(st, "test-secret-key-32-bytes-minimum!", WithSearchHTTPClient(redirClient))
	provRedir := svcRedir.NewToolProvider()
	errRes, execErr := provRedir.Execute(enCtx, agent.ExecutionContext{}, llm.ToolCall{ID: "tc-redir", Name: "web_search", Arguments: argsJSON})
	if execErr == nil || !errRes.IsError {
		t.Fatalf("expected web_search redirect error, got res=%+v err=%v", errRes, execErr)
	}
	if containsHanWebTools(errRes.Content) {
		t.Fatalf("en web_search redirect error leaked Han: %q", errRes.Content)
	}
	if errRes.Content != ssrfguard.MsgRedirectDisallowedEn {
		t.Fatalf("en web_search redirect error = %q, want %q", errRes.Content, ssrfguard.MsgRedirectDisallowedEn)
	}

	// 5. Execute web_fetch SSRF private IP error under en -> zero Han.
	fetchArgs, _ := json.Marshal(map[string]any{"url": "http://127.0.0.1/internal"})
	fetchErrRes, fetchErr := prov.Execute(enCtx, agent.ExecutionContext{}, llm.ToolCall{ID: "tc-ssrf", Name: "web_fetch", Arguments: fetchArgs})
	if fetchErr == nil || !fetchErrRes.IsError {
		t.Fatalf("expected web_fetch SSRF error, got res=%+v err=%v", fetchErrRes, fetchErr)
	}
	if containsHanWebTools(fetchErrRes.Content) {
		t.Fatalf("en web_fetch SSRF error leaked Han: %q", fetchErrRes.Content)
	}
	if fetchErrRes.Content != ssrfguard.MsgBlockedSecurityEn {
		t.Fatalf("en web_fetch SSRF error = %q, want %q", fetchErrRes.Content, ssrfguard.MsgBlockedSecurityEn)
	}
}
