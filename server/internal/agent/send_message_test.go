package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type orderedToolProvider struct {
	name    string
	descs   []ToolDescriptor
	onExec  func(call llm.ToolCall) ToolExecutionResult
}

func (p *orderedToolProvider) Name() string { return p.name }

func (p *orderedToolProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	out := make([]llm.ToolDefinition, 0, len(p.descs))
	for _, d := range p.descs {
		out = append(out, d.Definition)
	}
	return out
}

func (p *orderedToolProvider) Descriptors(_ context.Context, _ ExecutionContext) []ToolDescriptor {
	return p.descs
}

func (p *orderedToolProvider) Execute(_ context.Context, _ ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error) {
	if p.onExec != nil {
		return p.onExec(call), nil
	}
	return ToolExecutionResult{Content: `{"ok":true}`}, nil
}

func newStepLLM(steps ...func(req llm.StreamRequest) []llm.StreamChunk) *scriptLLMProvider {
	return &scriptLLMProvider{
		fn: func(callIdx int, req llm.StreamRequest) []llm.StreamChunk {
			if callIdx < len(steps) {
				return steps[callIdx](req)
			}
			return []llm.StreamChunk{{Done: true}}
		},
	}
}

func TestSendMessageMode_SingleBubbleAndHiddenPlainText(t *testing.T) {
	if DefaultMaxSteps != 18 {
		t.Fatalf("expected DefaultMaxSteps=18, got %d", DefaultMaxSteps)
	}

	var (
		deltas     []string
		statuses   []string
		toolEvents []protocol.SSEEventType
		delivered  []SendMessageBubbleInput
	)
	provider := newStepLLM(
		func(req llm.StreamRequest) []llm.StreamChunk {
			if len(req.Tools) == 0 || req.Tools[0].Name != ToolNameSendMessage {
				t.Fatalf("expected send_message at tools[0], got %#v", req.Tools)
			}
			return []llm.StreamChunk{
				{Delta: "<fairy_status>正在整理回复</fairy_status>这段内部草稿绝对不能泄露给用户"},
				{ToolCall: &llm.ToolCall{
					ID:        "tc_sm_1",
					Name:      ToolNameSendMessage,
					Arguments: json.RawMessage(`{"content":"<fairy_status>泄露标签</fairy_status>你好，这是给用户看的正式回答！","notification_summary":"**正式回答已送达** — 这是一段超过四十个字符限制的超长纯文本桌面推送通知摘要内容需要被截断"}`),
				}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{Delta: "收尾内部思考"},
				{Done: true},
			}
		},
	)

	reg := NewToolRegistry(NewSendMessageProvider())
	exec := NewTurnExecutor(provider, reg, nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			Model:  store.Model{SupportsTools: true},
		},
		SendMessageMode: true,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "你好"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			delivered = append(delivered, in)
			return SendMessageBubbleOutput{MessageID: "msg_b1", BubbleIndex: in.BubbleIndex}, nil
		},
		OnEvent: func(evt AgentEvent) {
			switch evt.Type {
			case protocol.SSEEventDelta:
				if p, ok := evt.Data.(protocol.SSEDeltaPayload); ok {
					deltas = append(deltas, p.Text)
				}
			case protocol.SSEEventStatus:
				if p, ok := evt.Data.(protocol.SSEStatusPayload); ok && p.Text != "" {
					statuses = append(statuses, p.Text)
				}
			case protocol.SSEEventToolStart, protocol.SSEEventToolEnd, protocol.SSEEventToolProgress:
				toolEvents = append(toolEvents, evt.Type)
			}
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(deltas) != 0 {
		t.Fatalf("expected 0 SSEEventDelta in SendMessageMode, got %#v", deltas)
	}
	if res.Content != "" {
		t.Fatalf("expected empty TurnResult.Content in SendMessageMode, got %q", res.Content)
	}
	if len(statuses) != 1 || statuses[0] != "正在整理回复" {
		t.Fatalf("expected 1 model-emitted status, got %#v", statuses)
	}
	if len(toolEvents) != 0 || len(res.ToolTraces) != 0 {
		t.Fatalf("send_message must be 100%% invisible, got toolEvents=%v traces=%v", toolEvents, res.ToolTraces)
	}
	if len(delivered) != 1 {
		t.Fatalf("expected 1 delivered bubble, got %d", len(delivered))
	}
	if delivered[0].Content != "你好，这是给用户看的正式回答！" {
		t.Fatalf("expected hidden protocol tags stripped from send_message content, got %q", delivered[0].Content)
	}
	if delivered[0].HasMoreToolWork {
		t.Fatalf("expected HasMoreToolWork=false when no business tools in batch")
	}
	if res.SentBubbleCount != 1 || res.LastBubbleMessageID != "msg_b1" {
		t.Fatalf("unexpected bubble stats: count=%d lastID=%q", res.SentBubbleCount, res.LastBubbleMessageID)
	}
	if res.LastNotificationSummary == "" || utf8.RuneCountInString(res.LastNotificationSummary) > MaxSendMessageNotificationRunes || strings.Contains(res.LastNotificationSummary, "**") {
		t.Fatalf("expected sanitized notification summary <= 40 runes, got %q", res.LastNotificationSummary)
	}
}

func TestSendMessageMode_ParallelPriorityDeliveryAndOriginalToolOrder(t *testing.T) {
	var (
		execOrder     []string
		capturedMsgs  []llm.ChatMessage
		hasMoreFlags  []bool
	)
	bizProv := &orderedToolProvider{
		name: "biz",
		descs: []ToolDescriptor{{
			ID:           "web_search",
			AlwaysLoaded: true,
			Definition: llm.ToolDefinition{
				Name:        "web_search",
				InputSchema: map[string]any{"type": "object"},
			},
		}},
		onExec: func(call llm.ToolCall) ToolExecutionResult {
			execOrder = append(execOrder, "biz:"+call.ID)
			return ToolExecutionResult{Content: `{"results":["ok"]}`}
		},
	}

	provider := newStepLLM(
		// Batch has business tool FIRST, send_message SECOND in toolCalls slice:
		// send_message MUST still execute first, while RoleTool backfill MUST preserve [tc_ws, tc_sm] order!
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_ws", Name: "web_search", Arguments: json.RawMessage(`{"query":"news"}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"好的，我马上帮你查一下！"}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			capturedMsgs = append([]llm.ChatMessage(nil), req.Messages...)
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"查到了，这是最新结果。"}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{{Done: true}}
		},
	)

	reg := NewToolRegistry(NewSendMessageProvider(), bizProv)
	exec := NewTurnExecutor(provider, reg, nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx: ExecutionContext{
			UserID: "u1",
			BotID:  "b1",
			Model:  store.Model{SupportsTools: true},
		},
		SendMessageMode: true,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "帮我查新闻"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			execOrder = append(execOrder, "send:"+in.CallID)
			hasMoreFlags = append(hasMoreFlags, in.HasMoreToolWork)
			return SendMessageBubbleOutput{MessageID: fmt.Sprintf("msg_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.SentBubbleCount != 2 || res.LastBubbleMessageID != "msg_1" {
		t.Fatalf("expected 2 bubbles, got count=%d lastID=%q", res.SentBubbleCount, res.LastBubbleMessageID)
	}
	if len(execOrder) < 2 || execOrder[0] != "send:tc_sm" || execOrder[1] != "biz:tc_ws" {
		t.Fatalf("expected send_message executed synchronously BEFORE web_search, got order=%v", execOrder)
	}
	if len(hasMoreFlags) != 2 || !hasMoreFlags[0] || hasMoreFlags[1] {
		t.Fatalf("expected HasMoreToolWork=[true, false], got %v", hasMoreFlags)
	}

	// Verify RoleTool messages appended to step 2 strictly preserve original toolCalls order: [tc_ws, tc_sm].
	var toolIDs []string
	for _, m := range capturedMsgs {
		if m.Role == llm.RoleTool && m.ToolResult != nil {
			toolIDs = append(toolIDs, m.ToolResult.CallID)
		}
	}
	if len(toolIDs) != 2 || toolIDs[0] != "tc_ws" || toolIDs[1] != "tc_sm" {
		t.Fatalf("expected RoleTool messages in strict original call order [tc_ws, tc_sm], got %v", toolIDs)
	}
}

func TestSendMessageMode_MaxEightBubblesCapAndEmptyRejection(t *testing.T) {
	var (
		delivered      []SendMessageBubbleInput
		lastToolResult string
		emptyResult    string
	)
	provider := newStepLLM(
		// 1 empty call + 9 valid calls in one batch.
		func(req llm.StreamRequest) []llm.StreamChunk {
			chunks := []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_empty", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"  <fairy_status>only tag</fairy_status>  "}`)}},
			}
			for i := 1; i <= 9; i++ {
				chunks = append(chunks, llm.StreamChunk{
					ToolCall: &llm.ToolCall{
						ID:        fmt.Sprintf("tc_%d", i),
						Name:      ToolNameSendMessage,
						Arguments: json.RawMessage(fmt.Sprintf(`{"content":"气泡 %d"}`, i)),
					},
				})
			}
			chunks = append(chunks, llm.StreamChunk{Done: true})
			return chunks
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil {
					if m.ToolResult.CallID == "tc_empty" {
						emptyResult = m.ToolResult.Content
					}
					if m.ToolResult.CallID == "tc_9" {
						lastToolResult = m.ToolResult.Content
					}
				}
			}
			return []llm.StreamChunk{{Done: true}}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "发9条消息"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			delivered = append(delivered, in)
			return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
		},
	})
	if err != nil {
		t.Fatalf("expected clean completion after 8-bubble cap, got err: %v", err)
	}
	if len(delivered) != MaxSendMessagesPerTurn || res.SentBubbleCount != MaxSendMessagesPerTurn {
		t.Fatalf("expected exactly %d bubbles delivered, got delivered=%d count=%d", MaxSendMessagesPerTurn, len(delivered), res.SentBubbleCount)
	}
	if !strings.Contains(emptyResult, "empty_content") {
		t.Fatalf("expected empty_content rejection for blank/tag-only send_message, got %q", emptyResult)
	}
	if !strings.Contains(lastToolResult, "send_message_limit_reached") {
		t.Fatalf("expected send_message_limit_reached for 9th send_message, got %q", lastToolResult)
	}
}

