package modelcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultCatalogURL   = "https://models.dev/api.json"
	DefaultTTL          = 12 * time.Hour
	DefaultHTTPTimeout  = 10 * time.Second
	DefaultMaxBodyBytes = 32 << 20 // 32 MiB
)

type Options struct {
	URL           string
	TTL           time.Duration
	HTTPClient    *http.Client
	CacheFilePath string
	MaxBodyBytes  int64
	NowFn         func() time.Time
}

type rawProvider struct {
	ID     string              `json:"id"`
	Name   string              `json:"name"`
	Models map[string]rawModel `json:"models"`
}

type rawModalities struct {
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

type rawModel struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Family     string         `json:"family"`
	ToolCall   bool           `json:"tool_call"`
	Attachment bool           `json:"attachment"`
	Modalities *rawModalities `json:"modalities,omitempty"`
	Limit      rawLimit       `json:"limit"`
	Cost       *rawCost       `json:"cost,omitempty"`
}

type rawLimit struct {
	Context int `json:"context"`
	Output  int `json:"output"`
}

type rawCost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

type catalogEntry struct {
	ProviderID string
	ModelID    string
	Model      rawModel
}

type catalogSnapshot struct {
	FetchedAt time.Time
	// byProvider[lowerProviderID][lowerModelID] = catalogEntry
	byProvider map[string]map[string]catalogEntry
	// providerOrder keeps deterministic sorted provider IDs.
	providerOrder []string
}

type diskCachePayload struct {
	FetchedAt time.Time              `json:"fetched_at"`
	Data      map[string]rawProvider `json:"data"`
}

type refreshFlight struct {
	done chan struct{}
	snap *catalogSnapshot
	err  error
}

// Service fetches, caches, and queries model metadata from models.dev/api.json.
// Concurrent misses are deduplicated via singleflight, and upstream outages gracefully
// fall back to stale cache or a non-fatal Found=false response.
type Service struct {
	url           string
	ttl           time.Duration
	httpClient    *http.Client
	cacheFilePath string
	maxBodyBytes  int64
	nowFn         func() time.Time

	mu          sync.Mutex
	snapshot    *catalogSnapshot
	diskChecked bool
	inFlight    *refreshFlight
}

func New(opts Options) *Service {
	u := strings.TrimSpace(opts.URL)
	if u == "" {
		u = DefaultCatalogURL
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: DefaultHTTPTimeout}
	}
	maxBytes := opts.MaxBodyBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBodyBytes
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		url:           u,
		ttl:           ttl,
		httpClient:    hc,
		cacheFilePath: strings.TrimSpace(opts.CacheFilePath),
		maxBodyBytes:  maxBytes,
		nowFn:         nowFn,
	}
}

func (s *Service) now() time.Time {
	return s.nowFn().UTC()
}

// LookupCachedOnly queries only the currently loaded in-memory cache without triggering network I/O.
func (s *Service) LookupCachedOnly(provider protocol.ModelProvider, modelID string) *protocol.ModelCatalogLookupMatch {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return nil
	}
	s.mu.Lock()
	snap := s.snapshot
	s.mu.Unlock()
	if snap == nil {
		return nil
	}
	return matchCatalog(snap, provider, modelID)
}

// Lookup resolves model parameters from models.dev (with caching, singleflight, and graceful stale fallback).
// Upstream failures never return a 5xx error; instead Found=false is returned so admins can enter values manually.
func (s *Service) Lookup(ctx context.Context, provider protocol.ModelProvider, modelID string) protocol.LookupModelMetadataResponse {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return protocol.LookupModelMetadataResponse{
			Found:   false,
			Source:  "models.dev",
			Message: "请输入模型 ID 后再查询参数",
		}
	}

	snap, stale, err := s.getSnapshot(ctx)
	if err != nil || snap == nil {
		return protocol.LookupModelMetadataResponse{
			Found:   false,
			Source:  "unavailable",
			Message: "暂时无法访问 models.dev 元数据服务，请手动填写模型参数",
		}
	}

	match := matchCatalog(snap, provider, modelID)
	if match == nil {
		msg := "未在 models.dev 中找到该模型参数，请手动填写或微调"
		if stale {
			msg = "未在本地缓存的 models.dev 数据中找到该模型参数（实时刷新暂不可用），请手动填写或微调"
		}
		return protocol.LookupModelMetadataResponse{
			Found:   false,
			Source:  "models.dev",
			Stale:   stale,
			Message: msg,
		}
	}

	return protocol.LookupModelMetadataResponse{
		Found:  true,
		Source: "models.dev",
		Stale:  stale,
		Match:  match,
	}
}

