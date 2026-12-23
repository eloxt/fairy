package config

import (
	"strings"
	"testing"
)

func TestLoadFromEnv_RejectsDefaultJWTSecretInProd(t *testing.T) {
	t.Setenv("FAIRY_ENV", "prod")
	t.Setenv("FAIRY_JWT_SECRET", "")
	if _, err := LoadFromEnv(""); err == nil {
		t.Fatalf("expected error when FAIRY_ENV=prod and FAIRY_JWT_SECRET is unset")
	}

	t.Setenv("FAIRY_JWT_SECRET", DefaultDevJWTSecret)
	if _, err := LoadFromEnv(""); err == nil {
		t.Fatalf("expected error when FAIRY_ENV=prod and FAIRY_JWT_SECRET uses default dev secret")
	}

	t.Setenv("FAIRY_JWT_SECRET", "prod-strong-random-secret-key-at-least-32-chars")
	cfg, err := LoadFromEnv("")
	if err != nil {
		t.Fatalf("expected valid prod config with custom JWT secret, got: %v", err)
	}
	if cfg.IsDevEnv() {
		t.Fatalf("expected IsDevEnv()=false for prod")
	}
	if cfg.TrustProxy {
		t.Fatalf("expected TrustProxy default false")
	}

	// Dev env allows default secret
	t.Setenv("FAIRY_ENV", "dev")
	t.Setenv("FAIRY_JWT_SECRET", "")
	devCfg, err := LoadFromEnv("")
	if err != nil {
		t.Fatalf("dev env should allow default secret: %v", err)
	}
	if !devCfg.IsDevEnv() {
		t.Fatalf("expected IsDevEnv()=true for dev")
	}
}

func TestSecretBox_EncryptDecryptAndMask(t *testing.T) {
	secretKey := "my-server-jwt-secret-key-for-aes-256-gcm"
	plain := "sk-proj-1234567890abcdef"

	cipher1, err := EncryptSecret(secretKey, plain)
	if err != nil {
		t.Fatalf("EncryptSecret 1: %v", err)
	}
	cipher2, err := EncryptSecret(secretKey, plain)
	if err != nil {
		t.Fatalf("EncryptSecret 2: %v", err)
	}
	if !strings.HasPrefix(cipher1, "enc:v1:") {
		t.Fatalf("expected enc:v1: prefix, got %q", cipher1)
	}
	if cipher1 == cipher2 {
		t.Fatalf("expected unique nonces for identical plaintexts")
	}
	if strings.Contains(cipher1, plain) {
		t.Fatalf("ciphertext must not contain plaintext")
	}

	got, err := DecryptSecret(secretKey, cipher1)
	if err != nil {
		t.Fatalf("DecryptSecret: %v", err)
	}
	if got != plain {
		t.Fatalf("DecryptSecret = %q, want %q", got, plain)
	}

	if _, err := DecryptSecret("wrong-secret-key", cipher1); err == nil {
		t.Fatalf("expected decryption failure with wrong key")
	}

	// Legacy unencrypted passthrough
	legacy, err := DecryptSecret(secretKey, "plain-legacy-value")
	if err != nil || legacy != "plain-legacy-value" {
		t.Fatalf("legacy passthrough failed: %q err=%v", legacy, err)
	}

	masked := MaskAPIKey(plain)
	if masked == plain || !strings.Contains(masked, "****") || !strings.HasSuffix(masked, "cdef") {
		t.Fatalf("unexpected masked key: %q", masked)
	}
	if MaskAPIKey("") != "" {
		t.Fatalf("expected empty mask for empty input")
	}
	if MaskAPIKey("abcd") != "****" {
		t.Fatalf("expected **** for short key, got %q", MaskAPIKey("abcd"))
	}
}
