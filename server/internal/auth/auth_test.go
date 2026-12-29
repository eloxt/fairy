package auth

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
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

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := HashPassword("Sup3rSecretPass!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !VerifyPassword("Sup3rSecretPass!", hash) {
		t.Fatal("expected valid password to verify")
	}
	if VerifyPassword("WrongPass123!", hash) {
		t.Fatal("expected wrong password to fail verification")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("expected short password to fail")
	}
}

func TestJWTSignVerifyAndExpiry(t *testing.T) {
	signer := NewTokenSigner("unit-test-secret-key-at-least-32b")
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	signer.nowFn = func() time.Time { return now }

	token, exp, err := signer.SignAccessTokenWithSession("user-123", protocol.RoleAdmin, 4, "sess-abc", 15*time.Minute)
	if err != nil {
		t.Fatalf("SignAccessTokenWithSession: %v", err)
	}
	if !exp.Equal(now.Add(15 * time.Minute)) {
		t.Fatalf("unexpected exp %v", exp)
	}

	claims, err := signer.VerifyAccessToken(token)
	if err != nil {
		t.Fatalf("VerifyAccessToken: %v", err)
	}
	if claims.UserID != "user-123" || claims.Role != protocol.RoleAdmin || claims.TokenVersion != 4 || claims.SessionID != "sess-abc" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Tampering signature must fail.
	if _, err := signer.VerifyAccessToken(token + "x"); err == nil {
		t.Fatal("expected tampered token to fail")
	}

	// Expiry check.
	now = now.Add(16 * time.Minute)
	if _, err := signer.VerifyAccessToken(token); err != ErrExpiredToken {
		t.Fatalf("expected ErrExpiredToken, got %v", err)
	}
}

func TestResetCodeGenerationAndNormalization(t *testing.T) {
	code, err := GenerateResetCode()
	if err != nil {
		t.Fatalf("GenerateResetCode: %v", err)
	}
	if len(code) != 14 { // XXXX-XXXX-XXXX
		t.Fatalf("unexpected code format: %q", code)
	}
	if HashToken(NormalizeResetCode(code)) != HashToken(NormalizeResetCode(" "+code+" ")) {
		t.Fatal("normalized reset codes should produce identical hash")
	}
}

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 22, G: 154, B: 86, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 29, G: 132, B: 255, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeTestWebPVP8L() []byte {
	// Minimal valid lossless WebP (VP8L) header: RIFF + size + WEBP + VP8L + chunkSize + 0x2F + 4-byte packed dims (version=0).
	var buf bytes.Buffer
	chunkPayload := []byte{0x2F, 0x00, 0x00, 0x00, 0x00, 0x00}
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+len(chunkPayload)))
	buf.WriteString("WEBP")
	buf.WriteString("VP8L")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(chunkPayload)))
	buf.Write(chunkPayload)
	return buf.Bytes()
}

func TestValidateAndDetectAvatar(t *testing.T) {
	if ct, etag, err := ValidateAndDetectAvatar(makeTestPNG(t)); err != nil || ct != "image/png" || etag == "" {
		t.Fatalf("expected valid PNG, got ct=%q etag=%q err=%v", ct, etag, err)
	}
	if ct, etag, err := ValidateAndDetectAvatar(makeTestJPEG(t)); err != nil || ct != "image/jpeg" || etag == "" {
		t.Fatalf("expected valid JPEG, got ct=%q etag=%q err=%v", ct, etag, err)
	}
	if ct, etag, err := ValidateAndDetectAvatar(makeTestWebPVP8L()); err != nil || ct != "image/webp" || etag == "" {
		t.Fatalf("expected valid WebP, got ct=%q etag=%q err=%v", ct, etag, err)
	}

	// Reject oversized > 2 MiB with 413.
	oversized := append(makeTestPNG(t), bytes.Repeat([]byte{0x00}, protocol.MaxUserAvatarBytes)...)
	_, _, err := ValidateAndDetectAvatar(oversized)
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >2MiB avatar, got %v", err)
	}

	// Reject SVG, HTML/JS, GIF, empty, and corrupted image payloads.
	badPayloads := [][]byte{
		nil,
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		[]byte(`<!DOCTYPE html><script>alert(1)</script>`),
		[]byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"),
		append([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, []byte("not-a-valid-png-ihdr")...),
		{0xFF, 0xD8, 0xFF, 0x00, 0x01, 0x02},
		[]byte("RIFF\x14\x00\x00\x00WEBPVP8L\x06\x00\x00\x00\x00\x00\x00\x00\x00\x00"),
	}
	for i, payload := range badPayloads {
		if ct, _, err := ValidateAndDetectAvatar(payload); err == nil {
			t.Fatalf("case %d: expected bad payload to be rejected, got ct=%q", i, ct)
		}
	}
}