func TestSendMessageMode_MissingSendMessageNudgeAndFallbackError(t *testing.T) {
	t.Run("nudge_recovers_on_second_step", func(t *testing.T) {
		var delivered []string
		var step2Msgs []llm.ChatMessage
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				return []llm.StreamChunk{{Delta: "我忘记调 send_message 了，答案是 42。"}, {Done: true}}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				step2Msgs = append([]llm.ChatMessage(nil), req.Messages...)
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "tc_1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"答案是 42。"}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk { return []llm.StreamChunk{{Done: true}} },
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "答案是多少"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				delivered = append(delivered, in.Content)
				return SendMessageBubbleOutput{MessageID: "m1", BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("expected nudge recovery to succeed, got err: %v", err)
		}
		if res.SentBubbleCount != 1 || len(delivered) != 1 || delivered[0] != "答案是 42。" {
			t.Fatalf("unexpected delivered bubbles: %v (count=%d)", delivered, res.SentBubbleCount)
		}
		if len(step2Msgs) < 2 || step2Msgs[len(step2Msgs)-1].Role != llm.RoleUser || !strings.Contains(step2Msgs[len(step2Msgs)-1].Content, "send_message") {
			t.Fatalf("expected nudge user prompt on step 2, got %#v", step2Msgs)
		}
	})

	t.Run("fails_with_ErrNoVisibleReplyDelivered_and_no_hollow_assistant", func(t *testing.T) {
		var step2Msgs []llm.ChatMessage
		var gotErrEvent bool
		provider := newStepLLM(
			// Empty text (PM-316: must NOT append a hollow assistant message before nudge).
			func(req llm.StreamRequest) []llm.StreamChunk { return []llm.StreamChunk{{Done: true}} },
			func(req llm.StreamRequest) []llm.StreamChunk {
				step2Msgs = append([]llm.ChatMessage(nil), req.Messages...)
				return []llm.StreamChunk{{Delta: "还是不调"}, {Done: true}}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "回答我"}},
			OnEvent: func(evt AgentEvent) {
				if evt.Type == protocol.SSEEventError {
					gotErrEvent = true
				}
			},
		})
		if !errors.Is(err, ErrNoVisibleReplyDelivered) {
			t.Fatalf("expected ErrNoVisibleReplyDelivered, got %v", err)
		}
		if res.Status != protocol.MessageStatusFailed || res.SentBubbleCount != 0 || !gotErrEvent {
			t.Fatalf("unexpected failed result: status=%s count=%d gotErrEvent=%v", res.Status, res.SentBubbleCount, gotErrEvent)
		}
		for _, m := range step2Msgs {
			if m.Role == llm.RoleAssistant && strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0 {
				t.Fatalf("PM-316 violation: hollow assistant message appended before nudge: %#v", step2Msgs)
			}
		}
	})
}

