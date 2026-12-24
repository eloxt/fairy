package store

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestMemoryStore_V22OAuthMCPAndApprovalCAS(t *testing.T) {
	st := NewMemoryStore()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// OAuth state single-use consumption & expiry.
	_, err := st.CreateOAuthState(ctx, OAuthState{
		StateHash:     "hash-1",
		UserID:        "u1",
		Provider:      "google",
		ConnectorKeys: []string{"google_calendar", "google_gmail"},
		ExpiresAt:     now.Add(10 * time.Minute),
		CreatedAt:     now,
	})
	if err != nil {
		t.Fatalf("CreateOAuthState: %v", err)
	}
	consumed, err := st.ConsumeOAuthState(ctx, "hash-1", now.Add(time.Minute))
	if err != nil || len(consumed.ConnectorKeys) != 2 {
		t.Fatalf("ConsumeOAuthState: err=%v state=%+v", err, consumed)
	}
	if _, err := st.ConsumeOAuthState(ctx, "hash-1", now.Add(2*time.Minute)); err == nil {
		t.Fatal("expected error on second consume of single-use state")
	}

	// ToolApproval CAS: claim pending -> executing; second claim fails; expired pending -> expired.
	app1ID := uuid.NewString()
	_, err = st.CreateToolApproval(ctx, ToolApproval{
		ID:           app1ID,
		OperationID:  uuid.NewString(),
		UserID:       "u1",
		BotID:        "b1",
		MessageID:    "m1",
		Source:       protocol.ToolApprovalSourceChat,
		SourceKey:    "oauth:google_gmail",
		ServiceLabel: "Gmail",
		ToolCallID:   "tc1",
		ToolName:     "gmail_send_message",
		HumanTitle:   "通过 Gmail 发送邮件",
		RiskLevel:    protocol.ToolApprovalRiskWrite,
		ArgumentsEnc: "enc:v1:abc",
		Status:       protocol.ToolApprovalPending,
		ExpiresAt:    now.Add(15 * time.Minute),
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil {
		t.Fatalf("CreateToolApproval: %v", err)
	}

	claimedRow, ok, err := st.ClaimToolApprovalForExecution(ctx, "u1", app1ID, nil, now.Add(time.Minute))
	if err != nil || !ok || claimedRow.Status != protocol.ToolApprovalExecuting {
		t.Fatalf("first claim failed: ok=%v err=%v row=%+v", ok, err, claimedRow)
	}
	secondRow, ok2, err := st.ClaimToolApprovalForExecution(ctx, "u1", app1ID, nil, now.Add(2*time.Minute))
	if err != nil || ok2 || secondRow.Status != protocol.ToolApprovalExecuting {
		t.Fatalf("second claim should return claimed=false: ok=%v err=%v row=%+v", ok2, err, secondRow)
	}

	// Expired pending card transitions to expired on claim attempt.
	app2ID := uuid.NewString()
	_, _ = st.CreateToolApproval(ctx, ToolApproval{
		ID:           app2ID,
		OperationID:  uuid.NewString(),
		UserID:       "u1",
		BotID:        "b1",
		MessageID:    "m2",
		Source:       protocol.ToolApprovalSourceChat,
		SourceKey:    "oauth:google_calendar",
		ServiceLabel: "Google 日历",
		ToolCallID:   "tc2",
		ToolName:     "google_calendar_delete_event",
		HumanTitle:   "删除日程",
		RiskLevel:    protocol.ToolApprovalRiskDestructive,
		ArgumentsEnc: "enc:v1:def",
		Status:       protocol.ToolApprovalPending,
		ExpiresAt:    now.Add(15 * time.Minute),
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	expRow, ok3, err := st.ClaimToolApprovalForExecution(ctx, "u1", app2ID, nil, now.Add(20*time.Minute))
	if err != nil || ok3 || expRow.Status != protocol.ToolApprovalExpired {
		t.Fatalf("expired claim should transition to expired: ok=%v err=%v row=%+v", ok3, err, expRow)
	}
}
