package context

import (
	"bytes"
	stdctx "context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV27_OnceBlocks_DedupeAndReEmitOnChange(t *testing.T) {
	capV1 := WrapXMLBlock("available_capabilities", "desktop: online\nconnectors: calendar")
	capV2 := WrapXMLBlock("available_capabilities", "desktop: offline\nconnectors: calendar")
	prevTopic := WrapXMLBlock("prev_topic_summary", "prior summary body")

	// Turn 1: nothing emitted yet -> emit both.
	kept1, tags1 := NewOnceBlocks([]string{capV1, prevTopic}, nil)
	if len(kept1) != 2 || len(tags1) != 2 {
		t.Fatalf("turn 1 expected 2 once-blocks, got kept=%d tags=%v", len(kept1), tags1)
	}

	// Turn 2: identical blocks already in history -> emit nothing.
	history := []string{strings.Join(kept1, "\n\n") + "\n\nhello"}
	kept2, _ := NewOnceBlocks([]string{capV1, prevTopic}, history)
	if len(kept2) != 0 {
		t.Fatalf("turn 2 expected 0 once-blocks when unchanged, got %v", kept2)
	}

	// Turn 3: available_capabilities changed -> re-emit only the changed tag.
	kept3, tags3 := NewOnceBlocks([]string{capV2, prevTopic}, history)
	if len(kept3) != 1 || tags3[0] != "<available_capabilities>" || kept3[0] != capV2 {
		t.Fatalf("turn 3 expected only updated available_capabilities, got kept=%v tags=%v", kept3, tags3)
	}

	// Turn 4: after emitting capV2, identical capV2 is deduped again.
	history = append(history, capV2+"\n\nnext")
	kept4, _ := NewOnceBlocks([]string{capV2, prevTopic}, history)
	if len(kept4) != 0 {
		t.Fatalf("turn 4 expected 0 once-blocks after capV2 emitted, got %v", kept4)
	}
}

func TestV27_HotMemories_FullDeltaUnchangedAndPostCompactionReinject(t *testing.T) {
	botID := "bot-1"
	m1 := store.Memory{ID: "11111111-aaaa-4000-8000-000000000001", UserID: "u1", Content: "Prefers Go", Tier: protocol.MemoryTierHot}
	m2 := store.Memory{ID: "22222222-bbbb-4000-8000-000000000002", UserID: "u1", BotID: &botID, Content: "Project Fairy", Tier: protocol.MemoryTierHot}

	// Turn 1: full <hot_memories>.
	b1, tag1 := ComputeHotMemoryBlockForTurn(nil, []store.Memory{m1}, []store.Memory{m2})
	if tag1 != "<hot_memories>" || !strings.Contains(b1, "[m:11111111]") || !strings.Contains(b1, "[m:22222222]") {
		t.Fatalf("turn 1 expected full <hot_memories>, got tag=%q block=%q", tag1, b1)
	}

	// Turn 2: unchanged -> empty string.
	b2, tag2 := ComputeHotMemoryBlockForTurn([]string{b1}, []store.Memory{m1}, []store.Memory{m2})
	if b2 != "" || tag2 != "" {
		t.Fatalf("turn 2 expected empty delta when unchanged, got tag=%q block=%q", tag2, b2)
	}

	// Turn 3: m1 updated, m2 removed, m3 added -> <memory_update> with + and - lines only.
	m1Updated := m1
	m1Updated.Content = "Prefers Go and Rust"
	m3 := store.Memory{ID: "33333333-cccc-4000-8000-000000000003", UserID: "u1", BotID: &botID, Content: "Uses PostgreSQL", Tier: protocol.MemoryTierHot}
	b3, tag3 := ComputeHotMemoryBlockForTurn([]string{b1}, []store.Memory{m1Updated}, []store.Memory{m3})
	if tag3 != "<memory_update>" {
		t.Fatalf("turn 3 expected <memory_update>, got tag=%q block=%q", tag3, b3)
	}
	if !strings.Contains(b3, "+ [m:11111111]") || !strings.Contains(b3, "+ [m:33333333]") || !strings.Contains(b3, "- [m:22222222]") {
		t.Fatalf("turn 3 delta missing expected +/- entries:\n%s", b3)
	}

	// Turn 4: unchanged after delta -> empty string.
	b4, tag4 := ComputeHotMemoryBlockForTurn([]string{b1, b3}, []store.Memory{m1Updated}, []store.Memory{m3})
	if b4 != "" || tag4 != "" {
		t.Fatalf("turn 4 expected empty delta after applying b3, got tag=%q block=%q", tag4, b4)
	}

	// Post-compaction (initial <hot_memories> dropped, only b3 or nothing survives): re-emits full <hot_memories>.
	b5, tag5 := ComputeHotMemoryBlockForTurn([]string{b3}, []store.Memory{m1Updated}, []store.Memory{m3})
	if tag5 != "<hot_memories>" || !strings.Contains(b5, "Prefers Go and Rust") || !strings.Contains(b5, "Uses PostgreSQL") {
		t.Fatalf("post-compaction expected full <hot_memories> re-injection, got tag=%q block=%q", tag5, b5)
	}
}

