package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisBus implements RealtimeBus backed by Redis Pub/Sub.
type RedisBus struct {
	client *redis.Client
}

type redisSub struct {
	pubsub *redis.PubSub
	ch     chan []byte
	once   sync.Once
}

func NewRedisClient(redisURL string) (*redis.Client, error) {
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	return redis.NewClient(opts), nil
}

func NewRedisBus(client *redis.Client) *RedisBus {
	return &RedisBus{client: client}
}

func (b *RedisBus) Publish(ctx context.Context, channel string, payload []byte) error {
	return b.client.Publish(ctx, channel, payload).Err()
}

func (b *RedisBus) Subscribe(ctx context.Context, channel string) (Subscription, error) {
	ps := b.client.Subscribe(ctx, channel)
	if _, err := ps.Receive(ctx); err != nil {
		_ = ps.Close()
		return nil, fmt.Errorf("redis subscribe %s: %w", channel, err)
	}
	sub := &redisSub{
		pubsub: ps,
		ch:     make(chan []byte, 64),
	}
	go func() {
		defer sub.once.Do(func() { close(sub.ch) })
		msgCh := ps.Channel()
		for {
			select {
			case <-ctx.Done():
				_ = ps.Close()
				return
			case msg, ok := <-msgCh:
				if !ok {
					return
				}
				payload := []byte(msg.Payload)
				select {
				case sub.ch <- payload:
				default:
				}
			}
		}
	}()
	return sub, nil
}

func (b *RedisBus) Close() error {
	return nil
}

func (s *redisSub) Messages() <-chan []byte {
	return s.ch
}

func (s *redisSub) Close() error {
	err := s.pubsub.Close()
	s.once.Do(func() {
		close(s.ch)
	})
	return err
}

// RedisStateCache implements StateCache backed by Redis.
type RedisStateCache struct {
	client *redis.Client
}

func NewRedisStateCache(client *redis.Client) *RedisStateCache {
	return &RedisStateCache{client: client}
}

func authStateKey(userID string) string {
	return "fairy:auth_state:" + userID
}

func botLockKey(botID string) string {
	return "fairy:bot_lock:" + botID
}

func rateLimitKey(key string) string {
	return "fairy:rate:" + key
}

func runMetaKey(runID string) string {
	return "fairy:run_meta:" + runID
}

func runEventsKey(runID string) string {
	return "fairy:run_events:" + runID
}

func (c *RedisStateCache) GetAuthState(ctx context.Context, userID string) (*AuthState, bool, error) {
	raw, err := c.client.Get(ctx, authStateKey(userID)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var state AuthState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, false, err
	}
	return &state, true, nil
}

func (c *RedisStateCache) SetAuthState(ctx context.Context, state AuthState, ttl time.Duration) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return c.client.Set(ctx, authStateKey(state.UserID), raw, ttl).Err()
}

func (c *RedisStateCache) DeleteAuthState(ctx context.Context, userID string) error {
	return c.client.Del(ctx, authStateKey(userID)).Err()
}

func (c *RedisStateCache) TokenVersion(ctx context.Context, userID string) (int, bool, error) {
	state, ok, err := c.GetAuthState(ctx, userID)
	if err != nil || !ok {
		return 0, false, err
	}
	return state.TokenVersion, true, nil
}

func (c *RedisStateCache) AcquireBotRunLock(ctx context.Context, botID, runID string, ttl time.Duration) (bool, error) {
	return c.client.SetNX(ctx, botLockKey(botID), runID, ttl).Result()
}

func (c *RedisStateCache) GetBotRunLock(ctx context.Context, botID string) (string, bool, error) {
	val, err := c.client.Get(ctx, botLockKey(botID)).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, val != "", nil
}

var renewLockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("PEXPIRE", KEYS[1], ARGV[2])
else
	return 0
end
`)

func (c *RedisStateCache) RenewBotRunLock(ctx context.Context, botID, runID string, ttl time.Duration) (bool, error) {
	res, err := renewLockScript.Run(ctx, c.client, []string{botLockKey(botID)}, runID, ttl.Milliseconds()).Int()
	if err != nil {
		return false, err
	}
	return res == 1, nil
}

var releaseLockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
else
	return 0
end
`)

