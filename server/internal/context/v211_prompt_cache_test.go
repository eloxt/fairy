package context

import (
	"bytes"
	stdctx "context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV211_DefaultSavePreservesActiveSegmentCacheAndNewSegmentUsesLatest(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

	// Turn 1: creates initial topic segment and pins built-in default (version 0).
	u1, err := st.CreateMessage(ctx, store.Message{
		ID: "v211-u1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "你好", Status: protocol.MessageStatusCompleted,
		CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("create u1: %v", err)
	}
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u1, Timezone: "Asia/Shanghai", Now: now,
	})
	if err != nil {
		t.Fatalf("assemble turn 1: %v", err)
	}
	if out1.SystemDynamic != "" {
		t.Fatalf("SystemDynamic must always be empty, got %q", out1.SystemDynamic)
	}
	if out1.ReanchorReason != "" {
		t.Fatalf("initial segment should have empty ReanchorReason, got %q", out1.ReanchorReason)
	}
	if !strings.Contains(out1.SystemPrefix, "send_message") || !strings.Contains(out1.SystemPrefix, "<fairy_status>") {
		t.Fatalf("expected V2.11 default template in SystemPrefix:\n%s", out1.SystemPrefix)
	}

	seg1ID := out1.SegmentID
	u1.TopicSegmentID = &seg1ID
	_, _ = st.UpdateMessage(ctx, u1)
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "v211-a1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "你好！有什么我可以帮你的？",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &seg1ID, CreatedAt: now.Add(2 * time.Second),
	})

	// Admin saves v1 in default mode (ApplyImmediately=false => ForceEffectiveVersion stays 0).
	customV1 := "You are {{bot_name}} CUSTOM_V1_MARKER.\nDate: {{local_date}}\nUse send_message and <fairy_status> and <retrieved_context>.\n## Interaction & Workflow Preferences\n{{procedural_preferences}}"
	if _, err := st.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template:         customV1,
		IsDefault:        false,
		ApplyImmediately: false,
		UpdatedBy:        "admin-1",
		SHA256Prefix:     prompttmpl.SHA256Prefix(customV1),
		Now:              now.Add(10 * time.Second),
	}); err != nil {
		t.Fatalf("save v1: %v", err)
	}
	asm.AdminSystemPromptProvider().Invalidate()

	// Turn 2 in the SAME active segment MUST keep SystemPrefix byte-identical (KV cache 0 bust).
	u2, _ := st.CreateMessage(ctx, store.Message{
		ID: "v211-u2", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "继续聊聊", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &seg1ID, CreatedAt: now.Add(30 * time.Second),
	})
	out2, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u2, Timezone: "Asia/Shanghai", Now: now.Add(30 * time.Second),
	})
	if err != nil {
		t.Fatalf("assemble turn 2: %v", err)
	}
	if out2.SystemPrefix != out1.SystemPrefix {
		t.Fatalf("KV Cache busted on default admin save!\n---turn1---\n%s\n---turn2---\n%s", out1.SystemPrefix, out2.SystemPrefix)
	}
	if out2.ReanchorReason != "" {
		t.Fatalf("expected empty ReanchorReason on default save, got %q", out2.ReanchorReason)
	}
	if strings.Contains(out2.SystemPrefix, "CUSTOM_V1_MARKER") {
		t.Fatalf("active segment must NOT switch to v1 without force_effective_version")
	}

	// Close segment 1 -> Turn 3 opens a brand-new segment, which MUST pick up v1 automatically.
	if _, err := asm.CloseTopicSegment(ctx, "user-1", bot.ID, now.Add(time.Minute)); err != nil {
		t.Fatalf("CloseTopicSegment: %v", err)
	}
	u3, _ := st.CreateMessage(ctx, store.Message{
		ID: "v211-u3", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "新话题开始", Status: protocol.MessageStatusCompleted,
		CreatedAt: now.Add(2 * time.Minute),
	})
	out3, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u3, Timezone: "Asia/Shanghai", Now: now.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("assemble turn 3: %v", err)
	}
	if out3.SegmentID == seg1ID {
		t.Fatalf("expected new topic segment after CloseTopicSegment")
	}
	if !strings.Contains(out3.SystemPrefix, "CUSTOM_V1_MARKER") {
		t.Fatalf("new segment should use latest v1 template, got:\n%s", out3.SystemPrefix)
	}
	newSeg, err := st.GetTopicSegmentByID(ctx, "user-1", out3.SegmentID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if newSeg.SystemPromptVersion != 1 || newSeg.SystemPromptHash != prompttmpl.SHA256Prefix(customV1) {
		t.Fatalf("unexpected pinned metadata on new segment: ver=%d hash=%q", newSeg.SystemPromptVersion, newSeg.SystemPromptHash)
	}
}

