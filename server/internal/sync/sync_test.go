package sync

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestSyncBootstrapAndIncrementalChanges(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, bus)
	ctx := context.Background()

	u, _ := st.CreateUser(ctx, store.User{
		ID:       "u1",
		Email:    "alice@example.com",
		Nickname: "Alice",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})
	_, _ = st.CreateModel(ctx, store.Model{
		ID:              "m1",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		IsDefault:       true,
		IsEnabled:       true,
	})
	_, _ = st.CreateBot(ctx, store.Bot{
		ID:        "b1",
		UserID:    u.ID,
		Name:      "Fairy",
		IsDefault: true,
	})
	_, _ = st.CreateBotSection(ctx, store.BotSection{
		ID:        "sec1",
		UserID:    u.ID,
		Name:      "工作",
		SortOrder: 0,
	})
	_, _ = st.CreateMemory(ctx, store.Memory{
		ID:            "mem1",
		UserID:        u.ID,
		Tier:          protocol.MemoryTierHot,
		Status:        protocol.MemoryStatusActive,
		Content:       "Lives in Shanghai",
		TokenEstimate: 4,
	})
	p1, _ := json.Marshal(map[string]string{"id": "b1"})
	seq1, _ := st.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     u.ID,
		EntityType: protocol.SyncEntityBot,
		EntityID:   "b1",
		Op:         protocol.SyncOpUpsert,
		Payload:    p1,
	})
	p2, _ := json.Marshal(map[string]string{"id": "sec1"})
	seq2, _ := st.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     u.ID,
		EntityType: protocol.SyncEntityBotSection,
		EntityID:   "sec1",
		Op:         protocol.SyncOpUpsert,
		Payload:    p2,
	})

	boot, err := svc.Bootstrap(ctx, u.ID)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if boot.User.ID != u.ID || len(boot.Bots) != 1 || len(boot.BotSections) != 1 || boot.BotSections[0].Name != "工作" || len(boot.Models) != 1 || len(boot.GlobalMemories) != 1 || boot.ChangeSeq != seq2 {
		t.Fatalf("unexpected bootstrap payload: %+v", boot)
	}

	changes, err := svc.ListChanges(ctx, u.ID, seq1, 200)
	if err != nil {
		t.Fatalf("ListChanges: %v", err)
	}
	if len(changes.Events) != 1 || changes.Events[0].ChangeSeq != seq2 || changes.Events[0].EntityType != protocol.SyncEntityBotSection || changes.LatestSeq != seq2 || changes.HasMore {
		t.Fatalf("unexpected incremental changes: %+v", changes)
	}
}
