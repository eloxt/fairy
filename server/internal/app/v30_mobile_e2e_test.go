package app_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/connector"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/push"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

type v30RecordedAPNsRequest struct {
	ProtoMajor    int
	Method        string
	Path          string
	DeviceToken   string
	Authorization string
	Topic         string
	PushType      string
	Priority      string
	CollapseID    string
	Expiration    string
	RawBody       []byte
	Body          map[string]any
	EventType     string
	AlertTitle    string
	AlertBody     string
	Badge         int
	Category      string
	BotID         string
	MessageID     string
	ApprovalID    string
	QuestionID    string
}

type v30MockAPNs struct {
	server  *httptest.Server
	pubKey  *ecdsa.PublicKey
	privPEM string

	mu            sync.Mutex
	requests      []v30RecordedAPNsRequest
	statusByToken map[string]int
	reasonByToken map[string]string
}

func newV30MockAPNs(t *testing.T) *v30MockAPNs {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal PKCS8 key: %v", err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))

	m := &v30MockAPNs{
		pubKey:        &priv.PublicKey,
		privPEM:       pemStr,
		statusByToken: make(map[string]int),
		reasonByToken: make(map[string]string),
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		devTok := strings.TrimPrefix(r.URL.Path, "/3/device/")
		var parsed map[string]any
		_ = json.Unmarshal(raw, &parsed)

		rec := v30RecordedAPNsRequest{
			ProtoMajor:    r.ProtoMajor,
			Method:        r.Method,
			Path:          r.URL.Path,
			DeviceToken:   devTok,
			Authorization: r.Header.Get("Authorization"),
			Topic:         r.Header.Get("apns-topic"),
			PushType:      r.Header.Get("apns-push-type"),
			Priority:      r.Header.Get("apns-priority"),
			CollapseID:    r.Header.Get("apns-collapse-id"),
			Expiration:    r.Header.Get("apns-expiration"),
			RawBody:       raw,
			Body:          parsed,
		}
		if aps, ok := parsed["aps"].(map[string]any); ok {
			if alert, ok := aps["alert"].(map[string]any); ok {
				rec.AlertTitle, _ = alert["title"].(string)
				rec.AlertBody, _ = alert["body"].(string)
			}
			if b, ok := aps["badge"].(float64); ok {
				rec.Badge = int(b)
			}
			rec.Category, _ = aps["category"].(string)
		}
		if f, ok := parsed["fairy"].(map[string]any); ok {
			rec.EventType, _ = f["event_type"].(string)
			rec.BotID, _ = f["bot_id"].(string)
			rec.MessageID, _ = f["message_id"].(string)
			rec.ApprovalID, _ = f["approval_id"].(string)
			rec.QuestionID, _ = f["question_id"].(string)
		}

		m.mu.Lock()
		m.requests = append(m.requests, rec)
		status := m.statusByToken[devTok]
		reason := m.reasonByToken[devTok]
		m.mu.Unlock()

		if status == 0 {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"reason": reason})
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	m.server = srv
	return m
}

func (m *v30MockAPNs) setTokenResponse(token string, status int, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if status == 0 {
		delete(m.statusByToken, token)
		delete(m.reasonByToken, token)
		return
	}
	m.statusByToken[token] = status
	m.reasonByToken[token] = reason
}

func (m *v30MockAPNs) resetRequests() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = nil
}

func (m *v30MockAPNs) snapshotRequests() []v30RecordedAPNsRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]v30RecordedAPNsRequest(nil), m.requests...)
}

func (m *v30MockAPNs) verifyES256Bearer(t *testing.T, authHeader string) {
	t.Helper()
	if !strings.HasPrefix(authHeader, "bearer ") {
		t.Fatalf("expected APNs bearer header, got %q", authHeader)
	}
	jwtStr := strings.TrimPrefix(authHeader, "bearer ")
	parts := strings.Split(jwtStr, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT segments, got %d", len(parts))
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("expected 64-byte raw ES256 sig, len=%d err=%v", len(sig), err)
	}
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(m.pubKey, digest[:], r, s) {
		t.Fatalf("APNs ES256 JWT signature verification failed")
	}
}

func newV30TestEnv(t *testing.T, fp *llm.FakeProvider, cfgMut func(*config.Config), optsMut func(*app.Options)) (*testEnv, string, protocol.BotDTO) {
	t.Helper()
	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "v30-e2e-test-secret-key-32-bytes!",
		PublicBaseURL:          "https://fairy.test.local",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      300,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		BootstrapAdminNickname: "FairyOwner",
		AllowOrigin:            "*",
	}
	if cfgMut != nil {
		cfgMut(&cfg)
	}

	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()
	usageSvc := usage.NewService(memStore)
	router := llm.NewRouter(memStore, usageSvc, nil)
	if fp == nil {
		fp = llm.NewFakeProvider()
	}
	wrappedFP := wrapLegacySendMessageProvider(fp)
	router.RegisterProvider(protocol.ProviderAnthropic, wrappedFP)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrappedFP)
	router.RegisterProvider(protocol.ProviderGemini, wrappedFP)
	router.SetEmbedder(llm.NewFakeEmbedder(16))

	opts := app.Options{
		LLMRouter:        router,
		LegacyEagerTools: false,
	}
	if optsMut != nil {
		optsMut(&opts)
	}

	application, err := app.NewWithOptions(cfg, memStore, memBus, memCache, opts)
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := application.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = application.PushDispatcher.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})
	env := &testEnv{
		app:    application,
		store:  memStore,
		bus:    memBus,
		cache:  memCache,
		server: ts,
	}

	ownerAuth := env.loginOwner(t)
	token := ownerAuth.AccessToken

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsDefault:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	bots := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data.Bots
	if len(bots) == 0 {
		t.Fatalf("expected default bot")
	}
	return env, token, bots[0]
}

func v30LoginAs(t *testing.T, env *testEnv, email, password, deviceID string, platform protocol.DevicePlatform) protocol.AuthTokenResponse {
	t.Helper()
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    email,
		Password: password,
		DeviceID: deviceID,
		Platform: platform,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login (%s, %s) status=%d body=%s", email, deviceID, resp.StatusCode, string(raw))
	}
	return decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data
}

func v30RegisterPushToken(t *testing.T, env *testEnv, accessToken string, req protocol.RegisterPushTokenRequest) (*http.Response, []byte) {
	t.Helper()
	return env.doJSON(t, http.MethodPost, "/v1/devices/push-token", accessToken, req)
}

func v30WaitPushIdle(t *testing.T, env *testEnv) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := env.app.PushDispatcher.WaitIdle(ctx); err != nil {
		t.Fatalf("PushDispatcher.WaitIdle: %v", err)
	}
}

