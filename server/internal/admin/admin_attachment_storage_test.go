package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

type miniMockS3 struct {
	srv     *httptest.Server
	mu      sync.Mutex
	objects map[string][]byte
	hits    atomic.Int64
}

func newMiniMockS3(t *testing.T) *miniMockS3 {
	t.Helper()
	m := &miniMockS3{objects: make(map[string][]byte)}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		key := strings.TrimPrefix(r.URL.Path, "/")
		switch r.Method {
		case http.MethodPut:
			m.mu.Lock()
			m.objects[key] = body
			m.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			m.mu.Lock()
			data, ok := m.objects[key]
			m.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case http.MethodDelete:
			m.mu.Lock()
			delete(m.objects, key)
			m.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

type adminAttachmentStorageEnv struct {
	svc        *Service
	mux        *http.ServeMux
	memStore   *store.MemoryStore
	bus        *realtime.MemoryBus
	router     *attachment.StorageRouter
	adminToken string
	userToken  string
}

func setupAdminAttachmentStorageTest(t *testing.T) *adminAttachmentStorageEnv {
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
		JWTSecret:       "test-jwt-secret-v210-admin-32b!!",
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 24 * time.Hour,
	})
	if err := authSvc.BootstrapOwner(ctx, "owner@admin.test", "OwnerPass123!", "Owner"); err != nil {
		t.Fatalf("BootstrapOwner: %v", err)
	}
	adminLogin, err := authSvc.Login(ctx, protocol.LoginRequest{
		Email:    "owner@admin.test",
		Password: "OwnerPass123!",
		DeviceID: "dev-admin",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Login admin: %v", err)
	}

	regUser, err := authSvc.Register(ctx, protocol.RegisterRequest{
		Email:    "member@admin.test",
		Password: "MemberPass123!",
		Nickname: "Member",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Register member: %v", err)
	}
	if _, err := st.UpdateUserStatus(ctx, regUser.User.ID, protocol.UserStatusActive, nil, nil, false); err != nil {
		t.Fatalf("activate member: %v", err)
	}
	userLogin, err := authSvc.Login(ctx, protocol.LoginRequest{
		Email:    "member@admin.test",
		Password: "MemberPass123!",
		DeviceID: "dev-user",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Login member: %v", err)
	}

	usageSvc := usage.NewService(st)
	adminSvc := NewService(st, authSvc, usageSvc, bus)
	adminSvc.SetSecretKey("test-admin-secret-key-32-bytes!!")
	adminSvc.SetStateCache(cache)

	router := attachment.NewStorageRouter(attachment.NewMemoryAttachmentStorage(), nil, "local")
	adminSvc.SetStorageRouter(router)

	mux := http.NewServeMux()
	h := NewHandler(adminSvc, authSvc)
	h.RegisterRoutes(mux)

	return &adminAttachmentStorageEnv{
		svc:        adminSvc,
		mux:        mux,
		memStore:   st,
		bus:        bus,
		router:     router,
		adminToken: adminLogin.AccessToken,
		userToken:  userLogin.AccessToken,
	}
}

func bearerReq(method, path string, body any, token string) *http.Request {
	var rdr io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func TestAdminAttachmentStorage_RBAC_NonAdminGets403(t *testing.T) {
	env := setupAdminAttachmentStorageTest(t)

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/admin/attachment-storage", nil},
		{http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{Driver: protocol.AttachmentStorageDriverLocal}},
		{http.MethodPost, "/v1/admin/attachment-storage/test", protocol.TestAttachmentStorageRequest{}},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, bearerReq(tc.method, tc.path, tc.body, env.userToken))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s non-admin expected 403, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminAttachmentStorage_CRUD_Encrypt_HotReload_Broadcast_And_SystemSettings(t *testing.T) {
	env := setupAdminAttachmentStorageTest(t)
	s3Mock := newMiniMockS3(t)

	// Subscribe to attachment storage update channel on bus.
	sub, err := env.bus.Subscribe(context.Background(), realtime.AttachmentStorageUpdatedChannel)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()

	var callbackCount atomic.Int32
	env.svc.SetOnAttachmentStorageUpdated(func(_ context.Context, eff config.EffectiveAttachmentStorageConfig) {
		if eff.Driver == protocol.AttachmentStorageDriverS3 {
			callbackCount.Add(1)
		}
	})

	// 1. Default GET returns local / default.
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, bearerReq(http.MethodGet, "/v1/admin/attachment-storage", nil, env.adminToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET default expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var getEnv struct {
		OK   bool                                `json:"ok"`
		Data protocol.AttachmentStorageConfigDTO `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &getEnv); err != nil {
		t.Fatalf("unmarshal GET: %v", err)
	}
	if getEnv.Data.Driver != protocol.AttachmentStorageDriverLocal || getEnv.Data.Source != protocol.AttachmentStorageSourceDefault {
		t.Fatalf("unexpected default DTO: %+v", getEnv.Data)
	}

	// 2. First-time S3 save without secret returns 400.
	recNoSecret := httptest.NewRecorder()
	env.mux.ServeHTTP(recNoSecret, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverS3,
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             s3Mock.srv.URL,
			Region:               "cn-east-1",
			Bucket:               "fairy-att",
			AccessKeyID:          "AK_ADMIN_1",
			SecretAccessKey:      "",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	}, env.adminToken))
	if recNoSecret.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for first-time S3 without secret, got %d (%s)", recNoSecret.Code, recNoSecret.Body.String())
	}

	// 3. Valid S3 save encrypts secret, masks response, hot-reloads router, broadcasts event, and fires callback!
	plainSecret := "MY_SUPER_SECRET_KEY_ABCDEF1234"
	recPut := httptest.NewRecorder()
	env.mux.ServeHTTP(recPut, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverS3,
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             s3Mock.srv.URL,
			Region:               "cn-east-1",
			Bucket:               "fairy-att",
			AccessKeyID:          "AK_ADMIN_1",
			SecretAccessKey:      plainSecret,
			KeyPrefix:            "fairy/prod",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	}, env.adminToken))
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT S3 expected 200, got %d (%s)", recPut.Code, recPut.Body.String())
	}
	if strings.Contains(recPut.Body.String(), plainSecret) {
		t.Fatalf("PUT response leaked plaintext secret: %s", recPut.Body.String())
	}

	var putEnv struct {
		OK   bool                                `json:"ok"`
		Data protocol.AttachmentStorageConfigDTO `json:"data"`
	}
	if err := json.Unmarshal(recPut.Body.Bytes(), &putEnv); err != nil {
		t.Fatalf("unmarshal PUT: %v", err)
	}
	wantMasked := config.MaskAPIKey(plainSecret)
	if putEnv.Data.Driver != protocol.AttachmentStorageDriverS3 ||
		putEnv.Data.Source != protocol.AttachmentStorageSourceAdmin ||
		putEnv.Data.S3 == nil ||
		!putEnv.Data.S3.HasSecretKey ||
		putEnv.Data.S3.SecretKeyMasked != wantMasked {
		t.Fatalf("unexpected PUT DTO: %+v (s3=%+v wantMasked=%q)", putEnv.Data, putEnv.Data.S3, wantMasked)
	}
	if env.router.ActiveDriver() != "s3" || env.router.ActiveBucket() != "fairy-att" {
		t.Fatalf("expected router hot-reloaded to s3/fairy-att, got %s/%s", env.router.ActiveDriver(), env.router.ActiveBucket())
	}
	if callbackCount.Load() != 1 {
		t.Fatalf("expected onAttachmentStorageUpdated callback called once, got %d", callbackCount.Load())
	}

	// Verify DB record stores ciphertext (not plaintext) and config_version == 1.
	settingRec, ok, err := env.memStore.GetSetting(context.Background(), config.SettingKeyAttachmentStorageConfig)
	if err != nil || !ok {
		t.Fatalf("GetSetting: ok=%v err=%v", ok, err)
	}
	if strings.Contains(string(settingRec.ValueJSON), plainSecret) {
		t.Fatalf("DB system_settings leaked plaintext secret!")
	}
	var stored config.StoredAttachmentStorageConfig
	if err := json.Unmarshal(settingRec.ValueJSON, &stored); err != nil {
		t.Fatalf("unmarshal stored setting: %v", err)
	}
	if stored.ConfigVersion != 1 || stored.S3.SecretAccessKeyCiphertext == "" {
		t.Fatalf("unexpected stored setting: %+v", stored)
	}

	// Verify realtime bus event carries zero secret.
	select {
	case msg := <-sub.Messages():
		if strings.Contains(string(msg), plainSecret) || strings.Contains(string(msg), stored.S3.SecretAccessKeyCiphertext) {
			t.Fatalf("realtime broadcast leaked secret: %s", string(msg))
		}
		var evt realtime.AttachmentStorageUpdatedEvent
		if err := json.Unmarshal(msg, &evt); err != nil {
			t.Fatalf("unmarshal bus event: %v", err)
		}
		if evt.Driver != "s3" || evt.ConfigVersion != 1 {
			t.Fatalf("unexpected bus event: %+v", evt)
		}
	default:
		t.Fatalf("expected AttachmentStorageUpdatedEvent published on bus")
	}

	// 4. Subsequent PUT omitting secret_access_key preserves ciphertext & increments config_version to 2.
	recPut2 := httptest.NewRecorder()
	env.mux.ServeHTTP(recPut2, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverS3,
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             s3Mock.srv.URL,
			Region:               "cn-east-1",
			Bucket:               "fairy-att",
			AccessKeyID:          "AK_ADMIN_1",
			SecretAccessKey:      "",
			KeyPrefix:            "fairy/prod-v2",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	}, env.adminToken))
	if recPut2.Code != http.StatusOK {
		t.Fatalf("PUT 2 preserving secret expected 200, got %d (%s)", recPut2.Code, recPut2.Body.String())
	}
	settingRec2, _, _ := env.memStore.GetSetting(context.Background(), config.SettingKeyAttachmentStorageConfig)
	var stored2 config.StoredAttachmentStorageConfig
	_ = json.Unmarshal(settingRec2.ValueJSON, &stored2)
	if stored2.ConfigVersion != 2 || stored2.S3.SecretAccessKeyCiphertext != stored.S3.SecretAccessKeyCiphertext {
		t.Fatalf("expected preserved ciphertext & version 2, got %+v", stored2)
	}

	// 5. GET /v1/admin/settings includes attachment_storage with masked secret!
	sysDTO, err := env.svc.GetSystemSettings(context.Background())
	if err != nil {
		t.Fatalf("GetSystemSettings: %v", err)
	}
	if sysDTO.AttachmentStorage == nil || sysDTO.AttachmentStorage.S3 == nil || sysDTO.AttachmentStorage.S3.SecretKeyMasked != wantMasked {
		t.Fatalf("expected SystemSettingsDTO.AttachmentStorage populated & masked (%q), got %+v", wantMasked, sysDTO.AttachmentStorage)
	}
}

func TestAdminAttachmentStorage_TestProbe_And_SSRFExfiltrationGuard(t *testing.T) {
	env := setupAdminAttachmentStorageTest(t)
	legitS3 := newMiniMockS3(t)
	attackerS3 := newMiniMockS3(t)

	// Save legit S3 config first.
	recSave := httptest.NewRecorder()
	env.mux.ServeHTTP(recSave, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverS3,
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             legitS3.srv.URL,
			Region:               "cn-east-1",
			Bucket:               "legit-bucket",
			AccessKeyID:          "AK_LEGIT",
			SecretAccessKey:      "SK_LEGIT_SECRET_9999",
			KeyPrefix:            "fairy",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	}, env.adminToken))
	if recSave.Code != http.StatusOK {
		t.Fatalf("save legit S3 failed: %d %s", recSave.Code, recSave.Body.String())
	}

	// 1. SSRF credential-exfiltration attack #1: change Endpoint while leaving SecretAccessKey empty -> MUST return 400 with ZERO hits to attacker!
	recExfilEndpoint := httptest.NewRecorder()
	env.mux.ServeHTTP(recExfilEndpoint, bearerReq(http.MethodPost, "/v1/admin/attachment-storage/test", protocol.TestAttachmentStorageRequest{
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             attackerS3.srv.URL,
			Region:               "cn-east-1",
			Bucket:               "legit-bucket",
			AccessKeyID:          "AK_LEGIT",
			SecretAccessKey:      "",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	}, env.adminToken))
	if recExfilEndpoint.Code != http.StatusBadRequest {
		t.Fatalf("SSRF exfiltration (changed endpoint + empty secret) MUST return 400, got %d (%s)", recExfilEndpoint.Code, recExfilEndpoint.Body.String())
	}
	if attackerS3.hits.Load() != 0 {
		t.Fatalf("SSRF exfiltration leaked request to attacker endpoint: hits=%d", attackerS3.hits.Load())
	}

	// 2. SSRF credential-exfiltration attack #2: change Bucket while leaving SecretAccessKey empty -> MUST return 400!
	recExfilBucket := httptest.NewRecorder()
	env.mux.ServeHTTP(recExfilBucket, bearerReq(http.MethodPost, "/v1/admin/attachment-storage/test", protocol.TestAttachmentStorageRequest{
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             legitS3.srv.URL,
			Region:               "cn-east-1",
			Bucket:               "other-bucket",
			AccessKeyID:          "AK_LEGIT",
			SecretAccessKey:      "",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	}, env.adminToken))
	if recExfilBucket.Code != http.StatusBadRequest {
		t.Fatalf("changed bucket + empty secret MUST return 400, got %d (%s)", recExfilBucket.Code, recExfilBucket.Body.String())
	}

	// 3. SSRF credential-exfiltration attack #3: change AccessKeyID while leaving SecretAccessKey empty -> MUST return 400!
	recExfilAK := httptest.NewRecorder()
	env.mux.ServeHTTP(recExfilAK, bearerReq(http.MethodPost, "/v1/admin/attachment-storage/test", protocol.TestAttachmentStorageRequest{
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             legitS3.srv.URL,
			Region:               "cn-east-1",
			Bucket:               "legit-bucket",
			AccessKeyID:          "AK_DIFFERENT",
			SecretAccessKey:      "",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	}, env.adminToken))
	if recExfilAK.Code != http.StatusBadRequest {
		t.Fatalf("changed access_key_id + empty secret MUST return 400, got %d (%s)", recExfilAK.Code, recExfilAK.Body.String())
	}

	// 4. Legit test with unchanged endpoint + bucket + access_key_id and empty secret -> backfills stored secret and passes probe!
	recTestBackfill := httptest.NewRecorder()
	env.mux.ServeHTTP(recTestBackfill, bearerReq(http.MethodPost, "/v1/admin/attachment-storage/test", protocol.TestAttachmentStorageRequest{
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             legitS3.srv.URL,
			Region:               "cn-east-1",
			Bucket:               "legit-bucket",
			AccessKeyID:          "AK_LEGIT",
			SecretAccessKey:      "",
			KeyPrefix:            "fairy",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	}, env.adminToken))
	if recTestBackfill.Code != http.StatusOK {
		t.Fatalf("legit backfill probe expected 200, got %d (%s)", recTestBackfill.Code, recTestBackfill.Body.String())
	}
	var testResp struct {
		OK   bool                                   `json:"ok"`
		Data protocol.TestAttachmentStorageResponse `json:"data"`
	}
	if err := json.Unmarshal(recTestBackfill.Body.Bytes(), &testResp); err != nil {
		t.Fatalf("unmarshal test response: %v", err)
	}
	if !testResp.Data.OK || testResp.Data.Stage != "complete" {
		t.Fatalf("expected successful complete probe, got %+v", testResp.Data)
	}
	if legitS3.hits.Load() < 3 {
		t.Fatalf("expected PUT+GET+DELETE probe hits >= 3, got %d", legitS3.hits.Load())
	}
}
