package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/store"
)

func TestApp_AdminWebRoutesMountedWithoutInterceptingAPIOrHealthz(t *testing.T) {
	cfg := config.Config{
		Mode:      "dev",
		JWTSecret: "test-jwt-secret-key-at-least-32-bytes",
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
	if recRedirect.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("expected security headers on /admin redirect")
	}

	// GET /admin/ -> 200 (built) or 503 (bare test without dist/index.html), never 404.
	recRoot := httptest.NewRecorder()
	a.Handler().ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/admin/", nil))
	if recRoot.Code != http.StatusOK && recRoot.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /admin/ = %d, want 200 or 503", recRoot.Code)
	}
	if recRoot.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected security headers on /admin/")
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
