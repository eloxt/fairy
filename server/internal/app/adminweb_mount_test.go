package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/store"
)

const expectedAdminCSP = "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; object-src 'none'"

func assertAdminSecurityHeaders(t *testing.T, label string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("%s: X-Frame-Options = %q, want DENY", label, got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("%s: X-Content-Type-Options = %q, want nosniff", label, got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("%s: Referrer-Policy = %q, want no-referrer", label, got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != expectedAdminCSP {
		t.Fatalf("%s: Content-Security-Policy = %q, want %q", label, got, expectedAdminCSP)
	}
}

func TestApp_AdminWebRoutesMountedWithoutInterceptingAPIOrHealthz(t *testing.T) {
	cfg := config.Config{
		Mode:        "dev",
		JWTSecret:   "test-jwt-secret-key-at-least-32-bytes",
		AllowOrigin: "https://admin.fairy.test",
	}
	a, err := New(cfg, store.NewMemoryStore(), nil, nil)
	if err != nil {
		t.Fatalf("New app: %v", err)
	}

	// GET /admin -> 302 /admin/
	recRedirect := httptest.NewRecorder()
	a.Handler().ServeHTTP(recRedirect, httptest.NewRequest(http.MethodGet, "/admin", nil))
	if recRedirect.Code != http.StatusFound || recRedirect.Header().Get("Location") != "/admin/" {
		t.Fatalf("GET /admin = %d location=%q, want 302 /admin/", recRedirect.Code, recRedirect.Header().Get("Location"))
	}
	assertAdminSecurityHeaders(t, "GET /admin", recRedirect)

	// GET /admin/ -> 200 (built) or 503 (bare test without dist/index.html), never 404.
	recRoot := httptest.NewRecorder()
	a.Handler().ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/admin/", nil))
	if recRoot.Code != http.StatusOK && recRoot.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /admin/ = %d, want 200 or 503", recRoot.Code)
	}
	assertAdminSecurityHeaders(t, "GET /admin/", recRoot)

	// P1-2: Non-GET/HEAD methods on /admin and /admin/* return 405 with all 4 security headers through full app.Handler().
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/admin"},
		{http.MethodPost, "/admin/"},
		{http.MethodPut, "/admin/models"},
		{http.MethodDelete, "/admin/"},
	} {
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s = %d, want 405", tc.method, tc.path, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
			t.Fatalf("%s %s Allow = %q, want GET, HEAD", tc.method, tc.path, allow)
		}
		assertAdminSecurityHeaders(t, tc.method+" "+tc.path, rec)
	}

	// P1-2: OPTIONS /admin/ preflight returns 204 with all 4 security headers.
	optReq := httptest.NewRequest(http.MethodOptions, "/admin/", nil)
	optReq.Header.Set("Origin", "https://admin.fairy.test")
	recOpt := httptest.NewRecorder()
	a.Handler().ServeHTTP(recOpt, optReq)
	if recOpt.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /admin/ = %d, want 204", recOpt.Code)
	}
	assertAdminSecurityHeaders(t, "OPTIONS /admin/", recOpt)

	// P1-1 / P1-2: Path traversal, leading double-slash, and absolute-form suspicious requests
	// return 404 + no-store + all 4 security headers (never 301/307).
	for _, tc := range []struct {
		method     string
		path       string
		requestURI string
	}{
		{http.MethodGet, "/admin//evil.com", ""},
		{http.MethodGet, "/admin/../secret", ""},
		{http.MethodGet, "/admin/%2e%2e/secret", ""},
		{http.MethodGet, "/admin/%2E%2E/secret", ""},
		{http.MethodGet, "/admin/foo\\bar", ""},
		{http.MethodGet, "//admin/", ""},
		{http.MethodPost, "//admin/models", ""},
		{http.MethodGet, "/foo/../admin/", ""},
		{http.MethodGet, "//admin/", "http://fairy.eloxt.cn//admin/"},
		{http.MethodGet, "/secret", "https://fairy.eloxt.cn/admin/../secret"},
		{http.MethodGet, "/secret", "https://fairy.eloxt.cn/admin/%2e%2e/secret"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.requestURI != "" {
			req.RequestURI = tc.requestURI
		}
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s (uri=%q) = %d (Location=%q), want 404", tc.method, tc.path, tc.requestURI, rec.Code, rec.Header().Get("Location"))
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s %s (uri=%q) Cache-Control = %q, want no-store", tc.method, tc.path, tc.requestURI, cc)
		}
		assertAdminSecurityHeaders(t, tc.method+" "+tc.path, rec)
	}

	// Valid uppercase-scheme absolute-form /admin/ request succeeds with security headers.
	upperReq := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	upperReq.RequestURI = "HTTPS://fairy.eloxt.cn/admin/"
	recUpper := httptest.NewRecorder()
	a.Handler().ServeHTTP(recUpper, upperReq)
	if recUpper.Code != http.StatusOK && recUpper.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET HTTPS://fairy.eloxt.cn/admin/ = %d, want 200 or 503", recUpper.Code)
	}
	assertAdminSecurityHeaders(t, "GET HTTPS://fairy.eloxt.cn/admin/", recUpper)

	// Pathless absolute-form non-admin request does not trigger /admin security headers or 404.
	pathlessReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	pathlessReq.RequestURI = "http://fairy.eloxt.cn"
	recPathless := httptest.NewRecorder()
	a.Handler().ServeHTTP(recPathless, pathlessReq)
	if recPathless.Code != http.StatusOK {
		t.Fatalf("GET http://fairy.eloxt.cn (/healthz) = %d, want 200", recPathless.Code)
	}
	if got := recPathless.Header().Get("Content-Security-Policy"); got != "" {
		t.Fatalf("pathless non-admin request unexpectedly received CSP %q", got)
	}

	// Non-admin prefix /admin-something must NOT be intercepted by ProtectAdminPrefix.
	recOther := httptest.NewRecorder()
	a.Handler().ServeHTTP(recOther, httptest.NewRequest(http.MethodGet, "/admin-something", nil))
	if recOther.Code != http.StatusNotFound {
		t.Fatalf("GET /admin-something = %d, want 404", recOther.Code)
	}
	if got := recOther.Header().Get("Content-Security-Policy"); got != "" {
		t.Fatalf("GET /admin-something unexpectedly received CSP %q", got)
	}

	// GET /healthz unaffected.
	recHealth := httptest.NewRecorder()
	a.Handler().ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recHealth.Code != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", recHealth.Code)
	}

	// GET /v1/auth/me unaffected (401, not SPA fallback).
	recAPI := httptest.NewRecorder()
	a.Handler().ServeHTTP(recAPI, httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil))
	if recAPI.Code != http.StatusUnauthorized {
		t.Fatalf("GET /v1/auth/me = %d, want 401", recAPI.Code)
	}
}
