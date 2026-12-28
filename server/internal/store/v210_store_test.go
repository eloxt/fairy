package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV210MemoryStore_AttachmentMetadataAndStorageBucketGC(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	user, err := st.CreateUser(ctx, User{
		Email:        "v210@example.com",
		PasswordHash: "hash",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	bot, err := st.CreateBot(ctx, Bot{
		UserID: user.ID,
		Name:   "V210 Bot",
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	pages := 12
	w, h := 1080, 1920
	exp := time.Now().UTC().Add(-time.Minute)

	// 1. Round-trip all 4 V2.10 columns via Create/Get/List/Bind.
	att1, err := st.CreateAttachment(ctx, Attachment{
		UserID:        user.ID,
		BotID:         bot.ID,
		Kind:          protocol.AttachmentKindDocument,
		Filename:      "report_gbk.csv",
		MIMEType:      "text/csv; charset=utf-8",
		SizeBytes:     2048,
		SHA256:        "abc123",
		StorageDriver: "s3",
		StorageBucket: "fairy-prod-bucket",
		StorageKey:    "fairy/u/" + user.ID + "/2026/12/ab/att1.bin",
		PageCount:     &pages,
		IsEncrypted:   true,
		EXIFOriented:  false,
		TextEncoding:  "gb18030",
		Status:        protocol.AttachmentStatusPending,
	})
	if err != nil {
		t.Fatalf("CreateAttachment att1: %v", err)
	}
	got, err := st.GetAttachmentByID(ctx, user.ID, att1.ID)
	if err != nil {
		t.Fatalf("GetAttachmentByID: %v", err)
	}
	if !got.IsEncrypted || got.EXIFOriented || got.TextEncoding != "gb18030" || got.StorageBucket != "fairy-prod-bucket" {
		t.Fatalf("unexpected V2.10 fields on GetAttachmentByID: %+v", got)
	}

	listed, err := st.ListAttachmentsByIDs(ctx, user.ID, []string{att1.ID})
	if err != nil || len(listed) != 1 || listed[0].StorageBucket != "fairy-prod-bucket" || listed[0].TextEncoding != "gb18030" || !listed[0].IsEncrypted {
		t.Fatalf("unexpected ListAttachmentsByIDs result: len=%d err=%v got=%+v", len(listed), err, listed)
	}

	msgID := uuid.NewString()
	bound, err := st.BindAttachmentsToMessage(ctx, user.ID, bot.ID, msgID, []string{att1.ID})
	if err != nil || len(bound) != 1 || bound[0].StorageBucket != "fairy-prod-bucket" || !bound[0].IsEncrypted {
		t.Fatalf("unexpected BindAttachmentsToMessage result: len=%d err=%v got=%+v", len(bound), err, bound)
	}

	byMsg, err := st.ListAttachmentsByMessageIDs(ctx, user.ID, []string{msgID})
	if err != nil || len(byMsg[msgID]) != 1 || byMsg[msgID][0].TextEncoding != "gb18030" || byMsg[msgID][0].StorageBucket != "fairy-prod-bucket" {
		t.Fatalf("unexpected ListAttachmentsByMessageIDs: %+v err=%v", byMsg, err)
	}

	// 2. Pending delete propagates storage_bucket to attachment_blob_gc.
	attPending, err := st.CreateAttachment(ctx, Attachment{
		UserID:          user.ID,
		BotID:           bot.ID,
		Kind:            protocol.AttachmentKindImage,
		Filename:        "portrait.jpg",
		MIMEType:        "image/jpeg",
		SizeBytes:       4096,
		SHA256:          "def456",
		StorageDriver:   "s3",
		StorageBucket:   "bucket-pending",
		StorageKey:      "u/" + user.ID + "/2026/12/de/pending.bin",
		Width:           &w,
		Height:          &h,
		EXIFOriented:    true,
		ScannedPageKeys: []string{"u/" + user.ID + "/2026/12/de/pending_p1.jpg"},
		Status:          protocol.AttachmentStatusPending,
	})
	if err != nil {
		t.Fatalf("CreateAttachment attPending: %v", err)
	}
	if !attPending.EXIFOriented {
		t.Fatalf("expected EXIFOriented=true")
	}
	if _, err := st.DeletePendingAttachment(ctx, user.ID, attPending.ID); err != nil {
		t.Fatalf("DeletePendingAttachment: %v", err)
	}

	// 3. SweepExpiredPendingAttachments propagates storage_bucket.
	if _, err := st.CreateAttachment(ctx, Attachment{
		UserID:        user.ID,
		BotID:         bot.ID,
		Kind:          protocol.AttachmentKindDocument,
		Filename:      "expired.xlsx",
		MIMEType:      protocol.AttachmentMIMEXLSX,
		SizeBytes:     1024,
		SHA256:        "exp789",
		StorageDriver: "s3",
		StorageBucket: "bucket-expired",
		StorageKey:    "u/" + user.ID + "/2026/12/ex/expired.bin",
		Status:        protocol.AttachmentStatusPending,
		ExpiresAt:     &exp,
	}); err != nil {
		t.Fatalf("CreateAttachment expired: %v", err)
	}
	swept, err := st.SweepExpiredPendingAttachments(ctx, time.Now().UTC(), 10)
	if err != nil || swept != 1 {
		t.Fatalf("SweepExpiredPendingAttachments swept=%d err=%v", swept, err)
	}

	// 4. DeleteBotIsolated propagates storage_bucket for bound attachments.
	if err := st.DeleteBotIsolated(ctx, user.ID, bot.ID); err != nil {
		t.Fatalf("DeleteBotIsolated: %v", err)
	}

	gcItems, err := st.ListDueAttachmentBlobGC(ctx, time.Now().UTC().Add(time.Second), 50)
	if err != nil {
		t.Fatalf("ListDueAttachmentBlobGC: %v", err)
	}
	// Expect 4 GC items: pending main + pending scanned page + expired + bound bot attachment.
	if len(gcItems) != 4 {
		t.Fatalf("expected 4 blob GC items, got %d: %+v", len(gcItems), gcItems)
	}
	bucketByKey := make(map[string]string, len(gcItems))
	for _, it := range gcItems {
		if it.StorageDriver != "s3" {
			t.Fatalf("expected storage_driver=s3, got %+v", it)
		}
		bucketByKey[it.StorageKey] = it.StorageBucket
	}
	wantBuckets := map[string]string{
		"u/" + user.ID + "/2026/12/de/pending.bin":          "bucket-pending",
		"u/" + user.ID + "/2026/12/de/pending_p1.jpg":       "bucket-pending",
		"u/" + user.ID + "/2026/12/ex/expired.bin":          "bucket-expired",
		"fairy/u/" + user.ID + "/2026/12/ab/att1.bin":       "fairy-prod-bucket",
	}
	for k, wantBucket := range wantBuckets {
		if gotBucket := bucketByKey[k]; gotBucket != wantBucket {
			t.Errorf("GC item %q storage_bucket = %q, want %q", k, gotBucket, wantBucket)
		}
	}
}

func TestV210PostgresSQL_IncludesNewAttachmentColumnsAndStorageBucketGC(t *testing.T) {
	raw, err := os.ReadFile("postgres_v21.go")
	if err != nil {
		t.Fatalf("read postgres_v21.go: %v", err)
	}
	src := string(raw)
	required := []string{
		"storage_driver, storage_bucket, storage_key",
		"is_encrypted, exif_oriented, text_encoding",
		"INSERT INTO attachment_blob_gc (id, storage_driver, storage_bucket, storage_key, delete_after, attempts)",
		"SELECT id::text, storage_driver, storage_bucket, storage_key, delete_after, attempts, created_at",
		"SELECT storage_driver, storage_bucket, storage_key, scanned_page_keys",
		"SELECT id::text, storage_driver, storage_bucket, storage_key, scanned_page_keys",
	}
	for _, needle := range required {
		if !strings.Contains(src, needle) {
			t.Errorf("postgres_v21.go missing expected V2.10 SQL fragment: %s", needle)
		}
	}
}
