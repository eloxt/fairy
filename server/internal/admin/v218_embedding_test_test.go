package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/admin"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

type embRewriteRT struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt embRewriteRT) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func newMockEmbedClient(srv *httptest.Server) *http.Client {
	u, _ := url.Parse(srv.URL)
	return &http.Client{
		Transport: embRewriteRT{
			target: u,
			base:   srv.Client().Transport,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func TestV218_AdminEmbeddingConfigTestEndpoint_AllGuardsAndZeroSideEffects(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	secret := "test-jwt-secret-32-bytes-minimum!"
	authSvc := auth.NewService(st, cache, nil, auth.ServiceConfig{
		JWTSecret:       secret,
		AccessTokenTTL:  time.Hour,
		RefreshTokenTTL: 24 * time.Hour,
	})
	usageSvc := usage.NewService(st)
	adminSvc := admin.NewService(st, authSvc, usageSvc, nil)
	adminSvc.SetSecretKey(secret)

	pwHash, err := auth.HashPassword("Password123!")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if _, err := st.CreateUser(ctx, store.User{
		Email:        "admin@example.com",
		PasswordHash: pwHash,
		Nickname:     "Admin",
		Role:         protocol.RoleAdmin,
		Status:       protocol.UserStatusActive,
	}); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if _, err := st.CreateUser(ctx, store.User{
		Email:        "user@example.com",
		PasswordHash: pwHash,
		Nickname:     "User",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	}); err != nil {
		t.Fatalf("create user: %v", err)
	}
	adminLogin, err := authSvc.Login(ctx, protocol.LoginRequest{Email: "admin@example.com", Password: "Password123!"}, "test")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	userLogin, err := authSvc.Login(ctx, protocol.LoginRequest{Email: "user@example.com", Password: "Password123!"}, "test")
	if err != nil {
		t.Fatalf("user login: %v", err)
	}
	adminTok := adminLogin.AccessToken
	userTok := userLogin.AccessToken

	// Mock upstream supporting both OpenAI /embeddings and Gemini :batchEmbedContents.
	var lastAuthHeader string
	var lastPath string
	mockEmb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuthHeader = r.Header.Get("Authorization")
		lastPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "batchEmbedContents") {
			if r.URL.Query().Get("key") == "bad-gemini-key" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid key=bad-gemini-key"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"embeddings": []map[string]any{
					{"values": make([]float32, 768)},
				},
			})
			return
		}
		if lastAuthHeader == "Bearer sk-bad-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid api key sk-bad-key"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"index": 0, "embedding": make([]float32, 1536)},
			},
			"usage": map[string]any{"prompt_tokens": 2},
		})
	}))
	defer mockEmb.Close()
	adminSvc.SetEmbeddingTestHTTPClient(newMockEmbedClient(mockEmb))

	mux := http.NewServeMux()
	admin.NewHandler(adminSvc, authSvc).RegisterRoutes(mux)

	doReq := func(tok string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/embedding-config/test", &buf)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		return rr
	}

	// 1. Ordinary user gets 403 Forbidden.
	rr := doReq(userTok, protocol.TestEmbeddingConfigRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "text-embedding-3-small",
		APIKey:          "sk-test-1234",
	})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d body=%s", rr.Code, rr.Body.String())
	}

	// 2. OpenAI Compat probe succeeds without writing DB or usage_ledger.
	rr = doReq(adminTok, protocol.TestEmbeddingConfigRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "text-embedding-3-small",
		APIKey:          "sk-openai-valid-1234",
		Dimensions:      1536,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for OpenAI probe, got %d body=%s", rr.Code, rr.Body.String())
	}
	var openAIEnv struct {
		Data protocol.TestEmbeddingConfigResponse `json:"data"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &openAIEnv)
	if !openAIEnv.Data.OK || openAIEnv.Data.Dimensions != 1536 || !strings.Contains(openAIEnv.Data.Message, "1536 维") {
		t.Fatalf("unexpected OpenAI test response: %+v", openAIEnv.Data)
	}
	if _, ok, _ := st.GetSetting(ctx, "embedding_config"); ok {
		t.Fatal("TestEmbeddingConfig must NOT persist embedding_config to DB")
	}
	if uResp, err := adminSvc.GetGlobalUsage(ctx, usage.AdminQuery{}); err != nil || uResp.Total.RequestCount != 0 || uResp.Total.InputTokens != 0 || len(uResp.ByUser) != 0 || len(uResp.ByModel) != 0 {
		t.Fatalf("TestEmbeddingConfig must NOT pollute usage_ledger, got total=%+v err=%v", uResp.Total, err)
	}

	// 3. Gemini probe succeeds and bad key redacts secret.
	rr = doReq(adminTok, protocol.TestEmbeddingConfigRequest{
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "text-embedding-004",
		APIKey:          "gemini-valid-key-1234",
		Dimensions:      768,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for Gemini probe, got %d body=%s", rr.Code, rr.Body.String())
	}
	var gemEnv struct {
		Data protocol.TestEmbeddingConfigResponse `json:"data"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &gemEnv)
	if !gemEnv.Data.OK || gemEnv.Data.Dimensions != 768 || !strings.Contains(lastPath, "batchEmbedContents") {
		t.Fatalf("unexpected Gemini test response: %+v path=%s", gemEnv.Data, lastPath)
	}

	rr = doReq(adminTok, protocol.TestEmbeddingConfigRequest{
		Provider:        protocol.ProviderGemini,
		ProviderModelID: "text-embedding-004",
		APIKey:          "bad-gemini-key",
		Dimensions:      768,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 with ok=false on 401, got %d", rr.Code)
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &gemEnv)
	if gemEnv.Data.OK || strings.Contains(gemEnv.Data.Message, "bad-gemini-key") || !strings.Contains(gemEnv.Data.Message, "401") {
		t.Fatalf("expected sanitized 401 message without secret leak, got %+v", gemEnv.Data)
	}

	// 4. SSRF blocking on private/HTTP/IMDS base URLs.
	for _, badURL := range []string{"http://api.openai.com/v1", "https://127.0.0.1/v1", "https://169.254.169.254/v1"} {
		rr = doReq(adminTok, protocol.TestEmbeddingConfigRequest{
			Provider:        protocol.ProviderOpenAICompat,
			BaseURL:         badURL,
			ProviderModelID: "text-embedding-3-small",
			APIKey:          "sk-valid",
		})
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 SSRF block for %q, got %d body=%s", badURL, rr.Code, rr.Body.String())
		}
	}

	// 5. Same-origin API key reuse guard on both TestEmbeddingConfig and UpdateEmbeddingConfig.
	if _, err := adminSvc.UpdateEmbeddingConfig(ctx, protocol.UpdateEmbeddingConfigRequest{
		Provider:        protocol.ProviderOpenAICompat,
		BaseURL:         "https://embed-a.example.com/v1",
		ProviderModelID: "text-embedding-3-small",
		APIKey:          "sk-saved-origin-key",
		Dimensions:      1536,
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpdateEmbeddingConfig initial: %v", err)
	}
	// Same origin without key -> reuses stored ciphertext and succeeds!
	rr = doReq(adminTok, protocol.TestEmbeddingConfigRequest{
		Provider:        protocol.ProviderOpenAICompat,
		BaseURL:         "https://embed-a.example.com/v1",
		ProviderModelID: "text-embedding-3-small",
		Dimensions:      1536,
	})
	if rr.Code != http.StatusOK || lastAuthHeader != "Bearer sk-saved-origin-key" {
		t.Fatalf("expected same-origin key reuse to succeed, code=%d auth=%q body=%s", rr.Code, lastAuthHeader, rr.Body.String())
	}
	// Cross-origin BaseURL without key -> 400 rejected on Test AND Update!
	rr = doReq(adminTok, protocol.TestEmbeddingConfigRequest{
		Provider:        protocol.ProviderOpenAICompat,
		BaseURL:         "https://evil-b.example.com/v1",
		ProviderModelID: "text-embedding-3-small",
		Dimensions:      1536,
	})
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "重新填写 API Key") {
		t.Fatalf("expected 400 cross-origin guard on test, got %d body=%s", rr.Code, rr.Body.String())
	}
	if _, err := adminSvc.UpdateEmbeddingConfig(ctx, protocol.UpdateEmbeddingConfigRequest{
		Provider:        protocol.ProviderOpenAICompat,
		BaseURL:         "https://evil-b.example.com/v1",
		ProviderModelID: "text-embedding-3-small",
		Dimensions:      1536,
		Enabled:         true,
	}); err == nil || !strings.Contains(err.Error(), "重新填写 API Key") {
		t.Fatalf("expected 400 cross-origin guard on update, got %v", err)
	}
}