func v30StartMobileSSE(t *testing.T, baseURL, token, platform string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/sync/events", nil)
	if err != nil {
		cancel()
		t.Fatalf("new sse req: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(protocol.HeaderFairyClientPlatform, platform)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("connect mobile sse: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		t.Fatalf("mobile sse status=%d", resp.StatusCode)
	}
	// Read initial ": connected" comment line so the foreground lease is guaranteed written.
	reader := bufio.NewReader(resp.Body)
	if _, err := reader.ReadString('\n'); err != nil {
		resp.Body.Close()
		cancel()
		t.Fatalf("read mobile sse preamble: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, reader)
	}()
	return func() {
		cancel()
		<-done
	}
}

// AC-01: Push token lifecycle, validation, no raw token echo, multi-device, rotation,
// cross-account rebind, cross-user delete guard, unconfigured noop startup, and ALL 7 revocation paths.
func TestV30_E2E_AC01_PushTokenLifecycleAndAll7RevocationPaths(t *testing.T) {
	// 1. Unconfigured APNs starts cleanly in noop mode without errors.
	envNoop, ownerTokenNoop, _ := newV30TestEnv(t, nil, nil, nil)
	if envNoop.app.PushDispatcher.Enabled() {
		t.Fatalf("expected PushDispatcher disabled when APNs credentials are omitted")
	}
	tokA := strings.Repeat("a1", 32)
	resp, raw := v30RegisterPushToken(t, envNoop, ownerTokenNoop, protocol.RegisterPushTokenRequest{
		Platform:    string(protocol.PushPlatformIOS),
		PushToken:   tokA,
		Environment: string(protocol.PushEnvironmentProduction),
		Timezone:    "Asia/Shanghai",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register token noop status=%d body=%s", resp.StatusCode, string(raw))
	}
	if strings.Contains(string(raw), tokA) {
		t.Fatalf("push-token response MUST NOT echo raw push_token: %s", string(raw))
	}
	stResp := decodeEnvelope[protocol.PushTokenStatusResponse](t, raw).Data
	if !stResp.OK || stResp.Platform != "ios" || stResp.Environment != "production" {
		t.Fatalf("unexpected push token status response: %+v", stResp)
	}

	// 2. Full lifecycle with real mock APNs configured.
	mockAPNs := newV30MockAPNs(t)
	apnsSender, enabled, err := push.NewAPNsSender(push.APNsConfig{
		KeyID:             "KEY1234567",
		TeamID:            "TEAM123456",
		BundleID:          "com.fairy.ios.test",
		PrivateKeyP8:      mockAPNs.privPEM,
		ProductionBaseURL: mockAPNs.server.URL,
		SandboxBaseURL:    mockAPNs.server.URL,
		HTTPClient:        mockAPNs.server.Client(),
	})
	if err != nil || !enabled {
		t.Fatalf("NewAPNsSender: enabled=%v err=%v", enabled, err)
	}

	env, ownerToken, _ := newV30TestEnv(t, nil, func(c *config.Config) {
		c.APNsBundleID = "com.fairy.ios.test"
	}, func(o *app.Options) {
		o.PushSender = apnsSender
	})
	if !env.app.PushDispatcher.Enabled() {
		t.Fatalf("expected PushDispatcher enabled with APNsSender")
	}

	// Create User A and User B.
	_ = registerAndApproveUser(t, env, ownerToken, "alice-v30@fairy.test", "AlicePass123!")
	_ = registerAndApproveUser(t, env, ownerToken, "bob-v30@fairy.test", "BobPass123!")

	aliceSess1 := v30LoginAs(t, env, "alice-v30@fairy.test", "AlicePass123!", "alice-iphone-1", protocol.PlatformIOS)
	aliceSess2 := v30LoginAs(t, env, "alice-v30@fairy.test", "AlicePass123!", "alice-ipad-2", protocol.PlatformIOS)
	bobSess1 := v30LoginAs(t, env, "bob-v30@fairy.test", "BobPass123!", "bob-iphone-1", protocol.PlatformIOS)

	// Validation checks -> 400.
	badReqs := []protocol.RegisterPushTokenRequest{
		{Platform: "windows", PushToken: tokA, Environment: string(protocol.PushEnvironmentProduction)},
		{Platform: string(protocol.PushPlatformIOS), PushToken: "has space invalid token " + strings.Repeat("x", 32), Environment: string(protocol.PushEnvironmentProduction)},
		{Platform: string(protocol.PushPlatformIOS), PushToken: "short", Environment: string(protocol.PushEnvironmentProduction)},
		{Platform: string(protocol.PushPlatformIOS), PushToken: tokA, Environment: "staging"},
		{Platform: string(protocol.PushPlatformIOS), PushToken: tokA, Environment: string(protocol.PushEnvironmentProduction), QuietHoursEnabled: true, QuietStartHour: 22, QuietEndHour: 22},
		{Platform: string(protocol.PushPlatformIOS), PushToken: tokA, Environment: string(protocol.PushEnvironmentProduction), QuietStartHour: 25, QuietEndHour: 7},
		{Platform: string(protocol.PushPlatformIOS), PushToken: tokA, Environment: string(protocol.PushEnvironmentProduction), Timezone: "Mars/Olympus"},
		{Platform: string(protocol.PushPlatformIOS), PushToken: tokA, Environment: string(protocol.PushEnvironmentProduction), Timezone: "Local"},
		{Platform: string(protocol.PushPlatformIOS), PushToken: tokA, Environment: string(protocol.PushEnvironmentProduction), Timezone: "local"},
		{Platform: string(protocol.PushPlatformIOS), PushToken: tokA, Environment: string(protocol.PushEnvironmentProduction), Timezone: strings.Repeat("Asia/", 13) + "Shanghai"},
	}
	for i, br := range badReqs {
		r, b := v30RegisterPushToken(t, env, aliceSess1.AccessToken, br)
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("badReq[%d]: expected 400, got %d body=%s", i, r.StatusCode, string(b))
		}
	}

	// Register 2 devices for Alice (multi-device).
	tokAlice1 := strings.Repeat("11", 32)
	tokAlice1Rotated := strings.Repeat("12", 32)
	tokAlice2 := strings.Repeat("22", 32)

	resp, raw = v30RegisterPushToken(t, env, aliceSess1.AccessToken, protocol.RegisterPushTokenRequest{
		Platform:    string(protocol.PushPlatformIOS),
		PushToken:   tokAlice1,
		Environment: string(protocol.PushEnvironmentProduction),
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusOK || strings.Contains(string(raw), tokAlice1) {
		t.Fatalf("register alice device 1 failed or leaked token: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Rotation on same session replaces old token cleanly.
	resp, raw = v30RegisterPushToken(t, env, aliceSess1.AccessToken, protocol.RegisterPushTokenRequest{
		Platform:    string(protocol.PushPlatformIOS),
		PushToken:   tokAlice1Rotated,
		Environment: string(protocol.PushEnvironmentProduction),
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate alice token status=%d body=%s", resp.StatusCode, string(raw))
	}
	aliceTokens, _ := env.store.ListActivePushTokensByUserID(context.Background(), aliceSess1.User.ID)
	if len(aliceTokens) != 1 || aliceTokens[0].PushToken != tokAlice1Rotated {
		t.Fatalf("expected single rotated token, got %+v", aliceTokens)
	}

	// Register Alice's second device.
	resp, raw = v30RegisterPushToken(t, env, aliceSess2.AccessToken, protocol.RegisterPushTokenRequest{
		Platform:    string(protocol.PushPlatformIOS),
		PushToken:   tokAlice2,
		Environment: string(protocol.PushEnvironmentSandbox),
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register alice device 2 status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Cross-account rebind: Bob registers Alice's device 2 push token -> moves ownership to Bob.
	resp, raw = v30RegisterPushToken(t, env, bobSess1.AccessToken, protocol.RegisterPushTokenRequest{
		Platform:    string(protocol.PushPlatformIOS),
		PushToken:   tokAlice2,
		Environment: string(protocol.PushEnvironmentSandbox),
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cross-account rebind status=%d body=%s", resp.StatusCode, string(raw))
	}
	aliceTokens, _ = env.store.ListActivePushTokensByUserID(context.Background(), aliceSess1.User.ID)
	bobTokens, _ := env.store.ListActivePushTokensByUserID(context.Background(), bobSess1.User.ID)
	if len(aliceTokens) != 1 || len(bobTokens) != 1 || bobTokens[0].PushToken != tokAlice2 {
		t.Fatalf("cross-account rebind failed: alice=%d bob=%d", len(aliceTokens), len(bobTokens))
	}

	// Cross-user delete guard: Alice tries to DELETE Bob's push_token -> Bob still has it.
	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/devices/push-token", aliceSess1.AccessToken, protocol.DeletePushTokenRequest{
		Platform:  string(protocol.PushPlatformIOS),
		PushToken: tokAlice2,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete push-token status=%d", resp.StatusCode)
	}
	bobTokens, _ = env.store.ListActivePushTokensByUserID(context.Background(), bobSess1.User.ID)
	if len(bobTokens) != 1 {
		t.Fatalf("cross-user delete MUST NOT delete Bob's token")
	}

	// --- Verify ALL 7 Revocation Paths clear push tokens & yield 0 push deliveries ---
	assertZeroDeliveries := func(label, userID string) {
		t.Helper()
		toks, err := env.store.ListActivePushTokensByUserID(context.Background(), userID)
		if err != nil {
			t.Fatalf("%s: list tokens: %v", label, err)
		}
		if len(toks) != 0 {
			t.Fatalf("%s: expected 0 active push tokens, got %d", label, len(toks))
		}
		mockAPNs.resetRequests()
		env.app.PushDispatcher.NotifyRunFinished(userID, "bot-1", "Fairy", "run-"+label, "msg-1", "hello")
		v30WaitPushIdle(t, env)
		if got := len(mockAPNs.snapshotRequests()); got != 0 {
			t.Fatalf("%s: expected 0 APNs deliveries after revocation, got %d", label, got)
		}
	}

	// Path 1: Logout with refresh_token
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/auth/logout", aliceSess1.AccessToken, protocol.LogoutRequest{
		RefreshToken: aliceSess1.RefreshToken,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("path 1 logout status=%d", resp.StatusCode)
	}
	assertZeroDeliveries("logout_refresh_token", aliceSess1.User.ID)

	// Path 2: Logout via JWT session_id (no refresh_token body)
	s2 := v30LoginAs(t, env, "alice-v30@fairy.test", "AlicePass123!", "alice-p2", protocol.PlatformIOS)
	resp, _ = v30RegisterPushToken(t, env, s2.AccessToken, protocol.RegisterPushTokenRequest{
		Platform: string(protocol.PushPlatformIOS), PushToken: strings.Repeat("2a", 32), Environment: string(protocol.PushEnvironmentProduction),
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("path 2 register status=%d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/auth/logout", s2.AccessToken, protocol.LogoutRequest{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("path 2 jwt logout status=%d", resp.StatusCode)
	}
	assertZeroDeliveries("logout_jwt_session", s2.User.ID)

	// Path 3: LogoutAll
	s3a := v30LoginAs(t, env, "alice-v30@fairy.test", "AlicePass123!", "alice-p3a", protocol.PlatformIOS)
	s3b := v30LoginAs(t, env, "alice-v30@fairy.test", "AlicePass123!", "alice-p3b", protocol.PlatformIOS)
	_, _ = v30RegisterPushToken(t, env, s3a.AccessToken, protocol.RegisterPushTokenRequest{
		Platform: string(protocol.PushPlatformIOS), PushToken: strings.Repeat("3a", 32), Environment: string(protocol.PushEnvironmentProduction),
	})
	_, _ = v30RegisterPushToken(t, env, s3b.AccessToken, protocol.RegisterPushTokenRequest{
		Platform: string(protocol.PushPlatformIOS), PushToken: strings.Repeat("3b", 32), Environment: string(protocol.PushEnvironmentProduction),
	})
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/auth/logout-all", s3a.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("path 3 logout-all status=%d", resp.StatusCode)
	}
	assertZeroDeliveries("logout_all", s3a.User.ID)

	// Path 4: ChangePassword (keeps current session's token, revokes other session's token!)
	s4Keep := v30LoginAs(t, env, "alice-v30@fairy.test", "AlicePass123!", "alice-p4-keep", protocol.PlatformIOS)
	s4Drop := v30LoginAs(t, env, "alice-v30@fairy.test", "AlicePass123!", "alice-p4-drop", protocol.PlatformIOS)
	tokKeep := strings.Repeat("4a", 32)
	tokDrop := strings.Repeat("4b", 32)
	_, _ = v30RegisterPushToken(t, env, s4Keep.AccessToken, protocol.RegisterPushTokenRequest{
		Platform: string(protocol.PushPlatformIOS), PushToken: tokKeep, Environment: string(protocol.PushEnvironmentProduction),
	})
	_, _ = v30RegisterPushToken(t, env, s4Drop.AccessToken, protocol.RegisterPushTokenRequest{
		Platform: string(protocol.PushPlatformIOS), PushToken: tokDrop, Environment: string(protocol.PushEnvironmentProduction),
	})
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/change-password", s4Keep.AccessToken, protocol.ChangePasswordRequest{
		CurrentPassword: "AlicePass123!",
		NewPassword:     "AlicePass456!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("path 4 change-password status=%d body=%s", resp.StatusCode, string(raw))
	}
	remToks, _ := env.store.ListActivePushTokensByUserID(context.Background(), s4Keep.User.ID)
	if len(remToks) != 1 || remToks[0].PushToken != tokKeep {
		t.Fatalf("path 4 change-password must keep current session token and revoke other session, got %+v", remToks)
	}

	// Path 5: ResetPassword (via admin reset-code + /v1/auth/reset-password -> revokes ALL sessions & tokens)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+s4Keep.User.ID+"/reset-code", ownerToken, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("path 5 generate reset-code status=%d body=%s", resp.StatusCode, string(raw))
	}
	resetCode := decodeEnvelope[protocol.AdminGenerateResetCodeResponse](t, raw).Data.Code
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/reset-password", "", protocol.ResetPasswordRequest{
		Email:       "alice-v30@fairy.test",
		Code:        resetCode,
		NewPassword: "AliceReset789!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("path 5 reset-password status=%d body=%s", resp.StatusCode, string(raw))
	}
	assertZeroDeliveries("reset_password", s4Keep.User.ID)

	// Path 6: Admin DisableUser
	s6 := v30LoginAs(t, env, "alice-v30@fairy.test", "AliceReset789!", "alice-p6", protocol.PlatformIOS)
	_, _ = v30RegisterPushToken(t, env, s6.AccessToken, protocol.RegisterPushTokenRequest{
		Platform: string(protocol.PushPlatformIOS), PushToken: strings.Repeat("6a", 32), Environment: string(protocol.PushEnvironmentProduction),
	})
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+s6.User.ID+"/disable", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("path 6 admin disable status=%d body=%s", resp.StatusCode, string(raw))
	}
	assertZeroDeliveries("admin_disable_user", s6.User.ID)

	// Path 7: Admin RejectUser (register pending user, seed push token in store to verify RejectUser deletes it in-tx)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "pending-reject-v30@fairy.test",
		Password: "PendingPass123!",
		Nickname: "PendingV30",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register pending user status=%d body=%s", resp.StatusCode, string(raw))
	}
	pendingUser := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User
	_ = v30LoginAs(t, env, "pending-reject-v30@fairy.test", "PendingPass123!", "pend-ios", protocol.PlatformIOS)
	now := time.Now().UTC()
	_, err = env.store.UpsertPushToken(context.Background(), store.UserPushToken{
		ID:          "pt-pending-reject",
		UserID:      pendingUser.ID,
		SessionID:   "sess-pending",
		Platform:    string(protocol.PushPlatformIOS),
		DeviceID:    "pend-ios",
		PushToken:   strings.Repeat("7a", 32),
		Environment: string(protocol.PushEnvironmentProduction),
		Timezone:    "UTC",
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	if err != nil {
		t.Fatalf("seed pending push token: %v", err)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+pendingUser.ID+"/reject", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("path 7 admin reject status=%d body=%s", resp.StatusCode, string(raw))
	}
	assertZeroDeliveries("admin_reject_user", pendingUser.ID)
}

// AC-02 & AC-03: Real HTTP/2 ES256 APNs delivery for all 4 event types, silent NO_OUTPUT suppression,
// no duplicate run_finished on scheduled reminder, foreground SSE suppression, quiet hours,
// 410 Unregistered auto-cleanup, and strict body sanitization.
func TestV30_E2E_AC02_AC03_RealHTTP2APNs_Events_Suppression_QuietHours_410_AndSanitization(t *testing.T) {
	mockAPNs := newV30MockAPNs(t)
	apnsSender, enabled, err := push.NewAPNsSender(push.APNsConfig{
		KeyID:             "KEYAPNS001",
		TeamID:            "TEAMAPNS01",
		BundleID:          "com.fairy.mobile",
		PrivateKeyP8:      mockAPNs.privPEM,
		ProductionBaseURL: mockAPNs.server.URL,
		SandboxBaseURL:    mockAPNs.server.URL,
		HTTPClient:        mockAPNs.server.Client(),
	})
	if err != nil || !enabled {
		t.Fatalf("NewAPNsSender: enabled=%v err=%v", enabled, err)
	}

	var (
		turnMu    sync.Mutex
		turnPhase string
	)
	setPhase := func(p string) {
		turnMu.Lock()
		turnPhase = p
		turnMu.Unlock()
	}

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 {
			return llm.FakeStreamStep{Chunks: []string{"[]"}, StopReason: "end_turn"}
		}
		u := llm.TokenUsage{InputTokens: 40, OutputTokens: 20}
		turnMu.Lock()
		p := turnPhase
		turnMu.Unlock()

		switch p {
		case "run_finished":
			return llm.FakeStreamStep{
				Chunks:     []string{"<fairy_internal>secret</fairy_internal> 已完成分析 **关键结果**：token sk-live-secret1234567890abcdef 和 /Users/zane/private/key.pem 详情请打开应用查看完整报告内容"},
				Usage:      u,
				StopReason: "end_turn",
			}
		case "question":
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:   "call_v30_q1",
					Name: "ask_user_question",
					Arguments: json.RawMessage(`{
						"questions": [{
							"id": "q1",
							"prompt": "是否立即发送周报给团队成员？",
							"options": [{"id": "yes", "label": "立即发送"}, {"id": "no", "label": "稍后"}]
						}]
					}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case "approval":
			hasClipWrite := false
			for _, td := range req.Tools {
				if td.Name == "clipboard_write" {
					hasClipWrite = true
					break
				}
			}
			if !hasClipWrite {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "call_v30_toolsearch",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query": "clipboard write"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "call_v30_clip",
					Name:      "clipboard_write",
					Arguments: json.RawMessage(`{"text": "SECRET_CLIPBOARD_BODY_DO_NOT_LEAK"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case "schedule_alert":
			return llm.FakeStreamStep{
				Chunks:     []string{"定时提醒：下午三点产品评审会即将开始，请准备好演示文稿。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		case "schedule_silent":
			return llm.FakeStreamStep{
				Chunks:     []string{"<fairy_status>正在巡检</fairy_status><fairy_no_output/>"},
				Usage:      u,
				StopReason: "end_turn",
			}
		default:
			return llm.FakeStreamStep{
				Chunks:     []string{"前台与勿扰与410测试回复已完成。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}
	}

	env, ownerToken, bot := newV30TestEnv(t, fp, func(c *config.Config) {
		c.APNsBundleID = "com.fairy.mobile"
	}, func(o *app.Options) {
		o.PushSender = apnsSender
	})

	// Log in 2 iOS sessions for owner so we can test foreground SSE suppression & quiet hours per device.
	iosSess1 := v30LoginAs(t, env, "owner@fairy.test", "OwnerPassword123!", "owner-iphone-1", protocol.PlatformIOS)
	iosSess2 := v30LoginAs(t, env, "owner@fairy.test", "OwnerPassword123!", "owner-ipad-2", protocol.PlatformIOS)
	tok1 := strings.Repeat("aa", 32)
	tok2 := strings.Repeat("bb", 32)

	resp, raw := v30RegisterPushToken(t, env, iosSess1.AccessToken, protocol.RegisterPushTokenRequest{
		Platform:    string(protocol.PushPlatformIOS),
		PushToken:   tok1,
		Environment: string(protocol.PushEnvironmentProduction),
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register tok1 status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Event 1: run_finished -> verify HTTP/2, real ES256 signature, sanitization <= 40 runes, zero secrets.
	setPhase("run_finished")
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, protocol.SendMessageRequest{
		Content: "帮我做个总结",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send msg 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	run1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID
	<-openLiveSSE(t, env.server.URL, ownerToken, run1)
	v30WaitPushIdle(t, env)

	reqs := mockAPNs.snapshotRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 APNs request for run_finished, got %d", len(reqs))
	}
	r1 := reqs[0]
	if r1.ProtoMajor != 2 {
		t.Fatalf("expected HTTP/2 (ProtoMajor=2), got %d", r1.ProtoMajor)
	}
	mockAPNs.verifyES256Bearer(t, r1.Authorization)
	if r1.Topic != "com.fairy.mobile" || r1.PushType != "alert" || r1.Priority != "10" {
		t.Fatalf("unexpected APNs headers: topic=%q type=%q prio=%q", r1.Topic, r1.PushType, r1.Priority)
	}
	if r1.EventType != push.EventRunFinished || r1.BotID != bot.ID || r1.MessageID == "" {
		t.Fatalf("unexpected run_finished fairy payload: %+v", r1)
	}
	if utf8.RuneCountInString(r1.AlertBody) > 40 {
		t.Fatalf("alert body exceeded 40 runes (%d): %q", utf8.RuneCountInString(r1.AlertBody), r1.AlertBody)
	}
	if strings.Contains(r1.AlertBody, "sk-live") || strings.Contains(r1.AlertBody, "fairy_internal") || strings.Contains(r1.AlertBody, "**") {
		t.Fatalf("alert body was not properly sanitized: %q", r1.AlertBody)
	}

	// Event 2: question_required
	setPhase("question")
	mockAPNs.resetRequests()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, protocol.SendMessageRequest{
		Content: "准备周报",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send msg 2 status=%d body=%s", resp.StatusCode, string(raw))
	}
	run2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID
	<-openLiveSSE(t, env.server.URL, ownerToken, run2)
	v30WaitPushIdle(t, env)

	reqs = mockAPNs.snapshotRequests()
	if len(reqs) != 1 || reqs[0].EventType != push.EventQuestionRequired || reqs[0].QuestionID == "" {
		t.Fatalf("expected 1 question_required push, got %+v", reqs)
	}
	if reqs[0].Expiration == "" {
		t.Fatalf("expected question expiration header, got exp=%q", reqs[0].Expiration)
	}
	// Cancel the pending question cleanly and drain any resumed run before next turn.
	setPhase("default")
	cResp, cRaw := env.doJSON(t, http.MethodPost, "/v1/questions/"+reqs[0].QuestionID+"/cancel", ownerToken, nil)
	if cResp.StatusCode == http.StatusOK {
		if qRun := decodeEnvelope[protocol.QuestionDecisionResponse](t, cRaw).Data.RunID; qRun != "" {
			<-openLiveSSE(t, env.server.URL, ownerToken, qRun)
		}
	}
	v30WaitPushIdle(t, env)

	// Event 3: approval_required (connect a tiered desktop so clipboard_write triggers approval)
	_ = dialV24BClientWS(t, env.server.URL, ownerToken, "mac-apns-1", fullClientCaps(protocol.ClientPermissionTiered))
	setPhase("approval")
	mockAPNs.resetRequests()
	resp, raw = doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, map[string]string{
		protocol.HeaderFairyClientInstanceID: "mac-apns-1",
	}, protocol.SendMessageRequest{Content: "写入剪贴板"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send msg 3 status=%d body=%s", resp.StatusCode, string(raw))
	}
	run3 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID
	<-openLiveSSE(t, env.server.URL, ownerToken, run3)
	v30WaitPushIdle(t, env)

	reqs = mockAPNs.snapshotRequests()
	if len(reqs) != 1 || reqs[0].EventType != push.EventApprovalRequired || reqs[0].ApprovalID == "" {
		t.Fatalf("expected 1 approval_required push, got %+v", reqs)
	}
	if reqs[0].Category != push.CategoryApproval || reqs[0].Expiration == "" {
		t.Fatalf("expected approval category and expiration header, got cat=%q exp=%q", reqs[0].Category, reqs[0].Expiration)
	}
	if strings.Contains(string(reqs[0].RawBody), "SECRET_CLIPBOARD_BODY_DO_NOT_LEAK") {
		t.Fatalf("approval push MUST NOT leak tool arguments/secrets: %s", string(reqs[0].RawBody))
	}
	// Cancel the pending approval and drain its resumed run so bot lock is free for scheduler.
	setPhase("default")
	cResp, cRaw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+reqs[0].ApprovalID+"/cancel", ownerToken, nil)
	if cResp.StatusCode == http.StatusOK {
		if aRun := decodeEnvelope[protocol.ApprovalDecisionResponse](t, cRaw).Data.RunID; aRun != "" {
			<-openLiveSSE(t, env.server.URL, ownerToken, aRun)
		}
	}
	v30WaitPushIdle(t, env)

	// Event 4: schedule_triggered (must push schedule_triggered ONCE, NOT double-push run_finished)
	// AND Event 5: silent monitor NO_OUTPUT (must emit 0 pushes!)
	clk := newV23Clock(time.Date(2026, 8, 1, 1, 0, 0, 0, time.UTC))
	env.app.SchedulerSvc.SetClock(clk)

	fireAt1 := clk.Now().Add(1 * time.Minute)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/schedules", ownerToken, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "评审提醒",
		Kind:        protocol.ScheduleKindOnce,
		RunAt:       &fireAt1,
		Timezone:    "UTC",
		Instruction: "提醒我下午三点产品评审会",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create always schedule status=%d body=%s", resp.StatusCode, string(raw))
	}

	setPhase("schedule_alert")
	mockAPNs.resetRequests()
	clk.Advance(2 * time.Minute)
	if err := env.app.SchedulerSvc.Tick(context.Background()); err != nil {
		t.Fatalf("scheduler tick 1: %v", err)
	}
	v30WaitPushIdle(t, env)
	reqs = mockAPNs.snapshotRequests()
	if len(reqs) != 1 || reqs[0].EventType != push.EventScheduleTriggered {
		t.Fatalf("expected exactly 1 schedule_triggered push (no duplicate run_finished), got %d: %+v", len(reqs), reqs)
	}

	// Silent NO_OUTPUT monitor -> 0 pushes
	fireAt2 := clk.Now().Add(1 * time.Minute)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/schedules", ownerToken, map[string]any{
		"bot_id":              bot.ID,
		"title":               "静默监控",
		"kind":                protocol.ScheduleKindOnce,
		"run_at":              fireAt2,
		"timezone":            "UTC",
		"instruction":         "检查是否有异常，没有则静默",
		"silent_if_no_change": true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create silent schedule status=%d body=%s", resp.StatusCode, string(raw))
	}
	setPhase("schedule_silent")
	mockAPNs.resetRequests()
	clk.Advance(2 * time.Minute)
	if err := env.app.SchedulerSvc.Tick(context.Background()); err != nil {
		t.Fatalf("scheduler tick 2: %v", err)
	}
	v30WaitPushIdle(t, env)
	if got := len(mockAPNs.snapshotRequests()); got != 0 {
		t.Fatalf("NO_OUTPUT silent monitor MUST emit 0 pushes, got %d", got)
	}
	setPhase("default")

	// Foreground mobile SSE suppression: register second iOS session, open foreground SSE on session 1.
	resp, raw = v30RegisterPushToken(t, env, iosSess2.AccessToken, protocol.RegisterPushTokenRequest{
		Platform:    string(protocol.PushPlatformIOS),
		PushToken:   tok2,
		Environment: string(protocol.PushEnvironmentProduction),
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register tok2 status=%d body=%s", resp.StatusCode, string(raw))
	}

	closeSSE := v30StartMobileSSE(t, env.server.URL, iosSess1.AccessToken, "ios")
	mockAPNs.resetRequests()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, protocol.SendMessageRequest{
		Content: "测试前台 SSE 抑制",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send msg fg status=%d body=%s", resp.StatusCode, string(raw))
	}
	<-openLiveSSE(t, env.server.URL, ownerToken, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)
	v30WaitPushIdle(t, env)

	reqs = mockAPNs.snapshotRequests()
	if len(reqs) != 1 || reqs[0].DeviceToken != tok2 {
		t.Fatalf("expected foreground iosSess1 suppressed and background iosSess2 delivered, got %+v", reqs)
	}
	closeSSE()

	// Quiet hours suppression on tok2 covering the current UTC hour -> only tok1 gets push.
	nowHour := time.Now().UTC().Hour()
	resp, raw = v30RegisterPushToken(t, env, iosSess2.AccessToken, protocol.RegisterPushTokenRequest{
		Platform:          string(protocol.PushPlatformIOS),
		PushToken:         tok2,
		Environment:       string(protocol.PushEnvironmentProduction),
		QuietHoursEnabled: true,
		QuietStartHour:    nowHour,
		QuietEndHour:      (nowHour + 2) % 24,
		Timezone:          "UTC",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update tok2 quiet hours status=%d body=%s", resp.StatusCode, string(raw))
	}
	mockAPNs.resetRequests()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, protocol.SendMessageRequest{
		Content: "测试静默时段",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send msg quiet status=%d body=%s", resp.StatusCode, string(raw))
	}
	<-openLiveSSE(t, env.server.URL, ownerToken, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)
	v30WaitPushIdle(t, env)
	reqs = mockAPNs.snapshotRequests()
	if len(reqs) != 1 || reqs[0].DeviceToken != tok1 {
		t.Fatalf("expected quiet-hours tok2 suppressed and tok1 delivered, got %+v", reqs)
	}

	// 410 Unregistered auto-cleanup on tok1.
	mockAPNs.setTokenResponse(tok1, http.StatusGone, "Unregistered")
	mockAPNs.resetRequests()
	env.app.PushDispatcher.NotifyRunFinished(iosSess1.User.ID, bot.ID, bot.Name, "run-410", "msg-410", "触发410清理")
	v30WaitPushIdle(t, env)
	if len(mockAPNs.snapshotRequests()) != 1 {
		t.Fatalf("expected 1 attempt before 410 cleanup")
	}

	// Verify tok1 was deleted from store while tok2 remains.
	rem, _ := env.store.ListActivePushTokensByUserID(context.Background(), iosSess1.User.ID)
	if len(rem) != 1 || rem[0].PushToken != tok2 {
		t.Fatalf("expected 410 Unregistered to auto-delete tok1 and keep tok2, got %+v", rem)
	}
}

// AC-04: Full app HTTP E2E for mobile OAuth callback (custom scheme, Universal Link,
// Open Redirect guard, cancel oauth_denied, and desktop static HTML fallback).
func TestV30_E2E_AC04_MobileOAuthCallbackAndOpenRedirectGuard(t *testing.T) {
	oauthProvider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "secret-oauth-access-token",
				"refresh_token": "secret-oauth-refresh-token",
				"expires_in":    3600,
				"scope":         "read",
			})
		case "/mcp":
			w.Header().Set("Content-Type", "application/json")
			var req struct {
				JSONRPC string `json:"jsonrpc"`
				ID      any    `json:"id"`
				Method  string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"protocolVersion": "2025-03-26",
						"capabilities":    map[string]any{"tools": map[string]any{}},
						"serverInfo":      map[string]any{"name": "mock-mcp", "version": "1.0"},
					},
				})
			case "tools/list":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"tools": []any{}},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer oauthProvider.Close()

	universalLink := "https://app.fairy.example/oauth/callback"
	env, ownerToken, _ := newV30TestEnv(t, nil, func(c *config.Config) {
		c.MobileUniversalLinkCallback = universalLink
	}, func(o *app.Options) {
		o.ConnectorOAuthHTTP = oauthProvider.Client()
		o.ConnectorMCPSafety = &connector.MCPSafetyOverride{
			AllowInsecureHTTP:    true,
			AllowPrivateForTests: true,
			HTTPClient:           oauthProvider.Client(),
		}
	})

	// Create a manual OAuth connector app pointing at our local mock OAuth + MCP provider.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/oauth-apps", ownerToken, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:                "Test Calendar",
		Description:         "Mobile OAuth E2E",
		MCPEndpointURL:      oauthProvider.URL + "/mcp",
		AllowPrivateIP:      true,
		ConfigMode:          protocol.OAuthConfigModeManual,
		ManualClientID:      "client-123",
		ManualClientSecret:  "secret-456",
		ManualAuthEndpoint:  oauthProvider.URL + "/authorize",
		ManualTokenEndpoint: oauthProvider.URL + "/token",
		ManualScopes:        []string{"read"},
		IsEnabled:           protocol.BoolPtr(true),
	})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("create oauth app status=%d body=%s", resp.StatusCode, string(raw))
	}
	appDTO := decodeEnvelope[protocol.AdminOAuthConnectorAppDTO](t, raw).Data

	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Open Redirect attempts MUST return 400.
	badRedirects := []string{
		"https://evil.com/callback",
		"fairy://evil/callback",
		universalLink + "?injected=1",
		"javascript:alert(1)",
	}
	for _, bad := range badRedirects {
		r, b := env.doJSON(t, http.MethodPost, "/v1/connectors/oauth/"+appDTO.ID+"/start", ownerToken, protocol.StartOAuthRequest{
			ClientPlatform: "ios",
			ReturnScheme:   bad,
		})
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for open redirect %q, got %d body=%s", bad, r.StatusCode, string(b))
		}
	}

	// 2. iOS custom scheme happy path -> 302 with safe query params & security headers.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/connectors/oauth/"+appDTO.ID+"/start", ownerToken, protocol.StartOAuthRequest{
		ClientPlatform: "ios",
		ReturnScheme:   "fairy://oauth/callback",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("oauth start ios status=%d body=%s", resp.StatusCode, string(raw))
	}
	authURLStr := decodeEnvelope[protocol.StartOAuthResponse](t, raw).Data.AuthorizeURL
	parsedAuth, err := url.Parse(authURLStr)
	if err != nil {
		t.Fatalf("parse auth url: %v", err)
	}
	stateVal := parsedAuth.Query().Get("state")

	cbResp, err := noRedirectClient.Get(env.server.URL + "/v1/oauth/callback?code=provider_code_secret&state=" + url.QueryEscape(stateVal))
	if err != nil {
		t.Fatalf("oauth callback ios: %v", err)
	}
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302, got %d", cbResp.StatusCode)
	}
	loc := cbResp.Header.Get("Location")
	if !strings.HasPrefix(loc, "fairy://oauth/callback?") {
		t.Fatalf("unexpected Location %q", loc)
	}
	if strings.Contains(loc, "provider_code_secret") || strings.Contains(loc, stateVal) || strings.Contains(loc, "secret-oauth") {
		t.Fatalf("Location leaked sensitive parameter: %q", loc)
	}
	if cbResp.Header.Get("Cache-Control") != "no-store" || cbResp.Header.Get("Referrer-Policy") != "no-referrer" || cbResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers on 302: cc=%q rp=%q xcto=%q",
			cbResp.Header.Get("Cache-Control"), cbResp.Header.Get("Referrer-Policy"), cbResp.Header.Get("X-Content-Type-Options"))
	}

	// 3. Universal Link cancel flow -> 302 with fixed error_code=oauth_denied, no error_description leak, state consumed.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/connectors/oauth/"+appDTO.ID+"/start", ownerToken, protocol.StartOAuthRequest{
		ClientPlatform: "ios",
		ReturnScheme:   universalLink,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("oauth start ul status=%d body=%s", resp.StatusCode, string(raw))
	}
	parsedUL, _ := url.Parse(decodeEnvelope[protocol.StartOAuthResponse](t, raw).Data.AuthorizeURL)
	ulState := parsedUL.Query().Get("state")

	cbCancel, err := noRedirectClient.Get(env.server.URL + "/v1/oauth/callback?error=access_denied&error_description=INTERNAL_SECRET_DESC&state=" + url.QueryEscape(ulState))
	if err != nil {
		t.Fatalf("oauth callback cancel: %v", err)
	}
	cbCancel.Body.Close()
	if cbCancel.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 on cancel, got %d", cbCancel.StatusCode)
	}
	cancelLoc := cbCancel.Header.Get("Location")
	if !strings.HasPrefix(cancelLoc, universalLink+"?") || !strings.Contains(cancelLoc, "status=error") || !strings.Contains(cancelLoc, "error_code=oauth_denied") {
		t.Fatalf("unexpected cancel Location: %q", cancelLoc)
	}
	if strings.Contains(cancelLoc, "INTERNAL_SECRET_DESC") {
		t.Fatalf("cancel Location leaked error_description: %q", cancelLoc)
	}

	// Replay of consumed cancel state MUST fail (not 302).
	cbReplay, err := noRedirectClient.Get(env.server.URL + "/v1/oauth/callback?code=replayed&state=" + url.QueryEscape(ulState))
	if err != nil {
		t.Fatalf("oauth callback replay: %v", err)
	}
	cbReplay.Body.Close()
	if cbReplay.StatusCode == http.StatusFound {
		t.Fatalf("replayed state MUST NOT succeed with 302")
	}

	// 4. Desktop OAuth flow remains 200 HTML unchanged.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/connectors/oauth/"+appDTO.ID+"/start", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("oauth start desktop status=%d body=%s", resp.StatusCode, string(raw))
	}
	parsedDesk, _ := url.Parse(decodeEnvelope[protocol.StartOAuthResponse](t, raw).Data.AuthorizeURL)
	deskState := parsedDesk.Query().Get("state")

	cbDesk, err := noRedirectClient.Get(env.server.URL + "/v1/oauth/callback?code=desk_code&state=" + url.QueryEscape(deskState))
	if err != nil {
		t.Fatalf("oauth callback desktop: %v", err)
	}
	deskBody, _ := io.ReadAll(cbDesk.Body)
	cbDesk.Body.Close()
	if cbDesk.StatusCode != http.StatusOK || !strings.Contains(cbDesk.Header.Get("Content-Type"), "text/html") || !strings.Contains(string(deskBody), "<html") {
		t.Fatalf("expected desktop 200 HTML, got status=%d ct=%q", cbDesk.StatusCode, cbDesk.Header.Get("Content-Type"))
	}
}

