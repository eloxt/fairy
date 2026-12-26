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

func writeRaceTestJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// TestRace_LogoutDuringSlowBootstrapLeavesZeroPollution verifies P1-1:
// When Logout runs while an in-flight /v1/sync/bootstrap is slow, the session context
// is canceled and even if the server returns late, ZERO bots/user/prefs are written to
// SQLite or AppState signals.
func TestRace_LogoutDuringSlowBootstrapLeavesZeroPollution(t *testing.T) {
	now := time.Now().UTC()
	userA := protocol.UserDTO{
		ID:        "u-race-a",
		Email:     "a@fairy.test",
		Nickname:  "UserA",
		Role:      protocol.RoleUser,
		Status:    protocol.UserStatusActive,
		CreatedAt: now,
	}
	botA := protocol.BotDTO{
		ID:          "bot-race-a",
		UserID:      userA.ID,
		Name:        "Fairy",
		AvatarIcon:  protocol.DefaultBotAvatarIcon,
		AvatarColor: protocol.DefaultBotAvatarColor,
		IsPinned:    true,
		IsDefault:   true,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	bootstrapEntered := make(chan struct{})
	releaseBootstrap := make(chan struct{})
	var enterOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/login":
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.AuthTokenResponse{
				AccessToken:  "access-a",
				RefreshToken: "refresh-a",
				User:         userA,
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout":
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(map[string]any{"ok": true}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			enterOnce.Do(func() { close(bootstrapEntered) })
			// Deliberately ignore r.Context().Done() until released so we also verify
			// post-response expectedGen guards even if the server already flushed a 200.
			<-releaseBootstrap
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.SyncBootstrapResponse{
				User:      userA,
				Models:    []protocol.ModelDTO{{ID: "m1", DisplayName: "Claude", IsDefault: true, IsEnabled: true}},
				Bots:      []protocol.BotDTO{botA},
				ChangeSeq: 10,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			<-r.Context().Done()
		default:
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "logout_race.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-race-logout", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	loginDone := make(chan error, 1)
	go func() {
		loginDone <- app.Login(context.Background(), userA.Email, "Password123!")
	}()

	select {
	case <-bootstrapEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for /v1/sync/bootstrap")
	}

	// Logout while /v1/sync/bootstrap is still in flight.
	app.Logout(context.Background(), false)
	close(releaseBootstrap)

	select {
	case <-loginDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for canceled Login goroutine")
	}

	if app.Gate.Peek() != GateLogin {
		t.Fatalf("expected GateLogin after Logout during bootstrap, got %s", app.Gate.Peek())
	}
	if app.CurrentUser.Peek() != nil {
		t.Fatalf("expected CurrentUser == nil after Logout, got %+v", app.CurrentUser.Peek())
	}
	if len(app.Bots.Peek()) != 0 {
		t.Fatalf("expected zero Bots after Logout, got %+v", app.Bots.Peek())
	}
	if app.SelectedBotID.Peek() != "" {
		t.Fatalf("expected empty SelectedBotID after Logout, got %q", app.SelectedBotID.Peek())
	}
	storedBots, err := st.ListBots(userA.ID)
	if err != nil {
		t.Fatalf("ListBots: %v", err)
	}
	if len(storedBots) != 0 {
		t.Fatalf("expected zero bots persisted in SQLite for userA after Logout, got %+v", storedBots)
	}
	prefs, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs: %v", err)
	}
	if prefs.LastUserID != "" {
		t.Fatalf("expected empty prefs.LastUserID after Logout, got %q", prefs.LastUserID)
	}
}

// TestRace_AccountALateRestoreSessionCannotOverwriteAccountBLogin verifies P1-1:
// Account A begins RestoreSession whose /v1/auth/refresh or /v1/sync/bootstrap completes late,
// while Account B logs in and succeeds. Account A's late response must never overwrite Account B's
// tokens, CurrentUser, Bots, SelectedBotID, or SQLite LastUserID.
func TestRace_AccountALateRestoreSessionCannotOverwriteAccountBLogin(t *testing.T) {
	now := time.Now().UTC()
	userA := protocol.UserDTO{
		ID:        "u-acct-a",
		Email:     "acct-a@fairy.test",
		Nickname:  "AccountA",
		Role:      protocol.RoleUser,
		Status:    protocol.UserStatusActive,
		CreatedAt: now,
	}
	userB := protocol.UserDTO{
		ID:        "u-acct-b",
		Email:     "acct-b@fairy.test",
		Nickname:  "AccountB",
		Role:      protocol.RoleUser,
		Status:    protocol.UserStatusActive,
		CreatedAt: now,
	}
	botA := protocol.BotDTO{
		ID:        "bot-only-a",
		UserID:    userA.ID,
		Name:      "Fairy",
		IsPinned:  true,
		IsDefault: true,
		CreatedAt: now,
		UpdatedAt: now,
	}
	botB := protocol.BotDTO{
		ID:        "bot-only-b",
		UserID:    userB.ID,
		Name:      "Fairy",
		IsPinned:  true,
		IsDefault: true,
		CreatedAt: now,
		UpdatedAt: now,
	}

	refreshAEntered := make(chan struct{})
	releaseRefreshA := make(chan struct{})
	var refreshOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/refresh":
			refreshOnce.Do(func() { close(refreshAEntered) })
			<-releaseRefreshA
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.AuthTokenResponse{
				AccessToken:  "access-a-rotated",
				RefreshToken: "refresh-a-rotated",
				User:         userA,
			}))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/login":
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.AuthTokenResponse{
				AccessToken:  "access-b",
				RefreshToken: "refresh-b",
				User:         userB,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			auth := r.Header.Get("Authorization")
			if strings.Contains(auth, "access-b") {
				writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.SyncBootstrapResponse{
					User:      userB,
					Models:    []protocol.ModelDTO{{ID: "mb", DisplayName: "ModelB", IsDefault: true, IsEnabled: true}},
					Bots:      []protocol.BotDTO{botB},
					ChangeSeq: 2,
				}))
				return
			}
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.SyncBootstrapResponse{
				User:      userA,
				Models:    []protocol.ModelDTO{{ID: "ma", DisplayName: "ModelA", IsDefault: true, IsEnabled: true}},
				Bots:      []protocol.BotDTO{botA},
				ChangeSeq: 1,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			<-r.Context().Done()
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/messages"):
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.ListMessagesResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories":
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoriesResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/revisions":
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryRevisionsResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memories/blocklist":
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.ListMemoryBlocklistResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/connections":
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.ConnectionsOverviewResponse{}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/schedules":
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.ListSchedulesResponse{}))
		default:
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "acct_switch_race.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	secrets := NewMemorySecretStore()
	if err := secrets.Set(refreshTokenSecretKey, "refresh-a-old"); err != nil {
		t.Fatalf("seed refresh-a-old: %v", err)
	}
	client := NewClient(srv.URL, "dev-race-switch", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	restoreDone := make(chan error, 1)
	go func() {
		restoreDone <- app.RestoreSession(context.Background())
	}()

	select {
	case <-refreshAEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Account A /v1/auth/refresh")
	}

	// Account B logs in while Account A's RestoreSession is blocked on refresh.
	if err := app.Login(context.Background(), userB.Email, "PasswordB!"); err != nil {
		t.Fatalf("Account B Login failed: %v", err)
	}
	// Release Account A's stale refresh response.
	close(releaseRefreshA)
	select {
	case <-restoreDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Account A RestoreSession to exit")
	}

	// Verify state belongs strictly to Account B.
	if app.Gate.Peek() != GateReady {
		t.Fatalf("expected GateReady for Account B, got %s", app.Gate.Peek())
	}
	cur := app.CurrentUser.Peek()
	if cur == nil || cur.ID != userB.ID {
		t.Fatalf("expected CurrentUser=%s, got %+v", userB.ID, cur)
	}
	bots := app.Bots.Peek()
	if len(bots) != 1 || bots[0].ID != botB.ID {
		t.Fatalf("expected strictly Account B's bot %s, got %+v", botB.ID, bots)
	}
	if app.SelectedBotID.Peek() != botB.ID {
		t.Fatalf("expected SelectedBotID=%s, got %q", botB.ID, app.SelectedBotID.Peek())
	}
	tok, err := client.AccessToken(context.Background())
	if err != nil || tok != "access-b" {
		t.Fatalf("expected access-b preserved, got %q err=%v", tok, err)
	}
	refTok, _ := secrets.Get(refreshTokenSecretKey)
	if refTok != "refresh-b" {
		t.Fatalf("expected refresh-b preserved, got %q", refTok)
	}
	prefs, err := st.LoadPrefs()
	if err != nil || prefs.LastUserID != userB.ID {
		t.Fatalf("expected prefs.LastUserID=%s, got %q err=%v", userB.ID, prefs.LastUserID, err)
	}
}