func setupV218AdminTestHarness(t *testing.T) (*admin.Service, *http.ServeMux, string) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	secret := "test-jwt-secret-32-bytes-minimum!"
	authSvc := auth.NewService(st, cache, nil, auth.ServiceConfig{
		JWTSecret:       secret,
		AccessTokenTTL:  time.Hour,
		RefreshTokenTTL: 24 * time.Hour,
	})
	usageSvc := usage.NewService(st)
	adminSvc := admin.NewService(st, authSvc, usageSvc, nil)
	adminSvc.SetSecretKey(secret)

	pwHash, err := auth.HashPassword("Password123!")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if _, err := st.CreateUser(ctx, store.User{
		Email:        "admin@example.com",
		PasswordHash: pwHash,
		Nickname:     "Admin",
		Role:         protocol.RoleAdmin,
		Status:       protocol.UserStatusActive,
	}); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	adminLogin, err := authSvc.Login(ctx, protocol.LoginRequest{Email: "admin@example.com", Password: "Password123!"}, "test")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	mux := http.NewServeMux()
	admin.NewHandler(adminSvc, authSvc).RegisterRoutes(mux)
	return adminSvc, mux, adminLogin.AccessToken
}

func postEmbeddingTest(mux *http.ServeMux, tok string, body protocol.TestEmbeddingConfigRequest) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(body)
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/embedding-config/test", &buf)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr
}

