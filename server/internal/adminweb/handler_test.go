package adminweb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func assertSecurityHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	wantCSP := "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; object-src 'none'"
	if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
		t.Fatalf("Content-Security-Policy = %q, want %q", got, wantCSP)
	}
}

func TestAdminWebHandler_ServingCachingFallbackAndSecurity(t *testing.T) {
	fsys := fstest.MapFS{
		".gitkeep":                {Data: []byte{}},
		".gitignore":              {Data: []byte("*\n!.gitkeep\n")},
		"index.html":              {Data: []byte("<!doctype html><html><body>Fairy Admin</body></html>")},
		"assets/app-123456.js":    {Data: []byte("console.log('ok');")},
		"assets/style-123456.css": {Data: []byte("body{margin:0}")},
		"robots.txt":              {Data: []byte("User-agent: *\nDisallow: /admin/\n")},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("GET /v1/auth/me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/admin", RedirectToAdminRoot)
	mux.Handle("/admin/{path...}", NewHandlerFromFS(fsys))
	handler := ProtectAdminPrefix(mux)

	t.Run("GET /admin redirects 302 to /admin/", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusFound {
			t.Fatalf("status = %d, want 302", rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/admin/" {
			t.Fatalf("Location = %q, want /admin/", loc)
		}
		assertSecurityHeaders(t, rec)
	})

	t.Run("GET /admin/ serves index.html with no-store", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin/", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}
		if !strings.Contains(rec.Body.String(), "Fairy Admin") {
			t.Fatalf("unexpected body: %q", rec.Body.String())
		}
		assertSecurityHeaders(t, rec)
	})

	t.Run("hashed assets get immutable cache control", func(t *testing.T) {
		for _, tc := range []struct {
			path string
			want string
		}{
			{"/admin/assets/app-123456.js", "application/javascript"},
			{"/admin/assets/style-123456.css", "text/css"},
		} {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status = %d, want 200", tc.path, rec.Code)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
				t.Fatalf("%s: Cache-Control = %q", tc.path, cc)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, tc.want) {
				t.Fatalf("%s: Content-Type = %q, want substring %q", tc.path, ct, tc.want)
			}
			assertSecurityHeaders(t, rec)
		}
	})

	t.Run("SPA routes fallback to index.html with no-store", func(t *testing.T) {
		for _, p := range []string{"/admin/sso", "/admin/login", "/admin/models", "/admin/models/", "/admin/users/pending"} {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status = %d, want 200", p, rec.Code)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("%s: Cache-Control = %q, want no-store", p, cc)
			}
			if !strings.Contains(rec.Body.String(), "Fairy Admin") {
				t.Fatalf("%s: expected index.html fallback, got %q", p, rec.Body.String())
			}
			assertSecurityHeaders(t, rec)
		}
	})

	t.Run("missing files with extension return 404 not HTML", func(t *testing.T) {
		for _, p := range []string{"/admin/assets/missing.js", "/admin/missing.css", "/admin/icon.png", "/admin/app.js.map"} {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: status = %d, want 404", p, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "Fairy Admin") {
				t.Fatalf("%s: must not return index.html", p)
			}
			assertSecurityHeaders(t, rec)
		}
	})

	t.Run("dotfiles, double-slash, leading double-slash, and path traversal blocked with 404 through full middleware+mux (no 301/307)", func(t *testing.T) {
		for _, tc := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/admin/.gitkeep"},
			{http.MethodGet, "/admin/.gitignore"},
			{http.MethodGet, "/admin/../secret"},
			{http.MethodGet, "/admin/%2e%2e/secret"},
			{http.MethodGet, "/admin/%2E%2E/secret"},
			{http.MethodGet, "/admin/assets/../../etc/passwd"},
			{http.MethodGet, "/admin/foo\\bar"},
			{http.MethodGet, "/admin//evil.com"},
			{http.MethodGet, "/admin/%00"},
			{http.MethodGet, "/admin/foo%00bar"},
			{http.MethodGet, "//admin/"},
			{http.MethodGet, "//admin"},
			{http.MethodPost, "//admin/models"},
			{http.MethodGet, "/foo/../admin/"},
			{http.MethodGet, "/foo/%2e%2e/admin/"},
		} {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s: status = %d (Location=%q), want 404", tc.method, tc.path, rec.Code, rec.Header().Get("Location"))
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("%s %s: Cache-Control = %q, want no-store", tc.method, tc.path, cc)
			}
			assertSecurityHeaders(t, rec)
		}
	})

	t.Run("RFC 9112 absolute-form RequestURI allows valid /admin paths and blocks suspicious paths", func(t *testing.T) {
		for _, uri := range []string{
			"https://fairy.eloxt.cn/admin/?tab=models",
			"HTTPS://fairy.eloxt.cn/admin/",
		} {
			validReq := httptest.NewRequest(http.MethodGet, "/admin/", nil)
			validReq.RequestURI = uri
			validRec := httptest.NewRecorder()
			handler.ServeHTTP(validRec, validReq)
			if validRec.Code != http.StatusOK {
				t.Fatalf("absolute-form valid %s: status = %d, want 200", uri, validRec.Code)
			}
			assertSecurityHeaders(t, validRec)
		}

		// Pathless absolute-form non-admin URI must not be falsely treated as /admin or blocked.
		rootReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rootReq.RequestURI = "http://fairy.eloxt.cn"
		rootRec := httptest.NewRecorder()
		handler.ServeHTTP(rootRec, rootReq)
		if rootRec.Code != http.StatusOK {
			t.Fatalf("absolute-form pathless non-admin: status = %d, want 200", rootRec.Code)
		}
		if got := rootRec.Header().Get("Content-Security-Policy"); got != "" {
			t.Fatalf("expected no /admin CSP on pathless non-admin request, got %q", got)
		}

		for _, tc := range []struct {
			urlPath    string
			requestURI string
		}{
			{"/admin/evil.com", "https://fairy.eloxt.cn/admin//evil.com"},
			{"/admin/models", "https://fairy.eloxt.cn/admin/models%00.js"},
			{"//admin/", "http://fairy.eloxt.cn//admin/"},
			{"/secret", "https://fairy.eloxt.cn/admin/../secret"},
			{"/secret", "https://fairy.eloxt.cn/admin/%2e%2e/secret"},
			{"/foo/../admin/", "https://fairy.eloxt.cn/foo/../admin/"},
		} {
			badReq := httptest.NewRequest(http.MethodGet, tc.urlPath, nil)
			badReq.RequestURI = tc.requestURI
			badRec := httptest.NewRecorder()
			handler.ServeHTTP(badRec, badReq)
			if badRec.Code != http.StatusNotFound {
				t.Fatalf("absolute-form %s: status = %d (Location=%q), want 404", tc.requestURI, badRec.Code, badRec.Header().Get("Location"))
			}
			if cc := badRec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("absolute-form %s: Cache-Control = %q, want no-store", tc.requestURI, cc)
			}
			assertSecurityHeaders(t, badRec)
		}
	})

	t.Run("non-GET methods on /admin and /admin/* return 405 with all 4 security headers", func(t *testing.T) {
		for _, tc := range []struct {
			method string
			path   string
		}{
			{http.MethodPost, "/admin"},
			{http.MethodPost, "/admin/"},
			{http.MethodPut, "/admin/models"},
			{http.MethodDelete, "/admin/"},
		} {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s: status = %d, want 405", tc.method, tc.path, rec.Code)
			}
			if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
				t.Fatalf("%s %s: Allow = %q, want GET, HEAD", tc.method, tc.path, allow)
			}
			assertSecurityHeaders(t, rec)
		}
	})

	t.Run("/admin-something is not matched by ProtectAdminPrefix", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin-something", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Security-Policy"); got != "" {
			t.Fatalf("expected no /admin CSP on /admin-something, got %q", got)
		}
	})

	t.Run("/healthz and /v1/* are untouched", func(t *testing.T) {
		recHealth := httptest.NewRecorder()
		mux.ServeHTTP(recHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if recHealth.Code != http.StatusOK || !strings.Contains(recHealth.Body.String(), `"ok"`) {
			t.Fatalf("/healthz affected: %d %s", recHealth.Code, recHealth.Body.String())
		}

		recAPI := httptest.NewRecorder()
		mux.ServeHTTP(recAPI, httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil))
		if recAPI.Code != http.StatusUnauthorized {
			t.Fatalf("/v1/auth/me affected: %d", recAPI.Code)
		}
	})
}

func TestAdminWebHandler_BareBuildReturns503(t *testing.T) {
	bareFS := fstest.MapFS{
		".gitkeep": {Data: []byte{}},
	}
	h := NewHandlerFromFS(bareFS)

	for _, p := range []string{"/admin/", "/admin/models"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status = %d, want 503", p, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s: Cache-Control = %q, want no-store", p, cc)
		}
		assertSecurityHeaders(t, rec)
	}
}
