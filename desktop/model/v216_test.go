package model

import (
	"context"
	"encoding/json"
	"math"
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

func TestV216_SidebarV59ConstantsAndClamping(t *testing.T) {
	if DefaultSidebarWidth != 260 {
		t.Fatalf("DefaultSidebarWidth = %.1f, want 260", DefaultSidebarWidth)
	}
	if MinSidebarWidth != 200 {
		t.Fatalf("MinSidebarWidth = %.1f, want 200", MinSidebarWidth)
	}
	if MaxSidebarWidth != 360 {
		t.Fatalf("MaxSidebarWidth = %.1f, want 360", MaxSidebarWidth)
	}
	if CompactSidebarWidth != 92 {
		t.Fatalf("CompactSidebarWidth = %.1f, want 92", CompactSidebarWidth)
	}
	if SidebarCompactCollapseThreshold != 156 {
		t.Fatalf("SidebarCompactCollapseThreshold = %.1f, want 156", SidebarCompactCollapseThreshold)
	}
	if SidebarCompactExpandThreshold != 138 {
		t.Fatalf("SidebarCompactExpandThreshold = %.1f, want 138", SidebarCompactExpandThreshold)
	}

	cases := []struct {
		in   float32
		want float32
	}{
		{0, 260},
		{-50, 260},
		{float32(math.NaN()), 260},
		{float32(math.Inf(1)), 260},
		{150, 200},
		{199, 200},
		{200, 200},
		{260, 260},
		{360, 360},
		{420, 360},
	}
	for _, tc := range cases {
		if got := ClampSidebarWidth(tc.in); got != tc.want {
			t.Fatalf("ClampSidebarWidth(%v) = %.1f, want %.1f", tc.in, got, tc.want)
		}
	}
}

func TestV216_ScheduleMutationToolNameAndReceiptFiltering(t *testing.T) {
	for _, name := range []string{"schedule_create", "schedule_update", "schedule_delete", " schedule_create "} {
		if !IsScheduleMutationToolName(name) {
			t.Fatalf("IsScheduleMutationToolName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"schedule_list", "memory_create", "web_search", ""} {
		if IsScheduleMutationToolName(name) {
			t.Fatalf("IsScheduleMutationToolName(%q) = true, want false", name)
		}
	}

	// Legacy schedule write receipts are ignored; non-schedule write receipts remain visible.
	onlySchedReceipts := []protocol.ToolTraceDTO{
		{ToolName: "schedule_create", CapsuleMode: "receipt", Succeeded: true},
		{ToolName: "schedule_update", CapsuleMode: "receipt", Succeeded: true},
		{ToolName: "schedule_delete", CapsuleMode: "receipt", Succeeded: true},
	}
	if hasReceiptToolTraces(onlySchedReceipts) {
		t.Fatalf("schedule mutation receipt traces must NOT count as visible receipt blocks")
	}
	mixedReceipts := append(onlySchedReceipts, protocol.ToolTraceDTO{
		ToolName: "memory_create", CapsuleMode: "receipt", Succeeded: true,
	})
	if !hasReceiptToolTraces(mixedReceipts) {
		t.Fatalf("non-schedule write receipt trace MUST remain visible")
	}
}

func TestV216_SystemEventSkipsSidebarPreviewSeqAndUnread(t *testing.T) {
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v216_sysevt.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := NewMemorySecretStore()
	app := NewAppState(st, NewClient("http://127.0.0.1:1", "dev", sec, nil), sec)
	t.Cleanup(app.Shutdown)

	now := time.Now().UTC()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Status: protocol.UserStatusActive})
	app.SetBots([]protocol.BotDTO{
		{
			ID:                 "bot-open",
			UserID:             "u-1",
			Name:               "Fairy",
			IsDefault:          true,
			LastMessageSeq:     10,
			LastMessagePreview: "上一条正常对话内容",
			LastMessageAt:      &now,
			UnreadCount:        0,
		},
		{
			ID:                 "bot-bg",
			UserID:             "u-1",
			Name:               "研发",
			LastMessageSeq:     5,
			LastMessagePreview: "后台助手原预览",
			LastMessageAt:      &now,
			UnreadCount:        1,
		},
	})
	app.SetSelectedBotID("bot-open")

	// 1. system_event for open bot: appended to Messages, but NEVER mutates LastMessagePreview/LastMessageSeq/UnreadCount
	evtOpen := protocol.MessageCreatedEventData{
		BotID: "bot-open",
		Message: protocol.MessageDTO{
			ID:        "msg-se-1",
			BotID:     "bot-open",
			Seq:       11,
			Role:      protocol.MessageRoleSystemEvent,
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(time.Minute),
			SystemEvent: &protocol.SystemEventDTO{
				Type:   protocol.SystemEventScheduleChanged,
				Action: protocol.ScheduleEventCreated,
			},
		},
	}
	rawOpen, _ := json.Marshal(evtOpen)
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{Event: protocol.UserEventMessageCreated}, rawOpen)

	if msgs := app.Messages.Peek(); len(msgs) != 1 || msgs[0].ID != "msg-se-1" || msgs[0].Role != protocol.MessageRoleSystemEvent {
		t.Fatalf("expected system_event appended to open bot Messages, got %+v", msgs)
	}
	bOpen := app.BotByID("bot-open")
	if bOpen == nil || bOpen.LastMessagePreview != "上一条正常对话内容" || bOpen.LastMessageSeq != 10 || bOpen.UnreadCount != 0 {
		t.Fatalf("system_event must NOT pollute open bot sidebar preview/seq/unread: %+v", bOpen)
	}

	// 2. system_event for background bot: NEVER increments UnreadCount or overwrites LastMessagePreview/LastMessageSeq
	evtBg := protocol.MessageCreatedEventData{
		BotID: "bot-bg",
		Message: protocol.MessageDTO{
			ID:        "msg-se-2",
			BotID:     "bot-bg",
			Seq:       6,
			Role:      protocol.MessageRoleSystemEvent,
			Status:    protocol.MessageStatusCompleted,
			CreatedAt: now.Add(2 * time.Minute),
			SystemEvent: &protocol.SystemEventDTO{
				Type:   protocol.SystemEventScheduleChanged,
				Action: protocol.ScheduleEventDeleted,
			},
		},
	}
	rawBg, _ := json.Marshal(evtBg)
	app.handleRealtimeUserEvent(context.Background(), protocol.UserEventEnvelope{Event: protocol.UserEventMessageCreated}, rawBg)

	bBg := app.BotByID("bot-bg")
	if bBg == nil || bBg.LastMessagePreview != "后台助手原预览" || bBg.LastMessageSeq != 5 || bBg.UnreadCount != 1 {
		t.Fatalf("system_event must NOT pollute background bot sidebar preview/seq/unread: %+v", bBg)
	}
}

