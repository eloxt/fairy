package auth

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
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