func makeSyntheticPNGWithDims(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
	var ihdr bytes.Buffer
	ihdr.WriteString("IHDR")
	_ = binary.Write(&ihdr, binary.BigEndian, w)
	_ = binary.Write(&ihdr, binary.BigEndian, h)
	ihdr.Write([]byte{8, 2, 0, 0, 0}) // 8-bit RGB
	_ = binary.Write(&buf, binary.BigEndian, uint32(13))
	buf.Write(ihdr.Bytes())
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(ihdr.Bytes()))
	return buf.Bytes()
}

func makeVP8XStub(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+10))
	buf.WriteString("WEBP")
	buf.WriteString("VP8X")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(10))
	wMinus := w - 1
	hMinus := h - 1
	buf.Write([]byte{
		0x00, 0x00, 0x00, 0x00,
		byte(wMinus), byte(wMinus >> 8), byte(wMinus >> 16),
		byte(hMinus), byte(hMinus >> 8), byte(hMinus >> 16),
	})
	return buf.Bytes()
}

func makeVP8XWithVP8L(w, h uint32) []byte {
	vp8l := []byte{0x2F, 0x00, 0x00, 0x00, 0x00, 0x00}
	riffSize := uint32(4 + (8 + 10) + (8 + len(vp8l)))
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, riffSize)
	buf.WriteString("WEBP")
	buf.WriteString("VP8X")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(10))
	wMinus := w - 1
	hMinus := h - 1
	buf.Write([]byte{
		0x00, 0x00, 0x00, 0x00,
		byte(wMinus), byte(wMinus >> 8), byte(wMinus >> 16),
		byte(hMinus), byte(hMinus >> 8), byte(hMinus >> 16),
	})
	buf.WriteString("VP8L")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(vp8l)))
	buf.Write(vp8l)
	return buf.Bytes()
}

func TestValidateAndDetectAvatar_PixelLimitsAndStrictVP8X(t *testing.T) {
	// 5000x5000 PNG exceeds MaxUserAvatarDimension (4096) & MaxUserAvatarPixels (16M)
	if _, _, err := ValidateAndDetectAvatar(makeSyntheticPNGWithDims(5000, 5000)); err == nil {
		t.Fatal("expected 5000x5000 PNG to be rejected")
	}
	// 4096x4096 PNG is exactly at the allowed upper bound
	if ct, _, err := ValidateAndDetectAvatar(makeSyntheticPNGWithDims(4096, 4096)); err != nil || ct != "image/png" {
		t.Fatalf("expected 4096x4096 PNG to be accepted, got ct=%q err=%v", ct, err)
	}
	// 30-byte VP8X stub without any VP8/VP8L frame chunk must be rejected
	if _, _, err := ValidateAndDetectAvatar(makeVP8XStub(64, 64)); err == nil {
		t.Fatal("expected 30-byte VP8X stub without image frame to be rejected")
	}
	// Valid VP8X + VP8L within bounds must be accepted
	if ct, _, err := ValidateAndDetectAvatar(makeVP8XWithVP8L(64, 64)); err != nil || ct != "image/webp" {
		t.Fatalf("expected valid VP8X+VP8L to be accepted, got ct=%q err=%v", ct, err)
	}
	// VP8X with oversized canvas must be rejected
	if _, _, err := ValidateAndDetectAvatar(makeVP8XWithVP8L(5000, 5000)); err == nil {
		t.Fatal("expected VP8X with 5000x5000 canvas to be rejected")
	}
}

