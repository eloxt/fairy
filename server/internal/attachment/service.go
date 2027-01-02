package attachment

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	store  store.Store
	router *StorageRouter
	nowFn  func() time.Time
}

func NewService(st store.Store, storage AttachmentStorage) *Service {
	if storage == nil {
		storage = NewMemoryAttachmentStorage()
	}
	return &Service{
		store:  st,
		router: NewStorageRouterFromStorage(storage),
		nowFn:  time.Now,
	}
}

// NewServiceWithRouter constructs an attachment Service backed by a dual-driver StorageRouter.
func NewServiceWithRouter(st store.Store, router *StorageRouter) *Service {
	if router == nil {
		router = NewStorageRouterFromStorage(NewMemoryAttachmentStorage())
	}
	return &Service{
		store:  st,
		router: router,
		nowFn:  time.Now,
	}
}

// SetStorageRouter replaces the underlying StorageRouter (must be called during initialization).
func (s *Service) SetStorageRouter(router *StorageRouter) {
	if router == nil {
		return
	}
	s.router = router
}

// Router returns the service's StorageRouter.
func (s *Service) Router() *StorageRouter {
	return s.router
}

func (s *Service) SetNowFunc(fn func() time.Time) {
	s.nowFn = fn
}

func (s *Service) Storage() AttachmentStorage {
	if s.router == nil {
		return nil
	}
	return s.router.ActiveStorage()
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Upload validates, parses, persists the physical blob(s), and creates a pending attachment row scoped to (userID, botID).
func (s *Service) Upload(ctx context.Context, userID, botID, filename, declaredContentType string, data []byte) (protocol.AttachmentDTO, error) {
	now := s.now()
	expiresAt := now.Add(PendingAttachmentTTL)
	return s.saveAttachment(ctx, userID, botID, filename, declaredContentType, data, protocol.AttachmentStatusPending, &expiresAt, now)
}

// SaveInternalAttached validates, parses, persists the physical blob(s), and creates an immediately
// attached row scoped to (userID, botID) without a 24h pending expiration. Used by server-side tools
// such as email_download_attachment so attachment_read / attachment_search can inspect the saved file immediately.
func (s *Service) SaveInternalAttached(ctx context.Context, userID, botID, filename, declaredContentType string, data []byte) (protocol.AttachmentDTO, error) {
	created, err := s.saveAttachmentRow(ctx, userID, botID, filename, declaredContentType, data, protocol.AttachmentStatusAttached, nil, s.now())
	if err != nil {
		return protocol.AttachmentDTO{}, err
	}
	return created.ToDTO(), nil
}

// SaveSkillAssetAttachment materializes a skill binary template asset into an attached conversation attachment
// scoped to (userID, botID) so attachment_read / attachment_search can inspect it directly.
func (s *Service) SaveSkillAssetAttachment(ctx context.Context, userID, botID, filename, mimeType string, data []byte) (store.Attachment, error) {
	return s.saveAttachmentRow(ctx, userID, botID, filename, mimeType, data, protocol.AttachmentStatusAttached, nil, s.now())
}

// ReadAttachmentBytes verifies ownership and reads the full raw attachment bytes (bounded by MaxDocumentAttachmentBytes).
func (s *Service) ReadAttachmentBytes(ctx context.Context, userID, attachmentID string) (store.Attachment, []byte, error) {
	att, rc, err := s.GetContent(ctx, userID, attachmentID)
	if err != nil {
		return store.Attachment{}, nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, protocol.MaxDocumentAttachmentBytes+1))
	if err != nil {
		return store.Attachment{}, nil, fmt.Errorf("read attachment content: %w", err)
	}
	if int64(len(data)) > protocol.MaxDocumentAttachmentBytes {
		return store.Attachment{}, nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "attachment exceeds maximum allowed size")
	}
	return att, data, nil
}

func (s *Service) saveAttachment(
	ctx context.Context,
	userID, botID, filename, declaredContentType string,
	data []byte,
	status protocol.AttachmentStatus,
	expiresAt *time.Time,
	now time.Time,
) (protocol.AttachmentDTO, error) {
	created, err := s.saveAttachmentRow(ctx, userID, botID, filename, declaredContentType, data, status, expiresAt, now)
	if err != nil {
		return protocol.AttachmentDTO{}, err
	}
	return created.ToDTO(), nil
}

