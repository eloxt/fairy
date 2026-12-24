package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestPostgresV22_ApprovalCASAndLockingSQLInvariants(t *testing.T) {
	raw, err := os.ReadFile("postgres_v22.go")
	if err != nil {
		t.Fatalf("read postgres_v22.go: %v", err)
	}
	src := string(raw)

	extractFunc := func(sig string) string {
		idx := strings.Index(src, sig)
		if idx < 0 {
			t.Fatalf("%s not found in postgres_v22.go", sig)
		}
		end := strings.Index(src[idx+len(sig):], "\nfunc (s *PostgresStore)")
		if end < 0 {
			return src[idx:]
		}
		return src[idx : idx+len(sig)+end]
	}

	// transitionPendingApproval must enforce conditional CAS on status = 'pending' and expires_at > $5.
	transBody := extractFunc("func (s *PostgresStore) transitionPendingApproval(")
	if !strings.Contains(transBody, "AND status = 'pending'") || !strings.Contains(transBody, "AND expires_at > $5") {
		t.Fatalf("transitionPendingApproval must enforce CAS on pending and expires_at > now:\n%s", transBody)
	}

	// CompleteToolApproval must guard against overwriting non-executing/terminal rows.
	completeBody := extractFunc("func (s *PostgresStore) CompleteToolApproval(")
	if !strings.Contains(completeBody, "AND status = 'executing'") {
		t.Fatalf("CompleteToolApproval must guard with AND status = 'executing':\n%s", completeBody)
	}

	// ExpirePendingToolApprovals must lock due rows in deterministic primary-key order with SKIP LOCKED.
	expireBody := extractFunc("func (s *PostgresStore) ExpirePendingToolApprovals(")
	if !strings.Contains(expireBody, "ORDER BY id ASC") || !strings.Contains(expireBody, "FOR UPDATE SKIP LOCKED") {
		t.Fatalf("ExpirePendingToolApprovals must include ORDER BY id ASC and FOR UPDATE SKIP LOCKED:\n%s", expireBody)
	}

	// P0-2: FailStaleExecutingToolApprovals must lock stale executing rows with ORDER BY id ASC and FOR UPDATE SKIP LOCKED.
	staleBody := extractFunc("func (s *PostgresStore) FailStaleExecutingToolApprovals(")
	if !strings.Contains(staleBody, "status = 'executing'") || !strings.Contains(staleBody, "ORDER BY id ASC") || !strings.Contains(staleBody, "FOR UPDATE SKIP LOCKED") {
		t.Fatalf("FailStaleExecutingToolApprovals must enforce status='executing', ORDER BY id ASC, FOR UPDATE SKIP LOCKED:\n%s", staleBody)
	}

	// P1-3 / P2-2: CancelPendingToolApprovalsByMessage and CancelPendingToolApprovalsBySourceKey must lock with ORDER BY id ASC FOR UPDATE.
	cancelMsgBody := extractFunc("func (s *PostgresStore) CancelPendingToolApprovalsByMessage(")
	if !strings.Contains(cancelMsgBody, "ORDER BY id ASC") || !strings.Contains(cancelMsgBody, "FOR UPDATE") {
		t.Fatalf("CancelPendingToolApprovalsByMessage must lock with ORDER BY id ASC FOR UPDATE:\n%s", cancelMsgBody)
	}
	cancelSrcBody := extractFunc("func (s *PostgresStore) CancelPendingToolApprovalsBySourceKey(")
	if !strings.Contains(cancelSrcBody, "ORDER BY id ASC") || !strings.Contains(cancelSrcBody, "FOR UPDATE") {
		t.Fatalf("CancelPendingToolApprovalsBySourceKey must lock with ORDER BY id ASC FOR UPDATE:\n%s", cancelSrcBody)
	}

	// P2-2: DeleteUserOAuthConnection must cascade-delete bot_connector_overrides.
	delOAuthBody := extractFunc("func (s *PostgresStore) DeleteUserOAuthConnection(")
	if !strings.Contains(delOAuthBody, "DELETE FROM bot_connector_overrides") {
		t.Fatalf("DeleteUserOAuthConnection must cascade-delete bot_connector_overrides:\n%s", delOAuthBody)
	}
}

func TestMemoryStore_CompleteToolApprovalRequiresExecutingStatus(t *testing.T) {
	st := NewMemoryStore()
	ctx := context.Background()
	now := time.Now().UTC()

	runID := "r1"
	created, err := st.CreateToolApproval(ctx, ToolApproval{
		UserID:     "u1",
		BotID:      "b1",
		MessageID:  "m1",
		RunID:      &runID,
		SourceKey:  "oauth:google_gmail",
		ToolCallID: "tc1",
		ToolName:   "gmail_send_message",
		HumanTitle: "发送邮件",
		Status:     protocol.ToolApprovalPending,
		ExpiresAt:  now.Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval: %v", err)
	}

	// Completing a pending (unclaimed) approval must be rejected with ErrNotFound.
	if _, err := st.CompleteToolApproval(ctx, "u1", created.ID, protocol.ToolApprovalSucceeded, "ok", "", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound completing pending approval, got %v", err)
	}

	// Claim -> executing -> complete must succeed.
	claimed, ok, err := st.ClaimToolApprovalForExecution(ctx, "u1", created.ID, nil, now)
	if err != nil || !ok || claimed.Status != protocol.ToolApprovalExecuting {
		t.Fatalf("ClaimToolApprovalForExecution: claimed=%+v ok=%v err=%v", claimed, ok, err)
	}
	done, err := st.CompleteToolApproval(ctx, "u1", created.ID, protocol.ToolApprovalSucceeded, "sent", "", now.Add(time.Second))
	if err != nil || done.Status != protocol.ToolApprovalSucceeded || done.ResultSummary != "sent" {
		t.Fatalf("CompleteToolApproval on executing row failed: done=%+v err=%v", done, err)
	}

	// Second completion on terminal row must be rejected.
	if _, err := st.CompleteToolApproval(ctx, "u1", created.ID, protocol.ToolApprovalFailed, "", "boom", now.Add(2*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound completing terminal approval, got %v", err)
	}
}

func TestMemoryStore_GetToolApprovalByID_AllStatuses(t *testing.T) {
	st := NewMemoryStore()
	ctx := context.Background()
	now := time.Now().UTC()

	statuses := []protocol.ToolApprovalStatus{
		protocol.ToolApprovalPending,
		protocol.ToolApprovalExecuting,
		protocol.ToolApprovalSucceeded,
		protocol.ToolApprovalFailed,
		protocol.ToolApprovalCanceled,
		protocol.ToolApprovalExpired,
	}
	for _, status := range statuses {
		created, err := st.CreateToolApproval(ctx, ToolApproval{
			UserID:     "u1",
			BotID:      "b1",
			MessageID:  "m1",
			SourceKey:  "oauth:google_gmail",
			ToolCallID: "tc-" + string(status),
			ToolName:   "gmail_send_message",
			HumanTitle: "发送邮件",
			Status:     status,
			ExpiresAt:  now.Add(10 * time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateToolApproval(%s): %v", status, err)
		}
		got, err := st.GetToolApprovalByID(ctx, "u1", created.ID)
		if err != nil {
			t.Fatalf("GetToolApprovalByID(%s) failed: %v", status, err)
		}
		if got.Status != status || got.ID != created.ID {
			t.Fatalf("GetToolApprovalByID(%s) mismatch: got %+v", status, got)
		}
		if _, err := st.GetToolApprovalByID(ctx, "other-user", created.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for wrong user on %s, got %v", status, err)
		}
	}
}
