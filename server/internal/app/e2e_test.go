package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

type testEnv struct {
	app    *app.App
	store  *store.MemoryStore
	bus    *realtime.MemoryBus
	cache  *realtime.MemoryStateCache
	server *httptest.Server
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-super-secret-jwt-key-32-bytes!",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      100,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		BootstrapAdminNickname: "FairyOwner",
		AllowOrigin:            "*",
	}
	memStore := store.NewMemoryStore()
	memBus := realtime.NewMemoryBus()
	memCache := realtime.NewMemoryStateCache()

	application, err := app.New(cfg, memStore, memBus, memCache)
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap owner: %v", err)
	}
	// Idempotent second bootstrap must succeed without creating duplicate owner or bots.
	if err := application.Bootstrap(context.Background()); err != nil {
		t.Fatalf("second bootstrap owner: %v", err)
	}

	ts := httptest.NewServer(application.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = memBus.Close()
		_ = memCache.Close()
	})

	return &testEnv{
		app:    application,
		store:  memStore,
		bus:    memBus,
		cache:  memCache,
		server: ts,
	}
}

func (e *testEnv) doJSON(t *testing.T, method, path, token string, body any) (*http.Response, []byte) {
	t.Helper()
	var reqBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.server.URL+path, reqBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("http %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp, raw
}

func decodeEnvelope[T any](t *testing.T, raw []byte) protocol.APIResponse[T] {
	t.Helper()
	var env protocol.APIResponse[T]
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode envelope (%s): %v", string(raw), err)
	}
	return env
}

func (e *testEnv) loginOwner(t *testing.T) protocol.AuthTokenResponse {
	t.Helper()
	resp, raw := e.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "owner@fairy.test",
		Password: "OwnerPassword123!",
		DeviceID: "owner-mac",
		Platform: protocol.PlatformMacOS,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner login status=%d body=%s", resp.StatusCode, string(raw))
	}
	return decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data
}

