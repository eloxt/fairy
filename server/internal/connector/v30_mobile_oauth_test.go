package connector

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

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV30_MobileOAuth_ReturnSchemeWhitelistAnd302Callbacks(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = bus.Close()
		_ = cache.Close()
	})

	// Mock OAuth 2.1 authorization/token + Streamable HTTP MCP server.
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "SUPER_SECRET_ACCESS_TOKEN_XYZ",
				"refresh_token": "SUPER_SECRET_REFRESH_TOKEN_XYZ",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"id_token":      fakeJWTWithEmail("mobile@fairy.test"),
			})
		case "/mcp":
			var rpc struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			w.Header().Set("Content-Type", "application/json")
			switch rpc.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}}}})
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"tools": []any{}}})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer idp.Close()

	const allowedUniversalLink = "https://fairy.example.com/mobile/oauth/callback"

	svc := NewService(st, bus, cache, ServiceConfig{
		SecretKey:                   "unit-test-secret-key-32-bytes-ok!",
		PublicBaseURL:               "https://fairy.test.local",
		MobileUniversalLinkCallback: allowedUniversalLink,
		MCPSafetyOverride: &MCPSafetyOverride{
			AllowInsecureHTTP:    true,
			AllowPrivateForTests: true,
			HTTPClient:           idp.Client(),
		},
	})

	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
		JWTSecret:       "unit-test-secret-key-32-bytes-ok!",
		AccessTokenTTL:  time.Hour,
		RefreshTokenTTL: 24 * time.Hour,
	})
	user, _ := seedActiveUserAndBot(t, st, "mobile-oauth@fairy.test")
	sess, _ := st.CreateSession(ctx, store.UserSession{
		UserID:           user.ID,
		RefreshTokenHash: "h-oauth",
		ExpiresAt:        time.Now().UTC().Add(time.Hour),
	})
	jwtTok, _, err := authSvc.Signer().SignAccessTokenWithSession(user.ID, user.Role, user.TokenVersion, sess.ID, time.Hour)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}

	appRow, err := st.CreateOAuthConnectorApp(ctx, store.OAuthConnectorApp{
		Name:                "Linear",
		MCPEndpointURL:      idp.URL + "/mcp",
		AllowPrivateIP:      true,
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "client-123",
		ManualAuthEndpoint:  idp.URL + "/authorize",
		ManualTokenEndpoint: idp.URL + "/token",
		IsEnabled:           true,
	})
	if err != nil {
		t.Fatalf("create oauth app: %v", err)
	}

	mux := http.NewServeMux()
	NewHandler(svc, authSvc).RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	startOAuth := func(body any) (*http.Response, []byte) {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/connectors/oauth/"+appRow.ID+"/start", rdr)
		req.Header.Set("Authorization", "Bearer "+jwtTok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("start oauth: %v", err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp, buf.Bytes()
	}

	// 1. Open Redirect / CRLF / path traversal fuzzing MUST return 400.
	badSchemes := []string{
		"https://evil.example/cb",
		"evil://oauth/callback",
		"fairy://oauth/callback/extra",
		"fairy://oauth/callback?next=https://evil.example",
		"fairy://oauth/callback#frag",
		"fairy://oauth/callback@evil.com",
		"fairy://oauth/callback\r\nX-Injected: yes",
		"fairy://oauth/../callback",
		"javascript:alert(1)",
		allowedUniversalLink + "/evil",
		allowedUniversalLink + "?foo=bar",
	}
	for _, bad := range badSchemes {
		resp, _ := startOAuth(protocol.StartOAuthRequest{
			ClientPlatform: "ios",
			ReturnScheme:   bad,
		})
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("return_scheme %q: got status %d, want 400", bad, resp.StatusCode)
		}
	}

	// 2. Valid mobile return_scheme ("fairy://oauth/callback") -> 302 success with zero secrets in Location.
	resp, raw := startOAuth(protocol.StartOAuthRequest{
		ClientPlatform: "ios",
		ReturnScheme:   "fairy://oauth/callback",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid mobile start: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var startEnv protocol.APIResponse[protocol.StartOAuthResponse]
	if err := json.Unmarshal(raw, &startEnv); err != nil {
		t.Fatalf("unmarshal start resp: %v", err)
	}
	authURL, _ := url.Parse(startEnv.Data.AuthorizeURL)
	state := authURL.Query().Get("state")

	cbResp, err := noRedirectClient.Get(srv.URL + "/v1/oauth/callback?code=auth-code-123&state=" + url.QueryEscape(state))
	if err != nil {
		t.Fatalf("callback get: %v", err)
	}
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusFound {
		t.Fatalf("mobile callback status = %d, want 302", cbResp.StatusCode)
	}
	loc := cbResp.Header.Get("Location")
	if !strings.HasPrefix(loc, "fairy://oauth/callback?") {
		t.Fatalf("unexpected Location: %q", loc)
	}
	if strings.Contains(loc, "SUPER_SECRET") || strings.Contains(loc, "auth-code-123") || strings.Contains(loc, "access_token") {
		t.Fatalf("Location leaked sensitive parameter: %q", loc)
	}
	locURL, _ := url.Parse(loc)
	if locURL.Query().Get("status") != "success" || locURL.Query().Get("app_id") != appRow.ID {
		t.Fatalf("unexpected mobile callback query: %v", locURL.Query())
	}
	if cbResp.Header.Get("Cache-Control") != "no-store" ||
		cbResp.Header.Get("Referrer-Policy") != "no-referrer" ||
		cbResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing required security headers: %+v", cbResp.Header)
	}

	// 3. Valid configured Universal Link + user cancels at provider -> consumes state, 302 with safe fixed error_code=oauth_denied (never echoing error_description).
	resp2, raw2 := startOAuth(protocol.StartOAuthRequest{
		ClientPlatform: "ios",
		ReturnScheme:   allowedUniversalLink,
	})
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("universal link start: status=%d body=%s", resp2.StatusCode, string(raw2))
	}
	var startEnv2 protocol.APIResponse[protocol.StartOAuthResponse]
	_ = json.Unmarshal(raw2, &startEnv2)
	authURL2, _ := url.Parse(startEnv2.Data.AuthorizeURL)
	state2 := authURL2.Query().Get("state")

	cbCancel, err := noRedirectClient.Get(srv.URL + "/v1/oauth/callback?error=access_denied&error_description=UNTRUSTED_XSS_PAYLOAD&state=" + url.QueryEscape(state2))
	if err != nil {
		t.Fatalf("cancel callback get: %v", err)
	}
	cbCancel.Body.Close()
	if cbCancel.StatusCode != http.StatusFound {
		t.Fatalf("mobile cancel callback status = %d, want 302", cbCancel.StatusCode)
	}
	cancelLoc := cbCancel.Header.Get("Location")
	if !strings.HasPrefix(cancelLoc, allowedUniversalLink+"?") {
		t.Fatalf("unexpected cancel Location: %q", cancelLoc)
	}
	if strings.Contains(cancelLoc, "UNTRUSTED_XSS_PAYLOAD") || strings.Contains(cancelLoc, "access_denied") {
		t.Fatalf("cancel Location echoed untrusted provider error: %q", cancelLoc)
	}
	cancelURL, _ := url.Parse(cancelLoc)
	if cancelURL.Query().Get("status") != "error" || cancelURL.Query().Get("error_code") != "oauth_denied" || cancelURL.Query().Get("app_id") != appRow.ID {
		t.Fatalf("unexpected cancel query: %v", cancelURL.Query())
	}

	// Replaying consumed cancel state falls back to static HTML 400 (cannot redirect).
	cbReplay, err := noRedirectClient.Get(srv.URL + "/v1/oauth/callback?error=access_denied&state=" + url.QueryEscape(state2))
	if err != nil {
		t.Fatalf("replay cancel get: %v", err)
	}
	cbReplay.Body.Close()
	if cbReplay.StatusCode != http.StatusBadRequest {
		t.Fatalf("replayed cancel state status = %d, want 400 static HTML", cbReplay.StatusCode)
	}

	// 3b. Missing code with valid mobile state -> consumes state and 302 redirects with fixed error_code=state_invalid.
	respMissing, rawMissing := startOAuth(protocol.StartOAuthRequest{
		ClientPlatform: "ios",
		ReturnScheme:   "fairy://oauth/callback",
	})
	if respMissing.StatusCode != http.StatusOK {
		t.Fatalf("missing-code mobile start: status=%d body=%s", respMissing.StatusCode, string(rawMissing))
	}
	var startEnvMissing protocol.APIResponse[protocol.StartOAuthResponse]
	_ = json.Unmarshal(rawMissing, &startEnvMissing)
	authURLMissing, _ := url.Parse(startEnvMissing.Data.AuthorizeURL)
	stateMissing := authURLMissing.Query().Get("state")

	cbMissing, err := noRedirectClient.Get(srv.URL + "/v1/oauth/callback?state=" + url.QueryEscape(stateMissing))
	if err != nil {
		t.Fatalf("missing-code callback get: %v", err)
	}
	cbMissing.Body.Close()
	if cbMissing.StatusCode != http.StatusFound {
		t.Fatalf("missing-code mobile callback status = %d, want 302", cbMissing.StatusCode)
	}
	missingLoc := cbMissing.Header.Get("Location")
	missingURL, _ := url.Parse(missingLoc)
	if !strings.HasPrefix(missingLoc, "fairy://oauth/callback?") ||
		missingURL.Query().Get("status") != "error" ||
		missingURL.Query().Get("error_code") != "state_invalid" ||
		missingURL.Query().Get("app_id") != appRow.ID {
		t.Fatalf("unexpected missing-code redirect Location: %q", missingLoc)
	}
	// Replay of consumed missing-code state MUST be rejected (400 static HTML).
	cbMissingReplay, err := noRedirectClient.Get(srv.URL + "/v1/oauth/callback?code=late-code&state=" + url.QueryEscape(stateMissing))
	if err != nil {
		t.Fatalf("missing-code replay get: %v", err)
	}
	cbMissingReplay.Body.Close()
	if cbMissingReplay.StatusCode != http.StatusBadRequest {
		t.Fatalf("replayed missing-code state status = %d, want 400 static HTML", cbMissingReplay.StatusCode)
	}

	// 4. Desktop start (empty body) -> preserves existing static HTML 200 callback.
	resp3, raw3 := startOAuth(nil)
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("desktop start: status=%d body=%s", resp3.StatusCode, string(raw3))
	}
	var startEnv3 protocol.APIResponse[protocol.StartOAuthResponse]
	_ = json.Unmarshal(raw3, &startEnv3)
	authURL3, _ := url.Parse(startEnv3.Data.AuthorizeURL)
	state3 := authURL3.Query().Get("state")

	cbDesk, err := noRedirectClient.Get(srv.URL + "/v1/oauth/callback?code=desk-code&state=" + url.QueryEscape(state3))
	if err != nil {
		t.Fatalf("desktop callback get: %v", err)
	}
	cbDesk.Body.Close()
	if cbDesk.StatusCode != http.StatusOK || !strings.Contains(cbDesk.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("desktop callback got status=%d ct=%q, want 200 text/html", cbDesk.StatusCode, cbDesk.Header.Get("Content-Type"))
	}
}
