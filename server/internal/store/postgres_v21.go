package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/eloxt/fairy/shared/protocol"
)

const attachmentSelectColsFull = `id::text, user_id::text, bot_id::text, message_id::text, sort_order, kind, filename, mime_type, size_bytes, sha256, storage_driver, storage_bucket, storage_key, width, height, page_count, is_encrypted, exif_oriented, text_encoding, thumb_mime_type, thumb_data, extracted_text, extracted_truncated, extracted_token_count, summary_placeholder, is_scanned_pdf, scanned_page_keys, parse_warning, status, expires_at, created_at, updated_at`

const attachmentSelectColsLite = `id::text, user_id::text, bot_id::text, message_id::text, sort_order, kind, filename, mime_type, size_bytes, sha256, storage_driver, storage_bucket, storage_key, width, height, page_count, is_encrypted, exif_oriented, text_encoding, thumb_mime_type, NULL::bytea, extracted_text, extracted_truncated, extracted_token_count, summary_placeholder, is_scanned_pdf, scanned_page_keys, parse_warning, status, expires_at, created_at, updated_at`

func scanAttachment(row pgx.Row) (Attachment, error) {
	var (
		a          Attachment
		kind       string
		status     string
		scannedRaw []byte
	)
	err := row.Scan(
		&a.ID, &a.UserID, &a.BotID, &a.MessageID, &a.SortOrder,
		&kind, &a.Filename, &a.MIMEType, &a.SizeBytes, &a.SHA256,
		&a.StorageDriver, &a.StorageBucket, &a.StorageKey, &a.Width, &a.Height, &a.PageCount,
		&a.IsEncrypted, &a.EXIFOriented, &a.TextEncoding,
		&a.ThumbMIMEType, &a.ThumbData, &a.ExtractedText, &a.ExtractedTruncated, &a.ExtractedTokenCount,
		&a.SummaryPlaceholder, &a.IsScannedPDF, &scannedRaw, &a.ParseWarning,
		&status, &a.ExpiresAt, &a.CreatedAt, &a.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Attachment{}, ErrNotFound
	}
	if err != nil {
		return Attachment{}, err
	}
	a.Kind = protocol.AttachmentKind(kind)
	a.Status = protocol.AttachmentStatus(status)
	if len(scannedRaw) > 0 && string(scannedRaw) != "null" {
		_ = json.Unmarshal(scannedRaw, &a.ScannedPageKeys)
	}
	return a, nil
}

func (s *PostgresStore) CreateAttachment(ctx context.Context, att Attachment) (Attachment, error) {
	if att.ID == "" {
		att.ID = uuid.NewString()
	}
	if att.Status == "" {
		att.Status = protocol.AttachmentStatusPending
	}
	if att.StorageDriver == "" {
		att.StorageDriver = "local"
	}
	scannedJSON, _ := json.Marshal(att.ScannedPageKeys)
	if len(att.ScannedPageKeys) == 0 {
		scannedJSON = []byte("[]")
	}

	row := s.db.QueryRow(ctx, `
		INSERT INTO attachments (
			id, user_id, bot_id, message_id, sort_order,
			kind, filename, mime_type, size_bytes, sha256,
			storage_driver, storage_bucket, storage_key, width, height, page_count,
			is_encrypted, exif_oriented, text_encoding,
			thumb_mime_type, thumb_data, extracted_text, extracted_truncated, extracted_token_count,
			summary_placeholder, is_scanned_pdf, scanned_page_keys, parse_warning,
			status, expires_at
		)
		VALUES (
			$1::uuid, $2::uuid, $3::uuid, $4::uuid, $5,
			$6, $7, $8, $9, $10,
			$11, $12, $13, $14, $15, $16,
			$17, $18, $19,
			$20, $21, $22, $23, $24,
			$25, $26, $27::jsonb, $28,
			$29, $30
		)
		RETURNING `+attachmentSelectColsFull,
		att.ID, att.UserID, att.BotID, att.MessageID, att.SortOrder,
		string(att.Kind), att.Filename, att.MIMEType, att.SizeBytes, att.SHA256,
		att.StorageDriver, att.StorageBucket, att.StorageKey, att.Width, att.Height, att.PageCount,
		att.IsEncrypted, att.EXIFOriented, att.TextEncoding,
		att.ThumbMIMEType, att.ThumbData, att.ExtractedText, att.ExtractedTruncated, att.ExtractedTokenCount,
		att.SummaryPlaceholder, att.IsScannedPDF, string(scannedJSON), att.ParseWarning,
		string(att.Status), att.ExpiresAt,
	)
	return scanAttachment(row)
}

