package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/scheduler"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func dialV24BClientWS(
	t *testing.T,
	baseURL string,
	token string,
	instanceID string,
	caps protocol.ClientCapabilitiesDTO,
) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsEndpoint := "ws" + strings.TrimPrefix(baseURL, "http") + "/v1/client-tools/ws"
	conn, _, err := websocket.Dial(ctx, wsEndpoint, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + token},
			protocol.HeaderFairyClientInstanceID: []string{instanceID},
		},
	})
	if err != nil {
		t.Fatalf("dial client ws (%s): %v", instanceID, err)
	}
	t.Cleanup(func() {
		_ = conn.Close(websocket.StatusNormalClosure, "test done")
	})

	helloRaw, _ := json.Marshal(protocol.WSHelloPayload{Capabilities: caps})
	helloEnv, _ := json.Marshal(protocol.WSClientEnvelope{
		Type:    protocol.WSMsgHello,
		Payload: helloRaw,
	})
	if err := conn.Write(ctx, websocket.MessageText, helloEnv); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read hello_ack: %v", err)
	}
	var ackEnv protocol.WSClientEnvelope
	if err := json.Unmarshal(raw, &ackEnv); err != nil || ackEnv.Type != protocol.WSMsgHelloAck {
		t.Fatalf("expected hello_ack, got %s (err=%v)", string(raw), err)
	}
	return conn
}

func doV24BJSONWithHeaders(t *testing.T, baseURL, method, path, token string, headers map[string]string, body any) (*http.Response, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, baseURL+path, r)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func fullClientCaps(mode protocol.ClientPermissionMode) protocol.ClientCapabilitiesDTO {
	return protocol.ClientCapabilitiesDTO{
		Platform:        "darwin",
		AppVersion:      "2.4.0",
		PermissionMode:  mode,
		AskUserQuestion: true,
		TodoWrite:       true,
		UIRich:          true,
		ScreenCapture:   true,
		ClipboardRead:   true,
		ClipboardWrite:  true,
		OpenResource:    true,
	}
}

