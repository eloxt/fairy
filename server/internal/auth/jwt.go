package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

var (
	ErrInvalidToken = errors.New("invalid token")
	ErrExpiredToken = errors.New("token expired")
)

type AccessClaims struct {
	UserID       string            `json:"uid"`
	Role         protocol.UserRole `json:"role"`
	TokenVersion int               `json:"tv"`
	SessionID    string            `json:"sid,omitempty"`
	IssuedAt     int64             `json:"iat"`
	ExpiresAt    int64             `json:"exp"`
}

type TokenSigner struct {
	secret []byte
	nowFn  func() time.Time
}

func NewTokenSigner(secret string) *TokenSigner {
	return &TokenSigner{
		secret: []byte(secret),
		nowFn:  time.Now,
	}
}

func (s *TokenSigner) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

var jwtHeaderEncoded = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

func (s *TokenSigner) SignAccessToken(userID string, role protocol.UserRole, tokenVersion int, ttl time.Duration) (string, time.Time, error) {
	return s.SignAccessTokenWithSession(userID, role, tokenVersion, "", ttl)
}

func (s *TokenSigner) SignAccessTokenWithSession(userID string, role protocol.UserRole, tokenVersion int, sessionID string, ttl time.Duration) (string, time.Time, error) {
	now := s.now().UTC()
	exp := now.Add(ttl)
	claims := AccessClaims{
		UserID:       userID,
		Role:         role,
		TokenVersion: tokenVersion,
		SessionID:    sessionID,
		IssuedAt:     now.Unix(),
		ExpiresAt:    exp.Unix(),
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", time.Time{}, err
	}
	payloadEncoded := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signingInput := jwtHeaderEncoded + "." + payloadEncoded
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(signingInput))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, exp, nil
}

func (s *TokenSigner) VerifyAccessToken(token string) (AccessClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return AccessClaims{}, ErrInvalidToken
	}
	if parts[0] != jwtHeaderEncoded {
		return AccessClaims{}, ErrInvalidToken
	}
	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(signingInput))
	expectedSig := mac.Sum(nil)

	providedSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(providedSig, expectedSig) {
		return AccessClaims{}, ErrInvalidToken
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return AccessClaims{}, ErrInvalidToken
	}
	var claims AccessClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return AccessClaims{}, ErrInvalidToken
	}
	if claims.UserID == "" || claims.TokenVersion <= 0 {
		return AccessClaims{}, ErrInvalidToken
	}
	if s.now().UTC().Unix() >= claims.ExpiresAt {
		return AccessClaims{}, ErrExpiredToken
	}
	return claims, nil
}