func TestV211_ForceEffectiveReanchorsActiveSegmentWithPlannedReason(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)

	// Turn 1 pins v0 on active segment.
	u1, _ := st.CreateMessage(ctx, store.Message{
		ID: "f-u1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "第一轮", Status: protocol.MessageStatusCompleted, CreatedAt: now,
	})
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u1, Timezone: "Asia/Shanghai", Now: now,
	})
	if err != nil {
		t.Fatalf("assemble 1: %v", err)
	}
	segID := out1.SegmentID
	u1.TopicSegmentID = &segID
	_, _ = st.UpdateMessage(ctx, u1)
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "f-a1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "好的", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &segID, CreatedAt: now.Add(time.Second),
	})

	// Admin saves v1 WITH ApplyImmediately=true => ForceEffectiveVersion becomes 1.
	forcedTmpl := "You are {{bot_name}} FORCED_HOT_REANCHOR_V1.\nDate={{date}} TZ={{timezone}} Weekday={{weekday}}.\nUse send_message <fairy_status> <retrieved_context>\n## Interaction & Workflow Preferences\n{{procedural_preferences}}"
	if _, err := st.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template:         forcedTmpl,
		IsDefault:        false,
		ApplyImmediately: true,
		UpdatedBy:        "admin-1",
		SHA256Prefix:     prompttmpl.SHA256Prefix(forcedTmpl),
		Now:              now.Add(10 * time.Second),
	}); err != nil {
		t.Fatalf("save forced v1: %v", err)
	}
	asm.AdminSystemPromptProvider().Invalidate()

	// Turn 2 on SAME active segment MUST re-anchor immediately with planned reason "admin_system_prompt_forced".
	u2, _ := st.CreateMessage(ctx, store.Message{
		ID: "f-u2", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "第二轮", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &segID, CreatedAt: now.Add(20 * time.Second),
	})
	out2, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u2, Timezone: "Asia/Shanghai", Now: now.Add(20 * time.Second),
	})
	if err != nil {
		t.Fatalf("assemble 2: %v", err)
	}
	if out2.ReanchorReason != "admin_system_prompt_forced" {
		t.Fatalf("expected ReanchorReason=admin_system_prompt_forced, got %q", out2.ReanchorReason)
	}
	if !strings.Contains(out2.SystemPrefix, "FORCED_HOT_REANCHOR_V1") {
		t.Fatalf("expected forced template in SystemPrefix:\n%s", out2.SystemPrefix)
	}
	if !strings.Contains(out2.SystemPrefix, "Date=2026-12-29 TZ=Asia/Shanghai Weekday=Tuesday") {
		t.Fatalf("expected all date/tz/weekday placeholders rendered:\n%s", out2.SystemPrefix)
	}
	segAfter, err := st.GetTopicSegmentByID(ctx, "user-1", segID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if segAfter.SystemPromptVersion != 1 || segAfter.SystemPromptHash != prompttmpl.SHA256Prefix(forcedTmpl) {
		t.Fatalf("expected persisted segment version=1 hash=%q, got ver=%d hash=%q",
			prompttmpl.SHA256Prefix(forcedTmpl), segAfter.SystemPromptVersion, segAfter.SystemPromptHash)
	}

	// Turn 3 stays stable on v1 with empty ReanchorReason and byte-identical SystemPrefix.
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "f-a2", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "收到", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &segID, CreatedAt: now.Add(25 * time.Second),
	})
	u3, _ := st.CreateMessage(ctx, store.Message{
		ID: "f-u3", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "第三轮", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &segID, CreatedAt: now.Add(30 * time.Second),
	})
	out3, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u3, Timezone: "Asia/Shanghai", Now: now.Add(30 * time.Second),
	})
	if err != nil {
		t.Fatalf("assemble 3: %v", err)
	}
	if out3.ReanchorReason != "" {
		t.Fatalf("turn 3 expected empty ReanchorReason, got %q", out3.ReanchorReason)
	}
	if out3.SystemPrefix != out2.SystemPrefix {
		t.Fatalf("turn 3 SystemPrefix drifted after force-apply reanchor")
	}
}

