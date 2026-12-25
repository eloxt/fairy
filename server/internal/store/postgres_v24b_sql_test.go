package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

// TestPostgresV24BSQLInvariants audits the exact SQL statements in postgres_v24b.go,
// postgres.go, postgres_phase2.go, and postgres_v22.go for V2.4-B CAS guards, row locks,
// user scoping, and JSONB persistence.
func TestPostgresV24BSQLInvariants(t *testing.T) {
	raw24b, err := os.ReadFile(filepath.Join(".", "postgres_v24b.go"))
	if err != nil {
		t.Fatalf("read postgres_v24b.go: %v", err)
	}
	src24b := string(raw24b)
	required24b := []string{
		"FOR UPDATE",
		"SET ui_blocks = $4::jsonb",
		`payload := "[]"`,
		"SET todo_items = $4::jsonb",
		"SET status = 'stopped'",
		"WHERE id = $1::uuid AND user_id = $2::uuid AND status = 'executing'",
		"INSERT INTO tool_questions",
		"SET status = 'answered'",
		"AND status = 'pending'",
		"AND expires_at > $4",
		"SET status = 'answered_by_message'",
		"FOR UPDATE SKIP LOCKED",
	}
	for _, needle := range required24b {
		if !strings.Contains(src24b, needle) {
			t.Errorf("postgres_v24b.go missing required SQL invariant: %s", needle)
		}
	}

	rawBot, err := os.ReadFile(filepath.Join(".", "postgres.go"))
	if err != nil {
		t.Fatalf("read postgres.go: %v", err)
	}
	if !strings.Contains(string(rawBot), "allow_client_tools") {
		t.Errorf("postgres.go must persist and select allow_client_tools")
	}

	rawMsg, err := os.ReadFile(filepath.Join(".", "postgres_phase2.go"))
	if err != nil {
		t.Fatalf("read postgres_phase2.go: %v", err)
	}
	for _, needle := range []string{"ui_blocks", "todo_items"} {
		if !strings.Contains(string(rawMsg), needle) {
			t.Errorf("postgres_phase2.go must select and persist %s", needle)
		}
	}

	rawApp, err := os.ReadFile(filepath.Join(".", "postgres_v22.go"))
	if err != nil {
		t.Fatalf("read postgres_v22.go: %v", err)
	}
	for _, needle := range []string{"execution_target", "client_instance_id", "diff_preview", "reveal_path", "ui_meta"} {
		if !strings.Contains(string(rawApp), needle) {
			t.Errorf("postgres_v22.go must select and persist %s", needle)
		}
	}

	rawMig, err := os.ReadFile(filepath.Join("..", "..", "migrations", "0011_v24b_client_tools.sql"))
	if err != nil {
		t.Fatalf("read 0011_v24b_client_tools.sql: %v", err)
	}
	migSQL := string(rawMig)
	for _, needle := range []string{
		"ADD COLUMN IF NOT EXISTS ui_blocks",
		"ADD COLUMN IF NOT EXISTS todo_items",
		"ADD COLUMN IF NOT EXISTS allow_client_tools",
		"ADD COLUMN IF NOT EXISTS execution_target",
		"ADD COLUMN IF NOT EXISTS client_instance_id",
		"ADD COLUMN IF NOT EXISTS diff_preview",
		"ADD COLUMN IF NOT EXISTS reveal_path",
		"ADD COLUMN IF NOT EXISTS ui_meta",
		"'stopped'",
		"tool_approvals_cancel_reason_check",
		"'user_stopped'",
		"'user_canceled'",
		"'superseded_by_verbal_edit'",
		"'expired'",
		"CREATE TABLE IF NOT EXISTS tool_questions",
		"'answered_by_message'",
		"'awaiting_question'",
		"'question'",
	} {
		if !strings.Contains(migSQL, needle) {
			t.Errorf("0011_v24b_client_tools.sql missing required DDL/CHECK invariant: %s", needle)
		}
	}
}