func TestV216_BotMCPServersCRUDQuotaCrossRefreshAndAccountIsolation(t *testing.T) {
	var mu sync.Mutex
	bot1ID := "bot-1"
	userServers := []protocol.MCPServerDTO{
		{ID: "umcp-1", Scope: protocol.MCPScopeUser, Name: "通用日历", EndpointURL: "https://user.example/mcp", IsEnabled: true, ToolCount: 2},
	}
	botServers := map[string][]protocol.MCPServerDTO{
		"bot-1": {},
	}
	nextID := 1
	policy := protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 5}

	totalCountLocked := func() int {
		n := len(userServers)
		for _, list := range botServers {
			n += len(list)
		}
		return n
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{
				PersonalMCPServers:    append([]protocol.MCPServerDTO(nil), userServers...),
				PersonalPolicy:        policy,
				TotalPersonalMCPCount: totalCountLocked(),
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/mcp-servers":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.BotMCPServersResponse{
				Servers:            append([]protocol.MCPServerDTO(nil), botServers["bot-1"]...),
				PersonalPolicy:     policy,
				TotalPersonalCount: totalCountLocked(),
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/mcp-servers":
			var req protocol.CreateMCPServerRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			item := protocol.MCPServerDTO{
				ID:          "bmcp-" + string(rune('0'+nextID)),
				Scope:       protocol.MCPScopeBot,
				BotID:       &bot1ID,
				Name:        req.Name,
				EndpointURL: req.EndpointURL,
				IsEnabled:   true,
				ToolCount:   3,
			}
			nextID++
			botServers["bot-1"] = append(botServers["bot-1"], item)
			_ = json.NewEncoder(w).Encode(protocol.OK(item))
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v1/bots/bot-1/mcp-servers/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/bots/bot-1/mcp-servers/")
			var req protocol.UpdateMCPServerRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			for i := range botServers["bot-1"] {
				if botServers["bot-1"][i].ID == id {
					if req.Name != nil {
						botServers["bot-1"][i].Name = *req.Name
					}
					if req.IsEnabled != nil {
						botServers["bot-1"][i].IsEnabled = *req.IsEnabled
					}
					_ = json.NewEncoder(w).Encode(protocol.OK(botServers["bot-1"][i]))
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/mcp-servers/test":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestMCPServerResponse{
				OK:        true,
				ToolCount: 4,
			}))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/test") && strings.HasPrefix(r.URL.Path, "/v1/bots/bot-1/mcp-servers/"):
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.TestMCPServerResponse{
				OK:        true,
				ToolCount: 3,
			}))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/bots/bot-1/mcp-servers/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/bots/bot-1/mcp-servers/")
			kept := botServers["bot-1"][:0]
			for _, it := range botServers["bot-1"] {
				if it.ID != id {
					kept = append(kept, it)
				}
			}
			botServers["bot-1"] = kept
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"deleted": true}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v216_bot_mcp.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v216", sec, srv.Client())
	app := NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)

	ctx := context.Background()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Status: protocol.UserStatusActive})
	app.SetBots([]protocol.BotDTO{{ID: "bot-1", UserID: "u-1", Name: "研发助手"}})

	// 1. Initial load: 1 user MCP, 0 bot MCP -> TotalPersonalCount = 1
	resp, err := app.LoadBotMCPServers(ctx, "bot-1")
	if err != nil || len(resp.Servers) != 0 || resp.TotalPersonalCount != 1 || !resp.PersonalPolicy.AllowPersonalMCP {
		t.Fatalf("initial LoadBotMCPServers: resp=%+v err=%v", resp, err)
	}

	// 2. Test config before create
	testCfg, err := app.TestBotMCPServerConfig(ctx, "bot-1", protocol.TestMCPServerRequest{
		EndpointURL: "https://bot.example/mcp",
	})
	if err != nil || !testCfg.OK || testCfg.ToolCount != 4 {
		t.Fatalf("TestBotMCPServerConfig: resp=%+v err=%v", testCfg, err)
	}

	// 3. Create bot-exclusive MCP -> refreshes both bot MCP list AND ConnectionsOverview unified quota (=2)
	created, err := app.CreateBotMCPServer(ctx, "bot-1", protocol.CreateMCPServerRequest{
		Name:        "研发知识库",
		EndpointURL: "https://bot.example/mcp",
	})
	if err != nil || created.ID == "" || created.Scope != protocol.MCPScopeBot {
		t.Fatalf("CreateBotMCPServer: created=%+v err=%v", created, err)
	}
	bs := app.BotState("bot-1")
	if len(bs.BotMCPServers.Peek()) != 1 || bs.BotMCPTotalPersonalCount.Peek() != 2 {
		t.Fatalf("expected 1 bot MCP and unified quota=2, got list=%+v total=%d", bs.BotMCPServers.Peek(), bs.BotMCPTotalPersonalCount.Peek())
	}
	if ov := app.ConnectionsOverview.Peek(); ov == nil || ov.TotalPersonalMCPCount != 2 {
		t.Fatalf("expected ConnectionsOverview.TotalPersonalMCPCount cross-refreshed to 2, got %+v", ov)
	}

	// 4. Test existing + Update toggle off
	testRes, err := app.TestBotMCPServer(ctx, "bot-1", created.ID)
	if err != nil || !testRes.OK || testRes.ToolCount != 3 {
		t.Fatalf("TestBotMCPServer: %+v err=%v", testRes, err)
	}
	disabled := false
	newName := "研发知识库 V2"
	upd, err := app.UpdateBotMCPServer(ctx, "bot-1", created.ID, protocol.UpdateMCPServerRequest{
		Name:      &newName,
		IsEnabled: &disabled,
	})
	if err != nil || upd.Name != newName || upd.IsEnabled {
		t.Fatalf("UpdateBotMCPServer: %+v err=%v", upd, err)
	}

	// 5. Offline read-only returns cached Bot MCP servers
	app.SetOfflineMode(true)
	offResp, err := app.LoadBotMCPServers(ctx, "bot-1")
	if err != nil || len(offResp.Servers) != 1 || offResp.Servers[0].Name != newName {
		t.Fatalf("offline LoadBotMCPServers: %+v err=%v", offResp, err)
	}
	app.SetOfflineMode(false)

	// 6. Delete bot-exclusive MCP -> unified quota returns to 1
	if err := app.DeleteBotMCPServer(ctx, "bot-1", created.ID); err != nil {
		t.Fatalf("DeleteBotMCPServer: %v", err)
	}
	if len(bs.BotMCPServers.Peek()) != 0 || bs.BotMCPTotalPersonalCount.Peek() != 1 {
		t.Fatalf("expected 0 bot MCP and unified quota=1 after delete, got list=%+v total=%d", bs.BotMCPServers.Peek(), bs.BotMCPTotalPersonalCount.Peek())
	}
	if ov := app.ConnectionsOverview.Peek(); ov == nil || ov.TotalPersonalMCPCount != 1 {
		t.Fatalf("expected ConnectionsOverview.TotalPersonalMCPCount back to 1, got %+v", ov)
	}

	// 7. Logout clears cachedBotMCPServers cleanly
	app.Logout(ctx, false)
	if _, ok := app.CachedBotMCPServers("bot-1"); ok {
		t.Fatalf("expected CachedBotMCPServers cleared on Logout")
	}
}

