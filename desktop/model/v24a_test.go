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
		Provider:       protocol.WebSearchProviderExa,
		TimeoutSeconds: 15,
		SearchType:     protocol.ExaSearchTypeAuto,
		ContentMode:    protocol.ExaContentModeHighlights,
		NumResults:     5,
		MaxCharacters:  2000,
		MaxAgeHours:    -1,
	}
	var lastTestReq protocol.TestWebSearchRequest
	var lastEmbTestReq protocol.TestEmbeddingConfigRequest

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
			stored.Provider = protocol.WebSearchProviderExa
			stored.BaseURL = req.BaseURL
			if req.TimeoutSeconds > 0 {
				stored.TimeoutSeconds = req.TimeoutSeconds
			}
			if req.SearchType.IsValid() {
				stored.SearchType = req.SearchType
			}
			if req.ContentMode.IsValid() {
				stored.ContentMode = req.ContentMode
			}
			if req.NumResults > 0 {
				stored.NumResults = req.NumResults
			}
			if req.MaxCharacters > 0 {
				stored.MaxCharacters = req.MaxCharacters
			}
			if req.MaxAgeHours != nil {
				stored.MaxAgeHours = *req.MaxAgeHours
			}
			if req.ClearAPIKey {
				stored.HasAPIKey = false
				stored.APIKeyMasked = ""
			} else if req.APIKey != "" {
				stored.HasAPIKey = true
				stored.APIKeyMasked = "exa-****"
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
				Provider:  string(protocol.WebSearchProviderExa),
				LatencyMs: 88,
				Count:     1,
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/embedding-config/test":
			var req protocol.TestEmbeddingConfigRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastEmbTestReq = req
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestEmbeddingConfigResponse{
				OK:         true,
				LatencyMs:  64,
				Dimensions: 1536,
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
	if err != nil || cfg.Provider != protocol.WebSearchProviderExa {
		t.Fatalf("LoadAdminWebSearchConfig: cfg=%+v err=%v", cfg, err)
	}

	maxAge := 24
	updated, err := app.UpdateAdminWebSearchConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderExa,
		APIKey:         "exa-live-key",
		BaseURL:        "https://exa.proxy.example.com",
		TimeoutSeconds: 18,
		SearchType:     protocol.ExaSearchTypeDeep,
		ContentMode:    protocol.ExaContentModeText,
		NumResults:     8,
		MaxCharacters:  3000,
		MaxAgeHours:    &maxAge,
	})
	if err != nil || !updated.Enabled || updated.Provider != protocol.WebSearchProviderExa || updated.BaseURL != "https://exa.proxy.example.com" || updated.SearchType != protocol.ExaSearchTypeDeep {
		t.Fatalf("UpdateAdminWebSearchConfig: updated=%+v err=%v", updated, err)
	}
	if app.AdminWebSearchConfig.Peek() == nil || app.AdminWebSearchConfig.Peek().Provider != protocol.WebSearchProviderExa {
		t.Fatalf("expected AdminWebSearchConfig signal updated")
	}
	if app.AdminSettings.Peek().WebSearch == nil || app.AdminSettings.Peek().WebSearch.BaseURL != "https://exa.proxy.example.com" {
		t.Fatalf("expected AdminSettings.WebSearch mirrored")
	}

	testResp, err := app.TestAdminWebSearch(ctx, protocol.TestWebSearchRequest{
		BaseURL:        "https://exa.proxy.example.com",
		SearchType:     protocol.ExaSearchTypeDeep,
		ContentMode:    protocol.ExaContentModeText,
		TimeoutSeconds: 18,
	})
	if err != nil || !testResp.OK || testResp.Count != 1 || testResp.LatencyMs != 88 {
		t.Fatalf("TestAdminWebSearch: resp=%+v err=%v", testResp, err)
	}
	mu.Lock()
	if lastTestReq.BaseURL != "https://exa.proxy.example.com" || lastTestReq.SearchType != protocol.ExaSearchTypeDeep {
		mu.Unlock()
		t.Fatalf("unexpected test request payload: %+v", lastTestReq)
	}
	mu.Unlock()

	embResp, err := app.TestAdminEmbeddingConfig(ctx, protocol.TestEmbeddingConfigRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "text-embedding-3-small",
		Dimensions:      1536,
	})
	if err != nil || !embResp.OK || embResp.Dimensions != 1536 || embResp.LatencyMs != 64 {
		t.Fatalf("TestAdminEmbeddingConfig: resp=%+v err=%v", embResp, err)
	}
	mu.Lock()
	if lastEmbTestReq.ProviderModelID != "text-embedding-3-small" {
		mu.Unlock()
		t.Fatalf("unexpected embedding test request payload: %+v", lastEmbTestReq)
	}
	mu.Unlock()
	if app.AdminEmbeddingConfig.Peek() != nil {
		t.Fatalf("TestAdminEmbeddingConfig must not mutate AppState.AdminEmbeddingConfig")
	}

	// Cross-account / logout isolation clears AdminWebSearchConfig
	app.Logout(ctx, false)
	if app.AdminWebSearchConfig.Peek() != nil {
		t.Fatalf("expected AdminWebSearchConfig cleared on Logout")
	}
}

