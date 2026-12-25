package model

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestV24A_StatusTagStrippingAndVisibleBodyDetection(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantClean   string
		wantVisible bool
	}{
		{name: "empty", raw: "", wantClean: "", wantVisible: false},
		{name: "whitespace_only", raw: "   \n\t\r\n ", wantClean: "   \n\t\r\n ", wantVisible: false},
		{name: "complete_status_tag_only", raw: "<fairy_status>正在查资料…</fairy_status>", wantClean: "", wantVisible: false},
		{name: "status_tag_with_spaces", raw: "  <fairy_status>正在核对日程…</fairy_status>\n  ", wantClean: "  \n  ", wantVisible: false},
		{name: "unclosed_status_tag_tail", raw: "<fairy_status>正在", wantClean: "", wantVisible: false},
		{name: "status_tag_then_visible_body", raw: "<fairy_status>正在搜索…</fairy_status>\n你好，结果如下[1]", wantClean: "\n你好，结果如下[1]", wantVisible: true},
		{name: "plain_body", raw: "Hello world", wantClean: "Hello world", wantVisible: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripHiddenProtocolTags(tc.raw); got != tc.wantClean {
				t.Fatalf("StripHiddenProtocolTags(%q) = %q, want %q", tc.raw, got, tc.wantClean)
			}
			if got := HasVisibleBodyText(tc.raw); got != tc.wantVisible {
				t.Fatalf("HasVisibleBodyText(%q) = %v, want %v", tc.raw, got, tc.wantVisible)
			}
		})
	}
}