func TestSendMessageMode_SilentNoOutputSkipsNudgeAndSendMessageWins(t *testing.T) {
	t.Run("silent_no_output_skips_nudge_across_steps", func(t *testing.T) {
		bizProv := &orderedToolProvider{
			name:  "biz",
			descs: []ToolDescriptor{{ID: "web_search", AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "web_search"}}},
		}
		llmCalls := 0
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{Delta: "先检查一下"},
					{ToolCall: &llm.ToolCall{ID: "tc_1", Name: "web_search", Arguments: json.RawMessage(`{"query":"status"}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{{Delta: "<fairy_no_output/>"}, {Done: true}}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), bizProv), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx: ExecutionContext{
				UserID:           "u1",
				BotID:            "b1",
				SilentIfNoChange: true,
				Model:            store.Model{SupportsTools: true},
			},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "巡检状态"}},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.SuppressedNoOutput || res.SentBubbleCount != 0 {
			t.Fatalf("expected SuppressedNoOutput=true and SentBubbleCount=0, got %+v", res)
		}
		if llmCalls != 2 {
			t.Fatalf("expected nudge skipped (2 LLM calls total), got %d", llmCalls)
		}
	})

	t.Run("delivered_bubble_overrides_no_output_sentinel", func(t *testing.T) {
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "tc_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"告警：磁盘使用率 95%"}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				return []llm.StreamChunk{{Delta: "<fairy_no_output/>"}, {Done: true}}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx: ExecutionContext{
				UserID:           "u1",
				BotID:            "b1",
				SilentIfNoChange: true,
				Model:            store.Model{SupportsTools: true},
			},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "巡检磁盘"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				return SendMessageBubbleOutput{MessageID: "alert_1", BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.SuppressedNoOutput {
			t.Fatalf("SuppressedNoOutput must be false when send_message already delivered a bubble")
		}
		if res.SentBubbleCount != 1 {
			t.Fatalf("expected SentBubbleCount=1, got %d", res.SentBubbleCount)
		}
	})
}

func TestSendMessageMode_ForceFinalStepAllowsSendMessageWithoutToolChoiceNone(t *testing.T) {
	bizExecCount := 0
	bizProv := &orderedToolProvider{
		name:  "loop_biz",
		descs: []ToolDescriptor{{ID: "echo_tool", AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "echo_tool"}}},
		onExec: func(call llm.ToolCall) ToolExecutionResult {
			bizExecCount++
			return ToolExecutionResult{Content: `{"same":"output"}`}
		},
	}

	var (
		step1ToolsJSON string
		finalReq       llm.StreamRequest
		delivered      []string
	)
	provider := newStepLLM(
		// Steps 1..3 repeat identical echo_tool call to trip loop breaker -> forceFinalStep=true on step 4.
		func(req llm.StreamRequest) []llm.StreamChunk {
			b, _ := json.Marshal(req.Tools)
			step1ToolsJSON = string(b)
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "tc_1", Name: "echo_tool", Arguments: json.RawMessage(`{"k":"v"}`)}}, {Done: true}}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "tc_2", Name: "echo_tool", Arguments: json.RawMessage(`{"k":"v"}`)}}, {Done: true}}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "tc_3", Name: "echo_tool", Arguments: json.RawMessage(`{"k":"v"}`)}}, {Done: true}}
		},
		// Step 4 (forceFinalStep): model calls both echo_tool (must be rejected) and send_message (must succeed!).
		func(req llm.StreamRequest) []llm.StreamChunk {
			finalReq = req
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_4_biz", Name: "echo_tool", Arguments: json.RawMessage(`{"k":"v"}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_4_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"最终汇总结论。"}`)}},
				{Done: true},
			}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), bizProv), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		MaxSteps:        6,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "查一下"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			delivered = append(delivered, in.Content)
			return SendMessageBubbleOutput{MessageID: "final_m", BubbleIndex: in.BubbleIndex}, nil
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if finalReq.ToolChoice == "none" {
		t.Fatalf("forceFinalStep in SendMessageMode must NOT set ToolChoice=\"none\"")
	}
	finalToolsJSON, _ := json.Marshal(finalReq.Tools)
	if string(finalToolsJSON) != step1ToolsJSON {
		t.Fatalf("forceFinalStep must keep Tools byte-identical for KV cache stability")
	}
	if bizExecCount != 3 {
		t.Fatalf("expected echo_tool rejected on forceFinalStep (3 executions total), got %d", bizExecCount)
	}
	if res.SentBubbleCount != 1 || len(delivered) != 1 || delivered[0] != "最终汇总结论。" {
		t.Fatalf("expected send_message delivered on forceFinalStep, got count=%d delivered=%v", res.SentBubbleCount, delivered)
	}
}

func TestSendMessageMode_CutoffAfterBubblesPreservesDelivered(t *testing.T) {
	var errPayload *protocol.SSEErrorPayload
	provider := newStepLLM(
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"第一段已发出"}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"第二段已发出"}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{Err: &llm.CutoffToolCallError{CallID: "tc_3", ToolName: ToolNameSendMessage, StopReason: "max_tokens"}},
			}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		MaxSteps:        2,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "写长文"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			return SendMessageBubbleOutput{MessageID: fmt.Sprintf("msg_%d", in.BubbleIndex+1), BubbleIndex: in.BubbleIndex}, nil
		},
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventError {
				if p, ok := evt.Data.(protocol.SSEErrorPayload); ok {
					cp := p
					errPayload = &cp
				}
			}
		},
	})
	if !errors.Is(err, llm.ErrCutoffToolCall) {
		t.Fatalf("expected ErrCutoffToolCall, got %v", err)
	}
	if !res.CutoffAfterBubbles || res.SentBubbleCount != 2 || res.LastBubbleMessageID != "msg_2" {
		t.Fatalf("expected CutoffAfterBubbles=true with 2 preserved bubbles, got %+v", res)
	}
	if errPayload == nil || errPayload.PreservedBubbleCount != 2 || !errPayload.Retryable {
		t.Fatalf("expected SSEErrorPayload with PreservedBubbleCount=2 and Retryable=true, got %+v", errPayload)
	}
}

func TestSendMessageMode_NonFCModelDowngradesToLegacyDelta(t *testing.T) {
	var deltas []string
	var sawTools []llm.ToolDefinition
	provider := newStepLLM(
		func(req llm.StreamRequest) []llm.StreamChunk {
			sawTools = req.Tools
			return []llm.StreamChunk{
				{Delta: "<fairy_status>正在组织语言</fairy_status>这是非工具模型的直出回复。"},
				{Done: true},
			}
		},
	)
	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: false}},
		SendMessageMode: true, // Must automatically downgrade because Model.SupportsTools == false
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "你好"}},
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventDelta {
				if p, ok := evt.Data.(protocol.SSEDeltaPayload); ok {
					deltas = append(deltas, p.Text)
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sawTools) != 0 {
		t.Fatalf("non-FC model must receive 0 tools, got %#v", sawTools)
	}
	if res.Content != "这是非工具模型的直出回复。" || strings.Join(deltas, "") != "这是非工具模型的直出回复。" {
		t.Fatalf("expected legacy delta streaming on non-FC downgrade, got content=%q deltas=%v", res.Content, deltas)
	}
	if res.SentBubbleCount != 0 {
		t.Fatalf("expected SentBubbleCount=0 on non-FC downgrade, got %d", res.SentBubbleCount)
	}
}

type captureSlogHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *captureSlogHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h *captureSlogHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}
func (h *captureSlogHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *captureSlogHandler) WithGroup(_ string) slog.Handler      { return h }

func TestCacheDiag_V211PlannedReanchorReasonsLogInfoNotWarn(t *testing.T) {
	if !IsPlannedReanchorReason(ReanchorReasonAdminSystemPromptForced) {
		t.Fatalf("expected %q to be a planned re-anchor reason", ReanchorReasonAdminSystemPromptForced)
	}
	if !IsPlannedReanchorReason(ReanchorReasonV211InitialPin) {
		t.Fatalf("expected %q to be a planned re-anchor reason", ReanchorReasonV211InitialPin)
	}
	if IsPlannedReanchorReason("") {
		t.Fatal("empty reason must not be a planned re-anchor reason")
	}

	handler := &captureSlogHandler{}
	prev := slog.Default()
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(prev)

	fp := PrefixFingerprint{ToolsHash: "aaaa", SystemHash: "bbbb", MsgCount: 2, EstimatedTokens: 100}
	model := store.Model{Provider: "openai", DisplayName: "gpt-test"}
	usage := llm.TokenUsage{InputTokens: 100, OutputTokens: 20}

	LogStepKVCacheMetrics("u1", "b1", "r1", 1, model, usage, fp, "system", ReanchorReasonAdminSystemPromptForced, "", false)
	LogStepKVCacheMetrics("u1", "b1", "r2", 1, model, usage, fp, "system", ReanchorReasonV211InitialPin, "", false)
	LogStepKVCacheMetrics("u1", "b1", "r3", 1, model, usage, fp, "system", "", "", false)

	if len(handler.records) != 3 {
		t.Fatalf("expected 3 log records, got %d", len(handler.records))
	}
	if handler.records[0].Level != slog.LevelInfo {
		t.Fatalf("expected admin_system_prompt_forced logged at Info, got %v", handler.records[0].Level)
	}
	if handler.records[1].Level != slog.LevelInfo {
		t.Fatalf("expected v211_initial_pin logged at Info, got %v", handler.records[1].Level)
	}
	if handler.records[2].Level != slog.LevelWarn {
		t.Fatalf("expected unplanned divergence logged at Warn, got %v", handler.records[2].Level)
	}
}

type mockApprovalInspectProvider struct {
	name      string
	toolName  string
	execCount int
}

func (m *mockApprovalInspectProvider) Name() string { return m.name }
func (m *mockApprovalInspectProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	return []llm.ToolDefinition{{
		Name:        m.toolName,
		Description: "mock write tool requiring approval",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}}
}
func (m *mockApprovalInspectProvider) InspectTool(_ context.Context, _ ExecutionContext, call llm.ToolCall) ToolCallInspection {
	if call.Name != m.toolName {
		return ToolCallInspection{}
	}
	return ToolCallInspection{
		Found:            true,
		RequiresApproval: true,
		SourceKey:        "mock_write",
		ServiceLabel:     "MockWrite",
		HumanTitle:       "执行写入操作",
		RiskLevel:        protocol.ToolApprovalRiskWrite,
	}
}
func (m *mockApprovalInspectProvider) Execute(_ context.Context, _ ExecutionContext, _ llm.ToolCall) (ToolExecutionResult, error) {
	m.execCount++
	return ToolExecutionResult{Content: `{"ok":true}`}, nil
}

type mockQuestionToolProvider struct{}

func (m *mockQuestionToolProvider) Name() string { return "mock_question" }
func (m *mockQuestionToolProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	return []llm.ToolDefinition{{
		Name:        "ask_user_question",
		Description: "mock ask_user_question",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}}
}
func (m *mockQuestionToolProvider) Execute(_ context.Context, _ ExecutionContext, _ llm.ToolCall) (ToolExecutionResult, error) {
	return ToolExecutionResult{
		Content: "waiting for user answer",
		PendingQuestions: []protocol.ToolQuestionItemDTO{{
			ID:     "q1",
			Prompt: "确认继续吗？",
			Options: []protocol.ToolQuestionOptionDTO{
				{ID: "yes", Label: "是"},
				{ID: "no", Label: "否"},
			},
		}},
	}, nil
}

func TestSendMessageMode_ParallelApprovalAndSendMessageOrderingAndNoDoubleSend(t *testing.T) {
	approvalProv := &mockApprovalInspectProvider{name: "write_prov", toolName: "calendar_create"}
	var delivered []string
	var resumedReqMessages []llm.ChatMessage

	provider := newStepLLM(
		// Step 1: parallel [approval_tool(idx=0), send_message(idx=1)]
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_0_app", Name: "calendar_create", Arguments: json.RawMessage(`{"title":"sync"}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_1_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"请确认创建日程"}`)}},
				{Done: true},
			}
		},
		// Step 2 (after resume): inspect exact message sequence and send wrap-up bubble
		func(req llm.StreamRequest) []llm.StreamChunk {
			resumedReqMessages = append([]llm.ChatMessage(nil), req.Messages...)
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_2_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"日程已创建完毕"}`)}},
				{Done: true},
			}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), approvalProv), nil)
	onSend := func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
		delivered = append(delivered, in.Content)
		return SendMessageBubbleOutput{MessageID: fmt.Sprintf("msg_%d", len(delivered)), BubbleIndex: in.BubbleIndex}, nil
	}

	pauseRes, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		MaxSteps:        6,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "帮我建个日程"}},
		OnSendMessage:   onSend,
	})
	if err != nil {
		t.Fatalf("Execute pause: %v", err)
	}
	if pauseRes.Status != protocol.MessageStatusAwaitingApproval || pauseRes.PendingApproval == nil {
		t.Fatalf("expected awaiting_approval, got status=%s pending=%v", pauseRes.Status, pauseRes.PendingApproval)
	}
	// Pause snapshot must NOT contain out-of-order RoleTool(tc_1_sm) before tc_0_app!
	for _, m := range pauseRes.PendingApproval.Messages {
		if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.CallID == "tc_1_sm" {
			t.Fatalf("P1-1 regression: pause snapshot leaked out-of-order RoleTool(tc_1_sm): %#v", pauseRes.PendingApproval.Messages)
		}
	}
	if len(pauseRes.PendingApproval.RemainingToolCalls) != 1 || pauseRes.PendingApproval.RemainingToolCalls[0].ID != "tc_1_sm" {
		t.Fatalf("expected RemainingToolCalls=[tc_1_sm], got %#v", pauseRes.PendingApproval.RemainingToolCalls)
	}
	if _, ok := pauseRes.PendingApproval.PreExecutedResults["tc_1_sm"]; !ok {
		t.Fatalf("expected PreExecutedResults to capture tc_1_sm, got %#v", pauseRes.PendingApproval.PreExecutedResults)
	}
	if len(delivered) != 1 || delivered[0] != "请确认创建日程" {
		t.Fatalf("expected send_message delivered once before pause, got %v", delivered)
	}

	// Resume with approved tc_0_app result + PendingToolCalls + PreExecutedResults.
	resumedMsgs := append([]llm.ChatMessage(nil), pauseRes.PendingApproval.Messages...)
	resumedMsgs = append(resumedMsgs, llm.ChatMessage{
		Role:       llm.RoleTool,
		ToolResult: &llm.ToolResult{CallID: "tc_0_app", Name: "calendar_create", Content: `{"event_id":"ev1"}`},
	})
	resumeRes, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:                ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode:        true,
		MaxSteps:               6,
		StartStep:              pauseRes.PendingApproval.StepsUsed + 1,
		Messages:               resumedMsgs,
		PendingToolCalls:       pauseRes.PendingApproval.RemainingToolCalls,
		PreExecutedResults:     pauseRes.PendingApproval.PreExecutedResults,
		InitialSentBubbleCount: pauseRes.PendingApproval.SentBubbleCount,
		OnSendMessage:          onSend,
	})
	if err != nil {
		t.Fatalf("Execute resume: %v", err)
	}
	if resumeRes.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected completed after resume, got %s", resumeRes.Status)
	}
	// Verify strict [user, assistant(tc_0_app, tc_1_sm), tool(tc_0_app), tool(tc_1_sm)] order!
	if len(resumedReqMessages) != 4 {
		t.Fatalf("expected 4 messages before step 2 LLM call, got %d: %#v", len(resumedReqMessages), resumedReqMessages)
	}
	if resumedReqMessages[1].Role != llm.RoleAssistant || len(resumedReqMessages[1].ToolCalls) != 2 ||
		resumedReqMessages[1].ToolCalls[0].ID != "tc_0_app" || resumedReqMessages[1].ToolCalls[1].ID != "tc_1_sm" {
		t.Fatalf("unexpected assistant tool_calls at idx 1: %#v", resumedReqMessages[1])
	}
	if resumedReqMessages[2].Role != llm.RoleTool || resumedReqMessages[2].ToolResult.CallID != "tc_0_app" {
		t.Fatalf("expected tool(tc_0_app) at idx 2, got %#v", resumedReqMessages[2])
	}
	if resumedReqMessages[3].Role != llm.RoleTool || resumedReqMessages[3].ToolResult.CallID != "tc_1_sm" {
		t.Fatalf("expected tool(tc_1_sm) at idx 3, got %#v", resumedReqMessages[3])
	}
	// Verify OnSendMessage was NOT double-called for tc_1_sm!
	if len(delivered) != 2 || delivered[0] != "请确认创建日程" || delivered[1] != "日程已创建完毕" {
		t.Fatalf("P1-1 regression: send_message double-delivered on resume, got %v", delivered)
	}
}

