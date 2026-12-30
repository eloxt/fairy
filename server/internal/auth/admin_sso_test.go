package auth

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type adminSSOTestEnv struct {
	store   *store.MemoryStore
	cache   *realtime.MemoryStateCache
	bus     *realtime.MemoryBus
	svc     *Service
	handler *Handler
	mux     *http.ServeMux
	owner   store.User
	member  store.User
}

func newAdminSSOTestEnv(t *testing.T, trustProxy bool) *adminSSOTestEnv {
	t.Helper()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, cache, bus, ServiceConfig{
		JWTSecret:            "unit-test-secret-key-at-least-32-bytes",
		AccessTokenTTL:       15 * time.Minute,
		RefreshTokenTTL:      30 * 24 * time.Hour,
		LoginRateLimitMax:    50,
		LoginRateLimitWindow: time.Minute,
		TrustProxy:           trustProxy,
	})
	h := NewHandler(svc)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	pwHash, err := HashPassword("AdminPass123!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	owner, err := st.CreateUser(context.Background(), store.User{
		Email:        "owner@fairy.test",
		PasswordHash: pwHash,
		Nickname:     "Owner",
		Role:         protocol.RoleOwner,
		Status:       protocol.UserStatusActive,
		TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser owner: %v", err)
	}
	member, err := st.CreateUser(context.Background(), store.User{
		Email:        "member@fairy.test",
		PasswordHash: pwHash,
		Nickname:     "Member",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
		TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser member: %v", err)
	}

	return &adminSSOTestEnv{
		store:   st,
		cache:   cache,
		bus:     bus,
		svc:     svc,
		handler: h,
		mux:     mux,
		owner:   owner,
		member:  member,
	}
}

func (e *adminSSOTestEnv) doReqWithOpts(method, path, host, remoteAddr, bearer string, cookies []*http.Cookie, headers map[string]string, body any) *httptest.ResponseRecorder {
	var bodyReader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		bodyReader = bytes.NewReader(raw)
	} else {
		bodyReader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, "http://"+host+path, bodyReader)
	req.Host = host
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	} else {
		req.RemoteAddr = "203.0.113.10:54321"
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *adminSSOTestEnv) doReq(method, path, host, bearer string, cookies []*http.Cookie, body any) *httptest.ResponseRecorder {
	return e.doReqWithOpts(method, path, host, "203.0.113.10:54321", bearer, cookies, nil, body)
}

func findCookie(res *http.Response, name string) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestAdminSSO_ConcurrentExchangeSingleUseAndCookieAttributes(t *testing.T) {
	env := newAdminSSOTestEnv(t, true)

	// Owner logs in from macOS client (native client behavior).
	macLogin, err := env.svc.Login(context.Background(), protocol.LoginRequest{
		Email:    env.owner.Email,
		Password: "AdminPass123!",
		DeviceID: "mac-1",
		Platform: protocol.PlatformMacOS,
	}, "198.51.100.1")
	if err != nil {
		t.Fatalf("mac login: %v", err)
	}

	// 1. Admin handoff returns a 30s single-use code.
	handoffRec := env.doReq(http.MethodPost, "/v1/auth/admin-handoff", "admin.fairy.test", macLogin.AccessToken, nil, nil)
	if handoffRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on admin-handoff, got %d: %s", handoffRec.Code, handoffRec.Body.String())
	}
	var handoffEnv protocol.APIResponse[protocol.AdminHandoffResponse]
	if err := json.Unmarshal(handoffRec.Body.Bytes(), &handoffEnv); err != nil {
		t.Fatalf("unmarshal handoff: %v", err)
	}
	if handoffEnv.Data.Code == "" || handoffEnv.Data.ExpiresIn != 30 {
		t.Fatalf("unexpected handoff payload: %+v", handoffEnv.Data)
	}

	// 2. Concurrent replay: 12 goroutines race to exchange the same code; exactly 1 wins.
	const workers = 12
	start := make(chan struct{})
	var succeeded atomic.Int32
	var unauthorized atomic.Int32
	var winnerRec *httptest.ResponseRecorder
	var winnerMu sync.Mutex
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := env.doReq(http.MethodPost, "/v1/auth/admin-exchange", "admin.fairy.test", "", nil, protocol.AdminExchangeRequest{
				Code: handoffEnv.Data.Code,
			})
			switch rec.Code {
			case http.StatusOK:
				succeeded.Add(1)
				winnerMu.Lock()
				winnerRec = rec
				winnerMu.Unlock()
			case http.StatusUnauthorized:
				unauthorized.Add(1)
			default:
				t.Errorf("unexpected status %d: %s", rec.Code, rec.Body.String())
			}
		}()
	}
	close(start)
	wg.Wait()

	if succeeded.Load() != 1 || unauthorized.Load() != workers-1 {
		t.Fatalf("expected exactly 1 exchange win and %d 401s, got ok=%d unauth=%d", workers-1, succeeded.Load(), unauthorized.Load())
	}

	// 3. Verify response body NEVER leaks refresh_token and Cookie attributes are strict.
	if strings.Contains(winnerRec.Body.String(), "refresh_token") {
		t.Fatalf("admin-exchange JSON body must never expose refresh_token: %s", winnerRec.Body.String())
	}
	var exEnv protocol.APIResponse[protocol.AdminExchangeResponse]
	if err := json.Unmarshal(winnerRec.Body.Bytes(), &exEnv); err != nil {
		t.Fatalf("unmarshal exchange response: %v", err)
	}
	if exEnv.Data.AccessToken == "" || exEnv.Data.User.ID != env.owner.ID {
		t.Fatalf("unexpected exchange data: %+v", exEnv.Data)
	}

	cookie := findCookie(winnerRec.Result(), AdminRefreshCookieName)
	if cookie == nil {
		t.Fatalf("expected %s Set-Cookie header", AdminRefreshCookieName)
	}
	if !cookie.HttpOnly {
		t.Fatal("expected HttpOnly cookie")
	}
	if cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected SameSite=Strict, got %v", cookie.SameSite)
	}
	if cookie.Path != "/v1/auth" {
		t.Fatalf("expected Path=/v1/auth, got %q", cookie.Path)
	}
	if cookie.MaxAge != 2592000 {
		t.Fatalf("expected Max-Age=2592000, got %d", cookie.MaxAge)
	}
	if !cookie.Secure {
		t.Fatal("expected Secure=true on non-loopback host")
	}
}

