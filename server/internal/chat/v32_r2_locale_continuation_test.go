package chat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func containsHanChat(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

type localeCaptureApprovedExecutor struct {
	mu          sync.Mutex
	locales     []string
	hasLocales  []bool
	doneCh      chan struct{}
	returnEmpty bool
}

func (e *localeCaptureApprovedExecutor) ExecuteApprovedTool(ctx context.Context, _, _, _, _ string, _ json.RawMessage, _ string) (string, string, bool, error) {
	e.mu.Lock()
	e.locales = append(e.locales, httpx.LocaleFromContext(ctx))
	e.hasLocales = append(e.hasLocales, httpx.HasLocaleInContext(ctx))
	doneCh := e.doneCh
	empty := e.returnEmpty
	e.mu.Unlock()
	if doneCh != nil {
		select {
		case doneCh <- struct{}{}:
		default:
		}
	}
	if empty {
		return "ok", "", false, nil
	}
	return "write-done", "write-done", false, nil
}

type localeCaptureClientApprovedExecutor struct {
	mu      sync.Mutex
	locales []string
	onExec  func(ctx context.Context, approval store.ToolApproval) (agent.ToolExecutionResult, error)
}

func (e *localeCaptureClientApprovedExecutor) ExecuteApprovedClientTool(
	ctx context.Context,
	approval store.ToolApproval,
	_ json.RawMessage,
	_ func(protocol.WSToolProgressPayload),
) (agent.ToolExecutionResult, error) {
	e.mu.Lock()
	e.locales = append(e.locales, httpx.LocaleFromContext(ctx))
	fn := e.onExec
	e.mu.Unlock()
	if fn != nil {
		return fn(ctx, approval)
	}
	return agent.ToolExecutionResult{Content: "client-done", Summary: "client-done"}, nil
}

func waitForCompletedAssistantBubble(t *testing.T, st store.Store, userID, botID, userMsgID, wantContent string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		msgs, err := st.ListTurnAssistantMessages(context.Background(), userID, botID, userMsgID)
		if err == nil {
			for _, m := range msgs {
				if m.Status == protocol.MessageStatusCompleted && m.Content == wantContent {
					return
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	msgs, _ := st.ListTurnAssistantMessages(context.Background(), userID, botID, userMsgID)
	t.Fatalf("timed out waiting for completed assistant bubble %q; got %+v", wantContent, msgs)
}

func TestV32_R2_P1_1_ApprovalLocaleContinuationAndOverride(t *testing.T) {
	runScenario := func(t *testing.T, approveHeader string, wantLocale string) {
		t.Helper()
		var (
			mu                sync.Mutex
			resumedCtxLocales []string
		)
		fp := llm.NewFakeProvider()
		fp.Handler = func(ctx context.Context, req llm.StreamRequest, callNum int) llm.FakeStreamStep {
			if callNum == 0 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{ID: "tc-appr-loc", Name: "p23_write", Arguments: json.RawMessage(`{}`)}},
				}
			}
			mu.Lock()
			resumedCtxLocales = append(resumedCtxLocales, httpx.LocaleFromContext(ctx))
			mu.Unlock()
			if lastMsgIsSendMessageResult(req) {
				return llm.FakeStreamStep{}
			}
			return sendMsgStep("tc-appr-final", "resumed-after-approval", llm.TokenUsage{InputTokens: 100, OutputTokens: 20})
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		svc.RegisterToolProvider(&p23ApprovalToolProvider{})
		approvedExec := &localeCaptureApprovedExecutor{
			doneCh:      make(chan struct{}, 1),
			returnEmpty: true,
		}
		svc.SetApprovedToolExecutor(approvedExec)

		// Step 1: English SendMessage triggers pending approval.
		enCtx := httpx.WithLocale(context.Background(), protocol.LocaleEn)
		res, err := svc.SendMessage(enCtx, "user-1", bot1.ID, protocol.SendMessageRequest{Content: "please write file"})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		waitRunDone(t, svc, res.RunID)

		pendingStatus := protocol.ToolApprovalPending
		approvals, err := st.ListToolApprovalsByBot(context.Background(), "user-1", bot1.ID, &pendingStatus)
		if err != nil || len(approvals) != 1 {
			t.Fatalf("expected 1 pending approval, got %d err=%v", len(approvals), err)
		}

		// Step 2: Approve through actual httpx.LocaleMiddleware with approveHeader ("" = headerless).
		var decideResp protocol.ApprovalDecisionResponse
		var decideErr error
		h := httpx.LocaleMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			decideResp, decideErr = svc.ApproveToolApproval(r.Context(), "user-1", "sess-1", approvals[0].ID)
			w.WriteHeader(http.StatusOK)
		}))
		req := httptest.NewRequest(http.MethodPost, "/v1/approvals/"+approvals[0].ID+"/approve", nil)
		if approveHeader != "" {
			req.Header.Set(protocol.HeaderAcceptLanguage, approveHeader)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		if decideErr != nil {
			t.Fatalf("ApproveToolApproval: %v", decideErr)
		}

		select {
		case <-approvedExec.doneCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for ExecuteApprovedTool")
		}
		waitForCompletedAssistantBubble(t, st, "user-1", bot1.ID, res.UserMessage.ID, "resumed-after-approval")

		approvedExec.mu.Lock()
		gotToolLocales := append([]string(nil), approvedExec.locales...)
		approvedExec.mu.Unlock()
		if len(gotToolLocales) != 1 || gotToolLocales[0] != wantLocale {
			t.Fatalf("ExecuteApprovedTool ctx locales = %v, want [%q]", gotToolLocales, wantLocale)
		}

		mu.Lock()
		gotResumeLocales := append([]string(nil), resumedCtxLocales...)
		mu.Unlock()
		if len(gotResumeLocales) == 0 {
			t.Fatal("expected resumed LLM turn to be invoked")
		}
		for i, loc := range gotResumeLocales {
			if loc != wantLocale {
				t.Fatalf("resumed turn call %d locale = %q, want %q", i, loc, wantLocale)
			}
		}

		// Fallback ResultSummary must also match effective locale (no Han when English).
		if wantLocale == protocol.LocaleEn && containsHanChat(decideResp.Approval.ResultSummary) {
			t.Fatalf("English approval ResultSummary leaked Han: %q", decideResp.Approval.ResultSummary)
		}
		if wantLocale == protocol.LocaleZhCN && !containsHanChat(decideResp.Approval.ResultSummary) {
			t.Fatalf("Chinese approval ResultSummary expected Chinese, got: %q", decideResp.Approval.ResultSummary)
		}
	}

	t.Run("en_send_then_headerless_approve_preserves_en", func(t *testing.T) {
		runScenario(t, "", protocol.LocaleEn)
	})
	t.Run("en_send_then_explicit_zh_approve_overrides_to_zh", func(t *testing.T) {
		runScenario(t, "zh-CN,zh;q=0.9", protocol.LocaleZhCN)
	})
}

