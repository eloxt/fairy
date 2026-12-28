package attachment

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestStorageRouter_DualDriverCoexistence_And_StrictD4BucketGuard(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 15, 8, 0, 0, 0, time.UTC)

	localDir := t.TempDir()
	localStore, err := NewLocalFSStorage(localDir)
	if err != nil {
		t.Fatalf("NewLocalFSStorage: %v", err)
	}
	router := NewStorageRouter(localStore, nil, "local")

	// 1. Upload historical file while local is active.
	localPayload := []byte("historical-local-blob-v210")
	localRef, err := router.PutNew(ctx, "user-1", "ab123456-7890-4abc-9def-1234567890ab", now, localPayload)
	if err != nil {
		t.Fatalf("PutNew local: %v", err)
	}
	if localRef.Driver != "local" || localRef.Bucket != "" {
		t.Fatalf("unexpected localRef: %+v", localRef)
	}

	// 2. Hot-reload router to S3 bucket-a.
	mockA := newMockS3Server(t, "AK_A", "SK_A_SECRET", "cn-east-1", "bucket-a", true)
	err = router.Reload(config.EffectiveAttachmentStorageConfig{
		Driver:        protocol.AttachmentStorageDriverS3,
		Source:        protocol.AttachmentStorageSourceAdmin,
		ConfigVersion: 1,
		S3: config.EffectiveAttachmentStorageS3Config{
			Endpoint:             mockA.URL(),
			Region:               "cn-east-1",
			Bucket:               "bucket-a",
			AccessKeyID:          "AK_A",
			SecretAccessKey:      "SK_A_SECRET",
			KeyPrefix:            "fairy",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	})
	if err != nil {
		t.Fatalf("Reload to S3 bucket-a: %v", err)
	}
	if router.ActiveDriver() != "s3" || router.ActiveBucket() != "bucket-a" {
		t.Fatalf("unexpected active state: driver=%s bucket=%s", router.ActiveDriver(), router.ActiveBucket())
	}

	// 3. Upload new file under S3 bucket-a.
	s3Payload := []byte("cloud-s3-blob-in-bucket-a")
	s3Ref, err := router.PutNew(ctx, "user-1", "att-s3-1", now, s3Payload)
	if err != nil {
		t.Fatalf("PutNew s3: %v", err)
	}
	if s3Ref.Driver != "s3" || s3Ref.Bucket != "bucket-a" {
		t.Fatalf("unexpected s3Ref: %+v", s3Ref)
	}

	// 4. Both historical local AND new S3 files open transparently.
	rc1, err := router.OpenForAttachment(ctx, store.Attachment{
		StorageDriver: localRef.Driver,
		StorageBucket: localRef.Bucket,
		StorageKey:    localRef.Key,
	})
	if err != nil {
		t.Fatalf("OpenForAttachment(local): %v", err)
	}
	got1, _ := io.ReadAll(rc1)
	_ = rc1.Close()
	if !bytes.Equal(got1, localPayload) {
		t.Fatalf("local payload mismatch: got %q", got1)
	}

	rc2, err := router.OpenForAttachment(ctx, store.Attachment{
		StorageDriver: s3Ref.Driver,
		StorageBucket: s3Ref.Bucket,
		StorageKey:    s3Ref.Key,
	})
	if err != nil {
		t.Fatalf("OpenForAttachment(s3): %v", err)
	}
	got2, _ := io.ReadAll(rc2)
	_ = rc2.Close()
	if !bytes.Equal(got2, s3Payload) {
		t.Fatalf("s3 payload mismatch: got %q", got2)
	}

	// 5. Switch active driver back to local -> historical S3 MUST still open and GC!
	err = router.Reload(config.EffectiveAttachmentStorageConfig{
		Driver:        protocol.AttachmentStorageDriverLocal,
		Source:        protocol.AttachmentStorageSourceAdmin,
		ConfigVersion: 2,
		S3: config.EffectiveAttachmentStorageS3Config{
			Endpoint:             mockA.URL(),
			Region:               "cn-east-1",
			Bucket:               "bucket-a",
			AccessKeyID:          "AK_A",
			SecretAccessKey:      "SK_A_SECRET",
			KeyPrefix:            "fairy",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	})
	if err != nil {
		t.Fatalf("Reload back to local: %v", err)
	}
	if router.ActiveDriver() != "local" || router.ActiveBucket() != "" {
		t.Fatalf("expected active local after switch back, got driver=%s bucket=%s", router.ActiveDriver(), router.ActiveBucket())
	}
	rc2Again, err := router.OpenForAttachment(ctx, store.Attachment{
		StorageDriver: s3Ref.Driver,
		StorageBucket: s3Ref.Bucket,
		StorageKey:    s3Ref.Key,
	})
	if err != nil {
		t.Fatalf("expected historical s3 object still readable after switch to local: %v", err)
	}
	_ = rc2Again.Close()

	// 6. Strict D4 cross-bucket guard: reload S3 to bucket-b -> reading OR deleting bucket-a
	// MUST return ErrStorageBucketMismatch and issue ZERO HTTP requests to bucket-b's mock S3!
	mockB := newMockS3Server(t, "AK_B", "SK_B_SECRET", "cn-east-1", "bucket-b", true)
	err = router.Reload(config.EffectiveAttachmentStorageConfig{
		Driver:        protocol.AttachmentStorageDriverS3,
		Source:        protocol.AttachmentStorageSourceAdmin,
		ConfigVersion: 3,
		S3: config.EffectiveAttachmentStorageS3Config{
			Endpoint:             mockB.URL(),
			Region:               "cn-east-1",
			Bucket:               "bucket-b",
			AccessKeyID:          "AK_B",
			SecretAccessKey:      "SK_B_SECRET",
			KeyPrefix:            "fairy",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	})
	if err != nil {
		t.Fatalf("Reload to bucket-b: %v", err)
	}

	if _, err := router.OpenForAttachment(ctx, store.Attachment{
		StorageDriver: "s3",
		StorageBucket: "bucket-a",
		StorageKey:    s3Ref.Key,
	}); !errors.Is(err, ErrStorageBucketMismatch) {
		t.Fatalf("expected ErrStorageBucketMismatch on cross-bucket Open, got %v", err)
	}
	if err := router.DeleteForGC(ctx, store.AttachmentBlobGC{
		StorageDriver: "s3",
		StorageBucket: "bucket-a",
		StorageKey:    s3Ref.Key,
	}); !errors.Is(err, ErrStorageBucketMismatch) {
		t.Fatalf("expected ErrStorageBucketMismatch on cross-bucket DeleteForGC, got %v", err)
	}
	if reqs := mockB.requestCount.Load(); reqs != 0 {
		t.Fatalf("D4 guard violation: expected ZERO outbound S3 HTTP calls to bucket-b, got %d", reqs)
	}
}

func TestLazyLocalFSStorage_ReadOnlyContainerWithS3ZeroLocalWrites(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod 0555 read-only directory test requires POSIX permissions")
	}
	roParent := t.TempDir()
	roDataDir := filepath.Join(roParent, "ro-attachments")
	if err := os.MkdirAll(roDataDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Chmod(roDataDir, 0o555); err != nil {
		t.Fatalf("Chmod 0555: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDataDir, 0o755) })

	// Lazy local FS storage MUST succeed construction even on a read-only mount!
	lazyLocal, err := NewLazyLocalFSStorage(filepath.Join(roDataDir, "nested-unwritable"))
	if err != nil {
		t.Fatalf("NewLazyLocalFSStorage on read-only path must not fail at startup: %v", err)
	}

	mock := newMockS3Server(t, "AK_RO", "SK_RO_SECRET", "cn-east-1", "ro-bucket", true)
	s3Store, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             mock.URL(),
		Region:               "cn-east-1",
		Bucket:               "ro-bucket",
		AccessKeyID:          "AK_RO",
		SecretAccessKey:      "SK_RO_SECRET",
		KeyPrefix:            "ro",
		PathStyle:            true,
		AllowPrivateEndpoint: true,
	})
	if err != nil {
		t.Fatalf("NewS3Storage: %v", err)
	}

	router := NewStorageRouter(lazyLocal, s3Store, "s3")
	ctx := context.Background()
	ref, err := router.PutNew(ctx, "u-ro", "att-ro-1", time.Now().UTC(), []byte("readonly-container-s3-blob"))
	if err != nil {
		t.Fatalf("PutNew under S3 with read-only local mount failed: %v", err)
	}
	rc, err := router.OpenForAttachment(ctx, store.Attachment{
		StorageDriver: ref.Driver,
		StorageBucket: ref.Bucket,
		StorageKey:    ref.Key,
	})
	if err != nil {
		t.Fatalf("OpenForAttachment under S3 failed: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != "readonly-container-s3-blob" {
		t.Fatalf("unexpected content: %q", got)
	}
	if err := router.DeleteForGC(ctx, store.AttachmentBlobGC{
		StorageDriver: ref.Driver,
		StorageBucket: ref.Bucket,
		StorageKey:    ref.Key,
	}); err != nil {
		t.Fatalf("DeleteForGC under S3 failed: %v", err)
	}

	// Verify zero files or subdirs were written inside the read-only directory.
	entries, err := os.ReadDir(roDataDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected zero local filesystem writes, found %d entries", len(entries))
	}
}

func TestStorageRouter_R1_P11_FailClosedEmptyS3Bucket(t *testing.T) {
	mock := newMockS3Server(t, "AK_GUARD", "SK_GUARD_SECRET", "cn-east-1", "bucket-active", true)
	s3Store, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             mock.URL(),
		Region:               "cn-east-1",
		Bucket:               "bucket-active",
		AccessKeyID:          "AK_GUARD",
		SecretAccessKey:      "SK_GUARD_SECRET",
		KeyPrefix:            "fairy",
		PathStyle:            true,
		AllowPrivateEndpoint: true,
	})
	if err != nil {
		t.Fatalf("NewS3Storage: %v", err)
	}
	router := NewStorageRouter(NewMemoryAttachmentStorage(), s3Store, "s3")
	ctx := context.Background()

	for _, emptyBucket := range []string{"", "   "} {
		if _, err := router.OpenForAttachment(ctx, store.Attachment{
			StorageDriver: "s3",
			StorageBucket: emptyBucket,
			StorageKey:    "fairy/u/u1/2026/12/aa/att1.bin",
		}); !errors.Is(err, ErrStorageBucketMismatch) {
			t.Fatalf("OpenForAttachment(bucket=%q): expected ErrStorageBucketMismatch, got %v", emptyBucket, err)
		}

		if err := router.DeleteForGC(ctx, store.AttachmentBlobGC{
			StorageDriver: "s3",
			StorageBucket: emptyBucket,
			StorageKey:    "fairy/u/u1/2026/12/aa/att1.bin",
		}); !errors.Is(err, ErrStorageBucketMismatch) {
			t.Fatalf("DeleteForGC(bucket=%q): expected ErrStorageBucketMismatch, got %v", emptyBucket, err)
		}

		if _, err := router.PutScannedPage(ctx, StorageObjectRef{
			Driver: "s3",
			Bucket: emptyBucket,
			Key:    "fairy/u/u1/2026/12/aa/att1.bin",
		}, "u1", "att1", 1, time.Now().UTC(), []byte("fake-jpeg")); !errors.Is(err, ErrStorageBucketMismatch) {
			t.Fatalf("PutScannedPage(bucket=%q): expected ErrStorageBucketMismatch, got %v", emptyBucket, err)
		}
	}

	if reqs := mock.requestCount.Load(); reqs != 0 {
		t.Fatalf("P1-1 fail-closed violation: expected ZERO outbound S3 HTTP requests, got %d", reqs)
	}
}