func TestP1_2_ToolStartDoesNotOverwriteExplicitServerStatus(t *testing.T) {
	gate1 := make(chan struct{})
	gate2 := make(chan struct{})
	var step atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/runs/run-p12-1/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			// 1. Explicit SSEEventStatus arrives first
			_, _ = w.Write([]byte("id: 1\nevent: status\ndata: {\"event\":\"status\",\"data\":{\"bot_id\":\"bot-1\",\"message_id\":\"a-1\",\"text\":\"正在搜索「上海天气」\"}}\n\n"))
			// 2. Generic SSEEventToolStart arrives next -> MUST NOT overwrite explicit status or ToolStatus!
			_, _ = w.Write([]byte("id: 2\nevent: tool_start\ndata: {\"event\":\"tool_start\",\"data\":{\"call_id\":\"c1\",\"tool_name\":\"web_search\",\"display_status\":\"正在联网搜索…\",\"running_label\":\"正在联网搜索…\"}}\n\n"))
			fl.Flush()
			step.Store(1)
			<-gate1
			// 3. Visible body delta arrives -> clears StatusText and resets hasServerStatus
			_, _ = w.Write([]byte("id: 3\nevent: delta\ndata: {\"event\":\"delta\",\"data\":{\"text\":\"上海今天晴，\",\"seq\":1}}\n\n"))
			fl.Flush()
			<-gate2
			_, _ = w.Write([]byte("id: 4\nevent: done\ndata: {\"event\":\"done\",\"data\":{\"message\":{\"id\":\"a-1\",\"bot_id\":\"bot-1\",\"seq\":2,\"role\":\"assistant\",\"content\":\"上海今天晴，22度。\",\"status\":\"completed\"}}}\n\n"))
			fl.Flush()
			return
		}
		if r.URL.Path == "/v1/runs/run-p12-2/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			// Without prior SSEEventStatus, SSEEventToolStart MUST NOT populate StatusText or ToolStatus.
			_, _ = w.Write([]byte("id: 1\nevent: tool_start\ndata: {\"event\":\"tool_start\",\"data\":{\"call_id\":\"c2\",\"tool_name\":\"web_fetch\",\"display_status\":\"正在查看网页…\"}}\n\n"))
			fl.Flush()
			step.Store(2)
			<-gate2
			_, _ = w.Write([]byte("id: 2\nevent: done\ndata: {\"event\":\"done\",\"data\":{\"message\":{\"id\":\"a-2\",\"bot_id\":\"bot-1\",\"seq\":4,\"role\":\"assistant\",\"content\":\"完成\",\"status\":\"completed\"}}}\n\n"))
			fl.Flush()
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p12.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-p12", secrets, nil)
	_ = client.SetTokens("tok-p12", time.Now().Add(time.Hour), "ref-p12")
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	app.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.Bots.Set([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy"}})
	app.SelectedBotID.Set("bot-1")

	// Scenario 1: SSEEventStatus followed by SSEEventToolStart preserves specific SSEEventStatus and leaves ToolStatus empty.
	run1 := app.AttachRunStream("bot-1", "run-p12-1", "u-1", "a-1")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if run1.GetStatusText() == "正在搜索「上海天气」" && step.Load() >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(25 * time.Millisecond)
	if run1.GetToolStatus() != "" {
		t.Fatalf("P2-9: SSEEventToolStart must NOT populate ToolStatus, got %q", run1.GetToolStatus())
	}
	if got := run1.GetStatusText(); got != "正在搜索「上海天气」" {
		t.Fatalf("P1-2: SSEEventToolStart MUST NOT overwrite explicit SSEEventStatus! got %q", got)
	}
	if !run1.HasServerStatus() {
		t.Fatalf("P1-2: expected HasServerStatus()==true while explicit status active")
	}

	close(gate1)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if run1.HasVisibleBody() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if run1.GetStatusText() != "" || run1.HasServerStatus() {
		t.Fatalf("P1-2: expected visible delta to clear StatusText and reset hasServerStatus, status=%q hasSrv=%v", run1.GetStatusText(), run1.HasServerStatus())
	}

	// Scenario 2 (V2.11 AC #13 + P2-9): Without SSEEventStatus, SSEEventToolStart MUST NOT populate StatusText or ToolStatus;
	// Shimmer stays on neutral DefaultThinkingStatus ("思考中…").
	run2 := app.AttachRunStream("bot-1", "run-p12-2", "u-2", "a-2")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if step.Load() >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(25 * time.Millisecond)
	if run2.GetToolStatus() != "" {
		t.Fatalf("P2-9: tool_start must NOT populate ToolStatus, got %q", run2.GetToolStatus())
	}
	if got := run2.GetStatusText(); got != DefaultThinkingStatus {
		t.Fatalf("V2.11 AC #13: tool_start must NOT populate fallback StatusText; want %q, got %q", DefaultThinkingStatus, got)
	}
	close(gate2)
	<-run2.finishedCh
}

func TestP1_3_DesktopRejectsRememberForTurnOnScheduledAndShellExec(t *testing.T) {
	var mu sync.Mutex
	scopes := make(map[string]string)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/approvals/") {
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/approvals/"), "/approve")
			var req protocol.ApproveToolApprovalRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			scopes[id] = req.RememberForTurnScope
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ApprovalDecisionResponse{
				Approval: protocol.ToolApprovalDTO{ID: id, BotID: "bot-1", MessageID: "m-1", Status: protocol.ToolApprovalSucceeded},
			}))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p13.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-p13", secrets, nil)
	_ = client.SetTokens("tok-p13", time.Now().Add(time.Hour), "ref-p13")
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	ctx := context.Background()
	for _, card := range []protocol.ToolApprovalDTO{
		{ID: "ap-sched", BotID: "bot-1", MessageID: "m-1", Source: protocol.ToolApprovalSourceScheduled, ToolName: "gmail_send_message", RiskLevel: protocol.ToolApprovalRiskWrite, AllowRememberForTurn: true, Status: protocol.ToolApprovalPending},
		{ID: "ap-shell", BotID: "bot-1", MessageID: "m-1", Source: protocol.ToolApprovalSourceChat, ToolName: "shell_exec", RiskLevel: protocol.ToolApprovalRiskWrite, AllowRememberForTurn: true, Status: protocol.ToolApprovalPending},
	} {
		if _, err := app.ApproveToolApprovalWithRemember(ctx, card, true); err != nil {
			t.Fatalf("ApproveToolApprovalWithRemember(%s): %v", card.ID, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if scopes["ap-sched"] != "none" || scopes["ap-shell"] != "none" {
		t.Fatalf("P1-3: expected scope=none for scheduled and shell_exec, got %+v", scopes)
	}
}

func TestP1_6_ZeroBodyErrorAndRealtimeEventsNeverResurrectGhostBubble(t *testing.T) {
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p16.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient("http://127.0.0.1:1", "dev-p16", secrets, nil)
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	app.CurrentUser.Set(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.Bots.Set([]protocol.BotDTO{{ID: "bot-1", UserID: "u1", Name: "Fairy"}})
	app.SelectedBotID.Set("bot-1")

	now := time.Now().UTC()
	parentID := "u-msg-1"
	userMsg := protocol.MessageDTO{ID: parentID, BotID: "bot-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "你好", Status: protocol.MessageStatusCompleted, CreatedAt: now}
	app.Messages.Set([]protocol.MessageDTO{userMsg})
	app.mergeCachedBotMessages("bot-1", []protocol.MessageDTO{userMsg})

	// Simulate hostile/legacy UserEventMessageCreated carrying a 0-body failed assistant message.
	rawMsg, _ := json.Marshal(protocol.MessageCreatedEventData{
		BotID: "bot-1",
		Message: protocol.MessageDTO{
			ID:                  "a-ghost-1",
			BotID:               "bot-1",
			Seq:                 2,
			Role:                protocol.MessageRoleAssistant,
			ParentUserMessageID: &parentID,
			Content:             "",
			Status:              protocol.MessageStatusFailed,
			CreatedAt:           now.Add(time.Second),
		},
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{Event: protocol.UserEventMessageCreated}, rawMsg)

	// Simulate UserEventRunFinished with status=failed.
	rawFin, _ := json.Marshal(protocol.RunFinishedEventData{
		BotID:              "bot-1",
		RunID:              "run-ghost-1",
		AssistantMessageID: "a-ghost-1",
		Status:             protocol.MessageStatusFailed,
	})
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{Event: protocol.UserEventRunFinished}, rawFin)

	for _, m := range app.Messages.Peek() {
		if m.ID == "a-ghost-1" {
			t.Fatalf("P1-6: empty failed assistant message MUST NOT be resurrected into Messages")
		}
	}
	if !app.RetryableMsgIDs.Peek()[parentID] {
		t.Fatalf("P1-6: expected parent user message %s marked retryable", parentID)
	}

	// A failed assistant message carrying ONLY legacy Citations (no visible text or cards)
	// must also be treated as a ghost empty failed assistant bubble.
	if !isGhostEmptyFailedAssistant(protocol.MessageDTO{
		ID:     "a-ghost-cite-only",
		Role:   protocol.MessageRoleAssistant,
		Status: protocol.MessageStatusFailed,
		Citations: []protocol.CitationDTO{
			{Index: 1, Title: "Legacy", URL: "https://example.com", Domain: "example.com"},
		},
	}) {
		t.Fatalf("expected failed assistant message with only Citations to be treated as ghost empty bubble")
	}
}