func TestV27_TurnContexts_FirstSendWinsImmutabilityAndHistoricalDocFreeze(t *testing.T) {
	st, memSvc, asm, bot, model := setupContextEnv(t, nil)
	blobStore := attachment.NewMemoryAttachmentStorage()
	asm.SetAttachmentStorage(blobStore)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	_, err := memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID:  "user-1",
		Scope:   protocol.MemoryScopeGlobal,
		Content: "Initial coffee preference: espresso",
		Source:  protocol.MemorySourceManual,
		Actor:   protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("UpsertMemory: %v", err)
	}

	u1ID := "u-freeze-1"
	docText := "SECTION_ALPHA: Quantum widgets cost $42.\n\n" + strings.Repeat("filler paragraph text ", 200) + "\n\nSECTION_BETA: Banana smoothies cost $7."
	if _, err := st.CreateAttachment(ctx, store.Attachment{
		ID:                  "att-doc-1",
		UserID:              "user-1",
		BotID:               bot.ID,
		MessageID:           &u1ID,
		Kind:                protocol.AttachmentKindDocument,
		Filename:            "prices.md",
		MIMEType:            "text/markdown",
		SizeBytes:           int64(len(docText)),
		SHA256:              "sha-doc-1",
		StorageKey:          "doc/1",
		ExtractedText:       docText,
		ExtractedTokenCount: store.EstimateTokens(docText),
		SummaryPlaceholder:  "[曾发送文档：prices.md]",
		Status:              protocol.AttachmentStatusAttached,
	}); err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	u1 := store.Message{
		ID:      u1ID,
		UserID:  "user-1",
		BotID:   bot.ID,
		Seq:     1,
		Role:    protocol.MessageRoleUser,
		Content: "Check SECTION_ALPHA quantum widgets",
		Status:  protocol.MessageStatusCompleted,
	}
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID:             "user-1",
		Bot:                bot,
		Model:              model,
		UserMessage:        u1,
		CapabilityOverview: "cap-v1",
		Timezone:           "UTC",
		Now:                now,
	})
	if err != nil {
		t.Fatalf("Assemble u1: %v", err)
	}
	wireU1 := out1.Messages[len(out1.Messages)-1].CombinedText()
	if !strings.Contains(wireU1, "Initial coffee preference: espresso") || !strings.Contains(wireU1, "Quantum widgets cost $42") {
		t.Fatalf("expected u1 wire text to contain initial hot memory and doc excerpt:\n%s", wireU1)
	}

	// Mutate hot memories + CapabilityOverview, then RETRY u1 -> First-Send-Wins MUST return byte-identical wire text!
	_, _ = memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID:  "user-1",
		Scope:   protocol.MemoryScopeGlobal,
		Content: "Brand new memory added before retry",
		Source:  protocol.MemorySourceManual,
		Actor:   protocol.MemoryActorUser,
	})
	out1Retry, err := asm.Assemble(ctx, AssembleInput{
		UserID:             "user-1",
		Bot:                bot,
		Model:              model,
		UserMessage:        u1,
		CapabilityOverview: "cap-v2-changed",
		Timezone:           "UTC",
		Now:                now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble u1 retry: %v", err)
	}
	wireU1Retry := out1Retry.Messages[len(out1Retry.Messages)-1].CombinedText()
	if wireU1Retry != wireU1 {
		t.Fatalf("First-Send-Wins violated on retry!\nfirst:\n%s\nretry:\n%s", wireU1, wireU1Retry)
	}

	// Persist u1 and a1, then ask u2 about SECTION_BETA -> historical u1 must NOT be re-queried or mutated!
	segID := out1.SegmentID
	u1.TopicSegmentID = &segID
	_, _ = st.CreateMessage(ctx, u1)
	_, _ = st.CreateMessage(ctx, store.Message{
		ID:             "a-freeze-1",
		UserID:         "user-1",
		BotID:          bot.ID,
		Seq:            2,
		Role:           protocol.MessageRoleAssistant,
		Content:        "Quantum widgets are $42.",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &segID,
	})
	out2, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1",
		Bot:    bot,
		Model:  model,
		UserMessage: store.Message{
			ID:      "u-freeze-2",
			UserID:  "user-1",
			BotID:   bot.ID,
			Seq:     3,
			Role:    protocol.MessageRoleUser,
			Content: "Now tell me about SECTION_BETA banana smoothies",
		},
		CapabilityOverview: "cap-v1",
		Timezone:           "UTC",
		Now:                now.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble u2: %v", err)
	}
	if len(out2.Messages) != 3 {
		t.Fatalf("expected 3 messages on turn 2, got %d", len(out2.Messages))
	}
	if out2.Messages[0].CombinedText() != wireU1 {
		t.Fatalf("historical u1 mutated across turns!\nwant:\n%s\ngot:\n%s", wireU1, out2.Messages[0].CombinedText())
	}
	// Turn 2 should receive the new memory as a <memory_update> delta only (not full <hot_memories>).
	wireU2 := out2.Messages[2].CombinedText()
	if !strings.Contains(wireU2, "<memory_update>") || !strings.Contains(wireU2, "Brand new memory added before retry") {
		t.Fatalf("expected <memory_update> delta on turn 2:\n%s", wireU2)
	}
	if strings.Contains(wireU2, "<hot_memories>") {
		t.Fatalf("turn 2 should emit delta, not full <hot_memories>:\n%s", wireU2)
	}
}