func TestAdminSSO_LoopbackCookieSecureFlag(t *testing.T) {
	env := newAdminSSOTestEnv(t, true)
	loginPayload := protocol.LoginRequest{
		Email:    env.owner.Email,
		Password: "AdminPass123!",
		Platform: protocol.PlatformWeb,
	}

	// Plain HTTP localhost from loopback peer omits Secure.
	recLocal := env.doReqWithOpts(http.MethodPost, "/v1/auth/login", "localhost:5173", "127.0.0.1:54321", "", nil, nil, loginPayload)
	if recLocal.Code != http.StatusOK {
		t.Fatalf("localhost web login failed: %d %s", recLocal.Code, recLocal.Body.String())
	}
	cLocal := findCookie(recLocal.Result(), AdminRefreshCookieName)
	if cLocal == nil || cLocal.Secure {
		t.Fatalf("expected non-Secure cookie on plain HTTP localhost from loopback peer, got %+v", cLocal)
	}

	// Plain HTTP 127.0.0.1 from IPv6 loopback peer omits Secure.
	recLoopback := env.doReqWithOpts(http.MethodPost, "/v1/auth/login", "127.0.0.1:18080", "[::1]:54321", "", nil, nil, loginPayload)
	cLoopback := findCookie(recLoopback.Result(), AdminRefreshCookieName)
	if cLoopback == nil || cLoopback.Secure {
		t.Fatalf("expected non-Secure cookie on plain HTTP 127.0.0.1 from loopback peer, got %+v", cLoopback)
	}

	// P1-3: Non-loopback peer forging Host: localhost MUST keep Secure=true.
	recForged := env.doReqWithOpts(http.MethodPost, "/v1/auth/login", "localhost:5173", "203.0.113.10:54321", "", nil, nil, loginPayload)
	cForged := findCookie(recForged.Result(), AdminRefreshCookieName)
	if cForged == nil || !cForged.Secure {
		t.Fatalf("expected Secure=true when non-loopback peer forges Host: localhost, got %+v", cForged)
	}

	// TrustProxy=true + X-Forwarded-Proto: https on loopback keeps Secure=true.
	recXFP := env.doReqWithOpts(http.MethodPost, "/v1/auth/login", "localhost:5173", "127.0.0.1:54321", "", nil, map[string]string{
		"X-Forwarded-Proto": "https",
	}, loginPayload)
	cXFP := findCookie(recXFP.Result(), AdminRefreshCookieName)
	if cXFP == nil || !cXFP.Secure {
		t.Fatalf("expected Secure=true when TrustProxy=true and X-Forwarded-Proto=https, got %+v", cXFP)
	}

	// TrustProxy=false ignores X-Forwarded-Proto: https on loopback HTTP.
	envNoProxy := newAdminSSOTestEnv(t, false)
	recNoProxy := envNoProxy.doReqWithOpts(http.MethodPost, "/v1/auth/login", "localhost:5173", "127.0.0.1:54321", "", nil, map[string]string{
		"X-Forwarded-Proto": "https",
	}, loginPayload)
	cNoProxy := findCookie(recNoProxy.Result(), AdminRefreshCookieName)
	if cNoProxy == nil || cNoProxy.Secure {
		t.Fatalf("expected non-Secure cookie when TrustProxy=false on loopback HTTP, got %+v", cNoProxy)
	}

	// TLS on localhost sets Secure=true.
	rawBody, _ := json.Marshal(loginPayload)
	reqTLS := httptest.NewRequest(http.MethodPost, "https://localhost:8443/v1/auth/login", bytes.NewReader(rawBody))
	reqTLS.Host = "localhost:8443"
	reqTLS.RemoteAddr = "127.0.0.1:54321"
	reqTLS.TLS = &tls.ConnectionState{}
	reqTLS.Header.Set("Content-Type", "application/json")
	recTLS := httptest.NewRecorder()
	env.mux.ServeHTTP(recTLS, reqTLS)
	cTLS := findCookie(recTLS.Result(), AdminRefreshCookieName)
	if cTLS == nil || !cTLS.Secure {
		t.Fatalf("expected Secure=true cookie on HTTPS localhost, got %+v", cTLS)
	}
}

