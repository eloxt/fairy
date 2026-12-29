package chat

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/scheduler"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV29_ChatService_InteractiveClockAndDebouncedPreheat_Vs_UnattendedIsolation(t *testing.T) {
	ctx := context.Background()
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgIsSendMessageResult(req) {
			return llm.FakeStreamStep{}
		}
		return sendMsgStep("tc-v29", "好的，已处理。", llm.TokenUsage{InputTokens: 50, OutputTokens: 12})
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)

	var clockMu sync.Mutex
	currentTime := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return currentTime
	}
	setNow := func(ts time.Time) {
		clockMu.Lock()
		currentTime = ts
		clockMu.Unlock()
	}
	svc.SetNowFunc(getNow)
	svc.assembler.SetNowFunc(getNow)

	// 1. First interactive SendMessage at 10:00 -> sets LastUserInteractionAt & enqueues topic_preheat at 10:10.
	resp1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "第一轮：探讨 Go 服务监控指标设计",
	})
	if err != nil {
		t.Fatalf("SendMessage 1: %v", err)
	}
	waitRunDone(t, svc, resp1.RunID)

	openSeg, err := st.GetOpenTopicSegment(ctx, "user-1", bot1.ID)
	if err != nil || openSeg == nil {
		t.Fatalf("GetOpenTopicSegment: seg=%v err=%v", openSeg, err)
	}
	if openSeg.LastUserInteractionAt == nil || !openSeg.LastUserInteractionAt.Equal(getNow()) {
		t.Fatalf("expected LastUserInteractionAt == %v, got %v", getNow(), openSeg.LastUserInteractionAt)
	}

	findPreheatJobs := func() []store.BGJob {
		jobs, _ := st.ListJobs(ctx, store.JobStatusPending)
		var out []store.BGJob
		for _, j := range jobs {
			if j.Kind == store.JobKindTopicPreheat {
				out = append(out, j)
			}
		}
		return out
	}

	preheatJobs := findPreheatJobs()
	if len(preheatJobs) != 1 {
		t.Fatalf("expected 1 pending topic_preheat job, got %d", len(preheatJobs))
	}
	j1 := preheatJobs[0]
	if j1.DedupeKey != "topic_preheat:"+openSeg.ID || j1.MaxAttempts != 2 {
		t.Fatalf("unexpected topic_preheat job: %+v", j1)
	}
	wantRunAfter1 := getNow().Add(10 * time.Minute)
	if !j1.RunAfter.Equal(wantRunAfter1) {
		t.Fatalf("expected RunAfter=%v, got %v", wantRunAfter1, j1.RunAfter)
	}
	var payload map[string]string
	if err := json.Unmarshal(j1.Payload, &payload); err != nil || payload["segment_id"] != openSeg.ID || payload["user_id"] != "user-1" || payload["bot_id"] != bot1.ID {
		t.Fatalf("unexpected topic_preheat payload: %s (err=%v)", string(j1.Payload), err)
	}

	// 2. Second interactive SendMessage at 10:02 -> debounces SAME pending topic_preheat job to 10:12!
	t2 := currentTime.Add(2 * time.Minute)
	setNow(t2)
	resp2, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "第二轮：加上 Prometheus 直方图延迟指标",
	})
	if err != nil {
		t.Fatalf("SendMessage 2: %v", err)
	}
	waitRunDone(t, svc, resp2.RunID)

	preheatJobs = findPreheatJobs()
	if len(preheatJobs) != 1 {
		t.Fatalf("expected debounced single pending topic_preheat job, got %d", len(preheatJobs))
	}
	wantRunAfter2 := t2.Add(10 * time.Minute)
	if !preheatJobs[0].RunAfter.Equal(wantRunAfter2) {
		t.Fatalf("expected debounced RunAfter=%v, got %v", wantRunAfter2, preheatJobs[0].RunAfter)
	}
	openSeg, _ = st.GetOpenTopicSegment(ctx, "user-1", bot1.ID)
	if openSeg.LastUserInteractionAt == nil || !openSeg.LastUserInteractionAt.Equal(t2) {
		t.Fatalf("expected LastUserInteractionAt advanced to %v, got %v", t2, openSeg.LastUserInteractionAt)
	}

	// 3. Unattended SendScheduledMessage at 10:05 -> MUST NOT advance LastUserInteractionAt or push RunAfter!
	t3 := currentTime.Add(3 * time.Minute)
	setNow(t3)
	respSched, err := svc.SendScheduledMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "定时发送：检查服务健康",
	})
	if err != nil {
		t.Fatalf("SendScheduledMessage: %v", err)
	}
	waitRunDone(t, svc, respSched.RunID)

	openSegAfterSchedSend, _ := st.GetOpenTopicSegment(ctx, "user-1", bot1.ID)
	if openSegAfterSchedSend.LastUserInteractionAt == nil || !openSegAfterSchedSend.LastUserInteractionAt.Equal(t2) {
		t.Fatalf("SendScheduledMessage polluted LastUserInteractionAt: got %v, want %v", openSegAfterSchedSend.LastUserInteractionAt, t2)
	}
	preheatJobs = findPreheatJobs()
	if len(preheatJobs) != 1 || !preheatJobs[0].RunAfter.Equal(wantRunAfter2) {
		t.Fatalf("SendScheduledMessage unexpectedly modified topic_preheat job: %+v", preheatJobs)
	}

	// 4. Proactive ExecuteScheduledTurn at 10:07 -> MUST NOT advance LastUserInteractionAt or enqueue/push preheat!
	t4 := currentTime.Add(2 * time.Minute)
	setNow(t4)
	schedRes, err := svc.ExecuteScheduledTurn(ctx, scheduler.ScheduledTurnInput{
		UserID:        "user-1",
		Bot:           bot1,
		Schedule:      store.Schedule{ID: "sc-1", Title: "Morning Briefing", Instruction: "Report weather", Timezone: "UTC"},
		ScheduleRunID: "sr-1",
		ScheduledFor:  t4,
	})
	if err != nil || schedRes.Status != protocol.MessageStatusCompleted {
		t.Fatalf("ExecuteScheduledTurn: res=%+v err=%v", schedRes, err)
	}

	openSegAfterRoutine, _ := st.GetOpenTopicSegment(ctx, "user-1", bot1.ID)
	if openSegAfterRoutine.LastUserInteractionAt == nil || !openSegAfterRoutine.LastUserInteractionAt.Equal(t2) {
		t.Fatalf("ExecuteScheduledTurn polluted LastUserInteractionAt: got %v, want %v", openSegAfterRoutine.LastUserInteractionAt, t2)
	}
	schedMsg, err := st.GetMessageByID(ctx, "user-1", bot1.ID, schedRes.AssistantMessageID)
	if err != nil || schedMsg.ParentUserMessageID != nil {
		t.Fatalf("expected scheduled assistant message with nil ParentUserMessageID, got msg=%+v err=%v", schedMsg, err)
	}
	preheatJobs = findPreheatJobs()
	if len(preheatJobs) != 1 || !preheatJobs[0].RunAfter.Equal(wantRunAfter2) {
		t.Fatalf("ExecuteScheduledTurn unexpectedly modified topic_preheat job: %+v", preheatJobs)
	}
}