func TestV27_ImageOffload_HalfThresholdBatchSequenceAndToolResultImages(t *testing.T) {
	// Verify exact Alma batch formula at=8 -> batch=4.
	expected := map[int]int{
		0: 0, 1: 0, 7: 0,
		8: 4, 9: 4, 10: 4, 11: 4,
		12: 8, 13: 8, 15: 8, 16: 12,
	}
	for total, want := range expected {
		if got := ImageOffloadCount(total, DefaultImageOffloadThreshold); got != want {
			t.Fatalf("ImageOffloadCount(%d, 8) = %d, want %d", total, got, want)
		}
	}

	// Build 8 images across user Parts (5 images) and tool ToolResult.Images (3 images).
	imgBytes := makeContextTestPNG(t, 12, 34, 56)
	orig := []llm.ChatMessage{
		{
			Role:    llm.RoleUser,
			Content: "u0",
			Parts: []llm.ContentPart{
				{Type: llm.ContentPartText, Text: "u0"},
				{Type: llm.ContentPartImage, MIMEType: "image/png", Data: imgBytes},
				{Type: llm.ContentPartImage, MIMEType: "image/png", Data: imgBytes},
			},
		},
		{
			Role: llm.RoleTool,
			ToolResult: &llm.ToolResult{
				CallID:  "tc1",
				Name:    "screen_capture",
				Content: "captured",
				Images: []llm.ContentPart{
					{Type: llm.ContentPartImage, MIMEType: "image/png", Data: imgBytes},
					{Type: llm.ContentPartImage, MIMEType: "image/png", Data: imgBytes},
					{Type: llm.ContentPartImage, MIMEType: "image/png", Data: imgBytes},
				},
			},
		},
		{
			Role:    llm.RoleUser,
			Content: "u2",
			Parts: []llm.ContentPart{
				{Type: llm.ContentPartText, Text: "u2"},
				{Type: llm.ContentPartImage, MIMEType: "image/png", Data: imgBytes},
				{Type: llm.ContentPartImage, MIMEType: "image/png", Data: imgBytes},
				{Type: llm.ContentPartImage, MIMEType: "image/png", Data: imgBytes},
			},
		},
	}
	metas := map[ImagePartPos]ImagePartMeta{
		{MsgIdx: 0, PartIdx: 1, IsToolResult: false}: {AttachmentID: "att11111111", Filename: "a.png", Width: 640, Height: 480},
		{MsgIdx: 0, PartIdx: 2, IsToolResult: false}: {AttachmentID: "att22222222", Filename: "b.png"},
		{MsgIdx: 1, PartIdx: 0, IsToolResult: true}:  {Filename: "screen-1.png"},
		{MsgIdx: 1, PartIdx: 1, IsToolResult: true}:  {Filename: "screen-2.png"},
	}

	out, offloaded := OffloadOldestImages(orig, 8, metas)
	if offloaded != 4 {
		t.Fatalf("expected 4 images offloaded, got %d", offloaded)
	}
	// Msg 0: both images offloaded -> Parts cleared, deterministic placeholders in Content.
	if out[0].HasImageParts() {
		t.Fatalf("expected msg[0] to have 0 image parts remaining")
	}
	if !strings.Contains(out[0].Content, "[较早图片已卸载以节省上下文: a.png (640x480, attachment_id=att11111)]") ||
		!strings.Contains(out[0].Content, "[较早图片已卸载以节省上下文: b.png (attachment_id=att22222)]") {
		t.Fatalf("unexpected msg[0] offloaded placeholder content: %q", out[0].Content)
	}
	// Msg 1 (tool result): oldest 2 images offloaded, 1 newest tool image preserved!
	if len(out[1].ToolResult.Images) != 1 {
		t.Fatalf("expected 1 image remaining on tool result, got %d", len(out[1].ToolResult.Images))
	}
	if !strings.Contains(out[1].ToolResult.Content, "screen-1.png") || !strings.Contains(out[1].ToolResult.Content, "screen-2.png") {
		t.Fatalf("expected tool result offloaded placeholders, got %q", out[1].ToolResult.Content)
	}
	// Msg 2: all 3 newest user images preserved!
	remU2 := 0
	for _, p := range out[2].Parts {
		if p.Type == llm.ContentPartImage {
			remU2++
		}
	}
	if remU2 != 3 {
		t.Fatalf("expected all 3 newest user images preserved, got %d", remU2)
	}
	// Original input slice must not be mutated in place.
	if len(orig[1].ToolResult.Images) != 3 || !orig[0].HasImageParts() {
		t.Fatalf("OffloadOldestImages mutated original input slice")
	}

	// Verify Assembler sets reanchorReason == "batch_image_offload" ONLY on the 7 -> 8 transition, not 8 -> 9!
	st, _, asm, bot, model := setupContextEnv(t, nil)
	model.SupportsVision = true
	blobStore := attachment.NewMemoryAttachmentStorage()
	asm.SetAttachmentStorage(blobStore)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	seedImgTurn := func(turn int) AssembleOutput {
		msgID := fmt.Sprintf("u-img-%d", turn)
		attID := fmt.Sprintf("90000000-0000-4000-8000-0000000000%02d", turn)
		key := attachment.BuildStorageKey(now, attID)
		if err := blobStore.Put(ctx, key, bytes.NewReader(imgBytes), int64(len(imgBytes))); err != nil {
			t.Fatalf("blobStore.Put turn %d: %v", turn, err)
		}
		if _, err := st.CreateAttachment(ctx, store.Attachment{
			ID:                 attID,
			UserID:             "user-1",
			BotID:              bot.ID,
			MessageID:          &msgID,
			Kind:               protocol.AttachmentKindImage,
			Filename:           fmt.Sprintf("shot-%d.png", turn),
			MIMEType:           "image/png",
			SizeBytes:          int64(len(imgBytes)),
			SHA256:             fmt.Sprintf("sha-img-%d", turn),
			StorageKey:         key,
			SummaryPlaceholder: fmt.Sprintf("[曾发送图片：shot-%d.png]", turn),
			Status:             protocol.AttachmentStatusAttached,
		}); err != nil {
			t.Fatalf("CreateAttachment turn %d: %v", turn, err)
		}
		u := store.Message{
			ID:      msgID,
			UserID:  "user-1",
			BotID:   bot.ID,
			Seq:     int64(turn*2 - 1),
			Role:    protocol.MessageRoleUser,
			Content: fmt.Sprintf("look at shot %d", turn),
			Status:  protocol.MessageStatusCompleted,
		}
		out, err := asm.Assemble(ctx, AssembleInput{
			UserID:      "user-1",
			Bot:         bot,
			Model:       model,
			UserMessage: u,
			Timezone:    "UTC",
			Now:         now.Add(time.Duration(turn) * time.Minute),
		})
		if err != nil {
			t.Fatalf("Assemble turn %d: %v", turn, err)
		}
		segID := out.SegmentID
		u.TopicSegmentID = &segID
		_, _ = st.CreateMessage(ctx, u)
		_, _ = st.CreateMessage(ctx, store.Message{
			ID:             fmt.Sprintf("a-img-%d", turn),
			UserID:         "user-1",
			BotID:          bot.ID,
			Seq:            int64(turn * 2),
			Role:           protocol.MessageRoleAssistant,
			Content:        fmt.Sprintf("saw shot %d", turn),
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &segID,
		})
		return out
	}

	for turn := 1; turn <= 7; turn++ {
		o := seedImgTurn(turn)
		if o.ReanchorReason != "" {
			t.Fatalf("turn %d (<8 images) expected empty ReanchorReason, got %q", turn, o.ReanchorReason)
		}
	}
	out8 := seedImgTurn(8)
	if out8.ReanchorReason != "batch_image_offload" {
		t.Fatalf("turn 8 expected ReanchorReason=batch_image_offload, got %q", out8.ReanchorReason)
	}
	out9 := seedImgTurn(9)
	if out9.ReanchorReason != "" {
		t.Fatalf("turn 9 (still offload=4) expected empty ReanchorReason for prefix stability, got %q", out9.ReanchorReason)
	}
}

