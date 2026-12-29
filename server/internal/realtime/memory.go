package realtime

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// ErrFiniteTTLRequired is returned when SetKV is called with a non-positive TTL (Valkey noeviction redline).
var ErrFiniteTTLRequired = errors.New("state cache requires a positive finite TTL")

// MemoryBus is a zero-dependency in-memory RealtimeBus for local development, single-instance deploys, and tests.
type MemoryBus struct {
	mu     sync.RWMutex
	subs   map[string]map[*memorySub]struct{}
	closed bool
}

type memorySub struct {
	bus     *MemoryBus
	channel string
	ch      chan []byte
	once    sync.Once
}

func NewMemoryBus() *MemoryBus {
	return &MemoryBus{
		subs: make(map[string]map[*memorySub]struct{}),
	}
}

func (b *MemoryBus) Publish(_ context.Context, channel string, payload []byte) error {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return nil
	}
	listeners := b.subs[channel]
	if len(listeners) == 0 {
		return nil
	}
	for sub := range listeners {
		cp := make([]byte, len(payload))
		copy(cp, payload)
		select {
		case sub.ch <- cp:
		default:
			// Drop oldest if subscriber buffer is full to avoid blocking publisher.
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- cp:
			default:
			}
		}
	}
	return nil
}

func (b *MemoryBus) Subscribe(ctx context.Context, channel string) (Subscription, error) {
	sub := &memorySub{
		bus:     b,
		channel: channel,
		ch:      make(chan []byte, 64),
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(sub.ch)
		return sub, nil
	}
	if b.subs[channel] == nil {
		b.subs[channel] = make(map[*memorySub]struct{})
	}
	b.subs[channel][sub] = struct{}{}
	b.mu.Unlock()

	if ctx != nil {
		go func() {
			<-ctx.Done()
			_ = sub.Close()
		}()
	}
	return sub, nil
}

func (b *MemoryBus) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	for ch, listeners := range b.subs {
		for sub := range listeners {
			sub.once.Do(func() {
				close(sub.ch)
			})
		}
		delete(b.subs, ch)
	}
	return nil
}

func (s *memorySub) Messages() <-chan []byte {
	return s.ch
}

func (s *memorySub) Close() error {
	s.bus.mu.Lock()
	if listeners, ok := s.bus.subs[s.channel]; ok {
		delete(listeners, s)
		if len(listeners) == 0 {
			delete(s.bus.subs, s.channel)
		}
	}
	s.bus.mu.Unlock()
	s.once.Do(func() {
		close(s.ch)
	})
	return nil
}

type authCacheEntry struct {
	state     AuthState
	expiresAt time.Time
}

type lockEntry struct {
	runID     string
	expiresAt time.Time
}

type rateEntry struct {
	count     int
	expiresAt time.Time
}

type runMetaEntry struct {
	meta      RunMeta
	expiresAt time.Time
}

type runEventsEntry struct {
	events    []BufferedRunEvent
	expiresAt time.Time
}

type kvEntry struct {
	value     []byte
	expiresAt time.Time
}

type setEntry struct {
	members   map[string]struct{}
	expiresAt time.Time
}

// MemoryStateCache is a zero-dependency concurrency-safe StateCache fallback.
type MemoryStateCache struct {
	mu        sync.Mutex
	auth      map[string]authCacheEntry
	locks     map[string]lockEntry
	rates     map[string]rateEntry
	runMeta   map[string]runMetaEntry
	runEvents map[string]runEventsEntry
	kv        map[string]kvEntry
	sets      map[string]setEntry
	nowFn     func() time.Time
}

func NewMemoryStateCache() *MemoryStateCache {
	return &MemoryStateCache{
		auth:      make(map[string]authCacheEntry),
		locks:     make(map[string]lockEntry),
		rates:     make(map[string]rateEntry),
		runMeta:   make(map[string]runMetaEntry),
		runEvents: make(map[string]runEventsEntry),
		kv:        make(map[string]kvEntry),
		sets:      make(map[string]setEntry),
		nowFn:     time.Now,
	}
}

