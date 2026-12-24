package model

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"github.com/eloxt/fairy/shared/protocol"
)

// LocalDraft stores an unsent composer draft per (user_id, bot_id).
type LocalDraft struct {
	Content          string
	ReplyToMessageID string
	UpdatedAt        time.Time
}

const (
	DefaultSidebarWidth             float32 = 240
	MinSidebarWidth                 float32 = 180
	MaxSidebarWidth                 float32 = 340
	CompactSidebarWidth             float32 = 88
	SidebarCompactCollapseThreshold float32 = 148
	SidebarCompactExpandThreshold   float32 = 120
)

// ClampSidebarWidth normalizes a persisted or dragged expanded sidebar width into [180, 340].
// Non-positive or NaN values fall back to DefaultSidebarWidth (240).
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

// LocalPrefs holds non-sensitive desktop preferences persisted locally.
type LocalPrefs struct {
	ServerURL      string
	LastUserID     string
	DeviceID       string
	GlobalShortcut string
	AutoUpdate     bool
	Appearance     string  // "auto" | "light" | "dark"
	SidebarWidth   float32 // 180..340, default 240 (expanded width)
	SidebarCompact bool    // 88px icon-only rail mode, default false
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
		`CREATE TABLE IF NOT EXISTS cached_models (
			model_id TEXT PRIMARY KEY,
			sort_order INTEGER NOT NULL DEFAULT 0,
			payload TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS cached_bots (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			is_pinned INTEGER NOT NULL DEFAULT 0,
			last_message_at INTEGER NOT NULL DEFAULT 0,
			avatar_icon TEXT NOT NULL DEFAULT 'spark',
			avatar_color TEXT NOT NULL DEFAULT 'emerald',
			payload TEXT NOT NULL,
			PRIMARY KEY (user_id, bot_id)
		);`,
		`CREATE TABLE IF NOT EXISTS cached_messages (
			user_id TEXT NOT NULL,
			bot_id TEXT NOT NULL,
			message_id TEXT NOT NULL,
			seq INTEGER NOT NULL,
			status TEXT NOT NULL,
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
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (user_id, bot_id)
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
		if _, err := s.db.Exec(`ALTER TABLE cached_bots ADD COLUMN avatar_icon TEXT NOT NULL DEFAULT 'spark'`); err != nil {
			return fmt.Errorf("sqlite add cached_bots.avatar_icon: %w", err)
		}
	}
	if !cols["avatar_color"] {
		if _, err := s.db.Exec(`ALTER TABLE cached_bots ADD COLUMN avatar_color TEXT NOT NULL DEFAULT 'emerald'`); err != nil {
			return fmt.Errorf("sqlite add cached_bots.avatar_color: %w", err)
		}
	}
	return nil
}

func (s *LocalStore) getMeta(key string) (string, error) {
	var val string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

func (s *LocalStore) setMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *LocalStore) LoadPrefs() (LocalPrefs, error) {
	p := LocalPrefs{
		ServerURL:      "http://localhost:8080",
		GlobalShortcut: "CommandOrControl+Shift+F",
		AutoUpdate:     true,
		Appearance:     "auto",
		SidebarWidth:   DefaultSidebarWidth,
		SidebarCompact: false,
	}
	if v, err := s.getMeta("server_url"); err == nil && strings.TrimSpace(v) != "" {
		p.ServerURL = strings.TrimSpace(v)
	}
	if v, err := s.getMeta("last_user_id"); err == nil {
		p.LastUserID = strings.TrimSpace(v)
	}
	if v, err := s.getMeta("device_id"); err == nil && strings.TrimSpace(v) != "" {
		p.DeviceID = strings.TrimSpace(v)
	} else {
		p.DeviceID = "desktop-" + uuid.NewString()
		_ = s.setMeta("device_id", p.DeviceID)
	}
	if v, err := s.getMeta("global_shortcut"); err == nil && strings.TrimSpace(v) != "" {
		p.GlobalShortcut = strings.TrimSpace(v)
	}
	if v, err := s.getMeta("auto_update"); err == nil && v != "" {
		p.AutoUpdate = v == "1" || strings.EqualFold(v, "true")
	}
	if v, err := s.getMeta("appearance"); err == nil {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "light", "dark", "auto":
			p.Appearance = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if v, err := s.getMeta("sidebar_width"); err == nil && strings.TrimSpace(v) != "" {
		if f, parseErr := strconv.ParseFloat(strings.TrimSpace(v), 32); parseErr == nil {
			p.SidebarWidth = ClampSidebarWidth(float32(f))
		}
	}
	if v, err := s.getMeta("sidebar_compact"); err == nil && strings.TrimSpace(v) != "" {
		p.SidebarCompact = v == "1" || strings.EqualFold(strings.TrimSpace(v), "true")
	} else if legacy, err := s.getMeta("sidebar_collapsed"); err == nil && strings.TrimSpace(legacy) != "" {
		// Smoothly migrate legacy V4.1 sidebar_collapsed=true into V4.2 88px icon-only rail mode.
		p.SidebarCompact = legacy == "1" || strings.EqualFold(strings.TrimSpace(legacy), "true")
	}
	return p, nil
}

func (s *LocalStore) SavePrefs(p LocalPrefs) error {
	if strings.TrimSpace(p.ServerURL) != "" {
		if err := s.setMeta("server_url", strings.TrimRight(strings.TrimSpace(p.ServerURL), "/")); err != nil {
			return err
		}
	}
	if err := s.setMeta("last_user_id", strings.TrimSpace(p.LastUserID)); err != nil {
		return err
	}
	if strings.TrimSpace(p.DeviceID) != "" {
		if err := s.setMeta("device_id", strings.TrimSpace(p.DeviceID)); err != nil {
			return err
		}
	}
	if strings.TrimSpace(p.GlobalShortcut) != "" {
		if err := s.setMeta("global_shortcut", strings.TrimSpace(p.GlobalShortcut)); err != nil {
			return err
		}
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
	var lastAt int64
	if b.LastMessageAt != nil {
		lastAt = b.LastMessageAt.UTC().UnixNano()
	} else {
		lastAt = b.UpdatedAt.UTC().UnixNano()
	}
	_, err = tx.Exec(
		`INSERT INTO cached_bots(user_id, bot_id, is_pinned, last_message_at, avatar_icon, avatar_color, payload) VALUES(?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, bot_id) DO UPDATE SET is_pinned=excluded.is_pinned, last_message_at=excluded.last_message_at, avatar_icon=excluded.avatar_icon, avatar_color=excluded.avatar_color, payload=excluded.payload`,
		userID, b.ID, pinned, lastAt, b.AvatarIcon, b.AvatarColor, string(raw),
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
	return tx.Commit()
}

func (s *LocalStore) ListBots(userID string) ([]protocol.BotDTO, error) {
	rows, err := s.db.Query(`SELECT payload, avatar_icon, avatar_color FROM cached_bots WHERE user_id = ? ORDER BY is_pinned DESC, last_message_at DESC, bot_id ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.BotDTO
	for rows.Next() {
		var raw, colIcon, colColor string
		if err := rows.Scan(&raw, &colIcon, &colColor); err != nil {
			return nil, err
		}
		var b protocol.BotDTO
		if json.Unmarshal([]byte(raw), &b) == nil {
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
		if _, err := tx.Exec(
			`INSERT INTO cached_messages(user_id, bot_id, message_id, seq, status, payload) VALUES(?, ?, ?, ?, ?, ?)
			 ON CONFLICT(user_id, message_id) DO UPDATE SET seq=excluded.seq, status=excluded.status, payload=excluded.payload`,
			userID, m.BotID, m.ID, m.Seq, string(m.Status), string(raw),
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
		if _, err := tx.Exec(
			`INSERT INTO cached_memories(user_id, memory_id, scope, bot_id, payload) VALUES(?, ?, ?, ?, ?)
			 ON CONFLICT(user_id, memory_id) DO UPDATE SET scope=excluded.scope, bot_id=excluded.bot_id, payload=excluded.payload`,
			userID, m.ID, string(m.Scope), bID, string(raw),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *LocalStore) ListMemories(userID string, scope protocol.MemoryScope, botID string) ([]protocol.MemoryDTO, error) {
	rows, err := s.db.Query(`SELECT payload FROM cached_memories WHERE user_id = ? AND scope = ? AND bot_id = ?`, userID, string(scope), botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.MemoryDTO
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var m protocol.MemoryDTO
		if json.Unmarshal([]byte(raw), &m) == nil {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, rows.Err()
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
	if strings.TrimSpace(d.Content) == "" && strings.TrimSpace(d.ReplyToMessageID) == "" {
		_, err := s.db.Exec(`DELETE FROM drafts WHERE user_id = ? AND bot_id = ?`, userID, botID)
		return err
	}
	_, err := s.db.Exec(
		`INSERT INTO drafts(user_id, bot_id, content, reply_to_msg_id, updated_at) VALUES(?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, bot_id) DO UPDATE SET content=excluded.content, reply_to_msg_id=excluded.reply_to_msg_id, updated_at=excluded.updated_at`,
		userID, botID, d.Content, d.ReplyToMessageID, time.Now().UTC().Unix(),
	)
	return err
}

func (s *LocalStore) LoadDraft(userID, botID string) (LocalDraft, error) {
	var d LocalDraft
	var ts int64
	err := s.db.QueryRow(`SELECT content, reply_to_msg_id, updated_at FROM drafts WHERE user_id = ? AND bot_id = ?`, userID, botID).Scan(&d.Content, &d.ReplyToMessageID, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return LocalDraft{}, nil
	}
	if err != nil {
		return LocalDraft{}, err
	}
	d.UpdatedAt = time.Unix(ts, 0).UTC()
	return d, nil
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
	for _, tbl := range []string{"cached_users", "cached_bots", "cached_messages", "cached_memories", "cached_blocklist", "sync_cursors", "drafts"} {
		if _, err := tx.Exec(`DELETE FROM `+tbl+` WHERE user_id = ?`, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
