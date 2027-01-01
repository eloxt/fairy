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
		ToolTraces: []protocol.ToolTraceDTO{
			{CallID: "tc-todo", ToolName: "todo_write", Succeeded: true, DurationMs: 5},
			{CallID: "tc-search", ToolName: "web_search", Succeeded: true, DurationMs: 120},
		},
		UIBlocks: []protocol.UIBlockDTO{
			{BlockID: "blk-todo", Type: protocol.UIBlockType("todo"), Title: "Legacy Todo Block"},
			{BlockID: "blk-todo-ws", Type: protocol.UIBlockType(" TODO "), Title: "Legacy Todo Block Whitespace Upper"},
			{BlockID: "blk-chart", Type: protocol.UIBlockTypeChart, Title: "Retention Chart"},
			{BlockID: "blk-widget", Type: protocol.UIBlockTypeWidget, Title: "Metrics Widget"},
		},
	}

	dto := msg.ToDTO()
	if len(dto.TodoItems) != 0 {
		t.Fatalf("expected Message.ToDTO() to omit historical TodoItems, got %+v", dto.TodoItems)
	}
	if len(dto.UIBlocks) != 2 || dto.UIBlocks[0].BlockID != "blk-chart" || dto.UIBlocks[1].BlockID != "blk-widget" {
		t.Fatalf("expected Message.ToDTO() to strip legacy todo UIBlocks while preserving chart+widget, got %+v", dto.UIBlocks)
	}
	if len(dto.ToolTraces) != 2 || dto.ToolTraces[0].ToolName != "todo_write" || dto.ToolTraces[1].ToolName != "web_search" {
		t.Fatalf("expected historical ToolTraces preserved intact in ToDTO(), got %+v", dto.ToolTraces)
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
	if len(decoded.TodoItems) != 0 || len(decoded.UIBlocks) != 2 || len(decoded.ToolTraces) != 2 {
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
		ToolTraces: []protocol.ToolTraceDTO{
			{CallID: "tc-todo-store", ToolName: "todo_write", Succeeded: true, DurationMs: 8},
		},
		UIBlocks: []protocol.UIBlockDTO{
			{BlockID: "b-todo", Type: protocol.UIBlockType("todo"), Title: "旧清单"},
			{BlockID: "b-todo-ws", Type: protocol.UIBlockType(" TODO "), Title: "旧清单大写"},
		},
	})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}

	gotByID, err := st.GetMessageByID(ctx, u.ID, bot.ID, m.ID)
	if err != nil {
		t.Fatalf("GetMessageByID failed on historical todo message: %v", err)
	}
	dtoByID := gotByID.ToDTO()
	if len(dtoByID.TodoItems) != 0 || len(dtoByID.UIBlocks) != 0 || len(dtoByID.ToolTraces) != 1 {
		t.Fatalf("unexpected GetMessageByID ToDTO(): todo=%+v blocks=%+v traces=%+v", dtoByID.TodoItems, dtoByID.UIBlocks, dtoByID.ToolTraces)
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
	if len(dto.TodoItems) != 0 || len(dto.UIBlocks) != 0 || len(dto.ToolTraces) != 1 {
		t.Fatalf("expected historical todo fields omitted in API DTO, got todo=%+v blocks=%+v traces=%+v", dto.TodoItems, dto.UIBlocks, dto.ToolTraces)
	}
}
