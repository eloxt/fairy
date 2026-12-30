package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func newConnOverviewRaceEnv(t *testing.T, srv *httptest.Server, name, uid string) (*LocalStore, *AppState) {
	t.Helper()
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), name+".db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	sec := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-"+name, sec, srv.Client())
	if err := client.SetTokens("tok-"+name, time.Now().Add(time.Hour), "ref-"+name); err != nil {
		t.Fatalf("SetTokens: %v", err)
	}
	app := NewAppState(st, client, sec)
	app.SetDispatch(func(fn func()) { fn() })
	app.setCachedUserID(uid)
	return st, app
}

func oauthOverviewPayload(appID string, toolCount int, truncated bool) protocol.ConnectionsOverviewResponse {
	return protocol.ConnectionsOverviewResponse{
		OAuthConnectors: []protocol.UserOAuthConnectorItemDTO{
			{
				AppID:          appID,
				Name:           "Corp Docs",
				Status:         protocol.OAuthStatusConnected,
				ToolCount:      toolCount,
				ToolsTruncated: truncated,
			},
		},
	}
}

// Stale earlier LoadConnectionsOverview returning AFTER a newer LoadConnectionsOverview has already applied
// MUST be discarded and NEVER overwrite memory cache, UI signal, or SQLite.
func TestConnectionsOverview_StaleOlderRequestDiscardedAfterNewerApplied(t *testing.T) {
	r1Started := make(chan struct{})
	releaseR1 := make(chan struct{})
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/connectors" {
			n := calls.Add(1)
			if n == 1 {
				close(r1Started)
				<-releaseR1
				_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 64, true)))
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 8, false)))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
	}))
	defer srv.Close()

	st, app := newConnOverviewRaceEnv(t, srv, "stale-older", "u-race-1")
	defer st.Close()
	defer app.Shutdown()

	r1Done := make(chan struct{})
	go func() {
		defer close(r1Done)
		_, _ = app.LoadConnectionsOverview(context.Background())
	}()
	<-r1Started

	// Newer R2 completes before R1
	ov2, err := app.LoadConnectionsOverview(context.Background())
	if err != nil {
		t.Fatalf("R2 LoadConnectionsOverview: %v", err)
	}
	if len(ov2.OAuthConnectors) != 1 || ov2.OAuthConnectors[0].ToolCount != 8 || ov2.OAuthConnectors[0].ToolsTruncated {
		t.Fatalf("unexpected R2 overview: %+v", ov2)
	}

	// Unblock stale R1 (64 truncated tools)
	close(releaseR1)
	<-r1Done

	mem := app.CachedConnectionsOverview()
	if mem == nil || len(mem.OAuthConnectors) != 1 || mem.OAuthConnectors[0].ToolCount != 8 || mem.OAuthConnectors[0].ToolsTruncated {
		t.Fatalf("stale R1 overwrote CachedConnectionsOverview: %+v", mem)
	}
	sig := app.ConnectionsOverview.Peek()
	if sig == nil || len(sig.OAuthConnectors) != 1 || sig.OAuthConnectors[0].ToolCount != 8 || sig.OAuthConnectors[0].ToolsTruncated {
		t.Fatalf("stale R1 overwrote ConnectionsOverview signal: %+v", sig)
	}
	dbOv, err := st.LoadConnectionsOverview("u-race-1")
	if err != nil || dbOv == nil || len(dbOv.OAuthConnectors) != 1 || dbOv.OAuthConnectors[0].ToolCount != 8 || dbOv.OAuthConnectors[0].ToolsTruncated {
		t.Fatalf("stale R1 overwrote SQLite overview: %+v err=%v", dbOv, err)
	}
}

