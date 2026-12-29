package chat

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/scheduler"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV211_ScheduledTurn_SilentNoOutputZeroMessagesAndZeroEvents(t *testing.T) {
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		return llm.FakeStreamStep{
			Chunks: []string{"<fairy_no_output/>"},
			Usage:  llm.TokenUsage{InputTokens: 40, OutputTokens: 5},
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()

	sub, err := svc.bus.Subscribe(ctx, realtime.UserEventsChannel("user-1"))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	var evMu sync.Mutex
	var msgCreatedCount int
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case raw, ok := <-sub.Messages():
				if !ok {
					return
				}
				var env protocol.UserEventEnvelope
				if json.Unmarshal(raw, &env) == nil && env.Event == protocol.UserEventMessageCreated {
					evMu.Lock()
					msgCreatedCount++
					evMu.Unlock()
				}
			case <-stop:
				return
			}
		}
	}()

	res, err := svc.ExecuteScheduledTurn(ctx, scheduler.ScheduledTurnInput{
		UserID: "user-1",
		Bot:    bot1,
		Schedule: store.Schedule{
			ID:               "sc-silent-v211",
			Title:            "静默巡检",
			Instruction:      "检查系统异常，无异常则保持静默",
			Timezone:         "UTC",
			SilentIfNoChange: true,
		},
		ScheduleRunID: "sr-silent-1",
		ScheduledFor:  time.Now().UTC(),
	})
	time.Sleep(40 * time.Millisecond)
	close(stop)

	if err != nil {
		t.Fatalf("ExecuteScheduledTurn: %v", err)
	}
	if !res.SuppressedNoOutput || res.Status != protocol.MessageStatusCompleted || res.AssistantMessageID != "" {
		t.Fatalf("AC #8 violated: expected SuppressedNoOutput=true Status=completed empty AssistantMessageID, got %+v", res)
	}
	msgs, _, _, err := st.ListMessages(ctx, store.MessageListFilter{
		UserID: "user-1",
		BotID:  bot1.ID,
		Limit:  20,
	})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("AC #8 violated: expected 0 DB messages on suppressed silent routine, got %+v", msgs)
	}
	evMu.Lock()
	defer evMu.Unlock()
	if msgCreatedCount != 0 {
		t.Fatalf("AC #8 violated: expected 0 UserEventMessageCreated events, got %d", msgCreatedCount)
	}
}

func TestV211_ScheduledTurn_MultiBubbleAndNotificationPreview(t *testing.T) {
	var step atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgIsSendMessageResult(req) {
			return llm.FakeStreamStep{}
		}
		if step.Add(1) == 1 {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					sendMsgCall("sc-b1", "早报第一条：天气晴朗。", ""),
					sendMsgCall("sc-b2", "早报第二条：今日有 2 场会议。", "早报：晴朗且有2场会议"),
				},
				Usage: llm.TokenUsage{InputTokens: 60, OutputTokens: 25},
			}
		}
		return llm.FakeStreamStep{}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()

	res, err := svc.ExecuteScheduledTurn(ctx, scheduler.ScheduledTurnInput{
		UserID: "user-1",
		Bot:    bot1,
		Schedule: store.Schedule{
			ID:          "sc-morning-v211",
			Title:       "每日早报",
			Instruction: "播报天气和日程",
			Timezone:    "UTC",
		},
		ScheduleRunID: "sr-morning-1",
		ScheduledFor:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("ExecuteScheduledTurn: %v", err)
	}
	if res.SuppressedNoOutput || res.Status != protocol.MessageStatusCompleted || res.AssistantMessageID == "" {
		t.Fatalf("unexpected scheduled turn result: %+v", res)
	}
	if res.Preview != "早报：晴朗且有2场会议" || utf8.RuneCountInString(res.Preview) > 40 {
		t.Fatalf("expected Preview from send_message notification_summary, got %q", res.Preview)
	}

	msgs, _, _, err := st.ListMessages(ctx, store.MessageListFilter{
		UserID: "user-1",
		BotID:  bot1.ID,
		Limit:  20,
	})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("expected 2 persisted scheduled bubbles, got %d", len(msgs))
	}
	for i, m := range msgs {
		if m.ParentUserMessageID != nil || m.BubbleIndex != i || m.Status != protocol.MessageStatusCompleted {
			t.Fatalf("scheduled bubble %d invalid: %+v", i, m)
		}
	}
}

func TestV211_ScheduledTurn_ApprovalPauseUsesLazyCarrier(t *testing.T) {
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		return llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{{ID: "sc-write", Name: "p23_write", Arguments: json.RawMessage(`{}`)}},
			Usage:     llm.TokenUsage{InputTokens: 40, OutputTokens: 10},
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()
	svc.RegisterToolProvider(&p23ApprovalToolProvider{})

	res, err := svc.ExecuteScheduledTurn(ctx, scheduler.ScheduledTurnInput{
		UserID: "user-1",
		Bot:    bot1,
		Schedule: store.Schedule{
			ID:          "sc-write-v211",
			Title:       "定时写入",
			Instruction: "尝试写入",
			Timezone:    "UTC",
		},
		ScheduleRunID: "sr-write-1",
		ScheduledFor:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("ExecuteScheduledTurn: %v", err)
	}
	if res.Status != protocol.MessageStatusAwaitingApproval || res.ApprovalID == nil || res.AssistantMessageID == "" {
		t.Fatalf("expected awaiting_approval with ApprovalID and carrier AssistantMessageID, got %+v", res)
	}
	msg, err := st.GetMessageByID(ctx, "user-1", bot1.ID, res.AssistantMessageID)
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	if !msg.IsCarrier || msg.Status != protocol.MessageStatusAwaitingApproval {
		t.Fatalf("expected lazy IsCarrier=true awaiting_approval row, got %+v", msg)
	}
}