func TestE2E_PendingRegistration_Approval_FairyProvisioning_AndInstantDisable(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// 1. Open registration (no external email / OTP) defaults to pending.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:      "friend@fairy.test",
		Password:   "FriendPass123!",
		Nickname:   "Alice",
		SignupNote: "Hey it's Alice from college",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register status=%d body=%s", resp.StatusCode, string(raw))
	}
	regResp := decodeEnvelope[protocol.RegisterResponse](t, raw).Data
	if regResp.User.Status != protocol.UserStatusPending {
		t.Fatalf("expected pending status, got %s", regResp.User.Status)
	}

	// 2. Pending user can log in and view /v1/auth/me, but is strictly blocked from bots/models/usage/admin.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "friend@fairy.test",
		Password: "FriendPass123!",
		DeviceID: "alice-laptop",
		Platform: protocol.PlatformMacOS,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pending login status=%d body=%s", resp.StatusCode, string(raw))
	}
	aliceAuth := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/auth/me", aliceAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pending /v1/auth/me status=%d body=%s", resp.StatusCode, string(raw))
	}
	if got := decodeEnvelope[protocol.MeResponse](t, raw).Data.User.Status; got != protocol.UserStatusPending {
		t.Fatalf("/v1/auth/me status=%s, want pending", got)
	}

	for _, blockedPath := range []string{"/v1/bots", "/v1/models", "/v1/usage/me", "/v1/admin/users"} {
		resp, raw = env.doJSON(t, http.MethodGet, blockedPath, aliceAuth.AccessToken, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("pending access to %s status=%d, want 403 (body=%s)", blockedPath, resp.StatusCode, string(raw))
		}
		errEnv := decodeEnvelope[any](t, raw)
		if errEnv.Error == nil || errEnv.Error.Code != protocol.ErrAccountPending {
			t.Fatalf("pending access to %s code=%v, want %s", blockedPath, errEnv.Error, protocol.ErrAccountPending)
		}
	}

	// 3. Admin approves Alice -> transitions to active and idempotently provisions default Fairy bot.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+regResp.User.ID+"/approve", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve status=%d body=%s", resp.StatusCode, string(raw))
	}
	approveData := decodeEnvelope[protocol.AdminApproveUserResponse](t, raw).Data
	if approveData.User.Status != protocol.UserStatusActive {
		t.Fatalf("expected active after approval, got %s", approveData.User.Status)
	}
	if approveData.DefaultBot == nil || approveData.DefaultBot.Name != "Fairy" || !approveData.DefaultBot.IsDefault {
		t.Fatalf("expected default Fairy bot on approval, got %+v", approveData.DefaultBot)
	}

	// Re-approving must be idempotent (no duplicate Fairy bot).
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+regResp.User.ID+"/approve", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("idempotent re-approve status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Alice can now access /v1/bots with her existing token and sees exactly 1 default Fairy bot.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", aliceAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approved /v1/bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	botsResp := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data
	if len(botsResp.Bots) != 1 || botsResp.Bots[0].Name != "Fairy" {
		t.Fatalf("expected 1 default Fairy bot, got %+v", botsResp.Bots)
	}

	// Non-admin Alice is blocked from admin endpoints with 403 ERR_FORBIDDEN.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/admin/users", aliceAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /v1/admin/users status=%d, want 403", resp.StatusCode)
	}

	// 4. Subscribe to Alice's realtime events channel before admin disables her.
	subCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := env.bus.Subscribe(subCtx, realtime.UserEventsChannel(regResp.User.ID))
	if err != nil {
		t.Fatalf("subscribe user events: %v", err)
	}
	defer sub.Close()

	// Admin disables Alice -> token_version++, sessions revoked, cache updated, account_revoked broadcast.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+regResp.User.ID+"/disable", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disable status=%d body=%s", resp.StatusCode, string(raw))
	}
	disabledUser := decodeEnvelope[protocol.UserDTO](t, raw).Data
	if disabledUser.Status != protocol.UserStatusDisabled || disabledUser.TokenVersion != 2 {
		t.Fatalf("expected disabled with tv=2, got %+v", disabledUser)
	}

	// Verify account_revoked event arrived over RealtimeBus.
	select {
	case msg := <-sub.Messages():
		var evt protocol.UserEventEnvelope
		if err := json.Unmarshal(msg, &evt); err != nil {
			t.Fatalf("unmarshal event: %v", err)
		}
		if evt.Event != protocol.UserEventAccountRevoked {
			t.Fatalf("expected account_revoked event, got %s", evt.Event)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for account_revoked broadcast")
	}

	// Alice's previously issued Access JWT is IMMEDIATELY blocked (even on /v1/auth/me and /v1/bots).
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", aliceAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("disabled JWT /v1/bots status=%d, want 403 (body=%s)", resp.StatusCode, string(raw))
	}
	if code := decodeEnvelope[any](t, raw).Error.Code; code != protocol.ErrAccountDisabled {
		t.Fatalf("expected ERR_ACCOUNT_DISABLED, got %s", code)
	}

	// Refresh token is also revoked and rejected.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/refresh", "", protocol.RefreshRequest{
		RefreshToken: aliceAuth.RefreshToken,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled refresh status=%d, want 401 (body=%s)", resp.StatusCode, string(raw))
	}

	// Even after Admin restores Alice, the OLD pre-disable JWT (tv=1 vs current tv=2) MUST remain rejected!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+regResp.User.ID+"/restore", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", aliceAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stale tv=1 JWT after restore status=%d, want 401 (body=%s)", resp.StatusCode, string(raw))
	}
}

