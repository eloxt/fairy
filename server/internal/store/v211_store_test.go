package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV211AdminSystemPromptConfigLifecycleAndConflict(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	// Before any save, returns (nil, nil) so callers fall back to built-in default template.
	cfg, err := st.GetAdminSystemPromptConfig(ctx)
	if err != nil {
		t.Fatalf("GetAdminSystemPromptConfig initial: %v", err)
	}
	if cfg != nil {
		t.Fatalf("expected nil initial config, got %+v", cfg)
	}

	// ExpectedVersion mismatch against initial version 0 must return ErrConflict.
	badVer := int64(2)
	if _, err := st.SaveAdminSystemPromptConfig(ctx, AdminSystemPromptUpdate{
		Template:        "custom v1",
		ExpectedVersion: &badVer,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on initial version mismatch, got %v", err)
	}

	// First save with ExpectedVersion=0, ApplyImmediately=false.
	v0 := int64(0)
	t1 := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	saved1, err := st.SaveAdminSystemPromptConfig(ctx, AdminSystemPromptUpdate{
		Template:         "custom v1 {{bot_name}}",
		IsDefault:        false,
		ApplyImmediately: false,
		ExpectedVersion:  &v0,
		UpdatedBy:        "admin-1",
		UpdatedByName:    "Alice",
		SHA256Prefix:     "1111111111111111",
		Now:              t1,
	})
	if err != nil {
		t.Fatalf("SaveAdminSystemPromptConfig v1: %v", err)
	}
	if saved1.Version != 1 || saved1.ForceEffectiveVersion != 0 || saved1.IsDefault {
		t.Fatalf("unexpected v1 config: %+v", saved1)
	}
	if saved1.UpdatedBy != "admin-1" || saved1.UpdatedByName != "Alice" || saved1.SHA256Prefix != "1111111111111111" {
		t.Fatalf("unexpected v1 metadata: %+v", saved1)
	}
	if saved1.UpdatedAt == nil || !saved1.UpdatedAt.Equal(t1) {
		t.Fatalf("unexpected v1 updated_at: %v", saved1.UpdatedAt)
	}

	// Stale ExpectedVersion=0 now returns ErrConflict.
	if _, err := st.SaveAdminSystemPromptConfig(ctx, AdminSystemPromptUpdate{
		Template:        "stale write",
		ExpectedVersion: &v0,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stale ExpectedVersion=0, got %v", err)
	}

	// Second save with ApplyImmediately=true bumps both Version and ForceEffectiveVersion to 2.
	v1 := int64(1)
	saved2, err := st.SaveAdminSystemPromptConfig(ctx, AdminSystemPromptUpdate{
		Template:         "custom v2 {{bot_name}}",
		IsDefault:        false,
		ApplyImmediately: true,
		ExpectedVersion:  &v1,
		UpdatedBy:        "admin-2",
		UpdatedByName:    "Bob",
		SHA256Prefix:     "2222222222222222",
	})
	if err != nil {
		t.Fatalf("SaveAdminSystemPromptConfig v2: %v", err)
	}
	if saved2.Version != 2 || saved2.ForceEffectiveVersion != 2 {
		t.Fatalf("expected version=2 force=2, got %+v", saved2)
	}

	// Third save (reset to default) with ApplyImmediately=false preserves ForceEffectiveVersion=2 and sets IsDefault=true.
	saved3, err := st.SaveAdminSystemPromptConfig(ctx, AdminSystemPromptUpdate{
		Template:         "default template",
		IsDefault:        true,
		ApplyImmediately: false,
		UpdatedBy:        "admin-2",
		UpdatedByName:    "Bob",
		SHA256Prefix:     "3333333333333333",
	})
	if err != nil {
		t.Fatalf("SaveAdminSystemPromptConfig v3: %v", err)
	}
	if saved3.Version != 3 || saved3.ForceEffectiveVersion != 2 || !saved3.IsDefault {
		t.Fatalf("expected version=3 force=2 is_default=true, got %+v", saved3)
	}

	got, err := st.GetAdminSystemPromptConfig(ctx)
	if err != nil {
		t.Fatalf("GetAdminSystemPromptConfig after saves: %v", err)
	}
	if got == nil || got.Version != 3 || got.ForceEffectiveVersion != 2 || got.Template != "default template" {
		t.Fatalf("unexpected fetched config: %+v", got)
	}
}

func TestV211AssistantBubblesCarrierSupersedeAndList(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	userID := uuid.NewString()
	otherUserID := uuid.NewString()
	bot, err := st.CreateBot(ctx, Bot{
		UserID: userID,
		Name:   "Fairy",
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	otherBot, err := st.CreateBot(ctx, Bot{
		UserID: otherUserID,
		Name:   "OtherFairy",
	})
	if err != nil {
		t.Fatalf("CreateBot other: %v", err)
	}

	seg, err := st.CreateTopicSegment(ctx, TopicSegment{
		BotID:    bot.ID,
		UserID:   userID,
		StartSeq: 1,
		EndSeq:   1,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	// Create user message for turn 1.
	userMsg, err := st.CreateMessage(ctx, Message{
		BotID:          bot.ID,
		UserID:         userID,
		Role:           protocol.MessageRoleUser,
		Content:        "帮我查下天气",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
	})
	if err != nil {
		t.Fatalf("CreateMessage user: %v", err)
	}

	runID := uuid.NewString()

	// Cross-user CreateAssistantBubbleMessage must fail with ErrNotFound.
	if _, err := st.CreateAssistantBubbleMessage(ctx, CreateBubbleParams{
		UserID:              otherUserID,
		BotID:               bot.ID,
		RunID:               runID,
		ParentUserMessageID: userMsg.ID,
		Content:             "unauthorized",
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user bot, got %v", err)
	}

	// Bubble 0: first natural bubble updates preview and emits sync event.
	b0, err := st.CreateAssistantBubbleMessage(ctx, CreateBubbleParams{
		UserID:              userID,
		BotID:               bot.ID,
		RunID:               runID,
		ParentUserMessageID: userMsg.ID,
		TopicSegmentID:      &seg.ID,
		BubbleIndex:         0,
		IsCarrier:           false,
		Content:             "我帮你查一下今天的天气",
		SentTimezone:        "Asia/Shanghai",
		TokenCount:          12,
	})
	if err != nil {
		t.Fatalf("CreateAssistantBubbleMessage b0: %v", err)
	}
	if b0.Seq != 2 || b0.Role != protocol.MessageRoleAssistant || b0.Status != protocol.MessageStatusCompleted {
		t.Fatalf("unexpected b0 metadata: %+v", b0)
	}
	if b0.RunID == nil || *b0.RunID != runID || b0.BubbleIndex != 0 || b0.IsCarrier {
		t.Fatalf("unexpected b0 v211 fields: %+v", b0)
	}
	if dto := b0.ToDTO(); dto.RunID == nil || *dto.RunID != runID || dto.BubbleIndex != 0 || dto.IsCarrier {
		t.Fatalf("unexpected b0 DTO: %+v", dto)
	}

	gotBot, err := st.GetBotByID(ctx, userID, bot.ID)
	if err != nil {
		t.Fatalf("GetBotByID: %v", err)
	}
	if gotBot.LastMessageSeq != 2 || gotBot.LastMessagePreview != "我帮你查一下今天的天气" {
		t.Fatalf("unexpected bot last_message after b0: seq=%d preview=%q", gotBot.LastMessageSeq, gotBot.LastMessagePreview)
	}

	// Lazy carrier with empty content should advance seq without wiping bot preview.
	carrier, err := st.CreateAssistantBubbleMessage(ctx, CreateBubbleParams{
		UserID:              userID,
		BotID:               bot.ID,
		RunID:               runID,
		ParentUserMessageID: userMsg.ID,
		TopicSegmentID:      &seg.ID,
		BubbleIndex:         1,
		IsCarrier:           true,
		Content:             "",
		Status:              protocol.MessageStatusAwaitingApproval,
	})
	if err != nil {
		t.Fatalf("CreateAssistantBubbleMessage carrier: %v", err)
	}
	if !carrier.IsCarrier || carrier.Seq != 3 || carrier.Status != protocol.MessageStatusAwaitingApproval {
		t.Fatalf("unexpected carrier: %+v", carrier)
	}
	gotBot, _ = st.GetBotByID(ctx, userID, bot.ID)
	if gotBot.LastMessageSeq != 3 || gotBot.LastMessagePreview != "我帮你查一下今天的天气" {
		t.Fatalf("carrier must not overwrite bot preview: seq=%d preview=%q", gotBot.LastMessageSeq, gotBot.LastMessagePreview)
	}

	// Bubble 2: follow-up bubble updates preview and seq.
	b2, err := st.CreateAssistantBubbleMessage(ctx, CreateBubbleParams{
		UserID:              userID,
		BotID:               bot.ID,
		RunID:               runID,
		ParentUserMessageID: userMsg.ID,
		TopicSegmentID:      &seg.ID,
		BubbleIndex:         2,
		Content:             "北京今天晴，12°C。",
		Preview:             "北京今天晴，12°C。",
	})
	if err != nil {
		t.Fatalf("CreateAssistantBubbleMessage b2: %v", err)
	}
	if b2.Seq != 4 || b2.BubbleIndex != 2 {
		t.Fatalf("unexpected b2: %+v", b2)
	}
	gotBot, _ = st.GetBotByID(ctx, userID, bot.ID)
	if gotBot.LastMessageSeq != 4 || gotBot.LastMessagePreview != "北京今天晴，12°C。" {
		t.Fatalf("unexpected bot after b2: seq=%d preview=%q", gotBot.LastMessageSeq, gotBot.LastMessagePreview)
	}

	// Unrelated bot bubble must remain untouched on supersede.
	otherUserMsg, _ := st.CreateMessage(ctx, Message{
		BotID:   otherBot.ID,
		UserID:  otherUserID,
		Role:    protocol.MessageRoleUser,
		Content: "hi",
		Status:  protocol.MessageStatusCompleted,
	})
	otherBubble, err := st.CreateAssistantBubbleMessage(ctx, CreateBubbleParams{
		UserID:              otherUserID,
		BotID:               otherBot.ID,
		RunID:               uuid.NewString(),
		ParentUserMessageID: otherUserMsg.ID,
		Content:             "hello",
	})
	if err != nil {
		t.Fatalf("otherBubble: %v", err)
	}

	// ListTurnAssistantMessages returns all 3 assistant rows ordered by seq ASC.
	turnMsgs, err := st.ListTurnAssistantMessages(ctx, userID, bot.ID, userMsg.ID)
	if err != nil {
		t.Fatalf("ListTurnAssistantMessages: %v", err)
	}
	if len(turnMsgs) != 3 {
		t.Fatalf("expected 3 turn assistant messages, got %d", len(turnMsgs))
	}
	if turnMsgs[0].ID != b0.ID || turnMsgs[1].ID != carrier.ID || turnMsgs[2].ID != b2.ID {
		t.Fatalf("unexpected turn ordering: %v %v %v", turnMsgs[0].ID, turnMsgs[1].ID, turnMsgs[2].ID)
	}

	// SupersedeTurnAssistantMessages marks all 3 superseded and emits 3 sync events.
	beforeSyncSeq, _ := st.GetLatestSyncSeq(ctx, userID)
	supersededIDs, err := st.SupersedeTurnAssistantMessages(ctx, userID, bot.ID, userMsg.ID)
	if err != nil {
		t.Fatalf("SupersedeTurnAssistantMessages: %v", err)
	}
	if len(supersededIDs) != 3 || supersededIDs[0] != b0.ID || supersededIDs[1] != carrier.ID || supersededIDs[2] != b2.ID {
		t.Fatalf("unexpected supersededIDs: %v", supersededIDs)
	}

	// Re-running supersede is idempotent and returns empty.
	again, err := st.SupersedeTurnAssistantMessages(ctx, userID, bot.ID, userMsg.ID)
	if err != nil {
		t.Fatalf("SupersedeTurnAssistantMessages idempotent: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("expected 0 on second supersede, got %v", again)
	}

	// Verify sync events were emitted with status=superseded.
	evts, _, err := st.ListSyncEvents(ctx, userID, beforeSyncSeq, 20)
	if err != nil {
		t.Fatalf("ListSyncEvents: %v", err)
	}
	if len(evts) != 3 {
		t.Fatalf("expected 3 supersede sync events, got %d", len(evts))
	}
	for i, evt := range evts {
		if evt.EntityType != protocol.SyncEntityMessage || evt.Op != protocol.SyncOpUpsert || evt.EntityID != supersededIDs[i] {
			t.Fatalf("unexpected sync event[%d]: %+v", i, evt)
		}
		var dto protocol.MessageDTO
		if err := json.Unmarshal(evt.Payload, &dto); err != nil {
			t.Fatalf("unmarshal sync payload[%d]: %v", i, err)
		}
		if dto.Status != protocol.MessageStatusSuperseded {
			t.Fatalf("expected superseded status in sync payload[%d], got %s", i, dto.Status)
		}
	}

	// Superseded bubbles must no longer match SearchMessages.
	hits, err := st.SearchMessages(ctx, userID, &bot.ID, "北京", 10)
	if err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("expected 0 search hits after supersede, got %d", len(hits))
	}

	// Other tenant's bubble was unaffected.
	checkOther, err := st.GetMessageByID(ctx, otherUserID, otherBot.ID, otherBubble.ID)
	if err != nil || checkOther.Status != protocol.MessageStatusCompleted {
		t.Fatalf("other tenant bubble affected: %+v err=%v", checkOther, err)
	}
}

func TestV211UpdateTopicSegmentSystemPromptAndPreservation(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	userID := uuid.NewString()
	bot, err := st.CreateBot(ctx, Bot{UserID: userID, Name: "Fairy"})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	seg, err := st.CreateTopicSegment(ctx, TopicSegment{
		BotID:    bot.ID,
		UserID:   userID,
		StartSeq: 1,
		EndSeq:   1,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	if err := st.UpdateTopicSegmentSystemPrompt(ctx, userID, "missing-seg", 1, "snap", "hash"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing segment, got %v", err)
	}
	otherUserID := uuid.NewString()
	if err := st.UpdateTopicSegmentSystemPrompt(ctx, otherUserID, seg.ID, 9, "hijacked", "deadbeef"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user segment update, got %v", err)
	}

	if err := st.UpdateTopicSegmentSystemPrompt(ctx, userID, seg.ID, 4, "pinned template v4", "abcdef0123456789"); err != nil {
		t.Fatalf("UpdateTopicSegmentSystemPrompt: %v", err)
	}

	loaded, err := st.GetTopicSegmentByID(ctx, userID, seg.ID)
	if err != nil {
		t.Fatalf("GetTopicSegmentByID: %v", err)
	}
	if loaded.SystemPromptVersion != 4 || loaded.SystemPromptSnapshot != "pinned template v4" || loaded.SystemPromptHash != "abcdef0123456789" {
		t.Fatalf("unexpected pinned system prompt on segment: %+v", loaded)
	}

	// Stale UpdateTopicSegment with empty prompt fields must preserve the pinned snapshot.
	stale := seg
	stale.EndSeq = 10
	stale.Summary = "updated summary"
	updated, err := st.UpdateTopicSegment(ctx, stale)
	if err != nil {
		t.Fatalf("UpdateTopicSegment stale: %v", err)
	}
	if updated.SystemPromptVersion != 4 || updated.SystemPromptSnapshot != "pinned template v4" || updated.SystemPromptHash != "abcdef0123456789" {
		t.Fatalf("stale UpdateTopicSegment clobbered pinned system prompt: %+v", updated)
	}
}

func TestV211PostgresSQLInvariants(t *testing.T) {
	raw, err := os.ReadFile("postgres_v211.go")
	if err != nil {
		t.Fatalf("read postgres_v211.go: %v", err)
	}
	src := string(raw)

	required := []string{
		"pg_advisory_xact_lock(hashtextextended('system_settings:admin_system_prompt_config', 0))",
		"pg_advisory_xact_lock(hashtextextended('bot_msg:' || $1, 0))",
		"AdminSystemPromptSettingKey",
		"parent_user_message_id",
		"bubble_index",
		"is_carrier",
		"system_prompt_version",
		"system_prompt_snapshot",
		"system_prompt_hash",
		"status = 'superseded'",
		"search_tsv = NULL",
	}
	for _, needle := range required {
		if !strings.Contains(src, needle) {
			t.Errorf("postgres_v211.go missing expected SQL/contract fragment: %s", needle)
		}
	}

	// Ensure no logging of plaintext prompt templates.
	if strings.Contains(src, "slog.") || strings.Contains(src, "log.") || strings.Contains(src, "fmt.Print") {
		t.Errorf("postgres_v211.go must not log prompt template contents")
	}
}
