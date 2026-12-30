package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func generateTestP256PEM(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P256 key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal PKCS8: %v", err)
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return key, string(block)
}

func TestAPNsTokenProvider_ES256SignatureAnd48mCache(t *testing.T) {
	key, pemStr := generateTestP256PEM(t)

	// Verify PEM parsing variants: raw PEM, escaped \n, base64 PEM
	if _, err := ParseECDSAP256PrivateKey(pemStr); err != nil {
		t.Fatalf("parse raw PEM: %v", err)
	}
	escaped := strings.ReplaceAll(pemStr, "\n", `\n`)
	if _, err := ParseECDSAP256PrivateKey(escaped); err != nil {
		t.Fatalf("parse escaped PEM: %v", err)
	}
	b64 := base64.StdEncoding.EncodeToString([]byte(pemStr))
	if _, err := ParseECDSAP256PrivateKey(b64); err != nil {
		t.Fatalf("parse base64 PEM: %v", err)
	}
	if _, err := ParseECDSAP256PrivateKey("not-a-key"); err == nil {
		t.Fatal("expected error for invalid key")
	}

	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	prov, err := NewAPNsTokenProvider("KEY1234567", "TEAM987654", key)
	if err != nil {
		t.Fatalf("NewAPNsTokenProvider: %v", err)
	}
	prov.nowFn = func() time.Time { return now }

	tok1, err := prov.Token()
	if err != nil {
		t.Fatalf("Token(): %v", err)
	}

	// Verify JWS structure and raw 64-byte ES256 signature
	parts := strings.Split(tok1, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT parts, got %d", len(parts))
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	var hdr map[string]string
	if err := json.Unmarshal(headerRaw, &hdr); err != nil {
		t.Fatalf("unmarshal header: %v", err)
	}
	if hdr["alg"] != "ES256" || hdr["kid"] != "KEY1234567" {
		t.Fatalf("unexpected header: %+v", hdr)
	}

	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
	}
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	if claims.Iss != "TEAM987654" || claims.Iat != now.Unix() {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode sig: %v", err)
	}
	if len(sigBytes) != 64 {
		t.Fatalf("JWS ES256 signature must be 64 bytes (r||s), got %d", len(sigBytes))
	}
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.PublicKey, digest[:], r, s) {
		t.Fatal("ES256 signature failed cryptographic verification")
	}

	// Within 48 minutes: must return cached identical JWT
	now = now.Add(47 * time.Minute)
	tok2, err := prov.Token()
	if err != nil {
		t.Fatalf("Token() cached: %v", err)
	}
	if tok2 != tok1 {
		t.Fatal("expected cached JWT within 48m window")
	}

	// After 48 minutes: must mint a fresh JWT with new iat
	now = now.Add(2 * time.Minute)
	tok3, err := prov.Token()
	if err != nil {
		t.Fatalf("Token() refreshed: %v", err)
	}
	if tok3 == tok1 {
		t.Fatal("expected refreshed JWT after 48m window")
	}
}

func TestAPNsSender_NoCredentialsGracefulNoop(t *testing.T) {
	sender, enabled, err := NewAPNsSender(APNsConfig{})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if enabled || sender != nil {
		t.Fatalf("expected disabled nil sender when unconfigured, got (%v, %v)", sender, enabled)
	}
}