func TestE2E_AdminAssistedPasswordReset_AndRefreshRotation(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// Register & approve Bob.
	_, raw := env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "bob@fairy.test",
		Password: "OldPassword123!",
		Nickname: "Bob",
	})
	bobID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	env.doJSON(t, http.MethodPost, "/v1/admin/users/"+bobID+"/approve", ownerAuth.AccessToken, nil)

	// Bob logs in and rotates refresh token once.
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "bob@fairy.test",
		Password: "OldPassword123!",
		DeviceID: "bob-win",
		Platform: protocol.PlatformWindows,
	})
	bobLogin := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	resp, raw := env.doJSON(t, http.MethodPost, "/v1/auth/refresh", "", protocol.RefreshRequest{
		RefreshToken: bobLogin.RefreshToken,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", resp.StatusCode, string(raw))
	}
	bobRotated := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	// Reusing the old refresh token fails.
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/auth/refresh", "", protocol.RefreshRequest{
		RefreshToken: bobLogin.RefreshToken,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected rotated-out refresh token to be rejected, got %d", resp.StatusCode)
	}

	// Admin generates a 15-minute one-time reset code.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+bobID+"/reset-code", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("generate reset code status=%d body=%s", resp.StatusCode, string(raw))
	}
	resetCodeResp := decodeEnvelope[protocol.AdminGenerateResetCodeResponse](t, raw).Data
	if resetCodeResp.Code == "" {
		t.Fatal("expected non-empty reset code")
	}

	// Bob resets his password using email + reset code + new password.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/reset-password", "", protocol.ResetPasswordRequest{
		Email:       "bob@fairy.test",
		Code:        resetCodeResp.Code,
		NewPassword: "NewStrongPassword456!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reset password status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Reusing the same reset code fails.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/reset-password", "", protocol.ResetPasswordRequest{
		Email:       "bob@fairy.test",
		Code:        resetCodeResp.Code,
		NewPassword: "AnotherPassword789!",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected reused reset code to fail 400, got %d (%s)", resp.StatusCode, string(raw))
	}

	// Pre-reset Access JWT & Refresh Token are immediately revoked.
	resp, _ = env.doJSON(t, http.MethodGet, "/v1/bots", bobRotated.AccessToken, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected old JWT invalidated after reset, got %d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/auth/refresh", "", protocol.RefreshRequest{
		RefreshToken: bobRotated.RefreshToken,
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected old refresh token invalidated after reset, got %d", resp.StatusCode)
	}

	// Old password fails; new password succeeds.
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "bob@fairy.test",
		Password: "OldPassword123!",
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected old password rejected, got %d", resp.StatusCode)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "bob@fairy.test",
		Password: "NewStrongPassword456!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected new password login to succeed, got %d (%s)", resp.StatusCode, string(raw))
	}
}