func TestAdminSSO_MemberForbiddenAndUnknownFieldsRejected(t *testing.T) {
	env := newAdminSSOTestEnv(t, false)

	memberLogin, err := env.svc.Login(context.Background(), protocol.LoginRequest{
		Email:    env.member.Email,
		Password: "AdminPass123!",
		Platform: protocol.PlatformMacOS,
	}, "198.51.100.2")
	if err != nil {
		t.Fatalf("member login: %v", err)
	}

	// Member cannot call admin-handoff -> 403.
	rec := env.doReq(http.MethodPost, "/v1/auth/admin-handoff", "admin.fairy.test", memberLogin.AccessToken, nil, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for member admin-handoff, got %d: %s", rec.Code, rec.Body.String())
	}

	// Unknown JSON field on admin-exchange -> 400 DisallowUnknownFields.
	badBody := map[string]any{"code": "abc", "unexpected_field": true}
	recBad := env.doReq(http.MethodPost, "/v1/auth/admin-exchange", "admin.fairy.test", "", nil, badBody)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown field on admin-exchange, got %d: %s", recBad.Code, recBad.Body.String())
	}
}

func TestAdminSSO_CodeExpirationAndRevokedOriginSession(t *testing.T) {
	env := newAdminSSOTestEnv(t, false)

	// 1. Expired SSO code (manual short TTL entry simulating >30s expiry).
	payloadBytes, _ := json.Marshal(adminSSOPayload{
		UserID:       env.owner.ID,
		SessionID:    "",
		TokenVersion: env.owner.TokenVersion,
		IssuedAt:     time.Now().Add(-31 * time.Second).Unix(),
	})
	if err := env.cache.SetKV(context.Background(), adminSSOCachePrefix+"expired-code", payloadBytes, 25*time.Millisecond); err != nil {
		t.Fatalf("SetKV: %v", err)
	}
	time.Sleep(40 * time.Millisecond)

	recExp := env.doReq(http.MethodPost, "/v1/auth/admin-exchange", "admin.fairy.test", "", nil, protocol.AdminExchangeRequest{
		Code: "expired-code",
	})
	if recExp.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired SSO code, got %d: %s", recExp.Code, recExp.Body.String())
	}

	// 2. Originating session revoked during 30s window -> 401.
	macLogin, err := env.svc.Login(context.Background(), protocol.LoginRequest{
		Email:    env.owner.Email,
		Password: "AdminPass123!",
		Platform: protocol.PlatformMacOS,
	}, "198.51.100.3")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	handoffRec := env.doReq(http.MethodPost, "/v1/auth/admin-handoff", "admin.fairy.test", macLogin.AccessToken, nil, nil)
	if handoffRec.Code != http.StatusOK {
		t.Fatalf("handoff failed: %d", handoffRec.Code)
	}
	var handoffEnv protocol.APIResponse[protocol.AdminHandoffResponse]
	_ = json.Unmarshal(handoffRec.Body.Bytes(), &handoffEnv)

	// Revoke originating mac session before browser exchanges code.
	claims, _ := env.svc.Signer().VerifyAccessToken(macLogin.AccessToken)
	if err := env.svc.LogoutWithSession(context.Background(), env.owner.ID, claims.SessionID, protocol.LogoutRequest{}); err != nil {
		t.Fatalf("LogoutWithSession: %v", err)
	}

	recRevoked := env.doReq(http.MethodPost, "/v1/auth/admin-exchange", "admin.fairy.test", "", nil, protocol.AdminExchangeRequest{
		Code: handoffEnv.Data.Code,
	})
	if recRevoked.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when originating session revoked, got %d: %s", recRevoked.Code, recRevoked.Body.String())
	}
}

func TestAdminCookie_LoginRefreshRotateAndLogoutWithExpiredBearer(t *testing.T) {
	env := newAdminSSOTestEnv(t, false)

	// 1. Web admin login sets HttpOnly cookie and hides refresh_token from JSON body.
	loginRec := env.doReq(http.MethodPost, "/v1/auth/login", "admin.fairy.test", "", nil, protocol.LoginRequest{
		Email:    env.owner.Email,
		Password: "AdminPass123!",
		Platform: protocol.PlatformWeb,
	})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("web admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	if strings.Contains(loginRec.Body.String(), "refresh_token") {
		t.Fatalf("web admin login must not leak refresh_token in JSON body: %s", loginRec.Body.String())
	}
	c1 := findCookie(loginRec.Result(), AdminRefreshCookieName)
	if c1 == nil || c1.Value == "" {
		t.Fatal("expected fairy_admin_refresh cookie on web admin login")
	}

	// 2. Refresh via Cookie (empty JSON body) rotates cookie and omits refresh_token in JSON.
	refRec := env.doReq(http.MethodPost, "/v1/auth/refresh", "admin.fairy.test", "", []*http.Cookie{c1}, nil)
	if refRec.Code != http.StatusOK {
		t.Fatalf("cookie refresh failed: %d %s", refRec.Code, refRec.Body.String())
	}
	if strings.Contains(refRec.Body.String(), "refresh_token") {
		t.Fatalf("cookie refresh must not expose refresh_token in JSON: %s", refRec.Body.String())
	}
	c2 := findCookie(refRec.Result(), AdminRefreshCookieName)
	if c2 == nil || c2.Value == "" || c2.Value == c1.Value {
		t.Fatalf("expected rotated refresh cookie, old=%q new=%+v", c1.Value, c2)
	}

	// Replaying old cookie c1 fails with 401 and clears cookie.
	replayRec := env.doReq(http.MethodPost, "/v1/auth/refresh", "admin.fairy.test", "", []*http.Cookie{c1}, nil)
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 replaying rotated cookie, got %d", replayRec.Code)
	}
	clearedOnReplay := findCookie(replayRec.Result(), AdminRefreshCookieName)
	if clearedOnReplay == nil || clearedOnReplay.MaxAge >= 0 {
		t.Fatalf("expected Max-Age=-1 cookie clear on failed cookie refresh, got %+v", clearedOnReplay)
	}

	// 3. Logout with EXPIRED Authorization header + valid cookie still revokes session and clears cookie!
	expiredSigner := NewTokenSigner("unit-test-secret-key-at-least-32-bytes")
	expiredSigner.nowFn = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	expiredJWT, _, _ := expiredSigner.SignAccessToken(env.owner.ID, protocol.RoleOwner, env.owner.TokenVersion, 15*time.Minute)

	logoutRec := env.doReq(http.MethodPost, "/v1/auth/logout", "admin.fairy.test", expiredJWT, []*http.Cookie{c2}, nil)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on cookie logout with expired bearer, got %d: %s", logoutRec.Code, logoutRec.Body.String())
	}
	clearedCookie := findCookie(logoutRec.Result(), AdminRefreshCookieName)
	if clearedCookie == nil || clearedCookie.MaxAge >= 0 {
		t.Fatalf("expected Max-Age=-1 cookie clear on logout, got %+v", clearedCookie)
	}

	// Subsequent refresh with revoked cookie c2 must fail with 401.
	afterLogoutRef := env.doReq(http.MethodPost, "/v1/auth/refresh", "admin.fairy.test", "", []*http.Cookie{c2}, nil)
	if afterLogoutRef.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 refreshing logged-out cookie session, got %d", afterLogoutRef.Code)
	}
}