func TestV211_LegacyEmptySnapshotPinsOnceWithInitialPinReason(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	// Pre-create a legacy pre-V2.11 open segment with empty SystemPromptSnapshot.
	legacySeg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:       "legacy-seg-1",
		BotID:    bot.ID,
		UserID:   "user-1",
		StartSeq: 1,
		EndSeq:   2,
		Status:   store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("create legacy seg: %v", err)
	}
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "leg-u1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "旧对话", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &legacySeg.ID, CreatedAt: now.Add(-5 * time.Minute),
	})
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "leg-a1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "旧回复", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &legacySeg.ID, CreatedAt: now.Add(-4 * time.Minute),
	})

	u2, _ := st.CreateMessage(ctx, store.Message{
		ID: "leg-u2", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "升级后第一轮", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &legacySeg.ID, CreatedAt: now,
	})
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u2, Timezone: "Asia/Shanghai", Now: now,
	})
	if err != nil {
		t.Fatalf("assemble legacy 1: %v", err)
	}
	if out1.ReanchorReason != "v211_initial_pin" {
		t.Fatalf("expected ReanchorReason=v211_initial_pin, got %q", out1.ReanchorReason)
	}

	pinned, err := st.GetTopicSegmentByID(ctx, "user-1", legacySeg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if strings.TrimSpace(pinned.SystemPromptSnapshot) == "" || pinned.SystemPromptHash == "" {
		t.Fatalf("expected legacy segment to be pinned with snapshot and hash, got %+v", pinned)
	}

	// Next turn on the same segment must have empty ReanchorReason and byte-identical prefix.
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "leg-a2", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "升级后回复", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &legacySeg.ID, CreatedAt: now.Add(time.Second),
	})
	u3, _ := st.CreateMessage(ctx, store.Message{
		ID: "leg-u3", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "升级后第二轮", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &legacySeg.ID, CreatedAt: now.Add(2 * time.Second),
	})
	out2, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u3, Timezone: "Asia/Shanghai", Now: now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatalf("assemble legacy 2: %v", err)
	}
	if out2.ReanchorReason != "" {
		t.Fatalf("expected empty ReanchorReason after initial pin, got %q", out2.ReanchorReason)
	}
	if out2.SystemPrefix != out1.SystemPrefix {
		t.Fatalf("expected byte-identical SystemPrefix after initial pin")
	}
}