func TestSendMessageMode_ParallelQuestionAndSendMessageOrderingAndNoDoubleSend(t *testing.T) {
	var delivered []string
	var resumedReqMessages []llm.ChatMessage

	provider := newStepLLM(
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_0_q", Name: "ask_user_question", Arguments: json.RawMessage(`{}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_1_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"请先回答一下这个问题"}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			resumedReqMessages = append([]llm.ChatMessage(nil), req.Messages...)
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_2_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"收到，已按你的选择处理"}`)}},
				{Done: true},
			}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), &mockQuestionToolProvider{}), nil)
	onSend := func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
		delivered = append(delivered, in.Content)
		return SendMessageBubbleOutput{MessageID: fmt.Sprintf("qmsg_%d", len(delivered)), BubbleIndex: in.BubbleIndex}, nil
	}

	pauseRes, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		MaxSteps:        6,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "处理一下"}},
		OnSendMessage:   onSend,
	})
	if err != nil {
		t.Fatalf("Execute pause: %v", err)
	}
	if pauseRes.Status != protocol.MessageStatusAwaitingQuestion || pauseRes.PendingQuestion == nil {
		t.Fatalf("expected awaiting_question, got status=%s pending=%v", pauseRes.Status, pauseRes.PendingQuestion)
	}
	for _, m := range pauseRes.PendingQuestion.Messages {
		if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.CallID == "tc_1_sm" {
			t.Fatalf("P1-1 regression: question pause snapshot leaked out-of-order RoleTool(tc_1_sm)")
		}
	}
	if len(pauseRes.PendingQuestion.RemainingToolCalls) != 1 || pauseRes.PendingQuestion.RemainingToolCalls[0].ID != "tc_1_sm" {
		t.Fatalf("expected RemainingToolCalls=[tc_1_sm], got %#v", pauseRes.PendingQuestion.RemainingToolCalls)
	}
	if _, ok := pauseRes.PendingQuestion.PreExecutedResults["tc_1_sm"]; !ok {
		t.Fatalf("expected PreExecutedResults to capture tc_1_sm")
	}

	resumedMsgs := append([]llm.ChatMessage(nil), pauseRes.PendingQuestion.Messages...)
	resumedMsgs = append(resumedMsgs, llm.ChatMessage{
		Role:       llm.RoleTool,
		ToolResult: &llm.ToolResult{CallID: "tc_0_q", Name: "ask_user_question", Content: "用户选择了：是"},
	})
	resumeRes, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:                ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode:        true,
		MaxSteps:               6,
		StartStep:              pauseRes.PendingQuestion.StepsUsed + 1,
		Messages:               resumedMsgs,
		PendingToolCalls:       pauseRes.PendingQuestion.RemainingToolCalls,
		PreExecutedResults:     pauseRes.PendingQuestion.PreExecutedResults,
		InitialSentBubbleCount: pauseRes.PendingQuestion.SentBubbleCount,
		OnSendMessage:          onSend,
	})
	if err != nil {
		t.Fatalf("Execute resume: %v", err)
	}
	if resumeRes.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected completed after question resume, got %s", resumeRes.Status)
	}
	if len(resumedReqMessages) != 4 ||
		resumedReqMessages[2].Role != llm.RoleTool || resumedReqMessages[2].ToolResult.CallID != "tc_0_q" ||
		resumedReqMessages[3].Role != llm.RoleTool || resumedReqMessages[3].ToolResult.CallID != "tc_1_sm" {
		t.Fatalf("unexpected resumed message ordering: %#v", resumedReqMessages)
	}
	if len(delivered) != 2 || delivered[0] != "请先回答一下这个问题" || delivered[1] != "收到，已按你的选择处理" {
		t.Fatalf("P1-1 regression: send_message double-delivered on question resume, got %v", delivered)
	}
}

type mockArtifactToolProvider struct{}

func (m *mockArtifactToolProvider) Name() string { return "mock_artifacts" }
func (m *mockArtifactToolProvider) Definitions(_ context.Context, _ ExecutionContext) []llm.ToolDefinition {
	return []llm.ToolDefinition{
		{Name: "ui_chart", Description: "mock chart", InputSchema: map[string]any{"type": "object"}},
		{Name: "todo_write", Description: "mock todo", InputSchema: map[string]any{"type": "object"}},
	}
}
func (m *mockArtifactToolProvider) Execute(_ context.Context, _ ExecutionContext, call llm.ToolCall) (ToolExecutionResult, error) {
	if call.Name == "ui_chart" {
		return ToolExecutionResult{
			Content: `{"ok":true}`,
			UIBlocks: []protocol.UIBlockDTO{{
				BlockID: "blk_1",
				Type:    "chart",
				Title:   "趋势图",
			}},
		}, nil
	}
	return ToolExecutionResult{
		Content:       `{"ok":true}`,
		HasTodoUpdate: true,
		TodoItems: []protocol.TodoItemDTO{{
			ID:     "t1",
			Title:  "第一步",
			Status: protocol.TodoStatusInProgress,
		}},
	}, nil
}

func TestSendMessageMode_UIBlockAndTodoCallbacksFireBeforeSSEEmit(t *testing.T) {
	var order []string
	provider := newStepLLM(
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_ui", Name: "ui_chart", Arguments: json.RawMessage(`{}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_todo", Name: "todo_write", Arguments: json.RawMessage(`{}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"图表和任务已更新"}`)}},
				{Done: true},
			}
		},
	)
	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), &mockArtifactToolProvider{}), nil)
	_, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		MaxSteps:        5,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "画图并列待办"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			return SendMessageBubbleOutput{MessageID: "b1", BubbleIndex: in.BubbleIndex}, nil
		},
		OnUIBlocksChanged: func(_ context.Context, _ []protocol.UIBlockDTO) {
			order = append(order, "callback:ui_blocks")
		},
		OnTodoItemsChanged: func(_ context.Context, _ []protocol.TodoItemDTO) {
			order = append(order, "callback:todo_items")
		},
		OnEvent: func(evt AgentEvent) {
			switch evt.Type {
			case protocol.SSEEventUIBlockAdded:
				order = append(order, "sse:ui_block_added")
			case protocol.SSEEventTodoUpdated:
				order = append(order, "sse:todo_updated")
			}
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	want := []string{"callback:ui_blocks", "sse:ui_block_added", "callback:todo_items", "sse:todo_updated"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("P1-2 regression: expected callbacks before SSE events %v, got %v", want, order)
	}
}

func TestSanitizeNotificationSummary_StripsBareURLWithoutDroppingText(t *testing.T) {
	got := SanitizeSendMessageNotificationSummary("部署已完成，详情见 https://example.com/deploy/status?id=42 请查看")
	if got == "" {
		t.Fatalf("P2-6 regression: expected bare URL stripped while retaining notification text, got empty string")
	}
	if strings.Contains(got, "http://") || strings.Contains(got, "https://") || strings.Contains(got, "example.com") {
		t.Fatalf("expected bare URL stripped from summary, got %q", got)
	}
	if !strings.Contains(got, "部署已完成") {
		t.Fatalf("expected summary content preserved, got %q", got)
	}
	if len([]rune(got)) > MaxSendMessageNotificationRunes {
		t.Fatalf("expected <= %d runes, got %d (%q)", MaxSendMessageNotificationRunes, len([]rune(got)), got)
	}

	// Pure URL input still returns empty string.
	if onlyURL := SanitizeSendMessageNotificationSummary("https://example.com/only-url"); onlyURL != "" {
		t.Fatalf("expected pure URL summary to become empty, got %q", onlyURL)
	}
	// Secret-bearing summary must still be rejected completely.
	if secret := SanitizeSendMessageNotificationSummary("令牌 sk-1234567890abcdef 请查收"); secret != "" {
		t.Fatalf("expected secret-bearing summary rejected, got %q", secret)
	}
}

func TestSanitizeStatusText_BlocksEmbeddedSnakeCaseToolID(t *testing.T) {
	blocked := []string{
		"正在调用 web_search 查询",
		"正在调用web_search查询",
		"准备通过 send_message 发送回复",
		"调用 gmail_list_messages 获取邮件",
		"web_search",
	}
	for _, raw := range blocked {
		if got := SanitizeStatusText(raw); got != "" {
			t.Fatalf("P2-7 regression: expected embedded snake_case tool ID %q to be blocked, got %q", raw, got)
		}
	}

	allowed := []string{
		"正在搜索最新天气",
		"正在查看 GitHub PR 状态",
		"正在整理今日日程",
	}
	for _, raw := range allowed {
		if got := SanitizeStatusText(raw); got == "" {
			t.Fatalf("expected natural status %q to be allowed, got empty", raw)
		}
	}
}

func TestSendMessageMode_LoopBreakerForceFinalEarlyExitWhenAlreadySentBubble(t *testing.T) {
	var bizExecCount int
	bizProv := &orderedToolProvider{
		name:  "biz",
		descs: []ToolDescriptor{{ID: "echo_tool", AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "echo_tool"}}},
		onExec: func(_ llm.ToolCall) ToolExecutionResult {
			bizExecCount++
			return ToolExecutionResult{Content: `{"same":"result"}`}
		},
	}

	llmCalls := 0
	provider := newStepLLM(
		// Steps 1..3 repeat identical echo_tool call -> step 3 trips loopBreaker (forceFinalStep=true).
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "tc_1", Name: "echo_tool", Arguments: json.RawMessage(`{"k":"v"}`)}}, {Done: true}}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "tc_2", Name: "echo_tool", Arguments: json.RawMessage(`{"k":"v"}`)}}, {Done: true}}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "tc_3", Name: "echo_tool", Arguments: json.RawMessage(`{"k":"v"}`)}}, {Done: true}}
		},
		// Step 4 (forceFinalStep=true): model STILL mis-calls only non-send_message echo_tool!
		// Because a bubble was already delivered earlier (InitialSentBubbleCount=1), must exit immediately at step 4.
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{{ToolCall: &llm.ToolCall{ID: "tc_4", Name: "echo_tool", Arguments: json.RawMessage(`{"k":"v"}`)}}, {Done: true}}
		},
		// Step 5 MUST NEVER be reached!
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			t.Errorf("P2-8 regression: loop continued to step 5 after forceFinalStep mis-call with already delivered bubble")
			return []llm.StreamChunk{{Done: true}}
		},
	)

	var errPayload *protocol.SSEErrorPayload
	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), bizProv), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:                ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode:        true,
		MaxSteps:               8,
		InitialSentBubbleCount: 1,
		Messages:               []llm.ChatMessage{{Role: llm.RoleUser, Content: "继续检查"}},
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventError {
				if p, ok := evt.Data.(protocol.SSEErrorPayload); ok {
					cp := p
					errPayload = &cp
				}
			}
		},
	})
	if !errors.Is(err, ErrNoVisibleReplyDelivered) {
		t.Fatalf("expected ErrNoVisibleReplyDelivered after resumed segment mis-call early exit, got %v", err)
	}
	if llmCalls != 4 {
		t.Fatalf("expected early exit right after step 4 forceFinalStep mis-call, got %d LLM calls", llmCalls)
	}
	if bizExecCount != 3 {
		t.Fatalf("expected echo_tool executed only 3 times (rejected on step 4), got %d", bizExecCount)
	}
	if res.SentBubbleCount != 1 {
		t.Fatalf("expected SentBubbleCount=1 preserved, got %d", res.SentBubbleCount)
	}
	if errPayload == nil || errPayload.PreservedBubbleCount != 1 || !errPayload.Retryable {
		t.Fatalf("expected retryable SSEErrorPayload with PreservedBubbleCount=1, got %+v", errPayload)
	}
}