func (s *Service) getSnapshot(ctx context.Context) (*catalogSnapshot, bool, error) {
	now := s.now()

	s.mu.Lock()
	if s.snapshot == nil && !s.diskChecked && s.cacheFilePath != "" {
		s.diskChecked = true
		if diskSnap, err := s.loadDiskCache(); err == nil && diskSnap != nil {
			s.snapshot = diskSnap
		}
	}
	if s.snapshot != nil && now.Sub(s.snapshot.FetchedAt) < s.ttl {
		snap := s.snapshot
		s.mu.Unlock()
		return snap, false, nil
	}
	staleSnap := s.snapshot

	if s.inFlight != nil {
		flight := s.inFlight
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			if staleSnap != nil {
				return staleSnap, true, nil
			}
			return nil, false, ctx.Err()
		case <-flight.done:
			if flight.err == nil && flight.snap != nil {
				return flight.snap, false, nil
			}
			if staleSnap != nil {
				return staleSnap, true, nil
			}
			return nil, false, flight.err
		}
	}

	flight := &refreshFlight{done: make(chan struct{})}
	s.inFlight = flight
	s.mu.Unlock()

	// Run upstream fetch with a bounded background-derived timeout so one canceled caller
	// doesn't starve other coalesced callers waiting on the same singleflight.
	fetchTimeout := DefaultHTTPTimeout
	if s.httpClient != nil && s.httpClient.Timeout > 0 {
		fetchTimeout = s.httpClient.Timeout
	}
	fetchCtx, cancel := context.WithTimeout(context.Background(), fetchTimeout)

	go func() {
		defer cancel()
		rawProviders, fetchErr := s.fetchRemote(fetchCtx)
		var newSnap *catalogSnapshot
		if fetchErr == nil {
			fetchedAt := s.now()
			newSnap = buildSnapshot(rawProviders, fetchedAt)
			if s.cacheFilePath != "" {
				_ = s.saveDiskCache(rawProviders, fetchedAt)
			}
		}

		s.mu.Lock()
		if fetchErr == nil && newSnap != nil {
			s.snapshot = newSnap
		}
		flight.snap = newSnap
		flight.err = fetchErr
		s.inFlight = nil
		close(flight.done)
		s.mu.Unlock()
	}()

	select {
	case <-ctx.Done():
		if staleSnap != nil {
			return staleSnap, true, nil
		}
		return nil, false, ctx.Err()
	case <-flight.done:
		if flight.err == nil && flight.snap != nil {
			return flight.snap, false, nil
		}
		if staleSnap != nil {
			return staleSnap, true, nil
		}
		return nil, false, flight.err
	}
}

func (s *Service) fetchRemote(ctx context.Context) (map[string]rawProvider, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Fairy-Server/1.7")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("models.dev returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, s.maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > s.maxBodyBytes {
		return nil, fmt.Errorf("models.dev response exceeds %d bytes", s.maxBodyBytes)
	}

	var parsed map[string]rawProvider
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode models.dev catalog: %w", err)
	}
	if len(parsed) == 0 {
		return nil, fmt.Errorf("models.dev catalog is empty")
	}
	return parsed, nil
}

func (s *Service) loadDiskCache() (*catalogSnapshot, error) {
	raw, err := os.ReadFile(s.cacheFilePath)
	if err != nil {
		return nil, err
	}
	var payload diskCachePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if len(payload.Data) == 0 || payload.FetchedAt.IsZero() {
		return nil, fmt.Errorf("invalid disk cache payload")
	}
	return buildSnapshot(payload.Data, payload.FetchedAt.UTC()), nil
}

