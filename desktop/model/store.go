package model

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"github.com/eloxt/fairy/desktop/quickchat"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// DefaultServerURL is the fixed production Fairy server endpoint (PRD v1.8 / V4.7).
	DefaultServerURL = "https://fairy.eloxt.cn"
	// ServerURLEnvVar optionally overrides DefaultServerURL for local development/preview.
	ServerURLEnvVar = "FAIRY_SERVER_URL"
)

// NormalizeServerURL validates and normalizes a Fairy server base URL (http/https with host, no trailing slash).
func NormalizeServerURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	u.Scheme = scheme
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), true
}

// ResolveServerURL enforces the PRD v1.8 / V4.7 server URL precedence:
// CLI flag (--server) > environment variable (FAIRY_SERVER_URL) > DefaultServerURL (https://fairy.eloxt.cn).
// Legacy SQLite server_url entries are intentionally never used to override the default endpoint.
func ResolveServerURL(flagValue, envValue string) string {
	if norm, ok := NormalizeServerURL(flagValue); ok {
		return norm
	}
	if norm, ok := NormalizeServerURL(envValue); ok {
		return norm
	}
	return DefaultServerURL
}

// LocalDraft stores an unsent composer draft per (user_id, bot_id).
type LocalDraft struct {
	Content            string
	ReplyToMessageID   string
	PendingAttachments []protocol.AttachmentDTO
	UpdatedAt          time.Time
}

const (
	DefaultSidebarWidth             float32 = 260
	MinSidebarWidth                 float32 = 200
	MaxSidebarWidth                 float32 = 360
	CompactSidebarWidth             float32 = 92
	SidebarCompactCollapseThreshold float32 = 156
	SidebarCompactExpandThreshold   float32 = 138

	DefaultInspectorWidth float32 = 282
	MinInspectorWidth     float32 = 264
	MaxInspectorWidth     float32 = 420
	MinChatCanvasWidth    float32 = 420
)

// ClampSidebarWidth normalizes a persisted or dragged expanded sidebar width into [200, 360].
// Non-positive or NaN values fall back to DefaultSidebarWidth (260).
func ClampSidebarWidth(w float32) float32 {
	if math.IsNaN(float64(w)) || math.IsInf(float64(w), 0) || w <= 0 {
		return DefaultSidebarWidth
	}
	r := float32(math.Round(float64(w)))
	if r < MinSidebarWidth {
		return MinSidebarWidth
	}
	if r > MaxSidebarWidth {
		return MaxSidebarWidth
	}
	return r
}

// ClampInspectorWidth normalizes a persisted or dragged right Inspector width into [248, 420].
// Non-positive or NaN values fall back to DefaultInspectorWidth (282).
func ClampInspectorWidth(w float32) float32 {
	if math.IsNaN(float64(w)) || math.IsInf(float64(w), 0) || w <= 0 {
		return DefaultInspectorWidth
	}
	r := float32(math.Round(float64(w)))
	if r < MinInspectorWidth {
		return MinInspectorWidth
	}
	if r > MaxInspectorWidth {
		return MaxInspectorWidth
	}
	return r
}

// EffectiveMaxInspectorWidth computes the maximum Inspector width that preserves
// at least MinChatCanvasWidth (420px) for the center conversation canvas.
func EffectiveMaxInspectorWidth(windowWidth, leftSidebarWidth float32) float32 {
	if windowWidth <= 0 {
		return MaxInspectorWidth
	}
	avail := windowWidth - leftSidebarWidth - MinChatCanvasWidth
	if avail < MinInspectorWidth {
		return MinInspectorWidth
	}
	if avail > MaxInspectorWidth {
		return MaxInspectorWidth
	}
	return float32(math.Floor(float64(avail)))
}

// ClampInspectorWidthForWindow clamps w into [248, EffectiveMaxInspectorWidth(windowWidth, leftSidebarWidth)].
func ClampInspectorWidthForWindow(w, windowWidth, leftSidebarWidth float32) float32 {
	clamped := ClampInspectorWidth(w)
	effMax := EffectiveMaxInspectorWidth(windowWidth, leftSidebarWidth)
	if clamped > effMax {
		return effMax
	}
	return clamped
}

// LocalPrefs holds non-sensitive desktop preferences persisted locally.
type LocalPrefs struct {
	ServerURL           string
	LastUserID          string
	DeviceID            string
	GlobalShortcut      string
	QuickChatShortcut   string
	AutoUpdate          bool
	Appearance          string   // "auto" | "light" | "dark"
	UILanguage          string   // "system" | "zh-CN" | "en"
	SidebarWidth        float32  // 180..340, default 240 (expanded width)
	SidebarCompact      bool     // 88px icon-only rail mode, default false
	InspectorWidth      float32  // 248..420, default 282
	CollapsedSectionIDs []string // locally remembered collapsed section IDs
	QuietHoursEnabled    bool     // V2.5-A local quiet hours (default false)
	QuietHoursStart      int      // 0..23, default 23 (23:00)
	QuietHoursEnd        int      // 0..23, default 8 (08:00)
	SkippedUpdateVersion string   // V2.5-C skipped update semver (non-mandatory only)
	LastUpdateCheckAt    int64    // V2.5-C last update check unix timestamp
}

// LocalStore provides zero-cgo SQLite local caching isolated strictly by user_id.
// Enables <200ms cold-start hydration and offline read-only browsing.
type LocalStore struct {
	db *sql.DB
}