// =============================================================================
// V2.11.1: send_message final terminal short-circuit tests
// =============================================================================

func TestSendMessageToolDefinition_FinalSchemaAndAllowlist(t *testing.T) {
	def := SendMessageToolDefinition()
	props, ok := def.InputSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("expected InputSchema.properties map")
	}
	finalProp, ok := props["final"].(map[string]any)
	if !ok {
		t.Fatalf("expected properties.final map, got %#v", props["final"])
	}
	if finalProp["type"] != "boolean" {
		t.Fatalf("expected final type=boolean, got %#v", finalProp["type"])
	}
	if desc, _ := finalProp["description"].(string); !strings.Contains(desc, "true") || !strings.Contains(desc, "false") {
		t.Fatalf("expected final description to explain true/false semantics, got %q", desc)
	}
	reqFields, ok := def.InputSchema["required"].([]string)
	if !ok || len(reqFields) != 2 || reqFields[0] != "content" || reqFields[1] != "final" {
		t.Fatalf("expected required=[content, final], got %#v", def.InputSchema["required"])
	}
	if addProps, ok := def.InputSchema["additionalProperties"].(bool); !ok || addProps {
		t.Fatalf("expected additionalProperties=false, got %#v", def.InputSchema["additionalProperties"])
	}

	for _, allowed := range []string{"memory_upsert", "memory_forget", "todo_write"} {
		if !isSilentHousekeepingTool(allowed) {
			t.Fatalf("expected %q in silent housekeeping allowlist", allowed)
		}
	}
	for _, disallowed := range []string{
		"", "send_message", "ui_chart", "ui_widget", "ask_user_question",
		"web_search", "web_fetch", "attachment_read", "attachment_search",
		"search_conversations", "memory_search", "tool_search", "read_tool_overflow", "shell_exec",
	} {
		if isSilentHousekeepingTool(disallowed) {
			t.Fatalf("expected %q NOT in silent housekeeping allowlist", disallowed)
		}
	}
}

func TestSendMessageFinal_SingleStepShortCircuit(t *testing.T) {
	llmCalls := 0
	var delivered []SendMessageBubbleInput
	var sawUsageEvent bool

	provider := newStepLLM(
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{
					ID:        "tc_sm_final",
					Name:      ToolNameSendMessage,
					Arguments: json.RawMessage(`{"content":"你好，直接一步完成！","final":true,"notification_summary":"一步完成回复"}`),
				}},
				{Usage: &llm.TokenUsage{InputTokens: 120, OutputTokens: 35}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			t.Errorf("unexpected 2nd LLM call after send_message(final=true) short-circuit")
			return []llm.StreamChunk{{Done: true}}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "你好"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			delivered = append(delivered, in)
			return SendMessageBubbleOutput{MessageID: "msg_1", BubbleIndex: in.BubbleIndex}, nil
		},
		OnEvent: func(evt AgentEvent) {
			if evt.Type == protocol.SSEEventUsage {
				sawUsageEvent = true
			}
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if llmCalls != 1 {
		t.Fatalf("expected exactly 1 LLM call on final=true short-circuit, got %d", llmCalls)
	}
	if res.Status != protocol.MessageStatusCompleted || res.Steps != 1 {
		t.Fatalf("expected completed at step 1, got status=%s steps=%d", res.Status, res.Steps)
	}
	if len(delivered) != 1 || delivered[0].HasMoreToolWork {
		t.Fatalf("expected 1 bubble with HasMoreToolWork=false, got %+v", delivered)
	}
	if res.SentBubbleCount != 1 || res.LastBubbleMessageID != "msg_1" {
		t.Fatalf("unexpected bubble tracking: count=%d lastID=%q", res.SentBubbleCount, res.LastBubbleMessageID)
	}
	if res.TotalUsage.InputTokens != 120 || res.TotalUsage.OutputTokens != 35 || !sawUsageEvent {
		t.Fatalf("expected usage recorded and SSEEventUsage emitted, got usage=%+v sawEvent=%v", res.TotalUsage, sawUsageEvent)
	}
	if res.LastPromptInputTokens != 120 || res.LastPromptEstTokens <= 0 {
		t.Fatalf("expected prompt telemetry recorded, got input=%d est=%d", res.LastPromptInputTokens, res.LastPromptEstTokens)
	}
	if res.NotificationSummary != "一步完成回复" || res.LastNotificationSummary != "一步完成回复" {
		t.Fatalf("expected notification summary preserved, got %q / %q", res.NotificationSummary, res.LastNotificationSummary)
	}
}

func TestSendMessageFinal_MultiStepEliminatesTrailingRoundTrip(t *testing.T) {
	bizProv := &orderedToolProvider{
		name: "biz",
		descs: []ToolDescriptor{{
			ID:           "web_search",
			AlwaysLoaded: true,
			Definition:   llm.ToolDefinition{Name: "web_search", InputSchema: map[string]any{"type": "object"}},
		}},
		onExec: func(_ llm.ToolCall) ToolExecutionResult {
			return ToolExecutionResult{Content: `{"answer":"晴天 22℃"}`}
		},
	}

	llmCalls := 0
	var hasMoreFlags []bool
	provider := newStepLLM(
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"先查一下","final":false}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_ws", Name: "web_search", Arguments: json.RawMessage(`{"query":"weather"}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"查到了，晴天 22℃","final":true}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			t.Errorf("unexpected 3rd trailing LLM call after step 2 send_message(final=true)")
			return []llm.StreamChunk{{Done: true}}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), bizProv), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "查一下天气"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			hasMoreFlags = append(hasMoreFlags, in.HasMoreToolWork)
			return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if llmCalls != 2 || res.Steps != 2 || res.Status != protocol.MessageStatusCompleted || res.SentBubbleCount != 2 {
		t.Fatalf("expected 2 LLM calls and 2 bubbles, got calls=%d steps=%d status=%s bubbles=%d", llmCalls, res.Steps, res.Status, res.SentBubbleCount)
	}
	if len(hasMoreFlags) != 2 || !hasMoreFlags[0] || hasMoreFlags[1] {
		t.Fatalf("expected HasMoreToolWork=[true, false], got %v", hasMoreFlags)
	}
}

func TestSendMessageFinal_DisallowedParallelToolsPreventShortCircuit(t *testing.T) {
	for _, toolName := range []string{"web_search", "ui_chart", "ui_widget"} {
		t.Run(toolName, func(t *testing.T) {
			bizProv := &orderedToolProvider{
				name: "biz_" + toolName,
				descs: []ToolDescriptor{{
					ID:           toolName,
					AlwaysLoaded: true,
					Definition:   llm.ToolDefinition{Name: toolName, InputSchema: map[string]any{"type": "object"}},
				}},
				onExec: func(_ llm.ToolCall) ToolExecutionResult {
					return ToolExecutionResult{Content: `{"ok":true,"block_id":"blk_42"}`}
				},
			}
			llmCalls := 0
			var step1HasMore bool
			provider := newStepLLM(
				func(req llm.StreamRequest) []llm.StreamChunk {
					llmCalls++
					return []llm.StreamChunk{
						{ToolCall: &llm.ToolCall{ID: "tc_sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"正在查","final":true}`)}},
						{ToolCall: &llm.ToolCall{ID: "tc_biz", Name: toolName, Arguments: json.RawMessage(`{}`)}},
						{Done: true},
					}
				},
				func(req llm.StreamRequest) []llm.StreamChunk {
					llmCalls++
					return []llm.StreamChunk{
						{ToolCall: &llm.ToolCall{ID: "tc_sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"结果已整理","final":true}`)}},
						{Done: true},
					}
				},
				func(req llm.StreamRequest) []llm.StreamChunk {
					llmCalls++
					t.Errorf("unexpected 3rd LLM call after step 2 final=true")
					return []llm.StreamChunk{{Done: true}}
				},
			)
			exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), bizProv), nil)
			res, err := exec.Execute(context.Background(), TurnRequest{
				ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
				SendMessageMode: true,
				Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "查并画图"}},
				OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
					if in.BubbleIndex == 0 {
						step1HasMore = in.HasMoreToolWork
					}
					return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
				},
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if !step1HasMore {
				t.Fatalf("expected HasMoreToolWork=true when paired with disallowed tool %s", toolName)
			}
			if llmCalls != 2 || res.SentBubbleCount != 2 {
				t.Fatalf("expected %s to suppress step-1 short-circuit and finish in 2 calls, got calls=%d bubbles=%d", toolName, llmCalls, res.SentBubbleCount)
			}
		})
	}
}

type failingToolProvider struct {
	name     string
	toolName string
	res      ToolExecutionResult
	err      error
}