// SyncOAuthConnection synchronous LoadConnectionsOverview racing with concurrent
// UserEventConnectionUpdated LoadConnectionsOverview MUST NEVER silently drop fresh results
// regardless of which request returns first.
func TestConnectionsOverview_SyncOAuthConnectionNotDroppedByConcurrentEventRefresh(t *testing.T) {
	t.Run("SyncFinishesBeforeConcurrentEvent", func(t *testing.T) {
		eventStarted := make(chan struct{})
		releaseEvent := make(chan struct{})
		var getCount atomic.Int32
		var appRef atomic.Pointer[AppState]
		eventDone := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/connectors/oauth/app-1/sync":
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SyncOAuthConnectorToolsResponse{
					OK:             true,
					ToolCount:      8,
					ToolsTruncated: false,
					Connector: protocol.UserOAuthConnectorItemDTO{
						AppID:          "app-1",
						Name:           "Corp Docs",
						Status:         protocol.OAuthStatusConnected,
						ToolCount:      8,
						ToolsTruncated: false,
					},
				}))
			case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
				call := getCount.Add(1)
				switch call {
				case 1:
					// Initial overview before sync: 64 truncated tools
					_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 64, true)))
				case 2:
					// SyncOAuthConnection's synchronous LoadConnectionsOverview (seq = N).
					// Simulate SSE UserEventConnectionUpdated concurrently kicking off LoadConnectionsOverview (seq = N+1)
					// while this request is still in flight!
					go func() {
						defer close(eventDone)
						_, _ = appRef.Load().LoadConnectionsOverview(context.Background())
					}()
					<-eventStarted
					_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 8, false)))
				default:
					// Concurrent SSE refresh (seq = N+1): stays in flight until AFTER SyncOAuthConnection returns.
					close(eventStarted)
					<-releaseEvent
					_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 9, false)))
				}
			default:
				_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
			}
		}))
		defer srv.Close()

		st, app := newConnOverviewRaceEnv(t, srv, "sync-before-event", "u-sync-a")
		defer st.Close()
		defer app.Shutdown()
		appRef.Store(app)

		// Seed initial 64-tool truncated state
		if _, err := app.LoadConnectionsOverview(context.Background()); err != nil {
			t.Fatalf("initial LoadConnectionsOverview: %v", err)
		}
		if ov := app.CachedConnectionsOverview(); ov == nil || ov.OAuthConnectors[0].ToolCount != 64 || !ov.OAuthConnectors[0].ToolsTruncated {
			t.Fatalf("expected seeded 64 truncated tools, got %+v", ov)
		}

		// Run SyncOAuthConnection while concurrent event refresh increments connOverviewReqSeq
		if _, err := app.SyncOAuthConnection(context.Background(), "app-1"); err != nil {
			t.Fatalf("SyncOAuthConnection: %v", err)
		}

		// Immediately upon SyncOAuthConnection return (before event refresh completes),
		// cache, UI signal, and SQLite MUST already show 8 non-truncated tools!
		mem := app.CachedConnectionsOverview()
		if mem == nil || len(mem.OAuthConnectors) != 1 || mem.OAuthConnectors[0].ToolCount != 8 || mem.OAuthConnectors[0].ToolsTruncated {
			t.Fatalf("SyncOAuthConnection dropped fresh result due to concurrent event seq bump! cached=%+v", mem)
		}
		sig := app.ConnectionsOverview.Peek()
		if sig == nil || len(sig.OAuthConnectors) != 1 || sig.OAuthConnectors[0].ToolCount != 8 || sig.OAuthConnectors[0].ToolsTruncated {
			t.Fatalf("SyncOAuthConnection dropped UI signal update! sig=%+v", sig)
		}
		dbOv, err := st.LoadConnectionsOverview("u-sync-a")
		if err != nil || dbOv == nil || len(dbOv.OAuthConnectors) != 1 || dbOv.OAuthConnectors[0].ToolCount != 8 {
			t.Fatalf("SyncOAuthConnection dropped SQLite update! db=%+v err=%v", dbOv, err)
		}

		// Now let the newer concurrent event refresh (9 tools) finish; it must advance smoothly.
		close(releaseEvent)
		<-eventDone

		memAfter := app.CachedConnectionsOverview()
		if memAfter == nil || memAfter.OAuthConnectors[0].ToolCount != 9 {
			t.Fatalf("expected newer event refresh to advance cache to 9 tools, got %+v", memAfter)
		}
		if sigAfter := app.ConnectionsOverview.Peek(); sigAfter == nil || sigAfter.OAuthConnectors[0].ToolCount != 9 {
			t.Fatalf("expected newer event refresh to advance signal to 9 tools, got %+v", sigAfter)
		}
	})

	t.Run("ConcurrentEventFinishesBeforeSync", func(t *testing.T) {
		eventDone := make(chan struct{})
		var getCount atomic.Int32
		var appRef atomic.Pointer[AppState]

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/connectors/oauth/app-1/sync":
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SyncOAuthConnectorToolsResponse{
					OK:        true,
					ToolCount: 8,
				}))
			case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
				call := getCount.Add(1)
				switch call {
				case 1:
					_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 64, true)))
				case 2:
					// SyncOAuthConnection's LoadConnectionsOverview (seq = N).
					// Trigger concurrent event refresh (seq = N+1) and wait for it to finish FIRST.
					go func() {
						defer close(eventDone)
						_, _ = appRef.Load().LoadConnectionsOverview(context.Background())
					}()
					<-eventDone
					// Return slightly older snapshot (10 tools) to confirm seq = N does NOT overwrite seq = N+1 (8 tools).
					_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 10, false)))
				default:
					// Newer event refresh (seq = N+1) finishes first with latest 8 tools.
					_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 8, false)))
				}
			default:
				_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
			}
		}))
		defer srv.Close()

		st, app := newConnOverviewRaceEnv(t, srv, "event-before-sync", "u-sync-b")
		defer st.Close()
		defer app.Shutdown()
		appRef.Store(app)

		if _, err := app.LoadConnectionsOverview(context.Background()); err != nil {
			t.Fatalf("initial LoadConnectionsOverview: %v", err)
		}
		if _, err := app.SyncOAuthConnection(context.Background(), "app-1"); err != nil {
			t.Fatalf("SyncOAuthConnection: %v", err)
		}

		// Sync returned after event already committed 8 tools: cache/signal/SQLite must hold 8 tools (not 64, not downgraded to 10).
		if mem := app.CachedConnectionsOverview(); mem == nil || mem.OAuthConnectors[0].ToolCount != 8 || mem.OAuthConnectors[0].ToolsTruncated {
			t.Fatalf("expected newer event snapshot (8 tools) preserved in cache, got %+v", mem)
		}
		if sig := app.ConnectionsOverview.Peek(); sig == nil || sig.OAuthConnectors[0].ToolCount != 8 {
			t.Fatalf("expected newer event snapshot (8 tools) preserved in signal, got %+v", sig)
		}
		if dbOv, err := st.LoadConnectionsOverview("u-sync-b"); err != nil || dbOv == nil || dbOv.OAuthConnectors[0].ToolCount != 8 {
			t.Fatalf("expected newer event snapshot (8 tools) preserved in SQLite, got %+v err=%v", dbOv, err)
		}
	})
}

