package chat

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type p23ApprovalToolProvider struct {
	executed chan string
}

func (p *p23ApprovalToolProvider) Name() string { return "p23_approval" }

func (p *p23ApprovalToolProvider) Descriptors(_ context.Context, _ agent.ExecutionContext) []agent.ToolDescriptor {
	return []agent.ToolDescriptor{{
		ID:           "p23_write",
		Source:       agent.ToolSourceBuiltinServer,
		SourceKey:    "p23",
		Target:       agent.ExecutionTargetServer,
		RiskLevel:    agent.RiskL2Write,
		AlwaysLoaded: true,
		Definition: llm.ToolDefinition{
			Name:        "p23_write",
			Description: "test write tool",
			InputSchema: map[string]any{"type": "object"},
		},
	}}
}

func (p *p23ApprovalToolProvider) Definitions(ctx context.Context, execCtx agent.ExecutionContext) []llm.ToolDefinition {
	descs := p.Descriptors(ctx, execCtx)
	out := make([]llm.ToolDefinition, len(descs))
	for i, d := range descs {
		out[i] = d.Definition
	}
	return out
}

func (p *p23ApprovalToolProvider) InspectTool(_ context.Context, _ agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	if call.Name != "p23_write" {
		return agent.ToolCallInspection{}
	}
	return agent.ToolCallInspection{
		Found:            true,
		SourceKey:        "p23",
		ServiceLabel:     "P23",
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		ExecutionTarget:  string(agent.ExecutionTargetServer),
		HumanTitle:       "Write test",
	}
}

func (p *p23ApprovalToolProvider) Execute(_ context.Context, _ agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	if p.executed != nil {
		p.executed <- call.ID
	}
	return agent.ToolExecutionResult{Content: "write-done"}, nil
}

type p23ApprovedExecutor struct {
	executed chan string
}

func (e *p23ApprovedExecutor) ExecuteApprovedTool(_ context.Context, _, _, _, toolName string, _ json.RawMessage, _ string) (string, string, bool, error) {
	if e.executed != nil {
		e.executed <- toolName
	}
	return "write-done", "write-done", false, nil
}

type p23QuestionToolProvider struct{}

func (p *p23QuestionToolProvider) Name() string { return "p23_question" }

func (p *p23QuestionToolProvider) Descriptors(_ context.Context, _ agent.ExecutionContext) []agent.ToolDescriptor {
	return []agent.ToolDescriptor{{
		ID:           "ask_user_question",
		Source:       agent.ToolSourceBuiltinServer,
		SourceKey:    "builtin:ui",
		Target:       agent.ExecutionTargetServer,
		RiskLevel:    agent.RiskL0UI,
		AlwaysLoaded: true,
		Definition: llm.ToolDefinition{
			Name:        "ask_user_question",
			Description: "ask user",
			InputSchema: map[string]any{"type": "object"},
		},
	}}
}

func (p *p23QuestionToolProvider) Definitions(ctx context.Context, execCtx agent.ExecutionContext) []llm.ToolDefinition {
	descs := p.Descriptors(ctx, execCtx)
	out := make([]llm.ToolDefinition, len(descs))
	for i, d := range descs {
		out[i] = d.Definition
	}
	return out
}

func (p *p23QuestionToolProvider) Execute(_ context.Context, _ agent.ExecutionContext, _ llm.ToolCall) (agent.ToolExecutionResult, error) {
	return agent.ToolExecutionResult{
		Content: "waiting for user",
		PendingQuestions: []protocol.ToolQuestionItemDTO{{
			ID:     "q1",
			Prompt: "Which format?",
			Options: []protocol.ToolQuestionOptionDTO{
				{ID: "md", Label: "Markdown"},
			},
		}},
	}, nil
}