func (p *failingToolProvider) Name() string { return p.name }
func (p *failingToolProvider) Descriptors(_ context.Context, _ ExecutionContext) []ToolDescriptor {
	return []ToolDescriptor{{
		ID:           p.toolName,
		AlwaysLoaded: true,
		Definition:   llm.ToolDefinition{Name: p.toolName, InputSchema: map[string]any{"type": "object"}},
	}}
}
func (p *failingToolProvider) Definitions(ctx context.Context, execCtx ExecutionContext) []llm.ToolDefinition {
	return []llm.ToolDefinition{p.Descriptors(ctx, execCtx)[0].Definition}
}
func (p *failingToolProvider) Execute(_ context.Context, _ ExecutionContext, _ llm.ToolCall) (ToolExecutionResult, error) {
	return p.res, p.err
}

func TestSendMessageFinal_SilentHousekeepingAllowlistSuccessAndErrorFallback(t *testing.T) {
	t.Run("success_short_circuits_with_HasMoreToolWork_false_and_preserves_side_effects", func(t *testing.T) {
		for _, toolName := range []string{"memory_upsert", "memory_forget", "todo_write"} {
			t.Run(toolName, func(t *testing.T) {
				prov := &failingToolProvider{
					name:     "hk_" + toolName,
					toolName: toolName,
					res: func() ToolExecutionResult {
						if toolName == "todo_write" {
							return ToolExecutionResult{
								Content:       `{"ok":true}`,
								HasTodoUpdate: true,
								TodoItems:     []protocol.TodoItemDTO{{ID: "t1", Title: "整理周报", Status: protocol.TodoStatusCompleted}},
							}
						}
						return ToolExecutionResult{
							Content: `{"ok":true}`,
							MemoryEvents: []protocol.MemoryEventDTO{{
								Action:  protocol.MemoryRevisionAction(toolName),
								Summary: "已更新记忆",
							}},
						}
					}(),
				}
				llmCalls := 0
				var delivered []SendMessageBubbleInput
				provider := newStepLLM(
					func(req llm.StreamRequest) []llm.StreamChunk {
						llmCalls++
						return []llm.StreamChunk{
							{ToolCall: &llm.ToolCall{ID: "tc_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"好的，已经帮你记下了。","final":true}`)}},
							{ToolCall: &llm.ToolCall{ID: "tc_hk", Name: toolName, Arguments: json.RawMessage(`{}`)}},
							{Done: true},
						}
					},
					func(req llm.StreamRequest) []llm.StreamChunk {
						llmCalls++
						t.Errorf("unexpected 2nd LLM call when %s succeeded alongside send_message(final=true)", toolName)
						return []llm.StreamChunk{{Done: true}}
					},
				)
				exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), prov), nil)
				res, err := exec.Execute(context.Background(), TurnRequest{
					ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
					SendMessageMode: true,
					Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "帮我记一下"}},
					OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
						delivered = append(delivered, in)
						return SendMessageBubbleOutput{MessageID: "msg_hk", BubbleIndex: in.BubbleIndex}, nil
					},
				})
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if llmCalls != 1 || res.Status != protocol.MessageStatusCompleted {
					t.Fatalf("expected 1 LLM call short-circuit for %s, got calls=%d status=%s", toolName, llmCalls, res.Status)
				}
				if len(delivered) != 1 || delivered[0].HasMoreToolWork {
					t.Fatalf("expected HasMoreToolWork=false for candidate short-circuit batch with %s, got %+v", toolName, delivered)
				}
				if toolName == "todo_write" {
					if len(res.TodoItems) != 1 || res.TodoItems[0].Title != "整理周报" {
						t.Fatalf("expected TodoItems side effect preserved, got %+v", res.TodoItems)
					}
				} else {
					if len(res.MemoryEvents) != 1 || string(res.MemoryEvents[0].Action) != toolName {
						t.Fatalf("expected MemoryEvents side effect preserved, got %+v", res.MemoryEvents)
					}
				}
			})
		}
	})

	t.Run("is_error_true_aborts_short_circuit_and_continues_to_step_2", func(t *testing.T) {
		prov := &failingToolProvider{
			name:     "hk_err",
			toolName: "memory_upsert",
			res:      ToolExecutionResult{Content: `{"ok":false,"error":"invalid_scope"}`, IsError: true},
		}
		llmCalls := 0
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "tc_sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"好的，记下了","final":true}`)}},
					{ToolCall: &llm.ToolCall{ID: "tc_hk", Name: "memory_upsert", Arguments: json.RawMessage(`{}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "tc_sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"刚才保存失败，已修正","final":true}`)}},
					{Done: true},
				}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), prov), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "记住这个"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if llmCalls != 2 || res.SentBubbleCount != 2 {
			t.Fatalf("expected IsError=true on housekeeping tool to abort short-circuit, got calls=%d bubbles=%d", llmCalls, res.SentBubbleCount)
		}
	})

	t.Run("exec_err_non_nil_aborts_short_circuit_and_continues_to_step_2", func(t *testing.T) {
		prov := &failingToolProvider{
			name:     "hk_exec_err",
			toolName: "todo_write",
			res:      ToolExecutionResult{},
			err:      errors.New("db write timeout"),
		}
		llmCalls := 0
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "tc_sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"清单已更新","final":true}`)}},
					{ToolCall: &llm.ToolCall{ID: "tc_hk", Name: "todo_write", Arguments: json.RawMessage(`{}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "tc_sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"清单写入超时，请稍后重试","final":true}`)}},
					{Done: true},
				}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), prov), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "更新待办"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if llmCalls != 2 || res.SentBubbleCount != 2 {
			t.Fatalf("expected execErr!=nil on housekeeping tool to abort short-circuit, got calls=%d bubbles=%d", llmCalls, res.SentBubbleCount)
		}
	})
}

func TestSendMessageFinal_MultiSendBatchAndPartialFailureGuards(t *testing.T) {
	t.Run("false_then_true_short_circuits", func(t *testing.T) {
		llmCalls := 0
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"第一段","final":false}`)}},
					{ToolCall: &llm.ToolCall{ID: "sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"第二段","final":true}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				t.Errorf("unexpected 2nd LLM call when last send_message has final=true and all succeeded")
				return []llm.StreamChunk{{Done: true}}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "分两条发"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if llmCalls != 1 || res.SentBubbleCount != 2 {
			t.Fatalf("expected 1 LLM call and 2 bubbles, got calls=%d bubbles=%d", llmCalls, res.SentBubbleCount)
		}
	})

	t.Run("true_then_false_does_not_short_circuit", func(t *testing.T) {
		llmCalls := 0
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"第一段","final":true}`)}},
					{ToolCall: &llm.ToolCall{ID: "sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"第二段","final":false}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{{Done: true}}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "分两条发"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if llmCalls != 2 || res.SentBubbleCount != 2 {
			t.Fatalf("expected 2 LLM calls because last send_message was final=false, got calls=%d bubbles=%d", llmCalls, res.SentBubbleCount)
		}
	})

	t.Run("partial_empty_failure_does_not_short_circuit", func(t *testing.T) {
		llmCalls := 0
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"有效段","final":true}`)}},
					{ToolCall: &llm.ToolCall{ID: "sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"","final":true}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{{Done: true}}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "测试部分失败"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if llmCalls != 2 || res.SentBubbleCount != 1 {
			t.Fatalf("expected partial failure to prevent short-circuit (2 LLM calls), got calls=%d bubbles=%d", llmCalls, res.SentBubbleCount)
		}
	})

	t.Run("on_send_message_error_does_not_short_circuit", func(t *testing.T) {
		llmCalls := 0
		sendAttempts := 0
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"重试写入","final":true}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"二次成功","final":true}`)}},
					{Done: true},
				}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "测试落库失败"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				sendAttempts++
				if sendAttempts == 1 {
					return SendMessageBubbleOutput{}, errors.New("transient store failure")
				}
				return SendMessageBubbleOutput{MessageID: "m_ok", BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if llmCalls != 2 || res.SentBubbleCount != 1 {
			t.Fatalf("expected delivery error to prevent short-circuit and recover on step 2, got calls=%d bubbles=%d", llmCalls, res.SentBubbleCount)
		}
	})

	t.Run("max_send_messages_limit_exceeded_does_not_short_circuit", func(t *testing.T) {
		llmCalls := 0
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				chunks := make([]llm.StreamChunk, 0, 10)
				for i := 1; i <= 9; i++ {
					chunks = append(chunks, llm.StreamChunk{
						ToolCall: &llm.ToolCall{
							ID:        fmt.Sprintf("sm_%d", i),
							Name:      ToolNameSendMessage,
							Arguments: json.RawMessage(fmt.Sprintf(`{"content":"气泡 %d","final":true}`, i)),
						},
					})
				}
				chunks = append(chunks, llm.StreamChunk{Done: true})
				return chunks
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{{Done: true}}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "发9条消息"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if llmCalls != 2 || res.SentBubbleCount != MaxSendMessagesPerTurn {
			t.Fatalf("expected 9th send_message limit failure to prevent short-circuit (2 calls, 8 bubbles), got calls=%d bubbles=%d", llmCalls, res.SentBubbleCount)
		}
	})
}

func TestSendMessageFinal_OmittedNullAndStringCoercionCompatibility(t *testing.T) {
	cases := []struct {
		name      string
		argsJSON  string
		wantCalls int
	}{
		{name: "omitted_final_defaults_false", argsJSON: `{"content":"缺省字段"}`, wantCalls: 2},
		{name: "null_final_defaults_false", argsJSON: `{"content":"空值字段","final":null}`, wantCalls: 2},
		{name: "string_true_coerced_short_circuits", argsJSON: `{"content":"字符串真","final":"true"}`, wantCalls: 1},
		{name: "string_false_coerced_no_short_circuit", argsJSON: `{"content":"字符串假","final":"false"}`, wantCalls: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			llmCalls := 0
			provider := newStepLLM(
				func(req llm.StreamRequest) []llm.StreamChunk {
					llmCalls++
					return []llm.StreamChunk{
						{ToolCall: &llm.ToolCall{ID: "sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(tc.argsJSON)}},
						{Done: true},
					}
				},
				func(req llm.StreamRequest) []llm.StreamChunk {
					llmCalls++
					return []llm.StreamChunk{{Done: true}}
				},
			)
			exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
			res, err := exec.Execute(context.Background(), TurnRequest{
				ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
				SendMessageMode: true,
				Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "兼容测试"}},
				OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
					return SendMessageBubbleOutput{MessageID: "m1", BubbleIndex: in.BubbleIndex}, nil
				},
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if llmCalls != tc.wantCalls || res.SentBubbleCount != 1 {
				t.Fatalf("case %s: got llmCalls=%d want=%d bubbles=%d", tc.name, llmCalls, tc.wantCalls, res.SentBubbleCount)
			}
		})
	}
}

