package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

type adminRoundTripFunc func(*http.Request) (*http.Response, error)

func (f adminRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestAdminAttachmentStorage_R1_P02_TargetBindingAndTwoStepAttackGuard(t *testing.T) {
	env := setupAdminAttachmentStorageTest(t)
	legitS3 := newMiniMockS3(t)
	attackerS3 := newMiniMockS3(t)

	// Save baseline S3 configuration.
	baseS3 := protocol.UpdateAttachmentStorageS3Request{
		Endpoint:             legitS3.srv.URL,
		Region:               "cn-east-1",
		Bucket:               "legit-bucket",
		AccessKeyID:          "AK_LEGIT",
		SecretAccessKey:      "SK_LEGIT_SECRET_9999",
		KeyPrefix:            "fairy",
		PathStyle:            true,
		AllowPrivateEndpoint: true,
	}
	recSave := httptest.NewRecorder()
	env.mux.ServeHTTP(recSave, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverS3,
		S3:     &baseS3,
	}, env.adminToken))
	if recSave.Code != http.StatusOK {
		t.Fatalf("baseline PUT S3 failed: %d %s", recSave.Code, recSave.Body.String())
	}

	// Put a historical object in legitS3 via router to verify s3 -> local preserves read access.
	ref, err := env.router.PutNew(context.Background(), "u1", "att_hist_1", time.Now().UTC(), []byte("hist-s3-blob"))
	if err != nil {
		t.Fatalf("PutNew historical blob: %v", err)
	}

	// Table-driven check across PUT(s3), PUT(local), and POST(/test) with empty secret:
	// mutating ANY of the 5 security-sensitive fields MUST return 400.
	mutations := []struct {
		name   string
		mutate func(r *protocol.UpdateAttachmentStorageS3Request)
	}{
		{
			name: "change_endpoint",
			mutate: func(r *protocol.UpdateAttachmentStorageS3Request) {
				r.Endpoint = attackerS3.srv.URL
			},
		},
		{
			name: "change_bucket",
			mutate: func(r *protocol.UpdateAttachmentStorageS3Request) {
				r.Bucket = "different-bucket"
			},
		},
		{
			name: "change_access_key_id",
			mutate: func(r *protocol.UpdateAttachmentStorageS3Request) {
				r.AccessKeyID = "AK_OTHER"
			},
		},
		{
			name: "flip_path_style",
			mutate: func(r *protocol.UpdateAttachmentStorageS3Request) {
				r.PathStyle = !r.PathStyle
			},
		},
		{
			name: "flip_allow_private_endpoint",
			mutate: func(r *protocol.UpdateAttachmentStorageS3Request) {
				r.AllowPrivateEndpoint = !r.AllowPrivateEndpoint
			},
		},
	}

	for _, m := range mutations {
		for _, mode := range []string{"put_s3", "put_local", "post_test"} {
			t.Run(mode+"/"+m.name, func(t *testing.T) {
				draft := baseS3
				draft.SecretAccessKey = ""
				m.mutate(&draft)

				rec := httptest.NewRecorder()
				switch mode {
				case "put_s3":
					env.mux.ServeHTTP(rec, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
						Driver: protocol.AttachmentStorageDriverS3,
						S3:     &draft,
					}, env.adminToken))
				case "put_local":
					env.mux.ServeHTTP(rec, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
						Driver: protocol.AttachmentStorageDriverLocal,
						S3:     &draft,
					}, env.adminToken))
				case "post_test":
					env.mux.ServeHTTP(rec, bearerReq(http.MethodPost, "/v1/admin/attachment-storage/test", protocol.TestAttachmentStorageRequest{
						S3: &draft,
					}, env.adminToken))
				}
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("%s (%s) with empty secret MUST return 400, got %d (%s)", mode, m.name, rec.Code, rec.Body.String())
				}
			})
		}
	}
	if attackerS3.hits.Load() != 0 {
		t.Fatalf("attacker S3 received unexpected hits: %d", attackerS3.hits.Load())
	}

	// Explicit two-step attack: PUT driver=local changing endpoint to attacker + empty secret -> MUST be blocked at step 1!
	step1Draft := baseS3
	step1Draft.Endpoint = attackerS3.srv.URL
	step1Draft.SecretAccessKey = ""
	recStep1 := httptest.NewRecorder()
	env.mux.ServeHTTP(recStep1, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverLocal,
		S3:     &step1Draft,
	}, env.adminToken))
	if recStep1.Code != http.StatusBadRequest {
		t.Fatalf("two-step attack step 1 MUST be blocked with 400, got %d (%s)", recStep1.Code, recStep1.Body.String())
	}
	// Step 2: POST /test {} still only probes legitS3, zero hits to attackerS3!
	recStep2 := httptest.NewRecorder()
	env.mux.ServeHTTP(recStep2, bearerReq(http.MethodPost, "/v1/admin/attachment-storage/test", protocol.TestAttachmentStorageRequest{}, env.adminToken))
	if recStep2.Code != http.StatusOK {
		t.Fatalf("legit POST /test {} expected 200, got %d (%s)", recStep2.Code, recStep2.Body.String())
	}
	if attackerS3.hits.Load() != 0 {
		t.Fatalf("two-step attack leaked hits to attacker S3: %d", attackerS3.hits.Load())
	}

	// SSRF draft via PUT driver=local even WITH non-empty secret MUST be blocked with 400!
	recLocalSSRF := httptest.NewRecorder()
	env.mux.ServeHTTP(recLocalSSRF, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverLocal,
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             "http://169.254.169.254",
			Region:               "us-east-1",
			Bucket:               "meta-bucket",
			AccessKeyID:          "AK_META",
			SecretAccessKey:      "SK_META",
			PathStyle:            true,
			AllowPrivateEndpoint: true,
		},
	}, env.adminToken))
	if recLocalSSRF.Code != http.StatusBadRequest {
		t.Fatalf("PUT local with metadata SSRF draft MUST return 400, got %d (%s)", recLocalSSRF.Code, recLocalSSRF.Body.String())
	}

	// Legal s3 -> local switch #1: S3 fields unchanged + empty secret -> 200 & historical S3 readable!
	unchangedDraft := baseS3
	unchangedDraft.SecretAccessKey = ""
	recSwitchUnchanged := httptest.NewRecorder()
	env.mux.ServeHTTP(recSwitchUnchanged, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverLocal,
		S3:     &unchangedDraft,
	}, env.adminToken))
	if recSwitchUnchanged.Code != http.StatusOK {
		t.Fatalf("legal s3 -> local (unchanged S3) expected 200, got %d (%s)", recSwitchUnchanged.Code, recSwitchUnchanged.Body.String())
	}
	if env.router.ActiveDriver() == "s3" {
		t.Fatalf("expected active driver switched away from s3, got %s", env.router.ActiveDriver())
	}

	// Legal s3 -> local switch #2: s3 == nil -> 200 & historical S3 still readable!
	recSwitchNil := httptest.NewRecorder()
	env.mux.ServeHTTP(recSwitchNil, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverLocal,
		S3:     nil,
	}, env.adminToken))
	if recSwitchNil.Code != http.StatusOK {
		t.Fatalf("legal s3 -> local (s3=nil) expected 200, got %d (%s)", recSwitchNil.Code, recSwitchNil.Body.String())
	}
	rc, openErr := env.router.OpenForAttachment(context.Background(), store.Attachment{
		StorageDriver: ref.Driver,
		StorageBucket: ref.Bucket,
		StorageKey:    ref.Key,
	})
	if openErr != nil {
		t.Fatalf("historical S3 blob should remain readable after s3 -> local switch: %v", openErr)
	}
	data, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(data) != "hist-s3-blob" {
		t.Fatalf("unexpected historical blob content: %q", string(data))
	}
}