// TestMemoryStoreV24BContracts verifies symmetric V2.4-B persistence, CAS guards,
// user scoping, and message convergence semantics.
func TestMemoryStoreV24BContracts(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	userA := uuid.NewString()
	userB := uuid.NewString()

	botA, created, err := st.EnsureDefaultBot(ctx, userA, nil)
	if err != nil || !created {
		t.Fatalf("EnsureDefaultBot: created=%v err=%v", created, err)
	}
	if !botA.AllowClientTools {
		t.Fatalf("expected default bot allow_client_tools=true")
	}
	botA.AllowClientTools = false
	botA, err = st.UpdateBot(ctx, botA)
	if err != nil || botA.AllowClientTools {
		t.Fatalf("expected allow_client_tools=false after update, got %v err=%v", botA.AllowClientTools, err)
	}

	msg, err := st.CreateMessage(ctx, Message{
		BotID:   botA.ID,
		UserID:  userA,
		Role:    protocol.MessageRoleAssistant,
		Content: "hello",
		Status:  protocol.MessageStatusStreaming,
	})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}

	// UIBlocks dedupe/append & TodoItems replacement
	msg, err = st.AppendMessageUIBlocks(ctx, userA, botA.ID, msg.ID, []protocol.UIBlockDTO{
		{BlockID: "blk_1", Type: protocol.UIBlockTypeChart, Title: "Chart 1"},
	})
	if err != nil || len(msg.UIBlocks) != 1 {
		t.Fatalf("AppendMessageUIBlocks #1: len=%d err=%v", len(msg.UIBlocks), err)
	}
	msg, err = st.AppendMessageUIBlocks(ctx, userA, botA.ID, msg.ID, []protocol.UIBlockDTO{
		{BlockID: "blk_1", Type: protocol.UIBlockTypeChart, Title: "Chart 1 Updated"},
		{BlockID: "blk_2", Type: protocol.UIBlockTypeWidget, Title: "Widget 2"},
	})
	if err != nil || len(msg.UIBlocks) != 2 || msg.UIBlocks[0].Title != "Chart 1 Updated" {
		t.Fatalf("AppendMessageUIBlocks #2 unexpected: %+v err=%v", msg.UIBlocks, err)
	}
	msg, err = st.SetMessageTodoItems(ctx, userA, botA.ID, msg.ID, []protocol.TodoItemDTO{
		{ID: "t1", Title: "Step 1", Status: protocol.TodoStatusCompleted},
		{ID: "t2", Title: "Step 2", Status: protocol.TodoStatusInProgress},
	})
	if err != nil || len(msg.TodoItems) != 2 {
		t.Fatalf("SetMessageTodoItems: len=%d err=%v", len(msg.TodoItems), err)
	}

	// ToolApproval StopExecuting CAS
	now := time.Now().UTC()
	appr, err := st.CreateToolApproval(ctx, ToolApproval{
		UserID:           userA,
		BotID:            botA.ID,
		MessageID:        msg.ID,
		SourceKey:        "client:local",
		ServiceLabel:     "本机工具",
		ToolCallID:       "call-1",
		ToolName:         "open_resource",
		HumanTitle:       "打开链接",
		ExecutionTarget:  "client",
		ClientInstanceID: "inst-1",
		UIMeta:           map[string]any{"action": "url"},
		ExpiresAt:        now.Add(5 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval: %v", err)
	}
	// Stopping a pending approval must NOT succeed (only 'executing' -> 'stopped').
	_, stopped, err := st.StopExecutingToolApproval(ctx, userA, appr.ID, "stopped", "", now)
	if err != nil || stopped {
		t.Fatalf("expected pending approval not stoppable, stopped=%v err=%v", stopped, err)
	}
	// Claim to executing, then stop.
	_, claimed, err := st.ClaimToolApprovalForExecution(ctx, userA, appr.ID, nil, now)
	if err != nil || !claimed {
		t.Fatalf("ClaimToolApprovalForExecution: claimed=%v err=%v", claimed, err)
	}
	// Cross-user stop must return ErrNotFound.
	if _, _, err := st.StopExecutingToolApproval(ctx, userB, appr.ID, "nope", "", now); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for cross-user stop, got %v", err)
	}
	stoppedAppr, stopped, err := st.StopExecutingToolApproval(ctx, userA, appr.ID, "已停止执行", "", now)
	if err != nil || !stopped || stoppedAppr.Status != protocol.ToolApprovalStopped {
		t.Fatalf("expected stopped status, got %+v stopped=%v err=%v", stoppedAppr, stopped, err)
	}
	// Replay stop must return stopped=false.
	_, stopped2, err := st.StopExecutingToolApproval(ctx, userA, appr.ID, "again", "", now)
	if err != nil || stopped2 {
		t.Fatalf("expected replay stop=false, got %v err=%v", stopped2, err)
	}

	// ToolQuestion CAS: Answer, Replay, Cross-user, Expire, AnsweredByMessage
	q1, err := st.CreateToolQuestion(ctx, ToolQuestion{
		UserID:               userA,
		BotID:                botA.ID,
		MessageID:            msg.ID,
		ToolCallID:           "q-call-1",
		Questions:            []protocol.ToolQuestionItemDTO{{ID: "q1", Prompt: "Pick one", Options: []protocol.ToolQuestionOptionDTO{{ID: "a", Label: "A"}}}},
		ContinuationStateEnc: "enc",
		ExpiresAt:            now.Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolQuestion: %v", err)
	}
	if _, _, err := st.AnswerToolQuestion(ctx, userB, q1.ID, nil, now); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for cross-user answer, got %v", err)
	}
	ans1, ok, err := st.AnswerToolQuestion(ctx, userA, q1.ID, []protocol.ToolQuestionAnswerDTO{{QuestionID: "q1", SelectedOptionIDs: []string{"a"}}}, now)
	if err != nil || !ok || ans1.Status != protocol.ToolQuestionAnswered {
		t.Fatalf("AnswerToolQuestion failed: ok=%v status=%s err=%v", ok, ans1.Status, err)
	}
	_, ok2, err := st.AnswerToolQuestion(ctx, userA, q1.ID, []protocol.ToolQuestionAnswerDTO{{QuestionID: "q1", OtherText: "replay"}}, now)
	if err != nil || ok2 {
		t.Fatalf("expected answer replay ok=false, got ok=%v err=%v", ok2, err)
	}

	// Pending question converged by free-text message
	q2, err := st.CreateToolQuestion(ctx, ToolQuestion{
		UserID:               userA,
		BotID:                botA.ID,
		MessageID:            msg.ID,
		ToolCallID:           "q-call-2",
		Questions:            []protocol.ToolQuestionItemDTO{{ID: "q1", Prompt: "Format?"}},
		ContinuationStateEnc: "enc2",
		ExpiresAt:            now.Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolQuestion q2: %v", err)
	}
	userMsgID := uuid.NewString()
	converged, err := st.MarkPendingToolQuestionsAnsweredByMessage(ctx, userA, botA.ID, userMsgID, now)
	if err != nil || len(converged) != 1 || converged[0].ID != q2.ID || converged[0].Status != protocol.ToolQuestionAnsweredByMessage {
		t.Fatalf("MarkPendingToolQuestionsAnsweredByMessage unexpected: %+v err=%v", converged, err)
	}
	if converged[0].AnsweredByMessageID == nil || *converged[0].AnsweredByMessageID != userMsgID {
		t.Fatalf("expected answered_by_message_id=%s, got %v", userMsgID, converged[0].AnsweredByMessageID)
	}
}