func TestV216_R1P13_LoadBotHistoryTrailingSystemEventPreservesActiveRunAndAttachesSSE(t *testing.T) {
	runID := "run-active-p13"
	botID := "bot-p13"
	now := time.Now().UTC()
	var sseAttached atomic.Int32
	sseDone := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/"+botID+"/messages":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMessagesResponse{
				Messages: []protocol.MessageDTO{
					{ID: "m-u1", BotID: botID, UserID: "u-1", Seq: 1, Role: protocol.MessageRoleUser, Content: "请帮我加一个喝水提醒", Status: protocol.MessageStatusCompleted, CreatedAt: now},
					{
						ID: "m-sys1", BotID: botID, UserID: "u-1", Seq: 2, Role: protocol.MessageRoleSystemEvent,
						Content: "已设置提醒：喝水", Status: protocol.MessageStatusCompleted, CreatedAt: now.Add(time.Second),
						SystemEvent: &protocol.SystemEventDTO{Type: protocol.SystemEventScheduleChanged, Action: protocol.ScheduleEventCreated, ScheduleID: "sc-1", Title: "喝水"},
					},
				},
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runs/"+runID+"/stream":
			sseAttached.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-sseDone:
			case <-r.Context().Done():
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ListMemoriesResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/"+botID+"/mcp-servers":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.BotMCPServersResponse{}))
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer func() {
		close(sseDone)
		srv.Close()
	}()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v216_p13.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-p13", sec, srv.Client())
	app := NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)

	app.SetCurrentUser(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Status: protocol.UserStatusActive})
	app.SetBots([]protocol.BotDTO{{ID: botID, UserID: "u-1", Name: "Fairy", ActiveRunID: &runID}})

	if err := app.LoadBotConversation(context.Background(), botID); err != nil {
		t.Fatalf("LoadBotConversation: %v", err)
	}
	botAfter := app.BotByID(botID)
	if botAfter == nil || botAfter.ActiveRunID == nil || *botAfter.ActiveRunID != runID {
		t.Fatalf("P1-3: ActiveRunID must be preserved when trailing message is system_event, got %+v", botAfter)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sseAttached.Load() == 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if sseAttached.Load() == 0 {
		t.Fatalf("P1-3: expected AttachRunStream to connect SSE for active run %s", runID)
	}
}

