package attachment

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type v210ServiceTestEnv struct {
	svc        *Service
	mux        *http.ServeMux
	memStore   *store.MemoryStore
	u1ID       string
	u1Token    string
	u1BotID    string
	u2ID       string
	u2Token    string
}

func setupV210StorageServiceEnv(t *testing.T, router *StorageRouter) *v210ServiceTestEnv {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = bus.Close()
		_ = cache.Close()
	})
	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
		JWTSecret:       "v210-storage-service-test-secret!",
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 24 * time.Hour,
	})
	if err := authSvc.BootstrapOwner(ctx, "owner@v210.test", "OwnerPass123!", "Owner"); err != nil {
		t.Fatalf("BootstrapOwner: %v", err)
	}
	login1, err := authSvc.Login(ctx, protocol.LoginRequest{
		Email:    "owner@v210.test",
		Password: "OwnerPass123!",
		DeviceID: "dev-1",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Login owner: %v", err)
	}
	bot, _, err := st.EnsureDefaultBot(ctx, login1.User.ID, nil)
	if err != nil {
		t.Fatalf("EnsureDefaultBot: %v", err)
	}

	reg2, err := authSvc.Register(ctx, protocol.RegisterRequest{
		Email:    "member@v210.test",
		Password: "MemberPass123!",
		Nickname: "Member",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Register member: %v", err)
	}
	if _, err := st.UpdateUserStatus(ctx, reg2.User.ID, protocol.UserStatusActive, nil, nil, false); err != nil {
		t.Fatalf("activate member: %v", err)
	}
	login2, err := authSvc.Login(ctx, protocol.LoginRequest{
		Email:    "member@v210.test",
		Password: "MemberPass123!",
		DeviceID: "dev-2",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Login member: %v", err)
	}

	svc := NewServiceWithRouter(st, router)
	handler := NewHandler(svc, authSvc)
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	return &v210ServiceTestEnv{
		svc:      svc,
		mux:      mux,
		memStore: st,
		u1ID:     login1.User.ID,
		u1Token:  login1.AccessToken,
		u1BotID:  bot.ID,
		u2ID:     login2.User.ID,
		u2Token:  login2.AccessToken,
	}
}

func TestV210_ServiceAndHandler_S3UploadDownloadSecurityHeadersAndGC(t *testing.T) {
	ctx := context.Background()
	localStore := NewMemoryAttachmentStorage()
	mockS3 := newMockS3Server(t, "AK_SVC", "SK_SVC_SECRET_1234", "cn-east-1", "fairy-prod", true)
	s3Store, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             mockS3.URL(),
		Region:               "cn-east-1",
		Bucket:               "fairy-prod",
		AccessKeyID:          "AK_SVC",
		SecretAccessKey:      "SK_SVC_SECRET_1234",
		KeyPrefix:            "prod/att",
		PathStyle:            true,
		AllowPrivateEndpoint: true,
	})
	if err != nil {
		t.Fatalf("NewS3Storage: %v", err)
	}
	router := NewStorageRouter(localStore, s3Store, "s3")
	env := setupV210StorageServiceEnv(t, router)

	// 1. Upload HTML document -> stored in S3 with bucket + tenant key.
	htmlBody := []byte("<!doctype html><html><body><script>alert(1)</script><p>Safe</p></body></html>")
	dto, err := env.svc.Upload(ctx, env.u1ID, env.u1BotID, "export.html", "text/html", htmlBody)
	if err != nil {
		t.Fatalf("Upload html: %v", err)
	}
	attRec, err := env.memStore.GetAttachmentByID(ctx, env.u1ID, dto.ID)
	if err != nil {
		t.Fatalf("GetAttachmentByID: %v", err)
	}
	if attRec.StorageDriver != "s3" || attRec.StorageBucket != "fairy-prod" {
		t.Fatalf("expected s3/fairy-prod persisted, got driver=%q bucket=%q", attRec.StorageDriver, attRec.StorageBucket)
	}
	if !strings.HasPrefix(attRec.StorageKey, "prod/att/u/") {
		t.Fatalf("expected tenant-isolated S3 key, got %q", attRec.StorageKey)
	}

	// 2. Owner downloads -> receives attachment disposition, nosniff, CSP sandbox, and forced text/plain!
	req := httptest.NewRequest(http.MethodGet, "/v1/attachments/"+dto.ID+"/content", nil)
	req.Header.Set("Authorization", "Bearer "+env.u1Token)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 downloading own attachment, got %d (%s)", rec.Code, rec.Body.String())
	}
	if gotCT := rec.Header().Get("Content-Type"); gotCT != "text/plain; charset=utf-8" {
		t.Fatalf("expected HTML forced to text/plain; charset=utf-8, got %q", gotCT)
	}
	if gotCD := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(gotCD, "attachment;") {
		t.Fatalf("expected Content-Disposition: attachment, got %q", gotCD)
	}
	if gotNoSniff := rec.Header().Get("X-Content-Type-Options"); gotNoSniff != "nosniff" {
		t.Fatalf("expected nosniff, got %q", gotNoSniff)
	}
	if gotCSP := rec.Header().Get("Content-Security-Policy"); gotCSP != "default-src 'none'; sandbox" {
		t.Fatalf("expected strict sandbox CSP, got %q", gotCSP)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag header")
	}

	// 3. If-None-Match returns 304 Not Modified without hitting S3 again.
	getCountBefore304 := mockS3.getCount.Load()
	req304 := httptest.NewRequest(http.MethodGet, "/v1/attachments/"+dto.ID+"/content", nil)
	req304.Header.Set("Authorization", "Bearer "+env.u1Token)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	env.mux.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching If-None-Match, got %d", rec304.Code)
	}
	if mockS3.getCount.Load() != getCountBefore304 {
		t.Fatalf("expected 304 short-circuit without calling S3 GetObject")
	}

	// 4. Another user attempting to download gets 404 (tenant isolation).
	reqOther := httptest.NewRequest(http.MethodGet, "/v1/attachments/"+dto.ID+"/content", nil)
	reqOther.Header.Set("Authorization", "Bearer "+env.u2Token)
	recOther := httptest.NewRecorder()
	env.mux.ServeHTTP(recOther, reqOther)
	if recOther.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-user access, got %d", recOther.Code)
	}

	// 5. DeletePending + FlushBlobGC deletes object from S3 and cleans queue.
	if err := env.svc.DeletePending(ctx, env.u1ID, dto.ID); err != nil {
		t.Fatalf("DeletePending: %v", err)
	}
	if _, err := env.svc.FlushBlobGC(ctx, time.Now().UTC(), 20); err != nil {
		t.Fatalf("FlushBlobGC: %v", err)
	}
	if mockS3.objectCount() != 0 {
		t.Fatalf("expected S3 object deleted by FlushBlobGC, remaining=%d", mockS3.objectCount())
	}

	// 6. Cross-bucket GC item is NOT sent to wrong bucket and backs off safely (D4).
	mockS3.deleteCount.Store(0)
	if err := env.memStore.EnqueueAttachmentBlobGC(ctx, []store.AttachmentBlobGC{{
		StorageDriver: "s3",
		StorageBucket: "different-old-bucket",
		StorageKey:    "prod/att/u/u1/2026/04/aa/old.bin",
	}}); err != nil {
		t.Fatalf("EnqueueAttachmentBlobGC: %v", err)
	}
	_, _ = env.svc.FlushBlobGC(ctx, time.Now().UTC(), 20)
	if mockS3.deleteCount.Load() != 0 {
		t.Fatalf("expected zero S3 DELETE requests for cross-bucket GC record, got %d", mockS3.deleteCount.Load())
	}

	// 7. Transient S3 500 during GC backs off and succeeds on retry.
	dto2, err := env.svc.Upload(ctx, env.u1ID, env.u1BotID, "notes.txt", "text/plain", []byte("hello retry gc"))
	if err != nil {
		t.Fatalf("Upload att2: %v", err)
	}
	var failOnce bool
	mockS3.mu.Lock()
	mockS3.failHook = func(r *http.Request, bucket, key string) (bool, int, string, string) {
		if r.Method == http.MethodDelete && !failOnce {
			failOnce = true
			return true, http.StatusInternalServerError, `<Error><Code>InternalError</Code></Error>`, ""
		}
		return false, 0, "", ""
	}
	mockS3.mu.Unlock()

	if err := env.svc.DeletePending(ctx, env.u1ID, dto2.ID); err != nil {
		t.Fatalf("DeletePending att2: %v", err)
	}
	if mockS3.objectCount() != 1 {
		t.Fatalf("expected object still present after transient 500 failure, count=%d", mockS3.objectCount())
	}
	// Advance time by 2 minutes to allow retry backoff to mature.
	deleted, err := env.svc.FlushBlobGC(ctx, time.Now().UTC().Add(2*time.Minute), 20)
	if err != nil {
		t.Fatalf("FlushBlobGC retry pass: %v", err)
	}
	if deleted != 1 || mockS3.objectCount() != 0 {
		t.Fatalf("expected object deleted on retry pass, deleted=%d remaining=%d", deleted, mockS3.objectCount())
	}
}

