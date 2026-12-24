package attachment

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	PendingAttachmentTTL = 24 * time.Hour
	blobGCMaxBackoff     = 30 * time.Minute
)

// Service manages attachment uploads, authorization-isolated downloads, pending deletions, and orphan GC.
type Service struct {
	store   store.Store
	storage AttachmentStorage
	nowFn   func() time.Time
}

func NewService(st store.Store, storage AttachmentStorage) *Service {
	if storage == nil {
		storage = NewMemoryAttachmentStorage()
	}
	return &Service{
		store:   st,
		storage: storage,
		nowFn:   time.Now,
	}
}

func (s *Service) SetNowFunc(fn func() time.Time) {
	s.nowFn = fn
}

func (s *Service) Storage() AttachmentStorage {
	return s.storage
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Upload validates, parses, persists the physical blob(s), and creates a pending attachment row scoped to (userID, botID).
func (s *Service) Upload(ctx context.Context, userID, botID, filename, declaredContentType string, data []byte) (protocol.AttachmentDTO, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AttachmentDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return protocol.AttachmentDTO{}, err
	}

	parsed, err := ParseUpload(ctx, filename, declaredContentType, data)
	if err != nil {
		return protocol.AttachmentDTO{}, err
	}

	now := s.now()
	attID := uuid.NewString()
	storageKey := BuildStorageKey(now, attID)

	writtenKeys := make([]string, 0, 1+len(parsed.ScannedPageImages))
	cleanupBlobs := func() {
		for _, k := range writtenKeys {
			_ = s.storage.Delete(context.Background(), k)
		}
	}

	if err := s.storage.Put(ctx, storageKey, bytes.NewReader(data), int64(len(data))); err != nil {
		return protocol.AttachmentDTO{}, fmt.Errorf("persist attachment blob: %w", err)
	}
	writtenKeys = append(writtenKeys, storageKey)

	var scannedKeys []string
	for idx, pageJPG := range parsed.ScannedPageImages {
		if idx >= protocol.MaxScannedPDFPages {
			break
		}
		pageKey := BuildScannedPageKey(now, attID, idx+1)
		if err := s.storage.Put(ctx, pageKey, bytes.NewReader(pageJPG), int64(len(pageJPG))); err != nil {
			cleanupBlobs()
			return protocol.AttachmentDTO{}, fmt.Errorf("persist scanned pdf page blob: %w", err)
		}
		writtenKeys = append(writtenKeys, pageKey)
		scannedKeys = append(scannedKeys, pageKey)
	}

	expiresAt := now.Add(PendingAttachmentTTL)
	created, err := s.store.CreateAttachment(ctx, store.Attachment{
		ID:                  attID,
		UserID:              userID,
		BotID:               botID,
		Kind:                parsed.Kind,
		Filename:            parsed.Filename,
		MIMEType:            parsed.MIMEType,
		SizeBytes:           parsed.SizeBytes,
		SHA256:              parsed.SHA256,
		StorageDriver:       s.storage.Driver(),
		StorageKey:          storageKey,
		Width:               parsed.Width,
		Height:              parsed.Height,
		PageCount:           parsed.PageCount,
		ThumbMIMEType:       parsed.ThumbMIMEType,
		ThumbData:           parsed.ThumbData,
		ExtractedText:       parsed.ExtractedText,
		ExtractedTruncated:  parsed.ExtractedTruncated,
		ExtractedTokenCount: parsed.ExtractedTokenCount,
		SummaryPlaceholder:  parsed.SummaryPlaceholder,
		IsScannedPDF:        parsed.IsScannedPDF,
		ScannedPageKeys:     scannedKeys,
		ParseWarning:        parsed.ParseWarning,
		Status:              protocol.AttachmentStatusPending,
		ExpiresAt:           &expiresAt,
		CreatedAt:           now,
		UpdatedAt:           now,
	})
	if err != nil {
		cleanupBlobs()
		return protocol.AttachmentDTO{}, err
	}
	return created.ToDTO(), nil
}