func TestNativeClients_JSONLoginRefreshLogoutZeroRegression(t *testing.T) {
	env := newAdminSSOTestEnv(t, false)

	// iOS login returns full JSON refresh_token and sets NO admin cookie.
	iosLoginRec := env.doReq(http.MethodPost, "/v1/auth/login", "api.fairy.test", "", nil, protocol.LoginRequest{
		Email:    env.owner.Email,
		Password: "AdminPass123!",
		DeviceID: "iphone-16",
		Platform: protocol.PlatformIOS,
	})
	if iosLoginRec.Code != http.StatusOK {
		t.Fatalf("ios login failed: %d %s", iosLoginRec.Code, iosLoginRec.Body.String())
	}
	if findCookie(iosLoginRec.Result(), AdminRefreshCookieName) != nil {
		t.Fatal("iOS login must not set fairy_admin_refresh cookie")
	}
	var iosLogin protocol.APIResponse[protocol.AuthTokenResponse]
	if err := json.Unmarshal(iosLoginRec.Body.Bytes(), &iosLogin); err != nil {
		t.Fatalf("unmarshal ios login: %v", err)
	}
	if iosLogin.Data.RefreshToken == "" || iosLogin.Data.AccessToken == "" {
		t.Fatalf("expected full tokens for iOS login, got %+v", iosLogin.Data)
	}

	// iOS JSON body refresh returns rotated JSON refresh_token and sets NO admin cookie.
	iosRefRec := env.doReq(http.MethodPost, "/v1/auth/refresh", "api.fairy.test", "", nil, protocol.RefreshRequest{
		RefreshToken: iosLogin.Data.RefreshToken,
		DeviceID:     "iphone-16",
		Platform:     protocol.PlatformIOS,
	})
	if iosRefRec.Code != http.StatusOK {
		t.Fatalf("ios refresh failed: %d %s", iosRefRec.Code, iosRefRec.Body.String())
	}
	if findCookie(iosRefRec.Result(), AdminRefreshCookieName) != nil {
		t.Fatal("iOS JSON refresh must not set fairy_admin_refresh cookie")
	}
	var iosRef protocol.APIResponse[protocol.AuthTokenResponse]
	if err := json.Unmarshal(iosRefRec.Body.Bytes(), &iosRef); err != nil {
		t.Fatalf("unmarshal ios refresh: %v", err)
	}
	if iosRef.Data.RefreshToken == "" || iosRef.Data.RefreshToken == iosLogin.Data.RefreshToken {
		t.Fatalf("expected rotated JSON refresh_token for iOS, got %+v", iosRef.Data)
	}

	// Unauthenticated logout without cookie still returns 401.
	unauthLogout := env.doReq(http.MethodPost, "/v1/auth/logout", "api.fairy.test", "", nil, nil)
	if unauthLogout.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated logout without cookie, got %d", unauthLogout.Code)
	}
}

