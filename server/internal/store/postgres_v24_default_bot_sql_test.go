package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

// TestPostgresDefaultFairyBotSQLInvariants audits migration 0012_default_fairy_bot.sql
// and PostgresStore EnsureDefaultBot / DeleteBotIsolated SQL guards.
func TestPostgresDefaultFairyBotSQLInvariants(t *testing.T) {
	rawMig, err := os.ReadFile(filepath.Join("..", "..", "migrations", "0012_default_fairy_bot.sql"))
	if err != nil {
		t.Fatalf("read 0012_default_fairy_bot.sql: %v", err)
	}
	migSQL := string(rawMig)
	if strings.Contains(strings.ToUpper(migSQL), "CREATE EXTENSION") {
		t.Fatalf("0012_default_fairy_bot.sql must not introduce any CREATE EXTENSION statements")
	}
	for _, needle := range []string{
		"ADD COLUMN IF NOT EXISTS is_default BOOLEAN NOT NULL DEFAULT FALSE",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_user_default",
		"ON bots (user_id)",
		"WHERE is_default = TRUE AND deleted_at IS NULL",
		"SELECT DISTINCT ON (b.user_id) b.id",
		"LOWER(BTRIM(b.name)) = 'fairy'",
		"ORDER BY b.user_id, b.created_at ASC, b.id ASC",
		"'Fairy', 'spark', 'emerald'",
		"allow_client_tools",
		"ON CONFLICT DO NOTHING",
	} {
		if !strings.Contains(migSQL, needle) {
			t.Errorf("0012_default_fairy_bot.sql missing required SQL invariant: %s", needle)
		}
	}

	rawPG, err := os.ReadFile(filepath.Join(".", "postgres.go"))
	if err != nil {
		t.Fatalf("read postgres.go: %v", err)
	}
	pgSrc := string(rawPG)
	for _, needle := range []string{
		"LOWER(BTRIM(name)) = 'fairy'",
		"SET is_default = true, updated_at = now()",
		"isUniqueViolation(promoErr)",
		"ON CONFLICT DO NOTHING",
		"SELECT is_default FROM bots WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL",
		"return ErrDefaultBotProtected",
		"AND is_default = false",
	} {
		if !strings.Contains(pgSrc, needle) {
			t.Errorf("postgres.go missing required default-bot SQL invariant: %s", needle)
		}
	}
}

// TestMemoryStoreDefaultFairyBotIdempotencyPromotionAndProtection verifies:
// 1. Concurrent EnsureDefaultBot calls produce strictly 1 protected default Fairy (spark/emerald).
// 2. Existing users with a non-default 'Fairy' bot have their earliest active 'Fairy' promoted
//    without duplication while preserving user customizations.
// 3. DeleteBotIsolated refuses deleting any is_default=true bot with ErrDefaultBotProtected.
func TestMemoryStoreDefaultFairyBotIdempotencyPromotionAndProtection(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	// 1. Concurrent idempotency for a brand-new user.
	freshUser := uuid.NewString()
	const workers = 16
	ids := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			b, _, err := st.EnsureDefaultBot(ctx, freshUser, nil)
			ids[idx] = b.ID
			errs[idx] = err
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d EnsureDefaultBot failed: %v", i, errs[i])
		}
		if ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("concurrent EnsureDefaultBot produced inconsistent IDs: %v", ids)
		}
	}
	bots, err := st.ListBots(ctx, freshUser, "")
	if err != nil || len(bots) != 1 {
		t.Fatalf("expected strictly 1 Fairy bot, got len=%d err=%v", len(bots), err)
	}
	if !bots[0].IsDefault || bots[0].Name != "Fairy" || bots[0].Avatar != protocol.DefaultBotAvatarIcon || bots[0].AvatarColor != protocol.DefaultBotAvatarColor || !bots[0].IsPinned {
		t.Fatalf("unexpected default Fairy properties: %+v", bots[0])
	}

	// Store-layer delete protection must reject deleting default Fairy AND preserve its messages.
	if _, err := st.CreateMessage(ctx, Message{
		BotID:   bots[0].ID,
		UserID:  freshUser,
		Role:    protocol.MessageRoleUser,
		Content: "keep me",
		Status:  protocol.MessageStatusCompleted,
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	if err := st.DeleteBotIsolated(ctx, freshUser, bots[0].ID); !errors.Is(err, ErrDefaultBotProtected) {
		t.Fatalf("expected ErrDefaultBotProtected from DeleteBotIsolated, got %v", err)
	}
	stillThere, err := st.GetBotByID(ctx, freshUser, bots[0].ID)
	if err != nil || stillThere.ID != bots[0].ID {
		t.Fatalf("default Fairy must remain intact after rejected delete: %+v err=%v", stillThere, err)
	}
	msgs, _, _, err := st.ListMessages(ctx, MessageListFilter{UserID: freshUser, BotID: bots[0].ID, Limit: 10})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("default Fairy messages must remain intact after rejected delete: len=%d err=%v", len(msgs), err)
	}

	// 2. Legacy user with existing non-default "Fairy" (custom avatar/color) + newer "fairy".
	// EnsureDefaultBot must promote the earliest one in place without creating duplicates.
	legacyUser := uuid.NewString()
	older, err := st.CreateBot(ctx, Bot{
		ID:          "00000000-0000-0000-0000-000000000010",
		UserID:      legacyUser,
		Name:        "Fairy",
		Avatar:      "terminal",
		AvatarColor: "sky",
		IsPinned:    false,
		IsDefault:   false,
	})
	if err != nil {
		t.Fatalf("CreateBot older Fairy: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	_, err = st.CreateBot(ctx, Bot{
		ID:          "00000000-0000-0000-0000-000000000020",
		UserID:      legacyUser,
		Name:        "fairy",
		Avatar:      "book",
		AvatarColor: "amber",
		IsPinned:    false,
		IsDefault:   false,
	})
	if err != nil {
		t.Fatalf("CreateBot newer fairy: %v", err)
	}

	promoted, changed, err := st.EnsureDefaultBot(ctx, legacyUser, nil)
	if err != nil || !changed {
		t.Fatalf("EnsureDefaultBot promote legacy Fairy: changed=%v err=%v", changed, err)
	}
	if promoted.ID != older.ID || !promoted.IsDefault || promoted.Avatar != "terminal" || promoted.AvatarColor != "sky" {
		t.Fatalf("expected earliest legacy Fairy promoted preserving customizations, got %+v", promoted)
	}
	legacyBots, err := st.ListBots(ctx, legacyUser, "")
	if err != nil || len(legacyBots) != 2 {
		t.Fatalf("must not duplicate Fairy on promotion, got %d bots: %+v", len(legacyBots), legacyBots)
	}

	// Second call is a strict no-op.
	again, changedAgain, err := st.EnsureDefaultBot(ctx, legacyUser, nil)
	if err != nil || changedAgain || again.ID != older.ID {
		t.Fatalf("second EnsureDefaultBot should be no-op: id=%s changed=%v err=%v", again.ID, changedAgain, err)
	}

	// Custom (non-default) bot can still be deleted cleanly.
	if err := st.DeleteBotIsolated(ctx, legacyUser, "00000000-0000-0000-0000-000000000020"); err != nil {
		t.Fatalf("expected non-default bot deletable, got %v", err)
	}
	if err := st.DeleteBotIsolated(ctx, legacyUser, older.ID); !errors.Is(err, ErrDefaultBotProtected) {
		t.Fatalf("promoted default Fairy must not be deletable, got %v", err)
	}
}