func TestV211_NonFCFallback_EmptyProceduralFolding_AndLegacyBotIgnored(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	bot := store.Bot{
		ID:           "bot-x",
		Name:         "Luna",
		SystemPrompt: "LEGACY_BOT_SYSTEM_PROMPT_FORBIDDEN",
		Bio:          "LEGACY_BOT_BIO_FORBIDDEN",
	}

	// 1. SupportsTools=true, empty procedural -> heading folded, no NonFCDirectModeNotice, legacy fields ignored.
	fcPrefix := BuildSystemPrefixFromTemplate(prompttmpl.DefaultSystemPromptTemplate, bot, now, "Asia/Shanghai", "", true)
	if strings.Contains(fcPrefix, "LEGACY_BOT_SYSTEM_PROMPT_FORBIDDEN") || strings.Contains(fcPrefix, "LEGACY_BOT_BIO_FORBIDDEN") {
		t.Fatalf("legacy bot.SystemPrompt / bot.Bio must never appear in SystemPrefix")
	}
	if strings.Contains(fcPrefix, "## Interaction & Workflow Preferences") {
		t.Fatalf("empty procedural_preferences should fold empty heading:\n%s", fcPrefix)
	}
	if strings.Contains(fcPrefix, "\n\n\n") {
		t.Fatalf("empty procedural_preferences should collapse excess blank lines:\n%s", fcPrefix)
	}
	if strings.Contains(fcPrefix, "[非工具模型直出模式]") {
		t.Fatalf("FC model must not contain non-FC fallback notice")
	}
	if !strings.Contains(fcPrefix, "You are Luna,") || !strings.Contains(fcPrefix, "Name: Luna") {
		t.Fatalf("expected {{bot_name}} rendered as Luna:\n%s", fcPrefix)
	}

	// 2. SupportsTools=false -> appends static NonFCDirectModeNotice deterministically.
	nonFC1 := BuildSystemPrefixFromTemplate(prompttmpl.DefaultSystemPromptTemplate, bot, now, "Asia/Shanghai", "", false)
	nonFC2 := BuildSystemPrefixFromTemplate(prompttmpl.DefaultSystemPromptTemplate, bot, now, "Asia/Shanghai", "", false)
	if nonFC1 != nonFC2 {
		t.Fatalf("non-FC SystemPrefix must be byte-identical across calls")
	}
	if nonFC1 != fcPrefix+NonFCDirectModeNotice {
		t.Fatalf("non-FC SystemPrefix should append exact NonFCDirectModeNotice")
	}

	// 3. Non-empty procedural -> heading preserved and content rendered.
	withProc := BuildSystemPrefixFromTemplate(prompttmpl.DefaultSystemPromptTemplate, bot, now, "Asia/Shanghai", "- 结论先行", true)
	if !strings.Contains(withProc, "## Interaction & Workflow Preferences\n- 结论先行") {
		t.Fatalf("expected procedural preferences rendered under heading:\n%s", withProc)
	}

	// 4. Dirty/corrupted template never panics.
	dirty := BuildSystemPrefixFromTemplate("   \r\n  ", bot, now, "Asia/Shanghai", "", true)
	if !strings.Contains(dirty, "You are Luna,") {
		t.Fatalf("expected empty/dirty template to safely fall back to built-in default")
	}
	malformed := BuildSystemPrefixFromTemplate("Hello {{unclosed {{bot_name}}", bot, now, "Asia/Shanghai", "", true)
	if !strings.Contains(malformed, "Luna") {
		t.Fatalf("expected malformed template to render without panic, got %q", malformed)
	}
}

func TestV211_EmptyCarrierHistoryRowSkippedPM316(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)

	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                   "carrier-seg",
		BotID:                bot.ID,
		UserID:               "user-1",
		StartSeq:             1,
		EndSeq:               5,
		SystemPromptVersion:  0,
		SystemPromptSnapshot: prompttmpl.DefaultSystemPromptTemplate,
		SystemPromptHash:     prompttmpl.SHA256Prefix(prompttmpl.DefaultSystemPromptTemplate),
		Status:               store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("create seg: %v", err)
	}

	u1, _ := st.CreateMessage(ctx, store.Message{
		ID: "c-u1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "帮我删个文件", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID, CreatedAt: now,
	})
	// Empty lazy carrier with 0 tool steps (e.g. approval card canceled before any bubble was sent).
	if _, err := st.CreateAssistantBubbleMessage(ctx, store.CreateBubbleParams{
		ID:                  "c-carrier-empty",
		UserID:              "user-1",
		BotID:               bot.ID,
		ParentUserMessageID: u1.ID,
		TopicSegmentID:      &seg.ID,
		BubbleIndex:         0,
		IsCarrier:           true,
		Content:             "",
		Status:              protocol.MessageStatusCompleted,
		CreatedAt:           now.Add(time.Second),
	}); err != nil {
		t.Fatalf("create empty carrier: %v", err)
	}
	// Empty lazy carrier with an abandoned unpaired tool step (0 paired ToolResults).
	carrierUnpaired, err := st.CreateAssistantBubbleMessage(ctx, store.CreateBubbleParams{
		ID:                  "c-carrier-unpaired",
		UserID:              "user-1",
		BotID:               bot.ID,
		ParentUserMessageID: u1.ID,
		TopicSegmentID:      &seg.ID,
		BubbleIndex:         1,
		IsCarrier:           true,
		Content:             "   ",
		Status:              protocol.MessageStatusCompleted,
		CreatedAt:           now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatalf("create unpaired carrier: %v", err)
	}
	_ = st.SaveMessageToolSteps(ctx, "user-1", bot.ID, carrierUnpaired.ID, []store.MessageToolStep{
		{
			StepIndex: 1,
			ToolCalls: []store.PersistedToolCall{{ID: "unpaired-call", Name: "file_delete", Arguments: json.RawMessage(`{}`)}},
		},
	})
	// Real visible assistant bubble in the same turn.
	if _, err := st.CreateAssistantBubbleMessage(ctx, store.CreateBubbleParams{
		ID:                  "c-bubble-real",
		UserID:              "user-1",
		BotID:               bot.ID,
		ParentUserMessageID: u1.ID,
		TopicSegmentID:      &seg.ID,
		BubbleIndex:         2,
		IsCarrier:           false,
		Content:             "好的，操作已取消。",
		Status:              protocol.MessageStatusCompleted,
		CreatedAt:           now.Add(3 * time.Second),
	}); err != nil {
		t.Fatalf("create real bubble: %v", err)
	}

	u2, _ := st.CreateMessage(ctx, store.Message{
		ID: "c-u2", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "谢谢", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID, CreatedAt: now.Add(4 * time.Second),
	})

	out, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u2, Timezone: "Asia/Shanghai", Now: now.Add(4 * time.Second),
	})
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	// Expected: u1 -> c-bubble-real -> u2 (ZERO hollow assistant messages!)
	if len(out.Messages) != 3 {
		t.Fatalf("expected 3 messages (empty carriers skipped), got %d: %+v", len(out.Messages), out.Messages)
	}
	for i, m := range out.Messages {
		if m.Role == llm.RoleAssistant && strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0 {
			t.Fatalf("PM-316 violation: hollow assistant message at index %d: %+v", i, m)
		}
	}
	if out.Messages[1].Role != llm.RoleAssistant || out.Messages[1].Content != "好的，操作已取消。" {
		t.Fatalf("unexpected assistant message at index 1: %+v", out.Messages[1])
	}
}

