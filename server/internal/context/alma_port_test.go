package context

import (
	stdctx "context"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

func TestWatermarkFold_DeterministicReplaySpillAndImageExemption(t *testing.T) {
	// 1. Watermark replay works even when total prompt is far below 70% soft threshold.
	msgs := []llm.ChatMessage{
		{Role: llm.RoleUser, Content: "u1"},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c1", Name: "file_read", Content: strings.Repeat("a", 800)}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c2", Name: "file_read", Content: strings.Repeat("b", 800)}},
	}
	seqs := []int64{1, 2, 3}
	var spilledCalls int
	res := FoldOldToolOutputsWithOptions(msgs, 100000, 2, seqs, WatermarkFoldOptions{
		SpillOverflow: func(toolName, content string) string {
			spilledCalls++
			return "ovf_replay_001"
		},
	})
	if res.FoldedCount != 1 {
		t.Fatalf("expected deterministic watermark replay to fold seq=2 even below 70%%, got cleared=%d", res.FoldedCount)
	}
	if spilledCalls != 1 {
		t.Fatalf("expected 1 overflow spill for 800-rune folded output, got %d", spilledCalls)
	}
	if !strings.Contains(res.Messages[1].ToolResult.Content, "ovf_replay_001") || !strings.Contains(res.Messages[1].ToolResult.Content, "read_tool_overflow") {
		t.Fatalf("expected folded summary to contain ref_id and read_tool_overflow hint, got %q", res.Messages[1].ToolResult.Content)
	}
	if res.Messages[2].ToolResult.Content != strings.Repeat("b", 800) {
		t.Fatalf("expected seq=3 (> watermark) untouched")
	}

	// 2. Below reclaimable threshold: MUST NOT spill any orphan blobs!
	msgsSmall := []llm.ChatMessage{
		{Role: llm.RoleUser, Content: strings.Repeat("u", 20000)},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "s1", Name: "file_read", Content: strings.Repeat("z", 900)}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "s2", Name: "file_read", Content: "recent1"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "s3", Name: "file_read", Content: "recent2"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "s4", Name: "file_read", Content: "recent3"}},
	}
	seqsSmall := []int64{1, 2, 3, 4, 5}
	orphanSpills := 0
	resSmall := FoldOldToolOutputsWithOptions(msgsSmall, 10000, 0, seqsSmall, WatermarkFoldOptions{
		SpillOverflow: func(toolName, content string) string {
			orphanSpills++
			return "ovf_orphan"
		},
	})
	if resSmall.FoldedCount != 0 || orphanSpills != 0 {
		t.Fatalf("expected no fold and zero orphan spills below MinReclaimableToolTokens, got cleared=%d spills=%d", resSmall.FoldedCount, orphanSpills)
	}

	// 3. Image-bearing tool outputs are exempted from folding even under pressure.
	bigText := strings.Repeat("log line data\n", 2000) // ~28KB -> ~7K tokens (> 70% of 8000)
	msgsImg := []llm.ChatMessage{
		{Role: llm.RoleUser, Content: "inspect"},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{
			CallID:  "img1",
			Name:    "screen_capture",
			Content: strings.Repeat("x", 900),
			Images:  []llm.ContentPart{{Type: llm.ContentPartImage, MIMEType: "image/jpeg", Data: []byte{0xFF, 0xD8}}},
		}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "t1", Name: "shell_exec", Content: bigText}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "t2", Name: "file_read", Content: "r1"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "t3", Name: "file_read", Content: "r2"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "t4", Name: "file_read", Content: "r3"}},
	}
	seqsImg := []int64{1, 2, 3, 4, 5, 6}
	resImg := FoldOldToolOutputsWithOptions(msgsImg, 8000, 0, seqsImg, WatermarkFoldOptions{
		SpillOverflow: func(toolName, content string) string { return "ovf_img_test" },
	})
	if resImg.Messages[1].ToolResult.Content != strings.Repeat("x", 900) || len(resImg.Messages[1].ToolResult.Images) != 1 {
		t.Fatalf("image-bearing tool output must NEVER be folded")
	}
	if !strings.Contains(resImg.Messages[2].ToolResult.Content, "ovf_img_test") {
		t.Fatalf("expected non-image big tool output folded with spilled ref_id, got %q", resImg.Messages[2].ToolResult.Content)
	}
}