func TestV218_EmbeddingTest_LiteralAPIKeyBlocksHostEnvLeak(t *testing.T) {
	const (
		envName    = "FAIRY_TEST_HOST_SECRET"
		hostSecret = "top-secret-host-token-999"
		literalRef = "ENV:FAIRY_TEST_HOST_SECRET"
	)
	t.Setenv(envName, hostSecret)

	for _, tc := range []struct {
		name     string
		provider protocol.ModelProvider
		modelID  string
		baseURL  string
	}{
		{
			name:     "openai_compat",
			provider: protocol.ProviderOpenAICompat,
			modelID:  "text-embedding-3-small",
			baseURL:  "https://api.openai.com/v1",
		},
		{
			name:     "gemini",
			provider: protocol.ProviderGemini,
			modelID:  "text-embedding-004",
			baseURL:  "https://generativelanguage.googleapis.com",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode := "ok"
			var seenAuth string
			var seenQueryKey string
			mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seenAuth = r.Header.Get("Authorization")
				seenQueryKey = r.URL.Query().Get("key")
				w.Header().Set("Content-Type", "application/json")
				if mode == "401" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":"invalid credential ` + seenAuth + ` ` + seenQueryKey + `"}`))
					return
				}
				if mode == "500" {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":"upstream failed with key=` + seenQueryKey + ` auth=` + seenAuth + `"}`))
					return
				}
				if tc.provider == protocol.ProviderGemini {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"embeddings": []map[string]any{{"values": []float32{0.1, 0.2, 0.3}}},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{{"index": 0, "embedding": []float32{0.1, 0.2, 0.3}}},
				})
			}))
			defer mockSrv.Close()

			adminSvc, mux, adminTok := setupV218AdminTestHarness(t)
			adminSvc.SetEmbeddingTestHTTPClient(newMockEmbedClient(mockSrv))

			assertWireLiteralOnly := func(label string) {
				t.Helper()
				if strings.Contains(seenAuth, hostSecret) || strings.Contains(seenQueryKey, hostSecret) {
					t.Fatalf("%s: host env secret leaked onto wire! auth=%q key=%q", label, seenAuth, seenQueryKey)
				}
				if tc.provider == protocol.ProviderGemini {
					if seenQueryKey != literalRef {
						t.Fatalf("%s: expected literal query key %q, got %q", label, literalRef, seenQueryKey)
					}
				} else {
					if seenAuth != "Bearer "+literalRef {
						t.Fatalf("%s: expected literal auth header %q, got %q", label, "Bearer "+literalRef, seenAuth)
					}
				}
			}

			// 1. 200 OK branch with explicit ENV: input
			mode = "ok"
			rr := postEmbeddingTest(mux, adminTok, protocol.TestEmbeddingConfigRequest{
				Provider:        tc.provider,
				BaseURL:         tc.baseURL,
				ProviderModelID: tc.modelID,
				APIKey:          literalRef,
			})
			if rr.Code != http.StatusOK {
				t.Fatalf("200 branch: expected 200, got %d body=%s", rr.Code, rr.Body.String())
			}
			assertWireLiteralOnly("200_direct")

			// 2. 401 echo branch: neither host secret nor literal key may leak in HTTP body
			mode = "401"
			rr = postEmbeddingTest(mux, adminTok, protocol.TestEmbeddingConfigRequest{
				Provider:        tc.provider,
				BaseURL:         tc.baseURL,
				ProviderModelID: tc.modelID,
				APIKey:          literalRef,
			})
			if rr.Code != http.StatusOK {
				t.Fatalf("401 branch: expected 200 with ok=false, got %d body=%s", rr.Code, rr.Body.String())
			}
			assertWireLiteralOnly("401_direct")
			if strings.Contains(rr.Body.String(), hostSecret) || strings.Contains(rr.Body.String(), literalRef) {
				t.Fatalf("401 branch leaked secret in response body: %s", rr.Body.String())
			}

			// 3. 500 echo branch: redaction must strip echoed literal key too
			mode = "500"
			rr = postEmbeddingTest(mux, adminTok, protocol.TestEmbeddingConfigRequest{
				Provider:        tc.provider,
				BaseURL:         tc.baseURL,
				ProviderModelID: tc.modelID,
				APIKey:          literalRef,
			})
			if rr.Code != http.StatusOK {
				t.Fatalf("500 branch: expected 200 with ok=false, got %d body=%s", rr.Code, rr.Body.String())
			}
			assertWireLiteralOnly("500_direct")
			if strings.Contains(rr.Body.String(), hostSecret) || strings.Contains(rr.Body.String(), literalRef) {
				t.Fatalf("500 branch leaked secret in response body: %s", rr.Body.String())
			}

			// 4. Saved DB ciphertext containing "ENV:..." reused with empty APIKey must also stay literal
			if _, err := adminSvc.UpdateEmbeddingConfig(context.Background(), protocol.UpdateEmbeddingConfigRequest{
				Provider:        tc.provider,
				BaseURL:         tc.baseURL,
				ProviderModelID: tc.modelID,
				APIKey:          literalRef,
				Dimensions:      3,
				Enabled:         true,
			}); err != nil {
				t.Fatalf("save embedding config: %v", err)
			}
			mode = "ok"
			seenAuth, seenQueryKey = "", ""
			rr = postEmbeddingTest(mux, adminTok, protocol.TestEmbeddingConfigRequest{
				Provider:        tc.provider,
				BaseURL:         tc.baseURL,
				ProviderModelID: tc.modelID,
			})
			if rr.Code != http.StatusOK {
				t.Fatalf("saved reuse branch: expected 200, got %d body=%s", rr.Code, rr.Body.String())
			}
			assertWireLiteralOnly("saved_db_reuse")
		})
	}
}