// AC-05: Device discovery and S1–S6 cross-device routing matrix (desktop backward compat,
// cloud-only "none", strict explicit target + offline no-drift + cross-user guard,
// 1-desktop auto-bridge, multi-desktop refusal with DesktopSelectionRequired, 0-desktop cloud-only).
func TestV30_E2E_AC05_DeviceDiscoveryAndCrossDeviceRoutingS1ToS6(t *testing.T) {
	var (
		mu             sync.Mutex
		lastSysDynamic string
		lastToolResult string
		turnPhase      int
	)
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		u := llm.TokenUsage{InputTokens: 20, OutputTokens: 10}
		mu.Lock()
		lastSysDynamic = req.SystemDynamic
		hasClipRead := false
		for _, td := range req.Tools {
			if td.Name == "clipboard_read" {
				hasClipRead = true
				break
			}
		}
		if len(req.Messages) > 0 {
			last := req.Messages[len(req.Messages)-1]
			if last.Role == llm.RoleTool && last.ToolResult != nil && last.ToolResult.Name == "clipboard_read" {
				lastToolResult = last.ToolResult.Content
				turnPhase = 0
				mu.Unlock()
				return llm.FakeStreamStep{
					Chunks:     []string{"OK"},
					Usage:      u,
					StopReason: "end_turn",
				}
			}
		}
		phase := turnPhase
		if !hasClipRead && phase == 0 {
			turnPhase = 1
			mu.Unlock()
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "s_ts_" + time.Now().Format("150405.000000000"),
					Name:      "tool_search",
					Arguments: json.RawMessage(`{"query": "clipboard read"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		}
		turnPhase = 2
		mu.Unlock()
		return llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{{
				ID:        "s_cr_" + time.Now().Format("150405.000000000"),
				Name:      "clipboard_read",
				Arguments: json.RawMessage(`{}`),
			}},
			Usage:      u,
			StopReason: "tool_use",
		}
	}

	env, ownerToken, bot := newV30TestEnv(t, fp, nil, nil)
	otherToken := registerAndApproveUser(t, env, ownerToken, "other-r@fairy.test", "OtherPass123!")

	sendAndFinish := func(headers map[string]string, reqBody protocol.SendMessageRequest) (protocol.SendMessageResponse, string, string) {
		t.Helper()
		mu.Lock()
		turnPhase = 0
		lastToolResult = ""
		lastSysDynamic = ""
		mu.Unlock()

		resp, raw := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, headers, reqBody)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("send msg status=%d body=%s", resp.StatusCode, string(raw))
		}
		out := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
		<-openLiveSSE(t, env.server.URL, ownerToken, out.RunID)
		mu.Lock()
		dyn := lastSysDynamic
		tr := lastToolResult
		mu.Unlock()
		return out, dyn, tr
	}

	startClipboardResponder := func(conn *websocket.Conn, reply string, counter *atomic.Int32) {
		go func() {
			for {
				_, raw, err := conn.Read(context.Background())
				if err != nil {
					return
				}
				var f protocol.WSClientEnvelope
				if json.Unmarshal(raw, &f) != nil || f.Type != protocol.WSMsgToolInvoke {
					continue
				}
				counter.Add(1)
				var inv protocol.WSToolInvokePayload
				_ = json.Unmarshal(f.Payload, &inv)
				resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
					CallID:   inv.CallID,
					ToolName: inv.ToolName,
					OK:       true,
					Content:  reply,
				})
				outFrame, _ := json.Marshal(protocol.WSClientEnvelope{
					Type:    protocol.WSMsgToolResult,
					CallID:  inv.CallID,
					Payload: resRaw,
				})
				_ = conn.Write(context.Background(), websocket.MessageText, outFrame)
			}
		}()
	}

	// S6: 0 online desktops -> mobile empty header -> cloud-only, DesktopSelectionRequired=false, OnlineDesktopCount=0.
	s6, _, tr6 := sendAndFinish(nil, protocol.SendMessageRequest{Content: "S6 零桌面测试"})
	if s6.DesktopSelectionRequired || s6.OnlineDesktopCount != 0 {
		t.Fatalf("S6 mismatch: %+v", s6)
	}
	if !strings.Contains(tr6, "offline") {
		t.Fatalf("S6 cloud-only expected offline error from clipboard_read, got %q", tr6)
	}

	// Connect 1 desktop for owner and 1 desktop for other user.
	var mac1Calls, imac2Calls, otherCalls atomic.Int32
	caps1 := fullClientCaps(protocol.ClientPermissionTiered)
	caps1.DeviceName = "公司 MacBook Pro"
	caps1.AuthorizedDirAliases = []string{"TopSecretDirAlias"}
	conn1 := dialV24BClientWS(t, env.server.URL, ownerToken, "mac-s-1", caps1)
	defer conn1.Close(websocket.StatusNormalClosure, "done")
	startClipboardResponder(conn1, "FROM_MAC_S_1", &mac1Calls)

	capsOther := fullClientCaps(protocol.ClientPermissionTiered)
	capsOther.DeviceName = "别人的电脑"
	connOther := dialV24BClientWS(t, env.server.URL, otherToken, "other-mac-99", capsOther)
	defer connOther.Close(websocket.StatusNormalClosure, "done")
	startClipboardResponder(connOther, "FROM_OTHER_USER", &otherCalls)

	// Verify GET /v1/client-tools/devices returns only owner's 1 desktop.
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/client-tools/devices", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list devices status=%d body=%s", resp.StatusCode, string(raw))
	}
	devResp := decodeEnvelope[protocol.ListClientDevicesResponse](t, raw).Data
	if len(devResp.Devices) != 1 || devResp.Devices[0].InstanceID != "mac-s-1" || devResp.Devices[0].DeviceName != "公司 MacBook Pro" {
		t.Fatalf("unexpected devices list: %+v", devResp.Devices)
	}

	// S1: Desktop backward compatibility (X-Fairy-Client-Instance-ID header).
	s1, _, tr1 := sendAndFinish(map[string]string{
		protocol.HeaderFairyClientInstanceID: "mac-s-1",
	}, protocol.SendMessageRequest{Content: "S1 桌面本地"})
	if s1.DesktopSelectionRequired || !strings.Contains(tr1, "FROM_MAC_S_1") {
		t.Fatalf("S1 expected desktop bridged to mac-s-1, resp=%+v tr=%q", s1, tr1)
	}

	// S2: target_client_instance_id="none" -> strictly cloud-only even with 1 desktop online.
	beforeS2 := mac1Calls.Load()
	s2, _, tr2 := sendAndFinish(nil, protocol.SendMessageRequest{
		Content:                "S2 强制纯云端",
		TargetClientInstanceID: "none",
	})
	if s2.DesktopSelectionRequired || mac1Calls.Load() != beforeS2 || !strings.Contains(tr2, "offline") {
		t.Fatalf("S2 expected cloud-only with zero WS invokes, resp=%+v tr=%q", s2, tr2)
	}

	// S4: Mobile empty header + 1 online desktop -> auto-bridge!
	s4, _, tr4 := sendAndFinish(nil, protocol.SendMessageRequest{Content: "S4 手机单桌面自动桥接"})
	if s4.DesktopSelectionRequired || s4.OnlineDesktopCount != 1 || !strings.Contains(tr4, "FROM_MAC_S_1") {
		t.Fatalf("S4 expected auto-bridge to single desktop mac-s-1, resp=%+v tr=%q", s4, tr4)
	}

	// S3a: Explicit offline target -> refuses silent drift to mac-s-1, injects <desktop_routing_notice>.
	beforeS3a := mac1Calls.Load()
	s3Off, dyn3Off, tr3Off := sendAndFinish(nil, protocol.SendMessageRequest{
		Content:                "S3 离线目标",
		TargetClientInstanceID: "mac-offline-ghost",
	})
	if s3Off.DesktopSelectionRequired || mac1Calls.Load() != beforeS3a || !strings.Contains(tr3Off, "offline") {
		t.Fatalf("S3 offline target must NOT drift to mac-s-1, resp=%+v tr=%q", s3Off, tr3Off)
	}
	if !strings.Contains(dyn3Off, "<desktop_routing_notice>") {
		t.Fatalf("S3 offline target must inject <desktop_routing_notice>, got %q", dyn3Off)
	}

	// S3b: Cross-user target -> strictly refused (cloud-only + notice), never binds to other user's desktop.
	s3Cross, dyn3Cross, tr3Cross := sendAndFinish(nil, protocol.SendMessageRequest{
		Content:                "S3 跨用户目标",
		TargetClientInstanceID: "other-mac-99",
	})
	if s3Cross.DesktopSelectionRequired || otherCalls.Load() != 0 || !strings.Contains(tr3Cross, "offline") {
		t.Fatalf("S3 cross-user target MUST fail closed, resp=%+v otherCalls=%d tr=%q", s3Cross, otherCalls.Load(), tr3Cross)
	}
	if !strings.Contains(dyn3Cross, "<desktop_routing_notice>") || strings.Contains(dyn3Cross, "别人的电脑") {
		t.Fatalf("S3 cross-user notice leaked other user's device: %q", dyn3Cross)
	}

	// S5: Connect a 2nd online desktop for owner -> mobile empty header MUST refuse blind guess.
	caps2 := fullClientCaps(protocol.ClientPermissionTiered)
	caps2.DeviceName = "家里 iMac"
	conn2 := dialV24BClientWS(t, env.server.URL, ownerToken, "imac-s-2", caps2)
	defer conn2.Close(websocket.StatusNormalClosure, "done")
	startClipboardResponder(conn2, "FROM_IMAC_S_2", &imac2Calls)

	beforeS5Mac1 := mac1Calls.Load()
	s5, dyn5, tr5 := sendAndFinish(nil, protocol.SendMessageRequest{Content: "S5 多桌面未指定"})
	if !s5.DesktopSelectionRequired || s5.OnlineDesktopCount != 2 {
		t.Fatalf("S5 expected DesktopSelectionRequired=true OnlineDesktopCount=2, got %+v", s5)
	}
	if mac1Calls.Load() != beforeS5Mac1 || imac2Calls.Load() != 0 || !strings.Contains(tr5, "offline") {
		t.Fatalf("S5 multi-desktop ambiguous request MUST NOT blindly invoke any desktop, tr=%q", tr5)
	}
	if !strings.Contains(dyn5, "<desktop_routing_notice>") ||
		!strings.Contains(dyn5, "公司 MacBook Pro") ||
		!strings.Contains(dyn5, "家里 iMac") ||
		strings.Contains(dyn5, "TopSecretDirAlias") {
		t.Fatalf("S5 routing notice missing device names or leaked path/alias: %q", dyn5)
	}

	// S3c: Explicit target with 2 desktops online -> binds cleanly to imac-s-2.
	s3Hit, _, tr3Hit := sendAndFinish(nil, protocol.SendMessageRequest{
		Content:                "S3 显式指定家里 iMac",
		TargetClientInstanceID: "imac-s-2",
	})
	if s3Hit.DesktopSelectionRequired || !strings.Contains(tr3Hit, "FROM_IMAC_S_2") || imac2Calls.Load() != 1 {
		t.Fatalf("S3 explicit target imac-s-2 should bind cleanly, resp=%+v tr=%q imacCalls=%d", s3Hit, tr3Hit, imac2Calls.Load())
	}
}

// AC-06: Mobile-bridged client tool approval records TargetDeviceName & ClientInstanceID;
// concurrent dual-client (mobile + desktop) approve executes WS tool strictly ONCE;
// approval resume fails cleanly without drifting when target desktop goes offline.
func TestV30_E2E_AC06_MobileBridgedApproval_ConcurrentDualApproveOnce_AndOfflineNoDrift(t *testing.T) {
	var step atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 {
			return llm.FakeStreamStep{Chunks: []string{"[]"}, StopReason: "end_turn"}
		}
		u := llm.TokenUsage{InputTokens: 40, OutputTokens: 20}
		switch step.Add(1) {
		case 1:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "c_search_1",
					Name:      "tool_search",
					Arguments: json.RawMessage(`{"query": "clipboard write"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 2:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "c_clip_1",
					Name:      "clipboard_write",
					Arguments: json.RawMessage(`{"text": "hello from mobile"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 3:
			return llm.FakeStreamStep{
				Chunks:     []string{"已写入办公 MacBook 剪贴板！"},
				Usage:      u,
				StopReason: "end_turn",
			}
		case 4:
			// Second turn triggers another clipboard_write approval for offline no-drift test.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "c_clip_2",
					Name:      "clipboard_write",
					Arguments: json.RawMessage(`{"text": "second clip"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		default:
			return llm.FakeStreamStep{
				Chunks:     []string{"目标桌面已离线，未能写入。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}
	}

	env, ownerToken, bot := newV30TestEnv(t, fp, nil, nil)

	// Connect single desktop "mac-office-1" with DeviceName "办公 MacBook".
	capsOffice := fullClientCaps(protocol.ClientPermissionTiered)
	capsOffice.DeviceName = "办公 MacBook"
	connOffice := dialV24BClientWS(t, env.server.URL, ownerToken, "mac-office-1", capsOffice)

	var officeInvokeCount atomic.Int32
	wsDone := make(chan struct{})
	go func() {
		defer close(wsDone)
		for {
			_, raw, err := connOffice.Read(context.Background())
			if err != nil {
				return
			}
			var envFrame protocol.WSClientEnvelope
			if json.Unmarshal(raw, &envFrame) != nil {
				continue
			}
			if envFrame.Type != protocol.WSMsgToolInvoke {
				continue
			}
			officeInvokeCount.Add(1)
			// Brief delay so concurrent approve calls overlap while the first execution is in flight.
			time.Sleep(40 * time.Millisecond)
			var inv protocol.WSToolInvokePayload
			_ = json.Unmarshal(envFrame.Payload, &inv)
			resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
				CallID:     inv.CallID,
				ApprovalID: inv.ApprovalID,
				ToolName:   inv.ToolName,
				OK:         true,
				Summary:    "已写入剪贴板",
				Content:    "written",
			})
			outFrame, _ := json.Marshal(protocol.WSClientEnvelope{
				Type:    protocol.WSMsgToolResult,
				CallID:  inv.CallID,
				Payload: resRaw,
			})
			_ = connOffice.Write(context.Background(), websocket.MessageText, outFrame)
		}
	}()

	// 1. Mobile sends message WITHOUT X-Fairy-Client-Instance-ID -> auto-bridges to mac-office-1.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, protocol.SendMessageRequest{
		Content: "帮我复制 hello from mobile 到电脑剪贴板",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("mobile send status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	events1 := <-openLiveSSE(t, env.server.URL, ownerToken, send1.RunID)

	// Verify pending approval carries client_instance_id="mac-office-1" and target_device_name="办公 MacBook".
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/approvals?status=pending", ownerToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list approvals status=%d body=%s", resp.StatusCode, string(raw))
	}
	pendingList := decodeEnvelope[protocol.ListBotApprovalsResponse](t, raw).Data.Approvals
	if len(pendingList) != 1 {
		t.Fatalf("expected 1 pending approval, got %d (events=%+v, raw=%s)", len(pendingList), events1, string(raw))
	}
	ap1 := pendingList[0]
	if ap1.ClientInstanceID != "mac-office-1" || ap1.TargetDeviceName != "办公 MacBook" {
		t.Fatalf("expected ClientInstanceID=mac-office-1 TargetDeviceName=办公 MacBook, got inst=%q dev=%q",
			ap1.ClientInstanceID, ap1.TargetDeviceName)
	}

	// 2. Concurrent dual-client approve race (simulating iOS + Desktop clicking Approve simultaneously).
	startGate := make(chan struct{})
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	runIDs := make([]string, 2)
	for i := 0; i < 2; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			r, b := env.doJSON(t, http.MethodPost, "/v1/approvals/"+ap1.ID+"/approve", ownerToken, nil)
			statuses[idx] = r.StatusCode
			if r.StatusCode == http.StatusOK {
				runIDs[idx] = decodeEnvelope[protocol.ApprovalDecisionResponse](t, b).Data.RunID
			}
		}()
	}
	close(startGate)
	wg.Wait()

	// Wait for the resuming run (whichever caller returned a RunID) to finish.
	for _, rid := range runIDs {
		if rid != "" {
			<-openLiveSSE(t, env.server.URL, ownerToken, rid)
		}
	}
	if statuses[0] >= 500 || statuses[1] >= 500 {
		t.Fatalf("concurrent dual-client approve produced 5xx: %v", statuses)
	}
	if got := officeInvokeCount.Load(); got != 1 {
		t.Fatalf("concurrent dual-client approve MUST invoke desktop tool strictly ONCE, got %d", got)
	}

	// 3. Offline no-drift guarantee: create second pending approval bound to mac-office-1,
	// disconnect mac-office-1, connect a DIFFERENT desktop mac-home-2, then approve from mobile.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, protocol.SendMessageRequest{
		Content:                "再复制一次",
		TargetClientInstanceID: "mac-office-1",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("second send status=%d body=%s", resp.StatusCode, string(raw))
	}
	<-openLiveSSE(t, env.server.URL, ownerToken, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/approvals?status=pending", ownerToken, nil)
	pendingList = decodeEnvelope[protocol.ListBotApprovalsResponse](t, raw).Data.Approvals
	if len(pendingList) != 1 {
		t.Fatalf("expected 1 second pending approval, got %d", len(pendingList))
	}
	ap2 := pendingList[0]

	// Disconnect mac-office-1 and wait for presence removal.
	_ = connOffice.Close(websocket.StatusNormalClosure, "offline")
	<-wsDone
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := env.app.ClientToolsHub.GetPresence(context.Background(), bot.UserID, "mac-office-1")
		if rec == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Connect another desktop mac-home-2 and verify it NEVER receives tool_invoke when ap2 is approved.
	capsHome := fullClientCaps(protocol.ClientPermissionTiered)
	capsHome.DeviceName = "家里 Mac"
	connHome := dialV24BClientWS(t, env.server.URL, ownerToken, "mac-home-2", capsHome)
	defer connHome.Close(websocket.StatusNormalClosure, "done")

	var homeInvokeCount atomic.Int32
	go func() {
		for {
			_, raw, err := connHome.Read(context.Background())
			if err != nil {
				return
			}
			var envFrame protocol.WSClientEnvelope
			if json.Unmarshal(raw, &envFrame) == nil && envFrame.Type == protocol.WSMsgToolInvoke {
				homeInvokeCount.Add(1)
			}
		}
	}()

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+ap2.ID+"/approve", ownerToken, nil)
	if resp.StatusCode == http.StatusOK {
		if rid := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data.RunID; rid != "" {
			<-openLiveSSE(t, env.server.URL, ownerToken, rid)
		}
	}
	if homeInvokeCount.Load() != 0 {
		t.Fatalf("offline target approval MUST NEVER drift to mac-home-2, got %d invokes", homeInvokeCount.Load())
	}
	if officeInvokeCount.Load() != 1 {
		t.Fatalf("expected office invoke count to stay 1, got %d", officeInvokeCount.Load())
	}
}

