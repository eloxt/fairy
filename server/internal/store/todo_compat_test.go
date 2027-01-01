package store

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestMessageToDTO_HistoricalTodoItemsAndLegacyTodoUIBlockCompat(t *testing.T) {
	msg := Message{
		ID:      "msg-hist-todo",
		BotID:   "bot-1",
		UserID:  "user-1",
		Role:    protocol.MessageRoleAssistant,
		Content: "历史回复内容",
		Status:  protocol.MessageStatusCompleted,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t1", Title: "历史步骤 1", Status: protocol.TodoStatusCompleted},
			{ID: "t2", Title: "历史步骤 2", Status: protocol.TodoStatusInProgress},
		},
		UIBlocks: []protocol.UIBlockDTO{
			{BlockID: "blk-todo", Type: protocol.UIBlockType("todo"), Title: "Legacy Todo Block"},
			{BlockID: "blk-chart", Type: protocol.UIBlockTypeChart, Title: "Retention Chart"},
		},
	}

	dto := msg.ToDTO()
	if len(dto.TodoItems) != 0 {
		t.Fatalf("expected Message.ToDTO() to omit historical TodoItems, got %+v", dto.TodoItems)
	}
	if len(dto.UIBlocks) != 1 || dto.UIBlocks[0].BlockID != "blk-chart" {
		t.Fatalf("expected Message.ToDTO() to strip legacy todo UIBlock while preserving chart block, got %+v", dto.UIBlocks)
	}

	// Ensure marshaled wire JSON contains neither todo_items nor legacy todo block.
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("json.Marshal(dto): %v", err)
	}
	var decoded protocol.MessageDTO
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(dto): %v", err)
	}
	if len(decoded.TodoItems) != 0 || len(decoded.UIBlocks) != 1 {
		t.Fatalf("unexpected round-tripped DTO: %+v", decoded)
	}
}

func TestMemoryStore_HistoricalTodoItemsReadableWithoutError(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u, err := st.CreateUser(ctx, User{
		Email:        "todo-compat@example.com",
		PasswordHash: "hash",
		Nickname:     "Tester",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	bot, err := st.CreateBot(ctx, Bot{UserID: u.ID, Name: "CompatBot"})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	m, err := st.CreateMessage(ctx, Message{
		BotID:   bot.ID,
		UserID:  u.ID,
		Role:    protocol.MessageRoleAssistant,
		Content: "历史消息",
		Status:  protocol.MessageStatusCompleted,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t1", Title: "旧待办", Status: protocol.TodoStatusCompleted},
		},
		UIBlocks: []protocol.UIBlockDTO{
			{BlockID: "b-todo", Type: protocol.UIBlockType("todo"), Title: "旧清单"},
		},
	})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}

	listed, _, _, err := st.ListMessages(ctx, MessageListFilter{
		UserID: u.ID,
		BotID:  bot.ID,
		Limit:  10,
	})
	if err != nil || len(listed) != 1 || listed[0].ID != m.ID {
		t.Fatalf("ListMessages failed on historical todo message: len=%d err=%v", len(listed), err)
	}
	dto := listed[0].ToDTO()
	if len(dto.TodoItems) != 0 || len(dto.UIBlocks) != 0 {
		t.Fatalf("expected historical todo fields omitted in API DTO, got todo=%+v blocks=%+v", dto.TodoItems, dto.UIBlocks)
	}
}
