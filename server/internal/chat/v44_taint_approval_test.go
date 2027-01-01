package chat

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type timezoneCaptureBuiltinProvider struct {
	mu            sync.Mutex
	timezones     []string
	metaTimezones []string
}

func (p *timezoneCaptureBuiltinProvider) Name() string { return "builtin_tz_capture" }

func (p *timezoneCaptureBuiltinProvider) Definitions(_ context.Context, _ agent.ExecutionContext) []llm.ToolDefinition {
	return []llm.ToolDefinition{{
		Name:        "schedule_create",
		Description: "test schedule_create",
	}}
}

func (p *timezoneCaptureBuiltinProvider) ListDescriptors(_ context.Context, _ agent.ExecutionContext) ([]agent.ToolDescriptor, error) {
	return []agent.ToolDescriptor{{
		ID:        "schedule_create",
		Source:    agent.ToolSourceBuiltinServer,
		SourceKey: "builtin",
		Target:    agent.ExecutionTargetServer,
		RiskLevel: agent.RiskL2Write,
		Definition: llm.ToolDefinition{
			Name:        "schedule_create",
			Description: "test schedule_create",
		},
	}}, nil
}

func (p *timezoneCaptureBuiltinProvider) CanHandle(name string) bool {
	return name == "schedule_create"
}

func (p *timezoneCaptureBuiltinProvider) Execute(_ context.Context, execCtx agent.ExecutionContext, _ llm.ToolCall) (agent.ToolExecutionResult, error) {
	p.mu.Lock()
	p.timezones = append(p.timezones, execCtx.Timezone)
	metaTZ, _ := execCtx.Metadata["timezone"].(string)
	p.metaTimezones = append(p.metaTimezones, metaTZ)
	p.mu.Unlock()
	return agent.ToolExecutionResult{
		Content: `{"ok":true}`,
		Summary: "created schedule",
	}, nil
}

