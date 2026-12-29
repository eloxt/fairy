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