func TestV211_GroupHistoryTurns_MultiBubbleAtomicCompaction(t *testing.T) {
	// 3 turns, each with 1 user message + 3 consecutive assistant bubbles (multi-bubble send_message turns).
	var history []store.Message
	rendered := make(map[string][]llm.ChatMessage)
	seq := int64(1)
	for turn := 1; turn <= 3; turn++ {
		uid := "u-" + string(rune('0'+turn))
		uMsg := store.Message{ID: uid, Seq: seq, Role: protocol.MessageRoleUser, Content: "question"}
		seq++
		history = append(history, uMsg)
		rendered[uid] = []llm.ChatMessage{{Role: llm.RoleUser, Content: strings.Repeat("q", 200)}}

		for b := 0; b < 3; b++ {
			aid := uid + "-a" + string(rune('0'+b))
			aMsg := store.Message{
				ID: aid, Seq: seq, Role: protocol.MessageRoleAssistant,
				BubbleIndex: b, Content: "bubble content",
			}
			seq++
			history = append(history, aMsg)
			rendered[aid] = []llm.ChatMessage{{Role: llm.RoleAssistant, Content: strings.Repeat("a", 300)}}
		}
	}

	turns := GroupHistoryTurns(history, rendered)
	if len(turns) != 3 {
		t.Fatalf("expected 3 atomic CompactionTurns, got %d", len(turns))
	}
	for i, trn := range turns {
		if len(trn.Messages) != 4 {
			t.Fatalf("turn %d expected 4 messages (1 user + 3 assistant bubbles), got %d", i, len(trn.Messages))
		}
		wantMin := int64(i*4 + 1)
		wantMax := int64(i*4 + 4)
		if trn.MinSeq != wantMin || trn.MaxSeq != wantMax {
			t.Fatalf("turn %d seq range = [%d, %d], want [%d, %d]", i, trn.MinSeq, trn.MaxSeq, wantMin, wantMax)
		}
	}

	// Force compaction with tight keptBudget so only the newest turn fits -> cutpoint MUST be turn 2's MaxSeq (8), never mid-bubble!
	dropped, kept, cutSeq := SelectCompactionSplit(turns, 1, 1)
	if len(dropped) != 2 || len(kept) != 1 {
		t.Fatalf("expected 2 dropped turns and 1 kept turn, got dropped=%d kept=%d", len(dropped), len(kept))
	}
	if cutSeq != 8 {
		t.Fatalf("expected cutpoint at turn boundary seq=8 (never mid-bubble), got %d", cutSeq)
	}
	if len(kept[0].Messages) != 4 || kept[0].MinSeq != 9 || kept[0].MaxSeq != 12 {
		t.Fatalf("kept turn must remain complete multi-bubble turn [9..12], got %+v", kept[0])
	}
}