func TestE2E_BotCRUD_AndDeleteIsolationPreservesGlobalMemory(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// Admin creates an enabled model.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", ownerAuth.AccessToken, protocol.CreateModelRequest{
		Provider:              protocol.ProviderAnthropic,
		ProviderModelID:       "claude-sonnet-4",
		APIKeyRef:             "ENV:ANTHROPIC_API_KEY",
		DisplayName:           "Claude Sonnet 4",
		SupportsTools:         true,
		SupportsCaching:       protocol.BoolPtr(true),
		ContextWindow:         200000,
		MaxOutputTokens:       8192,
		PriceInputMicros:      3_000_000,
		PriceCacheWriteMicros: 3_750_000,
		PriceCacheReadMicros:  300_000,
		PriceOutputMicros:     15_000_000,
		IsDefault:             true,
		IsEnabled:             true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create model status=%d body=%s", resp.StatusCode, string(raw))
	}
	model := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data
	if !model.IsDefault {
		t.Fatalf("expected created default model IsDefault=true")
	}

	// Verify /v1/models omits api_key_ref.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/models", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK || bytes.Contains(raw, []byte("ANTHROPIC_API_KEY")) {
		t.Fatalf("client models endpoint leaked secret or failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Verify default Fairy bot uses spark + emerald and cannot be deleted.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	initialBots := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data.Bots
	if len(initialBots) != 1 || !initialBots[0].IsDefault || initialBots[0].AvatarIcon != protocol.DefaultBotAvatarIcon || initialBots[0].AvatarColor != protocol.DefaultBotAvatarColor {
		t.Fatalf("unexpected default bot: %+v", initialBots)
	}
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/bots/"+initialBots[0].ID, ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 deleting default bot, got %d (%s)", resp.StatusCode, string(raw))
	}

	// Owner creates a custom coding bot with V4.4 minimal contract (name + avatar_icon + avatar_color).
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots", ownerAuth.AccessToken, protocol.CreateBotRequest{
		Name:        "Go Architect",
		AvatarIcon:  "terminal",
		AvatarColor: "sky",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create bot status=%d body=%s", resp.StatusCode, string(raw))
	}
	codingBot := decodeEnvelope[protocol.BotDTO](t, raw).Data
	if codingBot.AvatarIcon != "terminal" || codingBot.AvatarColor != "sky" {
		t.Fatalf("unexpected created bot avatar: %+v", codingBot)
	}

	// Search bots by name.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots?q=Architect", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("search bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	searchRes := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data
	if len(searchRes.Bots) != 1 || searchRes.Bots[0].ID != codingBot.ID {
		t.Fatalf("expected 1 matched bot, got %+v", searchRes.Bots)
	}

	// Update bot (name, avatar_icon, avatar_color, is_pinned).
	newName := "Go Architect Pro"
	newIcon := "briefcase"
	newColor := "violet"
	pin := true
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/bots/"+codingBot.ID, ownerAuth.AccessToken, protocol.UpdateBotRequest{
		Name:        &newName,
		AvatarIcon:  &newIcon,
		AvatarColor: &newColor,
		IsPinned:    &pin,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update bot status=%d body=%s", resp.StatusCode, string(raw))
	}
	updatedBot := decodeEnvelope[protocol.BotDTO](t, raw).Data
	if updatedBot.Name != newName || updatedBot.AvatarIcon != newIcon || updatedBot.AvatarColor != newColor || !updatedBot.IsPinned {
		t.Fatalf("unexpected updated bot: %+v", updatedBot)
	}

	// Seed BOTH global memories/blocklist (bot_id == nil) AND bot-scoped memories/messages/segments/blocklist.
	ownerID := ownerAuth.User.ID
	env.store.SeedMemory(store.MemoryRecord{UserID: ownerID, BotID: nil, Content: "Global: I prefer concise Go code"})
	env.store.SeedMemory(store.MemoryRecord{UserID: ownerID, BotID: nil, Content: "Global: Based in Shanghai"})
	env.store.SeedBlocklist(store.BlocklistRecord{UserID: ownerID, BotID: nil, IntentText: "Global forget rule"})

	env.store.SeedMemory(store.MemoryRecord{UserID: ownerID, BotID: &codingBot.ID, Content: "Bot-only: Repo uses pgx/v5"})
	env.store.SeedMessage(store.MessageRecord{UserID: ownerID, BotID: codingBot.ID, Content: "Hello architect"})
	env.store.SeedTopicSegment(store.TopicSegmentRecord{UserID: ownerID, BotID: codingBot.ID})
	env.store.SeedBlocklist(store.BlocklistRecord{UserID: ownerID, BotID: &codingBot.ID, IntentText: "Bot-only forget rule"})

	// Delete the custom bot.
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/bots/"+codingBot.ID, ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete bot status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Assert ONLY bot-scoped data was deleted; global personal profile memories & global blocklist remain 100% intact!
	globalMem, botMem, msgs, segs, globalBL, botBL := env.store.SnapshotIsolationCounts(ownerID)
	if globalMem != 2 || globalBL != 1 {
		t.Fatalf("global personal profile was unexpectedly modified: globalMem=%d (want 2), globalBL=%d (want 1)", globalMem, globalBL)
	}
	if botMem != 0 || msgs != 0 || segs != 0 || botBL != 0 {
		t.Fatalf("bot-scoped records were not cleaned up: botMem=%d msgs=%d segs=%d botBL=%d", botMem, msgs, segs, botBL)
	}
}

