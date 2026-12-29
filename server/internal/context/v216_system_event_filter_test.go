package context

import (
	stdctx "context"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV216_SystemEventExcludedFromContextCompactionSearchAndIdleRouter(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)

	secretEventTitle := "绝密提醒事件标识_SYSTEM_EVENT_SENTINEL_991"

	u1, err := st.CreateMessage(ctx, store.Message{
		ID:        "u-1",
		BotID:     bot.ID,
		UserID:    "user-1",
		Seq:       1,
		Role:      protocol.MessageRoleUser,
		Content:   "帮我定一个明天早上的提醒",
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: now.Add(-10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create u1: %v", err)
	}
	a1, err := st.CreateMessage(ctx, store.Message{
		ID:                  "a-1",
		BotID:               bot.ID,
		UserID:              "user-1",
		Seq:                 2,
		Role:                protocol.MessageRoleAssistant,
		ParentUserMessageID: &u1.ID,
		Content:             "好的，已经为你设置好提醒。",
		Status:              protocol.MessageStatusCompleted,
		CreatedAt:           now.Add(-9 * time.Minute),
	})
	if err != nil {
		t.Fatalf("create a1: %v", err)
	}
	sysEv, err := st.CreateMessage(ctx, store.Message{
		ID:        "sys-1",
		BotID:     bot.ID,
		UserID:    "user-1",
		Seq:       3,
		Role:      protocol.MessageRoleSystemEvent,
		Content:   secretEventTitle,
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: now.Add(-8 * time.Minute),
		SystemEvent: &protocol.SystemEventDTO{
			Type:       protocol.SystemEventScheduleChanged,
			Action:     protocol.ScheduleEventCreated,
			ScheduleID: "sched-1",
			Title:      secretEventTitle,
		},
	})
	if err != nil {
		t.Fatalf("create system_event: %v", err)
	}
	u2, err := st.CreateMessage(ctx, store.Message{
		ID:        "u-2",
		BotID:     bot.ID,
		UserID:    "user-1",
		Seq:       4,
		Role:      protocol.MessageRoleUser,
		Content:   "我们继续讨论下周的计划吧",
		Status:    protocol.MessageStatusCompleted,
		CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("create u2: %v", err)
	}

	// 1. Store queries: ListMessages includes system_event, while ListMessagesBySeqRange,
	//    ListRecentMessagesInSegment, and SearchMessages strictly exclude system_event.
	allMsgs, _, _, err := st.ListMessages(ctx, store.MessageListFilter{UserID: "user-1", BotID: bot.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	foundSys := false
	for _, m := range allMsgs {
		if m.ID == sysEv.ID && m.Role == protocol.MessageRoleSystemEvent && m.SystemEvent != nil && m.SystemEvent.Title == secretEventTitle {
			foundSys = true
		}
	}
	if !foundSys {
		t.Fatalf("expected ListMessages to return persisted system_event row")
	}

	seqMsgs, err := st.ListMessagesBySeqRange(ctx, "user-1", bot.ID, 0, 100)
	if err != nil {
		t.Fatalf("ListMessagesBySeqRange: %v", err)
	}
	for _, m := range seqMsgs {
		if m.Role == protocol.MessageRoleSystemEvent || m.ID == sysEv.ID {
			t.Fatalf("ListMessagesBySeqRange must exclude system_event, got %+v", m)
		}
	}

	segMsgs, err := st.ListRecentMessagesInSegment(ctx, "user-1", bot.ID, "", 50)
	if err != nil {
		t.Fatalf("ListRecentMessagesInSegment: %v", err)
	}
	for _, m := range segMsgs {
		if m.Role == protocol.MessageRoleSystemEvent || m.ID == sysEv.ID {
			t.Fatalf("ListRecentMessagesInSegment must exclude system_event, got %+v", m)
		}
	}

	hits, err := st.SearchMessages(ctx, "user-1", &bot.ID, secretEventTitle, 20)
	if err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("SearchMessages must never match system_event rows, got %d hits", len(hits))
	}

	// 2. Context Assembler: system_event must never enter LLM messages or prompt text.
	out, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-1",
		Bot:         bot,
		Model:       model,
		Timezone:    "UTC",
		UserMessage: u2,
		Now:         now,
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	for _, msg := range out.Messages {
		if strings.Contains(msg.Content, secretEventTitle) {
			t.Fatalf("Assemble leaked system_event content into LLM messages: %+v", msg)
		}
	}

	// 3. Compaction grouping & deterministic checkpoint / four-line summary must skip system_event.
	rawWithSys := []store.Message{u1, a1, sysEv}
	rendered := map[string][]llm.ChatMessage{
		u1.ID: {{Role: "user", Content: u1.Content}},
		a1.ID: {{Role: "assistant", Content: a1.Content}},
	}
	turns := GroupHistoryTurns(rawWithSys, rendered)
	for _, turn := range turns {
		for _, m := range turn.Messages {
			if m.Role == protocol.MessageRoleSystemEvent || m.ID == sysEv.ID {
				t.Fatalf("GroupHistoryTurns must skip system_event, got %+v", m)
			}
		}
	}

	summary := BuildDeterministicCheckpointSummary("", turns, 1000)
	if strings.Contains(summary, secretEventTitle) || strings.Contains(summary, sysEv.ID) {
		t.Fatalf("BuildDeterministicCheckpointSummary leaked system_event: %s", summary)
	}

	fourLine := BuildDeterministicFourLineSummary(rawWithSys, nil, "UTC", nil, nil, 300)
	if strings.Contains(fourLine, secretEventTitle) || strings.Contains(fourLine, sysEv.ID) {
		t.Fatalf("BuildDeterministicFourLineSummary leaked system_event: %s", fourLine)
	}

	// 4. IdleTopicRouter ignores system_event when counting active turns.
	idleRouter := NewIdleTopicRouter(st, nil, nil, nil)
	decision, _ := idleRouter.Evaluate(ctx, IdleRouteInput{
		UserID:        "user-1",
		BotID:         bot.ID,
		OpenSegment:   &store.TopicSegment{ID: "seg-1", UserID: "user-1", BotID: bot.ID},
		ActiveHistory: rawWithSys,
		UserMessage:   u2,
		Now:           now,
	})
	if decision.ActiveTurns != 1 {
		t.Fatalf("expected ActiveTurns=1 (excluding system_event), got %d (decision=%+v)", decision.ActiveTurns, decision)
	}

	// 5. P1-2: buildQuoteAnchor & Assemble must skip quoting a system_event target.
	anchor, qImgs, qMetas, qPDFs, pairAdded, recalls, needsTools, err := asm.buildQuoteAnchor(ctx, "user-1", bot.ID, sysEv.ID, AttachmentDeliveryOptions{}, "quote test")
	if err != nil {
		t.Fatalf("buildQuoteAnchor on system_event returned error: %v", err)
	}
	if anchor != "" || len(qImgs) != 0 || len(qMetas) != 0 || len(qPDFs) != 0 || pairAdded || len(recalls) != 0 || needsTools {
		t.Fatalf("P1-2: expected empty quote anchor for system_event, got anchor=%q", anchor)
	}
	uQuoteSys := u2
	uQuoteSys.ReplyToMessageID = &sysEv.ID
	outQuoted, err := asm.Assemble(ctx, AssembleInput{
		UserID:      "user-1",
		Bot:         bot,
		Model:       model,
		Timezone:    "UTC",
		UserMessage: uQuoteSys,
		Now:         now,
	})
	if err != nil {
		t.Fatalf("Assemble with system_event ReplyToMessageID: %v", err)
	}
	for _, msg := range outQuoted.Messages {
		if strings.Contains(msg.Content, "[Quoted Message Anchor]") || strings.Contains(msg.Content, secretEventTitle) {
			t.Fatalf("P1-2: Assemble leaked quoted system_event into LLM prompt: %+v", msg)
		}
	}
}