func TestV211_CachedAdminSystemPromptProvider_TTLAndRealtimeBusInvalidation(t *testing.T) {
	ctx, cancel := stdctx.WithCancel(stdctx.Background())
	defer cancel()

	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	defer bus.Close()

	clockMu := sync.Mutex{}
	now := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	replicaA := NewCachedAdminSystemPromptProvider(st, 5*time.Second)
	replicaB := NewCachedAdminSystemPromptProvider(st, 5*time.Second)
	replicaA.SetNowFunc(nowFn)
	replicaB.SetNowFunc(nowFn)

	subA, err := replicaA.StartInvalidationSubscriber(ctx, bus)
	if err != nil {
		t.Fatalf("subA: %v", err)
	}
	defer subA.Close()
	subB, err := replicaB.StartInvalidationSubscriber(ctx, bus)
	if err != nil {
		t.Fatalf("subB: %v", err)
	}
	defer subB.Close()

	// Warm both replicas with default v0.
	cA0, err := replicaA.Get(ctx)
	if err != nil || !cA0.IsDefault || cA0.Version != 0 {
		t.Fatalf("replicaA initial = (%+v, %v)", cA0, err)
	}
	cB0, err := replicaB.Get(ctx)
	if err != nil || !cB0.IsDefault || cB0.Version != 0 {
		t.Fatalf("replicaB initial = (%+v, %v)", cB0, err)
	}

	// Update store directly without broadcasting -> still cached within 5s TTL.
	tmpl1 := "Replica v1 {{bot_name}} send_message <fairy_status> <retrieved_context> {{procedural_preferences}}"
	if _, err := st.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template: tmpl1, IsDefault: false, SHA256Prefix: prompttmpl.SHA256Prefix(tmpl1), Now: nowFn(),
	}); err != nil {
		t.Fatalf("save v1: %v", err)
	}
	advance(2 * time.Second)
	cAStale, _ := replicaA.Get(ctx)
	if cAStale.Version != 0 {
		t.Fatalf("expected cached v0 within 5s TTL, got v%d", cAStale.Version)
	}

	// Broadcast invalidation event -> both replicas immediately see v1 without waiting for TTL!
	if err := realtime.PublishAdminSystemPromptUpdated(ctx, bus, realtime.AdminSystemPromptUpdatedEvent{
		Version: 1, SHA256Prefix: prompttmpl.SHA256Prefix(tmpl1),
	}); err != nil {
		t.Fatalf("publish invalidation: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	for {
		a, _ := replicaA.Get(ctx)
		b, _ := replicaB.Get(ctx)
		if a.Version == 1 && b.Version == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("replicas did not invalidate in time: A=v%d B=v%d", a.Version, b.Version)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Test 5s fallback TTL refresh without bus event.
	tmpl2 := "Replica v2 {{bot_name}} send_message <fairy_status> <retrieved_context> {{procedural_preferences}}"
	if _, err := st.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template: tmpl2, IsDefault: false, SHA256Prefix: prompttmpl.SHA256Prefix(tmpl2), Now: nowFn(),
	}); err != nil {
		t.Fatalf("save v2: %v", err)
	}
	advance(6 * time.Second)
	cA2, err := replicaA.Get(ctx)
	if err != nil || cA2.Version != 2 {
		t.Fatalf("expected TTL fallback refresh to v2, got v%d err=%v", cA2.Version, err)
	}
}