func TestE2E_UsageLedger_PriceSnapshot_AndUserAdminConsistency(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// Create chat model + embedding settings.
	_, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", ownerAuth.AccessToken, protocol.CreateModelRequest{
		Provider:              protocol.ProviderAnthropic,
		ProviderModelID:       "claude-sonnet-4",
		APIKeyRef:             "ENV:ANTHROPIC_API_KEY",
		DisplayName:           "Claude Sonnet 4",
		SupportsTools:         true,
		SupportsCaching:       protocol.BoolPtr(true),
		PriceInputMicros:      3_000_000,
		PriceCacheWriteMicros: 3_750_000,
		PriceCacheReadMicros:  300_000,
		PriceOutputMicros:     15_000_000,
		IsDefault:             true,
		IsEnabled:             true,
	})
	chatModel := decodeEnvelope[protocol.AdminModelDTO](t, raw).Data

	embCfg := &protocol.EmbeddingModelConfig{
		Provider:         protocol.ProviderOpenAICompat,
		ProviderModelID:  "text-embedding-3-small",
		Dimensions:       1536,
		PriceInputMicros: 20_000, // $0.02 / 1M tokens
	}
	resp, raw := env.doJSON(t, http.MethodPatch, "/v1/admin/settings", ownerAuth.AccessToken, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &chatModel.ID,
		EmbeddingModel: embCfg,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update settings status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Register & approve Carol.
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "carol@fairy.test",
		Password: "CarolPassword123!",
		Nickname: "Carol",
	})
	carolID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	_, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+carolID+"/approve", ownerAuth.AccessToken, nil)
	carolBotID := decodeEnvelope[protocol.AdminApproveUserResponse](t, raw).Data.DefaultBot.ID

	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "carol@fairy.test",
		Password: "CarolPassword123!",
	})
	carolAuth := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	ctx := context.Background()
	now := time.Now().UTC()

	// 1) Main chat call: 1000 in + 2000 cw + 10000 cr + 500 out => 21_000 USD micros
	e1, err := env.app.UsageSvc.RecordUsage(ctx, usage.RecordInput{
		UserID:           carolID,
		BotID:            &carolBotID,
		CallType:         protocol.CallTypeChatMain,
		ModelID:          &chatModel.ID,
		InputTokens:      1000,
		CacheWriteTokens: 2000,
		CacheReadTokens:  10000,
		OutputTokens:     500,
		CreatedAt:        now,
	})
	if err != nil {
		t.Fatalf("record chat_main: %v", err)
	}
	if e1.CostUSDMicros != 21_000 {
		t.Fatalf("chat_main cost = %d, want 21000", e1.CostUSDMicros)
	}

	// 2) Memory extract call: 2000 in + 0 cw + 0 cr + 200 out => 6_000 + 3_000 = 9_000 USD micros
	e2, err := env.app.UsageSvc.RecordUsage(ctx, usage.RecordInput{
		UserID:       carolID,
		BotID:        &carolBotID,
		CallType:     protocol.CallTypeMemoryExtract,
		ModelID:      &chatModel.ID,
		InputTokens:  2000,
		OutputTokens: 200,
		CreatedAt:    now,
	})
	if err != nil {
		t.Fatalf("record memory_extract: %v", err)
	}
	if e2.CostUSDMicros != 9_000 {
		t.Fatalf("memory_extract cost = %d, want 9000", e2.CostUSDMicros)
	}

	// 3) Embedding call (uses system_settings.embedding_model price snapshot): 50_000 in @ $0.02/1M => 1_000 USD micros
	e3, err := env.app.UsageSvc.RecordUsage(ctx, usage.RecordInput{
		UserID:      carolID,
		BotID:       &carolBotID,
		CallType:    protocol.CallTypeMemoryEmbedding,
		InputTokens: 50_000,
		CreatedAt:   now,
	})
	if err != nil {
		t.Fatalf("record memory_embedding: %v", err)
	}
	if e3.CostUSDMicros != 1_000 {
		t.Fatalf("memory_embedding cost = %d, want 1000", e3.CostUSDMicros)
	}

	// Mutate model price AFTER calls were recorded -> historical ledger costs must NOT change!
	doubledInput := int64(6_000_000)
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/admin/models/"+chatModel.ID, ownerAuth.AccessToken, protocol.UpdateModelRequest{
		PriceInputMicros: &doubledInput,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update model price status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Query user personal usage (/v1/usage/me).
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/usage/me", carolAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/usage/me status=%d body=%s", resp.StatusCode, string(raw))
	}
	userUsage := decodeEnvelope[protocol.UserUsageResponse](t, raw).Data
	if strings.Contains(string(raw), "usd_to_cny_rate") || strings.Contains(string(raw), "cost_cny_micros") {
		t.Fatalf("/v1/usage/me must be pure USD without currency conversion fields: %s", string(raw))
	}
	if userUsage.AllTime.Total.CostUSDMicros != 31_000 {
		t.Fatalf("user total cost = %d, want 31000", userUsage.AllTime.Total.CostUSDMicros)
	}
	if userUsage.AllTime.ChatMain.CostUSDMicros != 21_000 {
		t.Fatalf("user chat_main cost = %d, want 21000", userUsage.AllTime.ChatMain.CostUSDMicros)
	}
	if userUsage.AllTime.Background.CostUSDMicros != 10_000 {
		t.Fatalf("user background cost = %d, want 10000", userUsage.AllTime.Background.CostUSDMicros)
	}
	if len(userUsage.AllTime.ByBot) != 1 || userUsage.AllTime.ByBot[0].BotName != "Fairy" {
		t.Fatalf("unexpected by_bot breakdown: %+v", userUsage.AllTime.ByBot)
	}

	// Query admin global usage filtered by Carol (/v1/admin/usage?user_id=...) and verify exact consistency!
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/admin/usage?user_id="+carolID, ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/admin/usage status=%d body=%s", resp.StatusCode, string(raw))
	}
	adminUsage := decodeEnvelope[protocol.AdminUsageResponse](t, raw).Data

	if adminUsage.Total != userUsage.AllTime.Total {
		t.Fatalf("admin vs user total mismatch:\nadmin=%+v\nuser=%+v", adminUsage.Total, userUsage.AllTime.Total)
	}
	// Verify all 3 call groups add up to total: 21000 + 9000 + 1000 = 31000.
	groupMap := make(map[protocol.UsageCallGroup]protocol.TokenUsageSummary)
	for _, row := range adminUsage.ByCallGroup {
		groupMap[row.Group] = row.Summary
	}
	if groupMap[protocol.CallGroupChat].CostUSDMicros != 21_000 ||
		groupMap[protocol.CallGroupBackgroundMemory].CostUSDMicros != 9_000 ||
		groupMap[protocol.CallGroupEmbedding].CostUSDMicros != 1_000 {
		t.Fatalf("unexpected admin call group split: %+v", adminUsage.ByCallGroup)
	}
	wantChatHitRate := 10000.0 / 13000.0
	if math.Abs(groupMap[protocol.CallGroupChat].CacheHitRate-wantChatHitRate) > 1e-9 {
		t.Fatalf("chat cache hit rate = %v, want %v", groupMap[protocol.CallGroupChat].CacheHitRate, wantChatHitRate)
	}
}

