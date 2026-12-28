package llm

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// CompatParam identifies a system-added optional LLM request parameter or protocol capability
// that can be automatically downgraded and remembered per (normalizedBaseURL, lowerModelID).
// User business fields (model, messages, input, tools, temperature, max_tokens, etc.) are
// strictly excluded and must never be stripped.
type CompatParam string

const (
	ParamCacheControl         CompatParam = "cache_control"
	ParamPromptCacheKey       CompatParam = "prompt_cache_key"
	ParamPromptCacheRetention CompatParam = "prompt_cache_retention"
	ParamToolChoiceNone       CompatParam = "tool_choice_none"
	ParamStreamOptions        CompatParam = "stream_options"
	ParamStore                CompatParam = "store"
	ParamInclude              CompatParam = "include"
	ParamContextManagement    CompatParam = "context_management"
	ParamResponsesUnsupported CompatParam = "responses_unsupported"
	ParamNativePDFUnsupported CompatParam = "native_pdf_unsupported"
)

const (
	ProviderCompatTTL        = 24 * time.Hour // Finite TTL (Valkey noeviction safe)
	providerCompatKeyPrefix  = "fairy:llm_compat:"
	defaultCompatMaxEntries  = 4096
	maxParamRefusedRetries   = 4
)

var allowedCompatParams = map[CompatParam]bool{
	ParamCacheControl:         true,
	ParamPromptCacheKey:       true,
	ParamPromptCacheRetention: true,
	ParamToolChoiceNone:       true,
	ParamStreamOptions:        true,
	ParamStore:                true,
	ParamInclude:              true,
	ParamContextManagement:    true,
	ParamResponsesUnsupported: true,
	ParamNativePDFUnsupported: true,
}

// IsAllowedCompatParam reports whether p is in the strict system-optional downgrade whitelist.
func IsAllowedCompatParam(p CompatParam) bool {
	return allowedCompatParams[p]
}

// ErrParamRefused indicates the upstream rejected one or more system-added optional parameters.
var ErrParamRefused = errors.New("upstream refused optional parameter")

// ParamRefusedError carries the exact subset of system-added optional parameters rejected by upstream.
type ParamRefusedError struct {
	StatusCode int
	Params     []CompatParam
	Detail     string
}

func (e *ParamRefusedError) Error() string {
	names := make([]string, 0, len(e.Params))
	for _, p := range e.Params {
		names = append(names, string(p))
	}
	return fmt.Sprintf("%s [%s] (http=%d): %s", ErrParamRefused.Error(), strings.Join(names, ","), e.StatusCode, e.Detail)
}

func (e *ParamRefusedError) Unwrap() error {
	for _, p := range e.Params {
		if p == ParamCacheControl {
			return ErrCacheControlUnsupported
		}
	}
	return ErrParamRefused
}

type compatLRUEntry struct {
	key       string
	params    map[CompatParam]struct{}
	expiresAt time.Time
}

// ProviderCompatStore tracks per-(normalizedBaseURL, lowerModelID) refused optional parameters
// using a two-tier cache: shared realtime.StateCache (Redis, prefix "fairy:llm_compat:", 24h TTL)
// backed by a bounded in-process LRU (maxEntries = 4096) to prevent unbounded memory growth.
type ProviderCompatStore struct {
	cache      realtime.StateCache
	maxEntries int
	mu         sync.Mutex
	lru        *list.List
	entries    map[string]*list.Element
	nowFn      func() time.Time
}

func NewProviderCompatStore(cache realtime.StateCache) *ProviderCompatStore {
	return NewProviderCompatStoreWithLimit(cache, defaultCompatMaxEntries)
}

func NewProviderCompatStoreWithLimit(cache realtime.StateCache, maxEntries int) *ProviderCompatStore {
	if maxEntries <= 0 {
		maxEntries = defaultCompatMaxEntries
	}
	return &ProviderCompatStore{
		cache:      cache,
		maxEntries: maxEntries,
		lru:        list.New(),
		entries:    make(map[string]*list.Element),
		nowFn:      func() time.Time { return time.Now().UTC() },
	}
}

