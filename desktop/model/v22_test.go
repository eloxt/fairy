package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV22_ValidateOAuthAuthorizeURL(t *testing.T) {
	cases := []struct {
		name      string
		authURL   string
		serverURL string
		wantErr   bool
	}{
		{
			name:      "https allowed on prod server",
			authURL:   "https://accounts.google.com/o/oauth2/v2/auth?client_id=abc&state=xyz",
			serverURL: "https://fairy.eloxt.cn",
			wantErr:   false,
		},
		{
			name:      "http remote rejected on prod server",
			authURL:   "http://accounts.google.com/o/oauth2/v2/auth",
			serverURL: "https://fairy.eloxt.cn",
			wantErr:   true,
		},
		{
			name:      "http remote rejected even on local server",
			authURL:   "http://evil.example.com/oauth",
			serverURL: "http://127.0.0.1:8080",
			wantErr:   true,
		},
		{
			name:      "http loopback allowed when server is loopback",
			authURL:   "http://127.0.0.1:9999/oauth/google/auth?state=1",
			serverURL: "http://127.0.0.1:8080",
			wantErr:   false,
		},
		{
			name:      "http localhost allowed when server is localhost",
			authURL:   "http://localhost:9999/oauth/google/auth?state=1",
			serverURL: "http://localhost:8080",
			wantErr:   false,
		},
		{
			name:      "http loopback rejected when server is https prod",
			authURL:   "http://127.0.0.1:9999/oauth/google/auth",
			serverURL: "https://fairy.eloxt.cn",
			wantErr:   true,
		},
		{
			name:      "javascript scheme rejected",
			authURL:   "javascript:alert(1)",
			serverURL: "http://127.0.0.1:8080",
			wantErr:   true,
		},
		{
			name:      "file scheme rejected",
			authURL:   "file:///etc/passwd",
			serverURL: "http://127.0.0.1:8080",
			wantErr:   true,
		},
		{
			name:      "data scheme rejected",
			authURL:   "data:text/html,<script>alert(1)</script>",
			serverURL: "https://fairy.eloxt.cn",
			wantErr:   true,
		},
		{
			name:      "embedded userinfo rejected",
			authURL:   "https://user:pass@accounts.google.com/auth",
			serverURL: "https://fairy.eloxt.cn",
			wantErr:   true,
		},
		{
			name:      "empty url rejected",
			authURL:   "   ",
			serverURL: "https://fairy.eloxt.cn",
			wantErr:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateOAuthAuthorizeURL(tc.authURL, tc.serverURL, false)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for authURL=%q serverURL=%q, got nil", tc.authURL, tc.serverURL)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("expected nil error for authURL=%q serverURL=%q, got %v", tc.authURL, tc.serverURL, err)
			}
		})
	}
}

