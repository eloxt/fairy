package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestActiveTodosPreservationInTopicCompact(t *testing.T) {
	todos := []protocol.TodoItemDTO{
		{ID: "1", Title: "已完成初始化", Status: protocol.TodoStatusCompleted},
		{ID: "2", Title: "验证数据库连接池", Status: protocol.TodoStatusInProgress},
		{ID: "3", Title: "补充灰度发布文档", Status: protocol.TodoStatusPending},
	}

	block := FormatActiveTodosBlock(todos)
	if strings.Contains(block, "已完成初始化") {
		t.Fatalf("completed todo should not appear in <active_todos>, got:\n%s", block)
	}
	if !strings.Contains(block, "[in_progress] 验证数据库连接池") || !strings.Contains(block, "[pending] 补充灰度发布文档") {
		t.Fatalf("expected unfinished todos in block, got:\n%s", block)
	}

	ensured := EnsureActiveTodosInSummary("已推进到验证数据库连接池阶段。", todos)
	if strings.Contains(ensured, "已完成初始化") {
		t.Fatalf("completed todo must not be force-appended")
	}
	if strings.Contains(ensured, "[in_progress] 验证数据库连接池") {
		t.Fatalf("already-mentioned todo should not be duplicated in tail, got:\n%s", ensured)
	}
	if !strings.Contains(ensured, "<active_todos>[pending] 补充灰度发布文档</active_todos>") {
		t.Fatalf("omitted unfinished todo must be preserved in tail, got:\n%s", ensured)
	}

	// End-to-end handleTopicCompact verifies prompt injection + deterministic summary fallback.
	ctx := context.Background()
	st := store.NewMemoryStore()
	u, err := st.CreateUser(ctx, store.User{
		Email:        "compact-todos@test.local",
		PasswordHash: "hash",
		Nickname:     "CompactUser",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	bot, _, err := st.EnsureDefaultBot(ctx, u.ID, nil)
	if err != nil {
		t.Fatalf("EnsureDefaultBot: %v", err)
	}
	compactMod, err := st.CreateModel(ctx, store.Model{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-test",
		DisplayName:     "Claude Test",
		IsDefault:       true,
		IsEnabled:       true,
		ContextWindow:   128000,
		MaxOutputTokens: 4096,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	rawCompactID, _ := json.Marshal(compactMod.ID)
	_, _ = st.SetSetting(ctx, store.SettingKeyCompactModelID, rawCompactID)
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		UserID:   u.ID,
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   2,
		Status:   store.TopicSegmentClosed,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	userMsg, _ := st.CreateMessage(ctx, store.Message{
		UserID:  u.ID,
		BotID:   bot.ID,
		Role:    protocol.MessageRoleUser,
		Content: "请推进发布准备工作",
		Status:  protocol.MessageStatusCompleted,
	})
	parentUserID := userMsg.ID
	_, _ = st.CreateMessage(ctx, store.Message{
		UserID:              u.ID,
		BotID:               bot.ID,
		Role:                protocol.MessageRoleAssistant,
		Content:             "已记录当前进度。",
		ParentUserMessageID: &parentUserID,
		TodoItems:           todos,
		Status:              protocol.MessageStatusCompleted,
	})

	fp := llm.NewFakeProvider()
	var captured llm.StreamRequest
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		captured = req
		// Mock LLM intentionally omits all unfinished todos from summary.
		return llm.FakeStreamStep{
			Chunks: []string{`{"summary":"讨论了发布准备工作。","key_entities":["发布"]}`},
			Usage:  llm.TokenUsage{InputTokens: 90, OutputTokens: 20},
		}
	}
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	router.SetEmbedder(llm.NewFakeEmbedder(8))

	w := New(st, router, nil, usageSvc, nil)
	payload, _ := json.Marshal(map[string]string{
		"user_id":    u.ID,
		"bot_id":     bot.ID,
		"segment_id": seg.ID,
	})
	if err := w.handleTopicCompact(ctx, store.BGJob{ID: "job-todo-1", Payload: payload}, time.Now()); err != nil {
		t.Fatalf("handleTopicCompact: %v", err)
	}

	if len(captured.Messages) == 0 {
		t.Fatalf("expected compaction prompt message")
	}
	if strings.Contains(captured.Messages[0].Content, "<active_todos>") || strings.Contains(captured.Messages[0].Content, "验证数据库连接池") || strings.Contains(captured.Messages[0].Content, "补充灰度发布文档") {
		t.Fatalf("historical TodoItems must NOT be injected into compaction prompt, got:\n%s", captured.Messages[0].Content)
	}
	if !strings.Contains(captured.SystemPrefix, "handover brief") {
		t.Fatalf("expected adaptive handover brief instructions in compaction system prompt")
	}

	updated, err := st.GetTopicSegmentByID(ctx, u.ID, seg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	for _, forbidden := range []string{"<active_todos>", "验证数据库连接池", "补充灰度发布文档", "已完成初始化"} {
		if strings.Contains(updated.Summary, forbidden) {
			t.Fatalf("historical todo %q must not be injected into compacted summary, got:\n%s", forbidden, updated.Summary)
		}
	}
}
