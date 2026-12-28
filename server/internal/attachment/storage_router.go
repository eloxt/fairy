package attachment

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type storageSnapshot struct {
	activeDriver  string
	local         AttachmentStorage
	s3            *S3Storage
	configVersion int64
}

// StorageRouter atomically routes attachment writes to the active storage driver while routing
// reads and GC deletions by each record's recorded storage_driver and storage_bucket (D4).
type StorageRouter struct {
	snap atomic.Pointer[storageSnapshot]

	optsMu sync.RWMutex
	s3Opts S3StorageOptions
}

// NewStorageRouter builds a StorageRouter holding local and optional s3 backends.
func NewStorageRouter(local AttachmentStorage, s3 *S3Storage, activeDriver string) *StorageRouter {
	driver := strings.ToLower(strings.TrimSpace(activeDriver))
	if driver == "" {
		if s3 != nil && local == nil {
			driver = "s3"
		} else if local != nil {
			driver = local.Driver()
		} else {
			driver = "local"
		}
	}
	r := &StorageRouter{}
	r.snap.Store(&storageSnapshot{
		activeDriver: driver,
		local:        local,
		s3:           s3,
	})
	return r
}

// NewStorageRouterFromStorage wraps a single AttachmentStorage into a StorageRouter.
// If storage is already a *StorageRouter, it is returned directly.
func NewStorageRouterFromStorage(storage AttachmentStorage) *StorageRouter {
	if storage == nil {
		storage = NewMemoryAttachmentStorage()
	}
	if existing, ok := storage.(*StorageRouter); ok {
		return existing
	}
	if s3Store, ok := storage.(*S3Storage); ok {
		return NewStorageRouter(nil, s3Store, "s3")
	}
	return NewStorageRouter(storage, nil, storage.Driver())
}

// SetS3Options sets optional S3StorageOptions applied during future Reload calls (useful in tests).
func (r *StorageRouter) SetS3Options(opts S3StorageOptions) {
	if r == nil {
		return
	}
	r.optsMu.Lock()
	r.s3Opts = opts
	r.optsMu.Unlock()
}

func (r *StorageRouter) getS3Options() S3StorageOptions {
	if r == nil {
		return S3StorageOptions{}
	}
	r.optsMu.RLock()
	opts := r.s3Opts
	r.optsMu.RUnlock()
	return opts
}

func (r *StorageRouter) snapshot() *storageSnapshot {
	if r == nil {
		return nil
	}
	return r.snap.Load()
}

// ActiveDriver returns the active write driver ("local", "s3", or "memory").
func (r *StorageRouter) ActiveDriver() string {
	snap := r.snapshot()
	if snap == nil {
		return "local"
	}
	return snap.activeDriver
}

// ActiveBucket returns the active S3 bucket name when activeDriver == "s3", else "".
func (r *StorageRouter) ActiveBucket() string {
	snap := r.snapshot()
	if snap == nil || snap.activeDriver != "s3" || snap.s3 == nil {
		return ""
	}
	return snap.s3.Bucket()
}

// ActiveStorage returns the AttachmentStorage currently handling new uploads.
func (r *StorageRouter) ActiveStorage() AttachmentStorage {
	snap := r.snapshot()
	if snap == nil {
		return nil
	}
	if snap.activeDriver == "s3" && snap.s3 != nil {
		return snap.s3
	}
	return snap.local
}

// LocalStorage returns the local/memory fallback storage instance (may be nil).
func (r *StorageRouter) LocalStorage() AttachmentStorage {
	snap := r.snapshot()
	if snap == nil {
		return nil
	}
	return snap.local
}

// S3Storage returns the configured S3Storage instance (retained even when activeDriver == "local"
// so historical S3 objects remain readable and GC-able).
func (r *StorageRouter) S3Storage() *S3Storage {
	snap := r.snapshot()
	if snap == nil {
		return nil
	}
	return snap.s3
}