func TestV24B_E2E_AlwaysLoadedCore8_AskUserQuestion_CAS_AndFreeTextConvergence(t *testing.T) {
	fp := llm.NewFakeProvider()
	var (
		stepMu            sync.Mutex
		stepCount         int
		firstTurnTools    []string
		resumedToolResult string
		convergedPrompt   string
	)

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		stepMu.Lock()
		stepCount++
		step := stepCount
		if step == 1 {
			for _, td := range req.Tools {
				firstTurnTools = append(firstTurnTools, td.Name)
			}
		}
		if step == 2 {
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.Name == "ask_user_question" {
					resumedToolResult = m.ToolResult.Content
				}
			}
		}
		if step == 4 {
			if len(req.Messages) > 0 {
				convergedPrompt = req.Messages[len(req.Messages)-1].CombinedText()
			}
		}
		stepMu.Unlock()

		u := llm.TokenUsage{InputTokens: 40, OutputTokens: 20}
		switch step {
		case 1:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:   "q_call_1",
					Name: "ask_user_question",
					Arguments: json.RawMessage(`{
						"questions": [
							{
								"id": "q1",
								"prompt": "优先导出哪种格式？",
								"multi_select": false,
								"options": [
									{"id": "pdf", "label": "PDF 报告", "description": "适合打印和分享", "recommended": true},
									{"id": "md", "label": "Markdown 文档"}
								]
							},
							{
								"id": "q2",
								"prompt": "需要包含哪些模块？",
								"multi_select": true,
								"options": [
									{"id": "summary", "label": "执行摘要"},
									{"id": "charts", "label": "数据图表"}
								]
							}
						]
					}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 2:
			return llm.FakeStreamStep{
				Chunks:     []string{"好的，已按你的选择生成 PDF 报告！"},
				Usage:      u,
				StopReason: "end_turn",
			}
		case 3:
			// Second question for free-text convergence test (Path B).
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:   "q_call_2",
					Name: "ask_user_question",
					Arguments: json.RawMessage(`{
						"questions": [
							{
								"id": "city",
								"prompt": "你想去哪座城市出差？",
								"options": [
									{"id": "sh", "label": "上海"},
									{"id": "bj", "label": "北京"}
								]
							}
						]
					}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		default:
			return llm.FakeStreamStep{
				Chunks:     []string{"收到，已为你规划杭州行程。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	_ = dialV24BClientWS(t, env.server.URL, token, "mac-core-1", fullClientCaps(protocol.ClientPermissionTiered))

	// Register and approve a second user to verify cross-user isolation on /v1/questions/{id}/answer.
	otherToken := registerAndApproveUser(t, env, token, "other-q@fairy.test", "OtherPass123!")

	// Turn 1: triggers ask_user_question -> awaiting_question.
	resp, raw := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "mac-core-1",
	}, protocol.SendMessageRequest{Content: "帮我整理一份季度报告"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send msg 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data

	events := <-openLiveSSE(t, env.server.URL, token, sendResp.RunID)

	// Verify always-loaded core set <= 10 (V2.11+V2.13: 10 without web_search, 11 with web_search) and contains ask_user_question + todo_write (while client tools are deferred).
	stepMu.Lock()
	toolsCopy := append([]string(nil), firstTurnTools...)
	stepMu.Unlock()
	if len(toolsCopy) > 10 {
		t.Fatalf("always-loaded core set must be <= 10, got %d: %v", len(toolsCopy), toolsCopy)
	}
	hasAsk, hasTodo := false, false
	for _, name := range toolsCopy {
		if name == "ask_user_question" {
			hasAsk = true
		}
		if name == "todo_write" {
			hasTodo = true
		}
		if name == "ui_chart" || name == "ui_widget" || name == "screen_capture" || name == "clipboard_write" || name == "open_resource" {
			t.Fatalf("deferred tool %q must NOT be in always-loaded core set: %v", name, toolsCopy)
		}
	}
	if !hasAsk || !hasTodo {
		t.Fatalf("expected ask_user_question and todo_write in core set, got %v", toolsCopy)
	}

	// Verify SSE ended cleanly with question_required and emitted no raw tool_start/tool_end for ask_user_question.
	var qPayload *protocol.SSEQuestionRequiredPayload
	for _, ev := range events {
		if ev.Event == protocol.SSEEventToolStart || ev.Event == protocol.SSEEventToolEnd {
			t.Fatalf("ask_user_question should not emit raw tool_start/tool_end SSE: %+v", ev)
		}
		if ev.Event == protocol.SSEEventQuestionRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEQuestionRequiredPayload
			_ = json.Unmarshal(b, &p)
			qPayload = &p
		}
	}
	if qPayload == nil || qPayload.Question == nil || qPayload.QuestionID == "" {
		t.Fatalf("expected question_required SSE event, got events=%+v", events)
	}
	qID := qPayload.QuestionID

	// Cross-user isolation: other user cannot answer owner's question -> 404.
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/questions/"+qID+"/answer", otherToken, protocol.AnswerToolQuestionRequest{
		Answers: []protocol.ToolQuestionAnswerDTO{
			{QuestionID: "q1", SelectedOptionIDs: []string{"pdf"}},
			{QuestionID: "q2", SelectedOptionIDs: []string{"summary"}},
		},
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-user question answer, got %d", resp.StatusCode)
	}

	// Validation: single-select q1 with 2 options -> 400.
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/questions/"+qID+"/answer", token, protocol.AnswerToolQuestionRequest{
		Answers: []protocol.ToolQuestionAnswerDTO{
			{QuestionID: "q1", SelectedOptionIDs: []string{"pdf", "md"}},
			{QuestionID: "q2", SelectedOptionIDs: []string{"summary"}},
		},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for multi-selection on single-select question, got %d", resp.StatusCode)
	}

	// Path A: valid structured answer submission via button -> 200 + resumed run_id.
	resp, raw = doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/questions/"+qID+"/answer", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "mac-core-1",
	}, protocol.AnswerToolQuestionRequest{
		Answers: []protocol.ToolQuestionAnswerDTO{
			{QuestionID: "q1", SelectedOptionIDs: []string{"pdf"}},
			{QuestionID: "q2", SelectedOptionIDs: []string{"summary", "charts"}, OtherText: "附带风险提示"},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("answer question status=%d body=%s", resp.StatusCode, string(raw))
	}
	ansResp := decodeEnvelope[protocol.QuestionDecisionResponse](t, raw).Data
	if ansResp.Question.Status != protocol.ToolQuestionAnswered || ansResp.RunID == "" {
		t.Fatalf("expected answered + resume run_id, got %+v", ansResp)
	}

	resumeEvents := <-openLiveSSE(t, env.server.URL, token, ansResp.RunID)
	sawDone := false
	for _, ev := range resumeEvents {
		if ev.Event == protocol.SSEEventDone {
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatalf("expected done event on resumed question run, got %+v", resumeEvents)
	}

	stepMu.Lock()
	gotResumed := resumedToolResult
	stepMu.Unlock()
	if !strings.Contains(gotResumed, "PDF 报告") || !strings.Contains(gotResumed, "附带风险提示") {
		t.Fatalf("expected structured answers injected into resumed tool_result, got %s", gotResumed)
	}

	// CAS anti-replay: submitting the same question again must fail with 409 Conflict.
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/questions/"+qID+"/answer", token, protocol.AnswerToolQuestionRequest{
		Answers: []protocol.ToolQuestionAnswerDTO{
			{QuestionID: "q1", SelectedOptionIDs: []string{"md"}},
			{QuestionID: "q2", SelectedOptionIDs: []string{"summary"}},
		},
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on question replay, got %d", resp.StatusCode)
	}

	// Path B: ask_user_question paused -> user types free-text reply directly -> converges to answered_by_message.
	resp, raw = doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "mac-core-1",
	}, protocol.SendMessageRequest{Content: "帮我安排下周出差"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send msg 2 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	<-openLiveSSE(t, env.server.URL, token, send2.RunID)

	// User types free-text directly instead of clicking card options.
	resp, raw = doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "mac-core-1",
	}, protocol.SendMessageRequest{Content: "其实我想去杭州"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send free-text msg status=%d body=%s", resp.StatusCode, string(raw))
	}
	send3 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	<-openLiveSSE(t, env.server.URL, token, send3.RunID)

	// Verify prior question converged to answered_by_message with answered_by_message_id == send3.UserMessage.ID.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=20", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list messages status=%d", resp.StatusCode)
	}
	listResp := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data
	foundConverged := false
	for _, m := range listResp.Messages {
		for _, q := range m.Questions {
			if q.ToolCallID == "q_call_2" {
				foundConverged = true
				if q.Status != protocol.ToolQuestionAnsweredByMessage {
					t.Fatalf("expected q_call_2 status=answered_by_message, got %s", q.Status)
				}
				if q.AnsweredByMessageID == nil || *q.AnsweredByMessageID != send3.UserMessage.ID {
					t.Fatalf("expected answered_by_message_id=%s, got %v", send3.UserMessage.ID, q.AnsweredByMessageID)
				}
				if m.Status != protocol.MessageStatusCompleted {
					t.Fatalf("expected prior awaiting_question msg to converge to completed, got %s", m.Status)
				}
			}
		}
	}
	if !foundConverged {
		t.Fatalf("did not find converged q_call_2 in message history")
	}
	stepMu.Lock()
	cp := convergedPrompt
	stepMu.Unlock()
	if !strings.Contains(cp, "<answered_questions>") || !strings.Contains(cp, "你想去哪座城市出差") {
		t.Fatalf("expected <answered_questions> context injected into turn 4 prompt, got: %s", cp)
	}
}