func TestE2E_CrossUserBotIsolation_RejectFlow_AndDisabledModelGuard(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)

	// Seed a disabled model directly at the store layer (admin CreateModel auto-activates the first chat model in V1.7)
	// and verify it is excluded from /v1/models and blocked at chat runtime with 400 ERR_MODEL_DISABLED.
	disabledModel, err := env.store.CreateModel(context.Background(), store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o-disabled",
		DisplayName:     "Disabled Model",
		IsDefault:       false,
		IsEnabled:       false,
	})
	if err != nil {
		t.Fatalf("seed disabled model: %v", err)
	}
	if disabledModel.IsEnabled {
		t.Fatalf("expected disabled model IsEnabled=false")
	}
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/models", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list /v1/models status=%d body=%s", resp.StatusCode, string(raw))
	}
	if models := decodeEnvelope[protocol.ListModelsResponse](t, raw).Data.Models; len(models) != 0 {
		t.Fatalf("expected disabled model to be excluded from /v1/models, got %+v", models)
	}

	// Register two users: Dave (approved) and Eve (rejected).
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email: "dave@fairy.test", Password: "DavePassword123!", Nickname: "Dave",
	})
	daveID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email: "eve@fairy.test", Password: "EvePassword123!", Nickname: "Eve",
	})
	eveID := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User.ID

	env.doJSON(t, http.MethodPost, "/v1/admin/users/"+daveID+"/approve", ownerAuth.AccessToken, nil)

	// Reject Eve -> login must return 403 ERR_ACCOUNT_REJECTED.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+eveID+"/reject", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reject eve status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email: "eve@fairy.test", Password: "EvePassword123!",
	})
	if resp.StatusCode != http.StatusForbidden || decodeEnvelope[any](t, raw).Error.Code != protocol.ErrAccountRejected {
		t.Fatalf("expected 403 ERR_ACCOUNT_REJECTED for Eve, got status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Dave logs in; with only a disabled default model configured, sending a message returns 400 ERR_MODEL_DISABLED.
	_, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email: "dave@fairy.test", Password: "DavePassword123!",
	})
	daveAuth := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", daveAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list dave bots status=%d body=%s", resp.StatusCode, string(raw))
	}
	daveBots := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data.Bots
	if len(daveBots) != 1 {
		t.Fatalf("expected 1 default bot for dave, got %d", len(daveBots))
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+daveBots[0].ID+"/messages", daveAuth.AccessToken, protocol.SendMessageRequest{
		Content: "Hello without enabled default model",
	})
	if resp.StatusCode != http.StatusBadRequest || decodeEnvelope[any](t, raw).Error.Code != protocol.ErrModelDisabled {
		t.Fatalf("expected 400 ERR_MODEL_DISABLED, got status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Owner creates a private bot; Dave must not be able to read, update, or delete it.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots", ownerAuth.AccessToken, protocol.CreateBotRequest{
		Name: "Owner Secret Bot",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create owner bot status=%d body=%s", resp.StatusCode, string(raw))
	}
	ownerBotID := decodeEnvelope[protocol.BotDTO](t, raw).Data.ID

	for _, tc := range []struct {
		method string
		body   any
	}{
		{http.MethodGet, nil},
		{http.MethodPatch, protocol.UpdateBotRequest{Name: newStringPtr("Hijacked")}},
		{http.MethodDelete, nil},
	} {
		resp, raw = env.doJSON(t, tc.method, "/v1/bots/"+ownerBotID, daveAuth.AccessToken, tc.body)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("cross-user %s bot expected 404, got %d (%s)", tc.method, resp.StatusCode, string(raw))
		}
	}
}