func (c *RedisStateCache) ReleaseBotRunLock(ctx context.Context, botID, runID string) error {
	return releaseLockScript.Run(ctx, c.client, []string{botLockKey(botID)}, runID).Err()
}

func (c *RedisStateCache) AcquireLock(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return c.client.SetNX(ctx, key, token, ttl).Result()
}

func (c *RedisStateCache) ReleaseLock(ctx context.Context, key, token string) error {
	return releaseLockScript.Run(ctx, c.client, []string{key}, token).Err()
}

var rateLimitScript = redis.NewScript(`
local current = redis.call("INCR", KEYS[1])
if current == 1 then
	redis.call("PEXPIRE", KEYS[1], ARGV[1])
end
return current
`)

func (c *RedisStateCache) AllowRateLimit(ctx context.Context, key string, limit int, window time.Duration) (bool, int, error) {
	if limit <= 0 {
		return true, 0, nil
	}
	n, err := rateLimitScript.Run(ctx, c.client, []string{rateLimitKey(key)}, window.Milliseconds()).Int()
	if err != nil {
		return false, 0, err
	}
	return n <= limit, n, nil
}

func (c *RedisStateCache) SetRunMeta(ctx context.Context, meta RunMeta, ttl time.Duration) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return c.client.Set(ctx, runMetaKey(meta.RunID), raw, ttl).Err()
}

func (c *RedisStateCache) GetRunMeta(ctx context.Context, runID string) (*RunMeta, bool, error) {
	raw, err := c.client.Get(ctx, runMetaKey(runID)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var meta RunMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, false, err
	}
	return &meta, true, nil
}

func (c *RedisStateCache) AppendRunEvent(ctx context.Context, runID string, evt BufferedRunEvent, ttl time.Duration) error {
	raw, err := json.Marshal(evt)
	if err != nil {
		return err
	}
	key := runEventsKey(runID)
	pipe := c.client.Pipeline()
	pipe.RPush(ctx, key, raw)
	pipe.LTrim(ctx, key, -2048, -1)
	if ttl > 0 {
		pipe.Expire(ctx, key, ttl)
	}
	_, err = pipe.Exec(ctx)
	return err
}

func (c *RedisStateCache) ListRunEvents(ctx context.Context, runID string, afterID int64) ([]BufferedRunEvent, error) {
	items, err := c.client.LRange(ctx, runEventsKey(runID), 0, -1).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]BufferedRunEvent, 0, len(items))
	for _, raw := range items {
		var evt BufferedRunEvent
		if err := json.Unmarshal([]byte(raw), &evt); err != nil {
			continue
		}
		if evt.ID > afterID {
			out = append(out, evt)
		}
	}
	return out, nil
}

func (c *RedisStateCache) GetKV(ctx context.Context, key string) ([]byte, bool, error) {
	raw, err := c.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

func (c *RedisStateCache) SetKV(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrFiniteTTLRequired
	}
	return c.client.Set(ctx, key, value, ttl).Err()
}

func (c *RedisStateCache) DeleteKV(ctx context.Context, key string) error {
	return c.client.Del(ctx, key).Err()
}

func (c *RedisStateCache) CompareAndDeleteKV(ctx context.Context, key string, expectedValue []byte) (bool, error) {
	res, err := releaseLockScript.Run(ctx, c.client, []string{key}, string(expectedValue)).Int()
	if err != nil {
		return false, err
	}
	return res == 1, nil
}

func (c *RedisStateCache) AddSetMemberWithTTL(ctx context.Context, key, member string, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrFiniteTTLRequired
	}
	pipe := c.client.Pipeline()
	pipe.SAdd(ctx, key, member)
	pipe.PExpire(ctx, key, ttl)
	_, err := pipe.Exec(ctx)
	return err
}

func (c *RedisStateCache) RemoveSetMember(ctx context.Context, key, member string) error {
	return c.client.SRem(ctx, key, member).Err()
}

func (c *RedisStateCache) ListSetMembers(ctx context.Context, key string) ([]string, error) {
	members, err := c.client.SMembers(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Strings(members)
	return members, nil
}

func (c *RedisStateCache) Close() error {
	return nil
}
