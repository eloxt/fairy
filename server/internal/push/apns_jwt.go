package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const defaultAPNsJWTRefreshWindow = 48 * time.Minute

// APNsTokenProvider signs and caches ES256 provider JWTs for APNs HTTP/2 authentication.
type APNsTokenProvider struct {
	keyID         string
	teamID        string
	key           *ecdsa.PrivateKey
	refreshWindow time.Duration
	nowFn         func() time.Time

	mu          sync.RWMutex
	cachedToken string
	cachedAt    time.Time
}

func NewAPNsTokenProvider(keyID, teamID string, key *ecdsa.PrivateKey) (*APNsTokenProvider, error) {
	keyID = strings.TrimSpace(keyID)
	teamID = strings.TrimSpace(teamID)
	if keyID == "" || teamID == "" {
		return nil, errors.New("apns key_id and team_id are required")
	}
	if key == nil || key.Curve != elliptic.P256() {
		return nil, errors.New("apns private key must be an ECDSA P-256 key")
	}
	return &APNsTokenProvider{
		keyID:         keyID,
		teamID:        teamID,
		key:           key,
		refreshWindow: defaultAPNsJWTRefreshWindow,
		nowFn:         time.Now,
	}, nil
}

// ParseECDSAP256PrivateKey parses an Apple .p8 PKCS#8 (or SEC1 EC) private key from raw PEM,
// escaped-\n PEM, or Base64-encoded PEM/DER.
func ParseECDSAP256PrivateKey(raw string) (*ecdsa.PrivateKey, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty private key")
	}
	normalized := strings.ReplaceAll(trimmed, `\n`, "\n")

	var der []byte
	if block, _ := pem.Decode([]byte(normalized)); block != nil {
		der = block.Bytes
	} else {
		decoded, err := decodeBase64Flexible(trimmed)
		if err != nil {
			return nil, fmt.Errorf("decode apns private key: %w", err)
		}
		if block, _ := pem.Decode(decoded); block != nil {
			der = block.Bytes
		} else {
			der = decoded
		}
	}

	if parsed, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		ecKey, ok := parsed.(*ecdsa.PrivateKey)
		if !ok {
			return nil, errors.New("apns private key is not ECDSA")
		}
		if ecKey.Curve != elliptic.P256() {
			return nil, errors.New("apns private key must use P-256 curve")
		}
		return ecKey, nil
	}
	if ecKey, err := x509.ParseECPrivateKey(der); err == nil {
		if ecKey.Curve != elliptic.P256() {
			return nil, errors.New("apns private key must use P-256 curve")
		}
		return ecKey, nil
	}
	return nil, errors.New("failed to parse apns PKCS#8 ECDSA P-256 private key")
}

func decodeBase64Flexible(s string) ([]byte, error) {
	clean := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if out, err := enc.DecodeString(clean); err == nil {
			return out, nil
		}
	}
	return nil, errors.New("invalid base64 encoding")
}

func (p *APNsTokenProvider) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Token returns a cached APNs ES256 provider JWT, refreshing it every 48 minutes.
func (p *APNsTokenProvider) Token() (string, error) {
	now := p.now()
	p.mu.RLock()
	if p.cachedToken != "" && now.Sub(p.cachedAt) < p.refreshWindow && !now.Before(p.cachedAt) {
		tok := p.cachedToken
		p.mu.RUnlock()
		return tok, nil
	}
	p.mu.RUnlock()

	p.mu.Lock()
	defer p.mu.Unlock()
	now = p.now()
	if p.cachedToken != "" && now.Sub(p.cachedAt) < p.refreshWindow && !now.Before(p.cachedAt) {
		return p.cachedToken, nil
	}

	tok, err := p.signAt(now)
	if err != nil {
		return "", err
	}
	p.cachedToken = tok
	p.cachedAt = now
	return tok, nil
}

func (p *APNsTokenProvider) signAt(now time.Time) (string, error) {
	headerBytes, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}{
		Alg: "ES256",
		Kid: p.keyID,
	})
	if err != nil {
		return "", err
	}
	claimsBytes, err := json.Marshal(struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
	}{
		Iss: p.teamID,
		Iat: now.Unix(),
	})
	if err != nil {
		return "", err
	}

	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." + base64.RawURLEncoding.EncodeToString(claimsBytes)
	digest := sha256.Sum256([]byte(signingInput))

	r, s, err := ecdsa.Sign(rand.Reader, p.key, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign apns es256 jwt: %w", err)
	}
	// JWS RFC 7515 ES256 requires fixed 64-byte big-endian r(32) || s(32), NOT ASN.1 DER.
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])

	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}