func OpenLocalStore(dbPath string) (*LocalStore, error) {
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create sqlite dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single writer pool prevents SQLITE_BUSY under concurrent sync/stream goroutines.
	db.SetMaxOpenConns(1)

	s := &LocalStore{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *LocalStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *LocalStore) migrate() error {
	stmts := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA busy_timeout=5000;`,
		`CREATE TABLE IF NOT EXISTS meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS cached_users (
			user_id TEXT PRIMARY KEY,
			payload TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS cached_user_avatars (
			user_id TEXT PRIMARY KEY,
			avatar_url TEXT NOT NULL DEFAULT '',
			etag TEXT NOT NULL DEFAULT '',
			data BLOB NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS cached_connector_icons (
			app_id TEXT PRIMARY KEY,
			icon_url TEXT NOT NULL DEFAULT '',
			etag TEXT NOT NULL DEFAULT '',
			data BLOB NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS cached_attachment_thumbs (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL DEFAULT '',
			attachment_id TEXT NOT NULL,
			etag TEXT NOT NULL DEFAULT '',
			data BLOB NOT NULL,
			size_bytes INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (user_id, attachment_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_cached_att_thumbs_user_bot ON cached_attachment_thumbs (user_id, bot_id);`,
		`CREATE INDEX IF NOT EXISTS idx_cached_att_thumbs_lru ON cached_attachment_thumbs (user_id, updated_at ASC);`,
		`CREATE TABLE IF NOT EXISTS cached_models (
			model_id TEXT PRIMARY KEY,
			sort_order INTEGER NOT NULL DEFAULT 0,
			payload TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS cached_bot_sections (
			user_id TEXT NOT NULL,
			section_id TEXT NOT NULL,
			sort_order INTEGER NOT NULL DEFAULT 0,
			payload TEXT NOT NULL,
			PRIMARY KEY (user_id, section_id)
		);`,
		`CREATE TABLE IF NOT EXISTS cached_bots (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			is_pinned INTEGER NOT NULL DEFAULT 0,
			is_default INTEGER NOT NULL DEFAULT 0,
			last_message_at INTEGER NOT NULL DEFAULT 0,
			avatar_icon TEXT NOT NULL DEFAULT 'clover',
			avatar_color TEXT NOT NULL DEFAULT 'graphite',
			section_id TEXT,
			sort_order INTEGER NOT NULL DEFAULT 0,
			pinned_order INTEGER NOT NULL DEFAULT 0,
			payload TEXT NOT NULL,
			PRIMARY KEY (user_id, bot_id)
		);`,
		`CREATE TABLE IF NOT EXISTS cached_messages (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			message_id TEXT NOT NULL,
			seq INTEGER NOT NULL,
			status TEXT NOT NULL,
			parent_user_message_id TEXT NOT NULL DEFAULT '',
			run_id TEXT NOT NULL DEFAULT '',
			payload TEXT NOT NULL,
			PRIMARY KEY (user_id, message_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_cached_messages_bot_seq ON cached_messages (user_id, bot_id, seq);`,
		`CREATE TABLE IF NOT EXISTS cached_memories (
			user_id TEXT NOT NULL,
			memory_id TEXT NOT NULL,
			scope TEXT NOT NULL,
			bot_id TEXT NOT NULL DEFAULT '',
			payload TEXT NOT NULL,
			archived_reason TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (user_id, memory_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_cached_memories_scope ON cached_memories (user_id, scope, bot_id);`,
		`CREATE TABLE IF NOT EXISTS cached_blocklist (
			user_id TEXT NOT NULL,
			item_id TEXT NOT NULL,
			scope TEXT NOT NULL,
			bot_id TEXT NOT NULL DEFAULT '',
			payload TEXT NOT NULL,
			PRIMARY KEY (user_id, item_id)
		);`,
		`CREATE TABLE IF NOT EXISTS sync_cursors (
			user_id TEXT PRIMARY KEY,
			change_seq INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS drafts (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			content TEXT NOT NULL,
			reply_to_msg_id TEXT NOT NULL DEFAULT '',
			attachments_json TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (user_id, bot_id)
		);`,
		`CREATE TABLE IF NOT EXISTS cached_connections (
			user_id TEXT PRIMARY KEY,
			payload TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS cached_bot_connectors (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			payload TEXT NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (user_id, bot_id)
		);`,
		`CREATE TABLE IF NOT EXISTS cached_schedules (
			user_id TEXT NOT NULL,
			schedule_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			status TEXT NOT NULL,
			payload TEXT NOT NULL,
			silent_if_no_change INTEGER NOT NULL DEFAULT 0,
			last_check_status TEXT NOT NULL DEFAULT '',
			last_checked_at INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (user_id, schedule_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_cached_schedules_user_bot ON cached_schedules (user_id, bot_id, status);`,
		`CREATE TABLE IF NOT EXISTS cached_scheduled_sends (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			payload TEXT NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (user_id, bot_id)
		);`,
		`CREATE TABLE IF NOT EXISTS local_tool_settings (
			user_id TEXT PRIMARY KEY,
			payload TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS checklist_item_states (
			user_id TEXT NOT NULL,
			message_id TEXT NOT NULL,
			block_id TEXT NOT NULL,
			item_id TEXT NOT NULL,
			checked INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (user_id, message_id, block_id, item_id)
		);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("sqlite migrate: %w", err)
		}
	}
	if err := s.ensureCachedBotsAvatarColumns(); err != nil {
		return err
	}
	if err := s.ensureDraftsAttachmentColumn(); err != nil {
		return err
	}
	if err := s.ensureCachedSchedulesV25Columns(); err != nil {
		return err
	}
	if err := s.ensureCachedMemoriesV25Columns(); err != nil {
		return err
	}
	if err := s.ensureCachedMessagesV211Columns(); err != nil {
		return err
	}
	return nil
}

// ensureCachedMessagesV211Columns idempotently migrates pre-V2.11 local SQLite databases
// by adding parent_user_message_id and run_id columns plus a composite turn-lookup index.
func (s *LocalStore) ensureCachedMessagesV211Columns() error {
	rows, err := s.db.Query(`PRAGMA table_info(cached_messages)`)
	if err != nil {
		return fmt.Errorf("sqlite pragma table_info(cached_messages): %w", err)
	}
	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if scanErr := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("sqlite scan table_info(cached_messages): %w", scanErr)
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("sqlite table_info(cached_messages) rows: %w", err)
	}
	_ = rows.Close()

	if !cols["parent_user_message_id"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_messages ADD COLUMN parent_user_message_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("sqlite add cached_messages.parent_user_message_id: %w", err)
		}
	}
	if !cols["run_id"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_messages ADD COLUMN run_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("sqlite add cached_messages.run_id: %w", err)
		}
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_cached_messages_parent ON cached_messages (user_id, bot_id, parent_user_message_id, seq)`); err != nil {
		return fmt.Errorf("sqlite create idx_cached_messages_parent: %w", err)
	}
	return nil
}

// ensureCachedMemoriesV25Columns idempotently migrates pre-V2.5-A local SQLite databases
// by adding archived_reason to cached_memories for offline cold-memory attribution.
func (s *LocalStore) ensureCachedMemoriesV25Columns() error {
	rows, err := s.db.Query(`PRAGMA table_info(cached_memories)`)
	if err != nil {
		return fmt.Errorf("sqlite pragma table_info(cached_memories): %w", err)
	}
	hasCol := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if scanErr := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("sqlite scan table_info(cached_memories): %w", scanErr)
		}
		if strings.EqualFold(strings.TrimSpace(name), "archived_reason") {
			hasCol = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("sqlite table_info(cached_memories) rows: %w", err)
	}
	_ = rows.Close()
	if !hasCol {
		if _, err := s.db.Exec(`ALTER TABLE cached_memories ADD COLUMN archived_reason TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("sqlite add cached_memories.archived_reason: %w", err)
		}
	}
	return nil
}

// ensureCachedSchedulesV25Columns idempotently migrates pre-V2.5-A local SQLite databases
// by adding silent_if_no_change, last_check_status, and last_checked_at columns to cached_schedules.
func (s *LocalStore) ensureCachedSchedulesV25Columns() error {
	rows, err := s.db.Query(`PRAGMA table_info(cached_schedules)`)
	if err != nil {
		return fmt.Errorf("sqlite pragma table_info(cached_schedules): %w", err)
	}
	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if scanErr := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("sqlite scan table_info(cached_schedules): %w", scanErr)
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("sqlite table_info(cached_schedules) rows: %w", err)
	}
	_ = rows.Close()

	if !cols["silent_if_no_change"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_schedules ADD COLUMN silent_if_no_change INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("sqlite add cached_schedules.silent_if_no_change: %w", err)
		}
	}
	if !cols["last_check_status"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_schedules ADD COLUMN last_check_status TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("sqlite add cached_schedules.last_check_status: %w", err)
		}
	}
	if !cols["last_checked_at"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_schedules ADD COLUMN last_checked_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("sqlite add cached_schedules.last_checked_at: %w", err)
		}
	}
	return nil
}

func (s *LocalStore) ensureDraftsAttachmentColumn() error {
	rows, err := s.db.Query(`PRAGMA table_info(drafts)`)
	if err != nil {
		return fmt.Errorf("sqlite pragma table_info(drafts): %w", err)
	}
	hasCol := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if scanErr := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("sqlite scan table_info(drafts): %w", scanErr)
		}
		if strings.EqualFold(strings.TrimSpace(name), "attachments_json") {
			hasCol = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("sqlite table_info(drafts) rows: %w", err)
	}
	_ = rows.Close()
	if !hasCol {
		if _, err := s.db.Exec(`ALTER TABLE drafts ADD COLUMN attachments_json TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("sqlite add drafts.attachments_json: %w", err)
		}
	}
	return nil
}

// ensureCachedBotsAvatarColumns idempotently migrates pre-V4.4 local SQLite databases
// by checking PRAGMA table_info(cached_bots) and adding missing avatar_icon / avatar_color columns.
func (s *LocalStore) ensureCachedBotsAvatarColumns() error {
	rows, err := s.db.Query(`PRAGMA table_info(cached_bots)`)
	if err != nil {
		return fmt.Errorf("sqlite pragma table_info(cached_bots): %w", err)
	}
	cols := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if scanErr := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("sqlite scan table_info(cached_bots): %w", scanErr)
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("sqlite table_info(cached_bots) rows: %w", err)
	}
	_ = rows.Close()

	if !cols["avatar_icon"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_bots ADD COLUMN avatar_icon TEXT NOT NULL DEFAULT 'clover'`); err != nil {
			return fmt.Errorf("sqlite add cached_bots.avatar_icon: %w", err)
		}
	}
	if !cols["avatar_color"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_bots ADD COLUMN avatar_color TEXT NOT NULL DEFAULT 'graphite'`); err != nil {
			return fmt.Errorf("sqlite add cached_bots.avatar_color: %w", err)
		}
	}
	if !cols["section_id"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_bots ADD COLUMN section_id TEXT`); err != nil {
			return fmt.Errorf("sqlite add cached_bots.section_id: %w", err)
		}
	}
	if !cols["sort_order"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_bots ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("sqlite add cached_bots.sort_order: %w", err)
		}
	}
	if !cols["pinned_order"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_bots ADD COLUMN pinned_order INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("sqlite add cached_bots.pinned_order: %w", err)
		}
	}
	if !cols["is_default"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_bots ADD COLUMN is_default INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("sqlite add cached_bots.is_default: %w", err)
		}
		// Backfill is_default column from existing cached JSON payloads without losing any legacy cache rows.
		bRows, qErr := s.db.Query(`SELECT user_id, bot_id, payload FROM cached_bots`)
		if qErr != nil {
			return fmt.Errorf("sqlite backfill cached_bots.is_default query: %w", qErr)
		}
		type keyPair struct{ userID, botID string }
		var defaultKeys []keyPair
		for bRows.Next() {
			var uid, bid, raw string
			if scanErr := bRows.Scan(&uid, &bid, &raw); scanErr != nil {
				_ = bRows.Close()
				return fmt.Errorf("sqlite backfill cached_bots.is_default scan: %w", scanErr)
			}
			var b protocol.BotDTO
			if json.Unmarshal([]byte(raw), &b) == nil && b.IsDefault {
				defaultKeys = append(defaultKeys, keyPair{userID: uid, botID: bid})
			}
		}
		if rErr := bRows.Err(); rErr != nil {
			_ = bRows.Close()
			return fmt.Errorf("sqlite backfill cached_bots.is_default rows: %w", rErr)
		}
		_ = bRows.Close()
		for _, k := range defaultKeys {
			if _, uErr := s.db.Exec(`UPDATE cached_bots SET is_default = 1 WHERE user_id = ? AND bot_id = ?`, k.userID, k.botID); uErr != nil {
				return fmt.Errorf("sqlite backfill cached_bots.is_default update: %w", uErr)
			}
		}
	}
	return nil
}

func (s *LocalStore) getMeta(key string) (string, error) {
	val, _, err := s.getMetaWithPresence(key)
	return val, err
}

func (s *LocalStore) getMetaWithPresence(key string) (val string, exists bool, err error) {
	err = s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func (s *LocalStore) setMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *LocalStore) LoadPrefs() (LocalPrefs, error) {
	p := LocalPrefs{
		ServerURL:         DefaultServerURL,
		GlobalShortcut:    "CommandOrControl+Shift+F",
		QuickChatShortcut: quickchat.DefaultShortcutForPlatform(""),
		AutoUpdate:        true,
		Appearance:        "auto",
		UILanguage:        UILanguageSystem,
		SidebarWidth:      DefaultSidebarWidth,
		SidebarCompact:    false,
		InspectorWidth:    DefaultInspectorWidth,
		QuietHoursEnabled: false,
		QuietHoursStart:   DefaultQuietHoursStart,
		QuietHoursEnd:     DefaultQuietHoursEnd,
	}
	// V4.7: Do NOT read legacy server_url from SQLite meta so stale local test addresses
	// never hijack the production DefaultServerURL (https://fairy.eloxt.cn).
	readMeta := func(key string) (val string, exists bool, ok bool) {
		v, found, err := s.getMetaWithPresence(key)
		if err != nil {
			log.Printf("desktop/model: LoadPrefs read meta %q failed: %v", key, err)
			return "", false, false
		}
		return v, found, true
	}
	if v, _, ok := readMeta("last_user_id"); ok {
		p.LastUserID = strings.TrimSpace(v)
	}
	if v, _, ok := readMeta("device_id"); ok && strings.TrimSpace(v) != "" {
		p.DeviceID = strings.TrimSpace(v)
	} else {
		p.DeviceID = "desktop-" + uuid.NewString()
		if err := s.setMeta("device_id", p.DeviceID); err != nil {
			log.Printf("desktop/model: LoadPrefs persist device_id failed: %v", err)
		}
	}
	if v, exists, ok := readMeta("global_shortcut"); ok && exists {
		p.GlobalShortcut = strings.TrimSpace(v)
	}
	if v, exists, ok := readMeta("quickchat_shortcut"); ok && exists {
		p.QuickChatShortcut = strings.TrimSpace(v)
	}
	if v, _, ok := readMeta("auto_update"); ok && v != "" {
		p.AutoUpdate = v == "1" || strings.EqualFold(v, "true")
	}
	if v, _, ok := readMeta("appearance"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "light", "dark", "auto":
			p.Appearance = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if v, _, ok := readMeta("ui_language"); ok && strings.TrimSpace(v) != "" {
		p.UILanguage = NormalizeUILanguagePref(v)
	}
	if v, _, ok := readMeta("sidebar_width"); ok && strings.TrimSpace(v) != "" {
		if f, parseErr := strconv.ParseFloat(strings.TrimSpace(v), 32); parseErr == nil {
			p.SidebarWidth = ClampSidebarWidth(float32(f))
		}
	}
	if v, _, ok := readMeta("sidebar_compact"); ok && strings.TrimSpace(v) != "" {
		p.SidebarCompact = v == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	} else if legacy, _, ok := readMeta("sidebar_collapsed"); ok && strings.TrimSpace(legacy) != "" {
		// Smoothly migrate legacy V4.1 sidebar_collapsed=true into V4.2 88px icon-only rail mode.
		p.SidebarCompact = legacy == "1" || strings.EqualFold(strings.TrimSpace(legacy), "true")
	}
	if v, _, ok := readMeta("inspector_width"); ok && strings.TrimSpace(v) != "" {
		if f, parseErr := strconv.ParseFloat(strings.TrimSpace(v), 32); parseErr == nil {
			p.InspectorWidth = ClampInspectorWidth(float32(f))
		}
	}
	if v, _, ok := readMeta("collapsed_section_ids"); ok && strings.TrimSpace(v) != "" {
		var ids []string
		if json.Unmarshal([]byte(v), &ids) == nil {
			p.CollapsedSectionIDs = normalizeSectionIDList(ids)
		}
	}
	if v, _, ok := readMeta("quiet_hours_enabled"); ok && strings.TrimSpace(v) != "" {
		p.QuietHoursEnabled = v == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	}
	if v, _, ok := readMeta("quiet_hours_start"); ok && strings.TrimSpace(v) != "" {
		if n, parseErr := strconv.Atoi(strings.TrimSpace(v)); parseErr == nil {
			p.QuietHoursStart = NormalizeQuietHour(n, DefaultQuietHoursStart)
		}
	}
	if v, _, ok := readMeta("quiet_hours_end"); ok && strings.TrimSpace(v) != "" {
		if n, parseErr := strconv.Atoi(strings.TrimSpace(v)); parseErr == nil {
			p.QuietHoursEnd = NormalizeQuietHour(n, DefaultQuietHoursEnd)
		}
	}
	if v, _, ok := readMeta("skipped_update_version"); ok {
		p.SkippedUpdateVersion = strings.TrimSpace(v)
	}
	if v, _, ok := readMeta("last_update_check_at"); ok && strings.TrimSpace(v) != "" {
		if ts, parseErr := strconv.ParseInt(strings.TrimSpace(v), 10, 64); parseErr == nil && ts >= 0 {
			p.LastUpdateCheckAt = ts
		}
	}
	return p, nil
}

func normalizeSectionIDList(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	sort.Strings(out)
	return out
}

func (s *LocalStore) SavePrefs(p LocalPrefs) error {
	// V4.7: ServerURL is never persisted to SQLite (resolved strictly from --server > FAIRY_SERVER_URL > DefaultServerURL).
	if err := s.setMeta("last_user_id", strings.TrimSpace(p.LastUserID)); err != nil {
		return err
	}
	if strings.TrimSpace(p.DeviceID) != "" {
		if err := s.setMeta("device_id", strings.TrimSpace(p.DeviceID)); err != nil {
			return err
		}
	}
	if err := s.setMeta("global_shortcut", strings.TrimSpace(p.GlobalShortcut)); err != nil {
		return err
	}
	if err := s.setMeta("quickchat_shortcut", strings.TrimSpace(p.QuickChatShortcut)); err != nil {
		return err
	}
	au := "0"
	if p.AutoUpdate {
		au = "1"
	}
	if err := s.setMeta("auto_update", au); err != nil {
		return err
	}
	appMode := strings.ToLower(strings.TrimSpace(p.Appearance))
	if appMode != "light" && appMode != "dark" {
		appMode = "auto"
	}
	if err := s.setMeta("appearance", appMode); err != nil {
		return err
	}
	if err := s.setMeta("ui_language", NormalizeUILanguagePref(p.UILanguage)); err != nil {
		return err
	}
	sw := ClampSidebarWidth(p.SidebarWidth)
	if err := s.setMeta("sidebar_width", strconv.Itoa(int(sw))); err != nil {
		return err
	}
	sc := "0"
	if p.SidebarCompact {
		sc = "1"
	}
	if err := s.setMeta("sidebar_compact", sc); err != nil {
		return err
	}
	iw := ClampInspectorWidth(p.InspectorWidth)
	if err := s.setMeta("inspector_width", strconv.Itoa(int(iw))); err != nil {
		return err
	}
	collapsedJSON, err := json.Marshal(normalizeSectionIDList(p.CollapsedSectionIDs))
	if err != nil {
		return err
	}
	if err := s.setMeta("collapsed_section_ids", string(collapsedJSON)); err != nil {
		return err
	}
	qhEnabled := "0"
	if p.QuietHoursEnabled {
		qhEnabled = "1"
	}
	if err := s.setMeta("quiet_hours_enabled", qhEnabled); err != nil {
		return err
	}
	if err := s.setMeta("quiet_hours_start", strconv.Itoa(NormalizeQuietHour(p.QuietHoursStart, DefaultQuietHoursStart))); err != nil {
		return err
	}
	if err := s.setMeta("quiet_hours_end", strconv.Itoa(NormalizeQuietHour(p.QuietHoursEnd, DefaultQuietHoursEnd))); err != nil {
		return err
	}
	if err := s.setMeta("skipped_update_version", strings.TrimSpace(p.SkippedUpdateVersion)); err != nil {
		return err
	}
	if err := s.setMeta("last_update_check_at", strconv.FormatInt(p.LastUpdateCheckAt, 10)); err != nil {
		return err
	}
	return nil
}

func (s *LocalStore) SaveUser(u protocol.UserDTO) error {
	raw, err := json.Marshal(u)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO cached_users(user_id, payload, updated_at) VALUES(?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET payload=excluded.payload, updated_at=excluded.updated_at`,
		u.ID, string(raw), time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) LoadUser(userID string) (*protocol.UserDTO, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, nil
	}
	var raw string
	err := s.db.QueryRow(`SELECT payload FROM cached_users WHERE user_id = ?`, userID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var u protocol.UserDTO
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *LocalStore) SaveUserAvatar(userID, avatarURL, etag string, data []byte) error {
	if strings.TrimSpace(userID) == "" || len(data) == 0 {
		return nil
	}
	_, err := s.db.Exec(
		`INSERT INTO cached_user_avatars(user_id, avatar_url, etag, data, updated_at) VALUES(?, ?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET avatar_url=excluded.avatar_url, etag=excluded.etag, data=excluded.data, updated_at=excluded.updated_at`,
		userID, strings.TrimSpace(avatarURL), strings.TrimSpace(etag), data, time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) LoadUserAvatar(userID string) (avatarURL, etag string, data []byte, err error) {
	if strings.TrimSpace(userID) == "" {
		return "", "", nil, nil
	}
	err = s.db.QueryRow(`SELECT avatar_url, etag, data FROM cached_user_avatars WHERE user_id = ?`, userID).Scan(&avatarURL, &etag, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, nil
	}
	return avatarURL, etag, data, err
}

func (s *LocalStore) DeleteUserAvatar(userID string) error {
	if strings.TrimSpace(userID) == "" {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM cached_user_avatars WHERE user_id = ?`, userID)
	return err
}

func (s *LocalStore) SaveConnectorIcon(appID, iconURL, etag string, data []byte) error {
	if strings.TrimSpace(appID) == "" || len(data) == 0 {
		return nil
	}
	_, err := s.db.Exec(
		`INSERT INTO cached_connector_icons(app_id, icon_url, etag, data, updated_at) VALUES(?, ?, ?, ?, ?)
		 ON CONFLICT(app_id) DO UPDATE SET icon_url=excluded.icon_url, etag=excluded.etag, data=excluded.data, updated_at=excluded.updated_at`,
		strings.TrimSpace(appID), strings.TrimSpace(iconURL), strings.TrimSpace(etag), data, time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) LoadConnectorIcon(appID string) (iconURL, etag string, data []byte, err error) {
	if strings.TrimSpace(appID) == "" {
		return "", "", nil, nil
	}
	err = s.db.QueryRow(`SELECT icon_url, etag, data FROM cached_connector_icons WHERE app_id = ?`, strings.TrimSpace(appID)).Scan(&iconURL, &etag, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, nil
	}
	return iconURL, etag, data, err
}

func (s *LocalStore) DeleteConnectorIcon(appID string) error {
	if strings.TrimSpace(appID) == "" {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM cached_connector_icons WHERE app_id = ?`, strings.TrimSpace(appID))
	return err
}

func (s *LocalStore) ClearConnectorIcons() error {
	_, err := s.db.Exec(`DELETE FROM cached_connector_icons`)
	return err
}

const maxCachedAttachmentThumbTotalBytes int64 = 100 * 1024 * 1024 // 100 MiB LRU cap per user

func (s *LocalStore) SaveAttachmentThumb(userID, botID, attachmentID, etag string, data []byte) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(attachmentID) == "" || len(data) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().UnixNano()
	if _, err := tx.Exec(
		`INSERT INTO cached_attachment_thumbs(user_id, bot_id, attachment_id, etag, data, size_bytes, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, attachment_id) DO UPDATE SET bot_id=excluded.bot_id, etag=excluded.etag, data=excluded.data, size_bytes=excluded.size_bytes, updated_at=excluded.updated_at`,
		userID, strings.TrimSpace(botID), strings.TrimSpace(attachmentID), strings.TrimSpace(etag), data, len(data), now,
	); err != nil {
		return err
	}

	var total int64
	if err := tx.QueryRow(`SELECT COALESCE(SUM(size_bytes), 0) FROM cached_attachment_thumbs WHERE user_id = ?`, userID).Scan(&total); err == nil && total > maxCachedAttachmentThumbTotalBytes {
		rows, qErr := tx.Query(`SELECT attachment_id, size_bytes FROM cached_attachment_thumbs WHERE user_id = ? ORDER BY updated_at ASC`, userID)
		if qErr == nil {
			var toEvict []string
			for rows.Next() && total > maxCachedAttachmentThumbTotalBytes {
				var id string
				var sz int64
				if rows.Scan(&id, &sz) == nil {
					if id == attachmentID {
						continue
					}
					toEvict = append(toEvict, id)
					total -= sz
				}
			}
			_ = rows.Close()
			for _, id := range toEvict {
				_, _ = tx.Exec(`DELETE FROM cached_attachment_thumbs WHERE user_id = ? AND attachment_id = ?`, userID, id)
			}
		}
	}
	return tx.Commit()
}

func (s *LocalStore) LoadAttachmentThumb(userID, attachmentID string) (etag string, data []byte, err error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(attachmentID) == "" {
		return "", nil, nil
	}
	err = s.db.QueryRow(`SELECT etag, data FROM cached_attachment_thumbs WHERE user_id = ? AND attachment_id = ?`, userID, strings.TrimSpace(attachmentID)).Scan(&etag, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	return etag, data, err
}

func (s *LocalStore) DeleteAttachmentThumbsForBot(userID, botID string) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(botID) == "" {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM cached_attachment_thumbs WHERE user_id = ? AND bot_id = ?`, userID, botID)
	return err
}

func (s *LocalStore) ReplaceModels(models []protocol.ModelDTO) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cached_models`); err != nil {
		return err
	}
	for _, m := range models {
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO cached_models(model_id, sort_order, payload) VALUES(?, ?, ?)`, m.ID, m.SortOrder, string(raw)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LocalStore) ListModels() ([]protocol.ModelDTO, error) {
	rows, err := s.db.Query(`SELECT payload FROM cached_models ORDER BY sort_order ASC, model_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.ModelDTO
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var m protocol.ModelDTO
		if json.Unmarshal([]byte(raw), &m) == nil {
			out = append(out, m)
		}
	}
	return out, rows.Err()
}

func (s *LocalStore) ReplaceBotSections(userID string, sections []protocol.BotSectionDTO) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cached_bot_sections WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, sec := range sections {
		if err := upsertBotSectionTx(tx, userID, sec); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LocalStore) UpsertBotSection(userID string, sec protocol.BotSectionDTO) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := upsertBotSectionTx(tx, userID, sec); err != nil {
		return err
	}
	return tx.Commit()
}

func upsertBotSectionTx(tx *sql.Tx, userID string, sec protocol.BotSectionDTO) error {
	raw, err := json.Marshal(sec)
	if err != nil {
		return err
	}
	_, err = tx.Exec(
		`INSERT INTO cached_bot_sections(user_id, section_id, sort_order, payload) VALUES(?, ?, ?, ?)
		 ON CONFLICT(user_id, section_id) DO UPDATE SET sort_order=excluded.sort_order, payload=excluded.payload`,
		userID, sec.ID, sec.SortOrder, string(raw),
	)
	return err
}

// DeleteBotSection removes the cached section and clears section_id on all cached bots in that section
// without deleting any bot (PRD v1.6 safety invariant).
func (s *LocalStore) DeleteBotSection(userID, sectionID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cached_bot_sections WHERE user_id = ? AND section_id = ?`, userID, sectionID); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT payload FROM cached_bots WHERE user_id = ? AND section_id = ?`, userID, sectionID)
	if err != nil {
		return err
	}
	var affected []protocol.BotDTO
	for rows.Next() {
		var raw string
		if scanErr := rows.Scan(&raw); scanErr != nil {
			_ = rows.Close()
			return scanErr
		}
		var b protocol.BotDTO
		if json.Unmarshal([]byte(raw), &b) == nil && b.ID != "" {
			b.SectionID = nil
			affected = append(affected, b)
		}
	}
	_ = rows.Close()
	for _, b := range affected {
		if err := upsertBotTx(tx, userID, b); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE cached_bots SET section_id = NULL WHERE user_id = ? AND section_id = ?`, userID, sectionID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *LocalStore) ListBotSections(userID string) ([]protocol.BotSectionDTO, error) {
	rows, err := s.db.Query(`SELECT payload FROM cached_bot_sections WHERE user_id = ? ORDER BY sort_order ASC, section_id ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.BotSectionDTO
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var sec protocol.BotSectionDTO
		if json.Unmarshal([]byte(raw), &sec) == nil && sec.ID != "" {
			out = append(out, sec)
		}
	}
	sortBotSections(out)
	return out, rows.Err()
}

func sortBotSections(sections []protocol.BotSectionDTO) {
	sort.SliceStable(sections, func(i, j int) bool {
		if sections[i].SortOrder != sections[j].SortOrder {
			return sections[i].SortOrder < sections[j].SortOrder
		}
		if !sections[i].CreatedAt.Equal(sections[j].CreatedAt) {
			return sections[i].CreatedAt.Before(sections[j].CreatedAt)
		}
		return sections[i].ID < sections[j].ID
	})
}

func (s *LocalStore) ReplaceBots(userID string, bots []protocol.BotDTO) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cached_bots WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, b := range bots {
		if err := upsertBotTx(tx, userID, b); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LocalStore) UpsertBot(userID string, b protocol.BotDTO) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := upsertBotTx(tx, userID, b); err != nil {
		return err
	}
	return tx.Commit()
}

func normalizeBotDTO(b protocol.BotDTO) protocol.BotDTO {
	b.AvatarIcon = protocol.NormalizeBotAvatarIcon(b.AvatarIcon)
	b.AvatarColor = protocol.NormalizeBotAvatarColor(b.AvatarColor)
	return b
}

func upsertBotTx(tx *sql.Tx, userID string, b protocol.BotDTO) error {
	b = normalizeBotDTO(b)
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	pinned := 0
	if b.IsPinned {
		pinned = 1
	}
	isDefault := 0
	if b.IsDefault {
		isDefault = 1
	}
	var lastAt int64
	if b.LastMessageAt != nil {
		lastAt = b.LastMessageAt.UTC().UnixNano()
	} else {
		lastAt = b.UpdatedAt.UTC().UnixNano()
	}
	var secID sql.NullString
	if b.SectionID != nil && strings.TrimSpace(*b.SectionID) != "" {
		secID = sql.NullString{String: strings.TrimSpace(*b.SectionID), Valid: true}
	}
	_, err = tx.Exec(
		`INSERT INTO cached_bots(user_id, bot_id, is_pinned, is_default, last_message_at, avatar_icon, avatar_color, section_id, sort_order, pinned_order, payload) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, bot_id) DO UPDATE SET is_pinned=excluded.is_pinned, is_default=excluded.is_default, last_message_at=excluded.last_message_at, avatar_icon=excluded.avatar_icon, avatar_color=excluded.avatar_color, section_id=excluded.section_id, sort_order=excluded.sort_order, pinned_order=excluded.pinned_order, payload=excluded.payload`,
		userID, b.ID, pinned, isDefault, lastAt, b.AvatarIcon, b.AvatarColor, secID, b.SortOrder, b.PinnedOrder, string(raw),
	)
	return err
}

func (s *LocalStore) DeleteBot(userID, botID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cached_bots WHERE user_id = ? AND bot_id = ?`, userID, botID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM cached_messages WHERE user_id = ? AND bot_id = ?`, userID, botID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM cached_memories WHERE user_id = ? AND scope = 'bot' AND bot_id = ?`, userID, botID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM cached_blocklist WHERE user_id = ? AND scope = 'bot' AND bot_id = ?`, userID, botID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM drafts WHERE user_id = ? AND bot_id = ?`, userID, botID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM cached_attachment_thumbs WHERE user_id = ? AND bot_id = ?`, userID, botID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM cached_bot_connectors WHERE user_id = ? AND bot_id = ?`, userID, botID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM cached_schedules WHERE user_id = ? AND bot_id = ?`, userID, botID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM cached_scheduled_sends WHERE user_id = ? AND bot_id = ?`, userID, botID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *LocalStore) ListBots(userID string) ([]protocol.BotDTO, error) {
	rows, err := s.db.Query(`SELECT payload, is_default, avatar_icon, avatar_color, section_id, sort_order, pinned_order FROM cached_bots WHERE user_id = ? ORDER BY is_pinned DESC, pinned_order ASC, sort_order ASC, last_message_at DESC, bot_id ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.BotDTO
	for rows.Next() {
		var raw, colIcon, colColor string
		var colIsDefault int
		var colSecID sql.NullString
		var colSortOrder, colPinnedOrder int
		if err := rows.Scan(&raw, &colIsDefault, &colIcon, &colColor, &colSecID, &colSortOrder, &colPinnedOrder); err != nil {
			return nil, err
		}
		var b protocol.BotDTO
		if json.Unmarshal([]byte(raw), &b) == nil {
			if !b.IsDefault && colIsDefault != 0 {
				b.IsDefault = true
			}
			if strings.TrimSpace(b.AvatarIcon) == "" {
				var legacy struct {
					Avatar string `json:"avatar"`
				}
				if json.Unmarshal([]byte(raw), &legacy) == nil && strings.TrimSpace(legacy.Avatar) != "" {
					b.AvatarIcon = legacy.Avatar
				} else {
					b.AvatarIcon = colIcon
				}
			}
			if strings.TrimSpace(b.AvatarColor) == "" {
				b.AvatarColor = colColor
			}
			if b.SectionID == nil && colSecID.Valid && strings.TrimSpace(colSecID.String) != "" {
				id := strings.TrimSpace(colSecID.String)
				b.SectionID = &id
			}
			if b.SortOrder == 0 && colSortOrder != 0 {
				b.SortOrder = colSortOrder
			}
			if b.PinnedOrder == 0 && colPinnedOrder != 0 {
				b.PinnedOrder = colPinnedOrder
			}
			out = append(out, normalizeBotDTO(b))
		}
	}
	sortBots(out)
	return out, rows.Err()
}

func sortBots(bots []protocol.BotDTO) {
	sort.SliceStable(bots, func(i, j int) bool {
		if bots[i].IsPinned != bots[j].IsPinned {
			return bots[i].IsPinned
		}
		orderI, orderJ := bots[i].SortOrder, bots[j].SortOrder
		if bots[i].IsPinned {
			orderI, orderJ = bots[i].PinnedOrder, bots[j].PinnedOrder
		}
		if orderI != orderJ {
			return orderI < orderJ
		}
		if !bots[i].CreatedAt.IsZero() && !bots[j].CreatedAt.IsZero() && !bots[i].CreatedAt.Equal(bots[j].CreatedAt) {
			return bots[i].CreatedAt.Before(bots[j].CreatedAt)
		}
		ti := bots[i].UpdatedAt
		if bots[i].LastMessageAt != nil {
			ti = *bots[i].LastMessageAt
		}
		tj := bots[j].UpdatedAt
		if bots[j].LastMessageAt != nil {
			tj = *bots[j].LastMessageAt
		}
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return bots[i].ID < bots[j].ID
	})
}

func (s *LocalStore) UpsertMessages(userID string, msgs []protocol.MessageDTO) error {
	if len(msgs) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range msgs {
		if m.Status == protocol.MessageStatusSuperseded {
			if _, err := tx.Exec(`DELETE FROM cached_messages WHERE user_id = ? AND message_id = ?`, userID, m.ID); err != nil {
				return err
			}
			continue
		}
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		parentID := ""
		if m.ParentUserMessageID != nil {
			parentID = strings.TrimSpace(*m.ParentUserMessageID)
		}
		runID := ""
		if m.RunID != nil {
			runID = strings.TrimSpace(*m.RunID)
		}
		if _, err := tx.Exec(
			`INSERT INTO cached_messages(user_id, bot_id, message_id, seq, status, parent_user_message_id, run_id, payload) VALUES(?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(user_id, message_id) DO UPDATE SET seq=excluded.seq, status=excluded.status, parent_user_message_id=excluded.parent_user_message_id, run_id=excluded.run_id, payload=excluded.payload`,
			userID, m.BotID, m.ID, m.Seq, string(m.Status), parentID, runID, string(raw),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LocalStore) DeleteMessage(userID, msgID string) error {
	_, err := s.db.Exec(`DELETE FROM cached_messages WHERE user_id = ? AND message_id = ?`, userID, msgID)
	return err
}

// DeleteMessages deletes multiple cached messages atomically (used for V2.11 multi-bubble retry supersede).
func (s *LocalStore) DeleteMessages(userID string, msgIDs []string) error {
	if len(msgIDs) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range msgIDs {
		if strings.TrimSpace(id) == "" {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM cached_messages WHERE user_id = ? AND message_id = ?`, userID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LocalStore) ListMessages(userID, botID string, limit int) ([]protocol.MessageDTO, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(
		`SELECT payload FROM (
			SELECT seq, payload FROM cached_messages
			WHERE user_id = ? AND bot_id = ? AND status != 'superseded'
			ORDER BY seq DESC LIMIT ?
		) ORDER BY seq ASC`,
		userID, botID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.MessageDTO
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var m protocol.MessageDTO
		if json.Unmarshal([]byte(raw), &m) == nil {
			out = append(out, m)
		}
	}
	return out, rows.Err()
}

func (s *LocalStore) ReplaceMemories(userID string, scope protocol.MemoryScope, botID string, mems []protocol.MemoryDTO) error {
	return s.ReplaceMemoriesWithMeta(userID, scope, botID, mems, nil)
}

func (s *LocalStore) ReplaceMemoriesWithMeta(userID string, scope protocol.MemoryScope, botID string, mems []protocol.MemoryDTO, meta map[string]MemoryV25Meta) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cached_memories WHERE user_id = ? AND scope = ? AND bot_id = ?`, userID, string(scope), botID); err != nil {
		return err
	}
	for _, m := range mems {
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		bID := ""
		if m.BotID != nil {
			bID = *m.BotID
		}
		archivedReason := ""
		if meta != nil {
			archivedReason = strings.TrimSpace(meta[m.ID].ArchivedReason)
		}
		if _, err := tx.Exec(
			`INSERT INTO cached_memories(user_id, memory_id, scope, bot_id, payload, archived_reason) VALUES(?, ?, ?, ?, ?, ?)
			 ON CONFLICT(user_id, memory_id) DO UPDATE SET scope=excluded.scope, bot_id=excluded.bot_id, payload=excluded.payload, archived_reason=excluded.archived_reason`,
			userID, m.ID, string(m.Scope), bID, string(raw), archivedReason,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LocalStore) ListMemories(userID string, scope protocol.MemoryScope, botID string) ([]protocol.MemoryDTO, error) {
	mems, _, err := s.ListMemoriesWithMeta(userID, scope, botID)
	return mems, err
}

func (s *LocalStore) ListMemoriesWithMeta(userID string, scope protocol.MemoryScope, botID string) ([]protocol.MemoryDTO, map[string]MemoryV25Meta, error) {
	rows, err := s.db.Query(`SELECT payload, archived_reason FROM cached_memories WHERE user_id = ? AND scope = ? AND bot_id = ?`, userID, string(scope), botID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []protocol.MemoryDTO
	meta := make(map[string]MemoryV25Meta)
	for rows.Next() {
		var raw, archivedReason string
		if err := rows.Scan(&raw, &archivedReason); err != nil {
			return nil, nil, err
		}
		var m protocol.MemoryDTO
		if json.Unmarshal([]byte(raw), &m) == nil {
			out = append(out, m)
			if r := strings.TrimSpace(archivedReason); r != "" {
				meta[m.ID] = MemoryV25Meta{ArchivedReason: r}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, meta, rows.Err()
}

func (s *LocalStore) ReplaceBlocklist(userID string, scope protocol.MemoryScope, botID string, items []protocol.MemoryBlocklistDTO) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cached_blocklist WHERE user_id = ? AND scope = ? AND bot_id = ?`, userID, string(scope), botID); err != nil {
		return err
	}
	for _, it := range items {
		raw, err := json.Marshal(it)
		if err != nil {
			return err
		}
		bID := ""
		if it.BotID != nil {
			bID = *it.BotID
		}
		if _, err := tx.Exec(
			`INSERT INTO cached_blocklist(user_id, item_id, scope, bot_id, payload) VALUES(?, ?, ?, ?, ?)
			 ON CONFLICT(user_id, item_id) DO UPDATE SET scope=excluded.scope, bot_id=excluded.bot_id, payload=excluded.payload`,
			userID, it.ID, string(it.Scope), bID, string(raw),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LocalStore) ListBlocklist(userID string, scope protocol.MemoryScope, botID string) ([]protocol.MemoryBlocklistDTO, error) {
	rows, err := s.db.Query(`SELECT payload FROM cached_blocklist WHERE user_id = ? AND scope = ? AND bot_id = ?`, userID, string(scope), botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.MemoryBlocklistDTO
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var it protocol.MemoryBlocklistDTO
		if json.Unmarshal([]byte(raw), &it) == nil {
			out = append(out, it)
		}
	}
	return out, rows.Err()
}

func (s *LocalStore) GetSyncCursor(userID string) (int64, error) {
	var seq int64
	err := s.db.QueryRow(`SELECT change_seq FROM sync_cursors WHERE user_id = ?`, userID).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

func (s *LocalStore) SetSyncCursor(userID string, seq int64) error {
	_, err := s.db.Exec(
		`INSERT INTO sync_cursors(user_id, change_seq, updated_at) VALUES(?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET change_seq=excluded.change_seq, updated_at=excluded.updated_at`,
		userID, seq, time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) SaveDraft(userID, botID string, d LocalDraft) error {
	if strings.TrimSpace(d.Content) == "" && strings.TrimSpace(d.ReplyToMessageID) == "" && len(d.PendingAttachments) == 0 {
		_, err := s.db.Exec(`DELETE FROM drafts WHERE user_id = ? AND bot_id = ?`, userID, botID)
		return err
	}
	var attJSON string
	if len(d.PendingAttachments) > 0 {
		if raw, err := json.Marshal(d.PendingAttachments); err == nil {
			attJSON = string(raw)
		}
	}
	_, err := s.db.Exec(
		`INSERT INTO drafts(user_id, bot_id, content, reply_to_msg_id, attachments_json, updated_at) VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, bot_id) DO UPDATE SET content=excluded.content, reply_to_msg_id=excluded.reply_to_msg_id, attachments_json=excluded.attachments_json, updated_at=excluded.updated_at`,
		userID, botID, d.Content, d.ReplyToMessageID, attJSON, time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) LoadDraft(userID, botID string) (LocalDraft, error) {
	var d LocalDraft
	var attJSON string
	var ts int64
	err := s.db.QueryRow(`SELECT content, reply_to_msg_id, attachments_json, updated_at FROM drafts WHERE user_id = ? AND bot_id = ?`, userID, botID).Scan(&d.Content, &d.ReplyToMessageID, &attJSON, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return LocalDraft{}, nil
	}
	if err != nil {
		return LocalDraft{}, err
	}
	if strings.TrimSpace(attJSON) != "" {
		var atts []protocol.AttachmentDTO
		if json.Unmarshal([]byte(attJSON), &atts) == nil {
			d.PendingAttachments = atts
		}
	}
	d.UpdatedAt = time.Unix(ts, 0).UTC()
	return d, nil
}

func (s *LocalStore) SaveConnectionsOverview(userID string, ov protocol.ConnectionsOverviewResponse) error {
	if strings.TrimSpace(userID) == "" {
		return nil
	}
	raw, err := json.Marshal(ov)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO cached_connections(user_id, payload, updated_at) VALUES(?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET payload=excluded.payload, updated_at=excluded.updated_at`,
		userID, string(raw), time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) LoadConnectionsOverview(userID string) (*protocol.ConnectionsOverviewResponse, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, nil
	}
	var raw string
	err := s.db.QueryRow(`SELECT payload FROM cached_connections WHERE user_id = ?`, userID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ov protocol.ConnectionsOverviewResponse
	if err := json.Unmarshal([]byte(raw), &ov); err != nil {
		return nil, err
	}
	return &ov, nil
}

func (s *LocalStore) SaveBotConnectors(userID, botID string, items []protocol.BotConnectorItemDTO) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(botID) == "" {
		return nil
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO cached_bot_connectors(user_id, bot_id, payload, updated_at) VALUES(?, ?, ?, ?)
		 ON CONFLICT(user_id, bot_id) DO UPDATE SET payload=excluded.payload, updated_at=excluded.updated_at`,
		userID, botID, string(raw), time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) LoadBotConnectors(userID, botID string) ([]protocol.BotConnectorItemDTO, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(botID) == "" {
		return nil, nil
	}
	var raw string
	err := s.db.QueryRow(`SELECT payload FROM cached_bot_connectors WHERE user_id = ? AND bot_id = ?`, userID, botID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []protocol.BotConnectorItemDTO
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *LocalStore) ReplaceSchedules(userID string, resp protocol.ListSchedulesResponse) error {
	return s.ReplaceSchedulesWithMeta(userID, resp, nil)
}

func (s *LocalStore) ReplaceSchedulesWithMeta(userID string, resp protocol.ListSchedulesResponse, meta map[string]ScheduleV25Meta) error {
	if strings.TrimSpace(userID) == "" {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cached_schedules WHERE user_id = ?`, userID); err != nil {
		return err
	}
	now := time.Now().UTC().Unix()
	insertList := func(items []protocol.ScheduleDTO) error {
		for _, sc := range items {
			if sc.Status == protocol.ScheduleStatusDeleted || strings.TrimSpace(sc.ID) == "" {
				continue
			}
			raw, err := json.Marshal(sc)
			if err != nil {
				return err
			}
			var m ScheduleV25Meta
			if meta != nil {
				m = meta[sc.ID]
			}
			silentInt := 0
			if m.SilentIfNoChange {
				silentInt = 1
			}
			var lastCheckedUnix int64
			if m.LastCheckedAt != nil && !m.LastCheckedAt.IsZero() {
				lastCheckedUnix = m.LastCheckedAt.UTC().Unix()
			}
			if _, err := tx.Exec(
				`INSERT INTO cached_schedules(user_id, schedule_id, bot_id, status, payload, silent_if_no_change, last_check_status, last_checked_at, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
				 ON CONFLICT(user_id, schedule_id) DO UPDATE SET bot_id=excluded.bot_id, status=excluded.status, payload=excluded.payload, silent_if_no_change=excluded.silent_if_no_change, last_check_status=excluded.last_check_status, last_checked_at=excluded.last_checked_at, updated_at=excluded.updated_at`,
				userID, sc.ID, sc.BotID, string(sc.Status), string(raw), silentInt, string(m.LastCheckStatus), lastCheckedUnix, now,
			); err != nil {
				return err
			}
		}
		return nil
	}
	if err := insertList(resp.Active); err != nil {
		return err
	}
	if err := insertList(resp.Paused); err != nil {
		return err
	}
	if err := insertList(resp.Completed); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *LocalStore) UpsertSchedule(userID string, sc protocol.ScheduleDTO) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(sc.ID) == "" {
		return nil
	}
	if sc.Status == protocol.ScheduleStatusDeleted {
		return s.DeleteSchedule(userID, sc.ID)
	}
	raw, err := json.Marshal(sc)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO cached_schedules(user_id, schedule_id, bot_id, status, payload, updated_at) VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, schedule_id) DO UPDATE SET bot_id=excluded.bot_id, status=excluded.status, payload=excluded.payload, updated_at=excluded.updated_at`,
		userID, sc.ID, sc.BotID, string(sc.Status), string(raw), time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) UpsertScheduleWithMeta(userID string, sc protocol.ScheduleDTO, meta ScheduleV25Meta) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(sc.ID) == "" {
		return nil
	}
	if sc.Status == protocol.ScheduleStatusDeleted {
		return s.DeleteSchedule(userID, sc.ID)
	}
	raw, err := json.Marshal(sc)
	if err != nil {
		return err
	}
	silentInt := 0
	if meta.SilentIfNoChange {
		silentInt = 1
	}
	var lastCheckedUnix int64
	if meta.LastCheckedAt != nil && !meta.LastCheckedAt.IsZero() {
		lastCheckedUnix = meta.LastCheckedAt.UTC().Unix()
	}
	_, err = s.db.Exec(
		`INSERT INTO cached_schedules(user_id, schedule_id, bot_id, status, payload, silent_if_no_change, last_check_status, last_checked_at, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, schedule_id) DO UPDATE SET bot_id=excluded.bot_id, status=excluded.status, payload=excluded.payload, silent_if_no_change=excluded.silent_if_no_change, last_check_status=excluded.last_check_status, last_checked_at=excluded.last_checked_at, updated_at=excluded.updated_at`,
		userID, sc.ID, sc.BotID, string(sc.Status), string(raw), silentInt, string(meta.LastCheckStatus), lastCheckedUnix, time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) DeleteSchedule(userID, scheduleID string) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(scheduleID) == "" {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM cached_schedules WHERE user_id = ? AND schedule_id = ?`, userID, scheduleID)
	return err
}

func (s *LocalStore) ListSchedules(userID string) (protocol.ListSchedulesResponse, error) {
	resp, _, err := s.ListSchedulesWithMeta(userID)
	return resp, err
}

func (s *LocalStore) ListSchedulesWithMeta(userID string) (protocol.ListSchedulesResponse, map[string]ScheduleV25Meta, error) {
	if strings.TrimSpace(userID) == "" {
		return protocol.ListSchedulesResponse{}, map[string]ScheduleV25Meta{}, nil
	}
	rows, err := s.db.Query(`SELECT payload, silent_if_no_change, last_check_status, last_checked_at FROM cached_schedules WHERE user_id = ?`, userID)
	if err != nil {
		return protocol.ListSchedulesResponse{}, nil, err
	}
	defer rows.Close()
	resp := protocol.ListSchedulesResponse{}
	meta := make(map[string]ScheduleV25Meta)
	for rows.Next() {
		var raw string
		var silentInt int
		var lastStatus string
		var lastCheckedUnix int64
		if err := rows.Scan(&raw, &silentInt, &lastStatus, &lastCheckedUnix); err != nil {
			return protocol.ListSchedulesResponse{}, nil, err
		}
		var sc protocol.ScheduleDTO
		if json.Unmarshal([]byte(raw), &sc) == nil && sc.ID != "" {
			sc.BotAvatarIcon = protocol.NormalizeBotAvatarIcon(sc.BotAvatarIcon)
			switch sc.Status {
			case protocol.ScheduleStatusActive:
				resp.Active = append(resp.Active, sc)
			case protocol.ScheduleStatusPaused:
				resp.Paused = append(resp.Paused, sc)
			case protocol.ScheduleStatusCompleted:
				resp.Completed = append(resp.Completed, sc)
			}
			var m ScheduleV25Meta
			_ = json.Unmarshal([]byte(raw), &m)
			if silentInt != 0 {
				m.SilentIfNoChange = true
			}
			if strings.TrimSpace(lastStatus) != "" {
				m.LastCheckStatus = ScheduleCheckStatus(strings.TrimSpace(lastStatus))
			}
			if lastCheckedUnix > 0 {
				t := time.Unix(lastCheckedUnix, 0).UTC()
				m.LastCheckedAt = &t
			}
			meta[sc.ID] = m
		}
	}
	if err := rows.Err(); err != nil {
		return protocol.ListSchedulesResponse{}, nil, err
	}
	return normalizeSchedulesResponse(resp), meta, nil
}

func (s *LocalStore) ReplaceScheduledSends(userID string, items []ScheduledSendDTO) error {
	if strings.TrimSpace(userID) == "" {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cached_scheduled_sends WHERE user_id = ?`, userID); err != nil {
		return err
	}
	now := time.Now().UTC().Unix()
	for _, item := range items {
		if !item.IsActive() {
			continue
		}
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO cached_scheduled_sends(user_id, bot_id, payload, updated_at) VALUES(?, ?, ?, ?)
			 ON CONFLICT(user_id, bot_id) DO UPDATE SET payload=excluded.payload, updated_at=excluded.updated_at`,
			userID, item.BotID, string(raw), now,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LocalStore) UpsertScheduledSend(userID string, item ScheduledSendDTO) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(item.BotID) == "" {
		return nil
	}
	if !item.IsActive() {
		return s.DeleteScheduledSend(userID, item.BotID)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO cached_scheduled_sends(user_id, bot_id, payload, updated_at) VALUES(?, ?, ?, ?)
		 ON CONFLICT(user_id, bot_id) DO UPDATE SET payload=excluded.payload, updated_at=excluded.updated_at`,
		userID, item.BotID, string(raw), time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) DeleteScheduledSend(userID, botID string) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(botID) == "" {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM cached_scheduled_sends WHERE user_id = ? AND bot_id = ?`, userID, botID)
	return err
}

func (s *LocalStore) ListScheduledSends(userID string) (map[string]ScheduledSendDTO, error) {
	out := make(map[string]ScheduledSendDTO)
	if strings.TrimSpace(userID) == "" {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT bot_id, payload FROM cached_scheduled_sends WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var botID, raw string
		if err := rows.Scan(&botID, &raw); err != nil {
			return nil, err
		}
		var item ScheduledSendDTO
		if json.Unmarshal([]byte(raw), &item) == nil && item.IsActive() {
			if item.BotID == "" {
				item.BotID = botID
			}
			out[item.BotID] = item
		}
	}
	return out, rows.Err()
}

// GetOrCreateClientInstanceID returns the persistent unique desktop device instance ID.
func (s *LocalStore) GetOrCreateClientInstanceID() (string, error) {
	if v, err := s.getMeta("client_instance_id"); err == nil && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v), nil
	}
	id := "inst_" + uuid.NewString()
	if err := s.setMeta("client_instance_id", id); err != nil {
		return id, err
	}
	return id, nil
}

// LoadLocalToolsConfig loads per-account/per-device local tool preferences from desktop SQLite.
func (s *LocalStore) LoadLocalToolsConfig(userID string) (LocalToolsConfig, error) {
	cfg := DefaultLocalToolsConfig()
	if strings.TrimSpace(userID) == "" {
		return cfg, nil
	}
	var raw string
	err := s.db.QueryRow(`SELECT payload FROM local_tool_settings WHERE user_id = ?`, userID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultLocalToolsConfig(), nil
	}
	return NormalizeLocalToolsConfig(cfg), nil
}

// SaveLocalToolsConfig persists per-account/per-device local tool preferences in desktop SQLite.
func (s *LocalStore) SaveLocalToolsConfig(userID string, cfg LocalToolsConfig) error {
	if strings.TrimSpace(userID) == "" {
		return nil
	}
	norm := NormalizeLocalToolsConfig(cfg)
	raw, err := json.Marshal(norm)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO local_tool_settings(user_id, payload, updated_at) VALUES(?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET payload=excluded.payload, updated_at=excluded.updated_at`,
		userID, string(raw), time.Now().UTC().Unix(),
	)
	return err
}

// GetChecklistStates returns saved checked states for all items of a checklist block.
func (s *LocalStore) GetChecklistStates(userID, messageID, blockID string) (map[string]bool, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(messageID) == "" || strings.TrimSpace(blockID) == "" {
		return nil, nil
	}
	rows, err := s.db.Query(
		`SELECT item_id, checked FROM checklist_item_states WHERE user_id = ? AND message_id = ? AND block_id = ?`,
		userID, messageID, blockID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var itemID string
		var checked int
		if err := rows.Scan(&itemID, &checked); err != nil {
			return nil, err
		}
		out[itemID] = checked != 0
	}
	return out, rows.Err()
}

// SetChecklistItemState persists the checked state of a single checklist item in desktop SQLite.
func (s *LocalStore) SetChecklistItemState(userID, messageID, blockID, itemID string, checked bool) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(messageID) == "" || strings.TrimSpace(blockID) == "" || strings.TrimSpace(itemID) == "" {
		return nil
	}
	c := 0
	if checked {
		c = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO checklist_item_states(user_id, message_id, block_id, item_id, checked, updated_at) VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, message_id, block_id, item_id) DO UPDATE SET checked=excluded.checked, updated_at=excluded.updated_at`,
		userID, messageID, blockID, itemID, c, time.Now().UTC().Unix(),
	)
	return err
}

// ClearUserData wipes cached data for a specific user (e.g. on account revocation/disable).
func (s *LocalStore) ClearUserData(userID string) error {
	if strings.TrimSpace(userID) == "" {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, tbl := range []string{"cached_users", "cached_user_avatars", "cached_attachment_thumbs", "cached_bot_sections", "cached_bots", "cached_messages", "cached_memories", "cached_blocklist", "cached_connections", "cached_bot_connectors", "cached_schedules", "cached_scheduled_sends", "checklist_item_states", "local_tool_settings", "sync_cursors", "drafts"} {
		if _, err := tx.Exec(`DELETE FROM `+tbl+` WHERE user_id = ?`, userID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM cached_connector_icons`); err != nil {
		return err
	}
	return tx.Commit()
}
