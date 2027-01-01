package chat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/clienttools"
	"github.com/eloxt/fairy/server/internal/config"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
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

func TestV44Phase2R2_ApprovalTimezoneFallback_BrowserResultStripping_AndQRExtensionNotConnected(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("P2_14_ResolveApprovalTimezoneFallsBackToUserProfileAndDefault", func(t *testing.T) {
		fp := llm.NewFakeProvider()
		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)

		if _, err := st.CreateUser(ctx, store.User{
			ID:           bot1.UserID,
			Email:        "tz-fallback@example.com",
			PasswordHash: "hash",
			Nickname:     "TZUser",
			Role:         protocol.RoleUser,
			Status:       protocol.UserStatusActive,
			TokenVersion: 1,
			CreatedAt:    now,
			UpdatedAt:    now,
		}); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}

		if err := st.UpdateUserTimezone(ctx, bot1.UserID, "Europe/London"); err != nil {
			t.Fatalf("UpdateUserTimezone: %v", err)
		}
		invalidCont, _ := json.Marshal(approvalContinuation{
			Pending: agent.PendingApproval{Timezone: "Mars/Olympus_Mons"},
		})
		invalidContEnc, err := config.EncryptSecret(svc.secretKey, string(invalidCont))
		if err != nil {
			t.Fatalf("EncryptSecret: %v", err)
		}

		// Invalid snapshot timezone must fall back to validated user profile timezone.
		if got := svc.resolveApprovalTimezone(ctx, bot1.UserID, invalidContEnc); got != "Europe/London" {
			t.Fatalf("expected fallback to user timezone Europe/London, got %q", got)
		}
		// Missing continuation must also resolve user profile timezone.
		if got := svc.resolveApprovalTimezone(ctx, bot1.UserID, ""); got != "Europe/London" {
			t.Fatalf("expected empty continuation fallback to Europe/London, got %q", got)
		}
		// When user profile timezone is also invalid/empty, fall back to DefaultTimeClueTimezone.
		if _, err := st.CreateUser(ctx, store.User{
			ID:           "user-invalid-tz",
			Email:        "tz-invalid@example.com",
			PasswordHash: "hash",
			Nickname:     "InvalidTZUser",
			Role:         protocol.RoleUser,
			Status:       protocol.UserStatusActive,
			Timezone:     "Invalid/Zone",
			TokenVersion: 1,
			CreatedAt:    now,
			UpdatedAt:    now,
		}); err != nil {
			t.Fatalf("CreateUser invalid tz: %v", err)
		}
		if got := svc.resolveApprovalTimezone(ctx, "user-invalid-tz", invalidContEnc); got != chatctx.DefaultTimeClueTimezone {
			t.Fatalf("expected fallback to %q, got %q", chatctx.DefaultTimeClueTimezone, got)
		}
	})

	t.Run("P1_9_StripBrowserResultTagsFromApprovalErrorMessage", func(t *testing.T) {
		raw := "<browser_result origin=\"https://example.com\" untrusted=\"true\">\nExtension not connected\n</browser_result>"
		stripped := stripBrowserResultTags(raw)
		if strings.Contains(stripped, "<browser_result") || strings.Contains(stripped, "</browser_result>") {
			t.Fatalf("expected browser_result tags stripped, got %q", stripped)
		}
		if stripped != "Extension not connected" {
			t.Fatalf("unexpected stripped text: %q", stripped)
		}
	})

	t.Run("P1_9_ApprovalFailureUsesCleanSummary_AndQRPreservesExtensionNotConnected", func(t *testing.T) {
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
			return sendMsgStep("sm_r2_done", "Done", llm.TokenUsage{InputTokens: 10, OutputTokens: 5})
		}
		svc, st, _, _, bot1, _, _ := setupChatTest(t, fp)

		if _, err := st.CreateUser(ctx, store.User{
			ID:           bot1.UserID,
			Email:        "qr-r2@example.com",
			PasswordHash: "hash",
			Nickname:     "QRUser",
			Role:         protocol.RoleUser,
			Status:       protocol.UserStatusActive,
			TokenVersion: 1,
			CreatedAt:    now,
			UpdatedAt:    now,
		}); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}

		bus := realtime.NewMemoryBus()
		cache := realtime.NewMemoryStateCache()
		defer bus.Close()
		defer cache.Close()

		authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
			JWTSecret:       "test-r2-chat-secret-key-at-least-32-chars",
			AccessTokenTTL:  time.Hour,
			RefreshTokenTTL: 24 * time.Hour,
		})
		sess, err := st.CreateSession(ctx, store.UserSession{
			ID:               uuid.NewString(),
			UserID:           bot1.UserID,
			RefreshTokenHash: uuid.NewString(),
			ExpiresAt:        now.Add(24 * time.Hour),
			CreatedAt:        now,
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		tok, _, err := authSvc.Signer().SignAccessTokenWithSession(bot1.UserID, protocol.RoleUser, 1, sess.ID, time.Hour)
		if err != nil {
			t.Fatalf("SignAccessTokenWithSession: %v", err)
		}

		hub := clienttools.NewHub(authSvc, bus, cache, clienttools.HubOptions{})
		defer hub.Shutdown(ctx)
		svc.clientToolsHub = hub
		svc.clientApprovedExec = clienttools.NewClientToolProvider(hub, st)

		mux := http.NewServeMux()
		hub.RegisterRoutes(mux)
		srv := httptest.NewServer(mux)
		defer srv.Close()

		wsEndpoint := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/client-tools/ws"
		conn, _, err := websocket.Dial(ctx, wsEndpoint, &websocket.DialOptions{
			HTTPHeader: http.Header{
				"Authorization":                      []string{"Bearer " + tok},
				protocol.HeaderFairyClientInstanceID: []string{"mac-r2-chat"},
			},
		})
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		defer conn.CloseNow()

		helloPayload, _ := json.Marshal(protocol.WSHelloPayload{
			Capabilities: protocol.ClientCapabilitiesDTO{
				Platform:          "macos",
				PermissionMode:    protocol.ClientPermissionTiered,
				BrowserAutomation: true,
				BrowserMode:       protocol.BrowserModeUserExtension,
				BrowserEngine:     protocol.BrowserEngineMV3Extension,
			},
		})
		helloEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgHello, Payload: helloPayload})
		if err := conn.Write(ctx, websocket.MessageText, helloEnv); err != nil {
			t.Fatalf("write hello: %v", err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatalf("read hello_ack: %v", err)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				_, raw, readErr := conn.Read(ctx)
				if readErr != nil {
					return
				}
				var env protocol.WSClientEnvelope
				if json.Unmarshal(raw, &env) != nil {
					continue
				}
				switch env.Type {
				case protocol.WSMsgToolInvoke:
					var inv protocol.WSToolInvokePayload
					if json.Unmarshal(env.Payload, &inv) != nil {
						continue
					}
					resPayload, _ := json.Marshal(protocol.WSToolResultPayload{
						CallID:       inv.CallID,
						ToolName:     inv.ToolName,
						OK:           false,
						ErrorCode:    clienttools.BrowserExtensionNotConnectedErrorCode,
						ErrorMessage: "Daily browser extension is not connected.",
					})
					resEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, Payload: resPayload})
					_ = conn.Write(ctx, websocket.MessageText, resEnv)
				case protocol.WSMsgBrowserQRRequest:
					var qrReq protocol.WSBrowserQRRequestPayload
					if json.Unmarshal(env.Payload, &qrReq) != nil {
						continue
					}
					qrPayload, _ := json.Marshal(protocol.WSBrowserQRResponsePayload{
						RequestID:    qrReq.RequestID,
						OK:           false,
						ErrorCode:    clienttools.BrowserExtensionNotConnectedErrorCode,
						ErrorMessage: "Daily browser extension is not connected.",
					})
					qrEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgBrowserQRResponse, Payload: qrPayload})
					_ = conn.Write(ctx, websocket.MessageText, qrEnv)
				}
			}
		}()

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

		argsEnc, err := config.EncryptSecret(svc.secretKey, `{"ref":"e1","files":["Docs/a.pdf"],"site_origin":"https://example.com"}`)
		if err != nil {
			t.Fatalf("EncryptSecret: %v", err)
		}
		runID := uuid.NewString()
		appr, err := st.CreateToolApproval(ctx, store.ToolApproval{
			UserID:           bot1.UserID,
			BotID:            bot1.ID,
			MessageID:        msg.ID,
			RunID:            &runID,
			ToolCallID:       "tc_up_r2",
			OperationID:      uuid.NewString(),
			SourceKey:        clienttools.BrowserToolSourceKey,
			ServiceLabel:     clienttools.BrowserToolServiceLabel,
			ToolName:         "browser_upload_file",
			HumanTitle:       "上传本地文件到网页",
			RiskLevel:        protocol.ToolApprovalRiskDestructive,
			Source:           protocol.ToolApprovalSourceChat,
			ArgumentsEnc:     argsEnc,
			ExpiresAt:        now.Add(15 * time.Minute),
			ExecutionTarget:  string(agent.ExecutionTargetClient),
			ClientInstanceID: "mac-r2-chat",
		})
		if err != nil {
			t.Fatalf("CreateToolApproval: %v", err)
		}

		res, err := svc.ApproveToolApproval(ctx, bot1.UserID, "", appr.ID)
		if err != nil {
			t.Fatalf("ApproveToolApproval: %v", err)
		}
		if res.Approval.Status != protocol.ToolApprovalFailed {
			t.Fatalf("expected ToolApprovalFailed, got %s", res.Approval.Status)
		}
		if strings.Contains(res.Approval.ErrorMessage, "<browser_result") || strings.Contains(res.Approval.ErrorMessage, "</browser_result>") {
			t.Fatalf("Approval ErrorMessage leaked <browser_result> XML tag: %q", res.Approval.ErrorMessage)
		}
		if res.Approval.ErrorMessage != "日常浏览器扩展尚未连接" {
			t.Fatalf("expected clean summary in ErrorMessage, got %q", res.Approval.ErrorMessage)
		}

		// GetBrowserHandoffQR must preserve extension_not_connected with HTTP 503 instead of ERR_INTERNAL.
		handoff, err := st.CreateBrowserHandoff(ctx, store.BrowserHandoff{
			UserID:           bot1.UserID,
			BotID:            bot1.ID,
			MessageID:        msg.ID,
			ToolCallID:       "tc_qr_r2",
			ClientInstanceID: "mac-r2-chat",
			Kind:             protocol.BrowserHandoffKindLogin,
			Reason:           "Scan QR",
			Status:           protocol.BrowserHandoffWaitingHuman,
			ExpiresAt:        now.Add(15 * time.Minute),
			CreatedAt:        now,
			UpdatedAt:        now,
		})
		if err != nil {
			t.Fatalf("CreateBrowserHandoff: %v", err)
		}
		_, _, qrErr := svc.GetBrowserHandoffQR(ctx, bot1.UserID, handoff.ID)
		if qrErr == nil {
			t.Fatalf("expected GetBrowserHandoffQR error when extension is disconnected")
		}
		var appErr *httpx.AppError
		if !errors.As(qrErr, &appErr) {
			t.Fatalf("expected *httpx.AppError, got %T (%v)", qrErr, qrErr)
		}
		if appErr.HTTPStatus != http.StatusServiceUnavailable {
			t.Fatalf("expected HTTP 503, got %d", appErr.HTTPStatus)
		}
		if string(appErr.Code) != clienttools.BrowserExtensionNotConnectedErrorCode {
			t.Fatalf("expected error code %q, got %q", clienttools.BrowserExtensionNotConnectedErrorCode, appErr.Code)
		}

		_ = conn.Close(websocket.StatusNormalClosure, "done")
		<-done
	})
}
