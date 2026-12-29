package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestMemoryStore_V30PushTokensLifecycleAndIsolation(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	userA, err := st.CreateUser(ctx, User{Email: "a@example.com", PasswordHash: "x", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	if err != nil {
		t.Fatalf("create userA: %v", err)
	}
	userB, err := st.CreateUser(ctx, User{Email: "b@example.com", PasswordHash: "x", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	if err != nil {
		t.Fatalf("create userB: %v", err)
	}

	exp := time.Now().UTC().Add(24 * time.Hour)
	sessA1, _ := st.CreateSession(ctx, UserSession{UserID: userA.ID, RefreshTokenHash: "h-a1", DeviceID: "iphone-a", Platform: protocol.PlatformIOS, ExpiresAt: exp})
	sessA2, _ := st.CreateSession(ctx, UserSession{UserID: userA.ID, RefreshTokenHash: "h-a2", DeviceID: "ipad-a", Platform: protocol.PlatformIOS, ExpiresAt: exp})
	sessB1, _ := st.CreateSession(ctx, UserSession{UserID: userB.ID, RefreshTokenHash: "h-b1", DeviceID: "iphone-a", Platform: protocol.PlatformIOS, ExpiresAt: exp})

	// Multi-device coexistence for userA
	tok1 := strings.Repeat("a", 64)
	tok2 := strings.Repeat("b", 64)
	if _, err := st.UpsertPushToken(ctx, UserPushToken{
		UserID: userA.ID, SessionID: sessA1.ID, DeviceID: sessA1.DeviceID,
		Platform: "ios", Environment: "production", PushToken: tok1, BundleID: "com.fairy.app",
		QuietHoursEnabled: true, QuietStartHour: 23, QuietEndHour: 8, Timezone: "Asia/Shanghai",
	}); err != nil {
		t.Fatalf("upsert tok1: %v", err)
	}
	if _, err := st.UpsertPushToken(ctx, UserPushToken{
		UserID: userA.ID, SessionID: sessA2.ID, DeviceID: sessA2.DeviceID,
		Platform: "ios", Environment: "sandbox", PushToken: tok2, BundleID: "com.fairy.app",
		Timezone: "UTC",
	}); err != nil {
		t.Fatalf("upsert tok2: %v", err)
	}

	gotA, err := st.ListActivePushTokensByUserID(ctx, userA.ID)
	if err != nil || len(gotA) != 2 {
		t.Fatalf("ListActivePushTokensByUserID(A) = %d, %v; want 2", len(gotA), err)
	}

	// Token rotation on same session removes old token
	tok1Rotated := strings.Repeat("c", 64)
	if _, err := st.UpsertPushToken(ctx, UserPushToken{
		UserID: userA.ID, SessionID: sessA1.ID, DeviceID: sessA1.DeviceID,
		Platform: "ios", Environment: "production", PushToken: tok1Rotated, BundleID: "com.fairy.app",
	}); err != nil {
		t.Fatalf("upsert tok1Rotated: %v", err)
	}
	gotA, _ = st.ListActivePushTokensByUserID(ctx, userA.ID)
	if len(gotA) != 2 {
		t.Fatalf("expected 2 tokens after rotation, got %d", len(gotA))
	}
	for _, tk := range gotA {
		if tk.PushToken == tok1 {
			t.Fatalf("stale rotated token %s should have been cleared", tok1)
		}
	}

	// Cross-user delete must not delete another user's token
	deleted, err := st.DeletePushTokenForUser(ctx, userB.ID, "ios", tok1Rotated)
	if err != nil || deleted != 0 {
		t.Fatalf("cross-user delete = (%d, %v), want (0, nil)", deleted, err)
	}

	// Cross-account rebind on same physical device transfers ownership atomically
	if _, err := st.UpsertPushToken(ctx, UserPushToken{
		UserID: userB.ID, SessionID: sessB1.ID, DeviceID: sessB1.DeviceID,
		Platform: "ios", Environment: "production", PushToken: tok1Rotated, BundleID: "com.fairy.app",
	}); err != nil {
		t.Fatalf("rebind tok1Rotated to userB: %v", err)
	}
	gotA, _ = st.ListActivePushTokensByUserID(ctx, userA.ID)
	gotB, _ := st.ListActivePushTokensByUserID(ctx, userB.ID)
	if len(gotA) != 1 || gotA[0].PushToken != tok2 {
		t.Fatalf("userA tokens after rebind = %+v, want only tok2", gotA)
	}
	if len(gotB) != 1 || gotB[0].PushToken != tok1Rotated {
		t.Fatalf("userB tokens after rebind = %+v, want tok1Rotated", gotB)
	}

	// Defense-in-depth: revoked session is filtered out even before physical delete
	if err := st.RevokeSessionByID(ctx, sessB1.ID); err != nil {
		t.Fatalf("revoke sessB1: %v", err)
	}
	gotB, _ = st.ListActivePushTokensByUserID(ctx, userB.ID)
	if len(gotB) != 0 {
		t.Fatalf("expected revoked session token to be excluded, got %+v", gotB)
	}

	// DeletePushTokensByUserExceptSession preserves kept session
	sessA3, _ := st.CreateSession(ctx, UserSession{UserID: userA.ID, RefreshTokenHash: "h-a3", DeviceID: "iphone-a3", Platform: protocol.PlatformIOS, ExpiresAt: exp})
	tok3 := strings.Repeat("d", 64)
	_, _ = st.UpsertPushToken(ctx, UserPushToken{UserID: userA.ID, SessionID: sessA3.ID, Platform: "ios", PushToken: tok3})
	if n, err := st.DeletePushTokensByUserExceptSession(ctx, userA.ID, sessA2.ID); err != nil || n != 1 {
		t.Fatalf("DeletePushTokensByUserExceptSession = (%d, %v), want (1, nil)", n, err)
	}
	gotA, _ = st.ListActivePushTokensByUserID(ctx, userA.ID)
	if len(gotA) != 1 || gotA[0].SessionID != sessA2.ID {
		t.Fatalf("remaining userA tokens = %+v, want only sessA2", gotA)
	}

	// CountTotalUnreadByUser matches Bot.ToDTO formula
	b1, _ := st.CreateBot(ctx, Bot{UserID: userA.ID, Name: "B1"})
	b2, _ := st.CreateBot(ctx, Bot{UserID: userA.ID, Name: "B2"})
	st.state.bots[b1.ID] = func(b Bot) Bot {
		b.LastMessageSeq = 10
		b.LastReadSeq = 6
		b.UnreadSystemEventCount = 1 // unread = 3
		return b
	}(st.state.bots[b1.ID])
	st.state.bots[b2.ID] = func(b Bot) Bot {
		b.LastMessageSeq = 5
		b.LastReadSeq = 8 // clamped to 0
		return b
	}(st.state.bots[b2.ID])
	unread, err := st.CountTotalUnreadByUser(ctx, userA.ID)
	if err != nil || unread != 3 {
		t.Fatalf("CountTotalUnreadByUser = (%d, %v), want (3, nil)", unread, err)
	}

	// ToolApproval.ToDTO exposes target_device_name from UIMeta
	dto := ToolApproval{
		ID:     "ap-1",
		UIMeta: map[string]any{"target_device_name": "MacBook Pro"},
	}.ToDTO()
	if dto.TargetDeviceName != "MacBook Pro" {
		t.Fatalf("TargetDeviceName = %q, want MacBook Pro", dto.TargetDeviceName)
	}
}

func TestPostgresV30SQLContracts(t *testing.T) {
	raw, err := os.ReadFile("postgres_v30.go")
	if err != nil {
		t.Fatalf("read postgres_v30.go: %v", err)
	}
	src := string(raw)
	required := []string{
		"ON CONFLICT (platform, push_token) DO UPDATE SET",
		"INNER JOIN user_sessions s ON s.id = t.session_id",
		"INNER JOIN users u ON u.id = t.user_id",
		"s.revoked_at IS NULL",
		"s.expires_at > now()",
		"u.status = 'active'",
		"GREATEST(0, last_message_seq - last_read_seq - unread_system_event_count)",
	}
	for _, needle := range required {
		if !strings.Contains(src, needle) {
			t.Errorf("postgres_v30.go missing expected SQL contract: %s", needle)
		}
	}

	rawV22, err := os.ReadFile("postgres_v22.go")
	if err != nil {
		t.Fatalf("read postgres_v22.go: %v", err)
	}
	for _, needle := range []string{"client_platform", "mobile_redirect_uri"} {
		if !strings.Contains(string(rawV22), needle) {
			t.Errorf("postgres_v22.go missing expected oauth_states column: %s", needle)
		}
	}
}
