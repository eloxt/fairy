package context

import (
	stdctx "context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestAssembler_FiltersHistoricalTodoWriteStepsAndMixedSteps(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-todo-replay",
		UserID:   "user-1",
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   3,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	u1, err := st.CreateMessage(ctx, store.Message{
		ID:             "u-todo-replay",
		UserID:         "user-1",
		BotID:          bot.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "帮我查一下最新的发布公告",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
		CreatedAt:      now,
	})
	if err != nil {
		t.Fatalf("CreateMessage u1: %v", err)
	}
	u1ID := u1.ID
	a1, err := st.CreateMessage(ctx, store.Message{
		ID:                  "a-todo-replay",
		UserID:              "user-1",
		BotID:               bot.ID,
		Role:                protocol.MessageRoleAssistant,
		Content:             "已经查到最新公告并整理完毕。",
		ParentUserMessageID: &u1ID,
		TopicSegmentID:      &seg.ID,
		Status:              protocol.MessageStatusCompleted,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t1", Title: "历史待办不应注入", Status: protocol.TodoStatusInProgress},
		},
		CreatedAt: now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatalf("CreateMessage a1: %v", err)
	}

	// Step 1: pure todo_write step (must be skipped entirely without emitting an empty assistant step).
	// Step 2: mixed step with todo_write + web_search (must filter todo_write while keeping web_search).
	if err := st.SaveMessageToolSteps(ctx, "user-1", bot.ID, a1.ID, []store.MessageToolStep{
		{
			StepIndex: 1,
			ToolCalls: []store.PersistedToolCall{
				{ID: "call-todo-only", Name: "todo_write", Arguments: json.RawMessage(`{"items":[{"title":"step1","status":"in_progress"}]}`)},
			},
			ToolResults: []store.PersistedToolResult{
				{ToolCallID: "call-todo-only", ToolName: "todo_write", Content: `{"ok":true}`, ToolSeq: 1},
			},
		},
		{
			StepIndex: 2,
			ToolCalls: []store.PersistedToolCall{
				{ID: "call-todo-mixed", Name: "todo_write", Arguments: json.RawMessage(`{"items":[{"title":"step2","status":"completed"}]}`)},
				{ID: "call-search-keep", Name: "web_search", Arguments: json.RawMessage(`{"query":"release notes"}`)},
			},
			ToolResults: []store.PersistedToolResult{
				{ToolCallID: "call-todo-mixed", ToolName: "todo_write", Content: `{"ok":true}`, ToolSeq: 2},
				{ToolCallID: "call-search-keep", ToolName: "web_search", Content: `{"results":[{"title":"v1.0"}]}`, ToolSeq: 3},
			},
		},
	}); err != nil {
		t.Fatalf("SaveMessageToolSteps: %v", err)
	}

	u2, err := st.CreateMessage(ctx, store.Message{
		ID:             "u2-todo-replay",
		UserID:         "user-1",
		BotID:          bot.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "继续说说细节",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
		CreatedAt:      now.Add(5 * time.Second),
	})
	if err != nil {
		t.Fatalf("CreateMessage u2: %v", err)
	}

	out, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-1",
		Bot:         bot,
		Model:       model,
		UserMessage: u2,
		Now:         now.Add(5 * time.Second),
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}

	sawWebSearchCall := false
	sawWebSearchResult := false
	sawAssistantProse := false
	for _, cm := range out.Messages {
		for _, tc := range cm.ToolCalls {
			if strings.EqualFold(tc.Name, "todo_write") {
				t.Fatalf("historical todo_write tool call leaked into assembled LLM messages: %+v", tc)
			}
			if tc.Name == "web_search" && tc.ID == "call-search-keep" {
				sawWebSearchCall = true
			}
		}
		if cm.ToolResult != nil {
			if strings.EqualFold(cm.ToolResult.Name, "todo_write") || cm.ToolResult.CallID == "call-todo-only" || cm.ToolResult.CallID == "call-todo-mixed" {
				t.Fatalf("historical todo_write tool result leaked into assembled LLM messages: %+v", cm.ToolResult)
			}
			if cm.ToolResult.Name == "web_search" && cm.ToolResult.CallID == "call-search-keep" {
				sawWebSearchResult = true
			}
		}
		if cm.Role == llm.RoleAssistant && strings.Contains(cm.Content, "已经查到最新公告并整理完毕") {
			sawAssistantProse = true
		}
	}
	if !sawWebSearchCall || !sawWebSearchResult || !sawAssistantProse {
		t.Fatalf("expected web_search call/result and assistant prose preserved: call=%v res=%v prose=%v", sawWebSearchCall, sawWebSearchResult, sawAssistantProse)
	}
}

