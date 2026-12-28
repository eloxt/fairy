package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/admin"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

type fakeReconnectSub struct {
	ch     chan []byte
	closed atomic.Bool
}

func (s *fakeReconnectSub) Messages() <-chan []byte { return s.ch }

func (s *fakeReconnectSub) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		close(s.ch)
	}
	return nil
}

type flakySyncBus struct {
	mu           sync.Mutex
	subCalls     int
	failNextSubs int
	publishErr   error
	publishCalls int
	subs         []*fakeReconnectSub
}

func (b *flakySyncBus) Publish(_ context.Context, _ string, payload []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.publishCalls++
	if b.publishErr != nil {
		return b.publishErr
	}
	for _, s := range b.subs {
		if !s.closed.Load() {
			cp := append([]byte(nil), payload...)
			select {
			case s.ch <- cp:
			default:
			}
		}
	}
	return nil
}

func (b *flakySyncBus) Subscribe(_ context.Context, _ string) (realtime.Subscription, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subCalls++
	if b.failNextSubs > 0 {
		b.failNextSubs--
		return nil, errors.New("simulated redis subscribe failure")
	}
	s := &fakeReconnectSub{ch: make(chan []byte, 8)}
	b.subs = append(b.subs, s)
	return s, nil
}

func (b *flakySyncBus) Close() error { return nil }

func (b *flakySyncBus) latestSub() *fakeReconnectSub {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.subs) == 0 {
		return nil
	}
	return b.subs[len(b.subs)-1]
}

func (b *flakySyncBus) subscribeCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.subCalls
}

func TestOutboundSSRFSyncListener_ReconnectBackoffAndPeriodicDBReconcile(t *testing.T) {
	t.Cleanup(func() { ssrfguard.SetGlobalPolicy(ssrfguard.DefaultOutboundPolicy()) })
	ssrfguard.SetGlobalPolicy(ssrfguard.DefaultOutboundPolicy())

	st := store.NewMemoryStore()
	bus := &flakySyncBus{}
	cache := realtime.NewMemoryStateCache()
	defer cache.Close()

	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{JWTSecret: "test-secret"})
	usageSvc := usage.NewService(st)
	adminSvc := admin.NewService(st, authSvc, usageSvc, bus)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := startOutboundSSRFSyncListenerWithConfig(
		ctx,
		bus,
		adminSvc.SyncGlobalOutboundSSRFPolicy,
		slog.Default(),
		outboundSSRFSyncConfig{
			initialBackoff:    15 * time.Millisecond,
			maxBackoff:        60 * time.Millisecond,
			reconcileInterval: 60 * time.Millisecond,
		},
	)

	if bus.subscribeCount() != 1 {
		t.Fatalf("expected initial synchronous subscribe, got count=%d", bus.subscribeCount())
	}

	// 1. Update DB while disconnecting subscription and making the next Subscribe fail once (backoff retry).
	bus.mu.Lock()
	bus.failNextSubs = 1
	bus.mu.Unlock()

	rawBasic, _ := json.Marshal(string(protocol.OutboundSSRFModeBasic))
	if _, err := st.SetSetting(context.Background(), admin.SettingKeyOutboundSSRFMode, rawBasic); err != nil {
		t.Fatalf("SetSetting basic: %v", err)
	}

	// Drop the active subscription to simulate Redis disconnect.
	firstSub := bus.latestSub()
	if firstSub == nil {
		t.Fatal("expected first subscription")
	}
	_ = firstSub.Close()

	// Wait for reconnect after backoff and immediate DB catch-up to basic.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if bus.subscribeCount() >= 3 && ssrfguard.GetGlobalPolicy().Mode == protocol.OutboundSSRFModeBasic {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if bus.subscribeCount() < 3 {
		t.Fatalf("expected listener to retry failed subscribe and reconnect (>=3 calls), got %d", bus.subscribeCount())
	}
	if ssrfguard.GetGlobalPolicy().Mode != protocol.OutboundSSRFModeBasic {
		t.Fatalf("expected reconnect to immediately reconcile DB policy to basic, got %q", ssrfguard.GetGlobalPolicy().Mode)
	}

	// 2. Without publishing any bus event or disconnecting, mutate DB directly -> periodic ticker reconciles to transparent_proxy!
	rawTP, _ := json.Marshal(string(protocol.OutboundSSRFModeTransparentProxy))
	if _, err := st.SetSetting(context.Background(), admin.SettingKeyOutboundSSRFMode, rawTP); err != nil {
		t.Fatalf("SetSetting transparent_proxy: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ssrfguard.GetGlobalPolicy().Mode == protocol.OutboundSSRFModeTransparentProxy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ssrfguard.GetGlobalPolicy().Mode != protocol.OutboundSSRFModeTransparentProxy {
		t.Fatalf("expected periodic DB reconcile ticker to sync transparent_proxy, got %q", ssrfguard.GetGlobalPolicy().Mode)
	}

	// 3. Publish failure in UpdateSystemSettings still persists DB + hot-updates local ssrfguard without error.
	bus.mu.Lock()
	bus.publishErr = errors.New("simulated redis publish failure")
	bus.mu.Unlock()
	strictMode := protocol.OutboundSSRFModeStrict
	updatedDTO, err := adminSvc.UpdateSystemSettings(context.Background(), protocol.UpdateSystemSettingsRequest{
		OutboundSSRFMode: &strictMode,
	})
	if err != nil {
		t.Fatalf("UpdateSystemSettings should succeed even when bus.Publish fails: %v", err)
	}
	if updatedDTO.OutboundSSRFMode != protocol.OutboundSSRFModeStrict || ssrfguard.GetGlobalPolicy().Mode != protocol.OutboundSSRFModeStrict {
		t.Fatalf("expected local policy updated to strict despite publish error, dto=%+v global=%+v", updatedDTO, ssrfguard.GetGlobalPolicy())
	}

	// 4. Context cancellation stops listener cleanly without goroutine leak.
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("outbound SSRF sync listener did not exit after context cancellation")
	}
}