func TestAdminSSO_RateLimitsAndTokenVersionMismatch(t *testing.T) {
	env := newAdminSSOTestEnv(t, false)

	macLogin, err := env.svc.Login(context.Background(), protocol.LoginRequest{
		Email:    env.owner.Email,
		Password: "AdminPass123!",
		Platform: protocol.PlatformMacOS,
	}, "198.51.100.5")
	if err != nil {
		t.Fatalf("login: %v", err)
	}

	// 1. Token version bump (logout-all) during 30s SSO window invalidates exchange.
	handoffRec := env.doReq(http.MethodPost, "/v1/auth/admin-handoff", "admin.fairy.test", macLogin.AccessToken, nil, nil)
	if handoffRec.Code != http.StatusOK {
		t.Fatalf("handoff failed: %d", handoffRec.Code)
	}
	var handoffEnv protocol.APIResponse[protocol.AdminHandoffResponse]
	_ = json.Unmarshal(handoffRec.Body.Bytes(), &handoffEnv)

	if err := env.svc.LogoutAll(context.Background(), env.owner.ID); err != nil {
		t.Fatalf("LogoutAll: %v", err)
	}
	recBumped := env.doReq(http.MethodPost, "/v1/auth/admin-exchange", "admin.fairy.test", "", nil, protocol.AdminExchangeRequest{
		Code: handoffEnv.Data.Code,
	})
	if recBumped.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after token_version bump, got %d: %s", recBumped.Code, recBumped.Body.String())
	}

	// 2. Handoff rate limit: 10/min/user (1 already used above -> next 9 succeed, 11th gets 429).
	freshLogin, err := env.svc.Login(context.Background(), protocol.LoginRequest{
		Email:    env.owner.Email,
		Password: "AdminPass123!",
		Platform: protocol.PlatformMacOS,
	}, "198.51.100.6")
	if err != nil {
		t.Fatalf("fresh login: %v", err)
	}
	for i := 0; i < 9; i++ {
		rec := env.doReq(http.MethodPost, "/v1/auth/admin-handoff", "admin.fairy.test", freshLogin.AccessToken, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("handoff #%d expected 200, got %d: %s", i+2, rec.Code, rec.Body.String())
		}
	}
	recOverHandoff := env.doReq(http.MethodPost, "/v1/auth/admin-handoff", "admin.fairy.test", freshLogin.AccessToken, nil, nil)
	if recOverHandoff.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 11th handoff in 1m, got %d: %s", recOverHandoff.Code, recOverHandoff.Body.String())
	}
	if got := recOverHandoff.Header().Get("Retry-After"); got == "" {
		t.Fatal("expected Retry-After header on 429 admin-handoff")
	}

	// 3. Exchange rate limit: 20/min/IP (1 already used above -> next 19 return 401, 21st returns 429).
	for i := 0; i < 19; i++ {
		rec := env.doReq(http.MethodPost, "/v1/auth/admin-exchange", "admin.fairy.test", "", nil, protocol.AdminExchangeRequest{
			Code: "nonexistent-code",
		})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("exchange #%d expected 401, got %d: %s", i+2, rec.Code, rec.Body.String())
		}
	}
	recOverExchange := env.doReq(http.MethodPost, "/v1/auth/admin-exchange", "admin.fairy.test", "", nil, protocol.AdminExchangeRequest{
		Code: "nonexistent-code",
	})
	if recOverExchange.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 21st exchange in 1m, got %d: %s", recOverExchange.Code, recOverExchange.Body.String())
	}
	if got := recOverExchange.Header().Get("Retry-After"); got == "" {
		t.Fatal("expected Retry-After header on 429 admin-exchange")
	}
}

type roleOverrideStore struct {
	store.Store
	mu            sync.RWMutex
	roleOverrides map[string]protocol.UserRole
}

func newRoleOverrideStore(inner store.Store) *roleOverrideStore {
	return &roleOverrideStore{
		Store:         inner,
		roleOverrides: make(map[string]protocol.UserRole),
	}
}

func (r *roleOverrideStore) setRole(userID string, role protocol.UserRole) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.roleOverrides[userID] = role
}

func (r *roleOverrideStore) GetUserByID(ctx context.Context, id string) (store.User, error) {
	u, err := r.Store.GetUserByID(ctx, id)
	if err != nil {
		return u, err
	}
	r.mu.RLock()
	if ov, ok := r.roleOverrides[id]; ok {
		u.Role = ov
	}
	r.mu.RUnlock()
	return u, nil
}

func (r *roleOverrideStore) InTx(ctx context.Context, fn func(context.Context, store.Store) error) error {
	return r.Store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		return fn(txCtx, &roleOverrideStoreTx{Store: tx, parent: r})
	})
}

type roleOverrideStoreTx struct {
	store.Store
	parent *roleOverrideStore
}

func (r *roleOverrideStoreTx) GetUserByID(ctx context.Context, id string) (store.User, error) {
	u, err := r.Store.GetUserByID(ctx, id)
	if err != nil {
		return u, err
	}
	r.parent.mu.RLock()
	if ov, ok := r.parent.roleOverrides[id]; ok {
		u.Role = ov
	}
	r.parent.mu.RUnlock()
	return u, nil
}

