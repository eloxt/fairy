package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	secretPrefix                    = "enc:v1:"
	SettingKeyDecisionConfig        = "decision_config"
	DefaultDecisionPriceInputMicros = int64(100_000) // $0.10 / 1M input tokens
)

// StoredEmbeddingConfig is persisted in system_settings["embedding_config"].
type StoredEmbeddingConfig struct {
	Provider         string `json:"provider"`
	BaseURL          string `json:"base_url"`
	ProviderModelID  string `json:"provider_model_id"`
	DisplayName      string `json:"display_name"`
	APIKeyCiphertext string `json:"api_key_ciphertext,omitempty"`
	Dimensions       int    `json:"dimensions"`
	PriceInputMicros int64  `json:"price_input_micros"`
	Enabled          bool   `json:"enabled"`
}

// StoredDecisionConfig is persisted in system_settings["decision_config"].
type StoredDecisionConfig struct {
	Enabled          bool   `json:"enabled"`
	Protocol         string `json:"protocol"`
	BaseURL          string `json:"base_url"`
	APIKeyCiphertext string `json:"api_key_ciphertext,omitempty"`
	ModelID          string `json:"model_id"`
	DisplayName      string `json:"display_name"`
	PriceInputMicros int64  `json:"price_input_micros"`
	AllowPrivateIP   bool   `json:"allow_private_ip"`
}

func deriveAESKey(secretKey string) []byte {
	key := strings.TrimSpace(secretKey)
	if key == "" {
		key = DefaultDevJWTSecret
	}
	sum := sha256.Sum256([]byte("fairy:secretbox:v1:" + key))
	return sum[:]
}

// EncryptSecret encrypts plaintext using AES-256-GCM with a key derived from secretKey.
func EncryptSecret(secretKey, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	block, err := aes.NewCipher(deriveAESKey(secretKey))
	if err != nil {
		return "", fmt.Errorf("create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("create gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return secretPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// DecryptSecret decrypts an AES-256-GCM ciphertext produced by EncryptSecret.
// If ciphertext does not carry the "enc:v1:" prefix, it is returned as-is for legacy compatibility.
func DecryptSecret(secretKey, ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if !strings.HasPrefix(ciphertext, secretPrefix) {
		return ciphertext, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, secretPrefix))
	if err != nil {
		return "", fmt.Errorf("decode secret: %w", err)
	}
	block, err := aes.NewCipher(deriveAESKey(secretKey))
	if err != nil {
		return "", fmt.Errorf("create cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("create gcm: %w", err)
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	nonce := raw[:gcm.NonceSize()]
	payload := raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, payload, nil)
	if err != nil {
		return "", fmt.Errorf("decrypt secret: %w", err)
	}
	return string(plain), nil
}

// MaskAPIKey returns a masked representation of an API key (never returning the full secret).
func MaskAPIKey(plain string) string {
	trimmed := strings.TrimSpace(plain)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	n := len(runes)
	if n <= 4 {
		return "****"
	}
	if n <= 8 {
		return "****" + string(runes[n-2:])
	}
	prefixLen := 3
	if strings.HasPrefix(trimmed, "sk-") {
		prefixLen = 3
	}
	return string(runes[:prefixLen]) + "****" + string(runes[n-4:])
}