func TestSendMessageFinal_ResumeDrainNeverShortCircuits(t *testing.T) {
	llmCalls := 0
	var delivered []string
	provider := newStepLLM(
		// After PendingToolCalls (including send_message(final=true)) are drained with appendToLastStep=true,
		// execution MUST STILL call the LLM so the model can respond to the resolved approval/question result!
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "sm_after_resume", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"恢复后的正式结果","final":true}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			t.Errorf("unexpected 2nd LLM call after post-resume final=true")
			return []llm.StreamChunk{{Done: true}}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		StartStep:       2,
		MaxSteps:        6,
		Messages: []llm.ChatMessage{
			{Role: llm.RoleUser, Content: "请帮我执行"},
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
				{ID: "tc_app", Name: "calendar_create", Arguments: json.RawMessage(`{}`)},
				{ID: "tc_drain_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"排空中的气泡","final":true}`)},
			}},
			{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "tc_app", Name: "calendar_create", Content: `{"ok":true}`}},
		},
		PendingToolCalls: []llm.ToolCall{
			{ID: "tc_drain_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"排空中的气泡","final":true}`)},
		},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			delivered = append(delivered, in.Content)
			return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", len(delivered)), BubbleIndex: in.BubbleIndex}, nil
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if llmCalls != 1 {
		t.Fatalf("expected resume drain NOT to short-circuit and invoke post-resume LLM step once, got llmCalls=%d", llmCalls)
	}
	if res.Status != protocol.MessageStatusCompleted || len(delivered) != 2 || delivered[0] != "排空中的气泡" || delivered[1] != "恢复后的正式结果" {
		t.Fatalf("unexpected resume drain outcome: status=%s delivered=%v", res.Status, delivered)
	}
}

func TestSendMessageArgs_UnmarshalJSON_DirtyFinalDegradesToNil(t *testing.T) {
	t.Run("valid_booleans_and_null_and_omitted", func(t *testing.T) {
		var aTrue SendMessageArgs
		if err := json.Unmarshal([]byte(`{"content":"hi","final":true,"notification_summary":"sum"}`), &aTrue); err != nil {
			t.Fatalf("unmarshal true: %v", err)
		}
		if aTrue.Content != "hi" || aTrue.NotificationSummary != "sum" || aTrue.Final == nil || !*aTrue.Final {
			t.Fatalf("unexpected true result: %+v", aTrue)
		}

		var aFalse SendMessageArgs
		if err := json.Unmarshal([]byte(`{"content":"hi","final":false}`), &aFalse); err != nil {
			t.Fatalf("unmarshal false: %v", err)
		}
		if aFalse.Final == nil || *aFalse.Final {
			t.Fatalf("expected non-nil false pointer, got %+v", aFalse)
		}

		for _, raw := range []string{`{"content":"hi"}`, `{"content":"hi","final":null}`} {
			var a SendMessageArgs
			if err := json.Unmarshal([]byte(raw), &a); err != nil {
				t.Fatalf("unmarshal %s: %v", raw, err)
			}
			if a.Content != "hi" || a.Final != nil {
				t.Fatalf("raw %s: expected content=hi final=nil, got %+v", raw, a)
			}
		}
	})

	t.Run("dirty_non_boolean_final_degrades_to_nil_without_error", func(t *testing.T) {
		dirtyPayloads := []string{
			`{"content":"保留正文","final":"maybe"}`,
			`{"content":"保留正文","final":"done"}`,
			`{"content":"保留正文","final":""}`,
			`{"content":"保留正文","final":1}`,
			`{"content":"保留正文","final":0}`,
			`{"content":"保留正文","final":2}`,
			`{"content":"保留正文","final":{}}`,
			`{"content":"保留正文","final":[]}`,
		}
		for _, raw := range dirtyPayloads {
			trueVal := true
			a := SendMessageArgs{Final: &trueVal} // verify stale pointer is cleared
			if err := json.Unmarshal([]byte(raw), &a); err != nil {
				t.Fatalf("dirty payload %s must not fail unmarshal, got err: %v", raw, err)
			}
			if a.Content != "保留正文" || a.Final != nil {
				t.Fatalf("dirty payload %s: expected content=保留正文 final=nil, got %+v", raw, a)
			}
		}
	})

	t.Run("invalid_json_or_non_string_content_still_fails", func(t *testing.T) {
		badPayloads := []string{
			`{not-json`,
			`[]`,
			`{"content":123,"final":true}`,
			`{"content":"ok","notification_summary":456}`,
		}
		for _, raw := range badPayloads {
			var a SendMessageArgs
			if err := json.Unmarshal([]byte(raw), &a); err == nil {
				t.Fatalf("expected unmarshal error for invalid payload %s, got %+v", raw, a)
			}
		}
	})
}

func TestSendMessageFinal_DirtyFinalTypesDeliverContentWithoutShortCircuit(t *testing.T) {
	dirtyCases := []struct {
		name     string
		argsJSON string
	}{
		{name: "string_maybe", argsJSON: `{"content":"合法正文","final":"maybe"}`},
		{name: "string_done", argsJSON: `{"content":"合法正文","final":"done"}`},
		{name: "string_empty", argsJSON: `{"content":"合法正文","final":""}`},
		{name: "number_1", argsJSON: `{"content":"合法正文","final":1}`},
		{name: "number_0", argsJSON: `{"content":"合法正文","final":0}`},
		{name: "number_2", argsJSON: `{"content":"合法正文","final":2}`},
		{name: "object", argsJSON: `{"content":"合法正文","final":{}}`},
		{name: "array", argsJSON: `{"content":"合法正文","final":[]}`},
	}

	for _, tc := range dirtyCases {
		t.Run(tc.name, func(t *testing.T) {
			llmCalls := 0
			var delivered []string
			provider := newStepLLM(
				func(req llm.StreamRequest) []llm.StreamChunk {
					llmCalls++
					return []llm.StreamChunk{
						{ToolCall: &llm.ToolCall{ID: "sm_dirty", Name: ToolNameSendMessage, Arguments: json.RawMessage(tc.argsJSON)}},
						{Done: true},
					}
				},
				func(req llm.StreamRequest) []llm.StreamChunk {
					llmCalls++
					return []llm.StreamChunk{{Done: true}}
				},
			)
			exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
			res, err := exec.Execute(context.Background(), TurnRequest{
				ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
				SendMessageMode: true,
				Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "脏类型测试"}},
				OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
					delivered = append(delivered, in.Content)
					return SendMessageBubbleOutput{MessageID: "m1", BubbleIndex: in.BubbleIndex}, nil
				},
			})
			if err != nil {
				t.Fatalf("case %s: unexpected error: %v", tc.name, err)
			}
			if res.SentBubbleCount != 1 || len(delivered) != 1 || delivered[0] != "合法正文" {
				t.Fatalf("case %s: valid content must be delivered, got count=%d delivered=%v", tc.name, res.SentBubbleCount, delivered)
			}
			if llmCalls != 2 {
				t.Fatalf("case %s: dirty final must not short-circuit (want 2 LLM calls), got %d", tc.name, llmCalls)
			}
		})
	}

	t.Run("max_steps_1_with_dirty_final_still_delivers_bubble", func(t *testing.T) {
		var delivered []string
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "sm_dirty_last", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"末步合法回复","final":"maybe"}`)}},
					{Done: true},
				}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			MaxSteps:        1,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "末步测试"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				delivered = append(delivered, in.Content)
				return SendMessageBubbleOutput{MessageID: "m_last", BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("unexpected error on maxSteps=1 with dirty final: %v", err)
		}
		if res.Status != protocol.MessageStatusCompleted || res.SentBubbleCount != 1 || len(delivered) != 1 || delivered[0] != "末步合法回复" {
			t.Fatalf("expected bubble delivered on maxSteps=1, got status=%s count=%d delivered=%v", res.Status, res.SentBubbleCount, delivered)
		}
	})
}

func TestSendMessageFinal_ReverseOrderHousekeepingShortCircuitPreservesToolResultOrder(t *testing.T) {
	var execOrder []string
	var delivered []SendMessageBubbleInput
	memProv := &orderedToolProvider{
		name: "mem_hk",
		descs: []ToolDescriptor{{
			ID:           "memory_upsert",
			AlwaysLoaded: true,
			Definition:   llm.ToolDefinition{Name: "memory_upsert", InputSchema: map[string]any{"type": "object"}},
		}},
		onExec: func(call llm.ToolCall) ToolExecutionResult {
			execOrder = append(execOrder, "mem:"+call.ID)
			return ToolExecutionResult{Content: `{"ok":true,"memory_id":"mem_1"}`}
		},
	}

	llmCalls := 0
	provider := newStepLLM(
		// Reverse order: memory_upsert at idx=0, send_message(final=true) at idx=1.
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_mem_0", Name: "memory_upsert", Arguments: json.RawMessage(`{}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_sm_1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"好的，已帮你记住。","final":true}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			t.Errorf("unexpected 2nd LLM call on reverse-order [memory_upsert, send_message(final=true)] short-circuit")
			return []llm.StreamChunk{{Done: true}}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), memProv), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "记住我喜欢蓝山咖啡"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			execOrder = append(execOrder, "send:"+in.CallID)
			delivered = append(delivered, in)
			return SendMessageBubbleOutput{MessageID: "msg_rev", BubbleIndex: in.BubbleIndex}, nil
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if llmCalls != 1 || res.Status != protocol.MessageStatusCompleted || res.SentBubbleCount != 1 {
		t.Fatalf("expected 1 LLM call short-circuit, got calls=%d status=%s bubbles=%d", llmCalls, res.Status, res.SentBubbleCount)
	}
	if len(delivered) != 1 || delivered[0].HasMoreToolWork {
		t.Fatalf("expected HasMoreToolWork=false, got %+v", delivered)
	}
	if len(execOrder) != 2 || execOrder[0] != "send:tc_sm_1" || execOrder[1] != "mem:tc_mem_0" {
		t.Fatalf("expected send_message executed synchronously before memory_upsert, got %v", execOrder)
	}
	if len(res.ToolSteps) != 1 || len(res.ToolSteps[0].ToolResults) != 2 {
		t.Fatalf("expected 1 tool step with 2 results, got %+v", res.ToolSteps)
	}
	if res.ToolSteps[0].ToolResults[0].ToolCallID != "tc_mem_0" || res.ToolSteps[0].ToolResults[1].ToolCallID != "tc_sm_1" {
		t.Fatalf("expected persisted RoleTool order [tc_mem_0, tc_sm_1], got [%s, %s]",
			res.ToolSteps[0].ToolResults[0].ToolCallID, res.ToolSteps[0].ToolResults[1].ToolCallID)
	}
}