func (s *PostgresStore) GetAttachmentByID(ctx context.Context, userID, attachmentID string) (Attachment, error) {
	if _, err := uuid.Parse(strings.TrimSpace(attachmentID)); err != nil {
		return Attachment{}, ErrNotFound
	}
	return scanAttachment(s.db.QueryRow(ctx, `
		SELECT `+attachmentSelectColsFull+`
		FROM attachments
		WHERE id = $1::uuid AND user_id = $2::uuid`,
		attachmentID, userID,
	))
}

func (s *PostgresStore) ListAttachmentsByIDs(ctx context.Context, userID string, ids []string) ([]Attachment, error) {
	validIDs := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if _, err := uuid.Parse(id); err != nil {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		validIDs = append(validIDs, id)
	}
	if len(validIDs) == 0 {
		return nil, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT `+attachmentSelectColsLite+`
		FROM attachments
		WHERE user_id = $1::uuid AND id = ANY($2::uuid[])`,
		userID, validIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byID := make(map[string]Attachment, len(validIDs))
	for rows.Next() {
		att, scanErr := scanAttachment(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		byID[att.ID] = att
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Attachment, 0, len(byID))
	for _, id := range validIDs {
		if att, ok := byID[id]; ok {
			out = append(out, att)
		}
	}
	return out, nil
}

func (s *PostgresStore) ListAttachmentsByMessageIDs(ctx context.Context, userID string, messageIDs []string) (map[string][]Attachment, error) {
	result := make(map[string][]Attachment)
	validIDs := make([]string, 0, len(messageIDs))
	seen := make(map[string]struct{}, len(messageIDs))
	for _, rawID := range messageIDs {
		id := strings.TrimSpace(rawID)
		if _, err := uuid.Parse(id); err != nil {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		validIDs = append(validIDs, id)
	}
	if len(validIDs) == 0 {
		return result, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT `+attachmentSelectColsLite+`
		FROM attachments
		WHERE user_id = $1::uuid AND message_id = ANY($2::uuid[])
		ORDER BY sort_order ASC, created_at ASC, id ASC`,
		userID, validIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		att, scanErr := scanAttachment(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		if att.MessageID != nil {
			result[*att.MessageID] = append(result[*att.MessageID], att)
		}
	}
	return result, rows.Err()
}

func (s *PostgresStore) BindAttachmentsToMessage(ctx context.Context, userID, botID, messageID string, attachmentIDs []string) ([]Attachment, error) {
	if len(attachmentIDs) == 0 {
		return nil, nil
	}
	if !s.inTx {
		var out []Attachment
		err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
			var txErr error
			out, txErr = tx.BindAttachmentsToMessage(ctx, userID, botID, messageID, attachmentIDs)
			return txErr
		})
		return out, err
	}

	seen := make(map[string]struct{}, len(attachmentIDs))
	orderedIDs := make([]string, 0, len(attachmentIDs))
	for _, rawID := range attachmentIDs {
		id := strings.TrimSpace(rawID)
		if _, err := uuid.Parse(id); err != nil {
			return nil, ErrNotFound
		}
		if _, dup := seen[id]; dup {
			return nil, ErrConflict
		}
		seen[id] = struct{}{}
		orderedIDs = append(orderedIDs, id)
	}

	rows, err := s.db.Query(ctx, `
		SELECT `+attachmentSelectColsLite+`
		FROM attachments
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND id = ANY($3::uuid[])
		ORDER BY id ASC
		FOR UPDATE`,
		userID, botID, orderedIDs,
	)
	if err != nil {
		return nil, err
	}
	found := make(map[string]Attachment, len(orderedIDs))
	for rows.Next() {
		att, scanErr := scanAttachment(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		found[att.ID] = att
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	if len(found) != len(orderedIDs) {
		return nil, ErrNotFound
	}
	for _, id := range orderedIDs {
		att := found[id]
		switch att.Status {
		case protocol.AttachmentStatusPending:
		case protocol.AttachmentStatusAttached:
			if att.MessageID == nil || *att.MessageID != messageID {
				return nil, ErrConflict
			}
		default:
			return nil, ErrConflict
		}
	}

	out := make([]Attachment, 0, len(orderedIDs))
	for idx, id := range orderedIDs {
		updated, upErr := scanAttachment(s.db.QueryRow(ctx, `
			UPDATE attachments
			SET message_id = $3::uuid,
			    sort_order = $4,
			    status = 'attached',
			    expires_at = NULL,
			    updated_at = now()
			WHERE id = $1::uuid AND user_id = $2::uuid
			RETURNING `+attachmentSelectColsLite,
			id, userID, messageID, idx,
		))
		if upErr != nil {
			return nil, upErr
		}
		out = append(out, updated)
	}
	return out, nil
}

func (s *PostgresStore) DeletePendingAttachment(ctx context.Context, userID, attachmentID string) (Attachment, error) {
	if _, err := uuid.Parse(strings.TrimSpace(attachmentID)); err != nil {
		return Attachment{}, ErrNotFound
	}
	var deleted Attachment
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		att, err := scanAttachment(ptx.db.QueryRow(ctx, `
			SELECT `+attachmentSelectColsLite+`
			FROM attachments
			WHERE id = $1::uuid AND user_id = $2::uuid
			FOR UPDATE`,
			attachmentID, userID,
		))
		if err != nil {
			return err
		}
		if att.Status != protocol.AttachmentStatusPending {
			return ErrConflict
		}
		now := time.Now().UTC()
		var gcItems []AttachmentBlobGC
		for _, key := range att.AllStorageKeys() {
			gcItems = append(gcItems, AttachmentBlobGC{
				StorageDriver: att.StorageDriver,
				StorageBucket: att.StorageBucket,
				StorageKey:    key,
				DeleteAfter:   now,
			})
		}
		if err := ptx.EnqueueAttachmentBlobGC(ctx, gcItems); err != nil {
			return err
		}
		if _, err := ptx.db.Exec(ctx, `DELETE FROM attachments WHERE id = $1::uuid AND user_id = $2::uuid`, attachmentID, userID); err != nil {
			return err
		}
		deleted = att
		return nil
	})
	if err != nil {
		return Attachment{}, err
	}
	return deleted, nil
}