func (s *Service) saveDiskCache(data map[string]rawProvider, fetchedAt time.Time) error {
	dir := filepath.Dir(s.cacheFilePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	encoded, err := json.Marshal(diskCachePayload{
		FetchedAt: fetchedAt.UTC(),
		Data:      data,
	})
	if err != nil {
		return err
	}
	tmpPath := s.cacheFilePath + ".tmp"
	if err := os.WriteFile(tmpPath, encoded, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpPath, s.cacheFilePath)
}

func buildSnapshot(raw map[string]rawProvider, fetchedAt time.Time) *catalogSnapshot {
	byProvider := make(map[string]map[string]catalogEntry, len(raw))
	order := make([]string, 0, len(raw))
	for provKey, prov := range raw {
		pKey := strings.ToLower(strings.TrimSpace(provKey))
		if pKey == "" || len(prov.Models) == 0 {
			continue
		}
		modelsMap := make(map[string]catalogEntry, len(prov.Models))
		for mKey, mod := range prov.Models {
			canonicalID := strings.TrimSpace(mod.ID)
			if canonicalID == "" {
				canonicalID = strings.TrimSpace(mKey)
			}
			if canonicalID == "" {
				continue
			}
			lowerKey := strings.ToLower(strings.TrimSpace(mKey))
			entry := catalogEntry{
				ProviderID: provKey,
				ModelID:    canonicalID,
				Model:      mod,
			}
			modelsMap[lowerKey] = entry
			if lowerID := strings.ToLower(canonicalID); lowerID != lowerKey {
				modelsMap[lowerID] = entry
			}
		}
		if len(modelsMap) > 0 {
			byProvider[pKey] = modelsMap
			order = append(order, pKey)
		}
	}
	sort.Strings(order)
	return &catalogSnapshot{
		FetchedAt:     fetchedAt,
		byProvider:    byProvider,
		providerOrder: order,
	}
}

var (
	reTrailingYYYYMMDD   = regexp.MustCompile(`-(20\d{6})$`)
	reTrailingYYYY_MM_DD = regexp.MustCompile(`-(20\d{2}-\d{2}-\d{2})$`)
	reTrailingMM_DD      = regexp.MustCompile(`-(\d{2}-\d{2})$`)
	reTrailingTag        = regexp.MustCompile(`-(latest|preview|exp|experimental)$`)
	reDotDigit           = regexp.MustCompile(`(\d)\.(\d)`)
	reHyphenDigit        = regexp.MustCompile(`(claude-(?:sonnet-|opus-|haiku-)?\d)-(\d)`)
)

func preferredProviders(provider protocol.ModelProvider, hintedProvider string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(keys ...string) {
		for _, k := range keys {
			k = strings.ToLower(strings.TrimSpace(k))
			if k == "" {
				continue
			}
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				out = append(out, k)
			}
		}
	}

	if hintedProvider != "" {
		add(mapProviderHint(hintedProvider))
	}

	switch strings.ToLower(strings.TrimSpace(string(provider))) {
	case string(protocol.ProviderAnthropic):
		add("anthropic")
	case string(protocol.ProviderGemini), "google":
		add("google", "google-vertex")
	case string(protocol.ProviderOpenAICompat), "openai":
		add("openai", "deepseek", "xai", "groq", "mistral", "moonshotai", "zhipuai", "alibaba", "openrouter", "anthropic", "google")
	default:
		add("openai", "anthropic", "google")
	}
	return out
}

func mapProviderHint(hint string) string {
	switch strings.ToLower(strings.TrimSpace(hint)) {
	case "anthropic", "claude":
		return "anthropic"
	case "openai":
		return "openai"
	case "google", "gemini":
		return "google"
	case "deepseek", "deepseek-ai":
		return "deepseek"
	case "x-ai", "xai":
		return "xai"
	case "qwen", "alibaba":
		return "alibaba"
	case "zhipu", "zhipuai", "zai":
		return "zhipuai"
	case "moonshot", "moonshotai":
		return "moonshotai"
	case "mistral", "mistralai":
		return "mistral"
	default:
		return strings.ToLower(strings.TrimSpace(hint))
	}
}

func extractProviderHintAndBare(cleaned string) (string, string) {
	if !strings.Contains(cleaned, "/") {
		return "", cleaned
	}
	parts := strings.Split(cleaned, "/")
	first := strings.TrimSpace(parts[0])
	last := strings.TrimSpace(parts[len(parts)-1])
	switch first {
	case "proxy", "relay", "custom", "default", "v1", "models":
		return "", last
	default:
		return first, last
	}
}