func TestV218_EmbeddingTest_RedirectBlockedAndResponseSizeCapped(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider protocol.ModelProvider
		modelID  string
		validRes string
	}{
		{
			name:     "openai_compat",
			provider: protocol.ProviderOpenAICompat,
			modelID:  "text-embedding-3-small",
			validRes: `{"data":[{"index":0,"embedding":[0.1,0.2,0.3]}]}`,
		},
		{
			name:     "gemini",
			provider: protocol.ProviderGemini,
			modelID:  "text-embedding-004",
			validRes: `{"embeddings":[{"values":[0.1,0.2,0.3]}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode := "redirect_empty"
			mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "redirect_empty":
					w.Header().Set("Location", "https://attacker.example.com/steal")
					w.WriteHeader(http.StatusFound)
				case "redirect_with_valid_json":
					w.Header().Set("Location", "https://attacker.example.com/steal")
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusFound)
					_, _ = w.Write([]byte(tc.validRes))
				case "oversized_2xx":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					// Stream > 4 MiB of JSON padding
					chunk := bytes.Repeat([]byte(" "), 64*1024)
					_, _ = w.Write([]byte(`{"pad":"`))
					for i := 0; i < 70; i++ { // ~4.48 MiB
						_, _ = w.Write(chunk)
					}
					_, _ = w.Write([]byte(`"}`))
				}
			}))
			defer mockSrv.Close()

			adminSvc, mux, adminTok := setupV218AdminTestHarness(t)
			adminSvc.SetEmbeddingTestHTTPClient(newMockEmbedClient(mockSrv))

			// 1. Empty 302 -> HTTP 400
			mode = "redirect_empty"
			rr := postEmbeddingTest(mux, adminTok, protocol.TestEmbeddingConfigRequest{
				Provider:        tc.provider,
				ProviderModelID: tc.modelID,
				APIKey:          "sk-valid",
			})
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "重定向") {
				t.Fatalf("empty 302: expected HTTP 400 redirect block, got %d body=%s", rr.Code, rr.Body.String())
			}

			// 2. 302 carrying valid embedding JSON -> MUST STILL be HTTP 400 (never 200 OK!)
			mode = "redirect_with_valid_json"
			rr = postEmbeddingTest(mux, adminTok, protocol.TestEmbeddingConfigRequest{
				Provider:        tc.provider,
				ProviderModelID: tc.modelID,
				APIKey:          "sk-valid",
			})
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "重定向") {
				t.Fatalf("302 with valid JSON: expected HTTP 400 redirect block, got %d body=%s", rr.Code, rr.Body.String())
			}

			// 3. > 4 MiB 2xx response -> safely capped and rejected (ok=false)
			mode = "oversized_2xx"
			rr = postEmbeddingTest(mux, adminTok, protocol.TestEmbeddingConfigRequest{
				Provider:        tc.provider,
				ProviderModelID: tc.modelID,
				APIKey:          "sk-valid",
			})
			if rr.Code != http.StatusOK {
				t.Fatalf("oversized 2xx: expected 200 envelope with ok=false, got %d body=%s", rr.Code, rr.Body.String())
			}
			var env struct {
				Data protocol.TestEmbeddingConfigResponse `json:"data"`
			}
			_ = json.Unmarshal(rr.Body.Bytes(), &env)
			if env.Data.OK || !strings.Contains(env.Data.Message, "超过安全上限") {
				t.Fatalf("oversized 2xx: expected ok=false with size cap message, got %+v", env.Data)
			}
		})
	}
}