func (s *PostgresStore) enqueueAndDeleteBotAttachments(ctx context.Context, userID, botID string) error {
	rows, err := s.db.Query(ctx, `
		SELECT storage_driver, storage_bucket, storage_key, scanned_page_keys
		FROM attachments
		WHERE user_id = $1::uuid AND bot_id = $2::uuid`,
		userID, botID,
	)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	var gcItems []AttachmentBlobGC
	for rows.Next() {
		var (
			driver     string
			bucket     string
			key        string
			scannedRaw []byte
		)
		if scanErr := rows.Scan(&driver, &bucket, &key, &scannedRaw); scanErr != nil {
			rows.Close()
			return scanErr
		}
		if strings.TrimSpace(key) != "" {
			gcItems = append(gcItems, AttachmentBlobGC{
				StorageDriver: driver,
				StorageBucket: bucket,
				StorageKey:    key,
				DeleteAfter:   now,
			})
		}
		var pageKeys []string
		if len(scannedRaw) > 0 && string(scannedRaw) != "null" {
			_ = json.Unmarshal(scannedRaw, &pageKeys)
		}
		for _, pk := range pageKeys {
			if strings.TrimSpace(pk) != "" {
				gcItems = append(gcItems, AttachmentBlobGC{
					StorageDriver: driver,
					StorageBucket: bucket,
					StorageKey:    pk,
					DeleteAfter:   now,
				})
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if len(gcItems) > 0 {
		if err := s.EnqueueAttachmentBlobGC(ctx, gcItems); err != nil {
			return err
		}
	}
	_, err = s.db.Exec(ctx, `DELETE FROM attachments WHERE user_id = $1::uuid AND bot_id = $2::uuid`, userID, botID)
	return err
}

func (s *PostgresStore) SweepExpiredPendingAttachments(ctx context.Context, now time.Time, limit int) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	var swept int
	err := s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		rows, err := ptx.db.Query(ctx, `
			SELECT id::text, storage_driver, storage_bucket, storage_key, scanned_page_keys
			FROM attachments
			WHERE status IN ('pending', 'deleting')
			  AND expires_at IS NOT NULL
			  AND expires_at <= $1
			ORDER BY expires_at ASC
			LIMIT $2
			FOR UPDATE SKIP LOCKED`,
			now, limit,
		)
		if err != nil {
			return err
		}
		var (
			ids     []string
			gcItems []AttachmentBlobGC
		)
		for rows.Next() {
			var (
				id         string
				driver     string
				bucket     string
				key        string
				scannedRaw []byte
			)
			if scanErr := rows.Scan(&id, &driver, &bucket, &key, &scannedRaw); scanErr != nil {
				rows.Close()
				return scanErr
			}
			ids = append(ids, id)
			if strings.TrimSpace(key) != "" {
				gcItems = append(gcItems, AttachmentBlobGC{
					StorageDriver: driver,
					StorageBucket: bucket,
					StorageKey:    key,
					DeleteAfter:   now,
				})
			}
			var pageKeys []string
			if len(scannedRaw) > 0 && string(scannedRaw) != "null" {
				_ = json.Unmarshal(scannedRaw, &pageKeys)
			}
			for _, pk := range pageKeys {
				if strings.TrimSpace(pk) != "" {
					gcItems = append(gcItems, AttachmentBlobGC{
						StorageDriver: driver,
						StorageBucket: bucket,
						StorageKey:    pk,
						DeleteAfter:   now,
					})
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		if len(ids) == 0 {
			return nil
		}
		if err := ptx.EnqueueAttachmentBlobGC(ctx, gcItems); err != nil {
			return err
		}
		tag, err := ptx.db.Exec(ctx, `DELETE FROM attachments WHERE id = ANY($1::uuid[])`, ids)
		if err != nil {
			return err
		}
		swept = int(tag.RowsAffected())
		return nil
	})
	return swept, err
}

func (s *PostgresStore) EnqueueAttachmentBlobGC(ctx context.Context, items []AttachmentBlobGC) error {
	now := time.Now().UTC()
	for _, it := range items {
		if strings.TrimSpace(it.StorageKey) == "" {
			continue
		}
		id := it.ID
		if id == "" {
			id = uuid.NewString()
		}
		driver := it.StorageDriver
		if driver == "" {
			driver = "local"
		}
		deleteAfter := it.DeleteAfter
		if deleteAfter.IsZero() {
			deleteAfter = now
		}
		if _, err := s.db.Exec(ctx, `
			INSERT INTO attachment_blob_gc (id, storage_driver, storage_bucket, storage_key, delete_after, attempts)
			VALUES ($1::uuid, $2, $3, $4, $5, $6)`,
			id, driver, it.StorageBucket, it.StorageKey, deleteAfter.UTC(), it.Attempts,
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *PostgresStore) ListDueAttachmentBlobGC(ctx context.Context, now time.Time, limit int) ([]AttachmentBlobGC, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(ctx, `
		SELECT id::text, storage_driver, storage_bucket, storage_key, delete_after, attempts, created_at
		FROM attachment_blob_gc
		WHERE delete_after <= $1
		ORDER BY delete_after ASC, id ASC
		LIMIT $2
		FOR UPDATE SKIP LOCKED`,
		now, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AttachmentBlobGC
	for rows.Next() {
		var it AttachmentBlobGC
		if err := rows.Scan(&it.ID, &it.StorageDriver, &it.StorageBucket, &it.StorageKey, &it.DeleteAfter, &it.Attempts, &it.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteAttachmentBlobGC(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM attachment_blob_gc WHERE id = $1::uuid`, id)
	return err
}

func (s *PostgresStore) MarkAttachmentBlobGCAttempt(ctx context.Context, id string, nextDeleteAfter time.Time) error {
	_, err := s.db.Exec(ctx, `
		UPDATE attachment_blob_gc
		SET attempts = attempts + 1,
		    delete_after = $2
		WHERE id = $1::uuid`,
		id, nextDeleteAfter.UTC(),
	)
	return err
}