func buildNormalizedVariants(exact, bare string) (exactSet []string, fuzzySet []string) {
	seenExact := make(map[string]struct{})
	addExact := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seenExact[s]; !ok {
			seenExact[s] = struct{}{}
			exactSet = append(exactSet, s)
		}
	}

	seenFuzzy := make(map[string]struct{})
	addFuzzy := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seenExact[s]; ok {
			return
		}
		if _, ok := seenFuzzy[s]; !ok {
			seenFuzzy[s] = struct{}{}
			fuzzySet = append(fuzzySet, s)
		}
	}

	addExact(exact)
	addExact(bare)

	bases := []string{bare}
	if exact != bare {
		bases = append(bases, exact)
	}

	// Colon suffix tags like ":free", ":beta", ":thinking"
	var expanded []string
	for _, b := range bases {
		expanded = append(expanded, b)
		if idx := strings.IndexByte(b, ':'); idx > 0 {
			noTag := strings.TrimSpace(b[:idx])
			addFuzzy(noTag)
			expanded = append(expanded, noTag)
		}
	}

	// Dot/hyphen variants (e.g. claude-3.5-sonnet <-> claude-3-5-sonnet)
	var withDotHyphen []string
	for _, s := range expanded {
		withDotHyphen = append(withDotHyphen, s)
		if h := reDotDigit.ReplaceAllString(s, "$1-$2"); h != s {
			addFuzzy(h)
			withDotHyphen = append(withDotHyphen, h)
		}
		if d := reHyphenDigit.ReplaceAllString(s, "$1.$2"); d != s {
			addFuzzy(d)
			withDotHyphen = append(withDotHyphen, d)
		}
	}

	// Strip date/version suffixes iteratively (e.g. -20250514, -2024-08-06, -preview-05-06, -latest)
	for _, s := range withDotHyphen {
		cur := s
		for range 3 {
			next := cur
			next = reTrailingYYYY_MM_DD.ReplaceAllString(next, "")
			next = reTrailingYYYYMMDD.ReplaceAllString(next, "")
			next = reTrailingMM_DD.ReplaceAllString(next, "")
			next = reTrailingTag.ReplaceAllString(next, "")
			if next == cur || next == "" {
				break
			}
			addFuzzy(next)
			if h := reDotDigit.ReplaceAllString(next, "$1-$2"); h != next {
				addFuzzy(h)
			}
			if d := reHyphenDigit.ReplaceAllString(next, "$1.$2"); d != next {
				addFuzzy(d)
			}
			cur = next
		}
	}

	return exactSet, fuzzySet
}