func TestAPNsSender_HTTP2HeadersPayloadRoutingAndInvalidToken(t *testing.T) {
	_, pemStr := generateTestP256PEM(t)

	type capturedReq struct {
		Proto   string
		Path    string
		Headers http.Header
		Body    apnsPayload
	}
	var (
		mu       sync.Mutex
		captured []capturedReq
		status   = http.StatusOK
		reason   = ""
	)

	newMockAPNs := func() *httptest.Server {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body apnsPayload
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			captured = append(captured, capturedReq{
				Proto:   r.Proto,
				Path:    r.URL.Path,
				Headers: r.Header.Clone(),
				Body:    body,
			})
			st := status
			rs := reason
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			if rs != "" {
				_ = json.NewEncoder(w).Encode(map[string]string{"reason": rs})
			}
		}))
		srv.EnableHTTP2 = true
		srv.StartTLS()
		return srv
	}

	prodSrv := newMockAPNs()
	defer prodSrv.Close()
	sandboxSrv := newMockAPNs()
	defer sandboxSrv.Close()

	sender, enabled, err := NewAPNsSender(APNsConfig{
		KeyID:             "KEY1234567",
		TeamID:            "TEAM987654",
		BundleID:          "com.fairy.app",
		PrivateKeyP8:      pemStr,
		ProductionBaseURL: prodSrv.URL,
		SandboxBaseURL:    sandboxSrv.URL,
		HTTPClient:        prodSrv.Client(),
	})
	if err != nil || !enabled {
		t.Fatalf("NewAPNsSender: enabled=%v err=%v", enabled, err)
	}

	exp := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	tokProd := store.UserPushToken{
		Platform:    "ios",
		Environment: "production",
		PushToken:   strings.Repeat("a", 64),
	}
	res := sender.Send(context.Background(), tokProd, Notification{
		EventType:  EventApprovalRequired,
		BotID:      "bot-1",
		MessageID:  "msg-1",
		ApprovalID: "ap-1",
		Title:      "Fairy",
		Body:       "等待确认（MacBook Pro）：修改文件",
		Category:   CategoryApproval,
		CollapseID: "approval:ap-1",
		Expiration: &exp,
	}, 5)
	if res.Err != nil || res.StatusCode != 200 || res.PermanentInvalid {
		t.Fatalf("unexpected prod SendResult: %+v", res)
	}

	mu.Lock()
	if len(captured) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 request, got %d", len(captured))
	}
	req := captured[0]
	mu.Unlock()

	if req.Proto != "HTTP/2.0" {
		t.Fatalf("expected HTTP/2.0, got %s", req.Proto)
	}
	if req.Path != "/3/device/"+tokProd.PushToken {
		t.Fatalf("unexpected path: %s", req.Path)
	}
	if !strings.HasPrefix(req.Headers.Get("authorization"), "bearer ") {
		t.Fatalf("missing bearer jwt header: %q", req.Headers.Get("authorization"))
	}
	if req.Headers.Get("apns-topic") != "com.fairy.app" ||
		req.Headers.Get("apns-push-type") != "alert" ||
		req.Headers.Get("apns-priority") != "10" ||
		req.Headers.Get("apns-collapse-id") != "approval:ap-1" {
		t.Fatalf("unexpected APNs headers: %+v", req.Headers)
	}
	if req.Body.APS.Badge != 5 || req.Body.APS.Category != CategoryApproval || req.Body.APS.ThreadID != "bot-1" {
		t.Fatalf("unexpected aps payload: %+v", req.Body.APS)
	}
	if req.Body.Fairy.EventType != EventApprovalRequired || req.Body.Fairy.ApprovalID != "ap-1" {
		t.Fatalf("unexpected fairy payload: %+v", req.Body.Fairy)
	}

	// Test 410 Unregistered -> PermanentInvalid
	mu.Lock()
	status = http.StatusGone
	reason = "Unregistered"
	mu.Unlock()
	res410 := sender.Send(context.Background(), tokProd, Notification{EventType: EventRunFinished, Title: "Fairy", Body: "Done"}, 1)
	if !res410.PermanentInvalid || res410.StatusCode != http.StatusGone {
		t.Fatalf("expected PermanentInvalid on 410, got %+v", res410)
	}

	// Test 400 BadDeviceToken -> PermanentInvalid
	mu.Lock()
	status = http.StatusBadRequest
	reason = "BadDeviceToken"
	mu.Unlock()
	res400 := sender.Send(context.Background(), tokProd, Notification{EventType: EventRunFinished, Title: "Fairy", Body: "Done"}, 1)
	if !res400.PermanentInvalid {
		t.Fatalf("expected PermanentInvalid on 400 BadDeviceToken, got %+v", res400)
	}

	// Test 500 InternalServerError -> NOT PermanentInvalid
	mu.Lock()
	status = http.StatusInternalServerError
	reason = "InternalServerError"
	mu.Unlock()
	res500 := sender.Send(context.Background(), tokProd, Notification{EventType: EventRunFinished, Title: "Fairy", Body: "Done"}, 1)
	if res500.PermanentInvalid || res500.Err == nil {
		t.Fatalf("expected transient error on 500, got %+v", res500)
	}
}

