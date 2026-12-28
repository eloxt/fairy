package worker

import (
	"context"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV27_OverflowGC_PrunesCompactedToolStepsOlderThan90Days(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()

	u, err := st.CreateUser(ctx, store.User{
		Email:        "gc90@test.local",
		PasswordHash: "hash",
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

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
		ID:                  "seg-gc",
		UserID:              u.ID,
		BotID:               bot.ID,
		StartSeq:            1,
		EndSeq:              6,
		CompactedThroughSeq: 4,
		Status:              store.TopicSegmentOpen,
	})
	if err != nil {
		t.Fatalf("CreateTopicSegment: %v", err)
	}

	// 1. Compacted (seq 2 <= 4) AND older than 90 days (100d old) -> MUST be pruned.
	oldCompactedMsg, _ := st.CreateMessage(ctx, store.Message{
		ID:             "a-old-compacted",
		UserID:         u.ID,
		BotID:          bot.ID,
		Seq:            2,
		Role:           protocol.MessageRoleAssistant,
		Content:        "old compacted",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
		CreatedAt:      now.Add(-100 * 24 * time.Hour),
	})
	// 2. Compacted (seq 4 <= 4) BUT newer than 90 days (30d old) -> MUST be retained.
	recentCompactedMsg, _ := st.CreateMessage(ctx, store.Message{
		ID:             "a-recent-compacted",
		UserID:         u.ID,
		BotID:          bot.ID,
		Seq:            4,
		Role:           protocol.MessageRoleAssistant,
		Content:        "recent compacted",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
		CreatedAt:      now.Add(-30 * 24 * time.Hour),
	})
	// 3. Active (seq 6 > 4) EVEN THOUGH older than 90 days (120d old) -> MUST be retained.
	oldActiveMsg, _ := st.CreateMessage(ctx, store.Message{
		ID:             "a-old-active",
		UserID:         u.ID,
		BotID:          bot.ID,
		Seq:            6,
		Role:           protocol.MessageRoleAssistant,
		Content:        "old active",
		Status:         protocol.MessageStatusCompleted,
		TopicSegmentID: &seg.ID,
		CreatedAt:      now.Add(-120 * 24 * time.Hour),
	})

	for _, tc := range []struct {
		msgID     string
		text      string
		createdAt time.Time
	}{
		{oldCompactedMsg.ID, "step old compacted", now.Add(-100 * 24 * time.Hour)},
		{recentCompactedMsg.ID, "step recent compacted", now.Add(-30 * 24 * time.Hour)},
		{oldActiveMsg.ID, "step old active", now.Add(-120 * 24 * time.Hour)},
	} {
		if err := st.SaveMessageToolSteps(ctx, u.ID, bot.ID, tc.msgID, []store.MessageToolStep{
			{
				UserID:             u.ID,
				BotID:              bot.ID,
				AssistantMessageID: tc.msgID,
				StepIndex:          0,
				AssistantText:      tc.text,
				CreatedAt:          tc.createdAt,
			},
		}); err != nil {
			t.Fatalf("SaveMessageToolSteps(%s): %v", tc.msgID, err)
		}
	}

	if _, err := st.EnqueueJob(ctx, store.BGJob{
		Kind:      store.JobKindOverflowGC,
		DedupeKey: "overflow_gc:test_v27_90d",
		Payload:   []byte(`{}`),
		RunAfter:  now.Add(-time.Second),
	}); err != nil {
		t.Fatalf("EnqueueJob: %v", err)
	}

	w := New(st, nil, nil, nil, nil)
	processed, err := w.ProcessOne(ctx, now)
	if err != nil || !processed {
		t.Fatalf("ProcessOne overflow_gc: processed=%v err=%v", processed, err)
	}

	remaining, err := st.ListMessageToolStepsByAssistantIDs(ctx, u.ID, bot.ID, []string{
		oldCompactedMsg.ID,
		recentCompactedMsg.ID,
		oldActiveMsg.ID,
	})
	if err != nil {
		t.Fatalf("ListMessageToolStepsByAssistantIDs: %v", err)
	}
	if len(remaining[oldCompactedMsg.ID]) != 0 {
		t.Fatalf("expected >90d compacted tool step pruned, still found %d", len(remaining[oldCompactedMsg.ID]))
	}
	if len(remaining[recentCompactedMsg.ID]) != 1 {
		t.Fatalf("expected <90d compacted tool step retained, got %d", len(remaining[recentCompactedMsg.ID]))
	}
	if len(remaining[oldActiveMsg.ID]) != 1 {
		t.Fatalf("expected non-compacted active tool step retained regardless of age, got %d", len(remaining[oldActiveMsg.ID]))
	}
}