func TestV24B_E2E_TodoWrite_UIChart_UIWidget_Persistence_AndSSE(t *testing.T) {
	fp := llm.NewFakeProvider()
	var step atomic.Int32
	validIcon := protocol.ValidBotAvatarIcons[0]

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 || req.DisableThinking {
			return llm.FakeStreamStep{Chunks: []string{""}, StopReason: "end_turn"}
		}
		cur := step.Add(1)
		u := llm.TokenUsage{InputTokens: 30, OutputTokens: 20}
		switch cur {
		case 1:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:   "todo_1",
						Name: "todo_write",
						Arguments: json.RawMessage(`{"items":[
							{"id":"t1","title":"整理数据","status":"completed"},
							{"id":"t2","title":"生成图表与清单","status":"in_progress"}
						]}`),
					},
					{
						ID:        "search_ui",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"chart widget"}`),
					},
				},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 2:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:   "chart_1",
						Name: "ui_chart",
						Arguments: json.RawMessage(`{
							"chart_type": "pie",
							"title": "月度开销分布",
							"center_label": "总支出",
							"center_value": "¥8,500",
							"labels": ["房租", "餐饮", "交通"],
							"series": [{"name": "金额", "values": [4500, 2800, 1200], "semantic_tone": "emerald"}]
						}`),
					},
					{
						ID:   "widget_1",
						Name: "ui_widget",
						Arguments: json.RawMessage(`{
							"widget_type": "summary_card",
							"summary_card": {
								"icon_id": "` + validIcon + `",
								"title": "预算结论",
								"bullets": ["房租占比最高", "餐饮控制良好", "交通支出稳定"],
								"actions": [{"type": "copy", "label": "复制摘要", "payload": "本月总支出 ¥8,500"}]
							}
						}`),
					},
					{
						ID:   "widget_2",
						Name: "ui_widget",
						Arguments: json.RawMessage(`{
							"widget_type": "checklist",
							"checklist": {
								"title": "下月优化清单",
								"allow_sync_back": true,
								"items": [{"id":"c1","text":"设置餐饮预算上限","checked":false}]
							}
						}`),
					},
					{
						ID:   "todo_2",
						Name: "todo_write",
						Arguments: json.RawMessage(`{"items":[
							{"id":"t1","title":"整理数据","status":"completed"},
							{"id":"t2","title":"生成图表与清单","status":"completed"}
						]}`),
					},
				},
				Usage:      u,
				StopReason: "tool_use",
			}
		default:
			return llm.FakeStreamStep{
				Chunks:     []string{"已为你生成本月支出环形图、摘要卡与优化清单。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	_ = dialV24BClientWS(t, env.server.URL, token, "mac-ui-1", fullClientCaps(protocol.ClientPermissionTiered))

	resp, raw := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "mac-ui-1",
	}, protocol.SendMessageRequest{Content: "帮我可视化本月开销"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send msg status=%d body=%s", resp.StatusCode, string(raw))
	}
	sendResp := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	events := <-openLiveSSE(t, env.server.URL, token, sendResp.RunID)

	todoEvents := 0
	uiBlockEvents := 0
	for _, ev := range events {
		if ev.Event == protocol.SSEEventTodoUpdated {
			todoEvents++
		}
		if ev.Event == protocol.SSEEventUIBlockAdded {
			uiBlockEvents++
		}
		if ev.Event == protocol.SSEEventToolStart || ev.Event == protocol.SSEEventToolEnd {
			b, _ := json.Marshal(ev.Data)
			if strings.Contains(string(b), "todo_write") || strings.Contains(string(b), "ui_chart") || strings.Contains(string(b), "ui_widget") {
				t.Fatalf("native UI tools must not emit raw tool_start/tool_end: %s", string(b))
			}
		}
	}
	if todoEvents < 2 {
		t.Fatalf("expected >= 2 todo_updated SSE events, got %d", todoEvents)
	}
	if uiBlockEvents != 3 {
		t.Fatalf("expected 3 ui_block_added SSE events (1 chart + 2 widgets), got %d", uiBlockEvents)
	}

	// Verify persistence on GET /v1/bots/{id}/messages for history reload.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=10", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list messages status=%d", resp.StatusCode)
	}
	msgs := decodeEnvelope[protocol.ListMessagesResponse](t, raw).Data.Messages
	var asst *protocol.MessageDTO
	for i := range msgs {
		if msgs[i].Role == protocol.MessageRoleAssistant && msgs[i].ParentUserMessageID != nil && *msgs[i].ParentUserMessageID == sendResp.UserMessage.ID {
			asst = &msgs[i]
			break
		}
	}
	if asst == nil {
		t.Fatalf("assistant message not found in history")
	}
	if len(asst.UIBlocks) != 3 {
		t.Fatalf("expected 3 persisted ui_blocks, got %d", len(asst.UIBlocks))
	}
	if asst.UIBlocks[0].BlockID == "" || asst.UIBlocks[0].Chart == nil || asst.UIBlocks[0].Chart.Donut == nil || !*asst.UIBlocks[0].Chart.Donut {
		t.Fatalf("expected server-generated block_id & donut pie chart, got %+v", asst.UIBlocks[0])
	}
	if len(asst.TodoItems) != 2 || asst.TodoItems[1].Status != protocol.TodoStatusCompleted {
		t.Fatalf("expected 2 persisted completed todo_items, got %+v", asst.TodoItems)
	}
}

func TestV24B_E2E_MultiDeviceIsolation_OfflineAndScheduledDegradation_AndPerBotToggle(t *testing.T) {
	fp := llm.NewFakeProvider()
	var (
		mu                sync.Mutex
		observedTools     [][]string
		observedSys       []string
		observedSysDyn    []string
		observedLastUser  []string
	)
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		mu.Lock()
		names := make([]string, 0, len(req.Tools))
		for _, td := range req.Tools {
			names = append(names, td.Name)
		}
		observedTools = append(observedTools, names)
		observedSys = append(observedSys, req.SystemPrefix)
		observedSysDyn = append(observedSysDyn, req.SystemDynamic)
		lastU := ""
		if len(req.Messages) > 0 {
			lastU = req.Messages[len(req.Messages)-1].CombinedText()
		}
		observedLastUser = append(observedLastUser, lastU)
		mu.Unlock()

		return llm.FakeStreamStep{
			Chunks:     []string{"收到。"},
			Usage:      llm.TokenUsage{InputTokens: 20, OutputTokens: 10},
			StopReason: "end_turn",
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	if !bot.AllowClientTools {
		t.Fatalf("expected new bot allow_client_tools to default to true")
	}

	// Connect Device A ONLY.
	_ = dialV24BClientWS(t, env.server.URL, token, "dev-a", fullClientCaps(protocol.ClientPermissionAllowAll))

	hasAnyLocalClientTool := func(tools []string) bool {
		for _, n := range tools {
			switch n {
			case "ui_chart", "ui_widget", "screen_capture", "clipboard_read", "clipboard_write", "open_resource":
				return true
			}
		}
		return false
	}
	hasServerUITool := func(tools []string) bool {
		for _, n := range tools {
			if n == "ask_user_question" || n == "todo_write" {
				return true
			}
		}
		return false
	}

	// 1. Send with Device B (offline): MUST NOT fall back to Device A!
	resp, raw := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-b",
	}, protocol.SendMessageRequest{Content: "帮我看看 dev-b 屏幕"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send dev-b status=%d body=%s", resp.StatusCode, string(raw))
	}
	<-openLiveSSE(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)

	// 2. Send with NO client_instance_id (web/mobile client): all builtin_client hidden.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, protocol.SendMessageRequest{Content: "我在手机上问你"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send web status=%d body=%s", resp.StatusCode, string(raw))
	}
	<-openLiveSSE(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)

	// 3. Scheduled / unattended turn while dev-a is online: MUST hide all builtin_client tools!
	stBot, err := env.store.GetBotByID(context.Background(), bot.UserID, bot.ID)
	if err != nil {
		t.Fatalf("get bot: %v", err)
	}
	schedRes, err := env.app.ChatSvc.ExecuteScheduledTurn(context.Background(), scheduler.ScheduledTurnInput{
		UserID:        bot.UserID,
		Bot:           stBot,
		Schedule:      storeScheduleForTest(bot.UserID, bot.ID),
		ScheduleRunID: "sched-run-1",
		ScheduledFor:  time.Now().UTC(),
	})
	if err != nil || schedRes.Status != protocol.MessageStatusCompleted {
		t.Fatalf("scheduled turn failed: res=%+v err=%v", schedRes, err)
	}

	// 4. Disable allow_client_tools via PATCH /v1/bots/{id} -> even with dev-a online, all client tools hidden!
	allowFalse := false
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/bots/"+bot.ID, token, protocol.UpdateBotRequest{
		AllowClientTools: &allowFalse,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch bot allow_client_tools=false status=%d body=%s", resp.StatusCode, string(raw))
	}
	updatedBot := decodeEnvelope[protocol.BotDTO](t, raw).Data
	if updatedBot.AllowClientTools {
		t.Fatalf("expected AllowClientTools=false after PATCH")
	}

	resp, raw = doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-a",
	}, protocol.SendMessageRequest{Content: "帮我读剪贴板"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send disabled-bot status=%d body=%s", resp.StatusCode, string(raw))
	}
	<-openLiveSSE(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)

	// 5. Re-enable allow_client_tools=true and send with dev-a -> client tools visible again!
	allowTrue := true
	resp, _ = env.doJSON(t, http.MethodPatch, "/v1/bots/"+bot.ID, token, protocol.UpdateBotRequest{
		AllowClientTools: &allowTrue,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch bot allow_client_tools=true status=%d", resp.StatusCode)
	}
	resp, raw = doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-a",
	}, protocol.SendMessageRequest{Content: "现在再看一次"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send re-enabled status=%d body=%s", resp.StatusCode, string(raw))
	}
	<-openLiveSSE(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)

	mu.Lock()
	defer mu.Unlock()
	if len(observedTools) != 5 {
		t.Fatalf("expected 5 turns observed, got %d", len(observedTools))
	}
	// V2.7: ask_user_question & todo_write are server-side core tools (available in interactive turns
	// even when desktop client is offline or allow_client_tools=false, hidden only on scheduled turn 3).
	// Local client tools stay deferred (not in step-0 core tools) and capability overview lives in user messages.
	for i := 0; i < 5; i++ {
		if hasAnyLocalClientTool(observedTools[i]) {
			t.Fatalf("turn %d MUST keep local builtin_client tools deferred on step 0, got %v", i+1, observedTools[i])
		}
		if observedSysDyn[i] != "" {
			t.Fatalf("turn %d expected empty SystemDynamic in V2.7, got %q", i+1, observedSysDyn[i])
		}
	}
	if !hasServerUITool(observedTools[0]) || !hasServerUITool(observedTools[1]) || !hasServerUITool(observedTools[3]) || !hasServerUITool(observedTools[4]) {
		t.Fatalf("V2.7: interactive turns expected ask_user_question/todo_write available regardless of ClientOnline/AllowClientTools")
	}
	if hasServerUITool(observedTools[2]) {
		t.Fatalf("turn 3 (scheduled) MUST hide ask_user_question/todo_write, got %v", observedTools[2])
	}
	if !strings.Contains(observedLastUser[3], "已关闭") {
		t.Fatalf("turn 4 (allow_client_tools=false) expected capability overview notice in user <available_capabilities>, got: %s", observedLastUser[3])
	}
	if observedSys[3] != observedSys[4] {
		t.Fatalf("expected cached SystemPrefix to remain byte-identical across allow_client_tools toggle")
	}
}

func TestV24B_E2E_ScreenCaptureMultimodal_TieredVsAllowAllReceipt_AndApprovalStop(t *testing.T) {
	fp := llm.NewFakeProvider()
	var (
		step         atomic.Int32
		sawImagePart atomic.Bool
	)
	fakeJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x11, 0x22, 0x33, 0x44}

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 || req.DisableThinking {
			return llm.FakeStreamStep{Chunks: []string{""}, StopReason: "end_turn"}
		}
		cur := step.Add(1)
		for _, m := range req.Messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil && len(m.ToolResult.Images) > 0 {
				if string(m.ToolResult.Images[0].Data) == string(fakeJPEG) {
					sawImagePart.Store(true)
				}
			}
		}
		u := llm.TokenUsage{InputTokens: 50, OutputTokens: 25}
		switch cur {
		case 1:
			// Turn 1 (allow_all): discover client tools.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "ts_1",
					Name:      "tool_search",
					Arguments: json.RawMessage(`{"query":"screen clipboard open"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 2:
			// Execute screen_capture + clipboard_write + open_resource directly in allow_all mode.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:        "sc_call_1",
						Name:      "screen_capture",
						Arguments: json.RawMessage(`{"region":"window"}`),
					},
					{
						ID:        "cbw_call_1",
						Name:      "clipboard_write",
						Arguments: json.RawMessage(`{"text":"hello fairy"}`),
					},
					{
						ID:        "open_call_1",
						Name:      "open_resource",
						Arguments: json.RawMessage(`{"action":"url","target":"https://example.com"}`),
					},
				},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 3:
			return llm.FakeStreamStep{
				Chunks:     []string{"已查看屏幕、复制文本并打开链接。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		case 4:
			// Turn 2 (tiered mode): if topic segment rotated, discover clipboard_write first.
			hasCBW := false
			for _, td := range req.Tools {
				if td.Name == "clipboard_write" {
					hasCBW = true
					break
				}
			}
			if !hasCBW {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "ts_2",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"clipboard write"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			step.Add(1) // advance past case 5
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "cbw_tiered_1",
					Name:      "clipboard_write",
					Arguments: json.RawMessage(`{"text":"needs approval and will be stopped"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 5:
			// Turn 2 (tiered mode): clipboard_write loaded -> triggers approval card!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "cbw_tiered_1",
					Name:      "clipboard_write",
					Arguments: json.RawMessage(`{"text":"needs approval and will be stopped"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		default:
			return llm.FakeStreamStep{
				Chunks:     []string{"完成。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)

	// Switch default model to SupportsVision=true so screen_capture passes vision pre-guard.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4-vision",
		DisplayName:     "Claude Sonnet 4 Vision",
		SupportsVision:  true,
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsEnabled:       true,
		IsDefault:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create vision model status=%d body=%s", resp.StatusCode, string(raw))
	}

	conn := dialV24BClientWS(t, env.server.URL, token, "dev-mac", fullClientCaps(protocol.ClientPermissionAllowAll))

	var (
		holdTieredStarted = make(chan struct{}, 1)
		receivedCancel    = make(chan protocol.WSToolCancelPayload, 1)
		stopWSLoop        = make(chan struct{})
	)
	defer close(stopWSLoop)

	go func() {
		readCtx := context.Background()
		for {
			_, rawFrame, err := conn.Read(readCtx)
			if err != nil {
				return
			}
			var envFrame protocol.WSClientEnvelope
			if json.Unmarshal(rawFrame, &envFrame) != nil {
				continue
			}
			switch envFrame.Type {
			case protocol.WSMsgToolInvoke:
				var inv protocol.WSToolInvokePayload
				_ = json.Unmarshal(envFrame.Payload, &inv)
				switch inv.CallID {
				case "sc_call_1":
					resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
						CallID:       inv.CallID,
						OK:           true,
						MediaType:    "image/jpeg",
						ImageBase64:  base64.StdEncoding.EncodeToString(fakeJPEG),
						RegionActual: "full",
					})
					out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: resRaw})
					_ = conn.Write(readCtx, websocket.MessageText, out)
				case "cbw_call_1":
					resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
						CallID:  inv.CallID,
						OK:      true,
						Summary: "已复制到剪贴板（11 字）",
					})
					out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: resRaw})
					_ = conn.Write(readCtx, websocket.MessageText, out)
				case "open_call_1":
					resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
						CallID:  inv.CallID,
						OK:      true,
						Summary: "已打开网页链接：https://example.com",
					})
					out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: resRaw})
					_ = conn.Write(readCtx, websocket.MessageText, out)
				case "cbw_tiered_1":
					// Send a progress frame and hold until tool_cancel arrives!
					pRaw, _ := json.Marshal(protocol.WSToolProgressPayload{
						CallID:     inv.CallID,
						ApprovalID: inv.ApprovalID,
						ToolName:   inv.ToolName,
						Status:     "running",
						OutputTail: "working...",
						ElapsedMs:  120,
					})
					pOut, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolProgress, CallID: inv.CallID, Payload: pRaw})
					_ = conn.Write(readCtx, websocket.MessageText, pOut)
					select {
					case holdTieredStarted <- struct{}{}:
					default:
					}
				}
			case protocol.WSMsgToolCancel:
				var c protocol.WSToolCancelPayload
				_ = json.Unmarshal(envFrame.Payload, &c)
				select {
				case receivedCancel <- c:
				default:
				}
			}
		}
	}()

	// Turn 1: allow_all mode executes screen_capture (multimodal) + clipboard_write & open_resource (receipts, no approval card).
	resp, raw = doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-mac",
	}, protocol.SendMessageRequest{Content: "截屏、复制并打开网页"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("turn 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	events1 := <-openLiveSSE(t, env.server.URL, token, send1.RunID)

	if !sawImagePart.Load() {
		t.Fatalf("expected FakeProvider to receive multimodal image bytes from screen_capture")
	}
	receiptCount := 0
	for _, ev := range events1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			t.Fatalf("allow_all mode must not emit approval_required for L2 client write tools")
		}
		if ev.Event == protocol.SSEEventToolEnd {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEToolEndPayload
			_ = json.Unmarshal(b, &p)
			if (p.ToolName == "clipboard_write" || p.ToolName == "open_resource") && p.CapsuleMode == "receipt" {
				receiptCount++
			}
		}
	}
	if receiptCount != 2 {
		t.Fatalf("expected 2 allow_all write receipts (clipboard_write + open_resource), got %d", receiptCount)
	}

	// Switch desktop client to tiered mode via WS capabilities_update.
	tieredCaps := fullClientCaps(protocol.ClientPermissionTiered)
	capsRaw, _ := json.Marshal(tieredCaps)
	updEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgCapabilitiesUpdate, Payload: capsRaw})
	if err := conn.Write(context.Background(), websocket.MessageText, updEnv); err != nil {
		t.Fatalf("write tiered capabilities_update: %v", err)
	}
	// Wait briefly until hub reflects tiered mode.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := env.app.ClientToolsHub.GetPresence(context.Background(), bot.UserID, "dev-mac")
		if rec != nil && rec.Capabilities.PermissionMode == protocol.ClientPermissionTiered {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Turn 2: tiered mode pauses with approval_required.
	resp, raw = doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-mac",
	}, protocol.SendMessageRequest{Content: "再复制一段内容"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("turn 2 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	events2 := <-openLiveSSE(t, env.server.URL, token, send2.RunID)

	var appPayload *protocol.SSEApprovalRequiredPayload
	for _, ev := range events2 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			appPayload = &p
		}
	}
	if appPayload == nil || appPayload.Approval == nil {
		t.Fatalf("expected approval_required in tiered mode, got events=%+v", events2)
	}
	if appPayload.Approval.ExecutionTarget != "client" || appPayload.Approval.ClientInstanceID != "dev-mac" {
		t.Fatalf("expected execution_target=client and client_instance_id=dev-mac, got %+v", appPayload.Approval)
	}
	approvalID := appPayload.ApprovalID

	// Approve in background (desktop holds until canceled), then call POST /v1/approvals/{id}/stop!
	approveDone := make(chan protocol.ApprovalDecisionResponse, 1)
	go func() {
		aResp, aRaw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+approvalID+"/approve", token, nil)
		if aResp.StatusCode == http.StatusOK {
			approveDone <- decodeEnvelope[protocol.ApprovalDecisionResponse](t, aRaw).Data
		} else {
			approveDone <- protocol.ApprovalDecisionResponse{}
		}
	}()

	select {
	case <-holdTieredStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for approved client tool invocation to reach desktop WS")
	}

	// Click "立即停止" -> POST /v1/approvals/{id}/stop.
	stopResp, stopRaw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+approvalID+"/stop", token, nil)
	if stopResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/approvals/{id}/stop status=%d body=%s", stopResp.StatusCode, string(stopRaw))
	}
	stopDecision := decodeEnvelope[protocol.ApprovalDecisionResponse](t, stopRaw).Data
	if stopDecision.Approval.Status != protocol.ToolApprovalStopped {
		t.Fatalf("expected approval status=stopped, got %s", stopDecision.Approval.Status)
	}

	// Desktop WS must receive tool_cancel frame.
	select {
	case cancelFrame := <-receivedCancel:
		if cancelFrame.CallID != "cbw_tiered_1" || cancelFrame.ApprovalID != approvalID {
			t.Fatalf("unexpected tool_cancel payload: %+v", cancelFrame)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for WS tool_cancel frame")
	}

	// Approve goroutine must finish cleanly and NEVER overwrite terminal status=stopped!
	select {
	case aDec := <-approveDone:
		if aDec.Approval.Status != protocol.ToolApprovalStopped {
			t.Fatalf("expected approve goroutine to honor stopped terminal status, got %+v", aDec.Approval)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for approve goroutine to exit after stop")
	}

	// Re-calling /stop on already-stopped approval returns 409 Conflict.
	stopResp2, _ := env.doJSON(t, http.MethodPost, "/v1/approvals/"+approvalID+"/stop", token, nil)
	if stopResp2.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on duplicate /stop, got %d", stopResp2.StatusCode)
	}
}