func TestV24A_StatusStreamLifecycleDelayedBubbleEmptyCancelAndSQLitePersistence(t *testing.T) {
	now := time.Now().UTC()

	// Channels to step SSE deterministically for Run 1 (full lifecycle with citations + receipt trace)
	stepStatus1 := make(chan struct{})
	stepHiddenDelta := make(chan struct{})
	stepVisibleDelta := make(chan struct{})
	stepPostBodyStatus := make(chan struct{})
	stepDone := make(chan struct{})

	// Channels for Run 2 (0-char error removes empty assistant bubble & marks user retryable)
	stepErr0 := make(chan struct{})
	// Channels for Run 3 (0-char stopped removes empty assistant bubble & marks user retryable)
	stepStop0 := make(chan struct{})

	var runCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/messages" {
			n := runCount.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SendMessageResponse{
				UserMessage: protocol.MessageDTO{
					ID:        fmt.Sprintf("u-%d", n),
					BotID:     "bot-1",
					Seq:       int64(n*2 - 1),
					Role:      protocol.MessageRoleUser,
					Content:   fmt.Sprintf("问题 %d", n),
					Status:    protocol.MessageStatusCompleted,
					CreatedAt: now.Add(time.Duration(n) * time.Second),
				},
				AssistantMessage: protocol.MessageDTO{
					ID:        fmt.Sprintf("a-%d", n),
					BotID:     "bot-1",
					Seq:       int64(n * 2),
					Role:      protocol.MessageRoleAssistant,
					Content:   "",
					Status:    protocol.MessageStatusStreaming,
					CreatedAt: now.Add(time.Duration(n)*time.Second + 100*time.Millisecond),
				},
				RunID: fmt.Sprintf("run-%d", n),
			}))
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/runs/") && strings.HasSuffix(r.URL.Path, "/stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			writeSSE := func(ev protocol.SSEEventType, payload any) {
				b, _ := json.Marshal(protocol.SSEEnvelope{Event: ev, Data: payload})
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, string(b))
				if fl != nil {
					fl.Flush()
				}
			}
			waitStep := func(ch <-chan struct{}) bool {
				select {
				case <-ch:
					return true
				case <-r.Context().Done():
					return false
				}
			}

			switch r.URL.Path {
			case "/v1/runs/run-1/stream":
				if !waitStep(stepStatus1) {
					return
				}
				writeSSE(protocol.SSEEventStatus, protocol.SSEStatusPayload{Text: "正在联网搜索最新消息…"})
				if !waitStep(stepHiddenDelta) {
					return
				}
				writeSSE(protocol.SSEEventDelta, protocol.SSEDeltaPayload{Text: "   \n"})
				if !waitStep(stepVisibleDelta) {
					return
				}
				writeSSE(protocol.SSEEventDelta, protocol.SSEDeltaPayload{Text: "这是首个可见正文[1]。"})
				if !waitStep(stepPostBodyStatus) {
					return
				}
				writeSSE(protocol.SSEEventStatus, protocol.SSEStatusPayload{Text: "正在写入日程…"})
				if !waitStep(stepDone) {
					return
				}
				finalMsg := protocol.MessageDTO{
					ID:        "a-1",
					BotID:     "bot-1",
					Seq:       2,
					Role:      protocol.MessageRoleAssistant,
					Content:   "这是首个可见正文[1]。",
					Status:    protocol.MessageStatusCompleted,
					CreatedAt: now.Add(1100 * time.Millisecond),
					Citations: []protocol.CitationDTO{
						{Index: 1, Title: "Fairy V2.4 发布说明", URL: "https://example.com/v24", Domain: "example.com", PublishedAt: "2026-12-24"},
					},
					ToolTraces: []protocol.ToolTraceDTO{
						{
							CallID:       "tr-read",
							ToolName:     "web_search",
							Summary:      "联网搜索",
							Succeeded:    true,
							CapsuleMode:  "hidden",
							RunningLabel: "正在联网搜索…",
						},
						{
							CallID:       "tr-write",
							ToolName:     "file_edit",
							Summary:      "已更新 README.md",
							Succeeded:    true,
							CapsuleMode:  "receipt",
							LinesAdded:   3,
							LinesRemoved: 1,
							DiffPreview:  "-old\n+new",
						},
					},
				}
				writeSSE(protocol.SSEEventDone, protocol.SSEDonePayload{
					Message: finalMsg,
				})
			case "/v1/runs/run-2/stream":
				if !waitStep(stepErr0) {
					return
				}
				writeSSE(protocol.SSEEventError, protocol.SSEErrorPayload{
					Code:    protocol.ErrorCode("LLM_UPSTREAM"),
					Message: "模型暂时不可用",
				})
			case "/v1/runs/run-3/stream":
				if !waitStep(stepStop0) {
					return
				}
				writeSSE(protocol.SSEEventStopped, protocol.SSEStoppedPayload{
					EmptyCanceled: true,
				})
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	dbPath := filepath.Join(t.TempDir(), "v24a.db")
	store, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v24a", secrets, nil)
	_ = client.SetTokens("tok-v24a", time.Now().Add(time.Hour), "ref-v24a")
	app := NewAppState(store, client, secrets)
	defer app.Shutdown()
	app.SetCurrentUser(&protocol.UserDTO{ID: "user-1", Email: "u1@test", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "user-1", Name: "Fairy", IsDefault: true}})
	app.SetSelectedBotID("bot-1")

	ctx := context.Background()

	// --- Run 1: Delayed bubble + status updates + citations & receipt persistence ---
	if _, err := app.SendMessage(ctx, "bot-1", "问题 1", nil); err != nil {
		t.Fatalf("SendMessage #1: %v", err)
	}
	run1 := app.ActiveRunForBot("bot-1")
	if run1 == nil {
		t.Fatalf("expected active run-1")
	}
	if got := run1.GetStatusText(); got != DefaultThinkingStatus {
		t.Fatalf("expected initial optimistic status %q, got %q", DefaultThinkingStatus, got)
	}
	if run1.HasVisibleBody() {
		t.Fatalf("expected HasVisibleBody=false before first visible delta")
	}

	waitFor := func(cond func() bool, desc string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %s", desc)
	}

	// Status event updates Shimmer in place, still no visible body
	close(stepStatus1)
	waitFor(func() bool { return run1.GetStatusText() == "正在联网搜索最新消息…" }, "status event update")
	if run1.HasVisibleBody() {
		t.Fatalf("status event must not flip HasVisibleBody to true")
	}

	// Whitespace-only delta must NOT reveal empty assistant bubble
	close(stepHiddenDelta)
	time.Sleep(50 * time.Millisecond)
	if run1.HasVisibleBody() {
		t.Fatalf("whitespace-only delta must keep HasVisibleBody=false")
	}

	// First visible body char reveals bubble and clears Shimmer
	close(stepVisibleDelta)
	waitFor(func() bool { return run1.HasVisibleBody() && run1.GetStatusText() == "" }, "first visible delta")

	// Post-body status event re-enables Shimmer beneath existing bubble
	close(stepPostBodyStatus)
	waitFor(func() bool { return run1.GetStatusText() == "正在写入日程…" && run1.HasVisibleBody() }, "post-body status")

	// Done clears Shimmer and persists Citations + ToolTraces to local SQLite
	close(stepDone)
	waitFor(func() bool { return app.ActiveRunForBot("bot-1") == nil }, "run-1 done")

	cached, err := store.ListMessages("user-1", "bot-1", 20)
	if err != nil {
		t.Fatalf("ListMessages from SQLite: %v", err)
	}
	var gotA1 *protocol.MessageDTO
	for i := range cached {
		if cached[i].ID == "a-1" {
			gotA1 = &cached[i]
		}
	}
	if gotA1 == nil {
		t.Fatalf("expected a-1 persisted in SQLite, got %+v", cached)
	}
	if len(gotA1.Citations) != 1 || gotA1.Citations[0].URL != "https://example.com/v24" || gotA1.Citations[0].Domain != "example.com" {
		t.Fatalf("expected Citations persisted in SQLite, got %+v", gotA1.Citations)
	}
	if len(gotA1.ToolTraces) != 2 || gotA1.ToolTraces[1].CapsuleMode != "receipt" || gotA1.ToolTraces[1].LinesAdded != 3 {
		t.Fatalf("expected ToolTraces persisted in SQLite, got %+v", gotA1.ToolTraces)
	}

	// --- Run 2: 0-char SSEEventError removes empty assistant placeholder and marks user message retryable ---
	if _, err := app.SendMessage(ctx, "bot-1", "问题 2", nil); err != nil {
		t.Fatalf("SendMessage #2: %v", err)
	}
	close(stepErr0)
	waitFor(func() bool { return app.ActiveRunForBot("bot-1") == nil }, "run-2 error settle")
	for _, m := range app.Messages.Peek() {
		if m.ID == "a-2" {
			t.Fatalf("0-char failed assistant placeholder a-2 must be removed (no empty bubble)")
		}
	}
	if !app.RetryableMsgIDs.Peek()["u-2"] {
		t.Fatalf("expected user message u-2 marked retryable after 0-char error")
	}

	// --- Run 3: 0-char SSEEventStopped removes empty assistant placeholder and marks user message retryable ---
	if _, err := app.SendMessage(ctx, "bot-1", "问题 3", nil); err != nil {
		t.Fatalf("SendMessage #3: %v", err)
	}
	close(stepStop0)
	waitFor(func() bool { return app.ActiveRunForBot("bot-1") == nil }, "run-3 stopped settle")
	for _, m := range app.Messages.Peek() {
		if m.ID == "a-3" {
			t.Fatalf("0-char stopped assistant placeholder a-3 must be removed (no empty bubble)")
		}
	}
	if !app.RetryableMsgIDs.Peek()["u-3"] {
		t.Fatalf("expected user message u-3 marked retryable after 0-char stop")
	}
}