// Failure of a newer LoadConnectionsOverview MUST NOT advance connOverviewAppliedSeq (so an earlier
// valid post-mutation or concurrent successful response can still apply), while a mutation barrier
// MUST still block pre-mutation stale responses even when the post-mutation reload fails.
func TestConnectionsOverview_NewerRequestFailureDoesNotBlockEarlierSuccess(t *testing.T) {
	t.Run("ConcurrentNewerFailsEarlierSucceeds", func(t *testing.T) {
		r1Started := make(chan struct{})
		releaseR1 := make(chan struct{})
		var calls atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet && r.URL.Path == "/v1/connectors" {
				n := calls.Add(1)
				if n == 1 {
					close(r1Started)
					<-releaseR1
					_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 8, false)))
					return
				}
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "INTERNAL", "message": "boom"}})
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}))
		defer srv.Close()

		st, app := newConnOverviewRaceEnv(t, srv, "newer-fails", "u-fail-a")
		defer st.Close()
		defer app.Shutdown()

		var r1Err error
		r1Done := make(chan struct{})
		go func() {
			defer close(r1Done)
			_, r1Err = app.LoadConnectionsOverview(context.Background())
		}()
		<-r1Started

		// Newer R2 fails with 500
		if _, err := app.LoadConnectionsOverview(context.Background()); err == nil {
			t.Fatalf("expected R2 to return error on HTTP 500")
		}

		// Now unblock R1: it MUST still apply because failed R2 did NOT advance appliedSeq!
		close(releaseR1)
		<-r1Done
		if r1Err != nil {
			t.Fatalf("R1 unexpected error: %v", r1Err)
		}

		if mem := app.CachedConnectionsOverview(); mem == nil || len(mem.OAuthConnectors) != 1 || mem.OAuthConnectors[0].ToolCount != 8 {
			t.Fatalf("failed R2 blocked earlier successful R1 from applying to cache: %+v", mem)
		}
		if sig := app.ConnectionsOverview.Peek(); sig == nil || len(sig.OAuthConnectors) != 1 || sig.OAuthConnectors[0].ToolCount != 8 {
			t.Fatalf("failed R2 blocked earlier successful R1 from applying to signal: %+v", sig)
		}
		if dbOv, err := st.LoadConnectionsOverview("u-fail-a"); err != nil || dbOv == nil || dbOv.OAuthConnectors[0].ToolCount != 8 {
			t.Fatalf("failed R2 blocked earlier successful R1 from saving to SQLite: %+v err=%v", dbOv, err)
		}
	})

	t.Run("PostMutationReloadFailsStillBlocksPreMutationStale", func(t *testing.T) {
		r1Started := make(chan struct{})
		releaseR1 := make(chan struct{})
		var getCalls atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
				switch getCalls.Add(1) {
				case 1:
					// Slow pre-delete R1 with 2 servers
					close(r1Started)
					<-releaseR1
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{
						PersonalMCPServers: []protocol.MCPServerDTO{
							{ID: "mcp-1", Name: "DeletedServer"},
							{ID: "mcp-2", Name: "KeptServer"},
						},
						TotalPersonalMCPCount: 2,
					}))
				case 2:
					// Post-delete R2 fails transiently
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "INTERNAL", "message": "temporary failure"}})
				default:
					// Retry R3 succeeds with 1 server
					_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{
						PersonalMCPServers: []protocol.MCPServerDTO{
							{ID: "mcp-2", Name: "KeptServer"},
						},
						TotalPersonalMCPCount: 1,
					}))
				}
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/connections/mcp-servers/mcp-1":
				_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
			default:
				_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
			}
		}))
		defer srv.Close()

		st, app := newConnOverviewRaceEnv(t, srv, "post-mut-fail", "u-fail-b")
		defer st.Close()
		defer app.Shutdown()

		r1Done := make(chan struct{})
		go func() {
			defer close(r1Done)
			_, _ = app.LoadConnectionsOverview(context.Background())
		}()
		<-r1Started

		// Delete succeeds on server (bumps watermark), post-delete R2 fails with 500
		if err := app.DeleteUserMCPServer(context.Background(), "mcp-1"); err != nil {
			t.Fatalf("DeleteUserMCPServer: %v", err)
		}

		// Unblock stale pre-delete R1 -> MUST be rejected by mutation barrier!
		close(releaseR1)
		<-r1Done
		if mem := app.CachedConnectionsOverview(); mem != nil {
			t.Fatalf("stale pre-delete R1 resurrected deleted server after R2 failed! got %+v", mem)
		}
		if sig := app.ConnectionsOverview.Peek(); sig != nil {
			t.Fatalf("stale pre-delete R1 polluted ConnectionsOverview signal! got %+v", sig)
		}

		// Retry R3 succeeds and cleanly populates post-delete state
		if _, err := app.LoadConnectionsOverview(context.Background()); err != nil {
			t.Fatalf("retry R3 LoadConnectionsOverview: %v", err)
		}
		if mem := app.CachedConnectionsOverview(); mem == nil || len(mem.PersonalMCPServers) != 1 || mem.PersonalMCPServers[0].ID != "mcp-2" {
			t.Fatalf("expected retry R3 to apply 1 server mcp-2, got %+v", mem)
		}
	})

	t.Run("EarlierSuccessPreservedWhenNewerFails", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet && r.URL.Path == "/v1/connectors" {
				if calls.Add(1) == 1 {
					_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-1", 8, false)))
					return
				}
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "BAD_GATEWAY", "message": "upstream down"}})
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}))
		defer srv.Close()

		st, app := newConnOverviewRaceEnv(t, srv, "preserve-on-fail", "u-fail-c")
		defer st.Close()
		defer app.Shutdown()

		if _, err := app.LoadConnectionsOverview(context.Background()); err != nil {
			t.Fatalf("R1: %v", err)
		}
		if _, err := app.LoadConnectionsOverview(context.Background()); err == nil {
			t.Fatalf("expected R2 error on 502")
		}
		if mem := app.CachedConnectionsOverview(); mem == nil || mem.OAuthConnectors[0].ToolCount != 8 {
			t.Fatalf("failed R2 must preserve previous valid cache, got %+v", mem)
		}
	})
}