func TestV27_ApprovalUpdates_IdempotencyAndZeroRetroMutation(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	u1 := store.Message{ID: "u-app-1", UserID: "user-1", BotID: bot.ID, Seq: 1, Role: protocol.MessageRoleUser, Content: "Send email", Status: protocol.MessageStatusCompleted}
	out1, err := asm.Assemble(ctx, AssembleInput{UserID: "user-1", Bot: bot, Model: model, UserMessage: u1, Timezone: "UTC", Now: now})
	if err != nil {
		t.Fatalf("Assemble 1: %v", err)
	}
	segID := out1.SegmentID
	u1.TopicSegmentID = &segID
	_, _ = st.CreateMessage(ctx, u1)
	a1 := store.Message{ID: "a-app-1", UserID: "user-1", BotID: bot.ID, Seq: 2, Role: protocol.MessageRoleAssistant, Content: "Waiting for approval.", Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID}
	_, _ = st.CreateMessage(ctx, a1)

	decided := now.Add(time.Minute)
	_, err = st.CreateToolApproval(ctx, store.ToolApproval{
		ID:            "appr1234-5678-4000-8000-000000000001",
		UserID:        "user-1",
		BotID:         bot.ID,
		MessageID:     a1.ID,
		ToolCallID:    "tc-mail",
		ToolName:      "gmail_send",
		HumanTitle:    "发送邮件",
		Status:        protocol.ToolApprovalSucceeded,
		ResultSummary: "sent to boss@example.com",
		DecidedAt:     &decided,
		ExpiresAt:     now.Add(15 * time.Minute),
		CreatedAt:     now,
		UpdatedAt:     decided,
	})
	if err != nil {
		t.Fatalf("CreateToolApproval: %v", err)
	}

	// Turn 2: <approval_updates> injected into u2; a1 stays untouched!
	u2 := store.Message{ID: "u-app-2", UserID: "user-1", BotID: bot.ID, Seq: 3, Role: protocol.MessageRoleUser, Content: "Did it send?", Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID}
	out2, err := asm.Assemble(ctx, AssembleInput{UserID: "user-1", Bot: bot, Model: model, UserMessage: u2, Timezone: "UTC", Now: now.Add(2 * time.Minute)})
	if err != nil {
		t.Fatalf("Assemble 2: %v", err)
	}
	if out2.Messages[1].Content != "Waiting for approval." {
		t.Fatalf("historical assistant message a1 must NOT be retro-mutated, got %q", out2.Messages[1].Content)
	}
	wireU2 := out2.Messages[2].CombinedText()
	if !strings.Contains(wireU2, "<approval_updates>") || !strings.Contains(wireU2, "[approval:appr1234]") || !strings.Contains(wireU2, "boss@example.com") {
		t.Fatalf("expected <approval_updates> in u2, got:\n%s", wireU2)
	}

	// Persist u2 & a2, then Turn 3 MUST NOT re-emit the already-delivered approval update!
	_, _ = st.CreateMessage(ctx, u2)
	_, _ = st.CreateMessage(ctx, store.Message{ID: "a-app-2", UserID: "user-1", BotID: bot.ID, Seq: 4, Role: protocol.MessageRoleAssistant, Content: "Yes, it succeeded.", Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID})
	u3 := store.Message{ID: "u-app-3", UserID: "user-1", BotID: bot.ID, Seq: 5, Role: protocol.MessageRoleUser, Content: "Great, next task", Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID}
	out3, err := asm.Assemble(ctx, AssembleInput{UserID: "user-1", Bot: bot, Model: model, UserMessage: u3, Timezone: "UTC", Now: now.Add(3 * time.Minute)})
	if err != nil {
		t.Fatalf("Assemble 3: %v", err)
	}
	wireU3 := out3.Messages[len(out3.Messages)-1].CombinedText()
	if strings.Contains(wireU3, "<approval_updates>") {
		t.Fatalf("expected idempotent <approval_updates> NOT re-emitted on u3, got:\n%s", wireU3)
	}
}

