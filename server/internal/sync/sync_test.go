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

func TestSyncListChanges_SanitizesHistoricalTodoItemsAndTodoUIBlocks(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	svc := NewService(st, bus)
	ctx := context.Background()

	u, _ := st.CreateUser(ctx, store.User{
		ID:       "u-todo-sync",
		Email:    "todo-sync@example.com",
		Nickname: "SyncTester",
		Role:     protocol.RoleUser,
		Status:   protocol.UserStatusActive,
	})

	mixedPayload := json.RawMessage(`{
		"id": "msg-mixed",
		"content": "Here is your chart.",
		"todo_items": [{"id":"t1","title":"Legacy step","status":"in_progress"}],
		"ui_blocks": [
			{"block_id":"b-todo-1","type":"todo","title":"Old Todo"},
			{"block_id":"b-todo-2","type":" TODO ","title":"Old Todo Upper"},
			{"block_id":"b-chart","type":"chart","title":"Revenue"},
			{"block_id":"b-widget","type":"widget","title":"Summary"}
		]
	}`)
	_, err := st.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     u.ID,
		EntityType: protocol.SyncEntityMessage,
		EntityID:   "msg-mixed",
		Op:         protocol.SyncOpUpsert,
		Payload:    mixedPayload,
	})
	if err != nil {
		t.Fatalf("AppendSyncEvent mixed: %v", err)
	}

	todoOnlyPayload := json.RawMessage(`{
		"id": "msg-todo-only",
		"content": "Legacy text.",
		"todo_items": [{"id":"t2","title":"Done","status":"completed"}],
		"ui_blocks": [
			{"block_id":"b-todo-only","type":"todo","title":"Only Todo"}
		]
	}`)
	_, err = st.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     u.ID,
		EntityType: protocol.SyncEntityMessage,
		EntityID:   "msg-todo-only",
		Op:         protocol.SyncOpUpsert,
		Payload:    todoOnlyPayload,
	})
	if err != nil {
		t.Fatalf("AppendSyncEvent todo-only: %v", err)
	}

	changes, err := svc.ListChanges(ctx, u.ID, 0, 50)
	if err != nil {
		t.Fatalf("ListChanges: %v", err)
	}
	if len(changes.Events) != 2 {
		t.Fatalf("expected 2 sync events, got %d", len(changes.Events))
	}

	mixedMap, ok := changes.Events[0].Payload.(map[string]any)
	if !ok {
		t.Fatalf("expected map payload for mixed event, got %T", changes.Events[0].Payload)
	}
	if _, hasTodo := mixedMap["todo_items"]; hasTodo {
		t.Fatalf("expected todo_items stripped from mixed sync event: %#v", mixedMap)
	}
	blocks, ok := mixedMap["ui_blocks"].([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("expected 2 non-todo ui_blocks preserved, got %#v", mixedMap["ui_blocks"])
	}
	if blocks[0].(map[string]any)["type"] != "chart" || blocks[1].(map[string]any)["type"] != "widget" {
		t.Fatalf("unexpected surviving ui_blocks: %#v", blocks)
	}

	todoOnlyMap, ok := changes.Events[1].Payload.(map[string]any)
	if !ok {
		t.Fatalf("expected map payload for todo-only event, got %T", changes.Events[1].Payload)
	}
	if _, hasTodo := todoOnlyMap["todo_items"]; hasTodo {
		t.Fatalf("expected todo_items stripped from todo-only sync event: %#v", todoOnlyMap)
	}
	if _, hasBlocks := todoOnlyMap["ui_blocks"]; hasBlocks {
		t.Fatalf("expected empty ui_blocks key removed after filtering todo blocks: %#v", todoOnlyMap)
	}
}