func TestSanitizePushBodyAndQuietHours(t *testing.T) {
	raw := "<fairy_meta>secret</fairy_meta> **Done** [report](https://x.io) key sk-1234567890abcdef and Bearer secretToken1234567890 plus very long trailing summary text"
	clean := SanitizePushBody(raw, 40)
	if strings.Contains(clean, "fairy_meta") || strings.Contains(clean, "sk-1234567890") || strings.Contains(clean, "secretToken1234567890") || strings.Contains(clean, "**") {
		t.Fatalf("sanitized body leaked forbidden content: %q", clean)
	}
	if utf8.RuneCountInString(clean) > 40 {
		t.Fatalf("sanitized body exceeded 40 runes (%d): %q", utf8.RuneCountInString(clean), clean)
	}
	if !strings.HasSuffix(clean, "…") {
		t.Fatalf("expected truncated body to end with ellipsis: %q", clean)
	}

	approvalBody := FormatApprovalPushBody(protocol.ToolApprovalDTO{
		HumanTitle:       "修改 1 个文件",
		TargetDeviceName: "MacBook Pro",
		DiffPreview:      "SUPER_SECRET_DIFF",
		RevealPath:       "/Users/zane/secret.env",
	})
	if !strings.Contains(approvalBody, "MacBook Pro") || strings.Contains(approvalBody, "SUPER_SECRET_DIFF") || strings.Contains(approvalBody, "/Users/") {
		t.Fatalf("unexpected approval body: %q", approvalBody)
	}

	// Cross-midnight quiet hours 23:00 -> 08:00 in Asia/Shanghai (UTC+8)
	tok := store.UserPushToken{
		QuietHoursEnabled: true,
		QuietStartHour:    23,
		QuietEndHour:      8,
		Timezone:          "Asia/Shanghai",
	}
	// 15:30 UTC == 23:30 Asia/Shanghai -> quiet
	if !IsQuietHour(tok, time.Date(2026, 12, 29, 15, 30, 0, 0, time.UTC)) {
		t.Fatal("expected 23:30 Asia/Shanghai to be quiet")
	}
	// 23:30 UTC == 07:30 Asia/Shanghai next day -> quiet
	if !IsQuietHour(tok, time.Date(2026, 12, 29, 23, 30, 0, 0, time.UTC)) {
		t.Fatal("expected 07:30 Asia/Shanghai to be quiet")
	}
	// 00:05 UTC == 08:05 Asia/Shanghai -> NOT quiet
	if IsQuietHour(tok, time.Date(2026, 12, 29, 0, 5, 0, 0, time.UTC)) {
		t.Fatal("expected 08:05 Asia/Shanghai not to be quiet")
	}

	// P2-1: "Local" timezone must fall back deterministically to UTC rather than host OS timezone.
	for _, localTZ := range []string{"Local", "local", "LOCAL", strings.Repeat("A", 65)} {
		tokLocal := store.UserPushToken{
			QuietHoursEnabled: true,
			QuietStartHour:    2,
			QuietEndHour:      5,
			Timezone:          localTZ,
		}
		if !IsQuietHour(tokLocal, time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)) {
			t.Fatalf("expected 03:00 UTC to be quiet when timezone=%q falls back to UTC", localTZ)
		}
		if IsQuietHour(tokLocal, time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)) {
			t.Fatalf("expected 12:00 UTC not to be quiet when timezone=%q falls back to UTC", localTZ)
		}
	}
}