func TestAdminCookie_RefreshDemotedOrPendingRevokesSession(t *testing.T) {
	ctx := context.Background()
	baseStore := store.NewMemoryStore()
	roStore := newRoleOverrideStore(baseStore)
	cache := realtime.NewMemoryStateCache()
	bus := realtime.NewMemoryBus()
	svc := NewService(roStore, cache, bus, ServiceConfig{
		JWTSecret:            "unit-test-secret-key-at-least-32-bytes",
		AccessTokenTTL:       15 * time.Minute,
		RefreshTokenTTL:      30 * 24 * time.Hour,
		LoginRateLimitMax:    50,
		LoginRateLimitWindow: time.Minute,
	})
	h := NewHandler(svc)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	pwHash, _ := HashPassword("AdminPass123!")
	owner, err := baseStore.CreateUser(ctx, store.User{
		Email:        "owner-p11@fairy.test",
		PasswordHash: pwHash,
		Nickname:     "Owner",
		Role:         protocol.RoleOwner,
		Status:       protocol.UserStatusActive,
		TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser owner: %v", err)
	}
	adminUser, err := baseStore.CreateUser(ctx, store.User{
		Email:        "admin2@fairy.test",
		PasswordHash: pwHash,
		Nickname:     "Admin2",
		Role:         protocol.RoleAdmin,
		Status:       protocol.UserStatusActive,
		TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser admin2: %v", err)
	}

	doPost := func(path string, cookies []*http.Cookie, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "http://admin.fairy.test"+path, bytes.NewReader(raw))
		req.Host = "admin.fairy.test"
		req.RemoteAddr = "203.0.113.10:54321"
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Demoted admin cookie refresh -> 403, cookie cleared, original session permanently revoked.
	loginRec := doPost("/v1/auth/login", nil, protocol.LoginRequest{
		Email:    adminUser.Email,
		Password: "AdminPass123!",
		Platform: protocol.PlatformWeb,
	})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin2 login failed: %d", loginRec.Code)
	}
	cDemote := findCookie(loginRec.Result(), AdminRefreshCookieName)
	if cDemote == nil || cDemote.Value == "" {
		t.Fatal("expected admin refresh cookie")
	}

	roStore.setRole(adminUser.ID, protocol.RoleUser)

	refRec := doPost("/v1/auth/refresh", []*http.Cookie{cDemote}, map[string]any{})
	if refRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on demoted admin cookie refresh, got %d: %s", refRec.Code, refRec.Body.String())
	}
	cleared := findCookie(refRec.Result(), AdminRefreshCookieName)
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("expected Max-Age=-1 cookie clear on demoted refresh, got %+v", cleared)
	}

	// Even if later re-promoted, the consumed refresh token must remain permanently revoked!
	roStore.setRole(adminUser.ID, protocol.RoleAdmin)
	replayAfterPromote := doPost("/v1/auth/refresh", []*http.Cookie{cDemote}, map[string]any{})
	if replayAfterPromote.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 replaying revoked cookie after re-promotion, got %d", replayAfterPromote.Code)
	}

	// 2. Pending admin cookie refresh -> 403, cookie cleared, original session permanently revoked.
	loginRec2 := doPost("/v1/auth/login", nil, protocol.LoginRequest{
		Email:    adminUser.Email,
		Password: "AdminPass123!",
		Platform: protocol.PlatformWeb,
	})
	cPending := findCookie(loginRec2.Result(), AdminRefreshCookieName)
	if cPending == nil || cPending.Value == "" {
		t.Fatal("expected admin refresh cookie #2")
	}
	now := time.Now().UTC()
	if _, err := baseStore.UpdateUserStatus(ctx, adminUser.ID, protocol.UserStatusPending, &owner.ID, &now, false); err != nil {
		t.Fatalf("set admin2 pending: %v", err)
	}
	refPending := doPost("/v1/auth/refresh", []*http.Cookie{cPending}, map[string]any{})
	if refPending.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on pending admin cookie refresh, got %d: %s", refPending.Code, refPending.Body.String())
	}
	cleared2 := findCookie(refPending.Result(), AdminRefreshCookieName)
	if cleared2 == nil || cleared2.MaxAge >= 0 {
		t.Fatalf("expected Max-Age=-1 cookie clear on pending refresh, got %+v", cleared2)
	}
	if _, err := baseStore.UpdateUserStatus(ctx, adminUser.ID, protocol.UserStatusActive, &owner.ID, &now, false); err != nil {
		t.Fatalf("reactivate admin2: %v", err)
	}
	replayPending := doPost("/v1/auth/refresh", []*http.Cookie{cPending}, map[string]any{})
	if replayPending.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 replaying revoked pending cookie after reactivation, got %d", replayPending.Code)
	}
}

func TestAdminSSO_CodeFormatValidation(t *testing.T) {
	env := newAdminSSOTestEnv(t, false)
	invalidCodes := []string{
		"",
		"   ",
		"../secret",
		"bad/slash",
		"bad$char",
		"has space",
		strings.Repeat("a", adminSSOCodeMaxLen+1),
	}
	for _, code := range invalidCodes {
		rec := env.doReq(http.MethodPost, "/v1/auth/admin-exchange", "admin.fairy.test", "", nil, protocol.AdminExchangeRequest{
			Code: code,
		})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("code %q: expected 401, got %d: %s", code, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminCookie_SameOriginCSRFGuard(t *testing.T) {
	env := newAdminSSOTestEnv(t, false)
	loginRec := env.doReq(http.MethodPost, "/v1/auth/login", "admin.fairy.test", "", nil, protocol.LoginRequest{
		Email:    env.owner.Email,
		Password: "AdminPass123!",
		Platform: protocol.PlatformWeb,
	})
	c := findCookie(loginRec.Result(), AdminRefreshCookieName)
	if c == nil {
		t.Fatal("expected cookie")
	}

	// Cross-site Sec-Fetch-Site rejected on refresh without clearing cookie.
	recCrossSite := env.doReqWithOpts(http.MethodPost, "/v1/auth/refresh", "admin.fairy.test", "", "", []*http.Cookie{c}, map[string]string{
		"Sec-Fetch-Site": "cross-site",
	}, map[string]any{})
	if recCrossSite.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site refresh, got %d", recCrossSite.Code)
	}
	if findCookie(recCrossSite.Result(), AdminRefreshCookieName) != nil {
		t.Fatal("CSRF rejection must not clear valid admin cookie")
	}

	// Mismatched Origin rejected on refresh.
	recBadOrigin := env.doReqWithOpts(http.MethodPost, "/v1/auth/refresh", "admin.fairy.test", "", "", []*http.Cookie{c}, map[string]string{
		"Origin": "https://evil.example",
	}, map[string]any{})
	if recBadOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin refresh, got %d", recBadOrigin.Code)
	}

	// Null Origin rejected on refresh.
	recNullOrigin := env.doReqWithOpts(http.MethodPost, "/v1/auth/refresh", "admin.fairy.test", "", "", []*http.Cookie{c}, map[string]string{
		"Origin": "null",
	}, map[string]any{})
	if recNullOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for null Origin refresh, got %d", recNullOrigin.Code)
	}

	// Cross-site cookie logout rejected without revoking session.
	recCrossLogout := env.doReqWithOpts(http.MethodPost, "/v1/auth/logout", "admin.fairy.test", "", "", []*http.Cookie{c}, map[string]string{
		"Sec-Fetch-Site": "cross-site",
	}, map[string]any{})
	if recCrossLogout.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site cookie logout, got %d", recCrossLogout.Code)
	}

	// Same-origin refresh still succeeds because CSRF attempts did not consume or clear the cookie.
	recSameOrigin := env.doReqWithOpts(http.MethodPost, "/v1/auth/refresh", "admin.fairy.test", "", "", []*http.Cookie{c}, map[string]string{
		"Sec-Fetch-Site": "same-origin",
		"Origin":         "https://admin.fairy.test",
	}, map[string]any{})
	if recSameOrigin.Code != http.StatusOK {
		t.Fatalf("expected 200 for same-origin refresh, got %d: %s", recSameOrigin.Code, recSameOrigin.Body.String())
	}
}