func TestV27_R1_P2_3_ApprovalAndQuestionResumePreserveCeilingFreezeAndCompactionState(t *testing.T) {
	ctx := context.Background()

	t.Run("resolve_compaction_ceiling_and_pending_snapshot_fields", func(t *testing.T) {
		st := store.NewMemoryStore()
		if got := chatctx.ResolveCompactionCeiling(ctx, st); got != chatctx.DefaultCompactionCeiling {
			t.Fatalf("expected default compaction ceiling %d, got %d", chatctx.DefaultCompactionCeiling, got)
		}
		raw, _ := json.Marshal(48_000)
		if _, err := st.SetSetting(ctx, "compaction_ceiling", raw); err != nil {
			t.Fatalf("SetSetting: %v", err)
		}
		if got := chatctx.ResolveCompactionCeiling(ctx, st); got != 48_000 {
			t.Fatalf("expected configured compaction ceiling 48000, got %d", got)
		}

		// Verify TurnExecutor preserves FreezeToolExpansion and CompactionState in both PendingApproval & PendingQuestion.
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, callNum int) llm.FakeStreamStep {
			if callNum == 0 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{ID: "tc-appr", Name: "p23_write", Arguments: json.RawMessage(`{}`)}},
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "tc-q", Name: "ask_user_question", Arguments: json.RawMessage(`{}`)}},
			}
		}
		router := llm.NewRouter(st, nil, nil)
		router.RegisterProvider(protocol.ProviderAnthropic, fp)
		reg := agent.NewToolRegistry(&p23ApprovalToolProvider{}, &p23QuestionToolProvider{})
		exec := agent.NewTurnExecutor(router, reg, nil)
		mod := store.Model{Provider: protocol.ProviderAnthropic, ProviderModelID: "claude-sonnet-4", SupportsTools: true, ContextWindow: 200_000}

		resAppr, err := exec.Execute(ctx, agent.TurnRequest{
			ExecCtx: agent.ExecutionContext{
				UserID:              "u1",
				BotID:               "b1",
				Model:               mod,
				FreezeToolExpansion: true,
			},
			SystemPrefix:    "sys",
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "write"}},
			CompactionState: store.CompactionStateVerify,
		})
		if err != nil || resAppr.PendingApproval == nil {
			t.Fatalf("expected PendingApproval, got res=%+v err=%v", resAppr, err)
		}
		if !resAppr.PendingApproval.FreezeToolExpansion || resAppr.PendingApproval.CompactionState != store.CompactionStateVerify {
			t.Fatalf("P2-3 regression: PendingApproval lost FreezeToolExpansion=%v or CompactionState=%q",
				resAppr.PendingApproval.FreezeToolExpansion, resAppr.PendingApproval.CompactionState)
		}

		resQ, err := exec.Execute(ctx, agent.TurnRequest{
			ExecCtx: agent.ExecutionContext{
				UserID:              "u1",
				BotID:               "b1",
				Model:               mod,
				FreezeToolExpansion: true,
			},
			SystemPrefix:    "sys",
			Messages:        []llm.ChatMessage{{Role: llm.RoleUser, Content: "ask"}},
			CompactionState: store.CompactionStateSuspended,
		})
		if err != nil || resQ.PendingQuestion == nil {
			t.Fatalf("expected PendingQuestion, got res=%+v err=%v", resQ, err)
		}
		if !resQ.PendingQuestion.FreezeToolExpansion || resQ.PendingQuestion.CompactionState != store.CompactionStateSuspended {
			t.Fatalf("P2-3 regression: PendingQuestion lost FreezeToolExpansion=%v or CompactionState=%q",
				resQ.PendingQuestion.FreezeToolExpansion, resQ.PendingQuestion.CompactionState)
		}
	})

	t.Run("approval_resume_uses_configured_ceiling_and_restores_state", func(t *testing.T) {
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, callNum int) llm.FakeStreamStep {
			if callNum == 0 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{ID: "tc-a1", Name: "p23_write", Arguments: json.RawMessage(`{}`)}},
				}
			}
			if lastMsgIsSendMessageResult(req) {
				return llm.FakeStreamStep{}
			}
			return sendMsgStep("tc-resumed-ok", "resumed-ok", llm.TokenUsage{InputTokens: 1000, OutputTokens: 50})
		}
		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		// Configure a custom compaction ceiling in system_settings.
		rawCeil, _ := json.Marshal(64_000)
		_, _ = st.SetSetting(ctx, "compaction_ceiling", rawCeil)

		// Pre-create an open segment with high real prompt tokens so FreezeToolExpansion=true and CompactionState=verify.
		seg, err := st.CreateTopicSegment(ctx, store.TopicSegment{
			BotID:                 bot1.ID,
			UserID:                "user-1",
			StartSeq:              1,
			EndSeq:                1,
			Status:                store.TopicSegmentOpen,
			CompactionState:       store.CompactionStateVerify,
			LastPromptInputTokens: 40_000,
		})
		if err != nil {
			t.Fatalf("CreateTopicSegment: %v", err)
		}
		_ = seg

		execCh := make(chan string, 1)
		svc.RegisterToolProvider(&p23ApprovalToolProvider{executed: execCh})
		svc.SetApprovedToolExecutor(&p23ApprovedExecutor{executed: execCh})

		res, err := svc.SendMessage(ctx, "user-1", bot1.ID, protocol.SendMessageRequest{Content: "please write"})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		waitRunDone(t, svc, res.RunID)

		pendingStatus := protocol.ToolApprovalPending
		approvals, err := st.ListToolApprovalsByBot(ctx, "user-1", bot1.ID, &pendingStatus)
		if err != nil || len(approvals) != 1 {
			t.Fatalf("expected 1 pending approval, got %d err=%v", len(approvals), err)
		}
		decided, err := svc.ApproveToolApproval(ctx, "user-1", "sess-1", approvals[0].ID)
		if err != nil {
			t.Fatalf("ApproveToolApproval: %v", err)
		}
		if decided.Approval.Status != protocol.ToolApprovalExecuting && decided.Approval.Status != protocol.ToolApprovalSucceeded {
			t.Fatalf("unexpected approval status: %s", decided.Approval.Status)
		}

		// Wait for resume goroutine to execute the tool and complete the assistant message.
		select {
		case <-execCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for approved tool execution")
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			msgs, mErr := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, res.UserMessage.ID)
			if mErr == nil {
				for _, msg := range msgs {
					if msg.Status == protocol.MessageStatusCompleted && msg.Content == "resumed-ok" {
						return
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		msgs, _ := st.ListTurnAssistantMessages(ctx, "user-1", bot1.ID, res.UserMessage.ID)
		t.Fatalf("expected resumed assistant bubble completed with resumed-ok, got %+v", msgs)
	})
}
