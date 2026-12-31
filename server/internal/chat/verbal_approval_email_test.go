package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestP14_VerbalApprovalBlockedForEmailSend(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()

	chatSvc := NewService(st, bus, cache, nil, nil, nil, nil)
	userID := "u-verbal-email-1"
	botID := "bot-verbal-email-1"

	appr, err := st.CreateToolApproval(ctx, store.ToolApproval{
		ID:           "appr-verbal-email-1",
		OperationID:  "op-verbal-email-1",
		UserID:       userID,
		BotID:        botID,
		MessageID:    "msg-1",
		Source:       protocol.ToolApprovalSourceChat,
		SourceKey:    "email:acct-1",
		ServiceLabel: "alice@example.com",
		ToolCallID:   "tc-1",
		ToolName:     "email_send",
		ArgumentsEnc: "enc:test",
		HumanTitle:   "发送邮件",
		RiskLevel:    protocol.ToolApprovalRiskWrite,
		Status:       protocol.ToolApprovalPending,
		ExpiresAt:    time.Now().UTC().Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval: %v", err)
	}

	tp := newVerbalApprovalToolProvider(chatSvc)
	res, err := tp.Execute(ctx, agent.ExecutionContext{
		UserID:        userID,
		BotID:         botID,
		UserMessageID: "umsg-1",
	}, llm.ToolCall{
		Name:      "approval_decide",
		Arguments: json.RawMessage(`{"approval_id":"` + appr.ID + `","decision":"approve"}`),
	})
	if err != nil {
		t.Fatalf("approval_decide returned unexpected error: %v", err)
	}
	if !strings.Contains(res.Content, `"blocked":true`) {
		t.Fatalf("expected verbal approval of email_send to be blocked, got: %s", res.Content)
	}
	stillPending, err := st.GetToolApprovalByID(ctx, userID, appr.ID)
	if err != nil || stillPending.Status != protocol.ToolApprovalPending {
		t.Fatalf("expected email_send approval to remain pending after blocked verbal attempt, got err=%v status=%s", err, stillPending.Status)
	}
}
