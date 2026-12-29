package app_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/shared/protocol"
)

// openLiveSSE opens GET /v1/runs/{runID}/stream and waits until 200 OK headers are flushed
// (guaranteeing the server-side subscriber is registered before the caller unblocks the LLM).
func openLiveSSE(t *testing.T, baseURL, token, runID string) <-chan []protocol.SSEEnvelope {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/v1/runs/"+runID+"/stream", nil)
	if err != nil {
		t.Fatalf("new sse req: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open live sse %s: %v", runID, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("live sse status %d", resp.StatusCode)
	}

	done := make(chan []protocol.SSEEnvelope, 1)
	go func() {
		defer resp.Body.Close()
		var events []protocol.SSEEnvelope
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var env protocol.SSEEnvelope
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &env); err == nil {
					events = append(events, env)
				}
			}
		}
		done <- events
	}()
	return done
}

func TestV241_E2E_ShimmerStatus_NoEmptyBubble_Fallback_Silence_AndReadOnlyZeroTraces(t *testing.T) {
	mockWeb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{
					"title":   "上海天气预报",
					"url":     "https://weather.example.test/shanghai",
					"content": "上海今日晴，气温 18~25°C。",
				},
			},
		})
	}))
	t.Cleanup(mockWeb.Close)

	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()

	var (
		gateMu           sync.Mutex
		gateCh           = make(chan struct{})
		sawStatusPrompt  atomic.Bool
		turn2SawTagInCtx atomic.Bool
		mainStep         atomic.Int32
	)
	resetGate := func() chan struct{} {
		gateMu.Lock()
		defer gateMu.Unlock()
		ch := make(chan struct{})
		gateCh = ch
		return ch
	}
	waitGate := func() {
		gateMu.Lock()
		ch := gateCh
		gateMu.Unlock()
		<-ch
	}

	var oauthApps mockOAuthApps
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "memory extractor") {
			return llm.FakeStreamStep{Chunks: []string{`[]`}}
		}
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "fast tool router") {
			return llm.FakeStreamStep{Chunks: []string{`{"tool_ids":["schedule_create","` + oauthApps.MailSendTool + `"]}`}}
		}
		if strings.Contains(req.SystemPrefix, "[实时状态提示协议") && strings.Contains(req.SystemPrefix, "<fairy_status>") {
			sawStatusPrompt.Store(true)
		}

		step := mainStep.Add(1)
		switch step {
		case 1:
			// Turn 1 Step 1: waits for live SSE subscriber, emits split <fairy_status> + web_search.
			waitGate()
			return llm.FakeStreamStep{
				Chunks: []string{"  \n", "<", "fai", "ry_status>正在查询上海天气", "</", "fairy_status>\n  "},
				ToolCalls: []llm.ToolCall{
					{ID: "ws-t1", Name: "web_search", Arguments: json.RawMessage(`{"query":"上海天气"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 120, OutputTokens: 20},
			}
		case 2:
			// Turn 1 Step 2: emits second <fairy_status> + leading whitespace + real visible body.
			return llm.FakeStreamStep{
				Chunks: []string{"<fairy_status>正在整理结果</fairy_status>\n\n", "今天上海晴，", "25°C。"},
				Usage:  llm.TokenUsage{InputTokens: 200, OutputTokens: 30},
			}
		case 3:
			// Turn 2 Step 1: verify prior turn history contains ZERO <fairy_status> leakage;
			// invoke web_search (normal + sensitive), memory_search, memory_upsert, memory_forget,
			// and load schedule_create via tool_search WITHOUT emitting <fairy_status> (triggers semantic fallbacks!).
			waitGate()
			for _, m := range req.Messages {
				if strings.Contains(m.Content, "fairy_status") {
					turn2SawTagInCtx.Store(true)
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{ID: "ws-fb1", Name: "web_search", Arguments: json.RawMessage(`{"query":"上海天气"}`)},
					{ID: "ws-fb2", Name: "web_search", Arguments: json.RawMessage(`{"query":"Bearer sk-secret1234567890"}`)},
					{ID: "ms-fb", Name: "memory_search", Arguments: json.RawMessage(`{"query":"天气"}`)},
					{ID: "mu-silent", Name: "memory_upsert", Arguments: json.RawMessage(`{"scope":"global","content":"User lives in Shanghai"}`)},
					{ID: "mf-silent", Name: "memory_forget", Arguments: json.RawMessage(`{"scope":"global","query":"old_temp_fact"}`)},
					{ID: "ts-sched", Name: "tool_search", Arguments: json.RawMessage(`{"query":"创建定时提醒 发邮件"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 220, OutputTokens: 50},
			}
		case 4:
			// Turn 2 Step 2: call schedule_create (receipt write tool, no approval card) -> persists in tool_traces!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:   "sc-receipt",
						Name: "schedule_create",
						Arguments: json.RawMessage(`{
							"title":"每天提醒看天气",
							"instruction":"查上海天气",
							"kind":"daily",
							"time_of_day":"08:00",
							"timezone":"Asia/Shanghai"
						}`),
					},
				},
				Usage: llm.TokenUsage{InputTokens: 260, OutputTokens: 30},
			}
		case 5:
			return llm.FakeStreamStep{
				Chunks: []string{"已设置每天提醒，并记下你的偏好。"},
				Usage:  llm.TokenUsage{InputTokens: 280, OutputTokens: 20},
			}
		case 6:
			// Turn 3 Step 1: emit <fairy_status> + call mail send tool.
			// If topic switched, mail send tool may self-heal first; handle cleanly in case 7.
			waitGate()
			return llm.FakeStreamStep{
				Chunks: []string{"<fairy_status>正在准备发邮件</fairy_status>"},
				ToolCalls: []llm.ToolCall{
					{ID: "gm-ap", Name: oauthApps.MailSendTool, Arguments: json.RawMessage(`{"to":"bob@example.com","subject":"天气","body":"今天晴"}`)},
				},
				Usage: llm.TokenUsage{InputTokens: 200, OutputTokens: 30},
			}
		case 7:
			// If case 6 self-healed mail send tool due to topic switch, re-invoke it now.
			if len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].ToolResult != nil &&
				strings.Contains(req.Messages[len(req.Messages)-1].ToolResult.Content, `"self_healed":true`) {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{
						{ID: "gm-ap-2", Name: oauthApps.MailSendTool, Arguments: json.RawMessage(`{"to":"bob@example.com","subject":"天气","body":"今天晴"}`)},
					},
					Usage: llm.TokenUsage{InputTokens: 210, OutputTokens: 25},
				}
			}
			waitGate()
			return llm.FakeStreamStep{
				Chunks: []string{"邮件已成功发送给 Bob。"},
				Usage:  llm.TokenUsage{InputTokens: 240, OutputTokens: 20},
			}
		case 8:
			// Turn 3 approval resume step (after self-heal + approval pause).
			if len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].ToolResult != nil {
				waitGate()
				return llm.FakeStreamStep{
					Chunks: []string{"邮件已成功发送给 Bob。"},
					Usage:  llm.TokenUsage{InputTokens: 240, OutputTokens: 20},
				}
			}
			// Turn 4 Step 1: emit ONLY <fairy_status> + whitespace + read tool call (no visible body).
			waitGate()
			return llm.FakeStreamStep{
				Chunks:    []string{"<fairy_status>正在思考问题</fairy_status>\n   "},
				ToolCalls: []llm.ToolCall{{ID: "ms-err", Name: "memory_search", Arguments: json.RawMessage(`{"query":"fail"}`)}},
			}
		default:
			// Turn 4: step 1 emits <fairy_status> + whitespace + tool call, step 2 fails with 0 visible body!
			if len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].ToolResult != nil &&
				req.Messages[len(req.Messages)-1].ToolResult.CallID == "ms-err" {
				return llm.FakeStreamStep{
					Err: errors.New("simulated upstream failure"),
				}
			}
			waitGate()
			return llm.FakeStreamStep{
				Chunks:    []string{"<fairy_status>正在思考问题</fairy_status>\n   "},
				ToolCalls: []llm.ToolCall{{ID: "ms-err", Name: "memory_search", Arguments: json.RawMessage(`{"query":"fail"}`)}},
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, up, mockWeb.Client(), mockWeb.Client())
	oauthApps = connectV24AOAuthApps(t, env, token, up)

	// Configure Tavily web_search pointing to mock server.
	resp, raw := env.doJSON(t, http.MethodPut, "/v1/admin/settings/web-search", token, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderTavily,
		BaseURL:        mockWeb.URL + "/search",
		APIKey:         "tvly-test-key-1234",
		TimeoutSeconds: 10,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT web-search status=%d body=%s", resp.StatusCode, string(raw))
	}

	// --- Turn 1: <fairy_status> live stripping + zero empty bubble + zero read-only tool_traces + citations kept ---
	g1 := resetGate()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "上海今天天气怎么样？",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	if send1.UserMessage.CreatedAt.IsZero() {
		t.Fatalf("expected non-zero RFC3339 CreatedAt on SendMessageResponse user message")
	}
	evts1Ch := openLiveSSE(t, env.server.URL, token, send1.RunID)
	close(g1)
	evts1 := <-evts1Ch

	if !sawStatusPrompt.Load() {
		t.Fatal("expected static <fairy_status> protocol guidance in SystemPrefix")
	}

	var (
		t1Statuses []protocol.SSEStatusPayload
		t1Visible  []string
		t1DoneMsg  *protocol.MessageDTO
	)
	for _, ev := range evts1 {
		b, _ := json.Marshal(ev.Data)
		switch ev.Event {
		case protocol.SSEEventStatus:
			var p protocol.SSEStatusPayload
			if err := json.Unmarshal(b, &p); err != nil {
				t.Fatalf("unmarshal status payload: %v", err)
			}
			if p.BotID != bot.ID {
				t.Fatalf("unexpected status ids: %+v", p)
			}
			t1Statuses = append(t1Statuses, p)
		case protocol.SSEEventDelta:
			var p protocol.SSEDeltaPayload
			_ = json.Unmarshal(b, &p)
			t1Visible = append(t1Visible, p.Text)
		case protocol.SSEEventMessageBubble:
			var p protocol.SSEMessageBubblePayload
			_ = json.Unmarshal(b, &p)
			t1Visible = append(t1Visible, p.Message.Content)
		case protocol.SSEEventDone:
			var p protocol.SSEDonePayload
			_ = json.Unmarshal(b, &p)
			cp := p.Message
			t1DoneMsg = &cp
		}
	}
	if len(t1Statuses) != 2 || t1Statuses[0].Text != "正在查询上海天气" || t1Statuses[1].Text != "正在整理结果" {
		t.Fatalf("expected 2 LLM status events [正在查询上海天气, 正在整理结果], got %+v", t1Statuses)
	}
	if len(t1Visible) == 0 || strings.TrimSpace(t1Visible[0]) == "" {
		t.Fatalf("expected first bubble/delta to be real visible body (no empty bubble), got %#v", t1Visible)
	}
	if joined := strings.Join(t1Visible, ""); joined != "今天上海晴，25°C。" {
		t.Fatalf("expected clean visible body without <fairy_status> or leading blanks, got %q", joined)
	}
	if t1DoneMsg == nil || t1DoneMsg.Content != "今天上海晴，25°C。" || t1DoneMsg.CreatedAt.IsZero() {
		t.Fatalf("unexpected done message: %+v", t1DoneMsg)
	}
	if len(t1DoneMsg.ToolTraces) != 0 {
		t.Fatalf("V2.4.1: read-only web_search must NOT persist in messages.tool_traces, got %+v", t1DoneMsg.ToolTraces)
	}
	if len(t1DoneMsg.Citations) != 1 || t1DoneMsg.Citations[0].URL != "https://weather.example.test/shanghai" {
		t.Fatalf("expected web_search citations preserved on done message, got %+v", t1DoneMsg.Citations)
	}

	// Reconnecting AFTER completion MUST NOT replay stale status events!
	replayEvts1 := readRunSSEEvents(t, env.server.URL, token, send1.RunID)
	for _, ev := range replayEvts1 {
		if ev.Event == protocol.SSEEventStatus {
			t.Fatalf("completed run SSE replay must NOT emit stale status event: %+v", ev)
		}
	}

	// --- Turn 2: Automatic semantic fallbacks + sensitive redaction + PM-1 silence + receipt trace kept ---
	g2 := resetGate()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "顺便帮我设个每天早上的天气提醒，记住我住上海",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 2 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts2Ch := openLiveSSE(t, env.server.URL, token, send2.RunID)
	close(g2)
	evts2 := <-evts2Ch

	if turn2SawTagInCtx.Load() {
		t.Fatal("<fairy_status> leaked into subsequent turn LLM context")
	}

	var t2StatusTexts []string
	for _, ev := range evts2 {
		b, _ := json.Marshal(ev.Data)
		if ev.Event == protocol.SSEEventStatus {
			var p protocol.SSEStatusPayload
			_ = json.Unmarshal(b, &p)
			t2StatusTexts = append(t2StatusTexts, p.Text)
		}
		if ev.Event == protocol.SSEEventToolStart || ev.Event == protocol.SSEEventToolEnd {
			var p struct {
				ToolName string `json:"tool_name"`
			}
			_ = json.Unmarshal(b, &p)
			if p.ToolName == "memory_upsert" || p.ToolName == "memory_forget" {
				t.Fatalf("PM-1 violation: %s emitted %s SSE event", p.ToolName, ev.Event)
			}
		}
	}
	// V2.11 AC #10: Backend emits ZERO hardcoded fallback statuses when LLM omits <fairy_status>.
	if len(t2StatusTexts) != 0 {
		t.Fatalf("V2.11 AC #10: expected 0 hardcoded fallback statuses when LLM omits <fairy_status>, got %v", t2StatusTexts)
	}

	// Verify DB message: ONLY write receipt (schedule_create) persisted in tool_traces; ZERO read-only rows; citations kept!
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=10", token, nil)
	msgs := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages
	var msg2 *protocol.MessageDTO
	for i := range msgs {
		if msgs[i].Role == protocol.MessageRoleAssistant && msgs[i].ParentUserMessageID != nil && *msgs[i].ParentUserMessageID == send2.UserMessage.ID {
			msg2 = &msgs[i]
			break
		}
	}
	if msg2 == nil {
		t.Fatal("turn 2 assistant message not found")
	}
	// V2.16: schedule_create is CapsuleModeHidden (0 receipt traces); instead a centered system_event row is persisted.
	if len(msg2.ToolTraces) != 0 {
		t.Fatalf("V2.16: expected 0 receipt traces for schedule_create in messages.tool_traces, got %+v", msg2.ToolTraces)
	}
	var sawScheduleCreatedEvent bool
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleSystemEvent && m.SystemEvent != nil && m.SystemEvent.Type == protocol.SystemEventScheduleChanged && m.SystemEvent.Action == protocol.ScheduleEventCreated {
			sawScheduleCreatedEvent = true
		}
	}
	if !sawScheduleCreatedEvent {
		t.Fatalf("V2.16: expected persisted schedule_changed created system_event message, got %+v", msgs)
	}
	if len(msg2.Citations) != 1 {
		t.Fatalf("expected web_search citation preserved in turn 2, got %+v", msg2.Citations)
	}

	// --- Turn 3: Approval handoff clears Shimmer (Text:"") before approval_required; approve resumes with "正在执行…" ---
	g3 := resetGate()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "把天气发邮件给 Bob",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 3 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send3 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts3Ch := openLiveSSE(t, env.server.URL, token, send3.RunID)
	close(g3)
	evts3 := <-evts3Ch

	var (
		t3StatusTexts []string
		approvalID    string
	)
	for _, ev := range evts3 {
		b, _ := json.Marshal(ev.Data)
		switch ev.Event {
		case protocol.SSEEventStatus:
			var p protocol.SSEStatusPayload
			_ = json.Unmarshal(b, &p)
			t3StatusTexts = append(t3StatusTexts, p.Text)
		case protocol.SSEEventApprovalRequired:
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			approvalID = p.ApprovalID
		}
	}
	if approvalID == "" {
		t.Fatalf("expected approval_required in turn 3, evts=%+v", evts3)
	}
	if len(t3StatusTexts) < 2 || t3StatusTexts[0] != "正在准备发邮件" || t3StatusTexts[len(t3StatusTexts)-1] != "" {
		t.Fatalf("expected status [正在准备发邮件, \"\"] before approval_required, got %#v", t3StatusTexts)
	}

	g3Resume := resetGate()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/approvals/"+approvalID+"/approve", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve turn 3 status=%d body=%s", resp.StatusCode, string(raw))
	}
	dec3 := decodeEnvelope[protocol.ApprovalDecisionResponse](t, raw).Data
	if dec3.RunID == "" {
		t.Fatal("expected resume run_id after approval")
	}
	evts3ResCh := openLiveSSE(t, env.server.URL, token, dec3.RunID)
	close(g3Resume)
	evts3Res := <-evts3ResCh

	// V2.11 AC #10: Resume SSE stream MUST NOT emit hardcoded "正在执行…" status; it completes cleanly.
	sawDone3Res := false
	for _, ev := range evts3Res {
		if ev.Event == protocol.SSEEventStatus {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEStatusPayload
			_ = json.Unmarshal(b, &p)
			if p.Text == "正在执行…" {
				t.Fatalf("V2.11 AC #10: resume SSE stream must not emit hardcoded 正在执行… status, got %+v", evts3Res)
			}
		}
		if ev.Event == protocol.SSEEventDone {
			sawDone3Res = true
		}
	}
	if !sawDone3Res {
		t.Fatalf("expected resume SSE stream to complete with done, got %+v", evts3Res)
	}

	// --- Turn 4: 0-body failure after <fairy_status> leaves zero delta and zero content pollution ---
	g4 := resetGate()
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{
		Content: "测试失败无污染",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 4 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send4 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	evts4Ch := openLiveSSE(t, env.server.URL, token, send4.RunID)
	close(g4)
	evts4 := <-evts4Ch

	var sawErr4, sawStatus4 bool
	for _, ev := range evts4 {
		switch ev.Event {
		case protocol.SSEEventDelta:
			t.Fatalf("expected ZERO delta events when stream fails before visible body, got %+v", ev)
		case protocol.SSEEventStatus:
			sawStatus4 = true
		case protocol.SSEEventError:
			sawErr4 = true
		}
	}
	if !sawStatus4 || !sawErr4 {
		t.Fatalf("expected status + error events in turn 4, sawStatus=%v sawErr=%v", sawStatus4, sawErr4)
	}
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=10", token, nil)
	msgs = decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages
	foundUser4 := false
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleAssistant && m.ParentUserMessageID != nil && *m.ParentUserMessageID == send4.UserMessage.ID {
			t.Fatalf("P1-6: expected 0 assistant rows for 0-body failed turn %s on reload, got %+v", send4.UserMessage.ID, m)
		}
		if m.ID == send4.UserMessage.ID {
			foundUser4 = true
		}
	}
	if !foundUser4 {
		t.Fatalf("expected turn 4 user message %s preserved for retry", send4.UserMessage.ID)
	}
}