func TestV210_Service_ReadOnlyContainerFullLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX read-only mount test")
	}
	roDir := t.TempDir()
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })

	lazyLocal, err := NewLazyLocalFSStorage(filepath.Join(roDir, "blobs"))
	if err != nil {
		t.Fatalf("NewLazyLocalFSStorage: %v", err)
	}
	mockS3 := newMockS3Server(t, "AK_RO_SVC", "SK_RO_SVC_SECRET", "cn-east-1", "ro-prod", true)
	s3Store, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             mockS3.URL(),
		Region:               "cn-east-1",
		Bucket:               "ro-prod",
		AccessKeyID:          "AK_RO_SVC",
		SecretAccessKey:      "SK_RO_SVC_SECRET",
		PathStyle:            true,
		AllowPrivateEndpoint: true,
	})
	if err != nil {
		t.Fatalf("NewS3Storage: %v", err)
	}
	router := NewStorageRouter(lazyLocal, s3Store, "s3")
	env := setupV210StorageServiceEnv(t, router)

	ctx := context.Background()
	dto, err := env.svc.Upload(ctx, env.u1ID, env.u1BotID, "readme.md", "text/markdown", []byte("# Read-only container test"))
	if err != nil {
		t.Fatalf("Upload in read-only container failed: %v", err)
	}
	attRec, err := env.memStore.GetAttachmentByID(ctx, env.u1ID, dto.ID)
	if err != nil {
		t.Fatalf("GetAttachmentByID: %v", err)
	}
	rc, err := env.svc.OpenContentForAttachment(ctx, attRec)
	if err != nil {
		t.Fatalf("OpenContentForAttachment failed: %v", err)
	}
	_ = rc.Close()
	if err := env.svc.DeletePending(ctx, env.u1ID, dto.ID); err != nil {
		t.Fatalf("DeletePending failed: %v", err)
	}
	if _, err := env.svc.FlushBlobGC(ctx, time.Now().UTC(), 20); err != nil {
		t.Fatalf("FlushBlobGC failed: %v", err)
	}

	entries, err := os.ReadDir(roDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 local FS entries in read-only dir, found %d", len(entries))
	}
}