func TestBuildStructuredCompactionTranscript_FiltersTodoWriteAndTodoItems(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	u1 := store.Message{
		ID:        "msg-u1-comp",
		Role:      protocol.MessageRoleUser,
		Seq:       1,
		Content:   "查一下 Go 1.25 发布说明",
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: t0,
	}
	a1 := store.Message{
		ID:      "msg-a1-comp",
		Role:    protocol.MessageRoleAssistant,
		Seq:     2,
		Content: "Go 1.25 已发布。",
		Status:  protocol.MessageStatusCompleted,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t-old", Title: "旧待办不应出现在摘要", Status: protocol.TodoStatusPending},
		},
		CreatedAt: t0.Add(5 * time.Second),
	}

	turns := []CompactionTurn{
		{
			Messages: []store.Message{u1, a1},
			ChatMessages: []llm.ChatMessage{
				{Role: llm.RoleUser, Content: u1.Content},
				{
					Role: llm.RoleAssistant,
					ToolCalls: []llm.ToolCall{
						{ID: "c-todo", Name: "todo_write", Arguments: json.RawMessage(`{"items":[{"title":"secret todo"}]}`)},
						{ID: "c-search", Name: "web_search", Arguments: json.RawMessage(`{"query":"go 1.25"}`)},
					},
				},
				{
					Role: llm.RoleTool,
					ToolResult: &llm.ToolResult{
						CallID:  "c-todo",
						Name:    "todo_write",
						Content: `{"ok":true,"secret":"todo_result_should_hide"}`,
					},
				},
				{
					Role: llm.RoleTool,
					ToolResult: &llm.ToolResult{
						CallID:  "c-search",
						Name:    "web_search",
						Content: `{"results":[{"title":"Go 1.25 Notes"}]}`,
					},
				},
				{Role: llm.RoleAssistant, Content: a1.Content},
			},
		},
	}

	built := BuildStructuredCompactionTranscript("", turns, nil, "UTC")
	if len(built.ActiveTodos) != 0 {
		t.Fatalf("expected ActiveTodos empty, got %+v", built.ActiveTodos)
	}
	for _, forbidden := range []string{"todo_write", "todo_result_should_hide", "<active_todos>", "旧待办不应出现在摘要"} {
		if strings.Contains(built.Transcript, forbidden) {
			t.Fatalf("compaction transcript leaked deprecated todo content %q:\n%s", forbidden, built.Transcript)
		}
	}
	if !strings.Contains(built.Transcript, "assistant_tool_call: web_search") || !strings.Contains(built.Transcript, "tool_result(web_search)") {
		t.Fatalf("expected web_search call and result preserved in transcript:\n%s", built.Transcript)
	}

	cp := BuildDeterministicCheckpointSummaryWithMeta("", turns, nil, "UTC", nil, 600)
	if strings.Contains(cp, "旧待办不应出现在摘要") || strings.Contains(cp, "todo_write") {
		t.Fatalf("deterministic checkpoint summary leaked historical todo:\n%s", cp)
	}
}

func TestAssembler_PrevTopicFallbackIgnoresHistoricalTodoItems(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	prevSeg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-prev-todo",
		UserID:   "user-1",
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   2,
		Status:   store.TopicSegmentClosed,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment prev: %v", err)
	}
	uPrev, _ := st.CreateMessage(ctx, store.Message{
		ID:             "u-prev-1",
		UserID:         "user-1",
		BotID:          bot.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "排查线上磁盘告警",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &prevSeg.ID,
		CreatedAt:      now.Add(-2 * time.Hour),
	})
	uPrevID := uPrev.ID
	_, _ = st.CreateMessage(ctx, store.Message{
		ID:                  "a-prev-1",
		UserID:              "user-1",
		BotID:               bot.ID,
		Role:                protocol.MessageRoleAssistant,
		Content:             "已清理旧日志文件。",
		ParentUserMessageID: &uPrevID,
		TopicSegmentID:      &prevSeg.ID,
		Status:              protocol.MessageStatusCompleted,
		TodoItems: []protocol.TodoItemDTO{
			{ID: "t-prev", Title: "历史跨话题待办不应出现", Status: protocol.TodoStatusInProgress},
		},
		CreatedAt: now.Add(-2*time.Hour + time.Minute),
	})

	curSeg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-cur-todo",
		UserID:   "user-1",
		BotID:    bot.ID,
		StartSeq: 3,
		EndSeq:   3,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment cur: %v", err)
	}

	uCur, err := st.CreateMessage(ctx, store.Message{
		ID:             "u-cur-1",
		UserID:         "user-1",
		BotID:          bot.ID,
		Role:           protocol.MessageRoleUser,
		Content:        "今天天气怎么样",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &curSeg.ID,
		CreatedAt:      now,
	})
	if err != nil {
		t.Fatalf("CreateMessage uCur: %v", err)
	}

	out, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-1",
		Bot:         bot,
		Model:       model,
		UserMessage: uCur,
		Now:         now,
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	combined := out.SystemPrefix + "\n" + out.SystemDynamic
	for _, m := range out.Messages {
		combined += "\n" + m.CombinedText()
	}
	if strings.Contains(combined, "历史跨话题待办不应出现") || strings.Contains(combined, "<active_todos>") {
		t.Fatalf("previous topic fallback leaked historical TodoItems:\n%s", combined)
	}
}