func TestV24A_ApproveToolApprovalRememberScopeAndCitationURLValidation(t *testing.T) {
	var mu sync.Mutex
	recordedScopes := map[string]string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/approvals/") && strings.HasSuffix(r.URL.Path, "/approve") {
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/approvals/"), "/approve")
			var req protocol.ApproveToolApprovalRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			recordedScopes[id] = req.RememberForTurnScope
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ApprovalDecisionResponse{
				Approval: protocol.ToolApprovalDTO{
					ID:        id,
					BotID:     "bot-1",
					MessageID: "m-1",
					Status:    protocol.ToolApprovalSucceeded,
				},
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "approvals.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-ap", secrets, nil)
	_ = client.SetTokens("tok-ap", time.Now().Add(time.Hour), "ref-ap")
	app := NewAppState(store, client, secrets)
	defer app.Shutdown()

	ctx := context.Background()

	// 1. L2 write with AllowRememberForTurn=true and checkbox checked -> sends "same_tool"
	l2Card := protocol.ToolApprovalDTO{
		ID:                   "ap-l2",
		BotID:                "bot-1",
		MessageID:            "m-1",
		RiskLevel:            protocol.ToolApprovalRiskWrite,
		AllowRememberForTurn: true,
		Status:               protocol.ToolApprovalPending,
	}
	if _, err := app.ApproveToolApprovalWithRemember(ctx, l2Card, true); err != nil {
		t.Fatalf("ApproveToolApprovalWithRemember L2: %v", err)
	}

	// 2. Destructive / L3 card even if caller passes rememberForTurn=true -> strictly "none"
	l3Card := protocol.ToolApprovalDTO{
		ID:                   "ap-l3",
		BotID:                "bot-1",
		MessageID:            "m-1",
		RiskLevel:            protocol.ToolApprovalRiskDestructive,
		AllowRememberForTurn: true, // even hostile flag must be blocked for destructive
		Status:               protocol.ToolApprovalPending,
	}
	if _, err := app.ApproveToolApprovalWithRemember(ctx, l3Card, true); err != nil {
		t.Fatalf("ApproveToolApprovalWithRemember L3: %v", err)
	}

	// 3. Card with AllowRememberForTurn=false -> strictly "none"
	noRemCard := protocol.ToolApprovalDTO{
		ID:                   "ap-norem",
		BotID:                "bot-1",
		MessageID:            "m-1",
		RiskLevel:            protocol.ToolApprovalRiskWrite,
		AllowRememberForTurn: false,
		Status:               protocol.ToolApprovalPending,
	}
	if _, err := app.ApproveToolApprovalWithRemember(ctx, noRemCard, true); err != nil {
		t.Fatalf("ApproveToolApprovalWithRemember AllowFalse: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if recordedScopes["ap-l2"] != "same_tool" {
		t.Fatalf("expected ap-l2 scope=same_tool, got %q", recordedScopes["ap-l2"])
	}
	if recordedScopes["ap-l3"] != "none" {
		t.Fatalf("expected ap-l3 destructive scope=none, got %q", recordedScopes["ap-l3"])
	}
	if recordedScopes["ap-norem"] != "none" {
		t.Fatalf("expected ap-norem scope=none, got %q", recordedScopes["ap-norem"])
	}

	// 4. External citation URL security validation
	validURLs := []string{
		"https://example.com/article?id=1#top",
		"http://docs.example.org/guide",
	}
	for _, u := range validURLs {
		if err := ValidateExternalCitationURL(u); err != nil {
			t.Fatalf("expected valid citation URL %q, got err=%v", u, err)
		}
	}
	badURLs := []string{
		"",
		"   ",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"data:text/html,<script>alert(1)</script>",
		"https://user:pass@example.com/secret",
		"/relative/path",
		"https:///no-host",
	}
	for _, u := range badURLs {
		if err := ValidateExternalCitationURL(u); err == nil {
			t.Fatalf("expected invalid citation URL %q to be rejected", u)
		}
	}
}

func TestV24A_AdminWebSearchConfigLifecycleAndCrossAccountIsolation(t *testing.T) {
	var mu sync.Mutex
	stored := protocol.WebSearchConfigDTO{
		Enabled:        false,
		Provider:       protocol.WebSearchProviderTavily,
		TimeoutSeconds: 12,
	}
	var lastTestReq protocol.TestWebSearchRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/settings/web-search":
			mu.Lock()
			cp := stored
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(cp))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/admin/settings/web-search":
			var req protocol.UpdateWebSearchConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			stored.Enabled = req.Enabled
			stored.Provider = req.Provider
			stored.BaseURL = req.BaseURL
			if req.TimeoutSeconds > 0 {
				stored.TimeoutSeconds = req.TimeoutSeconds
			}
			if req.ClearAPIKey {
				stored.HasAPIKey = false
				stored.APIKeyMasked = ""
			} else if req.APIKey != "" {
				stored.HasAPIKey = true
				stored.APIKeyMasked = "tvly-****"
			}
			cp := stored
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(cp))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/settings/web-search/test":
			var req protocol.TestWebSearchRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastTestReq = req
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestWebSearchResponse{
				OK:        true,
				Provider:  string(req.Provider),
				LatencyMs: 88,
				Count:     3,
				Citations: []protocol.CitationDTO{{Index: 1, Title: "Test Hit", URL: "https://example.com", Domain: "example.com"}},
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, err := OpenLocalStore(filepath.Join(t.TempDir(), "ws.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer store.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-ws", secrets, nil)
	_ = client.SetTokens("tok-ws", time.Now().Add(time.Hour), "ref-ws")
	app := NewAppState(store, client, secrets)
	defer app.Shutdown()

	app.CurrentUser.Set(&protocol.UserDTO{ID: "admin-1", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
	app.AdminSettings.Set(&protocol.SystemSettingsDTO{})

	ctx := context.Background()
	cfg, err := app.LoadAdminWebSearchConfig(ctx)
	if err != nil || cfg.Provider != protocol.WebSearchProviderTavily {
		t.Fatalf("LoadAdminWebSearchConfig: cfg=%+v err=%v", cfg, err)
	}

	updated, err := app.UpdateAdminWebSearchConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderSearXNG,
		BaseURL:        "http://searxng.internal:8080",
		TimeoutSeconds: 15,
	})
	if err != nil || !updated.Enabled || updated.Provider != protocol.WebSearchProviderSearXNG || updated.BaseURL != "http://searxng.internal:8080" {
		t.Fatalf("UpdateAdminWebSearchConfig: updated=%+v err=%v", updated, err)
	}
	if app.AdminWebSearchConfig.Peek() == nil || app.AdminWebSearchConfig.Peek().Provider != protocol.WebSearchProviderSearXNG {
		t.Fatalf("expected AdminWebSearchConfig signal updated")
	}
	if app.AdminSettings.Peek().WebSearch == nil || app.AdminSettings.Peek().WebSearch.BaseURL != "http://searxng.internal:8080" {
		t.Fatalf("expected AdminSettings.WebSearch mirrored")
	}

	testResp, err := app.TestAdminWebSearch(ctx, protocol.TestWebSearchRequest{
		Query:    "Fairy AI",
		Provider: protocol.WebSearchProviderSearXNG,
		BaseURL:  "http://searxng.internal:8080",
	})
	if err != nil || !testResp.OK || testResp.Count != 3 || testResp.LatencyMs != 88 {
		t.Fatalf("TestAdminWebSearch: resp=%+v err=%v", testResp, err)
	}
	mu.Lock()
	if lastTestReq.Query != "Fairy AI" || lastTestReq.BaseURL != "http://searxng.internal:8080" {
		mu.Unlock()
		t.Fatalf("unexpected test request payload: %+v", lastTestReq)
	}
	mu.Unlock()

	// Cross-account / logout isolation clears AdminWebSearchConfig
	app.Logout(ctx, false)
	if app.AdminWebSearchConfig.Peek() != nil {
		t.Fatalf("expected AdminWebSearchConfig cleared on Logout")
	}
}