// TestRace_StaleClientRefresh200And401CannotOverwriteOrRevokeNewLogin directly exercises
// Client.Refresh under -race for both stale 200 (must not overwrite newer tokens) and
// stale 401 (must not trigger onAuthRevoked or wipe newer tokens).
func TestRace_StaleClientRefresh200And401CannotOverwriteOrRevokeNewLogin(t *testing.T) {
	runCase := func(t *testing.T, status int) {
		t.Helper()
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/auth/refresh" {
				once.Do(func() { close(entered) })
				<-release
				if status == http.StatusOK {
					writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.AuthTokenResponse{
						AccessToken:     "stale-access-a-2",
						AccessExpiresAt: time.Now().UTC().Add(time.Hour),
						RefreshToken:    "stale-refresh-a-2",
					}))
					return
				}
				writeRaceTestJSON(w, http.StatusUnauthorized, protocol.Fail(protocol.ErrUnauthorized, "refresh revoked", nil))
				return
			}
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}))
		defer srv.Close()

		secrets := NewMemorySecretStore()
		client := NewClient(srv.URL, "dev-client-race", secrets, srv.Client())
		if err := client.SetTokens("access-a-1", time.Now().UTC().Add(-time.Minute), "refresh-a-1"); err != nil {
			t.Fatalf("SetTokens A: %v", err)
		}

		var revokedCount atomic.Int32
		client.SetOnAuthRevoked(func(code protocol.ErrorCode, message string) {
			revokedCount.Add(1)
		})

		refreshErrCh := make(chan error, 1)
		go func() {
			_, err := client.Refresh(context.Background())
			refreshErrCh <- err
		}()

		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for stale refresh request")
		}

		// Simulate Account B completing Login and setting brand-new tokens while A's refresh is in flight.
		if err := client.SetTokens("access-b-new", time.Now().UTC().Add(time.Hour), "refresh-b-new"); err != nil {
			t.Fatalf("SetTokens B: %v", err)
		}

		close(release)
		err := <-refreshErrCh
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected stale refresh (status=%d) to return context.Canceled, got %v", status, err)
		}
		if revokedCount.Load() != 0 {
			t.Fatalf("stale refresh (status=%d) MUST NOT trigger onAuthRevoked, got %d calls", status, revokedCount.Load())
		}
		tok, err := client.AccessToken(context.Background())
		if err != nil || tok != "access-b-new" {
			t.Fatalf("Account B access token overwritten (status=%d): got %q err=%v", status, tok, err)
		}
		refTok, err := secrets.Get(refreshTokenSecretKey)
		if err != nil || refTok != "refresh-b-new" {
			t.Fatalf("Account B refresh token overwritten (status=%d): got %q err=%v", status, refTok, err)
		}
	}

	t.Run("stale_200_cannot_overwrite_new_tokens", func(t *testing.T) {
		runCase(t, http.StatusOK)
	})
	t.Run("stale_401_cannot_revoke_new_login", func(t *testing.T) {
		runCase(t, http.StatusUnauthorized)
	})
}

