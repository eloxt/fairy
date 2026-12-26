package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/eloxt/fairy/shared/protocol"
)

// TestSQLiteLegacyCachedBotsMigratesIsDefaultColumnWithoutDataLoss verifies that opening a
// pre-existing SQLite cache lacking the cached_bots.is_default column idempotently adds it,
// backfills is_default from existing JSON payloads, and preserves all cached bots.
func TestSQLiteLegacyCachedBotsMigratesIsDefaultColumnWithoutDataLoss(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy_cache.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open legacy db: %v", err)
	}

	// Create pre-migration cached_bots table WITHOUT is_default column.
	_, err = rawDB.Exec(`
		CREATE TABLE cached_bots (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			is_pinned INTEGER NOT NULL DEFAULT 0,
			last_message_at INTEGER NOT NULL DEFAULT 0,
			avatar_icon TEXT NOT NULL DEFAULT 'spark',
			avatar_color TEXT NOT NULL DEFAULT 'emerald',
			section_id TEXT,
			sort_order INTEGER NOT NULL DEFAULT 0,
			pinned_order INTEGER NOT NULL DEFAULT 0,
			payload TEXT NOT NULL,
			PRIMARY KEY (user_id, bot_id)
		);
	`)
	if err != nil {
		t.Fatalf("create legacy cached_bots: %v", err)
	}

	now := time.Now().UTC()
	fairy := protocol.BotDTO{
		ID:          "bot-fairy",
		UserID:      "u-legacy",
		Name:        "Fairy",
		AvatarIcon:  "spark",
		AvatarColor: "emerald",
		IsPinned:    true,
		IsDefault:   true,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	custom := protocol.BotDTO{
		ID:          "bot-custom",
		UserID:      "u-legacy",
		Name:        "研发助手",
		AvatarIcon:  "terminal",
		AvatarColor: "sky",
		IsPinned:    false,
		IsDefault:   false,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	fairyJSON, _ := json.Marshal(fairy)
	customJSON, _ := json.Marshal(custom)

	if _, err := rawDB.Exec(
		`INSERT INTO cached_bots(user_id, bot_id, is_pinned, last_message_at, avatar_icon, avatar_color, sort_order, pinned_order, payload) VALUES(?, ?, 1, ?, 'spark', 'emerald', 0, 0, ?)`,
		"u-legacy", fairy.ID, now.UnixNano(), string(fairyJSON),
	); err != nil {
		t.Fatalf("insert legacy fairy: %v", err)
	}
	if _, err := rawDB.Exec(
		`INSERT INTO cached_bots(user_id, bot_id, is_pinned, last_message_at, avatar_icon, avatar_color, sort_order, pinned_order, payload) VALUES(?, ?, 0, ?, 'terminal', 'sky', 10, 0, ?)`,
		"u-legacy", custom.ID, now.UnixNano(), string(customJSON),
	); err != nil {
		t.Fatalf("insert legacy custom: %v", err)
	}
	_ = rawDB.Close()

	// Re-open with OpenLocalStore -> must migrate cleanly without losing rows.
	st, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore migrate legacy db: %v", err)
	}
	defer st.Close()

	// Verify column exists and was backfilled accurately.
	var fairyCol, customCol int
	if err := st.db.QueryRow(`SELECT is_default FROM cached_bots WHERE user_id = ? AND bot_id = ?`, "u-legacy", fairy.ID).Scan(&fairyCol); err != nil {
		t.Fatalf("select backfilled fairy is_default: %v", err)
	}
	if err := st.db.QueryRow(`SELECT is_default FROM cached_bots WHERE user_id = ? AND bot_id = ?`, "u-legacy", custom.ID).Scan(&customCol); err != nil {
		t.Fatalf("select backfilled custom is_default: %v", err)
	}
	if fairyCol != 1 || customCol != 0 {
		t.Fatalf("expected backfilled is_default=(1, 0), got (%d, %d)", fairyCol, customCol)
	}

	bots, err := st.ListBots("u-legacy")
	if err != nil || len(bots) != 2 {
		t.Fatalf("expected 2 preserved bots after migration, got len=%d err=%v", len(bots), err)
	}
	byID := map[string]protocol.BotDTO{}
	for _, b := range bots {
		byID[b.ID] = b
	}
	if !byID[fairy.ID].IsDefault || byID[custom.ID].IsDefault {
		t.Fatalf("unexpected IsDefault values after migration: fairy=%+v custom=%+v", byID[fairy.ID], byID[custom.ID])
	}

	// Second open must remain idempotent.
	_ = st.Close()
	st2, err := OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("second OpenLocalStore must be idempotent: %v", err)
	}
	defer st2.Close()
}

// TestAppState_DeleteBotRejectsDefaultBotWithoutNetworkCall verifies defense-in-depth
// client-side interception for protected default Fairy bots.
func TestAppState_DeleteBotRejectsDefaultBotWithoutNetworkCall(t *testing.T) {
	var httpCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "guard.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()

	sec := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-guard", sec, srv.Client())
	app := NewAppState(st, client, sec)
	defer app.Shutdown()

	now := time.Now().UTC()
	fairy := protocol.BotDTO{
		ID:          "bot-fairy",
		UserID:      "u1",
		Name:        "Fairy",
		AvatarIcon:  "spark",
		AvatarColor: "emerald",
		IsPinned:    true,
		IsDefault:   true,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	app.SetCurrentUser(&protocol.UserDTO{ID: "u1", Status: protocol.UserStatusActive})
	app.SetBots([]protocol.BotDTO{fairy})
	_ = st.UpsertBot("u1", fairy)

	err = app.DeleteBot(context.Background(), fairy.ID)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != protocol.ErrDefaultBotProtected || apiErr.StatusCode != http.StatusForbidden {
		t.Fatalf("expected local 403 ERR_DEFAULT_BOT_PROTECTED, got %v", err)
	}
	if httpCalls.Load() != 0 {
		t.Fatalf("expected 0 HTTP delete calls for default Fairy, got %d", httpCalls.Load())
	}
	if len(app.Bots.Peek()) != 1 || app.Bots.Peek()[0].ID != fairy.ID {
		t.Fatalf("default Fairy must remain in app.Bots, got %+v", app.Bots.Peek())
	}
}