func TestV32_R2_P1_2_QuestionLocaleContinuationAndOverride(t *testing.T) {
	runScenario := func(t *testing.T, sendLocale string, answerHeader string, wantLocale string) {
		t.Helper()
		var (
			mu                sync.Mutex
			resumedCtxLocales []string
		)
		fp := llm.NewFakeProvider()
		fp.Handler = func(ctx context.Context, req llm.StreamRequest, callNum int) llm.FakeStreamStep {
			if callNum == 0 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{ID: "tc-q-loc", Name: "ask_user_question", Arguments: json.RawMessage(`{}`)}},
				}
			}
			mu.Lock()
			resumedCtxLocales = append(resumedCtxLocales, httpx.LocaleFromContext(ctx))
			mu.Unlock()
			if lastMsgIsSendMessageResult(req) {
				return llm.FakeStreamStep{}
			}
			return sendMsgStep("tc-q-final", "resumed-after-question", llm.TokenUsage{InputTokens: 100, OutputTokens: 20})
		}

		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
		svc.RegisterToolProvider(&p23QuestionToolProvider{})

		sendCtx := httpx.WithLocale(context.Background(), sendLocale)
		res, err := svc.SendMessage(sendCtx, "user-1", bot1.ID, protocol.SendMessageRequest{Content: "format this"})
		if err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		waitRunDone(t, svc, res.RunID)

		questions, err := st.ListPendingToolQuestionsByBot(context.Background(), "user-1", bot1.ID)
		if err != nil || len(questions) != 1 {
			t.Fatalf("expected 1 pending question, got %d err=%v", len(questions), err)
		}

		var ansErr error
		h := httpx.LocaleMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, ansErr = svc.AnswerToolQuestion(r.Context(), "user-1", questions[0].ID, protocol.AnswerToolQuestionRequest{
				Answers: []protocol.ToolQuestionAnswerDTO{{
					QuestionID:        "q1",
					SelectedOptionIDs: []string{"md"},
				}},
			})
			w.WriteHeader(http.StatusOK)
		}))
		req := httptest.NewRequest(http.MethodPost, "/v1/questions/"+questions[0].ID+"/answer", nil)
		if answerHeader != "" {
			req.Header.Set(protocol.HeaderAcceptLanguage, answerHeader)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		if ansErr != nil {
			t.Fatalf("AnswerToolQuestion: %v", ansErr)
		}

		waitForCompletedAssistantBubble(t, st, "user-1", bot1.ID, res.UserMessage.ID, "resumed-after-question")

		mu.Lock()
		gotResumeLocales := append([]string(nil), resumedCtxLocales...)
		mu.Unlock()
		if len(gotResumeLocales) == 0 {
			t.Fatal("expected resumed LLM turn after question answer")
		}
		for i, loc := range gotResumeLocales {
			if loc != wantLocale {
				t.Fatalf("question resumed turn call %d locale = %q, want %q", i, loc, wantLocale)
			}
		}
	}

	t.Run("en_send_then_headerless_answer_preserves_en", func(t *testing.T) {
		runScenario(t, protocol.LocaleEn, "", protocol.LocaleEn)
	})
	t.Run("zh_send_then_en_answer_overrides_to_en", func(t *testing.T) {
		runScenario(t, protocol.LocaleZhCN, "en-US,en;q=0.9", protocol.LocaleEn)
	})
}

