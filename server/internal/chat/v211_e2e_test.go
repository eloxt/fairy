package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func sendMsgCall(id, content, notifSummary string) llm.ToolCall {
	payload := map[string]any{"content": content}
	if notifSummary != "" {
		payload["notification_summary"] = notifSummary
	}
	raw, _ := json.Marshal(payload)
	return llm.ToolCall{
		ID:        id,
		Name:      agent.ToolNameSendMessage,
		Arguments: raw,
	}
}

func collectRunSSE(t *testing.T, svc *Service, runID string) []protocol.SSEEnvelope {
	t.Helper()
	rs, err := svc.getRunForUser("user-1", runID)
	if err != nil {
		t.Fatalf("getRunForUser(%s): %v", runID, err)
	}
	history, ch, unsub, finished := rs.snapshotAndSubscribe(0)
	defer unsub()

	var events []protocol.SSEEnvelope
	for _, ev := range history {
		events = append(events, ev.envelope)
		if ev.envelope.Event == protocol.SSEEventDone || ev.envelope.Event == protocol.SSEEventStopped || ev.envelope.Event == protocol.SSEEventError {
			return events
		}
	}
	if finished {
		return events
	}
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return events
			}
			events = append(events, ev.envelope)
			if ev.envelope.Event == protocol.SSEEventDone || ev.envelope.Event == protocol.SSEEventStopped || ev.envelope.Event == protocol.SSEEventError {
				return events
			}
		case <-timeout:
			t.Fatalf("timed out collecting SSE events for run %s (got %d events)", runID, len(events))
		}
	}
}

func TestV211_ZeroPlaceholderOnSendMessage(t *testing.T) {
	started := make(chan struct{}, 1)
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		select {
		case started <- struct{}{}:
		default:
		}
		return llm.FakeStreamStep{WaitOnCancel: true}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()

	sub, err := svc.bus.Subscribe(ctx, realtime.UserEventsChannel("user-1"))
	if err != nil {
		t.Fatalf("Subscribe user events: %v", err)
	}
	defer sub.Close()

	resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "不要预创建空气泡",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if resp.HasAssistantMessage() || resp.AssistantMessage.ID != "" {
		t.Fatalf("AC #1 violated: expected zero pre-created assistant placeholder, got %+v", resp.AssistantMessage)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for LLM stream to start")
	}

	// Verify DB has ONLY the user message while the run is waiting (zero empty assistant rows).
	msgs, _, _, err := st.ListMessages(ctx, store.MessageListFilter{
		UserID: "user-1",
		BotID:  bot1.ID,
		Limit:  20,
	})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Role != protocol.MessageRoleUser {
		t.Fatalf("AC #1 violated: expected ONLY 1 user message during run wait, got %+v", msgs)
	}

	// Verify UserEventRunStarted was broadcast with empty AssistantMessageID.
	sawRunStarted := false
	deadline := time.After(2 * time.Second)
	for !sawRunStarted {
		select {
		case raw := <-sub.Messages():
			var env protocol.UserEventEnvelope
			if err := json.Unmarshal(raw, &env); err != nil {
				continue
			}
			if env.Event == protocol.UserEventRunStarted {
				b, _ := json.Marshal(env.Data)
				var p protocol.RunStartedEventData
				_ = json.Unmarshal(b, &p)
				if p.RunID == resp.RunID {
					if p.AssistantMessageID != "" {
						t.Fatalf("expected empty AssistantMessageID in run_started, got %q", p.AssistantMessageID)
					}
					sawRunStarted = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for user_event run_started")
		}
	}

	// Clean up running turn via StopRun.
	stopResp, err := svc.StopRun(ctx, "user-1", resp.RunID)
	if err != nil {
		t.Fatalf("StopRun: %v", err)
	}
	if !stopResp.EmptyCanceled || stopResp.Status != protocol.MessageStatusStopped {
		t.Fatalf("expected EmptyCanceled=true Status=stopped, got %+v", stopResp)
	}
}

func TestV211_MultiBubbleSendMessage_InvisibleToToolsAndSteps(t *testing.T) {
	memArgs, _ := json.Marshal(map[string]any{
		"scope":   "global",
		"content": "User prefers concise status updates",
	})
	var stepIdx atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		switch stepIdx.Add(1) {
		case 1:
			return llm.FakeStreamStep{
				Chunks: []string{"<fairy_status>正在整理…</fairy_status>HIDDEN_THOUGHT_1_NEVER_SHOW"},
				ToolCalls: []llm.ToolCall{
					sendMsgCall("sm-1", "第一条气泡：我已经收到你的需求。", ""),
					{ID: "mem-1", Name: "memory_upsert", Arguments: memArgs},
				},
				Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 30},
			}
		case 2:
			return llm.FakeStreamStep{
				Chunks: []string{"HIDDEN_THOUGHT_2_NEVER_SHOW"},
				ToolCalls: []llm.ToolCall{
					sendMsgCall("sm-2", "第二条气泡：顺手把偏好也记下来了。", ""),
					sendMsgCall("sm-3", "第三条气泡：全部搞定！", "**已记下偏好** https://secret.invalid/tok"),
				},
				Usage: llm.TokenUsage{InputTokens: 150, OutputTokens: 40},
			}
		default:
			return llm.FakeStreamStep{
				Chunks: []string{"HIDDEN_TAIL_NEVER_SHOW"},
				Usage:  llm.TokenUsage{InputTokens: 160, OutputTokens: 5},
			}
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()

	sub, err := svc.bus.Subscribe(ctx, realtime.UserEventsChannel("user-1"))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	var userEventsMu sync.Mutex
	var userEvents []protocol.UserEventEnvelope
	stopCollect := make(chan struct{})
	go func() {
		for {
			select {
			case raw, ok := <-sub.Messages():
				if !ok {
					return
				}
				var env protocol.UserEventEnvelope
				if json.Unmarshal(raw, &env) == nil {
					userEventsMu.Lock()
					userEvents = append(userEvents, env)
					userEventsMu.Unlock()
				}
			case <-stopCollect:
				return
			}
		}
	}()

	resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "分几条回复我并记住我喜欢简洁更新",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	sseEvents := collectRunSSE(t, svc, resp.RunID)
	waitRunDone(t, svc, resp.RunID)
	time.Sleep(50 * time.Millisecond)
	close(stopCollect)

	var bubbleEvents []protocol.SSEMessageBubblePayload
	var donePayload *protocol.SSEDonePayload
	for _, ev := range sseEvents {
		switch ev.Event {
		case protocol.SSEEventDelta:
			t.Fatalf("AC #2 violated: unexpected SSEEventDelta in SendMessageMode: %+v", ev.Data)
		case protocol.SSEEventToolStart, protocol.SSEEventToolEnd:
			raw, _ := json.Marshal(ev.Data)
			if strings.Contains(string(raw), agent.ToolNameSendMessage) {
				t.Fatalf("AC #2 violated: send_message leaked into tool SSE event %s: %s", ev.Event, string(raw))
			}
		case protocol.SSEEventMessageBubble:
			raw, _ := json.Marshal(ev.Data)
			var p protocol.SSEMessageBubblePayload
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatalf("unmarshal message_bubble: %v", err)
			}
			bubbleEvents = append(bubbleEvents, p)
		case protocol.SSEEventDone:
			raw, _ := json.Marshal(ev.Data)
			var p protocol.SSEDonePayload
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatalf("unmarshal done: %v", err)
			}
			donePayload = &p
		}
	}

	if len(bubbleEvents) != 3 {
		t.Fatalf("expected 3 message_bubble SSE events, got %d", len(bubbleEvents))
	}
	wantContents := []string{
		"第一条气泡：我已经收到你的需求。",
		"第二条气泡：顺手把偏好也记下来了。",
		"第三条气泡：全部搞定！",
	}
	for i, be := range bubbleEvents {
		if be.BubbleIndex != i || be.Message.Content != wantContents[i] {
			t.Fatalf("bubble %d mismatch: idx=%d content=%q", i, be.BubbleIndex, be.Message.Content)
		}
		if strings.Contains(be.Message.Content, "HIDDEN_") {
			t.Fatalf("hidden assistant text leaked into bubble %d: %q", i, be.Message.Content)
		}
	}
	if donePayload == nil || donePayload.BubbleCount != 3 || len(donePayload.Messages) != 3 || donePayload.SuppressedNoOutput {
		t.Fatalf("unexpected SSEDonePayload: %+v", donePayload)
	}

	// Verify DB rows, Seq ordering, BubbleIndex, RunID, ParentUserMessageID, and filtered tool steps.
	assistants, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
	if err != nil {
		t.Fatalf("ListTurnAssistantMessages: %v", err)
	}
	if len(assistants) != 3 {
		t.Fatalf("expected 3 persisted assistant bubbles, got %d", len(assistants))
	}
	prevSeq := resp.UserMessage.Seq
	for i, m := range assistants {
		if m.BubbleIndex != i {
			t.Fatalf("bubble %d BubbleIndex=%d, want %d", i, m.BubbleIndex, i)
		}
		if m.Seq <= prevSeq {
			t.Fatalf("bubble %d Seq=%d not strictly increasing after %d", i, m.Seq, prevSeq)
		}
		prevSeq = m.Seq
		if m.RunID == nil || *m.RunID != resp.RunID {
			t.Fatalf("bubble %d RunID=%v, want %s", i, m.RunID, resp.RunID)
		}
		if m.ParentUserMessageID == nil || *m.ParentUserMessageID != resp.UserMessage.ID {
			t.Fatalf("bubble %d ParentUserMessageID=%v, want %s", i, m.ParentUserMessageID, resp.UserMessage.ID)
		}
		if m.IsCarrier || m.Status != protocol.MessageStatusCompleted {
			t.Fatalf("bubble %d unexpected IsCarrier=%v Status=%s", i, m.IsCarrier, m.Status)
		}
		if strings.Contains(m.Content, "HIDDEN_") {
			t.Fatalf("hidden text leaked into DB message %s: %q", m.ID, m.Content)
		}
		for _, trace := range m.ToolTraces {
			if trace.ToolName == agent.ToolNameSendMessage {
				t.Fatalf("send_message leaked into ToolTraces of %s", m.ID)
			}
		}
		stepsMap, err := st.ListMessageToolStepsByAssistantIDs(ctx, "user-1", bot1.ID, []string{m.ID})
		if err != nil {
			t.Fatalf("ListMessageToolStepsByAssistantIDs(%s): %v", m.ID, err)
		}
		for _, step := range stepsMap[m.ID] {
			callsRaw, _ := json.Marshal(step.ToolCalls)
			resultsRaw, _ := json.Marshal(step.ToolResults)
			if strings.Contains(string(callsRaw), agent.ToolNameSendMessage) ||
				strings.Contains(string(resultsRaw), agent.ToolNameSendMessage) {
				t.Fatalf("AC #2 violated: send_message leaked into message_tool_steps of %s: calls=%s results=%s", m.ID, string(callsRaw), string(resultsRaw))
			}
		}
	}

	// Verify UserEventMessageCreated (3 distinct assistant bubble IDs) and UserEventRunFinished notification summary.
	userEventsMu.Lock()
	defer userEventsMu.Unlock()
	assistantCreatedIDs := make(map[string]struct{})
	var runFinished *protocol.RunFinishedEventData
	for _, ue := range userEvents {
		switch ue.Event {
		case protocol.UserEventMessageCreated:
			raw, _ := json.Marshal(ue.Data)
			var p protocol.MessageCreatedEventData
			if json.Unmarshal(raw, &p) == nil && p.Message.Role == protocol.MessageRoleAssistant {
				assistantCreatedIDs[p.Message.ID] = struct{}{}
			}
		case protocol.UserEventRunFinished:
			raw, _ := json.Marshal(ue.Data)
			var p protocol.RunFinishedEventData
			if json.Unmarshal(raw, &p) == nil && p.RunID == resp.RunID {
				runFinished = &p
			}
		}
	}
	if len(assistantCreatedIDs) != 3 {
		t.Fatalf("expected 3 distinct assistant message_created IDs, got %d (%v)", len(assistantCreatedIDs), assistantCreatedIDs)
	}
	if runFinished == nil || runFinished.BubbleCount != 3 || runFinished.SuppressedNoOutput {
		t.Fatalf("unexpected run_finished user event: %+v", runFinished)
	}
	if runFinished.NotificationSummary == "" || utf8.RuneCountInString(runFinished.NotificationSummary) > 40 {
		t.Fatalf("expected sanitized <=40 rune notification summary, got %q", runFinished.NotificationSummary)
	}
	if strings.Contains(runFinished.NotificationSummary, "**") || strings.Contains(runFinished.NotificationSummary, "https://") {
		t.Fatalf("notification summary must strip markdown and URLs, got %q", runFinished.NotificationSummary)
	}
}