// Cross-account switch or Logout changing authGen MUST strictly discard any in-flight
// LoadConnectionsOverview response from the old session across memory, UI signal, and SQLite.
func TestConnectionsOverview_CrossAccountAuthGenChangeStrictlyDiscardsStaleResponse(t *testing.T) {
	rAStarted := make(chan struct{})
	releaseRA := make(chan struct{})
	var mu sync.Mutex
	activeUser := "u-a"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout":
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
			mu.Lock()
			who := activeUser
			mu.Unlock()
			if who == "u-a" {
				close(rAStarted)
				<-releaseRA
				_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-secret-a", 42, false)))
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(oauthOverviewPayload("app-clean-b", 3, false)))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, app := newConnOverviewRaceEnv(t, srv, "cross-account", "u-a")
	defer st.Close()
	defer app.Shutdown()

	// Start slow Account A overview load (using a non-session-canceled transport check by simulating
	// authGen + user switch right after HTTP response is about to return)
	rADone := make(chan struct{})
	go func() {
		defer close(rADone)
		_, _ = app.LoadConnectionsOverview(context.Background())
	}()
	<-rAStarted

	// Switch session to Account B (bump authGen + clear connections cache + switch userID)
	mu.Lock()
	activeUser = "u-b"
	mu.Unlock()
	app.Logout(context.Background(), false)
	app.setCachedUserID("u-b")
	if err := app.Client.SetTokens("tok-b", time.Now().Add(time.Hour), "ref-b"); err != nil {
		t.Fatalf("SetTokens B: %v", err)
	}
	if _, err := app.LoadConnectionsOverview(context.Background()); err != nil {
		t.Fatalf("Account B LoadConnectionsOverview: %v", err)
	}

	// Unblock Account A's stale HTTP response
	close(releaseRA)
	<-rADone

	mem := app.CachedConnectionsOverview()
	if mem == nil || len(mem.OAuthConnectors) != 1 || mem.OAuthConnectors[0].AppID != "app-clean-b" {
		t.Fatalf("Account A stale response leaked into Account B cache: %+v", mem)
	}
	sig := app.ConnectionsOverview.Peek()
	if sig == nil || len(sig.OAuthConnectors) != 1 || sig.OAuthConnectors[0].AppID != "app-clean-b" {
		t.Fatalf("Account A stale response leaked into Account B signal: %+v", sig)
	}
	if dbA, _ := st.LoadConnectionsOverview("u-a"); dbA != nil {
		t.Fatalf("Account A stale response leaked into u-a SQLite after Logout: %+v", dbA)
	}
	dbB, err := st.LoadConnectionsOverview("u-b")
	if err != nil || dbB == nil || len(dbB.OAuthConnectors) != 1 || dbB.OAuthConnectors[0].AppID != "app-clean-b" {
		t.Fatalf("Account B SQLite overview corrupted: %+v err=%v", dbB, err)
	}

	// Also directly verify post-HTTP commit guard when authGen bumped (even if seq > appliedSeq & same connCacheGen)
	staleAuthGen := app.currentAuthGen()
	uidNow, genNow := app.currentConnGen()
	app.mu.Lock()
	app.connOverviewReqSeq++
	futureSeq := app.connOverviewReqSeq
	app.mu.Unlock()
	app.bumpAuthGen()
	if applied := app.commitConnectionsOverview(staleAuthGen, uidNow, genNow, futureSeq, oauthOverviewPayload("app-leaked-stale-authgen", 99, false), true); applied {
		t.Fatalf("commitConnectionsOverview must reject stale authGen even with higher reqSeq")
	}
	if memAfter := app.CachedConnectionsOverview(); memAfter == nil || memAfter.OAuthConnectors[0].AppID != "app-clean-b" {
		t.Fatalf("stale authGen commit polluted cache: %+v", memAfter)
	}
}

