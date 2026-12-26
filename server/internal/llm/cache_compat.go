package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
)

const (
	CacheCompatTTL       = 24 * time.Hour // OPS-2: finite TTL (Valkey noeviction safe)
	cacheCompatKeyPrefix = "fairy:cache_compat:"
)

// CacheCompatStore tracks (endpoint_hash, model_id) compatibility downgrade state for cache_control.
type CacheCompatStore struct {
	cache realtime.StateCache
	mu    sync.RWMutex
	local map[string]time.Time
	nowFn func() time.Time
}

func NewCacheCompatStore(cache realtime.StateCache) *CacheCompatStore {
	return &CacheCompatStore{
		cache: cache,
		local: make(map[string]time.Time),
		nowFn: func() time.Time { return time.Now().UTC() },
	}
}

func cacheCompatKey(model store.Model) string {
	baseURL := ""
	if model.BaseURL != nil {
		baseURL = strings.TrimRight(strings.ToLower(strings.TrimSpace(*model.BaseURL)), "/")
	}
	raw := string(model.Provider) + "|" + baseURL + "|" + strings.TrimSpace(model.ProviderModelID)
	sum := sha256.Sum256([]byte(raw))
	return cacheCompatKeyPrefix + hex.EncodeToString(sum[:8])
}

func (s *CacheCompatStore) IsDowngraded(ctx context.Context, model store.Model) bool {
	if s == nil {
		return false
	}
	key := cacheCompatKey(model)
	now := s.nowFn()

	s.mu.RLock()
	exp, ok := s.local[key]
	s.mu.RUnlock()
	if ok && now.Before(exp) {
		return true
	}
	if ok && !now.Before(exp) {
		s.mu.Lock()
		delete(s.local, key)
		s.mu.Unlock()
	}

	if s.cache != nil {
		if val, found, err := s.cache.GetKV(ctx, key); err == nil && found && len(val) > 0 {
			s.mu.Lock()
			s.local[key] = now.Add(CacheCompatTTL)
			s.mu.Unlock()
			return true
		}
	}
	return false
}

func (s *CacheCompatStore) MarkDowngraded(ctx context.Context, model store.Model) {
	if s == nil {
		return
	}
	key := cacheCompatKey(model)
	now := s.nowFn()

	s.mu.Lock()
	s.local[key] = now.Add(CacheCompatTTL)
	s.mu.Unlock()

	if s.cache != nil {
		_ = s.cache.SetKV(ctx, key, []byte("1"), CacheCompatTTL)
	}
}

func (s *CacheCompatStore) Invalidate(ctx context.Context, model store.Model) {
	if s == nil {
		return
	}
	key := cacheCompatKey(model)
	s.mu.Lock()
	delete(s.local, key)
	s.mu.Unlock()

	if s.cache != nil {
		_ = s.cache.DeleteKV(ctx, key)
	}
}

// IsCacheControlError detects upstream HTTP 4xx or HTTP 200 first-SSE-event errors caused by
// unsupported cache_control / prompt caching fields on third-party relays.
func IsCacheControlError(statusCode int, detail string) bool {
	if statusCode != 200 && (statusCode < 400 || statusCode >= 500) {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(detail))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "cache_control") ||
		strings.Contains(lower, "prompt_cache_key") ||
		strings.Contains(lower, "prompt_caching") ||
		strings.Contains(lower, "prompt caching") {
		return true
	}
	if strings.Contains(lower, "ephemeral") &&
		(strings.Contains(lower, "invalid") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "unknown") || strings.Contains(lower, "unexpected")) {
		return true
	}
	if (strings.Contains(lower, "extra inputs are not permitted") ||
		strings.Contains(lower, "unexpected field") ||
		strings.Contains(lower, "unknown field") ||
		strings.Contains(lower, "unrecognized field")) &&
		(strings.Contains(lower, "cache") || strings.Contains(lower, "system") || strings.Contains(lower, "tools")) {
		return true
	}
	return false
}