func (c *MemoryStateCache) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *MemoryStateCache) GetAuthState(_ context.Context, userID string) (*AuthState, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.auth[userID]
	if !ok {
		return nil, false, nil
	}
	if !entry.expiresAt.IsZero() && c.now().After(entry.expiresAt) {
		delete(c.auth, userID)
		return nil, false, nil
	}
	cp := entry.state
	return &cp, true, nil
}

func (c *MemoryStateCache) SetAuthState(_ context.Context, state AuthState, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var exp time.Time
	if ttl > 0 {
		exp = c.now().Add(ttl)
	}
	c.auth[state.UserID] = authCacheEntry{state: state, expiresAt: exp}
	return nil
}

func (c *MemoryStateCache) DeleteAuthState(_ context.Context, userID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.auth, userID)
	return nil
}

func (c *MemoryStateCache) TokenVersion(ctx context.Context, userID string) (int, bool, error) {
	state, ok, err := c.GetAuthState(ctx, userID)
	if err != nil || !ok {
		return 0, false, err
	}
	return state.TokenVersion, true, nil
}

func (c *MemoryStateCache) AcquireBotRunLock(_ context.Context, botID, runID string, ttl time.Duration) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if existing, ok := c.locks[botID]; ok && now.Before(existing.expiresAt) && existing.runID != runID {
		return false, nil
	}
	c.locks[botID] = lockEntry{runID: runID, expiresAt: now.Add(ttl)}
	return true, nil
}

func (c *MemoryStateCache) GetBotRunLock(_ context.Context, botID string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	existing, ok := c.locks[botID]
	if !ok {
		return "", false, nil
	}
	if !c.now().Before(existing.expiresAt) {
		delete(c.locks, botID)
		return "", false, nil
	}
	return existing.runID, true, nil
}

func (c *MemoryStateCache) RenewBotRunLock(_ context.Context, botID, runID string, ttl time.Duration) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	existing, ok := c.locks[botID]
	if !ok || existing.runID != runID || now.After(existing.expiresAt) {
		return false, nil
	}
	c.locks[botID] = lockEntry{runID: runID, expiresAt: now.Add(ttl)}
	return true, nil
}

func (c *MemoryStateCache) ReleaseBotRunLock(_ context.Context, botID, runID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.locks[botID]; ok && existing.runID == runID {
		delete(c.locks, botID)
	}
	return nil
}

func (c *MemoryStateCache) AcquireLock(_ context.Context, key, token string, ttl time.Duration) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := "lock:" + key
	now := c.now()
	if existing, ok := c.locks[k]; ok && now.Before(existing.expiresAt) && existing.runID != token {
		return false, nil
	}
	c.locks[k] = lockEntry{runID: token, expiresAt: now.Add(ttl)}
	return true, nil
}

func (c *MemoryStateCache) ReleaseLock(_ context.Context, key, token string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := "lock:" + key
	if existing, ok := c.locks[k]; ok && existing.runID == token {
		delete(c.locks, k)
	}
	return nil
}

func (c *MemoryStateCache) AllowRateLimit(_ context.Context, key string, limit int, window time.Duration) (bool, int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if limit <= 0 {
		return true, 0, nil
	}
	now := c.now()
	entry, ok := c.rates[key]
	if !ok || now.After(entry.expiresAt) {
		c.rates[key] = rateEntry{count: 1, expiresAt: now.Add(window)}
		return true, 1, nil
	}
	entry.count++
	c.rates[key] = entry
	return entry.count <= limit, entry.count, nil
}

func (c *MemoryStateCache) SetRunMeta(_ context.Context, meta RunMeta, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var exp time.Time
	if ttl > 0 {
		exp = c.now().Add(ttl)
	}
	c.runMeta[meta.RunID] = runMetaEntry{meta: meta, expiresAt: exp}
	return nil
}