func TestSanitizePushBody_AdversarialRedactionsAndApprovalTitle(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		forbidden []string
	}{
		{
			name:      "POSIX absolute paths",
			raw:       "已读取 /Users/zane/.ssh/id_rsa 和 /etc/passwd 以及修改了/var/log/app.log 还有 ~/.aws/credentials 和 file:///tmp/secret.txt",
			forbidden: []string{"/Users/zane", "id_rsa", "/etc/passwd", "/var/log/app.log", "credentials", "secret.txt"},
		},
		{
			name:      "Windows drive and UNC paths",
			raw:       `修改 C:\Users\zane\secret.env 和 \\fileserver\share\prod.env 完成`,
			forbidden: []string{`C:\Users`, "secret.env", `\\fileserver`, "prod.env"},
		},
		{
			name:      "Unified diff hunk",
			raw:       "补丁片段 @@ -12,4 +12,9 @@ 已生成",
			forbidden: []string{"@@ -12,4 +12,9 @@", "-12,4"},
		},
		{
			name:      "RFC 4122 UUID",
			raw:       "操作 550e8400-e29b-41d4-a716-446655440000 完成",
			forbidden: []string{"550e8400-e29b-41d4-a716-446655440000", "550e8400"},
		},
		{
			name:      "Encrypted ciphertext enc:v1",
			raw:       "密文 enc:v1:YWJjZGVmMTIzNDU2+/== 不可泄露",
			forbidden: []string{"enc:v1:", "YWJjZGVmMTIzNDU2"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clean := SanitizePushBody(tc.raw, 200)
			for _, f := range tc.forbidden {
				if strings.Contains(clean, f) {
					t.Fatalf("SanitizePushBody leaked %q in %q", f, clean)
				}
			}
			if !strings.Contains(clean, "[已隐藏]") {
				t.Fatalf("expected redaction marker in %q", clean)
			}
			short := SanitizePushBody(tc.raw, MaxPushBodyRunes)
			if utf8.RuneCountInString(short) > MaxPushBodyRunes {
				t.Fatalf("exceeded %d runes: %q", MaxPushBodyRunes, short)
			}
			for _, f := range tc.forbidden {
				if strings.Contains(short, f) {
					t.Fatalf("truncated body leaked %q in %q", f, short)
				}
			}
		})
	}

	// Non-sensitive fractions and CJK slashes must not be corrupted.
	safe := SanitizePushBody("24/7 值守，已完成 3/5 项 A/B 测试，周一/周二/周三汇报", 100)
	for _, keep := range []string{"24/7", "3/5", "A/B", "周一/周二/周三"} {
		if !strings.Contains(safe, keep) {
			t.Fatalf("expected non-sensitive text %q to be preserved in %q", keep, safe)
		}
	}

	// FormatApprovalPushBody must sanitize adversarial HumanTitle and respect <= 40 runes.
	adversarialApproval := FormatApprovalPushBody(protocol.ToolApprovalDTO{
		TargetDeviceName: "MacBook Pro",
		HumanTitle:       "修改 /Users/zane/.ssh/id_rsa @@ -1,2 +1,3 @@ 550e8400-e29b-41d4-a716-446655440000 enc:v1:abcDEF==",
	})
	if utf8.RuneCountInString(adversarialApproval) > MaxPushBodyRunes {
		t.Fatalf("approval body exceeded 40 runes (%d): %q", utf8.RuneCountInString(adversarialApproval), adversarialApproval)
	}
	for _, bad := range []string{"/Users/zane", "id_rsa", "@@", "550e8400", "enc:v1:"} {
		if strings.Contains(adversarialApproval, bad) {
			t.Fatalf("FormatApprovalPushBody leaked %q in %q", bad, adversarialApproval)
		}
	}
}

func TestHandler_RejectsLocalAndOversizedTimezone(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	bus := realtime.NewMemoryBus()
	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
		JWTSecret:       "push-handler-test-secret-32-bytes!",
		AccessTokenTTL:  time.Hour,
		RefreshTokenTTL: 24 * time.Hour,
	})
	u, _ := st.CreateUser(ctx, store.User{Email: "tz@example.com", PasswordHash: "x", Role: protocol.RoleUser, Status: protocol.UserStatusActive, TokenVersion: 1})
	sess, _ := st.CreateSession(ctx, store.UserSession{UserID: u.ID, RefreshTokenHash: "h-tz", DeviceID: "iphone-1", Platform: protocol.PlatformIOS, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	jwtTok, _, err := authSvc.Signer().SignAccessTokenWithSession(u.ID, u.Role, u.TokenVersion, sess.ID, time.Hour)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}

	mux := http.NewServeMux()
	NewHandler(st, authSvc, "com.fairy.app").RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	badTimezones := []string{"Local", "local", "LOCAL", strings.Repeat("Asia/", 13) + "Shanghai"}
	for _, tz := range badTimezones {
		body, _ := json.Marshal(protocol.RegisterPushTokenRequest{
			Platform:    "ios",
			PushToken:   strings.Repeat("a", 64),
			Environment: "production",
			Timezone:    tz,
		})
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/devices/push-token", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+jwtTok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST push-token (%q): %v", tz, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("timezone %q: got status %d, want 400", tz, resp.StatusCode)
		}
	}
}

type fakeSender struct {
	mu       sync.Mutex
	sent     []store.UserPushToken
	notifs   []Notification
	badges   []int
	failTok  string
	failCode int
}

func (f *fakeSender) Platform() string { return "ios" }

func (f *fakeSender) Send(_ context.Context, tok store.UserPushToken, msg Notification, badge int) SendResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failTok != "" && tok.PushToken == f.failTok {
		return SendResult{StatusCode: f.failCode, Reason: "Unregistered", PermanentInvalid: true}
	}
	f.sent = append(f.sent, tok)
	f.notifs = append(f.notifs, msg)
	f.badges = append(f.badges, badge)
	return SendResult{StatusCode: 200}
}