type failInTxStore struct {
	store.Store
	err error
}

func (f *failInTxStore) InTx(ctx context.Context, fn func(context.Context, store.Store) error) error {
	return f.err
}

func TestAdminCookie_TransientRefreshErrorDoesNotClearCookie(t *testing.T) {
	if !shouldClearAdminCookieOnRefreshError(httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "unauth")) {
		t.Fatal("expected 401 to clear cookie")
	}
	if !shouldClearAdminCookieOnRefreshError(httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "forbid")) {
		t.Fatal("expected 403 to clear cookie")
	}
	if shouldClearAdminCookieOnRefreshError(httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "db")) {
		t.Fatal("500 must not clear cookie")
	}
	if shouldClearAdminCookieOnRefreshError(context.Canceled) {
		t.Fatal("context.Canceled must not clear cookie")
	}

	// End-to-end handler test with failing store transaction (500).
	baseStore := store.NewMemoryStore()
	failingStore := &failInTxStore{Store: baseStore, err: errors.New("transient db pool timeout")}
	svc := NewService(failingStore, realtime.NewMemoryStateCache(), realtime.NewMemoryBus(), ServiceConfig{
		JWTSecret: "unit-test-secret-key-at-least-32-bytes",
	})
	h := NewHandler(svc)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodPost, "http://admin.fairy.test/v1/auth/refresh", bytes.NewReader([]byte(`{}`)))
	req.Host = "admin.fairy.test"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: AdminRefreshCookieName, Value: "valid-looking-cookie-value"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on transient store error, got %d", rec.Code)
	}
	if findCookie(rec.Result(), AdminRefreshCookieName) != nil {
		t.Fatalf("transient 500 must NOT emit Set-Cookie clearing %s", AdminRefreshCookieName)
	}
}