func TestE2E_UsagePeriodBucketing_TodayThisMonthAllTime(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)
	ownerID := ownerAuth.User.ID
	ctx := context.Background()

	now := time.Now().UTC()
	earlierThisMonth := time.Date(now.Year(), now.Month(), 1, 0, 1, 0, 0, time.UTC)
	if now.Day() == 1 {
		earlierThisMonth = now
	}
	lastYear := now.AddDate(-1, 0, 0)

	snap := &usage.PriceSnapshot{InputMicros: 1_000_000, OutputMicros: 2_000_000}

	// Today: 1000 in => 1000 micros
	if _, err := env.app.UsageSvc.RecordUsage(ctx, usage.RecordInput{
		UserID: ownerID, CallType: protocol.CallTypeChatMain, InputTokens: 1000, PriceSnapshot: snap, CreatedAt: now,
	}); err != nil {
		t.Fatalf("record today: %v", err)
	}
	// Earlier this month (or today if day==1): 2000 in => 2000 micros
	if _, err := env.app.UsageSvc.RecordUsage(ctx, usage.RecordInput{
		UserID: ownerID, CallType: protocol.CallTypeContextCompact, InputTokens: 2000, PriceSnapshot: snap, CreatedAt: earlierThisMonth,
	}); err != nil {
		t.Fatalf("record month: %v", err)
	}
	// Last year: 5000 in => 5000 micros
	if _, err := env.app.UsageSvc.RecordUsage(ctx, usage.RecordInput{
		UserID: ownerID, CallType: protocol.CallTypeMemoryEmbedding, InputTokens: 5000, PriceSnapshot: snap, CreatedAt: lastYear,
	}); err != nil {
		t.Fatalf("record last year: %v", err)
	}

	resp, raw := env.doJSON(t, http.MethodGet, "/v1/usage/me", ownerAuth.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/usage/me status=%d body=%s", resp.StatusCode, string(raw))
	}
	u := decodeEnvelope[protocol.UserUsageResponse](t, raw).Data
	if u.AllTime.Total.CostUSDMicros != 8000 {
		t.Fatalf("all_time cost=%d, want 8000", u.AllTime.Total.CostUSDMicros)
	}
	if u.ThisMonth.Total.CostUSDMicros != 3000 {
		t.Fatalf("this_month cost=%d, want 3000", u.ThisMonth.Total.CostUSDMicros)
	}
	if now.Day() > 1 && u.Today.Total.CostUSDMicros != 1000 {
		t.Fatalf("today cost=%d, want 1000", u.Today.Total.CostUSDMicros)
	}
}

func newStringPtr(s string) *string { return &s }