func TestDispatcher_ForegroundSuppressionQuietHoursAnd410Cleanup(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()

	user, _ := st.CreateUser(ctx, store.User{Email: "u@example.com", PasswordHash: "x", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	exp := time.Now().UTC().Add(24 * time.Hour)
	sessFG, _ := st.CreateSession(ctx, store.UserSession{UserID: user.ID, RefreshTokenHash: "fg", DeviceID: "fg-phone", Platform: protocol.PlatformIOS, ExpiresAt: exp})
	sessQuiet, _ := st.CreateSession(ctx, store.UserSession{UserID: user.ID, RefreshTokenHash: "qt", DeviceID: "qt-phone", Platform: protocol.PlatformIOS, ExpiresAt: exp})
	sessBG, _ := st.CreateSession(ctx, store.UserSession{UserID: user.ID, RefreshTokenHash: "bg", DeviceID: "bg-ipad", Platform: protocol.PlatformIOS, ExpiresAt: exp})
	sessGone, _ := st.CreateSession(ctx, store.UserSession{UserID: user.ID, RefreshTokenHash: "gn", DeviceID: "gone-phone", Platform: protocol.PlatformIOS, ExpiresAt: exp})

	tokFG := strings.Repeat("1", 64)
	tokQuiet := strings.Repeat("2", 64)
	tokBG := strings.Repeat("3", 64)
	tokGone := strings.Repeat("4", 64)

	_, _ = st.UpsertPushToken(ctx, store.UserPushToken{UserID: user.ID, SessionID: sessFG.ID, Platform: "ios", PushToken: tokFG, Timezone: "UTC"})
	_, _ = st.UpsertPushToken(ctx, store.UserPushToken{UserID: user.ID, SessionID: sessQuiet.ID, Platform: "ios", PushToken: tokQuiet, QuietHoursEnabled: true, QuietStartHour: 23, QuietEndHour: 8, Timezone: "Asia/Shanghai"})
	_, _ = st.UpsertPushToken(ctx, store.UserPushToken{UserID: user.ID, SessionID: sessBG.ID, Platform: "ios", PushToken: tokBG, Timezone: "UTC"})
	_, _ = st.UpsertPushToken(ctx, store.UserPushToken{UserID: user.ID, SessionID: sessGone.ID, Platform: "ios", PushToken: tokGone, Timezone: "UTC"})

	// Mark sessFG as actively connected in foreground SSE
	_ = cache.SetKV(ctx, MobileForegroundCacheKey(user.ID, sessFG.ID), []byte("conn-1"), 45*time.Second)

	sender := &fakeSender{failTok: tokGone, failCode: http.StatusGone}
	disp := NewDispatcher(DispatcherOptions{
		Store:   st,
		Cache:   cache,
		Senders: []PlatformSender{sender},
		NowFn: func() time.Time {
			// 16:00 UTC == 00:00 Asia/Shanghai (inside quiet window for sessQuiet)
			return time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)
		},
	})
	defer disp.Close()

	disp.NotifyRunFinished(user.ID, "bot-1", "Fairy", "run-1", "msg-1", "已完成汇报")
	if err := disp.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}

	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.sent) != 1 || sender.sent[0].PushToken != tokBG {
		t.Fatalf("expected only background non-quiet device %s to receive push, got %+v", tokBG, sender.sent)
	}

	// Verify 410 token was deleted from store
	remaining, _ := st.ListActivePushTokensByUserID(ctx, user.ID)
	for _, tk := range remaining {
		if tk.PushToken == tokGone {
			t.Fatalf("expected 410 token %s to be deleted", tokGone)
		}
	}
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestV32_SanitizeAndFormatAllPushStringsPerLocale(t *testing.T) {
	// 1. Redaction marker in zh-CN vs en vs "" (legacy fallback -> zh-CN)
	rawSecret := "Updated /Users/zane/.ssh/id_rsa with key sk-1234567890abcdef"
	cleanZh := SanitizePushBodyForLocale(rawSecret, 120, protocol.LocaleZhCN)
	cleanLegacy := SanitizePushBodyForLocale(rawSecret, 120, "")
	cleanEn := SanitizePushBodyForLocale(rawSecret, 120, protocol.LocaleEn)
	if !strings.Contains(cleanZh, "[已隐藏]") || cleanLegacy != cleanZh {
		t.Fatalf("zh/legacy redaction mismatch: zh=%q legacy=%q", cleanZh, cleanLegacy)
	}
	if !strings.Contains(cleanEn, "[Redacted]") || containsHan(cleanEn) {
		t.Fatalf("en redaction mismatch: %q", cleanEn)
	}

	// 2. Schedule & RunFinished fallbacks
	if got := formatSchedulePushBody("", protocol.LocaleZhCN); got != "收到一条定时提醒" {
		t.Fatalf("schedule zh fallback = %q", got)
	}
	if got := formatSchedulePushBody("", ""); got != "收到一条定时提醒" {
		t.Fatalf("schedule legacy fallback = %q", got)
	}
	if got := formatSchedulePushBody("", protocol.LocaleEn); got != "You have a scheduled reminder" || containsHan(got) {
		t.Fatalf("schedule en fallback = %q", got)
	}
	if got := formatRunFinishedPushBody("", protocol.LocaleZhCN); got != "回复已完成" {
		t.Fatalf("runFinished zh fallback = %q", got)
	}
	if got := formatRunFinishedPushBody("", protocol.LocaleEn); got != "Reply finished" || containsHan(got) {
		t.Fatalf("runFinished en fallback = %q", got)
	}

	// 3. Approval prefix with device, without device, empty title, and fallback device name localization
	apprWithDev := protocol.ToolApprovalDTO{
		HumanTitle:       "Edit file",
		TargetDeviceName: "macOS 电脑",
	}
	if got := FormatApprovalPushBodyForLocale(apprWithDev, protocol.LocaleZhCN); got != "等待确认（macOS 电脑）：Edit file" {
		t.Fatalf("approval zh with dev = %q", got)
	}
	if got := FormatApprovalPushBodyForLocale(apprWithDev, protocol.LocaleEn); got != "Approval needed (macOS Desktop): Edit file" || containsHan(got) {
		t.Fatalf("approval en with dev = %q", got)
	}
	apprNoDevEmptyTitle := protocol.ToolApprovalDTO{}
	if got := FormatApprovalPushBodyForLocale(apprNoDevEmptyTitle, protocol.LocaleZhCN); got != "等待确认：执行操作" {
		t.Fatalf("approval zh empty = %q", got)
	}
	if got := FormatApprovalPushBodyForLocale(apprNoDevEmptyTitle, protocol.LocaleEn); got != "Approval needed: Action" || containsHan(got) {
		t.Fatalf("approval en empty = %q", got)
	}

	// 4. Question prefix with prompt and empty prompt
	if got := FormatQuestionPushBodyForLocale("Choose environment", protocol.LocaleZhCN); got != "需要你选择：Choose environment" {
		t.Fatalf("question zh = %q", got)
	}
	if got := FormatQuestionPushBodyForLocale("Choose environment", protocol.LocaleEn); got != "Selection needed: Choose environment" || containsHan(got) {
		t.Fatalf("question en = %q", got)
	}
	if got := FormatQuestionPushBodyForLocale("", protocol.LocaleZhCN); got != "需要你做出选择" {
		t.Fatalf("question zh empty = %q", got)
	}
	if got := FormatQuestionPushBodyForLocale("", protocol.LocaleEn); got != "Your choice is needed" || containsHan(got) {
		t.Fatalf("question en empty = %q", got)
	}
}

