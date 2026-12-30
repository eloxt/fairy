package model

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func makeR2TestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 0x33, G: 0x66, B: 0xCC, A: 0xFF})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

// P0-1: Logout, HandleAccountRevoked, and Cross-Account Switch (A -> B) must wipe both
// SQLite cached_connector_icons AND in-memory connector icon cache (plus AdminUsers on switch).
func TestV220R2_P0_1_ConnectorIconCacheClearedOnLogoutRevokeAndAccountSwitch(t *testing.T) {
	iconBytes := makeR2TestPNG(t, 8, 8)
	iconURL := "/v1/connectors/oauth-apps/app-secret/icon?v=1"

	var loginUser atomic.Value
	loginUser.Store(protocol.UserDTO{ID: "u-a", Email: "a@fairy.test", Nickname: "UserA", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout":
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/login":
			u := loginUser.Load().(protocol.UserDTO)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.AuthTokenResponse{
				AccessToken:      "tok-" + u.ID,
				AccessExpiresAt:  time.Now().Add(time.Hour),
				RefreshToken:     "ref-" + u.ID,
				RefreshExpiresAt: time.Now().Add(24 * time.Hour),
				User:             u,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			u := loginUser.Load().(protocol.UserDTO)
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.SyncBootstrapResponse{
				User: u,
			}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	newEnv := func(name string) (*LocalStore, *AppState) {
		st, err := OpenLocalStore(filepath.Join(t.TempDir(), name+".db"))
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		sec := NewMemorySecretStore()
		client := NewClient(srv.URL, "dev-"+name, sec, srv.Client())
		_ = client.SetTokens("tok-a", time.Now().Add(time.Hour), "ref-a")
		app := NewAppState(st, client, sec)
		app.SetDispatch(func(fn func()) { fn() })
		return st, app
	}

	seedIcon := func(st *LocalStore, app *AppState) {
		if err := st.SaveConnectorIcon("app-secret", iconURL, `"etag-a"`, iconBytes); err != nil {
			t.Fatalf("SaveConnectorIcon: %v", err)
		}
		if got, ok := app.CachedConnectorIconBytes("app-secret", iconURL); !ok || !bytes.Equal(got, iconBytes) {
			t.Fatalf("expected seeded icon cached in memory & SQLite, ok=%v", ok)
		}
	}

	assertIconCleared := func(t *testing.T, label string, st *LocalStore, app *AppState) {
		t.Helper()
		if _, ok := app.CachedConnectorIconBytes("app-secret", iconURL); ok {
			t.Fatalf("%s: expected in-memory connector icon cache cleared", label)
		}
		u, etag, data, err := st.LoadConnectorIcon("app-secret")
		if err != nil {
			t.Fatalf("%s: LoadConnectorIcon err=%v", label, err)
		}
		if u != "" || etag != "" || len(data) != 0 {
			t.Fatalf("%s: expected SQLite cached_connector_icons cleared, got url=%q etag=%q len=%d", label, u, etag, len(data))
		}
	}

	// 1. Logout
	t.Run("Logout", func(t *testing.T) {
		st, app := newEnv("logout")
		defer st.Close()
		defer app.Shutdown()
		app.setCachedUserID("u-a")
		seedIcon(st, app)

		app.Logout(context.Background(), false)
		assertIconCleared(t, "Logout", st, app)
	})

	// 2. Account Revoked
	t.Run("HandleAccountRevoked", func(t *testing.T) {
		st, app := newEnv("revoked")
		defer st.Close()
		defer app.Shutdown()
		app.setCachedUserID("u-a")
		seedIcon(st, app)

		app.HandleAccountRevoked(protocol.ErrAccountDisabled, "disabled")
		assertIconCleared(t, "HandleAccountRevoked", st, app)
	})

	// 3. Cross-Account Switch (A -> B) without UI mounted (also verifies P2-1 AdminUsers cleared)
	t.Run("CrossAccountSwitch", func(t *testing.T) {
		st, app := newEnv("switch")
		defer st.Close()
		defer app.Shutdown()

		loginUser.Store(protocol.UserDTO{ID: "u-a", Email: "a@fairy.test", Nickname: "UserA", Role: protocol.RoleOwner, Status: protocol.UserStatusActive})
		if err := app.Login(context.Background(), "a@fairy.test", "secret"); err != nil {
			t.Fatalf("Login A: %v", err)
		}
		app.AdminUsers.Set([]protocol.UserDTO{{ID: "u-admin-leaked", Email: "leaked@fairy.test"}})
		seedIcon(st, app)

		loginUser.Store(protocol.UserDTO{ID: "u-b", Email: "b@fairy.test", Nickname: "UserB", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
		if err := app.Login(context.Background(), "b@fairy.test", "secret"); err != nil {
			t.Fatalf("Login B: %v", err)
		}
		assertIconCleared(t, "CrossAccountSwitch", st, app)
		if len(app.AdminUsers.Peek()) != 0 {
			t.Fatalf("CrossAccountSwitch: expected AdminUsers cleared, got %v", app.AdminUsers.Peek())
		}
	})
}

// P1-1: FetchConnectorIcon strictly enforces same-origin & /v1/connectors/oauth-apps/ allowlist
// and NEVER sends Authorization: Bearer to external hosts or traversed paths.
func TestV220R2_P1_1_FetchConnectorIconStrictSameOriginAllowlist(t *testing.T) {
	iconBytes := makeR2TestPNG(t, 6, 6)

	var evilHits atomic.Int32
	var leakedAuth atomic.Value
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		if h := r.Header.Get("Authorization"); h != "" {
			leakedAuth.Store(h)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer evilSrv.Close()

	var legitHits atomic.Int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/connectors/oauth-apps/app-1/icon" {
			legitHits.Add(1)
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("ETag", `"ok-etag"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(iconBytes)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer apiSrv.Close()

	sec := NewMemorySecretStore()
	client := NewClient(apiSrv.URL, "dev-p1-1", sec, apiSrv.Client())
	_ = client.SetTokens("super-secret-bearer-token", time.Now().Add(time.Hour), "ref-p1-1")

	badURLs := []string{
		evilSrv.URL + "/v1/connectors/oauth-apps/app-1/icon",
		"https://evil.example/v1/connectors/oauth-apps/app-1/icon",
		"//" + stringsTrimScheme(evilSrv.URL) + "/v1/connectors/oauth-apps/app-1/icon",
		"//evil.example/v1/connectors/oauth-apps/app-1/icon",
		"/v1/connectors/oauth-apps/../../v1/admin/secret",
		"/v1/connectors/oauth-apps/%2e%2e/secret",
		"/v1/admin/oauth-apps/app-1/icon",
		"javascript:alert(1)",
		apiSrv.URL + "/v1/connectors/oauth-apps/app-1/icon\r\nX-Injected: 1",
		"http://user:pass@" + stringsTrimScheme(apiSrv.URL) + "/v1/connectors/oauth-apps/app-1/icon",
	}
	for _, bad := range badURLs {
		if _, _, _, _, err := client.FetchConnectorIcon(context.Background(), "app-1", bad, ""); err == nil {
			t.Fatalf("expected FetchConnectorIcon to reject disallowed URL %q", bad)
		}
	}
	if evilHits.Load() != 0 {
		t.Fatalf("external server must receive 0 requests, got %d (leaked auth=%v)", evilHits.Load(), leakedAuth.Load())
	}

	// Same-origin relative and absolute URLs under /v1/connectors/oauth-apps/ succeed.
	got, _, etag, _, err := client.FetchConnectorIcon(context.Background(), "app-1", "/v1/connectors/oauth-apps/app-1/icon?v=1", "")
	if err != nil || !bytes.Equal(got, iconBytes) || etag != `"ok-etag"` {
		t.Fatalf("expected relative same-origin fetch success, err=%v len=%d etag=%q", err, len(got), etag)
	}
	got2, _, _, _, err := client.FetchConnectorIcon(context.Background(), "app-1", apiSrv.URL+"/v1/connectors/oauth-apps/app-1/icon?v=2", "")
	if err != nil || !bytes.Equal(got2, iconBytes) {
		t.Fatalf("expected absolute same-origin fetch success, err=%v len=%d", err, len(got2))
	}
	if legitHits.Load() != 2 {
		t.Fatalf("expected 2 legitimate hits, got %d", legitHits.Load())
	}
}

func stringsTrimScheme(raw string) string {
	for _, p := range []string{"https://", "http://"} {
		if len(raw) > len(p) && raw[:len(p)] == p {
			return raw[len(p):]
		}
	}
	return raw
}

// P1-2: EnsureConnectorIconLoaded preserves ETag on headerless 304, guards 404 deletion behind
// authGen/cacheGen so stale sessions never wipe new caches, and isolates inFlight by (appID, iconURL).
func TestV220R2_P1_2_EnsureConnectorIconLoaded304ETagStale404AndConcurrentVersions(t *testing.T) {
	pngV1 := makeR2TestPNG(t, 4, 4)
	pngV2 := makeR2TestPNG(t, 8, 8)

	// 1. 304 response without ETag header must preserve persisted ETag
	t.Run("304WithoutETagPreservesPersistedETag", func(t *testing.T) {
		var sawIfNoneMatch atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sawIfNoneMatch.Store(r.Header.Get("If-None-Match"))
			// Intentionally omit ETag header on 304 Not Modified
			w.WriteHeader(http.StatusNotModified)
		}))
		defer srv.Close()

		st, err := OpenLocalStore(filepath.Join(t.TempDir(), "304.db"))
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		defer st.Close()
		sec := NewMemorySecretStore()
		client := NewClient(srv.URL, "dev-304", sec, srv.Client())
		_ = client.SetTokens("tok-304", time.Now().Add(time.Hour), "ref-304")
		app := NewAppState(st, client, sec)
		defer app.Shutdown()
		app.SetDispatch(func(fn func()) { fn() })

		urlOld := "/v1/connectors/oauth-apps/app-1/icon?v=1"
		urlNew := "/v1/connectors/oauth-apps/app-1/icon?v=2"
		if err := st.SaveConnectorIcon("app-1", urlOld, `"etag-keep"`, pngV1); err != nil {
			t.Fatalf("SaveConnectorIcon: %v", err)
		}

		app.EnsureConnectorIconLoaded("app-1", urlNew)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, ok := app.CachedConnectorIconBytes("app-1", urlNew); ok {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if got, _ := sawIfNoneMatch.Load().(string); got != `"etag-keep"` {
			t.Fatalf("expected If-None-Match=%q, got %q", `"etag-keep"`, got)
		}
		savedURL, savedETag, savedData, err := st.LoadConnectorIcon("app-1")
		if err != nil {
			t.Fatalf("LoadConnectorIcon: %v", err)
		}
		if savedURL != urlNew || savedETag != `"etag-keep"` || !bytes.Equal(savedData, pngV1) {
			t.Fatalf("expected 304 to preserve ETag %q with url %q, got url=%q etag=%q len=%d",
				`"etag-keep"`, urlNew, savedURL, savedETag, len(savedData))
		}
	})

	// 2. Stale 404 from old session must NOT delete new session's icon cache
	t.Run("Stale404DoesNotWipeNewSessionCache", func(t *testing.T) {
		v1Started := make(chan struct{})
		releaseV1 := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("v") == "old" {
				close(v1Started)
				<-releaseV1
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "NOT_FOUND", "message": "gone"}})
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(pngV2)
		}))
		defer srv.Close()

		st, err := OpenLocalStore(filepath.Join(t.TempDir(), "404.db"))
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		defer st.Close()
		sec := NewMemorySecretStore()
		client := NewClient(srv.URL, "dev-404", sec, srv.Client())
		_ = client.SetTokens("tok-404", time.Now().Add(time.Hour), "ref-404")
		app := NewAppState(st, client, sec)
		defer app.Shutdown()
		app.SetDispatch(func(fn func()) { fn() })

		app.EnsureConnectorIconLoaded("app-1", "/v1/connectors/oauth-apps/app-1/icon?v=old")
		<-v1Started

		// Simulate session transition + new session caching app-1 icon
		app.bumpAuthGen()
		app.ClearConnectorIconCache()
		newURL := "/v1/connectors/oauth-apps/app-1/icon?v=new"
		if err := st.SaveConnectorIcon("app-1", newURL, `"etag-new"`, pngV2); err != nil {
			t.Fatalf("SaveConnectorIcon new: %v", err)
		}
		if _, ok := app.CachedConnectorIconBytes("app-1", newURL); !ok {
			t.Fatalf("expected new session icon hydrated")
		}

		// Now let the old session's 404 finish
		close(releaseV1)
		time.Sleep(120 * time.Millisecond)

		got, ok := app.CachedConnectorIconBytes("app-1", newURL)
		if !ok || !bytes.Equal(got, pngV2) {
			t.Fatalf("stale 404 wiped new session in-memory cache! ok=%v", ok)
		}
		u, _, data, err := st.LoadConnectorIcon("app-1")
		if err != nil || u != newURL || !bytes.Equal(data, pngV2) {
			t.Fatalf("stale 404 wiped new session SQLite cache! u=%q len=%d err=%v", u, len(data), err)
		}
	})

	// 3. Concurrent v1 and v2 fetches for the same appID must not swallow each other
	t.Run("ConcurrentV1AndV2NotSwallowed", func(t *testing.T) {
		v1Started := make(chan struct{})
		releaseV1 := make(chan struct{})
		var v2Hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("v") {
			case "1":
				close(v1Started)
				<-releaseV1
				w.Header().Set("Content-Type", "image/png")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(pngV1)
			case "2":
				v2Hits.Add(1)
				w.Header().Set("Content-Type", "image/png")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(pngV2)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		st, err := OpenLocalStore(filepath.Join(t.TempDir(), "conc.db"))
		if err != nil {
			t.Fatalf("OpenLocalStore: %v", err)
		}
		defer st.Close()
		sec := NewMemorySecretStore()
		client := NewClient(srv.URL, "dev-conc", sec, srv.Client())
		_ = client.SetTokens("tok-conc", time.Now().Add(time.Hour), "ref-conc")
		app := NewAppState(st, client, sec)
		defer app.Shutdown()
		app.SetDispatch(func(fn func()) { fn() })

		url1 := "/v1/connectors/oauth-apps/app-1/icon?v=1"
		url2 := "/v1/connectors/oauth-apps/app-1/icon?v=2"
		app.EnsureConnectorIconLoaded("app-1", url1)
		<-v1Started

		// While v1 is still in flight, request v2 for the SAME appID
		app.EnsureConnectorIconLoaded("app-1", url2)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if got, ok := app.CachedConnectorIconBytes("app-1", url2); ok && bytes.Equal(got, pngV2) {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		close(releaseV1)
		if v2Hits.Load() != 1 {
			t.Fatalf("expected v2 fetch to execute while v1 in flight, got %d hits", v2Hits.Load())
		}
	})
}

// P1-5: DisableAllActions revokes legacy partial permissions directly to all-false + ActionsUnifiedV220=true
// without ever passing through AllowShellExec=true.
func TestV220R2_P1_5_DisableAllActionsNeverEscalatesShellExec(t *testing.T) {
	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p1_5.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := NewMemorySecretStore()
	client := NewClient("http://127.0.0.1:1", "dev-p1-5", sec, http.DefaultClient)
	app := NewAppState(st, client, sec)
	defer app.Shutdown()
	app.SetDispatch(func(fn func()) { fn() })
	app.setCachedUserID("u-legacy")

	legacy := DefaultLocalToolsConfig()
	legacy.AllowOpenResource = true
	legacy.AllowFileWrite = true
	legacy.AllowShellExec = false
	legacy.ActionsUnifiedV220 = false
	if err := st.SaveLocalToolsConfig("u-legacy", legacy); err != nil {
		t.Fatalf("SaveLocalToolsConfig: %v", err)
	}
	app.LoadLocalToolsForUser("u-legacy")
	cur := app.LocalTools.Peek()
	if !cur.HasLegacyPartialActions() || cur.ActionsUnifiedEnabled() || cur.AllowShellExec {
		t.Fatalf("expected legacy partial state without escalation, got %+v", cur)
	}

	if err := app.DisableAllActions(); err != nil {
		t.Fatalf("DisableAllActions: %v", err)
	}
	after := app.LocalTools.Peek()
	if after.AllowOpenResource || after.AllowFileWrite || after.AllowShellExec || !after.ActionsUnifiedV220 || after.HasLegacyPartialActions() {
		t.Fatalf("expected all actions disabled & unified, got %+v", after)
	}
	persisted, err := st.LoadLocalToolsConfig("u-legacy")
	if err != nil {
		t.Fatalf("LoadLocalToolsConfig: %v", err)
	}
	if persisted.AllowOpenResource || persisted.AllowFileWrite || persisted.AllowShellExec || !persisted.ActionsUnifiedV220 {
		t.Fatalf("expected persisted all-disabled unified config, got %+v", persisted)
	}
}

// P1-6: LoadConnectionsOverview monotonic reqSeq ensures a slow pre-delete R1 returning after R2
// NEVER overwrites ConnectionsOverview or SQLite cache with stale data.
func TestV220R2_P1_6_LoadConnectionsOverviewMonotonicSeqPreventsStaleOverwrite(t *testing.T) {
	r1Started := make(chan struct{})
	releaseR1 := make(chan struct{})
	var mu sync.Mutex
	getCount := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connectors":
			mu.Lock()
			getCount++
			call := getCount
			mu.Unlock()
			if call == 1 {
				close(r1Started)
				<-releaseR1
				_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{
					PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
					PersonalMCPServers: []protocol.MCPServerDTO{
						{ID: "mcp-1", Name: "DeletedServer", IsEnabled: true},
						{ID: "mcp-2", Name: "KeptServer", IsEnabled: true},
					},
					TotalPersonalMCPCount: 2,
				}))
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.OK(protocol.ConnectionsOverviewResponse{
				PersonalPolicy: protocol.PersonalMCPPolicyDTO{AllowPersonalMCP: true, MaxPerUser: 10},
				PersonalMCPServers: []protocol.MCPServerDTO{
					{ID: "mcp-2", Name: "KeptServer", IsEnabled: true},
				},
				TotalPersonalMCPCount: 1,
			}))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/connections/mcp-servers/mcp-1":
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		default:
			_ = json.NewEncoder(w).Encode(protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "p1_6.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	sec := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-p1-6", sec, srv.Client())
	_ = client.SetTokens("tok-p1-6", time.Now().Add(time.Hour), "ref-p1-6")
	app := NewAppState(st, client, sec)
	defer app.Shutdown()
	app.SetDispatch(func(fn func()) { fn() })
	app.setCachedUserID("u-seq")

	// Start slow R1
	r1Done := make(chan struct{})
	go func() {
		defer close(r1Done)
		_, _ = app.LoadConnectionsOverview(context.Background())
	}()
	<-r1Started

	// Execute DeleteUserMCPServer which triggers R2 (returns 1 server)
	if err := app.DeleteUserMCPServer(context.Background(), "mcp-1"); err != nil {
		t.Fatalf("DeleteUserMCPServer: %v", err)
	}
	ov := app.ConnectionsOverview.Peek()
	if ov == nil || len(ov.PersonalMCPServers) != 1 || ov.PersonalMCPServers[0].ID != "mcp-2" {
		t.Fatalf("expected R2 overview with 1 server mcp-2, got %+v", ov)
	}

	// Now unblock slow R1 (which has stale 2 servers)
	close(releaseR1)
	<-r1Done

	// Verify R1 did NOT overwrite ConnectionsOverview or SQLite!
	ovAfter := app.ConnectionsOverview.Peek()
	if ovAfter == nil || len(ovAfter.PersonalMCPServers) != 1 || ovAfter.PersonalMCPServers[0].ID != "mcp-2" {
		t.Fatalf("stale R1 overwrote ConnectionsOverview! got %+v", ovAfter)
	}
	cachedDB, err := st.LoadConnectionsOverview("u-seq")
	if err != nil || cachedDB == nil || len(cachedDB.PersonalMCPServers) != 1 {
		t.Fatalf("stale R1 overwrote SQLite connections overview! got %+v err=%v", cachedDB, err)
	}
}
