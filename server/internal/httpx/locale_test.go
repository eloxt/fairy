package httpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestLocaleContextAndMiddleware(t *testing.T) {
	// Default fallback when nothing is stored in context
	if got := LocaleFromContext(context.Background()); got != protocol.LocaleZhCN {
		t.Fatalf("LocaleFromContext(empty) = %q, want %q", got, protocol.LocaleZhCN)
	}
	if HasLocaleInContext(context.Background()) {
		t.Fatal("HasLocaleInContext(empty) = true, want false")
	}
	if IsEnglish(context.Background()) {
		t.Fatal("IsEnglish(empty) = true, want false")
	}
	if got := LocaleText(context.Background(), "中文", "English"); got != "中文" {
		t.Fatalf("LocaleText(default) = %q, want 中文", got)
	}

	// Explicit English context
	enCtx := WithLocale(context.Background(), "en-US")
	if got := LocaleFromContext(enCtx); got != protocol.LocaleEn {
		t.Fatalf("LocaleFromContext(en-US) = %q, want %q", got, protocol.LocaleEn)
	}
	if !HasLocaleInContext(enCtx) || !IsEnglish(enCtx) {
		t.Fatal("expected HasLocaleInContext and IsEnglish to be true for enCtx")
	}
	if got := LocaleText(enCtx, "中文", "English"); got != "English" {
		t.Fatalf("LocaleText(en) = %q, want English", got)
	}

	// Middleware tests
	cases := []struct {
		name   string
		header string
		want   string
	}{
		{name: "no header falls back to zh-CN", header: "", want: protocol.LocaleZhCN},
		{name: "en-US primary", header: "en-US,en;q=0.9,zh-CN;q=0.8", want: protocol.LocaleEn},
		{name: "zh-Hans primary", header: "zh-Hans-CN,zh;q=0.9,en;q=0.8", want: protocol.LocaleZhCN},
		{name: "q-weighted zh wins over en", header: "en;q=0.4,zh-CN;q=0.9", want: protocol.LocaleZhCN},
		{name: "q=0 en ignored", header: "en;q=0,zh-CN;q=0.5", want: protocol.LocaleZhCN},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured string
			var hasLocale bool
			h := LocaleMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured = LocaleFromContext(r.Context())
				hasLocale = HasLocaleInContext(r.Context())
				w.WriteHeader(http.StatusOK)
			}))
			req := httptest.NewRequest(http.MethodGet, "/v1/test", nil)
			if tc.header != "" {
				req.Header.Set(protocol.HeaderAcceptLanguage, tc.header)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if captured != tc.want {
				t.Fatalf("captured locale = %q, want %q", captured, tc.want)
			}
			if tc.header != "" && !hasLocale {
				t.Fatalf("expected HasLocaleInContext=true when Accept-Language=%q", tc.header)
			}
		})
	}
}

func TestCORS_AllowsAcceptLanguageHeader(t *testing.T) {
	h := CORS("*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodOptions, "/v1/test", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	allowHeaders := rr.Header().Get("Access-Control-Allow-Headers")
	if allowHeaders == "" {
		t.Fatal("missing Access-Control-Allow-Headers")
	}
	if !containsHeaderToken(allowHeaders, "Accept-Language") {
		t.Fatalf("Access-Control-Allow-Headers = %q, want Accept-Language included", allowHeaders)
	}
}

func containsHeaderToken(raw, want string) bool {
	for _, part := range splitComma(raw) {
		if part == want {
			return true
		}
	}
	return false
}

func splitComma(raw string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(raw); i++ {
		if i == len(raw) || raw[i] == ',' {
			s := raw[start:i]
			for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
				s = s[1:]
			}
			for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
				s = s[:len(s)-1]
			}
			if s != "" {
				out = append(out, s)
			}
			start = i + 1
		}
	}
	return out
}