// Reload atomically updates the router snapshot from an EffectiveAttachmentStorageConfig.
// When switching back to "local", any valid S3 configuration is retained so historical S3
// attachments continue to open and GC cleanly.
func (r *StorageRouter) Reload(cfg config.EffectiveAttachmentStorageConfig) error {
	if r == nil {
		return nil
	}
	cur := r.snapshot()
	var local AttachmentStorage
	if cur != nil {
		local = cur.local
	}

	targetDriver := strings.ToLower(strings.TrimSpace(string(cfg.Driver)))
	if targetDriver == "" {
		targetDriver = string(protocol.AttachmentStorageDriverLocal)
	}

	var nextS3 *S3Storage
	if cfg.S3.IsConfigured() {
		built, err := NewS3Storage(cfg.S3, r.getS3Options())
		if err != nil {
			if targetDriver == string(protocol.AttachmentStorageDriverS3) {
				return err
			}
			// Keep previous S3 instance for historical reads/GC if local mode is active
			// and the stored S3 config could not be rebuilt.
			if cur != nil {
				nextS3 = cur.s3
			}
		} else {
			nextS3 = built
		}
	} else if targetDriver == string(protocol.AttachmentStorageDriverS3) {
		return fmt.Errorf("%w: s3 storage configuration is incomplete", ErrStorageDriverUnavailable)
	}

	if targetDriver == string(protocol.AttachmentStorageDriverLocal) && local != nil && local.Driver() != "" {
		targetDriver = local.Driver()
	}

	r.snap.Store(&storageSnapshot{
		activeDriver:  targetDriver,
		local:         local,
		s3:            nextS3,
		configVersion: cfg.ConfigVersion,
	})
	return nil
}

// PutNew writes a new attachment blob to the currently active driver and returns its StorageObjectRef.
func (r *StorageRouter) PutNew(ctx context.Context, userID, attID string, now time.Time, data []byte) (StorageObjectRef, error) {
	snap := r.snapshot()
	if snap == nil {
		return StorageObjectRef{}, ErrStorageDriverUnavailable
	}
	if snap.activeDriver == "s3" {
		if snap.s3 == nil {
			return StorageObjectRef{}, fmt.Errorf("%w: s3 storage not initialized", ErrStorageDriverUnavailable)
		}
		key := BuildS3StorageKey(snap.s3.KeyPrefix(), userID, attID, now)
		if err := snap.s3.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
			return StorageObjectRef{}, err
		}
		return StorageObjectRef{
			Driver: "s3",
			Bucket: snap.s3.Bucket(),
			Key:    key,
		}, nil
	}
	if snap.local == nil {
		return StorageObjectRef{}, fmt.Errorf("%w: local storage not initialized", ErrStorageDriverUnavailable)
	}
	key := BuildStorageKey(now, attID)
	if err := snap.local.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
		return StorageObjectRef{}, err
	}
	return StorageObjectRef{
		Driver: snap.local.Driver(),
		Bucket: snap.local.Bucket(),
		Key:    key,
	}, nil
}

// PutScannedPage writes an extracted scanned PDF page JPEG using the same driver/bucket as primaryRef.
func (r *StorageRouter) PutScannedPage(ctx context.Context, primaryRef StorageObjectRef, userID, attID string, page int, now time.Time, data []byte) (StorageObjectRef, error) {
	snap := r.snapshot()
	if snap == nil {
		return StorageObjectRef{}, ErrStorageDriverUnavailable
	}
	if strings.EqualFold(strings.TrimSpace(primaryRef.Driver), "s3") {
		if snap.s3 == nil {
			return StorageObjectRef{}, fmt.Errorf("%w: s3 storage not initialized", ErrStorageDriverUnavailable)
		}
		primaryBucket := strings.TrimSpace(primaryRef.Bucket)
		if primaryBucket == "" || primaryBucket != snap.s3.Bucket() {
			return StorageObjectRef{}, fmt.Errorf("%w: primary bucket %q != active s3 bucket %q",
				ErrStorageBucketMismatch, primaryBucket, snap.s3.Bucket())
		}
		key := BuildS3ScannedPageKey(snap.s3.KeyPrefix(), userID, attID, page, now)
		if err := snap.s3.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
			return StorageObjectRef{}, err
		}
		return StorageObjectRef{
			Driver: "s3",
			Bucket: snap.s3.Bucket(),
			Key:    key,
		}, nil
	}
	if snap.local == nil {
		return StorageObjectRef{}, fmt.Errorf("%w: local storage not initialized", ErrStorageDriverUnavailable)
	}
	key := BuildScannedPageKey(now, attID, page)
	if err := snap.local.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
		return StorageObjectRef{}, err
	}
	return StorageObjectRef{
		Driver: snap.local.Driver(),
		Bucket: snap.local.Bucket(),
		Key:    key,
	}, nil
}