func (s *Service) saveAttachmentRow(
	ctx context.Context,
	userID, botID, filename, declaredContentType string,
	data []byte,
	status protocol.AttachmentStatus,
	expiresAt *time.Time,
	now time.Time,
) (store.Attachment, error) {
	if _, err := s.store.GetBotByID(ctx, userID, botID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Attachment{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "bot not found")
		}
		return store.Attachment{}, err
	}

	parsed, err := ParseUpload(ctx, filename, declaredContentType, data)
	if err != nil {
		return store.Attachment{}, err
	}

	attID := uuid.NewString()

	writtenRefs := make([]StorageObjectRef, 0, 1+len(parsed.ScannedPageImages))
	cleanupBlobs := func() {
		for _, ref := range writtenRefs {
			_ = s.router.DeleteRef(context.Background(), ref)
		}
	}

	primaryRef, err := s.router.PutNew(ctx, userID, attID, now, data)
	if err != nil {
		return store.Attachment{}, fmt.Errorf("persist attachment blob: %w", err)
	}
	writtenRefs = append(writtenRefs, primaryRef)

	var scannedKeys []string
	for idx, pageJPG := range parsed.ScannedPageImages {
		if idx >= protocol.MaxScannedPDFPages {
			break
		}
		pageRef, pErr := s.router.PutScannedPage(ctx, primaryRef, userID, attID, idx+1, now, pageJPG)
		if pErr != nil {
			cleanupBlobs()
			return store.Attachment{}, fmt.Errorf("persist scanned pdf page blob: %w", pErr)
		}
		writtenRefs = append(writtenRefs, pageRef)
		scannedKeys = append(scannedKeys, pageRef.Key)
	}

	created, err := s.store.CreateAttachment(ctx, store.Attachment{
		ID:                  attID,
		UserID:              userID,
		BotID:               botID,
		Kind:                parsed.Kind,
		Filename:            parsed.Filename,
		MIMEType:            parsed.MIMEType,
		SizeBytes:           parsed.SizeBytes,
		SHA256:              parsed.SHA256,
		StorageDriver:       primaryRef.Driver,
		StorageBucket:       primaryRef.Bucket,
		StorageKey:          primaryRef.Key,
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
		IsEncrypted:         parsed.IsEncrypted,
		EXIFOriented:        parsed.EXIFOriented,
		TextEncoding:        parsed.TextEncoding,
		ScannedPageKeys:     scannedKeys,
		ParseWarning:        parsed.ParseWarning,
		Status:              status,
		ExpiresAt:           expiresAt,
		CreatedAt:           now,
		UpdatedAt:           now,
	})
	if err != nil {
		cleanupBlobs()
		return store.Attachment{}, err
	}
	return created, nil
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

// OpenContentForAttachment opens the raw blob stream for an already-authorized attachment record,
// routing by att.StorageDriver and enforcing strict D4 bucket provenance checking.
func (s *Service) OpenContentForAttachment(ctx context.Context, att store.Attachment) (io.ReadCloser, error) {
	rc, err := s.router.OpenForAttachment(ctx, att)
	if err != nil {
		if errors.Is(err, ErrBlobNotFound) {
			return nil, &httpx.AppError{
				HTTPStatus: http.StatusNotFound,
				Code:       protocol.ErrNotFound,
				Message:    "attachment content not found",
				Err:        err,
			}
		}
		if errors.Is(err, ErrStorageBucketMismatch) {
			slog.Warn("blocked cross-bucket attachment read",
				"attachment_id", att.ID,
				"storage_driver", att.StorageDriver,
				"attachment_bucket", att.StorageBucket,
				"active_bucket", s.router.ActiveBucket(),
			)
			return nil, &httpx.AppError{
				HTTPStatus: http.StatusNotFound,
				Code:       protocol.ErrNotFound,
				Message:    "附件所在存储空间与当前对象存储配置不一致，无法读取旧空间中的文件",
				Err:        err,
			}
		}
		if errors.Is(err, ErrStorageDriverUnavailable) {
			return nil, &httpx.AppError{
				HTTPStatus: http.StatusServiceUnavailable,
				Code:       protocol.ErrInternal,
				Message:    "附件存储驱动暂不可用",
				Err:        err,
			}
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
				if delErr := s.router.DeleteForGC(ctx, it); delErr != nil && !errors.Is(delErr, ErrBlobNotFound) {
					var backoff time.Duration
					if errors.Is(delErr, ErrStorageBucketMismatch) {
						slog.Warn("skipped cross-bucket attachment blob gc deletion",
							"gc_id", it.ID,
							"storage_driver", it.StorageDriver,
							"item_bucket", it.StorageBucket,
							"active_bucket", s.router.ActiveBucket(),
						)
						backoff = blobGCMaxBackoff
					} else {
						backoff = time.Minute * time.Duration(1<<min(it.Attempts, 5))
						if backoff > blobGCMaxBackoff {
							backoff = blobGCMaxBackoff
						}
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