func TestV211_MissingSendMessage_NudgeRecoveryAndFailure(t *testing.T) {
	t.Run("nudge_recovers_on_second_step", func(t *testing.T) {
		var calls atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if lastMsgIsSendMessageResult(req) {
				return llm.FakeStreamStep{}
			}
			if calls.Add(1) == 1 {
				return llm.FakeStreamStep{
					Chunks: []string{"FORGOT_SEND_MESSAGE_HIDDEN_TEXT"},
					Usage:  llm.TokenUsage{InputTokens: 30, OutputTokens: 10},
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{sendMsgCall("sm-rec", "补发成功的回复", "")},
				Usage:     llm.TokenUsage{InputTokens: 40, OutputTokens: 10},
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()
		resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "测试自动补发",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		events := collectRunSSE(t, svc, resp.RunID)
		waitRunDone(t, svc, resp.RunID)

		for _, ev := range events {
			if ev.Event == protocol.SSEEventDelta {
				t.Fatalf("unexpected SSEEventDelta during nudge recovery")
			}
		}
		msgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
		if err != nil || len(msgs) != 1 || msgs[0].Content != "补发成功的回复" {
			t.Fatalf("expected 1 recovered bubble, got %+v err=%v", msgs, err)
		}
	})

	t.Run("nudge_fails_returns_retryable_error_and_zero_empty_rows", func(t *testing.T) {
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
			return llm.FakeStreamStep{
				Chunks: []string{"STILL_NO_SEND_MESSAGE"},
				Usage:  llm.TokenUsage{InputTokens: 30, OutputTokens: 10},
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()
		resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "一直不调 send_message",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		events := collectRunSSE(t, svc, resp.RunID)
		waitRunDone(t, svc, resp.RunID)

		var errPayload *protocol.SSEErrorPayload
		for _, ev := range events {
			if ev.Event == protocol.SSEEventError {
				raw, _ := json.Marshal(ev.Data)
				var p protocol.SSEErrorPayload
				_ = json.Unmarshal(raw, &p)
				errPayload = &p
			}
		}
		if errPayload == nil || !errPayload.Retryable || errPayload.PreservedBubbleCount != 0 || errPayload.Message != "助手未能发出回复，请点击重试" {
			t.Fatalf("AC #3 violated: unexpected SSEErrorPayload: %+v", errPayload)
		}

		msgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
		if err != nil {
			t.Fatalf("ListTurnAssistantMessages: %v", err)
		}
		if len(msgs) != 0 {
			t.Fatalf("AC #3 violated: expected 0 empty assistant rows in DB, got %+v", msgs)
		}
	})
}

func TestV211_ApprovalAndQuestionPauseResume_PreservesPreBubbleAndZeroHardcodedStatus(t *testing.T) {
	t.Run("approval_after_bubble1_never_mutates_bubble1_and_creates_bubble2", func(t *testing.T) {
		var calls atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if lastMsgIsSendMessageResult(req) {
				return llm.FakeStreamStep{}
			}
			switch calls.Add(1) {
			case 1:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{
						sendMsgCall("sm-pre", "我准备帮你执行写入，请你确认一下。", ""),
						{ID: "tc-write", Name: "p23_write", Arguments: json.RawMessage(`{}`)},
					},
					Usage: llm.TokenUsage{InputTokens: 60, OutputTokens: 20},
				}
			default:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{
						sendMsgCall("sm-post", "写入已经完成了！", ""),
					},
					Usage: llm.TokenUsage{InputTokens: 80, OutputTokens: 20},
				}
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()
		execCh := make(chan string, 1)
		svc.RegisterToolProvider(&p23ApprovalToolProvider{executed: execCh})
		svc.SetApprovedToolExecutor(&p23ApprovedExecutor{executed: execCh})

		resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "请执行写入操作",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		waitRunDone(t, svc, resp.RunID)

		// Verify bubble #1 exists immediately before approval.
		preMsgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
		if err != nil || len(preMsgs) != 1 || preMsgs[0].Content != "我准备帮你执行写入，请你确认一下。" {
			t.Fatalf("expected 1 pre-approval bubble, got %+v err=%v", preMsgs, err)
		}
		bubble1ID := preMsgs[0].ID

		pending := protocol.ToolApprovalPending
		approvals, err := st.ListToolApprovalsByBot(ctx, "user-1", bot1.ID, &pending)
		if err != nil || len(approvals) != 1 {
			t.Fatalf("expected 1 pending approval, got %d err=%v", len(approvals), err)
		}

		if _, err := svc.ApproveToolApproval(ctx, "user-1", "sess-1", approvals[0].ID); err != nil {
			t.Fatalf("ApproveToolApproval: %v", err)
		}
		select {
		case <-execCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for approved tool execution")
		}

		// Wait for bubble #2 to arrive.
		deadline := time.Now().Add(3 * time.Second)
		var postMsgs []store.Message
		for time.Now().Before(deadline) {
			postMsgs, _ = st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
			if len(postMsgs) == 2 && postMsgs[1].Status == protocol.MessageStatusCompleted {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(postMsgs) != 2 {
			t.Fatalf("AC #5 violated: expected 2 distinct bubbles after approval resume, got %+v", postMsgs)
		}
		if postMsgs[0].ID != bubble1ID || postMsgs[0].Content != "我准备帮你执行写入，请你确认一下。" || postMsgs[0].Status != protocol.MessageStatusCompleted {
			t.Fatalf("AC #5 violated: pre-approval bubble #1 was mutated: %+v", postMsgs[0])
		}
		if postMsgs[1].Content != "写入已经完成了！" || postMsgs[1].BubbleIndex != 1 || postMsgs[1].Status != protocol.MessageStatusCompleted {
			t.Fatalf("AC #5 violated: resumed bubble #2 mismatch: %+v", postMsgs[1])
		}

		// Verify ZERO hardcoded "正在执行…" status events in any run SSE history.
		svc.runsMu.RLock()
		for _, rs := range svc.runs {
			rs.mu.Lock()
			for _, ev := range rs.events {
				if ev.envelope.Event == protocol.SSEEventStatus {
					raw, _ := json.Marshal(ev.envelope.Data)
					if strings.Contains(string(raw), "正在执行") || strings.Contains(string(raw), "正在整理回复") {
						rs.mu.Unlock()
						svc.runsMu.RUnlock()
						t.Fatalf("AC #10 violated: hardcoded backend status leaked: %s", string(raw))
					}
				}
			}
			rs.mu.Unlock()
		}
		svc.runsMu.RUnlock()
	})

	t.Run("question_pause_and_resume_zero_hardcoded_status", func(t *testing.T) {
		var calls atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if lastMsgIsSendMessageResult(req) {
				return llm.FakeStreamStep{}
			}
			if calls.Add(1) == 1 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{ID: "tc-q1", Name: "ask_user_question", Arguments: json.RawMessage(`{}`)}},
					Usage:     llm.TokenUsage{InputTokens: 40, OutputTokens: 10},
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{sendMsgCall("sm-q-ans", "好的，已按 Markdown 输出。", "")},
				Usage:     llm.TokenUsage{InputTokens: 50, OutputTokens: 15},
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()
		svc.RegisterToolProvider(&p23QuestionToolProvider{})

		resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "帮我导出文档",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		waitRunDone(t, svc, resp.RunID)

		// Carrier row should be awaiting_question.
		preMsgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
		if err != nil || len(preMsgs) != 1 || !preMsgs[0].IsCarrier || preMsgs[0].Status != protocol.MessageStatusAwaitingQuestion {
			t.Fatalf("expected lazy carrier row awaiting_question, got %+v err=%v", preMsgs, err)
		}
		qMap, err := st.ListToolQuestionsByMessageIDs(ctx, "user-1", []string{preMsgs[0].ID})
		qs := qMap[preMsgs[0].ID]
		if err != nil || len(qs) != 1 {
			t.Fatalf("expected 1 pending question, got %d err=%v", len(qs), err)
		}
		if _, err := svc.AnswerToolQuestion(ctx, "user-1", qs[0].ID, protocol.AnswerToolQuestionRequest{
			Answers: []protocol.ToolQuestionAnswerDTO{{
				QuestionID:        "q1",
				SelectedOptionIDs: []string{"md"},
			}},
		}); err != nil {
			t.Fatalf("AnswerToolQuestion: %v", err)
		}

		deadline := time.Now().Add(3 * time.Second)
		var finalBubble *store.Message
		for time.Now().Before(deadline) {
			msgs, _ := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
			for i := range msgs {
				if !msgs[i].IsCarrier && msgs[i].Status == protocol.MessageStatusCompleted && msgs[i].Content == "好的，已按 Markdown 输出。" {
					finalBubble = &msgs[i]
					break
				}
			}
			if finalBubble != nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if finalBubble == nil {
			t.Fatalf("timed out waiting for resumed bubble after question answer")
		}

		// Verify ZERO hardcoded "正在整理回复…" status events.
		svc.runsMu.RLock()
		for _, rs := range svc.runs {
			rs.mu.Lock()
			for _, ev := range rs.events {
				if ev.envelope.Event == protocol.SSEEventStatus {
					raw, _ := json.Marshal(ev.envelope.Data)
					if strings.Contains(string(raw), "正在整理回复") || strings.Contains(string(raw), "正在执行") {
						rs.mu.Unlock()
						svc.runsMu.RUnlock()
						t.Fatalf("AC #10 violated: hardcoded backend status leaked on question resume: %s", string(raw))
					}
				}
			}
			rs.mu.Unlock()
		}
		svc.runsMu.RUnlock()
	})
}

func TestV211_StopRun_ZeroBubbleVsMultiBubblePreserved(t *testing.T) {
	t.Run("stop_after_bubble1_preserves_bubble1_completed", func(t *testing.T) {
		bubble1Delivered := make(chan struct{}, 1)
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if lastMsgIsSendMessageResult(req) {
				select {
				case bubble1Delivered <- struct{}{}:
				default:
				}
				return llm.FakeStreamStep{WaitOnCancel: true}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{sendMsgCall("sm-b1", "第一条已完成气泡", "")},
				Usage:     llm.TokenUsage{InputTokens: 40, OutputTokens: 15},
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()
		resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "先发第一条再卡住",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		select {
		case <-bubble1Delivered:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for bubble 1 delivery")
		}

		stopResp, err := svc.StopRun(ctx, "user-1", resp.RunID)
		if err != nil {
			t.Fatalf("StopRun: %v", err)
		}
		if stopResp.EmptyCanceled || stopResp.Status != protocol.MessageStatusStopped {
			t.Fatalf("AC #6 violated: expected EmptyCanceled=false Status=stopped, got %+v", stopResp)
		}
		sseEvs := collectRunSSE(t, svc, resp.RunID)
		sawStoppedBubbleCount := false
		for _, ev := range sseEvs {
			if ev.Event == protocol.SSEEventStopped {
				raw, _ := json.Marshal(ev.Data)
				var p protocol.SSEStoppedPayload
				if json.Unmarshal(raw, &p) == nil && !p.EmptyCanceled && p.BubbleCount == 1 {
					sawStoppedBubbleCount = true
				}
			}
		}
		if !sawStoppedBubbleCount {
			t.Fatalf("AC #6 violated: expected SSEEventStopped with EmptyCanceled=false BubbleCount=1")
		}

		msgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
		if err != nil || len(msgs) != 1 || msgs[0].Status != protocol.MessageStatusCompleted || msgs[0].Content != "第一条已完成气泡" {
			t.Fatalf("AC #6 violated: expected bubble #1 preserved as completed, got %+v err=%v", msgs, err)
		}
	})
}

func TestV211_RetryMessage_MultiBubbleSupersedeByAssistantID(t *testing.T) {
	var turn atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgIsSendMessageResult(req) {
			if turn.Load() == 1 {
				return llm.FakeStreamStep{Err: errors.New("upstream mid-turn failure")}
			}
			return llm.FakeStreamStep{}
		}
		if turn.Add(1) == 1 {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					sendMsgCall("sm-old-1", "旧气泡 1", ""),
					sendMsgCall("sm-old-2", "旧气泡 2", ""),
				},
				Usage: llm.TokenUsage{InputTokens: 50, OutputTokens: 20},
			}
		}
		return llm.FakeStreamStep{
			ToolCalls: []llm.ToolCall{sendMsgCall("sm-new-1", "重试后的新气泡", "")},
			Usage:     llm.TokenUsage{InputTokens: 50, OutputTokens: 15},
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()

	r1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "测试多气泡重试",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	events1 := collectRunSSE(t, svc, r1.RunID)
	waitRunDone(t, svc, r1.RunID)

	// Verify mid-turn error preserves 2 delivered bubbles in PreservedBubbleCount.
	sawPreservedErr := false
	for _, ev := range events1 {
		if ev.Event == protocol.SSEEventError {
			raw, _ := json.Marshal(ev.Data)
			var p protocol.SSEErrorPayload
			_ = json.Unmarshal(raw, &p)
			if p.PreservedBubbleCount == 2 {
				sawPreservedErr = true
			}
		}
	}
	if !sawPreservedErr {
		t.Fatalf("expected SSEEventError with PreservedBubbleCount=2")
	}

	oldBubbles, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
	if err != nil || len(oldBubbles) != 2 {
		t.Fatalf("expected 2 old bubbles before retry, got %d err=%v", len(oldBubbles), err)
	}

	// Retry by targeting the SECOND assistant bubble ID!
	retryResp, err := svc.RetryMessage(ctx, "user-1", bot1.ID, oldBubbles[1].ID)
	if err != nil {
		t.Fatalf("RetryMessage by assistant bubble ID: %v", err)
	}
	if retryResp.UserMessage.ID != r1.UserMessage.ID {
		t.Fatalf("expected retry to reuse userMsg %s, got %s", r1.UserMessage.ID, retryResp.UserMessage.ID)
	}
	if len(retryResp.SupersededMessageIDs) != 2 {
		t.Fatalf("AC #7 violated: expected 2 SupersededMessageIDs, got %+v", retryResp.SupersededMessageIDs)
	}
	waitRunDone(t, svc, retryResp.RunID)

	list, err := svc.ListMessages(ctx, "user-1", bot1.ID, nil, nil, nil, 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(list.Messages) != 2 || list.Messages[1].Content != "重试后的新气泡" {
		t.Fatalf("AC #7 violated: expected only [userMsg, freshBubble] after supersede, got %+v", list.Messages)
	}
}

func TestV211_NonFCDowngrade_StreamsDeltaLazilyWithoutPlaceholder(t *testing.T) {
	fp := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{"Hello ", "non-FC ", "world"},
		Usage:  llm.TokenUsage{InputTokens: 30, OutputTokens: 10},
	})
	svc, st, _, _, bot1, _, mod := setupChatTest(t, fp)
	ctx := context.Background()
	mod.SupportsTools = false
	if _, err := st.UpdateModel(ctx, mod); err != nil {
		t.Fatalf("UpdateModel: %v", err)
	}

	resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "非 FC 降级测试",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if resp.HasAssistantMessage() {
		t.Fatalf("expected zero pre-created placeholder even on non-FC downgrade")
	}
	events := collectRunSSE(t, svc, resp.RunID)
	waitRunDone(t, svc, resp.RunID)

	deltaCount := 0
	for _, ev := range events {
		if ev.Event == protocol.SSEEventDelta {
			deltaCount++
		}
	}
	if deltaCount == 0 {
		t.Fatalf("expected SSEEventDelta events on non-FC downgrade")
	}

	msgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "Hello non-FC world" || msgs[0].Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected 1 lazily persisted completed message on non-FC downgrade, got %+v err=%v", msgs, err)
	}
}

func TestV211_NotificationSummaryPriority(t *testing.T) {
	if got := resolveTurnNotificationSummary("明确摘要", "标签摘要", "正文内容"); got != "明确摘要" {
		t.Fatalf("expected send_message summary priority, got %q", got)
	}
	if got := resolveTurnNotificationSummary("", "标签摘要", "正文内容"); got != "标签摘要" {
		t.Fatalf("expected tag summary fallback, got %q", got)
	}
	longBody := "**重要更新**：" + strings.Repeat("字", 60)
	got := resolveTurnNotificationSummary("", "", longBody)
	if got == "" || strings.Contains(got, "**") || utf8.RuneCountInString(got) > 40 {
		t.Fatalf("expected stripped <=40 rune body fallback, got %q (runes=%d)", got, utf8.RuneCountInString(got))
	}
}

type p12ArtifactToolProvider struct {
	seq atomic.Int32
}

func (p *p12ArtifactToolProvider) Name() string { return "p12_artifacts" }
func (p *p12ArtifactToolProvider) Descriptors(_ context.Context, _ agent.ExecutionContext) []agent.ToolDescriptor {
	return []agent.ToolDescriptor{
		{
			ID:           "ui_chart",
			Source:       agent.ToolSourceBuiltinServer,
			SourceKey:    "p12_artifacts",
			Target:       agent.ExecutionTargetServer,
			RiskLevel:    agent.RiskL1Read,
			AlwaysLoaded: true,
			Definition:   llm.ToolDefinition{Name: "ui_chart", Description: "mock chart", InputSchema: map[string]any{"type": "object"}},
		},
		{
			ID:           "todo_write",
			Source:       agent.ToolSourceBuiltinServer,
			SourceKey:    "p12_artifacts",
			Target:       agent.ExecutionTargetServer,
			RiskLevel:    agent.RiskL1Read,
			AlwaysLoaded: true,
			Definition:   llm.ToolDefinition{Name: "todo_write", Description: "mock todo", InputSchema: map[string]any{"type": "object"}},
		},
	}
}
func (p *p12ArtifactToolProvider) Definitions(ctx context.Context, execCtx agent.ExecutionContext) []llm.ToolDefinition {
	descs := p.Descriptors(ctx, execCtx)
	out := make([]llm.ToolDefinition, len(descs))
	for i, d := range descs {
		out[i] = d.Definition
	}
	return out
}
func (p *p12ArtifactToolProvider) Execute(_ context.Context, _ agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	n := p.seq.Add(1)
	switch call.Name {
	case "ui_chart":
		res := agent.ToolExecutionResult{
			Content: `{"ok":true}`,
			UIBlocks: []protocol.UIBlockDTO{{
				BlockID: uuid.NewString(),
				Type:    "chart",
				Title:   "图表-" + string(rune('0'+n)),
			}},
		}
		return res, nil
	default:
		return agent.ToolExecutionResult{
			Content:       `{"ok":true}`,
			HasTodoUpdate: true,
			TodoItems: []protocol.TodoItemDTO{{
				ID:     "todo-1",
				Title:  "执行步骤一",
				Status: protocol.TodoStatusInProgress,
			}},
		}, nil
	}
}

func TestV211_P1_2_ZeroBubbleUIBlockAndTodoSSECarryPersistedCarrierMessageID(t *testing.T) {
	var step atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		if step.Add(1) == 1 {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "tc-ui", Name: "ui_chart", Arguments: json.RawMessage(`{}`)},
					{ID: "tc-todo", Name: "todo_write", Arguments: json.RawMessage(`{}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 30, OutputTokens: 10},
			}
		}
		// Fail before any send_message bubble so the lazily created carrier stays persisted.
		return llm.FakeStreamStep{Err: errors.New("upstream aborted after artifacts")}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()
	svc.RegisterToolProvider(&p12ArtifactToolProvider{})

	resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "先画图表并更新待办",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	events := collectRunSSE(t, svc, resp.RunID)
	waitRunDone(t, svc, resp.RunID)

	msgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
	if err != nil || len(msgs) != 1 || !msgs[0].IsCarrier {
		t.Fatalf("expected 1 persisted is_carrier=true carrier row, got %+v err=%v", msgs, err)
	}
	carrierID := msgs[0].ID

	var uiMsgID, todoMsgID string
	for _, ev := range events {
		switch ev.Event {
		case protocol.SSEEventUIBlockAdded:
			raw, _ := json.Marshal(ev.Data)
			var p protocol.SSEUIBlockAddedPayload
			_ = json.Unmarshal(raw, &p)
			uiMsgID = p.MessageID
		case protocol.SSEEventTodoUpdated:
			raw, _ := json.Marshal(ev.Data)
			var p protocol.SSETodoUpdatedPayload
			_ = json.Unmarshal(raw, &p)
			todoMsgID = p.MessageID
		}
	}
	if uiMsgID == "" || uiMsgID != carrierID {
		t.Fatalf("P1-2 regression: SSE ui_block_added message_id=%q, want persisted carrier %q", uiMsgID, carrierID)
	}
	if todoMsgID == "" || todoMsgID != carrierID {
		t.Fatalf("P1-2 regression: SSE todo_updated message_id=%q, want persisted carrier %q", todoMsgID, carrierID)
	}
}

func TestV211_P1_4_RetryMessageSingleBubbleStoppedAndFailedSurviveCacheClearAndEmitChangeSeq(t *testing.T) {
	t.Run("single_bubble_stopped_survives_restart_and_normal_completed_stays_400", func(t *testing.T) {
		step2Started := make(chan struct{}, 1)
		var callNum atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if lastMsgIsSendMessageResult(req) && callNum.Load() >= 3 {
				return llm.FakeStreamStep{}
			}
			switch callNum.Add(1) {
			case 1:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{sendMsgCall("sm-1", "第一条气泡已发出", "")},
					Usage:     llm.TokenUsage{InputTokens: 30, OutputTokens: 10},
				}
			case 2:
				select {
				case step2Started <- struct{}{}:
				default:
				}
				return llm.FakeStreamStep{WaitOnCancel: true}
			default:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{sendMsgCall("sm-retry", "重试后的完整回复", "")},
					Usage:     llm.TokenUsage{InputTokens: 40, OutputTokens: 15},
				}
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()

		r1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "中断后重启重试",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		select {
		case <-step2Started:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for step 2")
		}
		if _, err := svc.StopRun(ctx, "user-1", r1.RunID); err != nil {
			t.Fatalf("StopRun: %v", err)
		}
		waitRunDone(t, svc, r1.RunID)

		// Verify DB bubble is completed visually yet durably records TurnOutcome="stopped".
		preBubbles, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
		if err != nil || len(preBubbles) != 1 || preBubbles[0].Status != protocol.MessageStatusCompleted || preBubbles[0].TurnOutcome != string(protocol.MessageStatusStopped) {
			t.Fatalf("expected 1 completed bubble with TurnOutcome=stopped, got %+v err=%v", preBubbles, err)
		}

		// Simulate server restart / Redis TTL expiry by clearing in-memory runs & replacing cache.
		svc.runsMu.Lock()
		svc.runs = make(map[string]*runState)
		svc.runsMu.Unlock()
		svc.cache = realtime.NewMemoryStateCache()

		sub, err := svc.bus.Subscribe(ctx, realtime.UserEventsChannel("user-1"))
		if err != nil {
			t.Fatalf("Subscribe user events: %v", err)
		}
		defer sub.Close()

		// Retry by userMsgID MUST succeed even after restart/TTL clear!
		retryResp, err := svc.RetryMessage(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
		if err != nil {
			t.Fatalf("P1-4 regression: RetryMessage(userMsgID) failed after cache/run clear: %v", err)
		}
		if len(retryResp.SupersededMessageIDs) != 1 || retryResp.SupersededMessageIDs[0] != preBubbles[0].ID {
			t.Fatalf("expected bubble %s superseded, got %v", preBubbles[0].ID, retryResp.SupersededMessageIDs)
		}
		waitRunDone(t, svc, retryResp.RunID)

		// P2-8: Verify superseded UserEventMessageCreated carried ChangeSeq > 0!
		sawSupersededWithSeq := false
		deadline := time.After(2 * time.Second)
		for !sawSupersededWithSeq {
			select {
			case raw := <-sub.Messages():
				var env protocol.UserEventEnvelope
				if err := json.Unmarshal(raw, &env); err != nil {
					continue
				}
				if env.Event == protocol.UserEventMessageCreated {
					b, _ := json.Marshal(env.Data)
					var d protocol.MessageCreatedEventData
					_ = json.Unmarshal(b, &d)
					if d.Message.ID == preBubbles[0].ID && d.Message.Status == protocol.MessageStatusSuperseded {
						if env.ChangeSeq <= 0 {
							t.Fatalf("P2-8 regression: superseded UserEventMessageCreated missing ChangeSeq, got %d", env.ChangeSeq)
						}
						sawSupersededWithSeq = true
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for superseded UserEventMessageCreated with ChangeSeq")
			}
		}

		// Now that the retry completed normally (TurnOutcome="completed"), retrying by userMsgID MUST still return 400!
		if _, err := svc.RetryMessage(ctx, "user-1", bot1.ID, r1.UserMessage.ID); err == nil {
			t.Fatalf("expected 400 rejecting retry of normally completed 1-bubble turn by userMsgID")
		}
	})

	t.Run("single_bubble_failed_survives_restart_cache_clear", func(t *testing.T) {
		var callNum atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if lastMsgIsSendMessageResult(req) && callNum.Load() >= 3 {
				return llm.FakeStreamStep{}
			}
			switch callNum.Add(1) {
			case 1:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{sendMsgCall("sm-fail-1", "半途失败前的气泡", "")},
					Usage:     llm.TokenUsage{InputTokens: 30, OutputTokens: 10},
				}
			case 2:
				return llm.FakeStreamStep{Err: errors.New("upstream 502 mid-turn")}
			default:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{sendMsgCall("sm-fail-retry", "失败重启后重试成功", "")},
					Usage:     llm.TokenUsage{InputTokens: 40, OutputTokens: 10},
				}
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()

		r1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "半途失败后重启重试",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		waitRunDone(t, svc, r1.RunID)

		preBubbles, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
		if err != nil || len(preBubbles) != 1 || preBubbles[0].TurnOutcome != string(protocol.MessageStatusFailed) {
			t.Fatalf("expected 1 bubble with TurnOutcome=failed, got %+v err=%v", preBubbles, err)
		}

		// Simulate restart / TTL clear.
		svc.runsMu.Lock()
		svc.runs = make(map[string]*runState)
		svc.runsMu.Unlock()
		svc.cache = realtime.NewMemoryStateCache()

		retryResp, err := svc.RetryMessage(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
		if err != nil {
			t.Fatalf("P1-4 regression: RetryMessage(userMsgID) on failed 1-bubble turn failed after cache clear: %v", err)
		}
		waitRunDone(t, svc, retryResp.RunID)

		list, err := svc.ListMessages(ctx, "user-1", bot1.ID, nil, nil, nil, 20)
		if err != nil || len(list.Messages) != 2 || list.Messages[1].Content != "失败重启后重试成功" {
			t.Fatalf("expected clean retried reply, got %+v err=%v", list.Messages, err)
		}
	})
}

func TestV211_P1_4_RetryMessageConcurrentWithSendMessageRace(t *testing.T) {
	for iter := 0; iter < 5; iter++ {
		var callNum atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if lastMsgIsSendMessageResult(req) {
				return llm.FakeStreamStep{}
			}
			if callNum.Add(1) == 1 {
				return llm.FakeStreamStep{Err: errors.New("initial failure")}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{sendMsgCall("sm-ok", "并发胜出回复", "")},
				Usage:     llm.TokenUsage{InputTokens: 20, OutputTokens: 10},
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()

		r1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "首条失败消息",
		})
		if err != nil {
			t.Fatalf("SendMessage initial: %v", err)
		}
		waitRunDone(t, svc, r1.RunID)

		start := make(chan struct{})
		var (
			wg        sync.WaitGroup
			retryResp protocol.SendMessageResponse
			retryErr  error
			sendResp  protocol.SendMessageResponse
			sendErr   error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			retryResp, retryErr = svc.RetryMessage(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
		}()
		go func() {
			defer wg.Done()
			<-start
			sendResp, sendErr = svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
				ClientMsgID: uuid.NewString(),
				Content:     "并发新消息",
			})
		}()
		close(start)
		wg.Wait()

		if retryErr == nil && sendErr == nil {
			t.Fatalf("P1-4 TOCTOU regression (iter %d): BOTH RetryMessage and SendMessage succeeded concurrently!", iter)
		}
		if retryErr != nil && sendErr != nil {
			t.Fatalf("expected exactly one of RetryMessage/SendMessage to win, got retryErr=%v sendErr=%v", retryErr, sendErr)
		}
		if retryErr == nil {
			waitRunDone(t, svc, retryResp.RunID)
		}
		if sendErr == nil {
			waitRunDone(t, svc, sendResp.RunID)
			// Verify no older message was wrongly superseded after the newer user message arrived.
			msgs, _, _, err := st.ListMessages(ctx, store.MessageListFilter{UserID: "user-1", BotID: bot1.ID, Limit: 20})
			if err != nil || len(msgs) < 2 {
				t.Fatalf("unexpected messages after SendMessage win: %+v err=%v", msgs, err)
			}
		}
	}
}

func TestV211_P2_5_ApprovalResumeIncrementalArtifactsNoDuplication(t *testing.T) {
	var calls atomic.Int32
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if lastMsgIsSendMessageResult(req) && calls.Load() >= 4 {
			return llm.FakeStreamStep{}
		}
		switch calls.Add(1) {
		case 1:
			// Pre-pause artifacts: ui_chart(pre -> citation+chart), todo_write(pre), and Bubble #1.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "tc-cite-pre", Name: "ui_chart", Arguments: json.RawMessage(`{"tag":"pre"}`)},
					{ID: "tc-todo-pre", Name: "todo_write", Arguments: json.RawMessage(`{}`)},
					sendMsgCall("sm-b1", "已收集初步信息，请确认写入。", ""),
				},
				Usage: llm.TokenUsage{InputTokens: 50, OutputTokens: 20},
			}
		case 2:
			// Trigger approval pause on Bubble #1.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "tc-write", Name: "p23_write", Arguments: json.RawMessage(`{}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 60, OutputTokens: 15},
			}
		case 3:
			// Post-resume incremental artifacts: ui_chart(post -> citation+chart).
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "tc-cite-post", Name: "ui_chart", Arguments: json.RawMessage(`{"tag":"post"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 70, OutputTokens: 20},
			}
		default:
			// Deliver Bubble #2.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					sendMsgCall("sm-b2", "写入及后续检查全部完成！", ""),
				},
				Usage: llm.TokenUsage{InputTokens: 80, OutputTokens: 15},
			}
		}
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	ctx := context.Background()
	execCh := make(chan string, 1)
	svc.RegisterToolProvider(&p12ArtifactToolProvider{})
	svc.RegisterToolProvider(&p23ApprovalToolProvider{executed: execCh})
	svc.SetApprovedToolExecutor(&p23ApprovedExecutor{executed: execCh})

	r1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
		ClientMsgID: uuid.NewString(),
		Content:     "检查并执行写入",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitRunDone(t, svc, r1.RunID)

	pending := protocol.ToolApprovalPending
	approvals, err := st.ListToolApprovalsByBot(ctx, "user-1", bot1.ID, &pending)
	if err != nil || len(approvals) != 1 {
		t.Fatalf("expected 1 pending approval, got %d err=%v", len(approvals), err)
	}
	if _, err := svc.ApproveToolApproval(ctx, "user-1", "sess-1", approvals[0].ID); err != nil {
		t.Fatalf("ApproveToolApproval: %v", err)
	}
	select {
	case <-execCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for approved tool execution")
	}

	var bubbles []store.Message
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		bubbles, _ = st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
		if len(bubbles) == 2 && bubbles[1].Status == protocol.MessageStatusCompleted && len(bubbles[1].UIBlocks) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(bubbles) != 2 {
		t.Fatalf("expected 2 bubbles after resume, got %d", len(bubbles))
	}
	b1, b2 := bubbles[0], bubbles[1]

	// Bubble #1 retains ONLY pre-pause artifacts; citations are no longer persisted.
	if len(b1.Citations) != 0 {
		t.Fatalf("expected Bubble #1 to persist no citations, got %+v", b1.Citations)
	}
	if len(b1.UIBlocks) != 1 {
		t.Fatalf("expected Bubble #1 to retain 1 pre-pause UIBlock, got %d (%+v)", len(b1.UIBlocks), b1.UIBlocks)
	}
	if len(b1.TodoItems) != 1 {
		t.Fatalf("expected Bubble #1 to retain pre-pause TodoItems, got %+v", b1.TodoItems)
	}

	// Bubble #2 MUST contain ONLY post-resume incremental artifacts (zero duplication of Bubble #1)!
	if len(b2.Citations) != 0 {
		t.Fatalf("expected Bubble #2 to persist no citations, got %+v", b2.Citations)
	}
	for _, tr := range b2.ToolTraces {
		if tr.CallID == "tc-cite-pre" {
			t.Fatalf("P2-5 regression: Bubble #2 duplicated pre-pause ToolTrace tc-cite-pre: %+v", b2.ToolTraces)
		}
	}
	if len(b2.UIBlocks) != 1 || b2.UIBlocks[0].BlockID == b1.UIBlocks[0].BlockID {
		t.Fatalf("P2-5 regression: Bubble #2 must contain only 1 new UIBlock distinct from Bubble #1, got b1=%+v b2=%+v", b1.UIBlocks, b2.UIBlocks)
	}
	if len(b2.TodoItems) != 0 {
		t.Fatalf("P2-5 regression: Bubble #2 duplicated unchanged pre-pause TodoItems: %+v", b2.TodoItems)
	}
}

func sendMsgCallFinal(id, content string, final bool, notifSummary string) llm.ToolCall {
	payload := map[string]any{
		"content": content,
		"final":   final,
	}
	if notifSummary != "" {
		payload["notification_summary"] = notifSummary
	}
	raw, _ := json.Marshal(payload)
	return llm.ToolCall{
		ID:        id,
		Name:      agent.ToolNameSendMessage,
		Arguments: raw,
	}
}

func TestV2111_FinalShortCircuit_SingleStepAndHousekeepingE2E(t *testing.T) {
	t.Run("single_step_final_true_completes_in_one_llm_call", func(t *testing.T) {
		var llmCalls atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
			n := llmCalls.Add(1)
			if n == 1 {
				return llm.FakeStreamStep{
					Chunks: []string{"<fairy_status>整理回复</fairy_status>HIDDEN"},
					ToolCalls: []llm.ToolCall{
						sendMsgCallFinal("sm-final-1", "你好，一条消息直接结束！", true, "直接问候回复"),
					},
					Usage: llm.TokenUsage{InputTokens: 180, OutputTokens: 25},
				}
			}
			t.Errorf("unexpected trailing LLM call #%d after final=true", n)
			return llm.FakeStreamStep{}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()
		resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "你好呀",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		events := collectRunSSE(t, svc, resp.RunID)
		waitRunDone(t, svc, resp.RunID)

		if llmCalls.Load() != 1 {
			t.Fatalf("expected strictly 1 LLM call, got %d", llmCalls.Load())
		}
		var bubblePayload *protocol.SSEMessageBubblePayload
		var donePayload *protocol.SSEDonePayload
		sawUsage := false
		for _, ev := range events {
			switch ev.Event {
			case protocol.SSEEventMessageBubble:
				raw, _ := json.Marshal(ev.Data)
				var p protocol.SSEMessageBubblePayload
				_ = json.Unmarshal(raw, &p)
				bubblePayload = &p
			case protocol.SSEEventUsage:
				sawUsage = true
			case protocol.SSEEventDone:
				raw, _ := json.Marshal(ev.Data)
				var p protocol.SSEDonePayload
				_ = json.Unmarshal(raw, &p)
				donePayload = &p
			}
		}
		if bubblePayload == nil || bubblePayload.HasMoreToolWork || bubblePayload.Message.Content != "你好，一条消息直接结束！" {
			t.Fatalf("unexpected bubble payload: %+v", bubblePayload)
		}
		if !sawUsage {
			t.Fatalf("expected SSEEventUsage emitted on short-circuit turn")
		}
		if donePayload == nil || donePayload.BubbleCount != 1 || len(donePayload.Messages) != 1 {
			t.Fatalf("unexpected done payload: %+v", donePayload)
		}
		msgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
		if err != nil || len(msgs) != 1 || msgs[0].Status != protocol.MessageStatusCompleted || msgs[0].TurnOutcome != string(protocol.MessageStatusCompleted) {
			t.Fatalf("unexpected persisted bubble: %+v err=%v", msgs, err)
		}
		seg, err := st.GetOpenTopicSegment(ctx, "user-1", bot1.ID)
		if err != nil || seg == nil || seg.LastPromptInputTokens != 180 {
			t.Fatalf("expected topic segment LastPromptInputTokens=180, got seg=%+v err=%v", seg, err)
		}
	})

	t.Run("parallel_housekeeping_todo_and_memory_short_circuits_with_HasMoreToolWork_false", func(t *testing.T) {
		memArgs, _ := json.Marshal(map[string]any{
			"scope":   "global",
			"content": "User likes dark roast coffee",
		})
		var llmCalls atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
			n := llmCalls.Add(1)
			if n == 1 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{
						sendMsgCallFinal("sm-hk", "记住了，你喜欢深烘咖啡，我也把清单更新好了。", true, ""),
						{ID: "mem-hk", Name: "memory_upsert", Arguments: memArgs},
						{ID: "todo-hk", Name: "todo_write", Arguments: json.RawMessage(`{}`)},
					},
					Usage: llm.TokenUsage{InputTokens: 200, OutputTokens: 30},
				}
			}
			t.Errorf("unexpected trailing LLM call #%d after silent housekeeping short-circuit", n)
			return llm.FakeStreamStep{}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		svc.RegisterToolProvider(&p12ArtifactToolProvider{})
		ctx := context.Background()
		resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "记住我喜欢深烘咖啡并更新待办",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		events := collectRunSSE(t, svc, resp.RunID)
		waitRunDone(t, svc, resp.RunID)

		if llmCalls.Load() != 1 {
			t.Fatalf("expected strictly 1 LLM call for silent housekeeping parallel batch, got %d", llmCalls.Load())
		}
		var bubblePayload *protocol.SSEMessageBubblePayload
		for _, ev := range events {
			if ev.Event == protocol.SSEEventMessageBubble {
				raw, _ := json.Marshal(ev.Data)
				var p protocol.SSEMessageBubblePayload
				_ = json.Unmarshal(raw, &p)
				bubblePayload = &p
			}
		}
		if bubblePayload == nil || bubblePayload.HasMoreToolWork {
			t.Fatalf("expected HasMoreToolWork=false for candidate housekeeping short-circuit, got %+v", bubblePayload)
		}
		msgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
		if err != nil || len(msgs) != 1 || len(msgs[0].TodoItems) != 1 || len(msgs[0].MemoryEvents) == 0 {
			t.Fatalf("expected TodoItems and MemoryEvents persisted on bubble, got %+v err=%v", msgs, err)
		}
	})
}

func TestV2111_FinalShortCircuit_KVCacheHistoryParityWithLegacyTwoStep(t *testing.T) {
	fixedNow := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)
	runTwoTurnScenario := func(t *testing.T, useFinalShortCircuit bool) (turn1LLMCalls int32, turn2MessagesJSON string, persistedStepsJSON string) {
		t.Helper()
		var turn atomic.Int32
		var t1Calls atomic.Int32
		var capturedTurn2Msgs []llm.ChatMessage

		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			if turn.Load() == 1 {
				c := t1Calls.Add(1)
				switch c {
				case 1:
					return llm.FakeStreamStep{
						ToolCalls: []llm.ToolCall{
							sendMsgCallFinal("sm-1", "好的，我先记一下项目信息。", false, ""),
							{ID: "todo-1", Name: "todo_write", Arguments: json.RawMessage(`{}`)},
						},
						Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 20},
					}
				case 2:
					return llm.FakeStreamStep{
						ToolCalls: []llm.ToolCall{
							sendMsgCallFinal("sm-2", "已记好项目 Orion，随时可以继续。", useFinalShortCircuit, ""),
						},
						Usage: llm.TokenUsage{InputTokens: 140, OutputTokens: 20},
					}
				default:
					if useFinalShortCircuit {
						t.Errorf("unexpected 3rd call in short-circuit run")
					}
					return llm.FakeStreamStep{
						Usage: llm.TokenUsage{InputTokens: 160, OutputTokens: 5},
					}
				}
			}
			// Turn 2: capture assembled history messages and short-circuit immediately.
			if len(capturedTurn2Msgs) == 0 {
				capturedTurn2Msgs = append([]llm.ChatMessage(nil), req.Messages...)
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					sendMsgCallFinal("sm-t2", "收到第二轮。", true, ""),
				},
				Usage: llm.TokenUsage{InputTokens: 200, OutputTokens: 10},
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		svc.SetNowFunc(func() time.Time { return fixedNow })
		svc.RegisterToolProvider(&p12ArtifactToolProvider{})
		ctx := context.Background()

		turn.Store(1)
		r1, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "记住我在跟进 Orion 项目",
		})
		if err != nil {
			t.Fatalf("SendMessage turn 1: %v", err)
		}
		waitRunDone(t, svc, r1.RunID)

		// Inspect persisted tool steps after filterSendMessageToolSteps.
		t1Msgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, r1.UserMessage.ID)
		if err != nil || len(t1Msgs) != 2 {
			t.Fatalf("expected 2 turn-1 assistant bubbles, got %d err=%v", len(t1Msgs), err)
		}
		var normalizedSteps []map[string]any
		for _, m := range t1Msgs {
			stepsMap, err := st.ListMessageToolStepsByAssistantIDs(ctx, "user-1", bot1.ID, []string{m.ID})
			if err != nil {
				t.Fatalf("ListMessageToolStepsByAssistantIDs: %v", err)
			}
			for _, s := range stepsMap[m.ID] {
				normalizedSteps = append(normalizedSteps, map[string]any{
					"step_index":   s.StepIndex,
					"tool_calls":   s.ToolCalls,
					"tool_results": s.ToolResults,
				})
			}
		}
		stepsRaw, _ := json.Marshal(normalizedSteps)

		turn.Store(2)
		r2, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "继续聊 Orion",
		})
		if err != nil {
			t.Fatalf("SendMessage turn 2: %v", err)
		}
		waitRunDone(t, svc, r2.RunID)

		// Strip timestamps/dynamic turn-context wrappers only if needed; check identical role/content/tool sequence.
		type msgSig struct {
			Role      llm.Role       `json:"role"`
			Content   string         `json:"content"`
			ToolCalls []llm.ToolCall `json:"tool_calls,omitempty"`
			ToolName  string         `json:"tool_name,omitempty"`
			CallID    string         `json:"call_id,omitempty"`
		}
		// Compare all history messages prior to the final live user turn (which contains dynamic current time).
		if len(capturedTurn2Msgs) < 2 {
			t.Fatalf("expected assembled history + current user message, got %d", len(capturedTurn2Msgs))
		}
		hist := capturedTurn2Msgs[:len(capturedTurn2Msgs)-1]
		sigs := make([]msgSig, 0, len(hist))
		for _, m := range hist {
			s := msgSig{Role: m.Role, Content: m.Content, ToolCalls: m.ToolCalls}
			if m.ToolResult != nil {
				s.ToolName = m.ToolResult.Name
				s.CallID = m.ToolResult.CallID
			}
			sigs = append(sigs, s)
		}
		histRaw, _ := json.Marshal(sigs)
		return t1Calls.Load(), string(histRaw), string(stepsRaw)
	}

	scCalls, scHist, scSteps := runTwoTurnScenario(t, true)
	legacyCalls, legacyHist, legacySteps := runTwoTurnScenario(t, false)

	if scCalls != 2 || legacyCalls != 3 {
		t.Fatalf("expected short-circuit calls=2 and legacy calls=3, got sc=%d legacy=%d", scCalls, legacyCalls)
	}
	if scSteps != legacySteps {
		t.Fatalf("persisted filtered tool steps diverged:\nshort-circuit: %s\nlegacy:        %s", scSteps, legacySteps)
	}
	if strings.Contains(scSteps, agent.ToolNameSendMessage) {
		t.Fatalf("send_message leaked into persisted tool steps: %s", scSteps)
	}
	if scHist != legacyHist {
		t.Fatalf("next-turn KV cache history prefix diverged:\nshort-circuit: %s\nlegacy:        %s", scHist, legacyHist)
	}
}

func TestV2111_R2_ReverseOrderHousekeepingAndApprovalCoexistenceE2E(t *testing.T) {
	t.Run("reverse_order_memory_upsert_then_send_message_final_true_short_circuits", func(t *testing.T) {
		memArgs, _ := json.Marshal(map[string]any{
			"scope":   "global",
			"content": "User prefers morning briefings",
		})
		var llmCalls atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
			n := llmCalls.Add(1)
			if n == 1 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{
						{ID: "mem-rev-0", Name: "memory_upsert", Arguments: memArgs},
						sendMsgCallFinal("sm-rev-1", "好的，已记住你偏好晨间简报。", true, "已记下偏好"),
					},
					Usage: llm.TokenUsage{InputTokens: 160, OutputTokens: 25},
				}
			}
			t.Errorf("unexpected trailing LLM call #%d on reverse-order housekeeping short-circuit", n)
			return llm.FakeStreamStep{}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		ctx := context.Background()
		resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "记住我喜欢晨间简报",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		events := collectRunSSE(t, svc, resp.RunID)
		waitRunDone(t, svc, resp.RunID)

		if llmCalls.Load() != 1 {
			t.Fatalf("expected strictly 1 LLM call, got %d", llmCalls.Load())
		}
		var bubblePayload *protocol.SSEMessageBubblePayload
		for _, ev := range events {
			if ev.Event == protocol.SSEEventMessageBubble {
				raw, _ := json.Marshal(ev.Data)
				var p protocol.SSEMessageBubblePayload
				_ = json.Unmarshal(raw, &p)
				bubblePayload = &p
			}
		}
		if bubblePayload == nil || bubblePayload.HasMoreToolWork {
			t.Fatalf("expected HasMoreToolWork=false on reverse-order housekeeping short-circuit, got %+v", bubblePayload)
		}
		msgs, err := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, resp.UserMessage.ID)
		if err != nil || len(msgs) != 1 || len(msgs[0].MemoryEvents) == 0 {
			t.Fatalf("expected persisted bubble with MemoryEvents, got %+v err=%v", msgs, err)
		}
		stepsMap, err := st.ListMessageToolStepsByAssistantIDs(ctx, "user-1", bot1.ID, []string{msgs[0].ID})
		if err != nil || len(stepsMap[msgs[0].ID]) != 1 || len(stepsMap[msgs[0].ID][0].ToolResults) != 1 || stepsMap[msgs[0].ID][0].ToolResults[0].ToolCallID != "mem-rev-0" {
			t.Fatalf("expected filtered tool step retaining only mem-rev-0, got %+v err=%v", stepsMap, err)
		}
	})

	t.Run("send_message_final_true_with_approval_tool_pauses_and_sets_HasMoreToolWork_true", func(t *testing.T) {
		var llmCalls atomic.Int32
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
			if llmCalls.Add(1) == 1 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{
						sendMsgCallFinal("sm-pre-app", "请确认执行写入操作。", true, ""),
						{ID: "tc-app-write", Name: "p23_write", Arguments: json.RawMessage(`{}`)},
					},
					Usage: llm.TokenUsage{InputTokens: 90, OutputTokens: 20},
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					sendMsgCallFinal("sm-post-app", "写入已完成。", true, ""),
				},
				Usage: llm.TokenUsage{InputTokens: 120, OutputTokens: 15},
			}
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		execCh := make(chan string, 1)
		svc.RegisterToolProvider(&p23ApprovalToolProvider{executed: execCh})
		svc.SetApprovedToolExecutor(&p23ApprovedExecutor{executed: execCh})
		ctx := context.Background()

		resp, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{
			ClientMsgID: uuid.NewString(),
			Content:     "执行写入并确认",
		})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		events := collectRunSSE(t, svc, resp.RunID)
		waitRunDone(t, svc, resp.RunID)

		var bubblePayload *protocol.SSEMessageBubblePayload
		sawApproval := false
		for _, ev := range events {
			if ev.Event == protocol.SSEEventMessageBubble {
				raw, _ := json.Marshal(ev.Data)
				var p protocol.SSEMessageBubblePayload
				_ = json.Unmarshal(raw, &p)
				bubblePayload = &p
			}
			if ev.Event == protocol.SSEEventApprovalRequired {
				sawApproval = true
			}
		}
		if bubblePayload == nil || !bubblePayload.HasMoreToolWork || !sawApproval {
			t.Fatalf("expected HasMoreToolWork=true and approval pause without short-circuit, got bubble=%+v sawApproval=%v", bubblePayload, sawApproval)
		}
		pending := protocol.ToolApprovalPending
		approvals, err := st.ListToolApprovalsByBot(ctx, "user-1", bot1.ID, &pending)
		if err != nil || len(approvals) != 1 {
			t.Fatalf("expected 1 pending approval, got %d err=%v", len(approvals), err)
		}
	})
}
