package context

import (
	stdctx "context"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/prompttmpl"
)

// DefaultAdminSystemPromptCacheTTL is the safety-net TTL for refreshing cached admin system prompt
// configs even if a pub/sub invalidation message is ever missed.
const DefaultAdminSystemPromptCacheTTL = 5 * time.Second

// AdminSystemPromptProvider resolves the currently active admin global system prompt configuration
// with lightweight in-process caching and explicit cache invalidation.
type AdminSystemPromptProvider interface {
	Get(ctx stdctx.Context) (store.AdminSystemPromptConfig, error)
	Invalidate()
}

// DefaultAdminSystemPromptConfig returns the built-in V2.11 default system prompt configuration
// used when no custom admin template has been persisted yet (Version=0, IsDefault=true).
func DefaultAdminSystemPromptConfig() store.AdminSystemPromptConfig {
	tmpl := prompttmpl.NormalizeTemplate(prompttmpl.DefaultSystemPromptTemplate)
	return store.AdminSystemPromptConfig{
		Template:              tmpl,
		IsDefault:             true,
		Version:               0,
		ForceEffectiveVersion: 0,
		SHA256Prefix:          prompttmpl.SHA256Prefix(tmpl),
	}
}

func normalizeAdminSystemPromptConfig(cfg *store.AdminSystemPromptConfig) store.AdminSystemPromptConfig {
	if cfg == nil {
		return DefaultAdminSystemPromptConfig()
	}
	cp := *cfg
	if cfg.UpdatedAt != nil {
		t := cfg.UpdatedAt.UTC()
		cp.UpdatedAt = &t
	}
	cp.Template = prompttmpl.NormalizeTemplate(cp.Template)
	if strings.TrimSpace(cp.Template) == "" {
		def := DefaultAdminSystemPromptConfig()
		cp.Template = def.Template
		cp.IsDefault = true
		cp.SHA256Prefix = def.SHA256Prefix
		return cp
	}
	if strings.TrimSpace(cp.SHA256Prefix) == "" {
		cp.SHA256Prefix = prompttmpl.SHA256Prefix(cp.Template)
	}
	if cp.Version < 0 {
		cp.Version = 0
	}
	if cp.ForceEffectiveVersion < 0 {
		cp.ForceEffectiveVersion = 0
	}
	return cp
}

// CachedAdminSystemPromptProvider is the default concurrency-safe AdminSystemPromptProvider
// backed by store.GetAdminSystemPromptConfig with a 5s fallback TTL and RealtimeBus hot invalidation.
type CachedAdminSystemPromptProvider struct {
	store store.Store
	ttl   time.Duration

	mu         sync.RWMutex
	nowFn      func() time.Time
	cached     *store.AdminSystemPromptConfig
	fetchedAt  time.Time
	generation uint64
}

// NewCachedAdminSystemPromptProvider creates a CachedAdminSystemPromptProvider with the given TTL
// (defaults to DefaultAdminSystemPromptCacheTTL when ttl <= 0).
func NewCachedAdminSystemPromptProvider(st store.Store, ttl time.Duration) *CachedAdminSystemPromptProvider {
	if ttl <= 0 {
		ttl = DefaultAdminSystemPromptCacheTTL
	}
	return &CachedAdminSystemPromptProvider{
		store: st,
		ttl:   ttl,
		nowFn: time.Now,
	}
}

// SetNowFunc overrides the clock (primarily for deterministic unit testing).
func (p *CachedAdminSystemPromptProvider) SetNowFunc(fn func() time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if fn == nil {
		p.nowFn = time.Now
		return
	}
	p.nowFn = fn
}

func (p *CachedAdminSystemPromptProvider) now() time.Time {
	p.mu.RLock()
	fn := p.nowFn
	p.mu.RUnlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

// Get returns the active AdminSystemPromptConfig from the in-process cache when fresh,
// otherwise loads from store and refreshes the cache.
func (p *CachedAdminSystemPromptProvider) Get(ctx stdctx.Context) (store.AdminSystemPromptConfig, error) {
	now := p.now()

	p.mu.RLock()
	if p.cached != nil && now.Sub(p.fetchedAt) < p.ttl && !now.Before(p.fetchedAt) {
		out := normalizeAdminSystemPromptConfig(p.cached)
		p.mu.RUnlock()
		return out, nil
	}
	gen := p.generation
	p.mu.RUnlock()

	if p.store == nil {
		return DefaultAdminSystemPromptConfig(), nil
	}

	raw, err := p.store.GetAdminSystemPromptConfig(ctx)
	if err != nil {
		return DefaultAdminSystemPromptConfig(), err
	}
	resolved := normalizeAdminSystemPromptConfig(raw)

	p.mu.Lock()
	if p.generation == gen {
		cp := resolved
		p.cached = &cp
		p.fetchedAt = p.nowLocked()
	}
	p.mu.Unlock()

	return resolved, nil
}

func (p *CachedAdminSystemPromptProvider) nowLocked() time.Time {
	if p.nowFn != nil {
		return p.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Invalidate immediately evicts the local cached entry and bumps the generation counter
// so any concurrent in-flight DB read cannot repopulate stale data.
func (p *CachedAdminSystemPromptProvider) Invalidate() {
	p.mu.Lock()
	p.cached = nil
	p.fetchedAt = time.Time{}
	p.generation++
	p.mu.Unlock()
}

// StartInvalidationSubscriber subscribes to realtime.ChannelAdminSystemPromptUpdated on bus
// and immediately invokes Invalidate() on every broadcast so multi-replica nodes stay in sync.
// When bus is nil, it returns (nil, nil) with zero errors.
func (p *CachedAdminSystemPromptProvider) StartInvalidationSubscriber(
	ctx stdctx.Context,
	bus realtime.RealtimeBus,
) (realtime.Subscription, error) {
	return realtime.SubscribeAdminSystemPromptUpdated(ctx, bus, func(_ realtime.AdminSystemPromptUpdatedEvent) {
		p.Invalidate()
	})
}