// OpenForAttachment opens the physical blob for att by routing on att.StorageDriver and enforcing
// strict D4 bucket provenance checking before issuing any S3 GetObject request.
func (r *StorageRouter) OpenForAttachment(ctx context.Context, att store.Attachment) (io.ReadCloser, error) {
	snap := r.snapshot()
	if snap == nil {
		return nil, ErrStorageDriverUnavailable
	}
	driver := strings.ToLower(strings.TrimSpace(att.StorageDriver))
	if driver == "" {
		driver = "local"
	}
	if driver == "s3" {
		if snap.s3 == nil {
			return nil, fmt.Errorf("%w: s3 storage is not configured", ErrStorageDriverUnavailable)
		}
		attBucket := strings.TrimSpace(att.StorageBucket)
		if attBucket == "" || attBucket != snap.s3.Bucket() {
			return nil, fmt.Errorf("%w: attachment bucket %q does not match active s3 bucket %q",
				ErrStorageBucketMismatch, attBucket, snap.s3.Bucket())
		}
		return snap.s3.Open(ctx, att.StorageKey)
	}
	if snap.local == nil {
		return nil, fmt.Errorf("%w: local storage is not configured", ErrStorageDriverUnavailable)
	}
	return snap.local.Open(ctx, att.StorageKey)
}

// DeleteForGC removes a queued attachment_blob_gc object by routing on item.StorageDriver and
// enforcing strict D4 bucket provenance checking before issuing any S3 DeleteObject request.
func (r *StorageRouter) DeleteForGC(ctx context.Context, item store.AttachmentBlobGC) error {
	snap := r.snapshot()
	if snap == nil {
		return ErrStorageDriverUnavailable
	}
	driver := strings.ToLower(strings.TrimSpace(item.StorageDriver))
	if driver == "" {
		driver = "local"
	}
	if driver == "s3" {
		if snap.s3 == nil {
			return fmt.Errorf("%w: s3 storage is not configured", ErrStorageDriverUnavailable)
		}
		itemBucket := strings.TrimSpace(item.StorageBucket)
		if itemBucket == "" || itemBucket != snap.s3.Bucket() {
			return fmt.Errorf("%w: gc item bucket %q does not match active s3 bucket %q",
				ErrStorageBucketMismatch, itemBucket, snap.s3.Bucket())
		}
		return snap.s3.Delete(ctx, item.StorageKey)
	}
	if snap.local == nil {
		return fmt.Errorf("%w: local storage is not configured", ErrStorageDriverUnavailable)
	}
	return snap.local.Delete(ctx, item.StorageKey)
}

// DeleteRef removes a single StorageObjectRef (used for rollback cleanup during Upload).
func (r *StorageRouter) DeleteRef(ctx context.Context, ref StorageObjectRef) error {
	return r.DeleteForGC(ctx, store.AttachmentBlobGC{
		StorageDriver: ref.Driver,
		StorageBucket: ref.Bucket,
		StorageKey:    ref.Key,
	})
}

// --- AttachmentStorage interface adapter for backward compatibility ---

func (r *StorageRouter) Driver() string {
	return r.ActiveDriver()
}

func (r *StorageRouter) Bucket() string {
	return r.ActiveBucket()
}

func (r *StorageRouter) Put(ctx context.Context, key string, rd io.Reader, size int64) error {
	st := r.ActiveStorage()
	if st == nil {
		return ErrStorageDriverUnavailable
	}
	return st.Put(ctx, key, rd, size)
}

func (r *StorageRouter) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	snap := r.snapshot()
	if snap == nil {
		return nil, ErrStorageDriverUnavailable
	}
	// If key matches strict local pattern and local storage is available, prefer local when
	// active driver is s3 and s3 does not hold local-format keys.
	if snap.activeDriver == "s3" && snap.s3 != nil {
		if ValidateStorageKey(key) == nil && snap.local != nil {
			if rc, err := snap.local.Open(ctx, key); err == nil {
				return rc, nil
			}
		}
		return snap.s3.Open(ctx, key)
	}
	if snap.local != nil {
		if ValidateStorageKey(key) != nil && snap.s3 != nil {
			return snap.s3.Open(ctx, key)
		}
		return snap.local.Open(ctx, key)
	}
	if snap.s3 != nil {
		return snap.s3.Open(ctx, key)
	}
	return nil, ErrStorageDriverUnavailable
}

func (r *StorageRouter) Delete(ctx context.Context, key string) error {
	st := r.ActiveStorage()
	if st == nil {
		return ErrStorageDriverUnavailable
	}
	return st.Delete(ctx, key)
}

func (r *StorageRouter) Exists(ctx context.Context, key string) (bool, error) {
	st := r.ActiveStorage()
	if st == nil {
		return false, ErrStorageDriverUnavailable
	}
	return st.Exists(ctx, key)
}
