package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV216_HandleMemoryExtractNotStarvedBy30SystemEvents(t *testing.T) {
	ctx := context.Background()
	extractJSON := `[
		{
			"scope": "global",
			"action": "create",
			"content": "User prefers dark roast pour-over coffee every morning",
			"source_message_id": "msg-real-user",
			"source_quote": "I drink dark roast pour-over coffee every morning."
		}
	]`
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{extractJSON},
		Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 60},
	})
	w, st, memSvc, bot := setupWorkerTest(t, fp)

	// Insert 30 consecutive system_events (> Limit=24) after last_extracted_seq=0.
	for i := 1; i <= 30; i++ {
		if _, err := st.CreateMessage(ctx, store.Message{
			ID:      fmt.Sprintf("sys-evt-%d", i),
			BotID:   bot.ID,
			UserID:  bot.UserID,
			Role:    protocol.MessageRoleSystemEvent,
			Content: fmt.Sprintf("已更新提醒 %d", i),
			Status:  protocol.MessageStatusCompleted,
			SystemEvent: &protocol.SystemEventDTO{
				Type:       protocol.SystemEventScheduleChanged,
				Action:     protocol.ScheduleEventUpdated,
				ScheduleID: fmt.Sprintf("sc-%d", i),
				Title:      fmt.Sprintf("提醒 %d", i),
			},
		}); err != nil {
			t.Fatalf("create system_event %d: %v", i, err)
		}
	}

	// Follow with 1 real user + assistant turn at seq 31 & 32.
	realUser, err := st.CreateMessage(ctx, store.Message{
		ID:      "msg-real-user",
		BotID:   bot.ID,
		UserID:  bot.UserID,
		Role:    protocol.MessageRoleUser,
		Content: "I drink dark roast pour-over coffee every morning.",
		Status:  protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("create realUser: %v", err)
	}
	realAsst, err := st.CreateMessage(ctx, store.Message{
		ID:                  "msg-real-asst",
		BotID:               bot.ID,
		UserID:              bot.UserID,
		Role:                protocol.MessageRoleAssistant,
		ParentUserMessageID: &realUser.ID,
		Content:             "Noted, dark roast pour-over coffee!",
		Status:              protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("create realAsst: %v", err)
	}

	payload, _ := json.Marshal(map[string]string{"user_id": bot.UserID, "bot_id": bot.ID})
	now := time.Now().UTC()
	if _, err := st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindMemoryExtract,
		DedupeKey: "memory_extract:" + bot.UserID + ":" + bot.ID,
		Payload:   payload,
		RunAfter:  now,
	}); err != nil {
		t.Fatalf("EnqueueJob: %v", err)
	}
	processed, err := w.ProcessOne(ctx, now)
	if err != nil || !processed {
		t.Fatalf("ProcessOne: processed=%v err=%v", processed, err)
	}

	gList, err := memSvc.ListMemories(ctx, bot.UserID, protocol.MemoryScopeGlobal, nil, nil)
	if err != nil {
		t.Fatalf("ListMemories: %v", err)
	}
	if len(gList.Memories) != 1 || gList.Memories[0].Content != "User prefers dark roast pour-over coffee every morning" {
		t.Fatalf("P1-4: expected real turn extracted despite 30 preceding system_events, got mems=%+v", gList.Memories)
	}

	updatedBot, err := st.GetBotByID(ctx, bot.UserID, bot.ID)
	if err != nil {
		t.Fatalf("GetBotByID: %v", err)
	}
	if updatedBot.LastExtractedSeq != realAsst.Seq {
		t.Fatalf("P1-4: expected LastExtractedSeq=%d, got %d", realAsst.Seq, updatedBot.LastExtractedSeq)
	}
}