// NormalizeCompatBaseURL normalizes a model's base URL by removing query params, fragments,
// userinfo, and trailing slashes, and lowercasing scheme+host. Never includes API keys.
func NormalizeCompatBaseURL(provider protocol.ModelProvider, baseURL *string) string {
	raw := ""
	if baseURL != nil {
		raw = strings.TrimSpace(*baseURL)
	}
	if raw == "" {
		switch provider {
		case protocol.ProviderAnthropic:
			raw = defaultAnthropicBaseURL
		case protocol.ProviderGemini:
			raw = defaultGeminiBaseURL
		default:
			raw = defaultOpenAIBaseURL
		}
	}
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
		u.User = nil
		u.RawQuery = ""
		u.Fragment = ""
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		u.Path = strings.TrimRight(u.Path, "/")
		return strings.TrimRight(u.String(), "/")
	}
	if idx := strings.IndexAny(raw, "?#"); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(raw)), "/")
}

func compatStoreKey(model store.Model) string {
	normProvider := strings.ToLower(strings.TrimSpace(string(model.Provider)))
	normBase := NormalizeCompatBaseURL(model.Provider, model.BaseURL)
	normModel := strings.ToLower(strings.TrimSpace(model.ProviderModelID))
	sum := sha256.Sum256([]byte(normProvider + "\x00" + normBase + "\x00" + normModel))
	return providerCompatKeyPrefix + hex.EncodeToString(sum[:16])
}

// CompatModelKey returns the anonymized per-(provider, baseURL, modelID) cache key
// used by ProviderCompatStore (format: "fairy:llm_compat:<sha256[:16]>").
func CompatModelKey(model store.Model) string {
	return compatStoreKey(model)
}

func (s *ProviderCompatStore) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Len returns the current number of entries held in the in-process bounded LRU.
func (s *ProviderCompatStore) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lru.Len()
}

// GetRefused returns a copy of all currently refused parameters for the model's (baseURL, modelID).
func (s *ProviderCompatStore) GetRefused(ctx context.Context, model store.Model) map[CompatParam]bool {
	if s == nil {
		return nil
	}
	return s.getRefusedByKey(ctx, compatStoreKey(model))
}

func (s *ProviderCompatStore) getRefusedByKey(ctx context.Context, key string) map[CompatParam]bool {
	if s == nil || !strings.HasPrefix(key, providerCompatKeyPrefix) {
		return nil
	}
	now := s.now()

	s.mu.Lock()
	if elem, ok := s.entries[key]; ok {
		ent := elem.Value.(*compatLRUEntry)
		if now.Before(ent.expiresAt) {
			s.lru.MoveToFront(elem)
			out := make(map[CompatParam]bool, len(ent.params))
			for p := range ent.params {
				out[p] = true
			}
			s.mu.Unlock()
			return out
		}
		s.lru.Remove(elem)
		delete(s.entries, key)
	}
	s.mu.Unlock()

	if s.cache == nil {
		return nil
	}
	raw, found, err := s.cache.GetKV(ctx, key)
	if err != nil || !found || len(raw) == 0 {
		return nil
	}
	parsed := decodeCompatParams(raw)
	if len(parsed) == 0 {
		return nil
	}

	s.mu.Lock()
	s.putLocalLocked(key, parsed, now.Add(ProviderCompatTTL))
	s.mu.Unlock()

	out := make(map[CompatParam]bool, len(parsed))
	for p := range parsed {
		out[p] = true
	}
	return out
}

// IsRefused reports whether param has been recorded as refused for (baseURL, modelID).
func (s *ProviderCompatStore) IsRefused(ctx context.Context, model store.Model, param CompatParam) bool {
	if s == nil || !IsAllowedCompatParam(param) {
		return false
	}
	refused := s.GetRefused(ctx, model)
	return refused[param]
}

// IsRefusedByKey reports whether param has been recorded as refused for a precomputed compat key.
func (s *ProviderCompatStore) IsRefusedByKey(ctx context.Context, modelKey string, param CompatParam) bool {
	if s == nil || !IsAllowedCompatParam(param) {
		return false
	}
	refused := s.getRefusedByKey(ctx, modelKey)
	return refused[param]
}