func TestConcurrentRefreshOnlyOneSucceeds(t *testing.T) {
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, cache, bus, ServiceConfig{
		JWTSecret:       "test-jwt-secret-key-at-least-32-bytes",
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 24 * time.Hour,
	})

	pwHash, err := HashPassword("Password123!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	u, err := st.CreateUser(context.Background(), store.User{
		Email:        "race-refresh@fairy.test",
		PasswordHash: pwHash,
		Nickname:     "RaceUser",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
		TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	loginResp, err := svc.Login(context.Background(), protocol.LoginRequest{
		Email:    u.Email,
		Password: "Password123!",
		DeviceID: "dev-1",
		Platform: protocol.PlatformMacOS,
	}, "test-ip")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	const workers = 8
	start := make(chan struct{})
	var succeeded atomic.Int32
	var failed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, rErr := svc.Refresh(context.Background(), protocol.RefreshRequest{RefreshToken: loginResp.RefreshToken}); rErr == nil {
				succeeded.Add(1)
			} else {
				failed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if succeeded.Load() != 1 || failed.Load() != workers-1 {
		t.Fatalf("expected exactly 1 concurrent Refresh to succeed, got succeeded=%d failed=%d", succeeded.Load(), failed.Load())
	}
}

func TestConcurrentRefreshAndChangePasswordConsistent(t *testing.T) {
	for iter := 0; iter < 5; iter++ {
		st := store.NewMemoryStore()
		cache := realtime.NewMemoryStateCache()
		bus := realtime.NewMemoryBus()
		svc := NewService(st, cache, bus, ServiceConfig{
			JWTSecret:       "test-jwt-secret-key-at-least-32-bytes",
			AccessTokenTTL:  15 * time.Minute,
			RefreshTokenTTL: 24 * time.Hour,
		})

		pwHash, err := HashPassword("OldPassword123!")
		if err != nil {
			t.Fatalf("HashPassword: %v", err)
		}
		u, err := st.CreateUser(context.Background(), store.User{
			Email:        "race-chpwd@fairy.test",
			PasswordHash: pwHash,
			Nickname:     "Carol",
			Role:         protocol.RoleUser,
			Status:       protocol.UserStatusActive,
			TokenVersion: 1,
		})
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		dev1, err := svc.Login(context.Background(), protocol.LoginRequest{
			Email:    u.Email,
			Password: "OldPassword123!",
			DeviceID: "dev-1",
			Platform: protocol.PlatformMacOS,
		}, "test-ip-1")
		if err != nil {
			t.Fatalf("Login dev1: %v", err)
		}
		dev2, err := svc.Login(context.Background(), protocol.LoginRequest{
			Email:    u.Email,
			Password: "OldPassword123!",
			DeviceID: "dev-2",
			Platform: protocol.PlatformWindows,
		}, "test-ip-2")
		if err != nil {
			t.Fatalf("Login dev2: %v", err)
		}
		dev1Claims, err := svc.Signer().VerifyAccessToken(dev1.AccessToken)
		if err != nil {
			t.Fatalf("VerifyAccessToken: %v", err)
		}

		start := make(chan struct{})
		var (
			wg           sync.WaitGroup
			refreshedTok string
			refreshErr   error
			changeErr    error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			resp, rErr := svc.Refresh(context.Background(), protocol.RefreshRequest{RefreshToken: dev2.RefreshToken})
			refreshErr = rErr
			if rErr == nil {
				refreshedTok = resp.RefreshToken
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			_, changeErr = svc.ChangePassword(context.Background(), u.ID, dev1Claims.SessionID, protocol.ChangePasswordRequest{
				CurrentPassword: "OldPassword123!",
				NewPassword:     "NewPassword456!",
			})
		}()
		close(start)
		wg.Wait()

		if changeErr != nil {
			t.Fatalf("iter %d: ChangePassword failed: %v", iter, changeErr)
		}
		// Regardless of which goroutine won the lock first, dev2 MUST NOT have any surviving refresh token!
		if refreshErr == nil && refreshedTok != "" {
			if _, err := svc.Refresh(context.Background(), protocol.RefreshRequest{RefreshToken: refreshedTok}); err == nil {
				t.Fatalf("iter %d: dev2 rotated refresh token survived concurrent ChangePassword!", iter)
			}
		}
		// And dev1 MUST still be valid!
		if _, err := svc.Refresh(context.Background(), protocol.RefreshRequest{RefreshToken: dev1.RefreshToken}); err != nil {
			t.Fatalf("iter %d: dev1 session should survive ChangePassword, got err=%v", iter, err)
		}
	}
}

func TestRefresh_RebindsPushTokensAndLogoutDeletesThem(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, cache, bus, ServiceConfig{
		JWTSecret:       "test-jwt-secret-key-at-least-32-bytes",
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 24 * time.Hour,
	})

	pwHash, err := HashPassword("Password123!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	u, err := st.CreateUser(ctx, store.User{
		Email:        "refresh-push@fairy.test",
		PasswordHash: pwHash,
		Nickname:     "MobileUser",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
		TokenVersion: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	loginResp, err := svc.Login(ctx, protocol.LoginRequest{
		Email:    u.Email,
		Password: "Password123!",
		DeviceID: "iphone-15",
		Platform: protocol.PlatformIOS,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	oldClaims, err := svc.Signer().VerifyAccessToken(loginResp.AccessToken)
	if err != nil {
		t.Fatalf("VerifyAccessToken old: %v", err)
	}

	pushTok := strings.Repeat("f", 64)
	if _, err := st.UpsertPushToken(ctx, store.UserPushToken{
		UserID:      u.ID,
		SessionID:   oldClaims.SessionID,
		DeviceID:    "iphone-15",
		Platform:    "ios",
		Environment: "production",
		PushToken:   pushTok,
		BundleID:    "com.fairy.app",
		Timezone:    "UTC",
	}); err != nil {
		t.Fatalf("UpsertPushToken: %v", err)
	}

	refreshed, err := svc.Refresh(ctx, protocol.RefreshRequest{RefreshToken: loginResp.RefreshToken})
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	newClaims, err := svc.Signer().VerifyAccessToken(refreshed.AccessToken)
	if err != nil {
		t.Fatalf("VerifyAccessToken new: %v", err)
	}
	if newClaims.SessionID == "" || newClaims.SessionID == oldClaims.SessionID {
		t.Fatalf("expected rotated session ID, old=%q new=%q", oldClaims.SessionID, newClaims.SessionID)
	}

	activeTokens, err := st.ListActivePushTokensByUserID(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListActivePushTokensByUserID: %v", err)
	}
	if len(activeTokens) != 1 || activeTokens[0].SessionID != newClaims.SessionID || activeTokens[0].PushToken != pushTok {
		t.Fatalf("expected push token rebound to new session %s, got %+v", newClaims.SessionID, activeTokens)
	}

	// Subsequent logout of the refreshed session MUST physically delete the rebound push token.
	if err := svc.LogoutWithSession(ctx, u.ID, newClaims.SessionID, protocol.LogoutRequest{
		RefreshToken: refreshed.RefreshToken,
	}); err != nil {
		t.Fatalf("LogoutWithSession: %v", err)
	}
	remaining, err := st.ListActivePushTokensByUserID(ctx, u.ID)
	if err != nil {
		t.Fatalf("ListActivePushTokensByUserID after logout: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected 0 push tokens after logout, got %+v", remaining)
	}
	// Verify physical deletion (no orphan rows left bound to either old or new session).
	if nOld, _ := st.DeletePushTokensBySessionID(ctx, oldClaims.SessionID); nOld != 0 {
		t.Fatalf("expected 0 orphan push tokens on old session, got %d", nOld)
	}
	if nNew, _ := st.DeletePushTokensBySessionID(ctx, newClaims.SessionID); nNew != 0 {
		t.Fatalf("expected 0 remaining push tokens on new session, got %d", nNew)
	}
}