// DeletePending deletes an unattached pending attachment belonging to userID and deletes its physical blobs.
func (s *Service) DeletePending(ctx context.Context, userID, attachmentID string) error {
	_, err := s.store.DeletePendingAttachment(ctx, userID, attachmentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "attachment not found")
		}
		if errors.Is(err, store.ErrConflict) {
			return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "已发送的附件无法直接删除")
		}
		return err
	}
	// Best-effort immediate physical blob cleanup (durable GC queue guarantees retry if anything fails).
	_, _ = s.FlushBlobGC(context.Background(), s.now(), 20)
	return nil
}

// OpenContentForAttachment opens the raw blob stream for an already-authorized attachment record.
func (s *Service) OpenContentForAttachment(ctx context.Context, att store.Attachment) (io.ReadCloser, error) {
	rc, err := s.storage.Open(ctx, att.StorageKey)
	if err != nil {
		if errors.Is(err, ErrBlobNotFound) {
			return nil, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "attachment content not found")
		}
		return nil, err
	}
	return rc, nil
}

// GetContent verifies user ownership and opens the raw blob stream.
func (s *Service) GetContent(ctx context.Context, userID, attachmentID string) (store.Attachment, io.ReadCloser, error) {
	att, err := s.GetMetadata(ctx, userID, attachmentID)
	if err != nil {
		return store.Attachment{}, nil, err
	}
	rc, err := s.OpenContentForAttachment(ctx, att)
	if err != nil {
		return store.Attachment{}, nil, err
	}
	return att, rc, nil
}

// GetMetadata verifies user ownership and returns the attachment record (without opening the blob).
func (s *Service) GetMetadata(ctx context.Context, userID, attachmentID string) (store.Attachment, error) {
	att, err := s.store.GetAttachmentByID(ctx, userID, attachmentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Attachment{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "attachment not found")
		}
		return store.Attachment{}, err
	}
	return att, nil
}

// GetThumbnail verifies user ownership and returns the thumbnail bytes for image attachments.
func (s *Service) GetThumbnail(ctx context.Context, userID, attachmentID string) (store.Attachment, error) {
	att, err := s.store.GetAttachmentByID(ctx, userID, attachmentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Attachment{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "attachment not found")
		}
		return store.Attachment{}, err
	}
	if att.Kind != protocol.AttachmentKindImage || len(att.ThumbData) == 0 {
		return store.Attachment{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "thumbnail not available")
	}
	return att, nil
}

// RunGC sweeps expired pending attachments (>24h) into attachment_blob_gc and deletes due physical blobs.
func (s *Service) RunGC(ctx context.Context, now time.Time) (int, int, error) {
	if now.IsZero() {
		now = s.now()
	} else {
		now = now.UTC()
	}
	swept, err := s.store.SweepExpiredPendingAttachments(ctx, now, 200)
	if err != nil {
		return 0, 0, err
	}
	deleted, err := s.FlushBlobGC(ctx, now, 200)
	return swept, deleted, err
}

// FlushBlobGC processes due entries in attachment_blob_gc inside a transaction (using FOR UPDATE SKIP LOCKED
// in PostgresStore) so concurrent workers never delete the same batch of GC rows simultaneously.
func (s *Service) FlushBlobGC(ctx context.Context, now time.Time, limit int) (int, error) {
	if now.IsZero() {
		now = s.now()
	} else {
		now = now.UTC()
	}
	deleted := 0
	var firstErr error
	txErr := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		items, err := tx.ListDueAttachmentBlobGC(ctx, now, limit)
		if err != nil {
			return err
		}
		for _, it := range items {
			if err := ctx.Err(); err != nil {
				firstErr = err
				return nil
			}
			if strings.TrimSpace(it.StorageKey) != "" {
				if delErr := s.storage.Delete(ctx, it.StorageKey); delErr != nil && !errors.Is(delErr, ErrBlobNotFound) {
					backoff := time.Minute * time.Duration(1<<min(it.Attempts, 5))
					if backoff > blobGCMaxBackoff {
						backoff = blobGCMaxBackoff
					}
					_ = tx.MarkAttachmentBlobGCAttempt(ctx, it.ID, now.Add(backoff))
					if firstErr == nil {
						firstErr = delErr
					}
					continue
				}
			}
			if err := tx.DeleteAttachmentBlobGC(ctx, it.ID); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			deleted++
		}
		return nil
	})
	if txErr != nil {
		return deleted, txErr
	}
	return deleted, firstErr
}