func TestAssembler_DualSystemBlockStabilityAndScheduledLoadedTools(t *testing.T) {
	ctx := stdctx.Background()
	st := store.NewMemoryStore()

	user, err := st.CreateUser(ctx, store.User{Email: "u_dual@test.local", PasswordHash: "x"})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	bot, err := st.CreateBot(ctx, store.Bot{UserID: user.ID, Name: "Fairy", SystemPrompt: "Be helpful"})
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		UserID:      user.ID,
		BotID:       bot.ID,
		Status:      store.TopicSegmentOpen,
		StartSeq:    1,
		EndSeq:      1,
		LoadedTools: []string{"google_calendar_list_events", "web_fetch"},
	})
	if err != nil {
		t.Fatalf("create seg: %v", err)
	}

	asm := NewAssembler(st, nil, nil)
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	model := store.Model{ContextWindow: 128000}

	outOnline, err := asm.Assemble(ctx, AssembleInput{
		UserID:             user.ID,
		Bot:                bot,
		Model:              model,
		UserMessage:        store.Message{Content: "hello", Seq: 1},
		CapabilityOverview: "[可用能力概览]\n电脑已在线",
		Now:                now,
	})
	if err != nil {
		t.Fatalf("assemble online: %v", err)
	}
	outOffline, err := asm.Assemble(ctx, AssembleInput{
		UserID:             user.ID,
		Bot:                bot,
		Model:              model,
		UserMessage:        store.Message{Content: "hello", Seq: 1},
		CapabilityOverview: "[可用能力概览]\n电脑未在线",
		Now:                now,
	})
	if err != nil {
		t.Fatalf("assemble offline: %v", err)
	}

	if outOnline.SystemPrefix != outOffline.SystemPrefix {
		t.Fatalf("expected SystemPrefix byte-identical across capability overview changes")
	}
	if strings.Contains(outOnline.SystemPrefix, "[可用能力概览]") {
		t.Fatalf("CapabilityOverview must NOT be in SystemPrefix")
	}
	if outOnline.SystemDynamic != "" || outOffline.SystemDynamic != "" {
		t.Fatalf("V2.7: expected empty SystemDynamic (single static system block), got %q / %q", outOnline.SystemDynamic, outOffline.SystemDynamic)
	}
	if !strings.Contains(outOnline.Messages[len(outOnline.Messages)-1].Content, "<available_capabilities>") ||
		!strings.Contains(outOnline.Messages[len(outOnline.Messages)-1].Content, "电脑已在线") ||
		!strings.Contains(outOffline.Messages[len(outOffline.Messages)-1].Content, "电脑未在线") {
		t.Fatalf("expected capability overview in <available_capabilities> user message block")
	}
	if !strings.Contains(outOnline.SystemPrefix, "NEVER fabricate unverified file contents") {
		t.Fatalf("expected P2-4 anti-fabrication operational rule in SystemPrefix")
	}

	schedOut, err := asm.AssembleScheduled(ctx, AssembleScheduledInput{
		UserID:             user.ID,
		Bot:                bot,
		Model:              model,
		Title:              "Daily Brief",
		Instruction:        "Check calendar",
		Timezone:           "UTC",
		ScheduledFor:       now,
		CapabilityOverview: "[可用能力概览]\n定时任务模式",
		Now:                now,
	})
	if err != nil {
		t.Fatalf("assemble scheduled: %v", err)
	}
	if schedOut.SegmentID != seg.ID || len(schedOut.LoadedTools) != 2 {
		t.Fatalf("expected AssembleScheduled to restore open segment LoadedTools, got seg=%s loaded=%v", schedOut.SegmentID, schedOut.LoadedTools)
	}
	if strings.Contains(schedOut.SystemPrefix, "[可用能力概览]") || schedOut.SystemDynamic != "" || !strings.Contains(schedOut.Messages[0].Content, "定时任务模式") {
		t.Fatalf("V2.7: expected scheduled CapabilityOverview in user message with empty SystemDynamic, got dyn=%q msg=%q", schedOut.SystemDynamic, schedOut.Messages[0].Content)
	}
}
