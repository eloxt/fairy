package app_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// TestE2E_ColdStartFirstLoginLoadsBotsAndSelectsDefaultFairyWithoutRestart reproduces the exact
// first-login regression where auth_view's ui.OnCleanup canceled the caller's Login context as soon
// as Gate transitioned to GateReady, aborting BootstrapAndSync and leaving the Bot list empty until restart.
func TestE2E_ColdStartFirstLoginLoadsBotsAndSelectsDefaultFairyWithoutRestart(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// 1. Register a brand-new user and approve them.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "firstlogin@fairy.test",
		Password: "FirstLogin123!",
		Nickname: "FirstLogin",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register failed: %d %s", resp.StatusCode, raw)
	}
	userID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID

	// Registration itself must already guarantee the default protected Fairy bot exists.
	regBots, err := env.store.ListBots(context.Background(), userID, "")
	if err != nil || len(regBots) != 1 || !regBots[0].IsDefault || regBots[0].Name != "Fairy" {
		t.Fatalf("expected newly registered user to have 1 default Fairy bot immediately, got %+v err=%v", regBots, err)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+userID+"/approve", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve failed: %d %s", resp.StatusCode, raw)
	}
	approveResp := decodeEnvelope[protocol.AdminApproveUserResponse](t, raw).Data
	if approveResp.DefaultBot == nil || approveResp.DefaultBot.ID != regBots[0].ID {
		t.Fatalf("approve should reuse existing default Fairy without duplicating: got %+v vs %s", approveResp.DefaultBot, regBots[0].ID)
	}

	// 2. Cold-start desktop client (brand-new SQLite & empty Keychain, GateLogin).
	desktop := newDesktopStateForServer(t, env.server.URL, "dev-cold-first-login")
	if desktop.Gate.Peek() != model.GateLogin {
		t.Fatalf("expected cold start at GateLogin, got %s", desktop.Gate.Peek())
	}
	if len(desktop.Bots.Peek()) != 0 {
		t.Fatalf("expected 0 bots before login, got %d", len(desktop.Bots.Peek()))
	}

	// Simulate auth_view.go: view-scoped reqCtx is canceled immediately on GateReady transition!
	reqCtx, cancelViewCtx := context.WithCancel(context.Background())
	defer cancelViewCtx()
	desktop.SetDispatch(func(fn func()) {
		fn()
		if desktop.Gate.Peek() == model.GateReady {
			cancelViewCtx()
		}
	})

	if err := desktop.Login(reqCtx, "firstlogin@fairy.test", "FirstLogin123!"); err != nil {
		t.Fatalf("first login must succeed without view-unmount context cancellation: %v", err)
	}

	// 3. Without restarting the app, Bot list MUST be non-empty and default Fairy MUST be selected!
	if desktop.Gate.Peek() != model.GateReady {
		t.Fatalf("expected GateReady immediately after login, got %s", desktop.Gate.Peek())
	}
	bots := desktop.Bots.Peek()
	if len(bots) != 1 {
		t.Fatalf("expected 1 default Fairy bot immediately after first login (no restart), got %d: %+v", len(bots), bots)
	}
	if !bots[0].IsDefault || bots[0].Name != "Fairy" || bots[0].AvatarIcon != protocol.DefaultBotAvatarIcon || bots[0].AvatarColor != protocol.DefaultBotAvatarColor {
		t.Fatalf("unexpected default Fairy bot after first login: %+v", bots[0])
	}
	if desktop.SelectedBotID.Peek() != bots[0].ID {
		t.Fatalf("expected default Fairy %s auto-selected on first login, got %q", bots[0].ID, desktop.SelectedBotID.Peek())
	}
	if !desktop.RealtimeLoopRunning() {
		t.Fatalf("expected realtime sync loop running immediately after first login")
	}

	// 4. Local SQLite cache must also persist is_default=true immediately.
	cachedBots, err := desktop.Store.ListBots(userID)
	if err != nil || len(cachedBots) != 1 || !cachedBots[0].IsDefault || cachedBots[0].ID != bots[0].ID {
		t.Fatalf("expected SQLite cached_bots to persist default Fairy with is_default=true, got %+v err=%v", cachedBots, err)
	}
}