func TestAdminSSO_HardeningDBCheckClientIPAndLogoutEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("P2-1 clientIP uses rightmost X-Forwarded-For IP when TrustProxy=true", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "http://admin.fairy.test/v1/auth/admin-exchange", nil)
		req.RemoteAddr = "10.0.0.2:44321"
		req.Header.Set("X-Forwarded-For", "1.2.3.4, 198.51.100.77")

		if got := clientIP(req, true); got != "198.51.100.77" {
			t.Fatalf("clientIP(trustProxy=true) = %q, want 198.51.100.77", got)
		}
		if got := clientIP(req, false); got != "10.0.0.2" {
			t.Fatalf("clientIP(trustProxy=false) = %q, want 10.0.0.2", got)
		}
	})

	t.Run("P2-5 AdminHandoff checks live DB role even when StateCache is stale", func(t *testing.T) {
		baseStore := store.NewMemoryStore()
		roStore := newRoleOverrideStore(baseStore)
		cache := realtime.NewMemoryStateCache()
		bus := realtime.NewMemoryBus()
		svc := NewService(roStore, cache, bus, ServiceConfig{
			JWTSecret:            "unit-test-secret-key-at-least-32-bytes",
			AccessTokenTTL:       15 * time.Minute,
			RefreshTokenTTL:      30 * 24 * time.Hour,
			LoginRateLimitMax:    50,
			LoginRateLimitWindow: time.Minute,
		})
		h := NewHandler(svc)
		mux := http.NewServeMux()
		h.RegisterRoutes(mux)

		pwHash, _ := HashPassword("AdminPass123!")
		admin2, err := baseStore.CreateUser(ctx, store.User{
			Email:        "stale-admin@fairy.test",
			PasswordHash: pwHash,
			Nickname:     "StaleAdmin",
			Role:         protocol.RoleAdmin,
			Status:       protocol.UserStatusActive,
			TokenVersion: 1,
		})
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		loginResp, err := svc.Login(ctx, protocol.LoginRequest{
			Email:    admin2.Email,
			Password: "AdminPass123!",
			Platform: protocol.PlatformMacOS,
		}, "198.51.100.9")
		if err != nil {
			t.Fatalf("login: %v", err)
		}

		// Demote in DB while leaving StateCache stale as RoleAdmin!
		roStore.setRole(admin2.ID, protocol.RoleUser)

		req := httptest.NewRequest(http.MethodPost, "http://admin.fairy.test/v1/auth/admin-handoff", nil)
		req.Host = "admin.fairy.test"
		req.Header.Set("Authorization", "Bearer "+loginResp.AccessToken)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 from live DB check on admin-handoff, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("P2-5 non-admin web login sets no admin cookie, logout-all clears cookie, cross-user logout isolated, double cookie logout idempotent", func(t *testing.T) {
		env := newAdminSSOTestEnv(t, false)

		// 1. Member web login must NOT set fairy_admin_refresh cookie.
		memberWebRec := env.doReq(http.MethodPost, "/v1/auth/login", "admin.fairy.test", "", nil, protocol.LoginRequest{
			Email:    env.member.Email,
			Password: "AdminPass123!",
			Platform: protocol.PlatformWeb,
		})
		if memberWebRec.Code != http.StatusOK {
			t.Fatalf("member web login failed: %d", memberWebRec.Code)
		}
		if findCookie(memberWebRec.Result(), AdminRefreshCookieName) != nil {
			t.Fatal("non-admin web login must not set fairy_admin_refresh cookie")
		}

		// 2. Owner web login -> logout-all clears admin cookie.
		ownerLogin1 := env.doReq(http.MethodPost, "/v1/auth/login", "admin.fairy.test", "", nil, protocol.LoginRequest{
			Email:    env.owner.Email,
			Password: "AdminPass123!",
			Platform: protocol.PlatformWeb,
		})
		var ownerData1 protocol.APIResponse[protocol.AdminExchangeResponse]
		_ = json.Unmarshal(ownerLogin1.Body.Bytes(), &ownerData1)
		cOwner1 := findCookie(ownerLogin1.Result(), AdminRefreshCookieName)

		logoutAllRec := env.doReq(http.MethodPost, "/v1/auth/logout-all", "admin.fairy.test", ownerData1.Data.AccessToken, []*http.Cookie{cOwner1}, nil)
		if logoutAllRec.Code != http.StatusOK {
			t.Fatalf("logout-all failed: %d: %s", logoutAllRec.Code, logoutAllRec.Body.String())
		}
		clearedAll := findCookie(logoutAllRec.Result(), AdminRefreshCookieName)
		if clearedAll == nil || clearedAll.MaxAge >= 0 {
			t.Fatalf("expected Max-Age=-1 cookie clear on logout-all, got %+v", clearedAll)
		}

		// 3. Cross-user logout isolation: member Bearer + owner cookie must NOT revoke owner's session.
		ownerLogin2 := env.doReq(http.MethodPost, "/v1/auth/login", "admin.fairy.test", "", nil, protocol.LoginRequest{
			Email:    env.owner.Email,
			Password: "AdminPass123!",
			Platform: protocol.PlatformWeb,
		})
		cOwner2 := findCookie(ownerLogin2.Result(), AdminRefreshCookieName)

		memberLogin, _ := env.svc.Login(ctx, protocol.LoginRequest{
			Email:    env.member.Email,
			Password: "AdminPass123!",
			Platform: protocol.PlatformMacOS,
		}, "198.51.100.12")

		crossLogout := env.doReq(http.MethodPost, "/v1/auth/logout", "admin.fairy.test", memberLogin.AccessToken, []*http.Cookie{cOwner2}, map[string]any{})
		if crossLogout.Code != http.StatusOK {
			t.Fatalf("cross logout returned %d", crossLogout.Code)
		}
		// Owner cookie cOwner2 MUST still be valid!
		ownerRef := env.doReq(http.MethodPost, "/v1/auth/refresh", "admin.fairy.test", "", []*http.Cookie{cOwner2}, map[string]any{})
		if ownerRef.Code != http.StatusOK {
			t.Fatalf("owner cookie must not be revoked by another user's logout, got %d", ownerRef.Code)
		}
		cOwner3 := findCookie(ownerRef.Result(), AdminRefreshCookieName)

		// 4. LogoutByRefreshCookie called twice on same cookie emits UserEventAccountRevoked only ONCE.
		sub, err := env.bus.Subscribe(ctx, realtime.UserEventsChannel(env.owner.ID))
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		defer sub.Close()

		if err := env.svc.LogoutByRefreshCookie(ctx, cOwner3.Value, false); err != nil {
			t.Fatalf("first LogoutByRefreshCookie: %v", err)
		}
		if err := env.svc.LogoutByRefreshCookie(ctx, cOwner3.Value, false); err != nil {
			t.Fatalf("second LogoutByRefreshCookie: %v", err)
		}

		// Expect exactly 1 event, not 2.
		select {
		case <-sub.Messages():
		case <-time.After(200 * time.Millisecond):
			t.Fatal("expected 1 account_revoked event on first cookie logout")
		}
		select {
		case msg := <-sub.Messages():
			t.Fatalf("expected no duplicate account_revoked event on second cookie logout, got %s", string(msg))
		case <-time.After(60 * time.Millisecond):
		}
	})
}