// MarkRefused records one or more system-optional params as refused for (baseURL, modelID).
// Unknown/non-whitelisted params are silently ignored to protect user business fields.
func (s *ProviderCompatStore) MarkRefused(ctx context.Context, model store.Model, params ...CompatParam) {
	if s == nil || len(params) == 0 {
		return
	}
	s.MarkRefusedByKey(ctx, compatStoreKey(model), params...)
}

// MarkRefusedByKey records one or more whitelisted compat params as refused using an existing
// compat key produced by CompatModelKey.
func (s *ProviderCompatStore) MarkRefusedByKey(ctx context.Context, key string, params ...CompatParam) {
	if s == nil || len(params) == 0 || !strings.HasPrefix(key, providerCompatKeyPrefix) {
		return
	}
	var valid []CompatParam
	for _, p := range params {
		if IsAllowedCompatParam(p) {
			valid = append(valid, p)
		}
	}
	if len(valid) == 0 {
		return
	}

	now := s.now()

	merged := make(map[CompatParam]struct{}, len(valid))
	// Merge with existing Redis state if not yet cached locally so multi-replica updates don't overwrite each other.
	s.mu.Lock()
	var hasLocal bool
	if elem, ok := s.entries[key]; ok {
		ent := elem.Value.(*compatLRUEntry)
		if now.Before(ent.expiresAt) {
			hasLocal = true
			for p := range ent.params {
				merged[p] = struct{}{}
			}
		} else {
			s.lru.Remove(elem)
			delete(s.entries, key)
		}
	}
	s.mu.Unlock()

	if !hasLocal && s.cache != nil {
		if raw, found, err := s.cache.GetKV(ctx, key); err == nil && found && len(raw) > 0 {
			for p := range decodeCompatParams(raw) {
				merged[p] = struct{}{}
			}
		}
	}

	for _, p := range valid {
		merged[p] = struct{}{}
	}

	s.mu.Lock()
	if elem, ok := s.entries[key]; ok {
		ent := elem.Value.(*compatLRUEntry)
		if now.Before(ent.expiresAt) {
			for p := range ent.params {
				merged[p] = struct{}{}
			}
		}
	}
	s.putLocalLocked(key, merged, now.Add(ProviderCompatTTL))
	s.mu.Unlock()

	if s.cache != nil {
		if encoded := encodeCompatParams(merged); len(encoded) > 0 {
			_ = s.cache.SetKV(ctx, key, encoded, ProviderCompatTTL)
		}
	}
}

func (s *ProviderCompatStore) putLocalLocked(key string, params map[CompatParam]struct{}, expiresAt time.Time) {
	cp := make(map[CompatParam]struct{}, len(params))
	for p := range params {
		cp[p] = struct{}{}
	}
	if elem, ok := s.entries[key]; ok {
		ent := elem.Value.(*compatLRUEntry)
		ent.params = cp
		ent.expiresAt = expiresAt
		s.lru.MoveToFront(elem)
		return
	}
	elem := s.lru.PushFront(&compatLRUEntry{
		key:       key,
		params:    cp,
		expiresAt: expiresAt,
	})
	s.entries[key] = elem
	for s.lru.Len() > s.maxEntries {
		tail := s.lru.Back()
		if tail == nil {
			break
		}
		evicted := tail.Value.(*compatLRUEntry)
		s.lru.Remove(tail)
		delete(s.entries, evicted.key)
	}
}

// Invalidate clears all compatibility downgrade records for (baseURL, modelID).
func (s *ProviderCompatStore) Invalidate(ctx context.Context, model store.Model) {
	if s == nil {
		return
	}
	key := compatStoreKey(model)
	s.mu.Lock()
	if elem, ok := s.entries[key]; ok {
		s.lru.Remove(elem)
		delete(s.entries, key)
	}
	s.mu.Unlock()

	if s.cache != nil {
		_ = s.cache.DeleteKV(ctx, key)
	}
}

// IsDowngraded preserves backwards compatibility with legacy CacheCompatStore callers.
func (s *ProviderCompatStore) IsDowngraded(ctx context.Context, model store.Model) bool {
	return s.IsRefused(ctx, model, ParamCacheControl)
}