func matchCatalog(snap *catalogSnapshot, provider protocol.ModelProvider, rawModelID string) *protocol.ModelCatalogLookupMatch {
	if snap == nil {
		return nil
	}
	cleaned := strings.ToLower(strings.TrimSpace(rawModelID))
	cleaned = strings.TrimPrefix(cleaned, "models/")
	if cleaned == "" {
		return nil
	}

	hint, bare := extractProviderHintAndBare(cleaned)
	preferred := preferredProviders(provider, hint)
	prefSet := make(map[string]struct{}, len(preferred))
	for _, p := range preferred {
		prefSet[p] = struct{}{}
	}
	otherProviders := make([]string, 0, len(snap.providerOrder))
	for _, p := range snap.providerOrder {
		if _, ok := prefSet[p]; !ok {
			otherProviders = append(otherProviders, p)
		}
	}

	exactCandidates, fuzzyCandidates := buildNormalizedVariants(cleaned, bare)

	lookupInProviders := func(providers, candidates []string) *catalogEntry {
		for _, prov := range providers {
			modelsMap, ok := snap.byProvider[prov]
			if !ok {
				continue
			}
			for _, cand := range candidates {
				if entry, hit := modelsMap[cand]; hit {
					cp := entry
					return &cp
				}
			}
		}
		return nil
	}

	// Pass 1: exact match in preferred providers
	if entry := lookupInProviders(preferred, exactCandidates); entry != nil {
		return entryToMatch(*entry, provider, rawModelID)
	}
	// Pass 2: exact match in all remaining providers
	if entry := lookupInProviders(otherProviders, exactCandidates); entry != nil {
		return entryToMatch(*entry, provider, rawModelID)
	}
	// Pass 3: normalized / date-stripped match in preferred providers
	if entry := lookupInProviders(preferred, fuzzyCandidates); entry != nil {
		return entryToMatch(*entry, provider, rawModelID)
	}
	// Pass 4: normalized / date-stripped match in all remaining providers
	if entry := lookupInProviders(otherProviders, fuzzyCandidates); entry != nil {
		return entryToMatch(*entry, provider, rawModelID)
	}
	// Pass 5: reverse date-suffix match (e.g. query "claude-sonnet-4" matching "claude-sonnet-4-20250514")
	allBases := append([]string{}, exactCandidates...)
	allBases = append(allBases, fuzzyCandidates...)
	for _, prov := range preferred {
		modelsMap, ok := snap.byProvider[prov]
		if !ok {
			continue
		}
		for _, base := range allBases {
			prefix := base + "-"
			var bestKey string
			var bestEntry *catalogEntry
			for key, entry := range modelsMap {
				if !strings.HasPrefix(key, prefix) {
					continue
				}
				suffix := key[len(base):]
				if reTrailingYYYYMMDD.MatchString(suffix) || reTrailingYYYY_MM_DD.MatchString(suffix) || reTrailingMM_DD.MatchString(suffix) {
					if bestEntry == nil || key > bestKey {
						cp := entry
						bestKey = key
						bestEntry = &cp
					}
				}
			}
			if bestEntry != nil {
				return entryToMatch(*bestEntry, provider, rawModelID)
			}
		}
	}

	return nil
}

func entryToMatch(entry catalogEntry, requestedProvider protocol.ModelProvider, rawModelID string) *protocol.ModelCatalogLookupMatch {
	m := entry.Model
	displayName := strings.TrimSpace(m.Name)
	if displayName == "" {
		displayName = entry.ModelID
	}
	var inMicros, cwMicros, crMicros, outMicros int64
	var supportsCaching bool
	if m.Cost != nil {
		inMicros = usdPerMillionToMicros(m.Cost.Input)
		cwMicros = usdPerMillionToMicros(m.Cost.CacheWrite)
		crMicros = usdPerMillionToMicros(m.Cost.CacheRead)
		outMicros = usdPerMillionToMicros(m.Cost.Output)
		supportsCaching = crMicros > 0 || cwMicros > 0
	}
	effectiveProvider := requestedProvider
	if effectiveProvider == "" {
		effectiveProvider = catalogProviderToModelProvider(entry.ProviderID)
	}
	if !supportsCaching {
		supportsCaching = InferDefaultSupportsCaching(effectiveProvider, rawModelID) ||
			InferDefaultSupportsCaching(effectiveProvider, entry.ModelID)
	}
	return &protocol.ModelCatalogLookupMatch{
		CatalogProvider:       entry.ProviderID,
		CatalogModelID:        entry.ModelID,
		DisplayName:           displayName,
		ContextWindow:         m.Limit.Context,
		MaxOutputTokens:       m.Limit.Output,
		PriceInputMicros:      inMicros,
		PriceCacheWriteMicros: cwMicros,
		PriceCacheReadMicros:  crMicros,
		PriceOutputMicros:     outMicros,
		SupportsTools:         m.ToolCall,
		SupportsCaching:       supportsCaching,
		SupportsVision:        deriveSupportsVision(m),
	}
}

func deriveSupportsVision(m rawModel) bool {
	if m.Modalities != nil && len(m.Modalities.Input) > 0 {
		for _, mod := range m.Modalities.Input {
			if strings.EqualFold(strings.TrimSpace(mod), "image") {
				return true
			}
		}
		return false
	}
	return m.Attachment
}

func usdPerMillionToMicros(usdPerMillion float64) int64 {
	if usdPerMillion <= 0 || math.IsNaN(usdPerMillion) || math.IsInf(usdPerMillion, 0) {
		return 0
	}
	return int64(math.Round(usdPerMillion * 1_000_000))
}