func TestV216_R1P16_LoadBotMCPServersLoadingToggleAndRemoveBotCacheCleanup(t *testing.T) {
	botID := "bot-p16"
	entered := make(chan struct{}, 2)
	release := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/"+botID+"/mcp-servers":
			entered <- struct{}{}
			<-release
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.BotMCPServersResponse{
				Servers: []protocol.MCPServerDTO{
					{ID: "bm-1", Scope: protocol.MCPScopeBot, BotID: &botID, Name: "专属连接", EndpointURL: "https://bot.example/mcp", IsEnabled: true},
				},
				PersonalPolicy:     protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 5},
				TotalPersonalCount: 1,
			}))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/bots/"+botID:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{"deleted": true}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v216_p16.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-p16", sec, srv.Client())
	app := NewAppState(st, client, sec)
	t.Cleanup(app.Shutdown)

	ctx := context.Background()
	app.SetCurrentUser(&protocol.UserDTO{ID: "u-1", Email: "u1@fairy.test", Status: protocol.UserStatusActive})
	app.SetBots([]protocol.BotDTO{
		{ID: "bot-default", UserID: "u-1", Name: "Fairy", IsDefault: true},
		{ID: botID, UserID: "u-1", Name: "自定义助手"},
	})
	bs := app.BotState(botID)
	if bs.BotMCPLoading.Peek() {
		t.Fatalf("expected initial BotMCPLoading=false")
	}

	// Launch two concurrent loads -> BotMCPLoading must become true while in flight and return false only after both complete.
	var wg sync.WaitGroup
	wg.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer wg.Done()
			_, _ = app.LoadBotMCPServers(ctx, botID)
		}()
	}
	<-entered
	<-entered
	if !bs.BotMCPLoading.Peek() {
		t.Fatalf("P1-6: expected BotMCPLoading=true while LoadBotMCPServers is in flight")
	}
	close(release)
	wg.Wait()
	if bs.BotMCPLoading.Peek() {
		t.Fatalf("P1-6: expected BotMCPLoading=false after LoadBotMCPServers completes")
	}
	if cached, ok := app.CachedBotMCPServers(botID); !ok || len(cached.Servers) != 1 {
		t.Fatalf("expected CachedBotMCPServers populated, got ok=%v cached=%+v", ok, cached)
	}

	// Deleting the bot must clear cachedBotMCPServers[botID].
	if err := app.DeleteBot(ctx, botID); err != nil {
		t.Fatalf("DeleteBot: %v", err)
	}
	if _, ok := app.CachedBotMCPServers(botID); ok {
		t.Fatalf("P1-6: expected removeBotLocal to delete cachedBotMCPServers[%s]", botID)
	}
}