func TestHandler_V32RegisterPushTokenLocaleAndSwitching(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	bus := realtime.NewMemoryBus()
	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
		JWTSecret:       "push-locale-handler-test-secret-32!",
		AccessTokenTTL:  time.Hour,
		RefreshTokenTTL: 24 * time.Hour,
	})
	u, _ := st.CreateUser(ctx, store.User{Email: "push-locale@example.com", PasswordHash: "x", Role: protocol.RoleUser, Status: protocol.UserStatusActive, TokenVersion: 1})
	sess, _ := st.CreateSession(ctx, store.UserSession{UserID: u.ID, RefreshTokenHash: "h-pl", DeviceID: "iphone-1", Platform: protocol.PlatformIOS, ExpiresAt: time.Now().UTC().Add(time.Hour)})
	jwtTok, _, err := authSvc.Signer().SignAccessTokenWithSession(u.ID, u.Role, u.TokenVersion, sess.ID, time.Hour)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}

	mux := http.NewServeMux()
	NewHandler(st, authSvc, "com.fairy.app").RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	tokHex := strings.Repeat("a", 64)
	postReg := func(reqBody protocol.RegisterPushTokenRequest, acceptLang string) protocol.PushTokenStatusResponse {
		t.Helper()
		b, _ := json.Marshal(reqBody)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/devices/push-token", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+jwtTok)
		req.Header.Set("Content-Type", "application/json")
		if acceptLang != "" {
			req.Header.Set(protocol.HeaderAcceptLanguage, acceptLang)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST push-token: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST push-token status = %d, want 200", resp.StatusCode)
		}
		var out protocol.APIResponse[protocol.PushTokenStatusResponse]
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return out.Data
	}

	// 1. Register with explicit zh-Hans-CN -> normalized to "zh-CN".
	r1 := postReg(protocol.RegisterPushTokenRequest{
		Platform: "ios", PushToken: tokHex, Environment: "production", Locale: "zh-Hans-CN",
	}, "")
	if r1.Locale != protocol.LocaleZhCN {
		t.Fatalf("r1.Locale = %q, want %q", r1.Locale, protocol.LocaleZhCN)
	}

	// 2. Switch same token to English ("en-US") -> atomically updated to "en".
	r2 := postReg(protocol.RegisterPushTokenRequest{
		Platform: "ios", PushToken: tokHex, Environment: "production", Locale: "en-US",
	}, "")
	if r2.Locale != protocol.LocaleEn {
		t.Fatalf("r2.Locale = %q, want %q", r2.Locale, protocol.LocaleEn)
	}

	// 3. Omit locale in body AND header (legacy client re-register) -> preserves "en".
	r3 := postReg(protocol.RegisterPushTokenRequest{
		Platform: "ios", PushToken: tokHex, Environment: "production",
	}, "")
	if r3.Locale != protocol.LocaleEn {
		t.Fatalf("r3.Locale = %q, want preserved %q", r3.Locale, protocol.LocaleEn)
	}

	// 4. Omit locale in body, provide Accept-Language: zh-CN -> updates to "zh-CN".
	r4 := postReg(protocol.RegisterPushTokenRequest{
		Platform: "ios", PushToken: tokHex, Environment: "production",
	}, "zh-CN,zh;q=0.9,en;q=0.8")
	if r4.Locale != protocol.LocaleZhCN {
		t.Fatalf("r4.Locale = %q, want %q from Accept-Language", r4.Locale, protocol.LocaleZhCN)
	}
}

