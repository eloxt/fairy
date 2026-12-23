package auth

import (
	"testing"
	"time"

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

	token, exp, err := signer.SignAccessToken("user-123", protocol.RoleAdmin, 4, 15*time.Minute)
	if err != nil {
		t.Fatalf("SignAccessToken: %v", err)
	}
	if !exp.Equal(now.Add(15 * time.Minute)) {
		t.Fatalf("unexpected exp %v", exp)
	}

	claims, err := signer.VerifyAccessToken(token)
	if err != nil {
		t.Fatalf("VerifyAccessToken: %v", err)
	}
	if claims.UserID != "user-123" || claims.Role != protocol.RoleAdmin || claims.TokenVersion != 4 {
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
