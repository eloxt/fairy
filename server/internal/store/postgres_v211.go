package store

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/eloxt/fairy/shared/protocol"
)

func cloneAdminSystemPromptConfig(cfg *AdminSystemPromptConfig) *AdminSystemPromptConfig {
	if cfg == nil {
		return nil
	}
	cp := *cfg
	if cfg.UpdatedAt != nil {
		t := cfg.UpdatedAt.UTC()
		cp.UpdatedAt = &t
	}
	return &cp
}

func truncateBubblePreview(content string, maxRunes int) string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || maxRunes <= 0 {
		return ""
	}
	trimmed = strings.Join(strings.Fields(trimmed), " ")
	if utf8.RuneCountInString(trimmed) <= maxRunes {
		return trimmed
	}
	runes := []rune(trimmed)
	return string(runes[:maxRunes])
}

// GetAdminSystemPromptConfig reads the persisted admin system prompt configuration from system_settings.
// When no custom configuration has been saved yet, it returns (nil, nil) so callers can serve the built-in default.
func (s *PostgresStore) GetAdminSystemPromptConfig(ctx context.Context) (*AdminSystemPromptConfig, error) {
	var raw []byte
	err := s.db.QueryRow(ctx,
		`SELECT value_json FROM system_settings WHERE key = $1`,
		AdminSystemPromptSettingKey,
	).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var cfg AdminSystemPromptConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	return cloneAdminSystemPromptConfig(&cfg), nil
}

