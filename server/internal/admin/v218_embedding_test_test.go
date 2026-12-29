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