// MarkDowngraded preserves backwards compatibility with legacy CacheCompatStore callers.
func (s *ProviderCompatStore) MarkDowngraded(ctx context.Context, model store.Model) {
	s.MarkRefused(ctx, model, ParamCacheControl)
}

func encodeCompatParams(params map[CompatParam]struct{}) []byte {
	if len(params) == 0 {
		return nil
	}
	list := make([]string, 0, len(params))
	for p := range params {
		if IsAllowedCompatParam(p) {
			list = append(list, string(p))
		}
	}
	sort.Strings(list)
	raw, err := json.Marshal(list)
	if err != nil {
		return nil
	}
	return raw
}

func decodeCompatParams(raw []byte) map[CompatParam]struct{} {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	// Legacy scalar value "1" mapped to cache_control.
	if trimmed == "1" {
		return map[CompatParam]struct{}{ParamCacheControl: {}}
	}
	var list []string
	if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
		return nil
	}
	out := make(map[CompatParam]struct{}, len(list))
	for _, item := range list {
		p := CompatParam(strings.TrimSpace(item))
		if IsAllowedCompatParam(p) {
			out[p] = struct{}{}
		}
	}
	return out
}

var (
	// LiteLLM: does not support parameters: ['prompt_cache_key', 'store']
	reRefusedList = regexp.MustCompile(`(?i)not support param(?:eter)?s?:?\s*[\[{]([^\]}]*)[\]}]`)
	reRefusedWord = regexp.MustCompile(`[a-z_]+(?:\.[a-z_]+)*`)
	// OpenAI / Anthropic / Gemini / Go / Rust / Python / Groq single-field refusal
	reRefusedName = regexp.MustCompile(
		`(?i)(?:unsupported|unknown|unrecognized|unexpected|invalid)(?: request| keyword| body)? (?:parameter|param|argument|field|name|property)(?:s|\(s\))?(?: supplied)?\s*:?\s*[\\"'` + "`" + `]*([a-z_]+(?:\.[a-z_]+)*)` +
			`|[\\"'` + "`" + `]+([a-z_]+(?:\.[a-z_]+)*)[\\"'` + "`" + `]+(?:\s+(?:parameter|param|field|argument|option))?\s+(?:is|are)\s+(?:not supported|unsupported|not permitted|not allowed|invalid|unknown|unrecognized)`)
	// Pydantic extra_forbidden / Extra inputs are not permitted
	reRefusedExtra = regexp.MustCompile(`(?i)extra_forbidden|extra inputs are not permitted`)
	reRefusedLoc   = regexp.MustCompile(`(?i)[\\"']+body[\\"']+\s*,\s*[\\"']+([a-z_]+(?:\.[a-z_]+)*)[\\"']+|([a-z_]+(?:\.[a-z_]+)*)\s*(?::|—|-)\s*extra inputs`)
	// OpenAI error.param JSON field: "param":"prompt_cache_key"
	reJSONParamField = regexp.MustCompile(`(?i)"param"\s*:\s*"([a-z_]+(?:\.[a-z_]+)*)"`)
)