func TestV22_ConnectionsLifecycleLogoutAndCrossAccountIsolation(t *testing.T) {
	var mu sync.Mutex
	calEnabled := true
	gmailEnabled := false
	returnEvilURL := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.ConnectionsOverviewResponse{
				OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
					{
						AppID:        "app-cal",
						SourceKey:    "oauth:app-cal",
						Name:         "日程同步",
						Icon:         "calendar",
						Color:        "sky",
						Status:       protocol.OAuthStatusConnected,
						AccountLabel: "userA@example.com",
						ToolCount:    4,
					},
					{
						AppID:        "app-docs",
						SourceKey:    "oauth:app-docs",
						Name:         "团队知识库",
						Icon:         "book",
						Color:        "violet",
						Status:       protocol.OAuthStatusNeedsReauth,
						AccountLabel: "userA@example.com",
					},
				},
				PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/connectors/oauth/app-notion/start":
			mu.Lock()
			evil := returnEvilURL
			mu.Unlock()
			authURL := "https://api.notion.com/v1/oauth/authorize?client_id=123"
			if evil {
				authURL = "javascript:alert(1)"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.StartOAuthResponse{
				AppID:        "app-notion",
				AuthorizeURL: authURL,
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/connectors":
			mu.Lock()
			cOn, gOn := calEnabled, gmailEnabled
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.BotConnectorsResponse{
				BotID: "bot-1",
				Connectors: []protocol.BotConnectorItemDTO{
					{SourceKey: "oauth:app-cal", Kind: protocol.BotConnectorKindOAuth, DisplayName: "日程同步", Icon: "calendar", Color: "sky", IsEnabled: cOn},
					{SourceKey: "oauth:app-docs", Kind: protocol.BotConnectorKindOAuth, DisplayName: "团队知识库", Icon: "book", Color: "violet", IsEnabled: gOn},
				},
			}})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/bots/bot-1/connectors/"):
			var req protocol.UpdateBotConnectorRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			src := strings.TrimPrefix(r.URL.Path, "/v1/bots/bot-1/connectors/")
			mu.Lock()
			if src == "oauth:app-docs" {
				gmailEnabled = req.IsEnabled
			} else if src == "oauth:app-cal" {
				calEnabled = req.IsEnabled
			}
			cOn, gOn := calEnabled, gmailEnabled
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.BotConnectorsResponse{
				BotID: "bot-1",
				Connectors: []protocol.BotConnectorItemDTO{
					{SourceKey: "oauth:app-cal", Kind: protocol.BotConnectorKindOAuth, DisplayName: "日程同步", Icon: "calendar", Color: "sky", IsEnabled: cOn},
					{SourceKey: "oauth:app-docs", Kind: protocol.BotConnectorKindOAuth, DisplayName: "团队知识库", Icon: "book", Color: "violet", IsEnabled: gOn},
				},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]bool{"ok": true}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.SyncBootstrapResponse{
				User: protocol.UserDTO{ID: "user-B", Email: "b@test.com", Nickname: "UserB", Status: protocol.UserStatusActive},
				Bots: []protocol.BotDTO{{ID: "bot-B", UserID: "user-B", Name: "Fairy", IsDefault: true}},
			}})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":{}}`))
		}
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "v22-model.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v22", secrets, nil)
	_ = client.SetTokens("tok-a", time.Now().Add(time.Hour), "ref-a")
	st := NewAppState(store, client, secrets)
	defer st.Shutdown()

	ctx := context.Background()
	st.SetCurrentUser(&protocol.UserDTO{ID: "user-A", Email: "a@test.com", Status: protocol.UserStatusActive})
	st.SetGate(GateReady)

	// 1. Load connections overview & verify SQLite cache
	ov, err := st.LoadConnectionsOverview(ctx)
	if err != nil {
		t.Fatalf("LoadConnectionsOverview: %v", err)
	}
	if len(ov.OAuthConnectors) != 2 {
		t.Fatalf("expected 2 oauth connectors, got %d", len(ov.OAuthConnectors))
	}
	cachedOv, err := store.LoadConnectionsOverview("user-A")
	if err != nil || cachedOv == nil || len(cachedOv.OAuthConnectors) != 2 {
		t.Fatalf("expected SQLite cached connections overview, got %+v err=%v", cachedOv, err)
	}

	// 2. StartOAuthConnection rejects unsafe javascript: authorize URL
	mu.Lock()
	returnEvilURL = true
	mu.Unlock()
	if _, err := st.StartOAuthConnection(ctx, "app-notion"); err == nil {
		t.Fatalf("expected StartOAuthConnection to reject javascript: URL")
	}
	mu.Lock()
	returnEvilURL = false
	mu.Unlock()
	startResp, err := st.StartOAuthConnection(ctx, "app-notion")
	if err != nil || !strings.HasPrefix(startResp.AuthorizeURL, "https://") {
		t.Fatalf("expected valid https authorize url, got %+v err=%v", startResp, err)
	}

	// 3. Per-bot source-level toggle: dynamic apps toggle independently
	conns, err := st.LoadBotConnectors(ctx, "bot-1")
	if err != nil || len(conns) != 2 {
		t.Fatalf("LoadBotConnectors: %+v err=%v", conns, err)
	}
	updated, err := st.UpdateBotConnector(ctx, "bot-1", "oauth:app-docs", true)
	if err != nil {
		t.Fatalf("UpdateBotConnector: %v", err)
	}
	if !updated[0].IsEnabled || !updated[1].IsEnabled {
		t.Fatalf("expected both apps enabled, got %+v", updated)
	}
	updated, err = st.UpdateBotConnector(ctx, "bot-1", "oauth:app-cal", false)
	if err != nil {
		t.Fatalf("UpdateBotConnector disable app-cal: %v", err)
	}
	if updated[0].IsEnabled || !updated[1].IsEnabled {
		t.Fatalf("expected app-cal disabled while app-docs remains enabled, got %+v", updated)
	}

	// 4. Logout wipes memory & SQLite connection caches cleanly
	st.Logout(ctx, false)
	if st.ConnectionsOverview.Peek() != nil || st.CachedConnectionsOverview() != nil {
		t.Fatalf("expected ConnectionsOverview cleared on Logout")
	}
	if got := st.CachedBotConnectors("bot-1"); len(got) != 0 {
		t.Fatalf("expected cachedBotConnectors cleared on Logout, got %+v", got)
	}
	if cachedAfter, _ := store.LoadConnectionsOverview("user-A"); cachedAfter != nil {
		t.Fatalf("expected SQLite cached_connections cleared for user-A on Logout")
	}
	if cachedBotAfter, _ := store.LoadBotConnectors("user-A", "bot-1"); len(cachedBotAfter) != 0 {
		t.Fatalf("expected SQLite cached_bot_connectors cleared for user-A on Logout")
	}

	// 5. Cross-account switch guard: User A -> User B via BootstrapAndSync wipes User A's cached bot connectors
	st.SetCurrentUser(&protocol.UserDTO{ID: "user-A", Status: protocol.UserStatusActive})
	_, _ = st.LoadBotConnectors(ctx, "bot-1")
	if len(st.CachedBotConnectors("bot-1")) != 2 {
		t.Fatalf("expected user-A cached bot connectors loaded")
	}
	if err := st.BootstrapAndSync(ctx); err != nil {
		t.Fatalf("BootstrapAndSync user-B: %v", err)
	}
	if st.currentUserID() != "user-B" {
		t.Fatalf("expected currentUserID user-B, got %s", st.currentUserID())
	}
	if len(st.CachedBotConnectors("bot-1")) != 0 {
		t.Fatalf("cross-account leak: user-B inherited user-A bot-1 connectors!")
	}
}