func TestV32_R2_P2_1_ApprovalConflictAndStoppedMessagesLocalized(t *testing.T) {
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, callNum int) llm.FakeStreamStep {
		if callNum == 0 {
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{ID: "tc-conf", Name: "p23_write", Arguments: json.RawMessage(`{}`)}},
			}
		}
		if lastMsgIsSendMessageResult(req) {
			return llm.FakeStreamStep{}
		}
		return sendMsgStep("tc-conf-final", "done", llm.TokenUsage{InputTokens: 50, OutputTokens: 10})
	}

	svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)
	svc.RegisterToolProvider(&p23ApprovalToolProvider{})
	svc.SetApprovedToolExecutor(&p23ApprovedExecutor{})

	enCtx := httpx.WithLocale(context.Background(), protocol.LocaleEn)
	res, err := svc.SendMessage(enCtx, "user-1", bot1.ID, protocol.SendMessageRequest{Content: "trigger approval"})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitRunDone(t, svc, res.RunID)

	pendingStatus := protocol.ToolApprovalPending
	approvals, err := st.ListToolApprovalsByBot(context.Background(), "user-1", bot1.ID, &pendingStatus)
	if err != nil || len(approvals) != 1 {
		t.Fatalf("expected 1 pending approval, got %d err=%v", len(approvals), err)
	}
	apprID := approvals[0].ID

	assertEnConflict := func(label string, err error) {
		t.Helper()
		var ae *httpx.AppError
		if !errors.As(err, &ae) {
			t.Fatalf("%s: expected *httpx.AppError, got %v", label, err)
		}
		if ae.HTTPStatus != http.StatusConflict || ae.Code != protocol.ErrConflict {
			t.Fatalf("%s: got status=%d code=%q, want 409/%q", label, ae.HTTPStatus, ae.Code, protocol.ErrConflict)
		}
		if ae.Message == "" || containsHanChat(ae.Message) {
			t.Fatalf("%s: English 409 conflict message leaked Han or empty: %q", label, ae.Message)
		}
	}

	// 1. Stop a pending (non-executing) approval under en -> 409 English message.
	_, err = svc.StopToolApproval(enCtx, "user-1", apprID)
	assertEnConflict("StopToolApproval pending", err)

	// 2. Cancel the approval, then retry approve & cancel under en -> 409 English messages.
	if _, err := svc.CancelToolApprovalWithOptions(enCtx, "user-1", "sess-1", apprID, CancelOptions{SuppressResume: true}); err != nil {
		t.Fatalf("CancelToolApprovalWithOptions: %v", err)
	}
	_, err = svc.ApproveToolApproval(enCtx, "user-1", "sess-1", apprID)
	assertEnConflict("ApproveToolApproval already canceled", err)
	_, err = svc.CancelToolApprovalWithOptions(enCtx, "user-1", "sess-1", apprID, CancelOptions{SuppressResume: true})
	assertEnConflict("CancelToolApproval already canceled", err)

	// 3. Expired approval under en -> 409 English message on both Approve and Cancel.
	expiredAt := time.Now().UTC().Add(-1 * time.Hour)
	expiredAppr, err := st.CreateToolApproval(context.Background(), store.ToolApproval{
		ID:              "appr-expired-en",
		UserID:          "user-1",
		BotID:           bot1.ID,
		MessageID:       res.AssistantMessage.ID,
		SourceKey:       "p23",
		ToolName:        "p23_write",
		OperationID:     "op-expired-en",
		ExecutionTarget: "server",
		HumanTitle:      "Expired write",
		Status:          protocol.ToolApprovalPending,
		ExpiresAt:       expiredAt,
		CreatedAt:       expiredAt.Add(-time.Minute),
		UpdatedAt:       expiredAt.Add(-time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval expired: %v", err)
	}
	_, err = svc.ApproveToolApproval(enCtx, "user-1", "sess-1", expiredAppr.ID)
	assertEnConflict("ApproveToolApproval expired", err)
	_, err = svc.CancelToolApprovalWithOptions(enCtx, "user-1", "sess-1", expiredAppr.ID, CancelOptions{SuppressResume: true})
	assertEnConflict("CancelToolApproval expired", err)
}