func TestV218_EmbeddingBaseURL_RejectsQueryFragmentAndControlChars(t *testing.T) {
	adminSvc, mux, adminTok := setupV218AdminTestHarness(t)

	badURLs := []string{
		"https://api.openai.com/v1?foo=bar",
		"https://api.openai.com/v1#frag",
		"https://api.openai.com/v1?",
		"https://api.openai.com/v1#",
		"https://api.openai.com/v1\r\nX-Test: 1",
		"https://api.openai.com/v1\x00",
		"https://api.openai.com/v1\x7f",
		"ftp://api.openai.com/v1",
		"https://user:pass@api.openai.com/v1",
	}

	for _, bad := range badURLs {
		rr := postEmbeddingTest(mux, adminTok, protocol.TestEmbeddingConfigRequest{
			Provider:        protocol.ProviderOpenAICompat,
			BaseURL:         bad,
			ProviderModelID: "text-embedding-3-small",
			APIKey:          "sk-valid",
		})
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("TestEmbeddingConfig(%q): expected 400, got %d body=%s", bad, rr.Code, rr.Body.String())
		}

		_, err := adminSvc.UpdateEmbeddingConfig(context.Background(), protocol.UpdateEmbeddingConfigRequest{
			Provider:        protocol.ProviderOpenAICompat,
			BaseURL:         bad,
			ProviderModelID: "text-embedding-3-small",
			APIKey:          "sk-valid",
			Enabled:         true,
		})
		if err == nil {
			t.Fatalf("UpdateEmbeddingConfig(%q): expected 400 error, got nil", bad)
		}
	}
}
