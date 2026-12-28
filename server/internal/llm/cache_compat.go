package llm

import (
	"strings"

	"github.com/eloxt/fairy/server/internal/realtime"
)

const (
	CacheCompatTTL = ProviderCompatTTL
)

// CacheCompatStore is retained as an alias to ProviderCompatStore for backwards compatibility.
type CacheCompatStore = ProviderCompatStore

// NewCacheCompatStore creates a bounded ProviderCompatStore backed by cache.
func NewCacheCompatStore(cache realtime.StateCache) *CacheCompatStore {
	return NewProviderCompatStore(cache)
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
		strings.Contains(lower, "extra_forbidden") ||
		strings.Contains(lower, "unexpected field") ||
		strings.Contains(lower, "unknown field") ||
		strings.Contains(lower, "unrecognized field")) &&
		(strings.Contains(lower, "cache") || strings.Contains(lower, "system") || strings.Contains(lower, "tools")) {
		return true
	}
	return false
}