// Companion check for LoadBotMCPServers: synchronous CreateBotMCPServer refresh must not be
// silently dropped by a concurrent event refresh, and stale pre-mutation responses are discarded.
func TestConnectionsOverview_BotMCPServersConcurrentEventAndStaleOrder(t *testing.T) {
	staleStarted := make(chan struct{})
	releaseStale := make(chan struct{})
	eventStarted := make(chan struct{})
	releaseEvent := make(chan struct{})
	var listCalls atomic.Int32
	var appRef atomic.Pointer[AppState]
	eventDone := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bots/bot-1/mcp-servers":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.MCPServerDTO{ID: "srv-new", Name: "NewMCP"}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bots/bot-1/mcp-servers":
			switch listCalls.Add(1) {
			case 1:
				// Stale pre-create request
				close(staleStarted)
				<-releaseStale
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.BotMCPServersResponse{
					Servers: []protocol.MCPServerDTO{{ID: "srv-old", Name: "OldMCP"}},
				}))
			case 2:
				// CreateBotMCPServer's synchronous LoadBotMCPServers (seq = N)
				// Concurrently trigger an SSE-like LoadBotMCPServers (seq = N+1)
				go func() {
					defer close(eventDone)
					_, _ = appRef.Load().LoadBotMCPServers(context.Background(), "bot-1")
				}()
				<-eventStarted
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.BotMCPServersResponse{
					Servers: []protocol.MCPServerDTO{
						{ID: "srv-old", Name: "OldMCP"},
						{ID: "srv-new", Name: "NewMCP"},
					},
				}))
			default:
				// Concurrent event LoadBotMCPServers (seq = N+1) finishes later
				close(eventStarted)
				<-releaseEvent
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.BotMCPServersResponse{
					Servers: []protocol.MCPServerDTO{
						{ID: "srv-old", Name: "OldMCP"},
						{ID: "srv-new", Name: "NewMCP"},
					},
				}))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, app := newConnOverviewRaceEnv(t, srv, "bot-mcp-race", "u-bot-mcp")
	defer st.Close()
	defer app.Shutdown()
	appRef.Store(app)

	staleDone := make(chan struct{})
	go func() {
		defer close(staleDone)
		_, _ = app.LoadBotMCPServers(context.Background(), "bot-1")
	}()
	<-staleStarted

	if _, err := app.CreateBotMCPServer(context.Background(), "bot-1", protocol.CreateMCPServerRequest{Name: "NewMCP"}); err != nil {
		t.Fatalf("CreateBotMCPServer: %v", err)
	}

	// Immediately after CreateBotMCPServer returns (while concurrent event refresh is still in flight),
	// cached BotMCPServers must already contain both srv-old and srv-new!
	cached, ok := app.CachedBotMCPServers("bot-1")
	if !ok || len(cached.Servers) != 2 {
		t.Fatalf("CreateBotMCPServer dropped fresh BotMCPServers due to concurrent refresh: ok=%v got=%+v", ok, cached)
	}

	// Unblock stale pre-create request and verify it does NOT overwrite newer state
	close(releaseStale)
	<-staleDone
	cachedAfterStale, ok := app.CachedBotMCPServers("bot-1")
	if !ok || len(cachedAfterStale.Servers) != 2 {
		t.Fatalf("stale pre-create LoadBotMCPServers overwrote cache: ok=%v got=%+v", ok, cachedAfterStale)
	}

	// Unblock concurrent event refresh cleanly
	close(releaseEvent)
	<-eventDone
}