func TestR3_ApproveBuiltinWebTaintTool_NilRegistryGuardAndTimezoneForwarding(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("NilRegistryFailsCleanlyWithoutPanic", func(t *testing.T) {
		fp := llm.NewFakeProvider()
		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		svc.registry = nil // Explicitly simulate nil registry configuration

		msg, err := st.CreateMessage(ctx, store.Message{
			BotID:   bot1.ID,
			UserID:  bot1.UserID,
			Role:    protocol.MessageRoleAssistant,
			Content: "",
			Status:  protocol.MessageStatusAwaitingApproval,
		})
		if err != nil {
			t.Fatalf("CreateMessage: %v", err)
		}

		argsEnc, err := config.EncryptSecret(svc.secretKey, `{"title":"Check"}`)
		if err != nil {
			t.Fatalf("EncryptSecret args: %v", err)
		}
		runID1 := uuid.NewString()
		appr, err := st.CreateToolApproval(ctx, store.ToolApproval{
			UserID:          bot1.UserID,
			BotID:           bot1.ID,
			MessageID:       msg.ID,
			RunID:           &runID1,
			ToolCallID:      "tc_nil_reg",
			OperationID:     uuid.NewString(),
			SourceKey:       "builtin",
			ServiceLabel:    "日程",
			ToolName:        "schedule_create",
			HumanTitle:      "创建定时任务",
			RiskLevel:       protocol.ToolApprovalRiskWrite,
			Source:          protocol.ToolApprovalSourceChat,
			ArgumentsEnc:    argsEnc,
			UIMeta:          map[string]any{"tainted_by_web": true},
			ExpiresAt:       now.Add(15 * time.Minute),
			ExecutionTarget: "server",
		})
		if err != nil {
			t.Fatalf("CreateToolApproval: %v", err)
		}

		res, err := svc.ApproveToolApproval(ctx, bot1.UserID, "", appr.ID)
		if err != nil {
			t.Fatalf("ApproveToolApproval returned unexpected error: %v", err)
		}
		if res.Approval.Status != protocol.ToolApprovalFailed {
			t.Fatalf("expected ToolApprovalFailed when registry is nil, got %s", res.Approval.Status)
		}
		if !strings.Contains(res.Approval.ErrorMessage, "tool registry is not configured") {
			t.Fatalf("expected registry error message, got %q", res.Approval.ErrorMessage)
		}
	})

	t.Run("ForwardsTimezoneFromEncryptedContinuation", func(t *testing.T) {
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
			return sendMsgStep("sm_tz_done", "Done", llm.TokenUsage{InputTokens: 20, OutputTokens: 10})
		}
		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)

		tzProv := &timezoneCaptureBuiltinProvider{}
		reg := agent.NewToolRegistry()
		reg.Register(tzProv)
		svc.registry = reg

		msg, err := st.CreateMessage(ctx, store.Message{
			BotID:   bot1.ID,
			UserID:  bot1.UserID,
			Role:    protocol.MessageRoleAssistant,
			Content: "",
			Status:  protocol.MessageStatusAwaitingApproval,
		})
		if err != nil {
			t.Fatalf("CreateMessage: %v", err)
		}

		argsEnc, err := config.EncryptSecret(svc.secretKey, `{"title":"Morning Brief"}`)
		if err != nil {
			t.Fatalf("EncryptSecret args: %v", err)
		}
		contPayload, _ := json.Marshal(approvalContinuation{
			Pending: agent.PendingApproval{
				SourceKey: "builtin",
				ToolCall: llm.ToolCall{
					ID:        "tc_tz_fwd",
					Name:      "schedule_create",
					Arguments: json.RawMessage(`{"title":"Morning Brief"}`),
				},
				Timezone: "Asia/Tokyo",
			},
		})
		contEnc, err := config.EncryptSecret(svc.secretKey, string(contPayload))
		if err != nil {
			t.Fatalf("EncryptSecret continuation: %v", err)
		}

		runID2 := uuid.NewString()
		appr, err := st.CreateToolApproval(ctx, store.ToolApproval{
			UserID:               bot1.UserID,
			BotID:                bot1.ID,
			MessageID:            msg.ID,
			RunID:                &runID2,
			ToolCallID:           "tc_tz_fwd",
			OperationID:          uuid.NewString(),
			SourceKey:            "builtin",
			ServiceLabel:         "日程",
			ToolName:             "schedule_create",
			HumanTitle:           "创建定时任务",
			RiskLevel:            protocol.ToolApprovalRiskWrite,
			Source:               protocol.ToolApprovalSourceChat,
			ArgumentsEnc:         argsEnc,
			ContinuationStateEnc: contEnc,
			UIMeta:               map[string]any{"tainted_by_web": true},
			ExpiresAt:            now.Add(15 * time.Minute),
			ExecutionTarget:      "server",
		})
		if err != nil {
			t.Fatalf("CreateToolApproval: %v", err)
		}

		res, err := svc.ApproveToolApproval(ctx, bot1.UserID, "", appr.ID)
		if err != nil {
			t.Fatalf("ApproveToolApproval: %v", err)
		}
		if res.Approval.Status != protocol.ToolApprovalSucceeded {
			t.Fatalf("expected ToolApprovalSucceeded, got %s (err=%q)", res.Approval.Status, res.Approval.ErrorMessage)
		}

		tzProv.mu.Lock()
		gotTZ := append([]string(nil), tzProv.timezones...)
		gotMetaTZ := append([]string(nil), tzProv.metaTimezones...)
		tzProv.mu.Unlock()
		if len(gotTZ) != 1 || gotTZ[0] != "Asia/Tokyo" {
			t.Fatalf("expected Timezone=Asia/Tokyo forwarded to registry.Execute, got %+v", gotTZ)
		}
		if len(gotMetaTZ) != 1 || gotMetaTZ[0] != "Asia/Tokyo" {
			t.Fatalf("expected Metadata[timezone]=Asia/Tokyo synchronized with ExecutionContext.Timezone, got %+v", gotMetaTZ)
		}
	})
}