// R1 Regression E2E (P1-1 + P1-2):
// 1. P1-1: POST /v1/auth/refresh atomically rebinds user_push_tokens.session_id so APNs delivery
//    continues seamlessly after token refresh AND subsequent logout cleanly deletes the push token.
// 2. P1-2: Unattended scheduled turn pausing in finalizeScheduledAwaitingApproval emits strictly
//    ONE APNs push with event_type="approval_required" (category="FAIRY_APPROVAL") and ZERO
//    schedule_triggered pushes.
func TestV30_E2E_R1Regression_RefreshRebindAndScheduledApprovalPush(t *testing.T) {
	ctx := context.Background()
	mockAPNs := newV30MockAPNs(t)
	apnsSender, enabled, err := push.NewAPNsSender(push.APNsConfig{
		KeyID:             "KEYR100001",
		TeamID:            "TEAMR10001",
		BundleID:          "com.fairy.mobile",
		PrivateKeyP8:      mockAPNs.privPEM,
		ProductionBaseURL: mockAPNs.server.URL,
		SandboxBaseURL:    mockAPNs.server.URL,
		HTTPClient:        mockAPNs.server.Client(),
	})
	if err != nil || !enabled {
		t.Fatalf("NewAPNsSender: enabled=%v err=%v", enabled, err)
	}

	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	var (
		phaseMu      sync.Mutex
		phase        = "chat_after_refresh"
		mailSendTool string
	)
	setPhase := func(p string) {
		phaseMu.Lock()
		phase = p
		phaseMu.Unlock()
	}
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 {
			return llm.FakeStreamStep{Chunks: []string{"{}"}}
		}
		phaseMu.Lock()
		cur := phase
		toolName := mailSendTool
		phaseMu.Unlock()
		switch cur {
		case "scheduled_approval":
			return llm.FakeStreamStep{
				Chunks: []string{"定时任务已准备好发送邮件，请确认："},
				ToolCalls: []llm.ToolCall{{
					ID:        "sched_r1_mail_send",
					Name:      toolName,
					Arguments: json.RawMessage(`{"to":"team@example.com","subject":"日报","body":"今日进度已整理"}`),
				}},
			}
		default:
			return llm.FakeStreamStep{Chunks: []string{"刷新会话后推送正常送达。"}}
		}
	}

	env, ownerToken, bot := newV30TestEnv(t, fp, func(c *config.Config) {
		c.APNsBundleID = "com.fairy.mobile"
	}, func(o *app.Options) {
		o.PushSender = apnsSender
		o.ConnectorOAuthHTTP = up.server.Client()
		o.ConnectorMCPSafety = &connector.MCPSafetyOverride{
			AllowInsecureHTTP:    true,
			AllowPrivateForTests: true,
			HTTPClient:           up.server.Client(),
		}
	})

	// Connect mock OAuth Mail connector so unattended scheduled write triggers a 2h approval card.
	apps := connectMockOAuthApps(t, env, ownerToken, up)
	phaseMu.Lock()
	mailSendTool = apps.MailSendTool
	phaseMu.Unlock()

	// --- Part 1 (P1-1): Register push token -> Refresh -> Push delivered -> Logout -> Physical delete ---
	iosSess := v30LoginAs(t, env, "owner@fairy.test", "OwnerPassword123!", "owner-iphone-r1", protocol.PlatformIOS)
	iosPushTok := strings.Repeat("77", 32)
	resp, raw := v30RegisterPushToken(t, env, iosSess.AccessToken, protocol.RegisterPushTokenRequest{
		Platform:    string(protocol.PushPlatformIOS),
		PushToken:   iosPushTok,
		Environment: string(protocol.PushEnvironmentProduction),
		Timezone:    "UTC",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register ios push token status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Rotate session via POST /v1/auth/refresh.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/refresh", "", protocol.RefreshRequest{
		RefreshToken: iosSess.RefreshToken,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", resp.StatusCode, string(raw))
	}
	refreshed := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	// Send chat message; APNs MUST still deliver to iosPushTok on the refreshed session!
	setPhase("chat_after_refresh")
	mockAPNs.resetRequests()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, protocol.SendMessageRequest{
		Content: "验证 refresh 后推送不中断",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send chat after refresh status=%d body=%s", resp.StatusCode, string(raw))
	}
	<-openLiveSSE(t, env.server.URL, ownerToken, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)
	v30WaitPushIdle(t, env)

	reqs := mockAPNs.snapshotRequests()
	if len(reqs) != 1 || reqs[0].DeviceToken != iosPushTok || reqs[0].EventType != push.EventRunFinished {
		t.Fatalf("P1-1 FAILED: expected 1 run_finished push to refreshed session token %s, got %+v", iosPushTok, reqs)
	}

	// --- Part 2 (P1-2): Unattended scheduled turn triggers write approval -> strictly 1 approval_required push ---
	clk := newV23Clock(time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC))
	env.app.SchedulerSvc.SetClock(clk)
	fireAt := clk.Now().Add(1 * time.Minute)
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/schedules", ownerToken, protocol.CreateScheduleRequest{
		BotID:       bot.ID,
		Title:       "定时发送日报",
		Kind:        protocol.ScheduleKindOnce,
		RunAt:       &fireAt,
		Timezone:    "UTC",
		Instruction: "把日报发给团队邮箱",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create approval schedule status=%d body=%s", resp.StatusCode, string(raw))
	}

	setPhase("scheduled_approval")
	mockAPNs.resetRequests()
	clk.Advance(2 * time.Minute)
	if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("scheduler tick for approval: %v", err)
	}
	v30WaitPushIdle(t, env)

	if up.gmailSendCount.Load() != 0 {
		t.Fatalf("scheduled write tool must not auto-execute without approval, got %d", up.gmailSendCount.Load())
	}
	reqs = mockAPNs.snapshotRequests()
	if len(reqs) != 1 {
		t.Fatalf("P1-2 FAILED: expected strictly 1 APNs push (approval_required) and 0 schedule_triggered, got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].EventType != push.EventApprovalRequired || reqs[0].Category != push.CategoryApproval || reqs[0].ApprovalID == "" || reqs[0].Expiration == "" {
		t.Fatalf("P1-2 FAILED: unexpected scheduled approval APNs request: %+v", reqs[0])
	}

	// Cancel pending approval so bot lock is free before Part 3 logout check.
	setPhase("chat_after_refresh")
	cResp, cRaw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+reqs[0].ApprovalID+"/cancel", ownerToken, nil)
	if cResp.StatusCode == http.StatusOK {
		if aRun := decodeEnvelope[protocol.ApprovalDecisionResponse](t, cRaw).Data.RunID; aRun != "" {
			<-openLiveSSE(t, env.server.URL, ownerToken, aRun)
		}
	}
	v30WaitPushIdle(t, env)

	// --- Part 3 (P1-1 continued): Logout refreshed session -> physical deletion & 0 pushes ---
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/logout", refreshed.AccessToken, protocol.LogoutRequest{
		RefreshToken: refreshed.RefreshToken,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logout refreshed session status=%d body=%s", resp.StatusCode, string(raw))
	}
	activeTokens, err := env.store.ListActivePushTokensByUserID(ctx, iosSess.User.ID)
	if err != nil || len(activeTokens) != 0 {
		t.Fatalf("expected 0 active push tokens after logout of refreshed session, got %d err=%v", len(activeTokens), err)
	}

	mockAPNs.resetRequests()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", ownerToken, protocol.SendMessageRequest{
		Content: "登出后不应再收到推送",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send chat after logout status=%d body=%s", resp.StatusCode, string(raw))
	}
	<-openLiveSSE(t, env.server.URL, ownerToken, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)
	v30WaitPushIdle(t, env)
	if got := len(mockAPNs.snapshotRequests()); got != 0 {
		t.Fatalf("expected 0 pushes after logout of refreshed session, got %d", got)
	}
}