// SaveAdminSystemPromptConfig atomically persists a new version of AdminSystemPromptConfig inside a
// PostgreSQL transaction guarded by a transaction-scoped advisory lock.
// If update.ExpectedVersion is non-nil and does not match the current persisted version, ErrConflict is returned.
func (s *PostgresStore) SaveAdminSystemPromptConfig(ctx context.Context, update AdminSystemPromptUpdate) (*AdminSystemPromptConfig, error) {
	now := update.Now.UTC()
	if update.Now.IsZero() {
		now = time.Now().UTC()
	}

	var saved *AdminSystemPromptConfig
	err := s.InTx(ctx, func(txCtx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		if _, err := ptx.db.Exec(txCtx,
			`SELECT pg_advisory_xact_lock(hashtextextended('system_settings:admin_system_prompt_config', 0))`,
		); err != nil {
			return err
		}

		cur, err := ptx.GetAdminSystemPromptConfig(txCtx)
		if err != nil {
			return err
		}
		var curVersion, curForce int64
		if cur != nil {
			curVersion = cur.Version
			curForce = cur.ForceEffectiveVersion
		}
		if update.ExpectedVersion != nil && *update.ExpectedVersion != curVersion {
			return ErrConflict
		}

		nextVersion := curVersion + 1
		nextForce := curForce
		if update.ApplyImmediately {
			nextForce = nextVersion
		}

		cfg := AdminSystemPromptConfig{
			Template:              update.Template,
			IsDefault:             update.IsDefault,
			Version:               nextVersion,
			ForceEffectiveVersion: nextForce,
			UpdatedBy:             strings.TrimSpace(update.UpdatedBy),
			UpdatedByName:         strings.TrimSpace(update.UpdatedByName),
			UpdatedAt:             &now,
			SHA256Prefix:          strings.TrimSpace(update.SHA256Prefix),
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		if _, err := ptx.db.Exec(txCtx, `
			INSERT INTO system_settings (key, value_json, updated_at)
			VALUES ($1, $2::jsonb, $3)
			ON CONFLICT (key) DO UPDATE
			    SET value_json = EXCLUDED.value_json,
			        updated_at = EXCLUDED.updated_at`,
			AdminSystemPromptSettingKey, string(raw), now,
		); err != nil {
			return err
		}
		saved = cloneAdminSystemPromptConfig(&cfg)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// CreateAssistantBubbleMessage atomically allocates the next per-bot seq, inserts an assistant bubble
// (or lazy artifact carrier when IsCarrier is true), updates bots.last_message_*, and appends a
// SyncEntityMessage upsert event within a single transaction.
func (s *PostgresStore) CreateAssistantBubbleMessage(ctx context.Context, params CreateBubbleParams) (*Message, error) {
	userID := strings.TrimSpace(params.UserID)
	botID := strings.TrimSpace(params.BotID)
	if _, err := uuid.Parse(userID); err != nil {
		return nil, ErrNotFound
	}
	if _, err := uuid.Parse(botID); err != nil {
		return nil, ErrNotFound
	}

	msgID := strings.TrimSpace(params.ID)
	if msgID == "" {
		msgID = uuid.NewString()
	}
	status := params.Status
	if status == "" {
		status = protocol.MessageStatusCompleted
	}
	bubbleIndex := params.BubbleIndex
	if bubbleIndex < 0 {
		bubbleIndex = 0
	}
	now := params.CreatedAt.UTC()
	if params.CreatedAt.IsZero() {
		now = time.Now().UTC()
	}

	var runIDPtr *string
	if r := strings.TrimSpace(params.RunID); r != "" {
		runIDPtr = &r
	}
	var parentUserIDPtr *string
	if p := strings.TrimSpace(params.ParentUserMessageID); p != "" {
		parentUserIDPtr = &p
	}
	var topicSegIDPtr *string
	if params.TopicSegmentID != nil {
		if seg := strings.TrimSpace(*params.TopicSegmentID); seg != "" {
			topicSegIDPtr = &seg
		}
	}

	updatePreview := !params.IsCarrier || strings.TrimSpace(params.Preview) != ""
	preview := strings.TrimSpace(params.Preview)
	if updatePreview && preview == "" && !params.IsCarrier {
		preview = truncateBubblePreview(params.Content, 120)
	}

	var created Message
	err := s.InTx(ctx, func(txCtx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		if _, err := ptx.db.Exec(txCtx,
			`SELECT pg_advisory_xact_lock(hashtextextended('bot_msg:' || $1, 0))`,
			botID,
		); err != nil {
			return err
		}

		var exists int
		if err := ptx.db.QueryRow(txCtx, `
			SELECT 1 FROM bots
			WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL`,
			botID, userID,
		).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}

		var nextSeq int64
		if err := ptx.db.QueryRow(txCtx,
			`SELECT COALESCE(MAX(seq), 0) + 1 FROM messages WHERE bot_id = $1::uuid`,
			botID,
		).Scan(&nextSeq); err != nil {
			return err
		}

		searchTokens := messageSearchTokensSQL(params.Content, status)
		msg, err := scanMessage(ptx.db.QueryRow(txCtx, `
			INSERT INTO messages (
				id, bot_id, user_id, seq, role, content, status,
				parent_user_message_id, topic_segment_id,
				run_id, bubble_index, is_carrier,
				tool_traces, citations, ui_blocks, todo_items,
				sent_timezone, time_clues, token_count, search_tsv,
				created_at, updated_at
			)
			VALUES (
				$1::uuid, $2::uuid, $3::uuid, $4, 'assistant', $5, $6,
				$7::uuid, $8::uuid,
				$9::uuid, $10, $11,
				'[]'::jsonb, '[]'::jsonb, '[]'::jsonb, '[]'::jsonb,
				$12, '[]'::jsonb, $13, to_tsvector('simple', $14::text),
				$15, $15
			)
			RETURNING `+messageSelectCols,
			msgID, botID, userID, nextSeq, params.Content, string(status),
			parentUserIDPtr, topicSegIDPtr,
			runIDPtr, bubbleIndex, params.IsCarrier,
			params.SentTimezone, params.TokenCount, searchTokens,
			now,
		))
		if err != nil {
			return err
		}

		if updatePreview {
			if _, err := ptx.db.Exec(txCtx, `
				UPDATE bots
				SET last_message_seq = GREATEST(last_message_seq, $3),
				    last_message_at = CASE WHEN $3 >= last_message_seq THEN $4 ELSE last_message_at END,
				    last_message_preview = CASE WHEN $3 >= last_message_seq THEN $5 ELSE last_message_preview END,
				    updated_at = $4
				WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL`,
				botID, userID, msg.Seq, now, preview,
			); err != nil {
				return err
			}
		} else {
			if _, err := ptx.db.Exec(txCtx, `
				UPDATE bots
				SET last_message_seq = GREATEST(last_message_seq, $3),
				    last_message_at = CASE WHEN $3 >= last_message_seq THEN $4 ELSE last_message_at END,
				    updated_at = $4
				WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL`,
				botID, userID, msg.Seq, now,
			); err != nil {
				return err
			}
		}

		payload, err := json.Marshal(msg.ToDTO())
		if err != nil {
			return err
		}
		if _, err := ptx.AppendSyncEvent(txCtx, SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityMessage,
			EntityID:   msg.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		}); err != nil {
			return err
		}

		created = msg
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &created, nil
}

// SupersedeTurnAssistantMessages marks all non-superseded assistant messages belonging to
// (userID, botID, parentUserMsgID) as superseded, clears their search_tsv, emits a
// SyncEntityMessage upsert event for each superseded message, and returns their IDs ordered by seq ASC.
func (s *PostgresStore) SupersedeTurnAssistantMessages(ctx context.Context, userID, botID, parentUserMsgID string) ([]string, error) {
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	parentUserMsgID = strings.TrimSpace(parentUserMsgID)
	if _, err := uuid.Parse(userID); err != nil {
		return nil, nil
	}
	if _, err := uuid.Parse(botID); err != nil {
		return nil, nil
	}
	if _, err := uuid.Parse(parentUserMsgID); err != nil {
		return nil, nil
	}

	var supersededIDs []string
	err := s.InTx(ctx, func(txCtx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		rows, err := ptx.db.Query(txCtx, `
			UPDATE messages
			SET status = 'superseded',
			    search_tsv = NULL,
			    updated_at = now()
			WHERE user_id = $1::uuid
			  AND bot_id = $2::uuid
			  AND parent_user_message_id = $3::uuid
			  AND role = 'assistant'
			  AND status <> 'superseded'
			RETURNING `+messageSelectCols,
			userID, botID, parentUserMsgID,
		)
		if err != nil {
			return err
		}
		var updated []Message
		for rows.Next() {
			msg, scanErr := scanMessage(rows)
			if scanErr != nil {
				rows.Close()
				return scanErr
			}
			updated = append(updated, msg)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		sort.Slice(updated, func(i, j int) bool { return updated[i].Seq < updated[j].Seq })
		supersededIDs = make([]string, 0, len(updated))
		for _, msg := range updated {
			payload, mErr := json.Marshal(msg.ToDTO())
			if mErr != nil {
				return mErr
			}
			if _, sErr := ptx.AppendSyncEvent(txCtx, SyncEvent{
				UserID:     userID,
				EntityType: protocol.SyncEntityMessage,
				EntityID:   msg.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    payload,
			}); sErr != nil {
				return sErr
			}
			supersededIDs = append(supersededIDs, msg.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return supersededIDs, nil
}

// ListTurnAssistantMessages returns all assistant messages (bubbles and carriers, including any
// superseded rows so callers can inspect full turn state and filter as needed) for
// (userID, botID, parentUserMsgID) ordered by seq ASC.
func (s *PostgresStore) ListTurnAssistantMessages(ctx context.Context, userID, botID, parentUserMsgID string) ([]Message, error) {
	userID = strings.TrimSpace(userID)
	botID = strings.TrimSpace(botID)
	parentUserMsgID = strings.TrimSpace(parentUserMsgID)
	if _, err := uuid.Parse(userID); err != nil {
		return nil, nil
	}
	if _, err := uuid.Parse(botID); err != nil {
		return nil, nil
	}
	if _, err := uuid.Parse(parentUserMsgID); err != nil {
		return nil, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT `+messageSelectCols+`
		FROM messages
		WHERE user_id = $1::uuid
		  AND bot_id = $2::uuid
		  AND parent_user_message_id = $3::uuid
		  AND role = 'assistant'
		ORDER BY seq ASC`,
		userID, botID, parentUserMsgID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		msg, scanErr := scanMessage(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

// UpdateTopicSegmentSystemPrompt pins or refreshes the Epoch-scoped system prompt snapshot on a topic segment.
func (s *PostgresStore) UpdateTopicSegmentSystemPrompt(ctx context.Context, userID, segmentID string, version int64, snapshot, hash string) error {
	userID = strings.TrimSpace(userID)
	segmentID = strings.TrimSpace(segmentID)
	if _, err := uuid.Parse(userID); err != nil {
		return ErrNotFound
	}
	if _, err := uuid.Parse(segmentID); err != nil {
		return ErrNotFound
	}
	if version < 0 {
		version = 0
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE topic_segments
		SET system_prompt_version = $3,
		    system_prompt_snapshot = $4,
		    system_prompt_hash = $5,
		    updated_at = now()
		WHERE id = $1::uuid AND user_id = $2::uuid`,
		segmentID, userID, version, snapshot, strings.TrimSpace(hash),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