func TestAdminAttachmentStorage_R1_P26_DefaultPortEquivalenceOnEmptySecretTest(t *testing.T) {
	env := setupAdminAttachmentStorageTest(t)
	legitS3 := newMiniMockS3(t)
	mockURL, err := url.Parse(legitS3.srv.URL)
	if err != nil {
		t.Fatalf("parse mock URL: %v", err)
	}

	// Route https://s3.cn-east-1.qiniucs.com requests transparently to local mock S3.
	env.svc.SetAttachmentStorageS3Options(attachment.S3StorageOptions{
		HTTPClient: &http.Client{
			Transport: adminRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				cloned := req.Clone(req.Context())
				cloned.URL.Scheme = mockURL.Scheme
				cloned.URL.Host = mockURL.Host
				cloned.Host = req.Host
				return http.DefaultTransport.RoundTrip(cloned)
			}),
		},
	})

	// Save without explicit :443.
	recSave := httptest.NewRecorder()
	env.mux.ServeHTTP(recSave, bearerReq(http.MethodPut, "/v1/admin/attachment-storage", protocol.UpdateAttachmentStorageRequest{
		Driver: protocol.AttachmentStorageDriverS3,
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             "https://s3.cn-east-1.qiniucs.com",
			Region:               "cn-east-1",
			Bucket:               "qiniu-bucket",
			AccessKeyID:          "AK_QINIU",
			SecretAccessKey:      "SK_QINIU_SECRET_1234",
			PathStyle:            false,
			AllowPrivateEndpoint: false,
		},
	}, env.adminToken))
	if recSave.Code != http.StatusOK {
		t.Fatalf("PUT https endpoint failed: %d %s", recSave.Code, recSave.Body.String())
	}

	// POST /test with explicit :443 and empty secret MUST treat endpoints as equivalent and succeed!
	recTest := httptest.NewRecorder()
	env.mux.ServeHTTP(recTest, bearerReq(http.MethodPost, "/v1/admin/attachment-storage/test", protocol.TestAttachmentStorageRequest{
		S3: &protocol.UpdateAttachmentStorageS3Request{
			Endpoint:             "https://s3.cn-east-1.qiniucs.com:443",
			Region:               "cn-east-1",
			Bucket:               "qiniu-bucket",
			AccessKeyID:          "AK_QINIU",
			SecretAccessKey:      "",
			PathStyle:            false,
			AllowPrivateEndpoint: false,
		},
	}, env.adminToken))
	if recTest.Code != http.StatusOK {
		t.Fatalf("POST /test with equivalent :443 endpoint + empty secret expected 200, got %d (%s)", recTest.Code, recTest.Body.String())
	}
	var testResp struct {
		OK   bool                                   `json:"ok"`
		Data protocol.TestAttachmentStorageResponse `json:"data"`
	}
	if err := json.Unmarshal(recTest.Body.Bytes(), &testResp); err != nil {
		t.Fatalf("unmarshal test response: %v", err)
	}
	if !testResp.Data.OK || testResp.Data.Stage != "complete" {
		t.Fatalf("expected complete probe for :443 equivalent endpoint, got %+v", testResp.Data)
	}

	// Also assert canonicalS3EndpointForCompare strips default ports while preserving IPv6 brackets.
	if got, want := canonicalS3EndpointForCompare("https://[fd12::10]:443"), "https://[fd12::10]"; got != want {
		t.Fatalf("canonicalS3EndpointForCompare IPv6 :443 = %q, want %q", got, want)
	}
	if got, want := canonicalS3EndpointForCompare("http://[fd12::10]:80"), "http://[fd12::10]"; got != want {
		t.Fatalf("canonicalS3EndpointForCompare IPv6 :80 = %q, want %q", got, want)
	}
	if got, want := canonicalS3EndpointForCompare("http://[fd12::10]:9000"), "http://[fd12::10]:9000"; got != want {
		t.Fatalf("canonicalS3EndpointForCompare IPv6 :9000 = %q, want %q", got, want)
	}
}