func TestV27_CheckpointCompaction_BudgetsCalibrationStateMachineAndSyncExecution(t *testing.T) {
	// 1. Default 128K ceiling caps 200K context window.
	b200 := ComputeCompactionBudgets(200_000, 8192, DefaultCompactionCeiling)
	if b200.EffectiveWindow != 128_000 || b200.TriggerTokens != 102_400 || b200.TargetTokens != 70_400 || b200.KeptBudgetTokens != 56_320 {
		t.Fatalf("unexpected 200K capped budgets: %+v", b200)
	}

	// 2. Wire-to-estimate calibration ratio [1.0, 3.0] with 8000 sample guard.
	if r := ComputeWireToEstimateRatio(20_000, 5_000); r != 1.0 {
		t.Fatalf("expected 1.0 when estimate sample < 8000, got %v", r)
	}
	if r := ComputeWireToEstimateRatio(20_000, 10_000); r != 2.0 {
		t.Fatalf("expected 2.0 ratio, got %v", r)
	}
	if r := ComputeWireToEstimateRatio(90_000, 10_000); r != 3.0 {
		t.Fatalf("expected ratio clamped to 3.0, got %v", r)
	}

	// 3. PM-212 state machine transitions: normal -> verify -> suspended -> normal.
	s1 := NextCompactionState(store.CompactionStateNormal, 0, 100_000, true)
	if s1 != store.CompactionStateVerify {
		t.Fatalf("normal + compacted -> expected verify, got %q", s1)
	}
	s2 := NextCompactionState(s1, 105_000, 100_000, false)
	if s2 != store.CompactionStateSuspended {
		t.Fatalf("verify + measured>=trigger -> expected suspended, got %q", s2)
	}
	s3 := NextCompactionState(s2, 95_000, 100_000, false)
	if s3 != store.CompactionStateSuspended {
		t.Fatalf("suspended + measured>=0.9*trigger -> expected stay suspended, got %q", s3)
	}
	s4 := NextCompactionState(s2, 85_000, 100_000, false)
	if s4 != store.CompactionStateNormal {
		t.Fatalf("suspended + measured<0.9*trigger -> expected normal, got %q", s4)
	}

	// 4. End-to-end synchronous Checkpoint Compaction with FakeProvider, OnStatus, billing, and hot-memory re-injection.
	st := store.NewMemoryStore()
	usageSvc := usage.NewService(st)
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"- 目标：构建 Fairy V2.7 上下文引擎\n- 决策：采用 128K ceiling Checkpoint Compaction"},
		Usage:  llm.TokenUsage{InputTokens: 900, OutputTokens: 120},
	})
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderAnthropic, fp)
	memSvc := memory.NewService(st, nil, router)
	asm := NewAssembler(st, memSvc, router)
	asm.SetUsageService(usageSvc)

	ctx := stdctx.Background()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	bot, _ := st.CreateBot(ctx, store.Bot{ID: "bot-cmp", UserID: "u-cmp", Name: "Fairy"})
	_, _ = memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID:  "u-cmp",
		Scope:   protocol.MemoryScopeGlobal,
		Content: "Owner prefers concise Chinese summaries",
		Source:  protocol.MemorySourceManual,
		Actor:   protocol.MemoryActorUser,
	})
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "seg-cmp",
		UserID:   "u-cmp",
		BotID:    bot.ID,
		StartSeq: 1,
		EndSeq:   10,
		Status:   store.TopicSegmentOpen,
	})
	for i := 1; i <= 10; i++ {
		role := protocol.MessageRoleUser
		if i%2 == 0 {
			role = protocol.MessageRoleAssistant
		}
		_, _ = st.CreateMessage(ctx, store.Message{
			ID:             fmt.Sprintf("m-cmp-%d", i),
			UserID:         "u-cmp",
			BotID:          bot.ID,
			Seq:            int64(i),
			Role:           role,
			Content:        fmt.Sprintf("turn %d details: %s", i, strings.Repeat("architecture context payload ", 45)),
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &seg.ID,
			CreatedAt:      now.Add(time.Duration(i) * time.Minute),
		})
	}

	var statusMsgs []string
	smallModel := store.Model{
		ID:              "m-cmp-1",
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		DisplayName:     "Claude Sonnet 4",
		ContextWindow:   4000,
		MaxOutputTokens: 512,
	}
	out, err := asm.Assemble(ctx, AssembleInput{
		UserID: "u-cmp",
		Bot:    bot,
		Model:  smallModel,
		UserMessage: store.Message{
			ID:      "m-cmp-11",
			UserID:  "u-cmp",
			BotID:   bot.ID,
			Seq:     11,
			Role:    protocol.MessageRoleUser,
			Content: "Continue with the next milestone",
		},
		OnStatus: func(s string) { statusMsgs = append(statusMsgs, s) },
		Timezone: "UTC",
		Now:      now.Add(20 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble compaction: %v", err)
	}
	if !out.CompactionTriggered || out.CompactionState != store.CompactionStateVerify || out.ReanchorReason != "checkpoint_compaction" {
		t.Fatalf("unexpected compaction output flags: triggered=%v state=%q reason=%q", out.CompactionTriggered, out.CompactionState, out.ReanchorReason)
	}
	if out.NextCompactedThroughSeq <= 0 {
		t.Fatalf("expected positive NextCompactedThroughSeq, got %d", out.NextCompactedThroughSeq)
	}
	if len(statusMsgs) != 1 || statusMsgs[0] != CompactionProgressStatus {
		t.Fatalf("expected OnStatus(%q), got %v", CompactionProgressStatus, statusMsgs)
	}
	if len(out.Messages) < 3 || !strings.Contains(out.Messages[0].Content, "<context_summary>") || out.Messages[1].Content != ContextSummaryAckText {
		t.Fatalf("expected <context_summary> + ack pair at messages[0..1], got %+v", out.Messages[:min(2, len(out.Messages))])
	}
	// Verify hot memory re-injected after compaction.
	lastMsg := out.Messages[len(out.Messages)-1].CombinedText()
	if !strings.Contains(lastMsg, "<hot_memories>") || !strings.Contains(lastMsg, "Owner prefers concise Chinese summaries") {
		t.Fatalf("expected post-compaction <hot_memories> re-injection, got:\n%s", lastMsg)
	}
	// Verify CallTypeContextCompact billed into usage_ledger.
	entries, _ := st.ListUsageEntries(ctx, store.UsageQueryFilter{})
	billedCompact := false
	for _, e := range entries {
		if e.CallType == protocol.CallTypeContextCompact && e.InputTokens == 900 && e.OutputTokens == 120 {
			billedCompact = true
		}
	}
	if !billedCompact {
		t.Fatalf("expected CallTypeContextCompact billed into usage_ledger, got %+v", entries)
	}

	// Verify compaction ceiling setting override works.
	rawCeiling, _ := json.Marshal(64_000)
	_, _ = st.SetSetting(ctx, "compaction_ceiling", rawCeiling)
	if got := asm.resolveCompactionCeiling(ctx); got != 64_000 {
		t.Fatalf("expected overridden compaction ceiling 64000, got %d", got)
	}
}

func TestV27_WatermarkMultiMark_ResolveAndReplayAfterCompaction(t *testing.T) {
	bigOut1 := strings.Repeat("tool_one_payload_line\n", 60)
	bigOut2 := strings.Repeat("tool_two_payload_line\n", 60)
	bigOut3 := strings.Repeat("tool_three_payload_line\n", 60)

	msgs := []llm.ChatMessage{
		{Role: llm.RoleUser, Content: "inspect"},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "call-1", Name: "file_read", Content: bigOut1}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "call-2", Name: "file_read", Content: bigOut2}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "call-3", Name: "file_read", Content: bigOut3}},
	}

	// 1. Newest mark matches call-2 -> folds call-1 and call-2, preserves call-3.
	marks := []store.ToolClearMark{
		{ToolCallID: "call-1", ToolSeq: 1, ClearedAt: time.Now().UTC()},
		{ToolCallID: "call-2", ToolSeq: 2, ClearedAt: time.Now().UTC()},
	}
	if idx := ResolveActiveToolClearCutoff(marks, msgs); idx != 2 {
		t.Fatalf("expected active cutoff idx=2 (call-2), got %d", idx)
	}
	replayed, folded := ReplayToolClearMarks(msgs, marks, map[string]string{"call-1": "ovf_111111111111"})
	if folded != 2 {
		t.Fatalf("expected 2 folded outputs, got %d", folded)
	}
	if !strings.Contains(replayed[1].ToolResult.Content, "[旧工具输出已折叠：file_read") || !strings.Contains(replayed[1].ToolResult.Content, "ref_id=ovf_111111111111") {
		t.Fatalf("unexpected folded call-1 content: %q", replayed[1].ToolResult.Content)
	}
	if !strings.Contains(replayed[2].ToolResult.Content, "[旧工具输出已折叠：file_read") || !strings.Contains(replayed[2].ToolResult.Content, store.ComputeOverflowRefID(bigOut2)) {
		t.Fatalf("unexpected folded call-2 content: %q", replayed[2].ToolResult.Content)
	}
	if replayed[3].ToolResult.Content != bigOut3 {
		t.Fatalf("expected call-3 after cutoff preserved verbatim")
	}

	// 2. If newest mark (call-missing) isn't in msgs, falls back cleanly to surviving mark (call-1).
	fallbackMarks := []store.ToolClearMark{
		{ToolCallID: "call-1", ToolSeq: 1, ClearedAt: time.Now().UTC()},
		{ToolCallID: "call-missing", ToolSeq: 5, ClearedAt: time.Now().UTC()},
	}
	if idx := ResolveActiveToolClearCutoff(fallbackMarks, msgs); idx != 1 {
		t.Fatalf("expected fallback cutoff idx=1 (call-1), got %d", idx)
	}
}