// TestE2E_DefaultFairyBotProtection_ErrorCodePromoteLegacyAndDesktopGuard verifies:
// - DELETE /v1/bots/{fairyID} returns 403 ERR_DEFAULT_BOT_PROTECTED with clear Chinese message.
// - Legacy user with an existing non-default 'Fairy' bot has it promoted without duplication.
// - Desktop AppState.DeleteBot rejects deleting default Fairy locally with ERR_DEFAULT_BOT_PROTECTED.
func TestE2E_DefaultFairyBotProtection_ErrorCodePromoteLegacyAndDesktopGuard(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// 1. Seed a legacy active user who already has a non-default "Fairy" with custom avatar/color.
	pwHash, err := auth.HashPassword("LegacyFairy123!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	now := time.Now().UTC()
	legacyUser, err := env.store.CreateUser(ctx, store.User{
		Email:        "legacy-promote@fairy.test",
		PasswordHash: pwHash,
		Nickname:     "LegacyPromote",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
		TokenVersion: 1,
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil {
		t.Fatalf("CreateUser legacy: %v", err)
	}
	customFairy, err := env.store.CreateBot(ctx, store.Bot{
		UserID:      legacyUser.ID,
		Name:        "Fairy",
		Avatar:      "compass",
		AvatarColor: "amber",
		IsPinned:    false,
		IsDefault:   false,
	})
	if err != nil {
		t.Fatalf("CreateBot legacy non-default Fairy: %v", err)
	}

	// Login + GET /v1/bots must promote the existing Fairy without creating a duplicate.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "legacy-promote@fairy.test",
		Password: "LegacyFairy123!",
		DeviceID: "dev-legacy-promote",
		Platform: protocol.PlatformMacOS,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("legacy login failed: %d %s", resp.StatusCode, raw)
	}
	tok := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/bots failed: %d %s", resp.StatusCode, raw)
	}
	bots := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data.Bots
	if len(bots) != 1 {
		t.Fatalf("expected strictly 1 Fairy bot (promoted, no duplicate), got %d: %+v", len(bots), bots)
	}
	if bots[0].ID != customFairy.ID || !bots[0].IsDefault || bots[0].AvatarIcon != "sparkle" || bots[0].AvatarColor != "amber" {
		t.Fatalf("expected existing Fairy promoted with normalized custom icon/color, got %+v", bots[0])
	}

	// 2. Direct DELETE /v1/bots/{id} must return 403 ERR_DEFAULT_BOT_PROTECTED + Chinese message.
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/bots/"+customFairy.ID, tok, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden deleting default Fairy, got %d %s", resp.StatusCode, raw)
	}
	errEnv := decodeEnvelope[any](t, raw)
	if errEnv.Error == nil || errEnv.Error.Code != protocol.ErrDefaultBotProtected || errEnv.Error.Message != "默认 Fairy 助手不可删除" {
		t.Fatalf("unexpected error payload deleting default Fairy: %+v", errEnv.Error)
	}

	// 3. Desktop AppState.DeleteBot must also reject default Fairy locally before touching state.
	desktop := newDesktopStateForServer(t, env.server.URL, "dev-legacy-desktop")
	if err := desktop.Login(ctx, "legacy-promote@fairy.test", "LegacyFairy123!"); err != nil {
		t.Fatalf("desktop.Login: %v", err)
	}
	delErr := desktop.DeleteBot(ctx, customFairy.ID)
	var apiErr *model.APIError
	if !errors.As(delErr, &apiErr) || apiErr.Code != protocol.ErrDefaultBotProtected {
		t.Fatalf("expected desktop AppState.DeleteBot to reject default Fairy with ERR_DEFAULT_BOT_PROTECTED, got %v", delErr)
	}
	if len(desktop.Bots.Peek()) != 1 || desktop.Bots.Peek()[0].ID != customFairy.ID {
		t.Fatalf("default Fairy must remain in desktop Bots after rejected DeleteBot, got %+v", desktop.Bots.Peek())
	}
}