func registerAndApproveUser(t *testing.T, env *testEnv, adminToken, email, password string) string {
	t.Helper()
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    email,
		Password: password,
		Nickname: "OtherUser",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register other user status=%d body=%s", resp.StatusCode, string(raw))
	}
	reg := decodeEnvelope[protocol.RegisterResponse](t, raw).Data
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+reg.User.ID+"/approve", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve other user status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    email,
		Password: password,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login other user status=%d body=%s", resp.StatusCode, string(raw))
	}
	return decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken
}

func storeScheduleForTest(userID, botID string) store.Schedule {
	return store.Schedule{
		ID:          "sched-test-1",
		UserID:      userID,
		BotID:       botID,
		Title:       "每日简报",
		Instruction: "生成今日工作提醒",
		Timezone:    "Asia/Shanghai",
	}
}

func TestV24B_E2E_ConcurrentDuplicateQuestionAnswerCAS_AndZeroBodyFailedArtifactPreservation(t *testing.T) {
	// Part 1: 8 concurrent goroutines answer the same pending ask_user_question card -> exactly 1 gets 200 OK, 7 get 409 Conflict.
	fp := llm.NewFakeProvider()
	var step atomic.Int32
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 || req.DisableThinking {
			// Background memory_extract / topic classifier calls — do not consume chat turn steps.
			return llm.FakeStreamStep{
				Chunks:     []string{`{"facts":[]}`},
				Usage:      llm.TokenUsage{InputTokens: 10, OutputTokens: 5},
				StopReason: "end_turn",
			}
		}
		n := step.Add(1)
		switch n {
		case 1:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:   "q_race_1",
					Name: "ask_user_question",
					Arguments: json.RawMessage(`{
						"questions": [{
							"id": "q1",
							"prompt": "选择导出格式",
							"options": [
								{"id": "csv", "label": "CSV"},
								{"id": "pdf", "label": "PDF"}
							]
						}]
					}`),
				}},
				Usage:      llm.TokenUsage{InputTokens: 30, OutputTokens: 15},
				StopReason: "tool_use",
			}
		case 2:
			return llm.FakeStreamStep{
				Chunks:     []string{"已按 CSV 格式导出完成。"},
				Usage:      llm.TokenUsage{InputTokens: 40, OutputTokens: 15},
				StopReason: "end_turn",
			}
		case 3:
			// Turn 2 step 1: emits todo_write and activates lazy ui_chart via tool_search.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:   "todo_fail_1",
						Name: "todo_write",
						Arguments: json.RawMessage(`{"items":[
							{"id":"t1","title":"整理季度数据","status":"completed"},
							{"id":"t2","title":"绘制图表","status":"in_progress"}
						]}`),
					},
					{
						ID:        "search_chart_fail",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"chart"}`),
					},
				},
				Usage:      llm.TokenUsage{InputTokens: 30, OutputTokens: 15},
				StopReason: "tool_use",
			}
		case 4:
			// Turn 2 step 2: emits a ui_chart block, then step 3 fails with 0 text!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:   "chart_fail_1",
					Name: "ui_chart",
					Arguments: json.RawMessage(`{
						"chart_type": "bar",
						"title": "失败前已生成的图表",
						"labels": ["Q1", "Q2"],
						"series": [{"name": "营收", "values": [100, 140], "semantic_tone": "emerald"}]
					}`),
				}},
				Usage:      llm.TokenUsage{InputTokens: 30, OutputTokens: 15},
				StopReason: "tool_use",
			}
		default:
			return llm.FakeStreamStep{
				Err: errors.New("upstream llm 502 after chart"),
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	conn := dialV24BClientWS(t, env.server.URL, token, "dev-race", fullClientCaps(protocol.ClientPermissionTiered))
	defer conn.Close(websocket.StatusNormalClosure, "done")

	resp, raw := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-race",
	}, protocol.SendMessageRequest{Content: "帮我导出数据"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	events1 := <-openLiveSSE(t, env.server.URL, token, send1.RunID)

	var questionID string
	for _, ev := range events1 {
		if ev.Event == protocol.SSEEventQuestionRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEQuestionRequiredPayload
			_ = json.Unmarshal(b, &p)
			questionID = p.QuestionID
		}
	}
	if questionID == "" {
		t.Fatalf("expected SSE question_required event")
	}

	const racers = 8
	var (
		wg        sync.WaitGroup
		okCount   atomic.Int32
		cflCount  atomic.Int32
		otherCode atomic.Int32
		resumedID sync.Map
	)
	startGate := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate
			r, b := env.doJSON(t, http.MethodPost, "/v1/questions/"+questionID+"/answer", token, protocol.AnswerToolQuestionRequest{
				Answers:          []protocol.ToolQuestionAnswerDTO{{QuestionID: "q1", SelectedOptionIDs: []string{"csv"}}},
				ClientInstanceID: "dev-race",
			})
			switch r.StatusCode {
			case http.StatusOK:
				okCount.Add(1)
				dec := decodeEnvelope[protocol.QuestionDecisionResponse](t, b).Data
				if dec.RunID != "" {
					resumedID.Store("run_id", dec.RunID)
				}
			case http.StatusConflict:
				cflCount.Add(1)
			default:
				otherCode.Add(1)
			}
		}(i)
	}
	close(startGate)
	wg.Wait()

	if okCount.Load() != 1 || cflCount.Load() != racers-1 || otherCode.Load() != 0 {
		t.Fatalf("expected exactly 1x 200 OK and %dx 409 Conflict; got ok=%d conflict=%d other=%d",
			racers-1, okCount.Load(), cflCount.Load(), otherCode.Load())
	}
	runIDVal, ok := resumedID.Load("run_id")
	if !ok || runIDVal.(string) == "" {
		t.Fatalf("expected winning answer to return resumed run_id")
	}
	<-openLiveSSE(t, env.server.URL, token, runIDVal.(string))

	// Part 2: Zero-body failure AFTER ui_chart MUST preserve the assistant message + its UIBlocks.
	resp2, raw2 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-race",
	}, protocol.SendMessageRequest{Content: "画一张季度图表"})
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("send turn 2 status=%d body=%s", resp2.StatusCode, string(raw2))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw2).Data
	<-openLiveSSE(t, env.server.URL, token, send2.RunID)

	listResp, listRaw := env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=20", token, nil)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("list messages status=%d body=%s", listResp.StatusCode, string(listRaw))
	}
	msgs := decodeEnvelope[protocol.ListMessagesResponse](t, listRaw).Data.Messages
	foundChartMsg := false
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleAssistant && m.ParentUserMessageID != nil && *m.ParentUserMessageID == send2.UserMessage.ID {
			foundChartMsg = true
			if m.Status != protocol.MessageStatusFailed {
				t.Fatalf("expected failed status for turn 2 assistant message, got %s", m.Status)
			}
			if len(m.UIBlocks) != 1 || m.UIBlocks[0].Title != "失败前已生成的图表" {
				t.Fatalf("expected UIBlocks preserved on zero-body failure, got %+v", m.UIBlocks)
			}
			if len(m.TodoItems) != 2 {
				t.Fatalf("expected TodoItems preserved on zero-body failure, got %+v", m.TodoItems)
			}
		}
	}
	if !foundChartMsg {
		t.Fatalf("expected assistant message owning UIBlocks to be preserved on zero-body failure")
	}
}

// TestV24B_E2E_Round1Regressions_PM6RememberApprovalID_LiveToggleGating_AndApprovalProgressStream
// verifies P1-1 (PM-6 same-tool remember forwarding real approval_id in tiered mode),
// P1-2 (live per-tool capability gating before approval creation & before approved execution),
// and P2-4 (UserEventApprovalProgress delivery on /v1/sync/events after original RunID stream ends).
func TestV24B_E2E_Round1Regressions_PM6RememberApprovalID_LiveToggleGating_AndApprovalProgressStream(t *testing.T) {
	fp := llm.NewFakeProvider()
	var step atomic.Int32
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if len(req.Tools) == 0 || req.DisableThinking {
			return llm.FakeStreamStep{Chunks: []string{""}, StopReason: "end_turn"}
		}
		cur := step.Add(1)
		u := llm.TokenUsage{InputTokens: 40, OutputTokens: 20}
		switch cur {
		case 1:
			// Turn 1: discover clipboard_write.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "ts_pm6",
					Name:      "tool_search",
					Arguments: json.RawMessage(`{"query":"clipboard write"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 2:
			// Turn 1: call clipboard_write #1 (will create approval card).
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "cbw_pm6_1",
					Name:      "clipboard_write",
					Arguments: json.RawMessage(`{"text":"first clipboard write"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 3:
			// Turn 1 resumed after approve(remember_for_turn_scope=same_tool): call clipboard_write #2.
			// Must auto-execute WITHOUT a 2nd approval card AND carry the 1st approval_id!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "cbw_pm6_2",
					Name:      "clipboard_write",
					Arguments: json.RawMessage(`{"text":"second clipboard write"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 4:
			return llm.FakeStreamStep{
				Chunks:     []string{"两次剪贴板写入均已完成。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		case 5:
			// Turn 2 (P1-2A): clipboard_write is disabled on client, but model hallucinates calling it!
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "cbw_disabled_hallucinated",
					Name:      "clipboard_write",
					Arguments: json.RawMessage(`{"text":"should never execute"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 6:
			return llm.FakeStreamStep{
				Chunks:     []string{"该本机权限当前未开启。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		case 7:
			// Turn 3 (P1-2B): clipboard_write re-enabled -> create pending approval card,
			// then user turns clipboard_write=false before clicking Approve.
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "cbw_toggle_off_before_approve",
					Name:      "clipboard_write",
					Arguments: json.RawMessage(`{"text":"revoked before click"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		default:
			return llm.FakeStreamStep{
				Chunks:     []string{"已结束。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	conn := dialV24BClientWS(t, env.server.URL, token, "dev-pm6", fullClientCaps(protocol.ClientPermissionTiered))
	defer conn.Close(websocket.StatusNormalClosure, "done")

	// Subscribe to /v1/sync/events BEFORE approval execution to verify P2-4 live progress delivery.
	userEventsCh, stopUserEvents := startUserEventsStream(t, env.server.URL, token)
	defer stopUserEvents()

	var (
		invMu          sync.Mutex
		observedInv    []protocol.WSToolInvokePayload
		disallowedSeen atomic.Int32
	)
	go func() {
		readCtx := context.Background()
		for {
			_, rawFrame, err := conn.Read(readCtx)
			if err != nil {
				return
			}
			var frame protocol.WSClientEnvelope
			if json.Unmarshal(rawFrame, &frame) != nil || frame.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			_ = json.Unmarshal(frame.Payload, &inv)
			invMu.Lock()
			observedInv = append(observedInv, inv)
			invMu.Unlock()

			if inv.CallID == "cbw_disabled_hallucinated" || inv.CallID == "cbw_toggle_off_before_approve" {
				disallowedSeen.Add(1)
			}

			// Enforce local tiered-mode desktop security invariant: non-empty ApprovalID required!
			if strings.TrimSpace(inv.ApprovalID) == "" {
				resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
					CallID:       inv.CallID,
					OK:           false,
					ErrorCode:    "approval_required",
					ErrorMessage: "tiered mode requires approval_id",
				})
				out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: resRaw})
				_ = conn.Write(readCtx, websocket.MessageText, out)
				continue
			}

			// Emit WSMsgToolProgress on the 1st approval execution to exercise P2-4.
			if inv.CallID == "cbw_pm6_1" {
				progRaw, _ := json.Marshal(protocol.WSToolProgressPayload{
					CallID:     inv.CallID,
					ApprovalID: inv.ApprovalID,
					ToolName:   inv.ToolName,
					Status:     "running",
					Message:    "正在写入本机剪贴板…",
					OutputTail: "bytes=21",
					ElapsedMs:  42,
				})
				progEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolProgress, CallID: inv.CallID, Payload: progRaw})
				_ = conn.Write(readCtx, websocket.MessageText, progEnv)
			}

			resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
				CallID:  inv.CallID,
				OK:      true,
				Summary: "已写入剪贴板",
			})
			out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: resRaw})
			_ = conn.Write(readCtx, websocket.MessageText, out)
		}
	}()

	// --- Part 1: P1-1 (PM-6 same_tool remember) + P2-4 (UserEventApprovalProgress) ---
	resp, raw := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-pm6",
	}, protocol.SendMessageRequest{Content: "分两次帮我写入剪贴板"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("turn 1 status=%d body=%s", resp.StatusCode, string(raw))
	}
	send1 := decodeEnvelope[protocol.SendMessageResponse](t, raw).Data
	events1 := <-openLiveSSE(t, env.server.URL, token, send1.RunID)

	var firstApprovalID string
	for _, ev := range events1 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			firstApprovalID = p.Approval.ID
		}
	}
	if firstApprovalID == "" {
		t.Fatalf("expected 1st clipboard_write to create pending approval card")
	}

	// Approve 1st card with remember_for_turn_scope = "same_tool" AFTER original RunID stream ended.
	apprResp, apprRaw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+firstApprovalID+"/approve", token, protocol.ApproveToolApprovalRequest{
		RememberForTurnScope: protocol.RememberForTurnScopeSameTool,
	})
	if apprResp.StatusCode != http.StatusOK {
		t.Fatalf("approve 1st card status=%d body=%s", apprResp.StatusCode, string(apprRaw))
	}
	dec1 := decodeEnvelope[protocol.ApprovalDecisionResponse](t, apprRaw).Data
	if dec1.Approval.Status != protocol.ToolApprovalSucceeded || dec1.RunID == "" {
		t.Fatalf("expected 1st approval succeeded with resumed run_id, got %+v", dec1)
	}
	eventsResume := <-openLiveSSE(t, env.server.URL, token, dec1.RunID)
	for _, ev := range eventsResume {
		if ev.Event == protocol.SSEEventApprovalRequired {
			t.Fatalf("PM-6 violation: 2nd clipboard_write in remembered turn must NOT prompt another approval card")
		}
	}

	// Verify both WS tool_invoke frames carried firstApprovalID and succeeded under tiered-mode client guard!
	invMu.Lock()
	invs := append([]protocol.WSToolInvokePayload(nil), observedInv...)
	invMu.Unlock()
	if len(invs) != 2 {
		t.Fatalf("expected 2 WS tool_invoke frames (1st approved + 2nd remembered), got %d: %+v", len(invs), invs)
	}
	if invs[0].CallID != "cbw_pm6_1" || invs[0].ApprovalID != firstApprovalID {
		t.Fatalf("unexpected 1st WS invoke: %+v", invs[0])
	}
	if invs[1].CallID != "cbw_pm6_2" || invs[1].ApprovalID != firstApprovalID {
		t.Fatalf("P1-1 violation: 2nd remembered WS invoke must carry approval_id=%q, got %+v", firstApprovalID, invs[1])
	}

	// Verify P2-4: /v1/sync/events delivered UserEventApprovalProgress for firstApprovalID!
	sawApprovalProgress := false
	progDeadline := time.After(2 * time.Second)
	for !sawApprovalProgress {
		select {
		case uev := <-userEventsCh:
			if uev.Event == protocol.UserEventApprovalProgress {
				b, _ := json.Marshal(uev.Data)
				var pd protocol.ApprovalProgressEventData
				if json.Unmarshal(b, &pd) == nil && pd.ApprovalID == firstApprovalID && pd.OutputTail == "bytes=21" && pd.BotID == bot.ID {
					sawApprovalProgress = true
				}
			}
		case <-progDeadline:
			t.Fatalf("P2-4 violation: timed out waiting for UserEventApprovalProgress on /v1/sync/events for %s", firstApprovalID)
		}
	}

	// Verify 2nd remembered write left a receipt trace on the persisted assistant message.
	listResp, listRaw := env.doJSON(t, http.MethodGet, "/v1/bots/"+bot.ID+"/messages?limit=10", token, nil)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("list messages status=%d", listResp.StatusCode)
	}
	msgs := decodeEnvelope[protocol.ListMessagesResponse](t, listRaw).Data.Messages
	foundReceipt := false
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleAssistant && m.ParentUserMessageID != nil && *m.ParentUserMessageID == send1.UserMessage.ID {
			for _, tr := range m.ToolTraces {
				if tr.ToolName == "clipboard_write" && tr.CapsuleMode == "receipt" && tr.Succeeded {
					foundReceipt = true
				}
			}
		}
	}
	if !foundReceipt {
		t.Fatalf("expected PM-6 remembered 2nd clipboard_write to persist a receipt tool trace")
	}

	// --- Part 2: P1-2A (Disabled toggle blocks hallucinated tool before approval card) ---
	capsOff := fullClientCaps(protocol.ClientPermissionTiered)
	capsOff.ClipboardWrite = false
	capsOffRaw, _ := json.Marshal(capsOff)
	updOffEnv, _ := json.Marshal(protocol.WSClientEnvelope{
		Type:    protocol.WSMsgCapabilitiesUpdate,
		Payload: capsOffRaw,
	})
	if err := conn.Write(context.Background(), websocket.MessageText, updOffEnv); err != nil {
		t.Fatalf("send capsOff: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	resp2, raw2 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-pm6",
	}, protocol.SendMessageRequest{Content: "再写一次剪贴板"})
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("turn 2 status=%d body=%s", resp2.StatusCode, string(raw2))
	}
	send2 := decodeEnvelope[protocol.SendMessageResponse](t, raw2).Data
	events2 := <-openLiveSSE(t, env.server.URL, token, send2.RunID)
	for _, ev := range events2 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			t.Fatalf("P1-2A violation: disabled clipboard_write must NOT create approval card")
		}
	}

	// --- Part 3: P1-2B (Toggle disabled AFTER approval card created, BEFORE clicking Approve) ---
	capsOn := fullClientCaps(protocol.ClientPermissionTiered)
	capsOnRaw, _ := json.Marshal(capsOn)
	updOnEnv, _ := json.Marshal(protocol.WSClientEnvelope{
		Type:    protocol.WSMsgCapabilitiesUpdate,
		Payload: capsOnRaw,
	})
	if err := conn.Write(context.Background(), websocket.MessageText, updOnEnv); err != nil {
		t.Fatalf("send capsOn: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	resp3, raw3 := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", token, map[string]string{
		protocol.HeaderFairyClientInstanceID: "dev-pm6",
	}, protocol.SendMessageRequest{Content: "准备写入剪贴板"})
	if resp3.StatusCode != http.StatusCreated {
		t.Fatalf("turn 3 status=%d body=%s", resp3.StatusCode, string(raw3))
	}
	send3 := decodeEnvelope[protocol.SendMessageResponse](t, raw3).Data
	events3 := <-openLiveSSE(t, env.server.URL, token, send3.RunID)
	var thirdApprovalID string
	for _, ev := range events3 {
		if ev.Event == protocol.SSEEventApprovalRequired {
			b, _ := json.Marshal(ev.Data)
			var p protocol.SSEApprovalRequiredPayload
			_ = json.Unmarshal(b, &p)
			thirdApprovalID = p.Approval.ID
		}
	}
	if thirdApprovalID == "" {
		t.Fatalf("expected turn 3 to create pending approval card")
	}

	// Now disable clipboard_write BEFORE clicking Approve!
	if err := conn.Write(context.Background(), websocket.MessageText, updOffEnv); err != nil {
		t.Fatalf("send capsOff before approve: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	appr3Resp, appr3Raw := env.doJSON(t, http.MethodPost, "/v1/approvals/"+thirdApprovalID+"/approve", token, nil)
	if appr3Resp.StatusCode != http.StatusOK {
		t.Fatalf("approve turn 3 status=%d body=%s", appr3Resp.StatusCode, string(appr3Raw))
	}
	dec3 := decodeEnvelope[protocol.ApprovalDecisionResponse](t, appr3Raw).Data
	if dec3.Approval.Status != protocol.ToolApprovalFailed || !strings.Contains(dec3.Approval.ErrorMessage, "已关闭") {
		t.Fatalf("P1-2B violation: expected failed approval with disabled message, got %+v", dec3.Approval)
	}
	if dec3.RunID != "" {
		<-openLiveSSE(t, env.server.URL, token, dec3.RunID)
	}
	if disallowedSeen.Load() != 0 {
		t.Fatalf("P1-2 violation: expected ZERO WS tool_invoke frames for disabled clipboard_write, got %d", disallowedSeen.Load())
	}
}