func TestDispatcher_V32DualDeviceLocaleIsolation(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()

	user, _ := st.CreateUser(ctx, store.User{Email: "dual@example.com", PasswordHash: "x", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	exp := time.Now().UTC().Add(24 * time.Hour)
	sessZh, _ := st.CreateSession(ctx, UserSessionForTest(user.ID, "h-zh", "iphone-zh", exp))
	sessEn, _ := st.CreateSession(ctx, UserSessionForTest(user.ID, "h-en", "ipad-en", exp))
	sessLegacy, _ := st.CreateSession(ctx, UserSessionForTest(user.ID, "h-lg", "iphone-legacy", exp))

	tokZh := strings.Repeat("1", 64)
	tokEn := strings.Repeat("2", 64)
	tokLegacy := strings.Repeat("3", 64)

	_, _ = st.UpsertPushToken(ctx, store.UserPushToken{UserID: user.ID, SessionID: sessZh.ID, Platform: "ios", PushToken: tokZh, Timezone: "UTC", Locale: protocol.LocaleZhCN})
	_, _ = st.UpsertPushToken(ctx, store.UserPushToken{UserID: user.ID, SessionID: sessEn.ID, Platform: "ios", PushToken: tokEn, Timezone: "UTC", Locale: protocol.LocaleEn})
	_, _ = st.UpsertPushToken(ctx, store.UserPushToken{UserID: user.ID, SessionID: sessLegacy.ID, Platform: "ios", PushToken: tokLegacy, Timezone: "UTC", Locale: ""})

	sender := &fakeSender{}
	disp := NewDispatcher(DispatcherOptions{
		Store:   st,
		Cache:   cache,
		Senders: []PlatformSender{sender},
		NowFn:   func() time.Time { return time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC) },
	})
	defer disp.Close()

	// Dispatch all 4 notification types across both fallback & dynamic/redacted inputs.
	disp.NotifyScheduleTriggered(user.ID, "bot-1", "Fairy", "sched-1", "msg-s1", "")
	disp.NotifyScheduleTriggered(user.ID, "bot-1", "Fairy", "sched-2", "msg-s2", "Check /Users/zane/secret.env now")
	disp.NotifyRunFinished(user.ID, "bot-1", "Fairy", "run-1", "msg-r1", "")
	disp.NotifyRunFinished(user.ID, "bot-1", "Fairy", "run-2", "msg-r2", "Token sk-1234567890abcdef rotated")
	disp.NotifyApprovalRequired(user.ID, "bot-1", "Fairy", protocol.ToolApprovalDTO{
		ID:               "ap-1",
		MessageID:        "msg-a1",
		HumanTitle:       "Run deploy script",
		TargetDeviceName: "macOS 电脑",
	})
	disp.NotifyApprovalRequired(user.ID, "bot-1", "Fairy", protocol.ToolApprovalDTO{
		ID:        "ap-2",
		MessageID: "msg-a2",
	})
	disp.NotifyQuestionRequired(user.ID, "bot-1", "Fairy", protocol.ToolQuestionDTO{
		ID:        "q-1",
		MessageID: "msg-q1",
		Questions: []protocol.ToolQuestionItemDTO{{Prompt: "Select target cluster"}},
	})
	disp.NotifyQuestionRequired(user.ID, "bot-1", "Fairy", protocol.ToolQuestionDTO{
		ID:        "q-2",
		MessageID: "msg-q2",
	})

	if err := disp.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}

	sender.mu.Lock()
	defer sender.mu.Unlock()

	byToken := map[string]map[string]string{
		tokZh:     {},
		tokEn:     {},
		tokLegacy: {},
	}
	for i, tok := range sender.sent {
		n := sender.notifs[i]
		byToken[tok.PushToken][n.MessageID] = n.Body
	}

	expectedZh := map[string]string{
		"msg-s1": "收到一条定时提醒",
		"msg-s2": "Check [已隐藏] now",
		"msg-r1": "回复已完成",
		"msg-r2": "Token [已隐藏] rotated",
		"msg-a1": "等待确认（macOS 电脑）：Run deploy script",
		"msg-a2": "等待确认：执行操作",
		"msg-q1": "需要你选择：Select target cluster",
		"msg-q2": "需要你做出选择",
	}
	expectedEn := map[string]string{
		"msg-s1": "You have a scheduled reminder",
		"msg-s2": "Check [Redacted] now",
		"msg-r1": "Reply finished",
		"msg-r2": "Token [Redacted] rotated",
		"msg-a1": "Approval needed (macOS Desktop): Run deploy script",
		"msg-a2": "Approval needed: Action",
		"msg-q1": "Selection needed: Select target cluster",
		"msg-q2": "Your choice is needed",
	}

	for msgID, want := range expectedZh {
		if got := byToken[tokZh][msgID]; got != want {
			t.Errorf("zh device %s: got %q, want %q", msgID, got, want)
		}
		if got := byToken[tokLegacy][msgID]; got != want {
			t.Errorf("legacy device %s: got %q, want %q (default zh-CN)", msgID, got, want)
		}
	}
	for msgID, want := range expectedEn {
		got := byToken[tokEn][msgID]
		if got != want {
			t.Errorf("en device %s: got %q, want %q", msgID, got, want)
		}
		if containsHan(got) {
			t.Errorf("en device %s leaked Han characters: %q", msgID, got)
		}
	}
}