// DetectRefusedParams inspects an upstream HTTP 400/422 or HTTP 200 first-SSE-frame error message
// and returns the subset of system-added optional parameters that were both actually sent in this
// request (`sent[p] == true`) and explicitly rejected by the upstream error text.
// User business fields are never returned.
func DetectRefusedParams(statusCode int, detail string, sent map[CompatParam]bool) []CompatParam {
	if len(sent) == 0 {
		return nil
	}
	if statusCode != httpStatusOK && statusCode != 400 && statusCode != 422 {
		return nil
	}
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return nil
	}

	foundSet := make(map[CompatParam]struct{})
	addFieldName := func(rawName string) {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if name == "" {
			return
		}
		// Normalize nested names like "stream_options.include_usage" or "messages.cache_control".
		var mapped CompatParam
		switch {
		case name == "cache_control" || strings.HasSuffix(name, ".cache_control"):
			mapped = ParamCacheControl
		case name == "prompt_cache_key":
			mapped = ParamPromptCacheKey
		case name == "prompt_cache_retention":
			mapped = ParamPromptCacheRetention
		case name == "tool_choice" || name == "toolconfig" || name == "tool_config" || name == "functioncallingconfig" || strings.HasPrefix(name, "toolconfig."):
			mapped = ParamToolChoiceNone
		case name == "stream_options" || name == "include_usage" || strings.HasPrefix(name, "stream_options."):
			mapped = ParamStreamOptions
		case name == "store":
			mapped = ParamStore
		case name == "include" || name == "reasoning.encrypted_content":
			mapped = ParamInclude
		case name == "context_management":
			mapped = ParamContextManagement
		}
		if mapped != "" && IsAllowedCompatParam(mapped) && sent[mapped] {
			foundSet[mapped] = struct{}{}
		}
	}

	// 1. Structured regex extraction (LiteLLM lists, OpenAI/Anthropic/Groq/Go/Rust/Python errors, Pydantic).
	for _, m := range reRefusedList.FindAllStringSubmatch(detail, -1) {
		for _, w := range reRefusedWord.FindAllString(m[1], -1) {
			addFieldName(w)
		}
	}
	for _, m := range reRefusedName.FindAllStringSubmatch(detail, -1) {
		for _, g := range m[1:] {
			if g != "" {
				addFieldName(g)
			}
		}
	}
	if reRefusedExtra.MatchString(detail) {
		for _, m := range reRefusedLoc.FindAllStringSubmatch(detail, -1) {
			for _, g := range m[1:] {
				if g != "" {
					addFieldName(g)
				}
			}
		}
	}
	// Only trust JSON "param" field when the error text indicates the param is unsupported/unknown/invalid.
	lower := strings.ToLower(detail)
	hasRejectionCue := strings.Contains(lower, "unsupported") ||
		strings.Contains(lower, "not support") ||
		strings.Contains(lower, "unknown") ||
		strings.Contains(lower, "unrecognized") ||
		strings.Contains(lower, "unexpected") ||
		strings.Contains(lower, "not permitted") ||
		strings.Contains(lower, "not allowed") ||
		strings.Contains(lower, "extra_forbidden") ||
		strings.Contains(lower, "extra inputs") ||
		strings.Contains(lower, "invalid")
	if hasRejectionCue {
		for _, m := range reJSONParamField.FindAllStringSubmatch(detail, -1) {
			if len(m) > 1 {
				addFieldName(m[1])
			}
		}
	}

	// 2. Targeted fallbacks for unambiguous optional-parameter names when the error text has a rejection cue.
	if hasRejectionCue {
		if sent[ParamPromptCacheKey] && strings.Contains(lower, "prompt_cache_key") {
			foundSet[ParamPromptCacheKey] = struct{}{}
		}
		if sent[ParamPromptCacheRetention] && strings.Contains(lower, "prompt_cache_retention") {
			foundSet[ParamPromptCacheRetention] = struct{}{}
		}
		if sent[ParamStreamOptions] && (strings.Contains(lower, "stream_options") || strings.Contains(lower, "include_usage")) {
			foundSet[ParamStreamOptions] = struct{}{}
		}
		if sent[ParamContextManagement] && strings.Contains(lower, "context_management") {
			foundSet[ParamContextManagement] = struct{}{}
		}
		if sent[ParamToolChoiceNone] && (strings.Contains(lower, "tool_choice") || strings.Contains(lower, "toolconfig") || strings.Contains(lower, "functioncallingconfig")) {
			foundSet[ParamToolChoiceNone] = struct{}{}
		}
		if sent[ParamInclude] && strings.Contains(lower, "reasoning.encrypted_content") {
			foundSet[ParamInclude] = struct{}{}
		}
	}

	// 3. cache_control fallback (only if cache_control was actually sent, and avoid misclassifying
	// a prompt_cache_key-only error as cache_control).
	if sent[ParamCacheControl] && len(foundSet) == 0 && IsCacheControlError(statusCode, detail) {
		if !strings.Contains(lower, "prompt_cache_key") && !strings.Contains(lower, "prompt_cache_retention") {
			foundSet[ParamCacheControl] = struct{}{}
		}
	}

	if len(foundSet) == 0 {
		return nil
	}
	out := make([]CompatParam, 0, len(foundSet))
	for p := range foundSet {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

const httpStatusOK = 200