func TestV22_ApprovalSixStatesConcurrentDedupeAndNonBlockingStream(t *testing.T) {
	var approveCalls atomic.Int32
	var cancelCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/approvals/app-1/approve":
			approveCalls.Add(1)
			time.Sleep(40 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": protocol.ApprovalDecisionResponse{
				Approval: protocol.ToolApprovalDTO{
					ID:            "app-1",
					BotID:         "bot-1",
					MessageID:     "msg-old",
					HumanTitle:    "发送 Gmail 邮件",
					Status:        protocol.ToolApprovalSucceeded,
					ResultSummary: "已发送邮件给 alice@example.com",
				},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/approvals/app-expired/cancel":
			cancelCalls.Add(1)
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"code":    protocol.ErrConflict,
					"message": "该确认卡片已过期，未执行任何写入操作",
					"details": map[string]any{
						"approval": protocol.ToolApprovalDTO{
							ID:         "app-expired",
							BotID:      "bot-1",
							MessageID:  "msg-old",
							HumanTitle: "删除日程",
							Status:     protocol.ToolApprovalExpired,
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/run-tool/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			// 1. Built-in memory tool (empty DisplayStatus -> must stay silent!)
			_, _ = w.Write([]byte("id: 1\nevent: tool_start\ndata: {\"event\":\"tool_start\",\"data\":{\"call_id\":\"c0\",\"tool_name\":\"memory_add\",\"display_status\":\"\"}}\n\n"))
			// 2. External read tool (non-empty DisplayStatus)
			_, _ = w.Write([]byte("id: 2\nevent: tool_start\ndata: {\"event\":\"tool_start\",\"data\":{\"call_id\":\"c1\",\"tool_name\":\"google_calendar_list_events\",\"display_status\":\"正在查看 Google 日历…\"}}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(35 * time.Millisecond)
			// 3. Tool end clears status
			_, _ = w.Write([]byte("id: 3\nevent: tool_end\ndata: {\"event\":\"tool_end\",\"data\":{\"call_id\":\"c1\",\"tool_name\":\"google_calendar_list_events\",\"succeeded\":true}}\n\n"))
			// 4. Write tool lands pending approval_required (terminal -> unlocks single-flight!)
			_, _ = w.Write([]byte("id: 4\nevent: approval_required\ndata: {\"event\":\"approval_required\",\"data\":{\"approval_id\":\"app-sse\",\"message_id\":\"msg-sse\",\"approval\":{\"id\":\"app-sse\",\"bot_id\":\"bot-1\",\"message_id\":\"msg-sse\",\"human_title\":\"在 Google 日历创建日程\",\"status\":\"pending\",\"risk_level\":\"write\"}}}\n\n"))
			if fl != nil {
				fl.Flush()
			}
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":{}}`))
		}
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "v22-approvals.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v22-app", secrets, nil)
	_ = client.SetTokens("tok", time.Now().Add(time.Hour), "ref")
	st := NewAppState(store, client, secrets)
	defer st.Shutdown()

	ctx := context.Background()
	st.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	st.SetGate(GateReady)
	st.SetSelectedBotID("bot-1")

	pendingApp1 := protocol.ToolApprovalDTO{
		ID:         "app-1",
		BotID:      "bot-1",
		MessageID:  "msg-old",
		HumanTitle: "发送 Gmail 邮件",
		Status:     protocol.ToolApprovalPending,
	}
	pendingExp := protocol.ToolApprovalDTO{
		ID:         "app-expired",
		BotID:      "bot-1",
		MessageID:  "msg-old",
		HumanTitle: "删除日程",
		Status:     protocol.ToolApprovalPending,
	}
	oldMsg := protocol.MessageDTO{
		ID:        "msg-old",
		BotID:     "bot-1",
		Seq:       2,
		Role:      protocol.MessageRoleAssistant,
		Status:    protocol.MessageStatusAwaitingApproval,
		Approvals: []protocol.ToolApprovalDTO{pendingApp1, pendingExp},
	}
	sseMsg := protocol.MessageDTO{
		ID:     "msg-sse",
		BotID:  "bot-1",
		Seq:    4,
		Role:   protocol.MessageRoleAssistant,
		Status: protocol.MessageStatusStreaming,
	}
	bs := st.BotState("bot-1")
	st.mergeCachedBotMessages("bot-1", []protocol.MessageDTO{oldMsg, sseMsg})
	st.mergeCachedMessagesIfSelected("bot-1", []protocol.MessageDTO{oldMsg, sseMsg})
	st.RunOnUI(func() {
		st.Messages.Set([]protocol.MessageDTO{oldMsg, sseMsg})
		bs.Messages.Set([]protocol.MessageDTO{oldMsg, sseMsg})
	})

	// 1. Concurrent double-click approve -> strictly 1 HTTP call & transitions pending -> executing -> succeeded
	var wg sync.WaitGroup
	wg.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer wg.Done()
			_, _ = st.ApproveToolApproval(ctx, pendingApp1)
		}()
	}
	wg.Wait()
	if approveCalls.Load() != 1 {
		t.Fatalf("expected concurrent double-click dedupe to send strictly 1 HTTP approve, got %d", approveCalls.Load())
	}
	var gotApp1 protocol.ToolApprovalDTO
	for _, m := range st.Messages.Peek() {
		if m.ID == "msg-old" {
			for _, a := range m.Approvals {
				if a.ID == "app-1" {
					gotApp1 = a
				}
			}
		}
	}
	if gotApp1.Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("expected app-1 succeeded, got %+v", gotApp1)
	}

	// 2. 409 conflict with expired approval syncs card to expired automatically
	_, cancelErr := st.CancelToolApproval(ctx, pendingExp)
	var conflictErr *ApprovalConflictError
	if !errors.As(cancelErr, &conflictErr) || conflictErr.Latest.Status != protocol.ToolApprovalExpired {
		t.Fatalf("expected ApprovalConflictError(expired), got %v", cancelErr)
	}
	var gotExp protocol.ToolApprovalDTO
	for _, m := range st.Messages.Peek() {
		if m.ID == "msg-old" {
			for _, a := range m.Approvals {
				if a.ID == "app-expired" {
					gotExp = a
				}
			}
		}
	}
	if gotExp.Status != protocol.ToolApprovalExpired {
		t.Fatalf("expected app-expired synced to expired, got %+v", gotExp)
	}

	// 3. SSE tool_start -> tool_end -> approval_required lands pending card and unlocks StreamingBotIDs
	// V2.11 AC #13 + P2-9: SSEEventToolStart/End NEVER write to ToolStatus or StatusText.
	run := st.AttachRunStream("bot-1", "run-tool", "", "msg-sse")
	sawToolStatus := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if run.GetToolStatus() != "" {
			sawToolStatus = true
		}
		var stillStreaming bool
		st.RunOnUI(func() {
			stillStreaming = st.StreamingBotIDs.Peek()["bot-1"]
		})
		if st.ActiveRunForBot("bot-1") == nil && !stillStreaming {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sawToolStatus {
		t.Fatalf("P2-9: SSEEventToolStart/End must NEVER write to ToolStatus")
	}
	var isStreaming bool
	var finalMsgs []protocol.MessageDTO
	st.RunOnUI(func() {
		isStreaming = st.StreamingBotIDs.Peek()["bot-1"]
		finalMsgs = append([]protocol.MessageDTO(nil), st.Messages.Peek()...)
	})
	if isStreaming {
		t.Fatalf("expected StreamingBotIDs[bot-1]=false after terminal approval_required event")
	}
	if run.GetToolStatus() != "" {
		t.Fatalf("expected ToolStatus cleared after stream finished, got %q", run.GetToolStatus())
	}
	var gotSSEApp *protocol.ToolApprovalDTO
	for _, m := range finalMsgs {
		if m.ID == "msg-sse" {
			for i := range m.Approvals {
				if m.Approvals[i].ID == "app-sse" {
					gotSSEApp = &m.Approvals[i]
				}
			}
		}
	}
	if gotSSEApp == nil || gotSSEApp.Status != protocol.ToolApprovalPending {
		t.Fatalf("expected pending approval card landed on msg-sse, got %+v", gotSSEApp)
	}
}
