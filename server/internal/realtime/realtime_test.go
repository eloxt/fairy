package realtime

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestMemoryBus_PublishSubscribeAndUserEvent(t *testing.T) {
	bus := NewMemoryBus()
	defer bus.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sub, err := bus.Subscribe(ctx, UserEventsChannel("user-1"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Close()

	err = PublishUserEvent(ctx, bus, protocol.UserEventEnvelope{
		Event:  protocol.UserEventAccountRevoked,
		UserID: "user-1",
		Data: protocol.AccountRevokedEventData{
			Reason:       "disabled",
			Status:       protocol.UserStatusDisabled,
			TokenVersion: 2,
		},
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}

	select {
	case raw := <-sub.Messages():
		var env protocol.UserEventEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Event != protocol.UserEventAccountRevoked || env.UserID != "user-1" {
			t.Fatalf("unexpected envelope: %+v", env)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for realtime event")
	}
}

func TestMemoryStateCache_AuthStateLocksAndRateLimit(t *testing.T) {
	cache := NewMemoryStateCache()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cache.nowFn = func() time.Time { return now }

	ctx := context.Background()

	// AuthState & TokenVersion
	if err := cache.SetAuthState(ctx, AuthState{
		UserID:       "u1",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
		TokenVersion: 3,
	}, 5*time.Minute); err != nil {
		t.Fatalf("SetAuthState: %v", err)
	}
	tv, ok, err := cache.TokenVersion(ctx, "u1")
	if err != nil || !ok || tv != 3 {
		t.Fatalf("TokenVersion() = (%d, %v, %v), want (3, true, nil)", tv, ok, err)
	}

	// Expiry
	now = now.Add(6 * time.Minute)
	if _, ok, _ := cache.TokenVersion(ctx, "u1"); ok {
		t.Fatal("expected auth state to expire")
	}

	// Single-flight bot run lock
	acquired, err := cache.AcquireBotRunLock(ctx, "bot-1", "run-1", 30*time.Second)
	if err != nil || !acquired {
		t.Fatalf("expected initial lock acquisition, got (%v, %v)", acquired, err)
	}
	acquired2, err := cache.AcquireBotRunLock(ctx, "bot-1", "run-2", 30*time.Second)
	if err != nil || acquired2 {
		t.Fatalf("expected concurrent run lock to be rejected, got (%v, %v)", acquired2, err)
	}
	if err := cache.ReleaseBotRunLock(ctx, "bot-1", "run-1"); err != nil {
		t.Fatalf("ReleaseBotRunLock: %v", err)
	}
	acquired3, err := cache.AcquireBotRunLock(ctx, "bot-1", "run-2", 30*time.Second)
	if err != nil || !acquired3 {
		t.Fatalf("expected lock acquisition after release, got (%v, %v)", acquired3, err)
	}

	// Rate limiting
	for i := 1; i <= 2; i++ {
		allowed, count, err := cache.AllowRateLimit(ctx, "login:ip", 2, time.Minute)
		if err != nil || !allowed || count != i {
			t.Fatalf("attempt %d: got (%v, %d, %v)", i, allowed, count, err)
		}
	}
	allowed, count, err := cache.AllowRateLimit(ctx, "login:ip", 2, time.Minute)
	if err != nil || allowed || count != 3 {
		t.Fatalf("attempt 3 expected denied: got (%v, %d, %v)", allowed, count, err)
	}
	now = now.Add(61 * time.Second)
	allowed, count, err = cache.AllowRateLimit(ctx, "login:ip", 2, time.Minute)
	if err != nil || !allowed || count != 1 {
		t.Fatalf("after window reset expected allowed: got (%v, %d, %v)", allowed, count, err)
	}
}

func TestStateCache_KVFiniteTTLEnforced(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryStateCache()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	mem.nowFn = func() time.Time { return now }

	// OPS-2: SetKV MUST reject ttl <= 0 (Valkey noeviction guard).
	for _, badTTL := range []time.Duration{0, -1 * time.Second} {
		if err := mem.SetKV(ctx, "fairy:test:key", []byte("val"), badTTL); err == nil {
			t.Fatalf("MemoryStateCache.SetKV must reject ttl=%v", badTTL)
		}
	}

	// RedisStateCache must also reject ttl <= 0 before hitting Redis.
	redisCache := &RedisStateCache{}
	for _, badTTL := range []time.Duration{0, -5 * time.Second} {
		if err := redisCache.SetKV(ctx, "fairy:test:key", []byte("val"), badTTL); err == nil {
			t.Fatalf("RedisStateCache.SetKV must reject ttl=%v", badTTL)
		}
	}

	if err := mem.SetKV(ctx, "fairy:tool_search:abc", []byte(`["web_fetch"]`), 30*time.Minute); err != nil {
		t.Fatalf("SetKV valid ttl: %v", err)
	}
	got, ok, err := mem.GetKV(ctx, "fairy:tool_search:abc")
	if err != nil || !ok || string(got) != `["web_fetch"]` {
		t.Fatalf("GetKV got (%q, %v, %v)", string(got), ok, err)
	}
	now = now.Add(31 * time.Minute)
	if _, ok, _ := mem.GetKV(ctx, "fairy:tool_search:abc"); ok {
		t.Fatalf("expected KV entry to expire after 30m TTL")
	}

	_ = mem.SetKV(ctx, "fairy:cache_compat:xyz", []byte("1"), 24*time.Hour)
	if err := mem.DeleteKV(ctx, "fairy:cache_compat:xyz"); err != nil {
		t.Fatalf("DeleteKV: %v", err)
	}
	if _, ok, _ := mem.GetKV(ctx, "fairy:cache_compat:xyz"); ok {
		t.Fatalf("expected KV entry deleted")
	}
}

func TestAdminSystemPromptUpdatedChannel_PubSubAndNilBus(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Single-node nil bus must succeed with zero errors.
	if err := PublishAdminSystemPromptUpdated(ctx, nil, AdminSystemPromptUpdatedEvent{Version: 1}); err != nil {
		t.Fatalf("publish nil bus: %v", err)
	}
	nilSub, err := SubscribeAdminSystemPromptUpdated(ctx, nil, func(AdminSystemPromptUpdatedEvent) {})
	if err != nil || nilSub != nil {
		t.Fatalf("subscribe nil bus = (%v, %v), want (nil, nil)", nilSub, err)
	}

	bus := NewMemoryBus()
	defer bus.Close()

	received := make(chan AdminSystemPromptUpdatedEvent, 2)
	sub, err := SubscribeAdminSystemPromptUpdated(ctx, bus, func(evt AdminSystemPromptUpdatedEvent) {
		received <- evt
	})
	if err != nil || sub == nil {
		t.Fatalf("subscribe: sub=%v err=%v", sub, err)
	}
	defer sub.Close()

	want := AdminSystemPromptUpdatedEvent{
		Version:               5,
		ForceEffectiveVersion: 5,
		IsDefault:             false,
		SHA256Prefix:          "0123456789abcdef",
	}
	if err := PublishAdminSystemPromptUpdated(ctx, bus, want); err != nil {
		t.Fatalf("publish: %v", err)
	}

	select {
	case got := <-received:
		if got.Version != want.Version || got.ForceEffectiveVersion != want.ForceEffectiveVersion || got.SHA256Prefix != want.SHA256Prefix {
			t.Fatalf("unexpected event: got %+v want %+v", got, want)
		}
		if got.UpdatedAt.IsZero() {
			t.Fatalf("expected UpdatedAt to be populated")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for admin system prompt invalidation event")
	}
}

func TestStateCache_SetFiniteTTLEnforcedAndCRUD(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryStateCache()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	mem.nowFn = func() time.Time { return now }

	for _, badTTL := range []time.Duration{0, -1 * time.Second} {
		if err := mem.AddSetMemberWithTTL(ctx, "fairy:set:u1", "inst-1", badTTL); err == nil {
			t.Fatalf("MemoryStateCache.AddSetMemberWithTTL must reject ttl=%v", badTTL)
		}
	}
	redisCache := &RedisStateCache{}
	for _, badTTL := range []time.Duration{0, -1 * time.Second} {
		if err := redisCache.AddSetMemberWithTTL(ctx, "fairy:set:u1", "inst-1", badTTL); err == nil {
			t.Fatalf("RedisStateCache.AddSetMemberWithTTL must reject ttl=%v", badTTL)
		}
	}

	if err := mem.AddSetMemberWithTTL(ctx, "fairy:set:u1", "inst-b", 3*time.Minute); err != nil {
		t.Fatalf("add inst-b: %v", err)
	}
	if err := mem.AddSetMemberWithTTL(ctx, "fairy:set:u1", "inst-a", 3*time.Minute); err != nil {
		t.Fatalf("add inst-a: %v", err)
	}
	members, err := mem.ListSetMembers(ctx, "fairy:set:u1")
	if err != nil || len(members) != 2 || members[0] != "inst-a" || members[1] != "inst-b" {
		t.Fatalf("ListSetMembers = (%v, %v), want [inst-a inst-b]", members, err)
	}
	if err := mem.RemoveSetMember(ctx, "fairy:set:u1", "inst-a"); err != nil {
		t.Fatalf("remove inst-a: %v", err)
	}
	members, err = mem.ListSetMembers(ctx, "fairy:set:u1")
	if err != nil || len(members) != 1 || members[0] != "inst-b" {
		t.Fatalf("after remove ListSetMembers = (%v, %v), want [inst-b]", members, err)
	}
	now = now.Add(4 * time.Minute)
	members, err = mem.ListSetMembers(ctx, "fairy:set:u1")
	if err != nil || len(members) != 0 {
		t.Fatalf("after expiry ListSetMembers = (%v, %v), want empty", members, err)
	}
}