func (c *MemoryStateCache) GetRunMeta(_ context.Context, runID string) (*RunMeta, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.runMeta[runID]
	if !ok {
		return nil, false, nil
	}
	if !entry.expiresAt.IsZero() && c.now().After(entry.expiresAt) {
		delete(c.runMeta, runID)
		return nil, false, nil
	}
	cp := entry.meta
	return &cp, true, nil
}

func (c *MemoryStateCache) AppendRunEvent(_ context.Context, runID string, evt BufferedRunEvent, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	entry := c.runEvents[runID]
	if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
		entry = runEventsEntry{}
	}
	entry.events = append(entry.events, evt)
	if len(entry.events) > 2048 {
		entry.events = entry.events[len(entry.events)-2048:]
	}
	if ttl > 0 {
		entry.expiresAt = now.Add(ttl)
	}
	c.runEvents[runID] = entry
	return nil
}

func (c *MemoryStateCache) ListRunEvents(_ context.Context, runID string, afterID int64) ([]BufferedRunEvent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.runEvents[runID]
	if !ok {
		return nil, nil
	}
	if !entry.expiresAt.IsZero() && c.now().After(entry.expiresAt) {
		delete(c.runEvents, runID)
		return nil, nil
	}
	out := make([]BufferedRunEvent, 0, len(entry.events))
	for _, ev := range entry.events {
		if ev.ID > afterID {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (c *MemoryStateCache) GetKV(_ context.Context, key string) ([]byte, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.kv[key]
	if !ok {
		return nil, false, nil
	}
	if c.now().After(entry.expiresAt) {
		delete(c.kv, key)
		return nil, false, nil
	}
	cp := make([]byte, len(entry.value))
	copy(cp, entry.value)
	return cp, true, nil
}

func (c *MemoryStateCache) SetKV(_ context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrFiniteTTLRequired
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make([]byte, len(value))
	copy(cp, value)
	c.kv[key] = kvEntry{
		value:     cp,
		expiresAt: c.now().Add(ttl),
	}
	return nil
}

func (c *MemoryStateCache) DeleteKV(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.kv, key)
	return nil
}

func (c *MemoryStateCache) CompareAndDeleteKV(_ context.Context, key string, expectedValue []byte) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.kv[key]
	if !ok {
		return false, nil
	}
	if c.now().After(entry.expiresAt) {
		delete(c.kv, key)
		return false, nil
	}
	if !bytes.Equal(entry.value, expectedValue) {
		return false, nil
	}
	delete(c.kv, key)
	return true, nil
}

func (c *MemoryStateCache) AddSetMemberWithTTL(_ context.Context, key, member string, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrFiniteTTLRequired
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	entry, ok := c.sets[key]
	if !ok || now.After(entry.expiresAt) {
		entry = setEntry{
			members: make(map[string]struct{}),
		}
	}
	entry.members[member] = struct{}{}
	entry.expiresAt = now.Add(ttl)
	c.sets[key] = entry
	return nil
}

func (c *MemoryStateCache) RemoveSetMember(_ context.Context, key, member string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.sets[key]
	if !ok {
		return nil
	}
	if c.now().After(entry.expiresAt) {
		delete(c.sets, key)
		return nil
	}
	delete(entry.members, member)
	if len(entry.members) == 0 {
		delete(c.sets, key)
	} else {
		c.sets[key] = entry
	}
	return nil
}

func (c *MemoryStateCache) ListSetMembers(_ context.Context, key string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.sets[key]
	if !ok {
		return nil, nil
	}
	if c.now().After(entry.expiresAt) {
		delete(c.sets, key)
		return nil, nil
	}
	out := make([]string, 0, len(entry.members))
	for m := range entry.members {
		out = append(out, m)
	}
	sort.Strings(out)
	return out, nil
}

func (c *MemoryStateCache) Close() error {
	return nil
}