func UserSessionForTest(userID, hash, deviceID string, exp time.Time) store.UserSession {
	return store.UserSession{
		UserID:           userID,
		RefreshTokenHash: hash,
		DeviceID:         deviceID,
		Platform:         protocol.PlatformIOS,
		ExpiresAt:        exp,
	}
}

func TestSanitizePushBodyForLocale_DefaultMaxRunes(t *testing.T) {
	// 60 runes: fits in English default (80), exceeds Chinese default (40).
	mediumEn := strings.Repeat("a", 60)
	if got := SanitizePushBodyForLocale(mediumEn, 0, protocol.LocaleEn); got != mediumEn {
		t.Fatalf("expected 60-rune English string untouched with maxRunes=0, got len=%d (%q)", utf8.RuneCountInString(got), got)
	}
	if got := SanitizePushBodyForLocale(mediumEn, 0, protocol.LocaleZhCN); utf8.RuneCountInString(got) != MaxPushBodyRunes || !strings.HasSuffix(got, "…") {
		t.Fatalf("expected 60-rune string truncated to %d runes for zh-CN, got len=%d (%q)", MaxPushBodyRunes, utf8.RuneCountInString(got), got)
	}

	// 95 runes: exceeds English default (80) -> truncated to MaxPushBodyRunesEn (80).
	longEn := strings.Repeat("b", 95)
	for _, maxR := range []int{0, -5} {
		got := SanitizePushBodyForLocale(longEn, maxR, protocol.LocaleEn)
		if utf8.RuneCountInString(got) != MaxPushBodyRunesEn || !strings.HasSuffix(got, "…") {
			t.Fatalf("maxRunes=%d en: got len=%d (%q), want %d with ellipsis", maxR, utf8.RuneCountInString(got), got, MaxPushBodyRunesEn)
		}
	}
}