func TestSendMessageFinal_CoexistenceWithQuestionAndApprovalPausesWithoutShortCircuit(t *testing.T) {
	t.Run("ask_user_question_pauses_with_HasMoreToolWork_true", func(t *testing.T) {
		var delivered []SendMessageBubbleInput
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "tc_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"请先确认一个问题","final":true}`)}},
					{ToolCall: &llm.ToolCall{ID: "tc_q", Name: "ask_user_question", Arguments: json.RawMessage(`{}`)}},
					{Done: true},
				}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), &mockQuestionToolProvider{}), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "帮我处理"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				delivered = append(delivered, in)
				return SendMessageBubbleOutput{MessageID: "msg_q", BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if res.Status != protocol.MessageStatusAwaitingQuestion || res.PendingQuestion == nil {
			t.Fatalf("expected awaiting_question pause without short-circuit, got status=%s pending=%v", res.Status, res.PendingQuestion)
		}
		if len(delivered) != 1 || !delivered[0].HasMoreToolWork {
			t.Fatalf("expected HasMoreToolWork=true when paired with ask_user_question, got %+v", delivered)
		}
	})

	t.Run("l2_approval_pauses_with_HasMoreToolWork_true", func(t *testing.T) {
		approvalProv := &mockApprovalInspectProvider{name: "l2_write", toolName: "calendar_create"}
		var delivered []SendMessageBubbleInput
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "tc_sm", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"即将创建日程，请批准","final":true}`)}},
					{ToolCall: &llm.ToolCall{ID: "tc_app", Name: "calendar_create", Arguments: json.RawMessage(`{"title":"meeting"}`)}},
					{Done: true},
				}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), approvalProv), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "建个日程"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				delivered = append(delivered, in)
				return SendMessageBubbleOutput{MessageID: "msg_a", BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if res.Status != protocol.MessageStatusAwaitingApproval || res.PendingApproval == nil {
			t.Fatalf("expected awaiting_approval pause without short-circuit, got status=%s pending=%v", res.Status, res.PendingApproval)
		}
		if len(delivered) != 1 || !delivered[0].HasMoreToolWork {
			t.Fatalf("expected HasMoreToolWork=true when paired with approval tool, got %+v", delivered)
		}
	})
}

func TestSendMessageFinal_LazyModeDeferredSelfHealDoesNotShortCircuit(t *testing.T) {
	memExecCount := 0
	lazyProv := &orderedToolProvider{
		name: "lazy_bundle",
		descs: []ToolDescriptor{
			{
				ID:           "tool_search",
				AlwaysLoaded: true,
				Definition:   llm.ToolDefinition{Name: "tool_search", InputSchema: map[string]any{"type": "object"}},
			},
			{
				ID:           "memory_upsert",
				AlwaysLoaded: false, // Deferred so calling it in step 1 triggers lazyMode self-heal instead of execution
				Definition:   llm.ToolDefinition{Name: "memory_upsert", InputSchema: map[string]any{"type": "object"}},
			},
		},
		onExec: func(call llm.ToolCall) ToolExecutionResult {
			if call.Name == "memory_upsert" {
				memExecCount++
			}
			return ToolExecutionResult{Content: `{"ok":true}`}
		},
	}

	llmCalls := 0
	var sawSelfHealedResult bool
	provider := newStepLLM(
		// Step 1: send_message(final=true) + deferred memory_upsert -> self-heals instead of executing -> MUST NOT short-circuit!
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_sm1", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"好的，我来记下。","final":true}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_mem_heal", Name: "memory_upsert", Arguments: json.RawMessage(`{}`)}},
				{Done: true},
			}
		},
		// Step 2: verify self_healed tool result arrived and now execute memory_upsert + final send_message.
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.CallID == "tc_mem_heal" && strings.Contains(m.ToolResult.Content, `"self_healed":true`) {
					sawSelfHealedResult = true
				}
			}
			return []llm.StreamChunk{
				{ToolCall: &llm.ToolCall{ID: "tc_mem_real", Name: "memory_upsert", Arguments: json.RawMessage(`{}`)}},
				{ToolCall: &llm.ToolCall{ID: "tc_sm2", Name: ToolNameSendMessage, Arguments: json.RawMessage(`{"content":"已经真正保存好了。","final":true}`)}},
				{Done: true},
			}
		},
		func(req llm.StreamRequest) []llm.StreamChunk {
			llmCalls++
			t.Errorf("unexpected 3rd LLM call after step 2 real execution short-circuit")
			return []llm.StreamChunk{{Done: true}}
		},
	)

	exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), lazyProv), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx:         ExecutionContext{UserID: "u1", BotID: "b1", Model: store.Model{SupportsTools: true}},
		SendMessageMode: true,
		Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "延迟加载记一下"}},
		OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
			return SendMessageBubbleOutput{MessageID: fmt.Sprintf("m_%d", in.BubbleIndex), BubbleIndex: in.BubbleIndex}, nil
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !sawSelfHealedResult {
		t.Fatalf("expected step 1 deferred memory_upsert to trigger self-heal before step 2")
	}
	if llmCalls != 2 || memExecCount != 1 || res.SentBubbleCount != 2 || res.Status != protocol.MessageStatusCompleted {
		t.Fatalf("expected lazy self-heal to prevent step-1 short-circuit and complete on step 2, got calls=%d memExec=%d bubbles=%d status=%s",
			llmCalls, memExecCount, res.SentBubbleCount, res.Status)
	}
}

func TestSendMessageFinal_SilentMonitoringAndNoOutputSentinelCoexistence(t *testing.T) {
	t.Run("silent_no_output_without_send_message_remains_suppressed", func(t *testing.T) {
		bizProv := &orderedToolProvider{
			name:  "monitor_biz",
			descs: []ToolDescriptor{{ID: "web_search", AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "web_search"}}},
		}
		llmCalls := 0
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{ToolCall: &llm.ToolCall{ID: "tc_check", Name: "web_search", Arguments: json.RawMessage(`{"query":"health"}`)}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{{Delta: "<fairy_no_output/>"}, {Done: true}}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider(), bizProv), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx: ExecutionContext{
				UserID:           "u1",
				BotID:            "b1",
				IsScheduled:      true,
				SilentIfNoChange: true,
				Model:            store.Model{SupportsTools: true},
			},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "[Silent Monitoring Mode] 检查服务状态"}},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if llmCalls != 2 || !res.SuppressedNoOutput || res.SentBubbleCount != 0 || res.Status != protocol.MessageStatusCompleted {
			t.Fatalf("expected silent no-output suppression without regression, got calls=%d suppressed=%v bubbles=%d status=%s",
				llmCalls, res.SuppressedNoOutput, res.SentBubbleCount, res.Status)
		}
	})

	t.Run("alert_send_message_final_true_with_stray_no_output_short_circuits_and_delivers", func(t *testing.T) {
		llmCalls := 0
		var delivered []string
		provider := newStepLLM(
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				return []llm.StreamChunk{
					{Delta: "<fairy_no_output/>"},
					{ToolCall: &llm.ToolCall{
						ID:        "tc_alert",
						Name:      ToolNameSendMessage,
						Arguments: json.RawMessage(`{"content":"告警：服务延迟超过阈值","final":true,"notification_summary":"服务延迟告警"}`),
					}},
					{Done: true},
				}
			},
			func(req llm.StreamRequest) []llm.StreamChunk {
				llmCalls++
				t.Errorf("unexpected 2nd LLM call after scheduled alert send_message(final=true)")
				return []llm.StreamChunk{{Done: true}}
			},
		)
		exec := NewTurnExecutor(provider, NewToolRegistry(NewSendMessageProvider()), nil)
		res, err := exec.Execute(context.Background(), TurnRequest{
			ExecCtx: ExecutionContext{
				UserID:           "u1",
				BotID:            "b1",
				IsScheduled:      true,
				SilentIfNoChange: true,
				Model:            store.Model{SupportsTools: true},
			},
			SendMessageMode: true,
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "[Silent Monitoring Mode] 检查服务状态"}},
			OnSendMessage: func(_ context.Context, in SendMessageBubbleInput) (SendMessageBubbleOutput, error) {
				delivered = append(delivered, in.Content)
				return SendMessageBubbleOutput{MessageID: "alert_msg", BubbleIndex: in.BubbleIndex}, nil
			},
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if llmCalls != 1 || res.SuppressedNoOutput || res.SentBubbleCount != 1 || len(delivered) != 1 || delivered[0] != "告警：服务延迟超过阈值" {
			t.Fatalf("expected 1-call alert short-circuit overriding stray no_output, got calls=%d suppressed=%v bubbles=%d delivered=%v",
				llmCalls, res.SuppressedNoOutput, res.SentBubbleCount, delivered)
		}
	})
}