// TestP2_3_FirstLoginBootstrapFailureDoesNotPersistUserForOfflineGateReady verifies P2-3:
// When first-login /v1/auth/login succeeds but /v1/sync/bootstrap fails, AppState must NOT
// persist LastUserID/SaveUser into SQLite, so a subsequent cold restart offline cannot
// falsely hydrate into GateReady with an empty bot list.
func TestP2_3_FirstLoginBootstrapFailureDoesNotPersistUserForOfflineGateReady(t *testing.T) {
	now := time.Now().UTC()
	user := protocol.UserDTO{
		ID:        "u-fail-boot",
		Email:     "failboot@fairy.test",
		Nickname:  "FailBoot",
		Role:      protocol.RoleUser,
		Status:    protocol.UserStatusActive,
		CreatedAt: now,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/auth/login":
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(protocol.AuthTokenResponse{
				AccessToken:  "access-failboot",
				RefreshToken: "refresh-failboot",
				User:         user,
			}))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sync/bootstrap":
			writeRaceTestJSON(w, http.StatusInternalServerError, protocol.Fail(protocol.ErrInternal, "bootstrap unavailable", nil))
		default:
			writeRaceTestJSON(w, http.StatusOK, protocol.OK(map[string]any{}))
		}
	}))
	defer srv.Close()

	dbPath := filepath.Join(t.TempDir(), "fail_boot.db")
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-fail-boot", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	err = app.Login(context.Background(), user.Email, "Password123!")
	if err == nil {
		t.Fatal("expected Login to return bootstrap error")
	}
	if app.Gate.Peek() != GateLogin {
		t.Fatalf("expected GateLogin after failed first-login bootstrap, got %s", app.Gate.Peek())
	}
	if app.CurrentUser.Peek() != nil {
		t.Fatalf("expected CurrentUser cleared after failed first-login bootstrap, got %+v", app.CurrentUser.Peek())
	}

	prefs, err := st.LoadPrefs()
	if err != nil {
		t.Fatalf("LoadPrefs: %v", err)
	}
	if prefs.LastUserID != "" {
		t.Fatalf("failed first-login bootstrap MUST NOT persist prefs.LastUserID, got %q", prefs.LastUserID)
	}

	// Simulate app restart offline: HydrateFromCache must NOT enter GateReady with empty bots.
	appRestart := NewAppState(st, NewClient(srv.URL, "dev-fail-boot", secrets, srv.Client()), secrets)
	defer appRestart.Shutdown()
	if appRestart.HydrateFromCache() {
		t.Fatalf("HydrateFromCache must return false after failed first-login bootstrap (gate=%s)", appRestart.Gate.Peek())
	}
	if appRestart.Gate.Peek() != GateLogin {
		t.Fatalf("restarted app must remain at GateLogin, got %s", appRestart.Gate.Peek())
	}
}