func TestV211_AssemblerLogsContainZeroPromptPlaintext(t *testing.T) {
	var logBuf bytes.Buffer
	origLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(origLogger) })

	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)

	secretSentinel := "TOP_SECRET_SYSTEM_PROMPT_PLAINTEXT_DO_NOT_LOG_987654"
	customTmpl := "You are {{bot_name}}. " + secretSentinel + " send_message <fairy_status> <retrieved_context> {{procedural_preferences}}"
	if _, err := st.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template:         customTmpl,
		IsDefault:        false,
		ApplyImmediately: true,
		SHA256Prefix:     prompttmpl.SHA256Prefix(customTmpl),
		Now:              now,
	}); err != nil {
		t.Fatalf("save secret template: %v", err)
	}
	asm.AdminSystemPromptProvider().Invalidate()

	// Seed a legacy segment so UpdateTopicSegmentSystemPrompt + slog.Info fires.
	seg, _ := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID: "log-seg", BotID: bot.ID, UserID: "user-1", StartSeq: 1, EndSeq: 1, Status: store.TopicSegmentOpen,
	})
	u1, _ := st.CreateMessage(ctx, store.Message{
		ID: "log-u1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "hi", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID, CreatedAt: now,
	})
	if _, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u1, Timezone: "Asia/Shanghai", Now: now,
	}); err != nil {
		t.Fatalf("assemble: %v", err)
	}

	logged := logBuf.String()
	if strings.Contains(logged, secretSentinel) {
		t.Fatalf("PM-083 violation: assembler logs leaked system prompt plaintext:\n%s", logged)
	}
	if !strings.Contains(logged, "sha256_prefix") || !strings.Contains(logged, "v211_initial_pin") {
		t.Fatalf("expected metadata-only pin log with sha256_prefix & reanchor_reason, got:\n%s", logged)
	}
}

func TestV211_AssembleScheduledSetsReanchorReason(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)

	// 1. Legacy unpinned open segment -> AssembleScheduled pins it and returns ReanchorReason="v211_initial_pin".
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID: "sched-seg-1", BotID: bot.ID, UserID: "user-1", StartSeq: 1, EndSeq: 1, Status: store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}
	out1, err := asm.AssembleScheduled(ctx, AssembleScheduledInput{
		UserID: "user-1", Bot: bot, Model: model, Title: "晨报", Instruction: "检查状态",
		Timezone: "Asia/Shanghai", ScheduledFor: now, Now: now,
	})
	if err != nil {
		t.Fatalf("AssembleScheduled #1: %v", err)
	}
	if out1.ReanchorReason != "v211_initial_pin" {
		t.Fatalf("expected ReanchorReason=v211_initial_pin on legacy segment, got %q", out1.ReanchorReason)
	}

	// 2. Steady-state pinned segment -> ReanchorReason must be empty.
	out2, err := asm.AssembleScheduled(ctx, AssembleScheduledInput{
		UserID: "user-1", Bot: bot, Model: model, Title: "晨报", Instruction: "检查状态",
		Timezone: "Asia/Shanghai", ScheduledFor: now.Add(time.Hour), Now: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("AssembleScheduled #2: %v", err)
	}
	if out2.ReanchorReason != "" {
		t.Fatalf("expected empty ReanchorReason on already-pinned segment, got %q", out2.ReanchorReason)
	}

	// 3. Force-effective admin update -> AssembleScheduled re-anchors and returns ReanchorReason="admin_system_prompt_forced".
	forcedTmpl := "You are {{bot_name}} forced-v2. send_message <fairy_status> <retrieved_context> {{procedural_preferences}}"
	if _, err := st.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template:         forcedTmpl,
		IsDefault:        false,
		ApplyImmediately: true,
		SHA256Prefix:     prompttmpl.SHA256Prefix(forcedTmpl),
		Now:              now.Add(2 * time.Hour),
	}); err != nil {
		t.Fatalf("SaveAdminSystemPromptConfig: %v", err)
	}
	asm.AdminSystemPromptProvider().Invalidate()

	out3, err := asm.AssembleScheduled(ctx, AssembleScheduledInput{
		UserID: "user-1", Bot: bot, Model: model, Title: "晨报", Instruction: "检查状态",
		Timezone: "Asia/Shanghai", ScheduledFor: now.Add(2 * time.Hour), Now: now.Add(2 * time.Hour),
	})
	if err != nil {
		t.Fatalf("AssembleScheduled #3: %v", err)
	}
	if out3.ReanchorReason != "admin_system_prompt_forced" {
		t.Fatalf("expected ReanchorReason=admin_system_prompt_forced, got %q", out3.ReanchorReason)
	}
	if !strings.Contains(out3.SystemPrefix, "forced-v2") {
		t.Fatalf("expected forced prompt in scheduled SystemPrefix, got:\n%s", out3.SystemPrefix)
	}
	reloadedSeg, err := st.GetTopicSegmentByID(ctx, "user-1", seg.ID)
	if err != nil || reloadedSeg.SystemPromptVersion != 1 {
		t.Fatalf("expected segment pinned to v1, got %+v err=%v", reloadedSeg, err)
	}
}
