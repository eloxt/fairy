package context

import (
	stdctx "context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// [B-P2-4] Verify non-Force watermark fold skips folding when SpillOverflow returns empty (spill failed),
// preventing irreversible data loss, while Force=true still folds for emergency context recovery.
func TestReviewFix_B_P2_4_SpillFailureSkipsNonForceFold(t *testing.T) {
	origContent := strings.Repeat("important log line\n", 1500) // ~28KB, exceeds 70% of 8000 tokens
	msgs := []llm.ChatMessage{
		{Role: llm.RoleUser, Content: "analyze logs"},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c1", Name: "shell_exec", Content: origContent}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c2", Name: "file_read", Content: "recent-1"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c3", Name: "file_read", Content: "recent-2"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c4", Name: "file_read", Content: "recent-3"}},
	}
	seqs := []int64{1, 2, 3, 4, 5}

	// 1. Non-Force fold: SpillOverflow fails ("") -> must NOT fold c1 (preserve original content).
	resNonForce := FoldOldToolOutputsWithOptions(msgs, 8000, 0, seqs, WatermarkFoldOptions{
		Force:         false,
		SpillOverflow: func(toolName, content string) string { return "" },
	})
	if resNonForce.FoldedCount != 0 {
		t.Fatalf("expected non-Force fold to skip folding when SpillOverflow fails, got FoldedCount=%d", resNonForce.FoldedCount)
	}
	if resNonForce.Messages[1].ToolResult.Content != origContent {
		t.Fatalf("expected original content preserved when spill fails in non-Force mode")
	}

	// 2. Force=true fold: SpillOverflow fails ("") -> still folds for emergency token recovery.
	resForce := FoldOldToolOutputsWithOptions(msgs, 8000, 0, seqs, WatermarkFoldOptions{
		Force:         true,
		SpillOverflow: func(toolName, content string) string { return "" },
	})
	if resForce.FoldedCount != 1 {
		t.Fatalf("expected Force=true fold to proceed even if spill fails, got FoldedCount=%d", resForce.FoldedCount)
	}
	if !strings.HasPrefix(resForce.Messages[1].ToolResult.Content, "[Folded earlier tool output: shell_exec") {
		t.Fatalf("expected folded placeholder in Force mode, got %q", resForce.Messages[1].ToolResult.Content)
	}
}

// [B-P2-6] Verify Assembler accounts for SystemDynamic tokens in the hard budget calculation so
// large CapabilityOverview blocks cannot push the assembled prompt over the model's context budget.
func TestReviewFix_B_P2_6_AssemblerCountsSysDynamicTokens(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()

	user, err := st.CreateUser(ctx, store.User{Email: "u_dyn_budget@test.local", PasswordHash: "x"})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	bot, err := st.CreateBot(ctx, store.Bot{UserID: user.ID, Name: "Fairy", SystemPrompt: "Be concise"})
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}

	// Seed 12 historical messages (~300 chars each) inside an open topic segment so Assemble
	// includes them in recentChats and budget trimming has history to drop.
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		UserID:   user.ID,
		BotID:    bot.ID,
		Status:   store.TopicSegmentOpen,
		StartSeq: 1,
		EndSeq:   12,
	})
	if err != nil {
		t.Fatalf("create topic segment: %v", err)
	}
	for i := 1; i <= 12; i++ {
		role := protocol.MessageRoleUser
		if i%2 == 0 {
			role = protocol.MessageRoleAssistant
		}
		segID := seg.ID
		_, err := st.CreateMessage(ctx, store.Message{
			BotID:          bot.ID,
			UserID:         user.ID,
			TopicSegmentID: &segID,
			Seq:            int64(i),
			Role:           role,
			Content:        fmt.Sprintf("history turn %d: %s", i, strings.Repeat("alpha beta gamma ", 18)),
			Status:         protocol.MessageStatusCompleted,
			CreatedAt:      now.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatalf("seed msg %d: %v", i, err)
		}
	}

	asm := NewAssembler(st, nil, nil)
	// ContextWindow=5500 => EffectiveWindow=4400, Trigger=3520 tokens (accommodating V2.11.1+V2.13+V2.14 default template).
	model := store.Model{ContextWindow: 5500}
	userMsg := store.Message{Content: "latest question", Seq: 13}

	outSmallDyn, err := asm.Assemble(ctx, AssembleInput{
		UserID:             user.ID,
		Bot:                bot,
		Model:              model,
		UserMessage:        userMsg,
		CapabilityOverview: "small",
		Now:                now.Add(20 * time.Minute),
	})
	if err != nil {
		t.Fatalf("assemble small dyn: %v", err)
	}

	// Huge CapabilityOverview (~1500 tokens) should consume budget and trim more history messages.
	hugeOverview := "[可用能力概览]\n" + strings.Repeat("connector_tool_description_entry ", 450)
	outHugeDyn, err := asm.Assemble(ctx, AssembleInput{
		UserID:             user.ID,
		Bot:                bot,
		Model:              model,
		UserMessage:        userMsg,
		CapabilityOverview: hugeOverview,
		Now:                now.Add(20 * time.Minute),
	})
	if err != nil {
		t.Fatalf("assemble huge dyn: %v", err)
	}

	if len(outHugeDyn.Messages) >= len(outSmallDyn.Messages) {
		t.Fatalf("expected large SystemDynamic to consume budget and trim history: smallDynMsgs=%d hugeDynMsgs=%d",
			len(outSmallDyn.Messages), len(outHugeDyn.Messages))
	}
}
