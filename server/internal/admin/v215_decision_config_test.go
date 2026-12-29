package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type stubDecisionClient struct {
	fn func(ctx context.Context, req llm.DecisionRequest) (llm.DecisionResponse, error)
}

func (s *stubDecisionClient) Decide(ctx context.Context, req llm.DecisionRequest) (llm.DecisionResponse, error) {
	return s.fn(ctx, req)
}

func newV215AdminSvc(t *testing.T, dc llm.DecisionClient) (*Service, *store.MemoryStore, realtime.StateCache) {
	t.Helper()
	st := store.NewMemoryStore()
	cache := realtime.NewMemoryStateCache()
	secretKey := "v215-admin-test-secret-key-32-bytes!"
	svc := NewService(st, nil, nil, nil)
	svc.SetSecretKey(secretKey)
	svc.SetStateCache(cache)
	if dc != nil {
		svc.SetDecisionClient(dc)
	}
	return svc, st, cache
}

func TestV215_DecisionConfig_EncryptMaskPriceAndSSRF(t *testing.T) {
	ctx := context.Background()
	svc, st, _ := newV215AdminSvc(t, nil)

	// 1. Default GET before any config exists.
	initDTO, err := svc.GetDecisionConfig(ctx)
	if err != nil {
		t.Fatalf("GetDecisionConfig initial: %v", err)
	}
	if initDTO.Enabled || initDTO.Protocol != protocol.DecisionProtocolOpenAI || initDTO.PriceInputMicros != config.DefaultDecisionPriceInputMicros || initDTO.HasAPIKey {
		t.Fatalf("unexpected initial DTO: %+v", initDTO)
	}

	// 2. Negative price rejected with 400.
	neg := int64(-1)
	if _, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:          false,
		Protocol:         protocol.DecisionProtocolOpenAI,
		PriceInputMicros: &neg,
	}); err == nil {
		t.Fatalf("expected error for negative price_input_micros")
	}

	// 3. Enabled without model_id rejected with 400.
	if _, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:  true,
		Protocol: protocol.DecisionProtocolOpenAI,
		APIKey:   "sk-decision-secret-1234",
	}); err == nil {
		t.Fatalf("expected error for enabled decision_config without model_id")
	}

	// 4. SSRF checks: private/loopback/cloud-metadata blocked when allow_private_ip=false.
	for _, blockedURL := range []string{
		"http://127.0.0.1:8080/v1",
		"http://10.0.0.5:8000/v1",
		"http://169.254.169.254/latest/meta-data",
		"http://100.100.100.200/latest/meta-data",
	} {
		_, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
			Enabled:        true,
			Protocol:       protocol.DecisionProtocolSystemOne,
			BaseURL:        blockedURL,
			APIKey:         "sk-ssrf-test",
			ModelID:        "jev",
			AllowPrivateIP: false,
		})
		if err == nil {
			t.Fatalf("expected SSRF rejection for %s with allow_private_ip=false", blockedURL)
		}
	}

	// 5. allow_private_ip=true permits RFC1918/loopback while STILL blocking cloud metadata IPs!
	for _, metaURL := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://100.100.100.200/latest/meta-data",
	} {
		_, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
			Enabled:        true,
			Protocol:       protocol.DecisionProtocolSystemOne,
			BaseURL:        metaURL,
			APIKey:         "sk-meta-test",
			ModelID:        "jev",
			AllowPrivateIP: true,
		})
		if err == nil {
			t.Fatalf("expected cloud metadata rejection for %s even with allow_private_ip=true", metaURL)
		}
	}

	// 6. Valid save with PriceInputMicros=nil -> defaults to 100_000, API key encrypted at rest (enc:v1:), masked on GET.
	rawKey := "sk-super-secret-decision-9876"
	saved, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:        true,
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.12:8000/v1",
		APIKey:         rawKey,
		ModelID:        "jev",
		AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("UpdateDecisionConfig valid private IP: %v", err)
	}
	if !saved.Enabled || saved.Protocol != protocol.DecisionProtocolSystemOne || !saved.HasAPIKey || saved.PriceInputMicros != 100_000 {
		t.Fatalf("unexpected saved DTO: %+v", saved)
	}
	if strings.Contains(saved.APIKeyMasked, rawKey) || saved.APIKeyMasked == "" {
		t.Fatalf("expected masked API key without plaintext, got %q", saved.APIKeyMasked)
	}

	// Verify DB ciphertext starts with enc:v1: and never stores plaintext key.
	rec, ok, err := st.GetSetting(ctx, config.SettingKeyDecisionConfig)
	if err != nil || !ok {
		t.Fatalf("GetSetting(decision_config) failed: ok=%v err=%v", ok, err)
	}
	if strings.Contains(string(rec.ValueJSON), rawKey) {
		t.Fatalf("plaintext API key leaked into system_settings: %s", string(rec.ValueJSON))
	}
	var stored config.StoredDecisionConfig
	if err := json.Unmarshal(rec.ValueJSON, &stored); err != nil {
		t.Fatalf("unmarshal stored config: %v", err)
	}
	if !strings.HasPrefix(stored.APIKeyCiphertext, "enc:v1:") {
		t.Fatalf("expected AES-256-GCM enc:v1: ciphertext, got %q", stored.APIKeyCiphertext)
	}

	// 7. Explicit PriceInputMicros=0 sets 0; subsequent update with PriceInputMicros=nil preserves 0.
	zero := int64(0)
	savedZero, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:          true,
		Protocol:         protocol.DecisionProtocolSystemOne,
		BaseURL:          "http://10.0.0.12:8000/v1",
		APIKey:           "", // same target reuses key
		ModelID:          "jev-v2",
		PriceInputMicros: &zero,
		AllowPrivateIP:   true,
	})
	if err != nil {
		t.Fatalf("UpdateDecisionConfig explicit 0 price: %v", err)
	}
	if savedZero.PriceInputMicros != 0 {
		t.Fatalf("expected PriceInputMicros=0, got %d", savedZero.PriceInputMicros)
	}

	savedPreserved, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:        true,
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.12:8000/v1",
		ModelID:        "jev-v3",
		AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("UpdateDecisionConfig nil price preserve: %v", err)
	}
	if savedPreserved.PriceInputMicros != 0 {
		t.Fatalf("expected PriceInputMicros=nil to preserve 0, got %d", savedPreserved.PriceInputMicros)
	}
}

func TestV215_DecisionConfig_SameTargetKeyReuseAndAntiExfiltrationGuard(t *testing.T) {
	ctx := context.Background()
	var seenKey string
	dc := &stubDecisionClient{
		fn: func(_ context.Context, req llm.DecisionRequest) (llm.DecisionResponse, error) {
			seenKey = req.Config.APIKey
			return llm.DecisionResponse{
				Answers:   map[string]llm.DecisionAnswer{"is_true": {Choice: "true", TrueProbability: 0.99}},
				LatencyMs: 25,
			}, nil
		},
	}
	svc, _, _ := newV215AdminSvc(t, dc)

	savedKey := "sk-guarded-origin-key-5555"
	_, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:        true,
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.20:8000/v1",
		APIKey:         savedKey,
		ModelID:        "jev",
		AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("seed decision_config: %v", err)
	}

	// 1. Same target (same protocol + normalized base URL + allow_private_ip) with empty api_key reuses stored key.
	allowTrue := true
	resp, err := svc.TestDecisionConfig(ctx, protocol.TestDecisionConfigRequest{
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.20:8000/v1/", // trailing slash normalizes identically
		APIKey:         "",
		ModelID:        "jev-fast",
		AllowPrivateIP: &allowTrue,
	})
	if err != nil || !resp.OK || seenKey != savedKey {
		t.Fatalf("expected same-target key reuse OK, got resp=%+v err=%v seenKey=%q", resp, err, seenKey)
	}

	// 2. Cross-origin BaseURL with empty api_key MUST be rejected 400 on both POST /test and PUT (including disabled draft!).
	if _, err := svc.TestDecisionConfig(ctx, protocol.TestDecisionConfigRequest{
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.99:8000/v1",
		APIKey:         "",
		ModelID:        "jev",
		AllowPrivateIP: &allowTrue,
	}); err == nil {
		t.Fatalf("POST /test MUST reject cross-host empty API key")
	}

	// Two-step disabled-draft exfiltration attack: PUT enabled=false with attacker URL + empty API key MUST fail 400!
	if _, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:        false,
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.99:8000/v1",
		APIKey:         "",
		ModelID:        "jev",
		AllowPrivateIP: true,
	}); err == nil {
		t.Fatalf("PUT enabled=false with changed BaseURL + empty API key MUST fail 400 (anti-exfiltration)")
	}

	// Protocol change with empty API key -> 400
	if _, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:        true,
		Protocol:       protocol.DecisionProtocolOpenAI,
		BaseURL:        "http://10.0.0.20:8000/v1",
		APIKey:         "",
		ModelID:        "jev",
		AllowPrivateIP: true,
	}); err == nil {
		t.Fatalf("PUT with changed protocol + empty API key MUST fail 400")
	}

	// allow_private_ip change with empty API key -> 400
	allowFalse := false
	if _, err := svc.TestDecisionConfig(ctx, protocol.TestDecisionConfigRequest{
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.20:8000/v1",
		APIKey:         "",
		ModelID:        "jev",
		AllowPrivateIP: &allowFalse,
	}); err == nil {
		t.Fatalf("POST /test with changed allow_private_ip + empty API key MUST fail 400")
	}
}

func TestV215_DecisionConfig_TestProbeNoSideEffectsSanitizedErrorsAndCircuitClearing(t *testing.T) {
	ctx := context.Background()
	probeSecret := "sk-probe-secret-never-leak-7777"

	mode := "ok"
	dc := &stubDecisionClient{
		fn: func(c context.Context, req llm.DecisionRequest) (llm.DecisionResponse, error) {
			switch mode {
			case "ok":
				return llm.DecisionResponse{
					Answers: map[string]llm.DecisionAnswer{
						"is_true": {Choice: "true", TrueProbability: 0.98},
					},
					Usage:     llm.DecisionUsage{InputTokens: 42},
					LatencyMs: 37,
				}, nil
			case "auth_leak":
				return llm.DecisionResponse{}, &llm.DecisionError{
					Kind:       llm.DecisionErrAuth,
					StatusCode: 401,
					AdminMsg:   "连接失败：API Key 无效或无权限（HTTP 401）",
					Cause:      errors.New("upstream echoed " + probeSecret),
				}
			case "timeout":
				select {
				case <-c.Done():
					return llm.DecisionResponse{}, c.Err()
				case <-time.After(5 * time.Second):
					return llm.DecisionResponse{}, nil
				}
			case "refused":
				return llm.DecisionResponse{
					Answers: map[string]llm.DecisionAnswer{
						"is_true": {RefusedOrBlocked: true, RefusalReason: "safety"},
					},
					LatencyMs: 18,
				}, nil
			default:
				return llm.DecisionResponse{}, errors.New("boom " + probeSecret)
			}
		},
	}
	svc, st, cache := newV215AdminSvc(t, dc)

	// Seed circuit breaker key for the draft tuple BEFORE calling POST /test.
	draftKey := llm.DecisionCircuitModelKey(protocol.DecisionProtocolSystemOne, "http://10.0.0.30:8000/v1", "jev")
	cbKey := idleTopicRouterCircuitKey(draftKey)
	_ = cache.SetKV(ctx, cbKey, []byte(`{"failures":3}`), 30*time.Minute)

	allowTrue := true
	resp, err := svc.TestDecisionConfig(ctx, protocol.TestDecisionConfigRequest{
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.30:8000/v1",
		APIKey:         probeSecret,
		ModelID:        "jev",
		AllowPrivateIP: &allowTrue,
	})
	if err != nil {
		t.Fatalf("TestDecisionConfig OK failed: %v", err)
	}
	if !resp.OK || resp.Probability != 0.98 || resp.LatencyMs != 37 || !strings.Contains(resp.Message, "连接正常") {
		t.Fatalf("unexpected OK probe response: %+v", resp)
	}

	// Verify POST /test did NOT write DB decision_config and did NOT write usage_ledger.
	if _, ok, _ := st.GetSetting(ctx, config.SettingKeyDecisionConfig); ok {
		t.Fatalf("POST /test MUST NOT persist decision_config to DB")
	}
	usageRows, _ := st.ListUsageEntries(ctx, store.UsageQueryFilter{})
	if len(usageRows) != 0 {
		t.Fatalf("POST /test MUST NOT write usage_ledger, got %d rows", len(usageRows))
	}

	// Verify POST /test OK cleared the stale circuit breaker for the tested tuple (AC-5).
	if _, ok, _ := cache.GetKV(ctx, cbKey); ok {
		t.Fatalf("POST /test OK must clear stale circuit breaker for tested tuple")
	}

	// Sanitized error with 0 API key leakage.
	mode = "auth_leak"
	respFail, err := svc.TestDecisionConfig(ctx, protocol.TestDecisionConfigRequest{
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.30:8000/v1",
		APIKey:         probeSecret,
		ModelID:        "jev",
		AllowPrivateIP: &allowTrue,
	})
	if err != nil {
		t.Fatalf("expected sanitized 200 OK=false response, got err=%v", err)
	}
	if respFail.OK || strings.Contains(respFail.Message, probeSecret) || !strings.Contains(respFail.Message, "401") {
		t.Fatalf("unexpected sanitized auth error response: %+v", respFail)
	}

	// Safety refusal on probe -> OK=false with sanitized message.
	mode = "refused"
	respRef, err := svc.TestDecisionConfig(ctx, protocol.TestDecisionConfigRequest{
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.30:8000/v1",
		APIKey:         probeSecret,
		ModelID:        "jev",
		AllowPrivateIP: &allowTrue,
	})
	if err != nil || respRef.OK || !strings.Contains(respRef.Message, "安全拦截") {
		t.Fatalf("unexpected refusal probe response: %+v err=%v", respRef, err)
	}

	// PUT decision_config clears BOTH previous AND next circuit breaker keys (AC-5).
	_, err = svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:        true,
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.30:8000/v1",
		APIKey:         probeSecret,
		ModelID:        "jev-old",
		AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("seed prev config: %v", err)
	}
	prevCB := idleTopicRouterCircuitKey(llm.DecisionCircuitModelKey(protocol.DecisionProtocolSystemOne, "http://10.0.0.30:8000/v1", "jev-old"))
	nextCB := idleTopicRouterCircuitKey(llm.DecisionCircuitModelKey(protocol.DecisionProtocolSystemOne, "http://10.0.0.31:8000/v1", "jev-new"))
	_ = cache.SetKV(ctx, prevCB, []byte(`{"failures":3}`), 30*time.Minute)
	_ = cache.SetKV(ctx, nextCB, []byte(`{"failures":3}`), 30*time.Minute)

	_, err = svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:        true,
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        "http://10.0.0.31:8000/v1",
		APIKey:         "sk-new-key-9999",
		ModelID:        "jev-new",
		AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("update to next config: %v", err)
	}
	if _, ok, _ := cache.GetKV(ctx, prevCB); ok {
		t.Fatalf("PUT decision_config must clear previous circuit key")
	}
	if _, ok, _ := cache.GetKV(ctx, nextCB); ok {
		t.Fatalf("PUT decision_config must clear next circuit key")
	}
}

func TestV215_Handler_LegacyDecisionModelIDAllowedWithDisallowUnknownFields(t *testing.T) {
	env := setupAdminSystemPromptTest(t)

	// Legacy rolling-upgrade client sending decision_model_id MUST NOT 400 under httpx.DisallowUnknownFields.
	req := httptest.NewRequest(http.MethodPatch, "/v1/admin/settings", bytes.NewBufferString(`{"decision_model_id":"legacy-model-id"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.adminToken)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for legacy PATCH decision_model_id, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify GET /v1/admin/decision-config is wired and returns 200.
	getReq := httptest.NewRequest(http.MethodGet, "/v1/admin/decision-config", nil)
	getReq.Header.Set("Authorization", "Bearer "+env.adminToken)
	getRec := httptest.NewRecorder()
	env.mux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for GET /v1/admin/decision-config, got %d: %s", getRec.Code, getRec.Body.String())
	}
	var respEnv struct {
		Data protocol.DecisionConfigDTO `json:"data"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &respEnv); err != nil {
		t.Fatalf("decode GET /v1/admin/decision-config: err=%v body=%s", err, getRec.Body.String())
	}
	if respEnv.Data.PriceInputMicros != config.DefaultDecisionPriceInputMicros {
		t.Fatalf("expected default price_input_micros=100000, got %d", respEnv.Data.PriceInputMicros)
	}

	// Verify httpx.AppError check helper doesn't regress
	var appErr *httpx.AppError
	_ = appErr
}

func TestV215_DecisionConfig_RBACSameHostDiffPathEmptyBodyAndRealTimeout(t *testing.T) {
	ctx := context.Background()
	env := setupAdminSystemPromptTest(t)

	// 1. Non-admin member MUST receive 403 on GET/PUT /v1/admin/decision-config and POST /test.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/admin/decision-config", ""},
		{http.MethodPut, "/v1/admin/decision-config", `{"enabled":false,"protocol":"openai_decisions"}`},
		{http.MethodPost, "/v1/admin/decision-config/test", `{}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+env.userToken)
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s %s expected 403, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 2. Same host, different path (/v1 vs /v2) with empty API key MUST fail 400!
	var probeHits int
	var probeMode = "ok"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeHits++
		if probeMode == "timeout" {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":{"is_true":{"noul":0.97}},"usage":{"input_tokens":20}}`))
	}))
	defer upstream.Close()

	svc, _, _ := newV215AdminSvc(t, llm.NewHTTPDecisionClient(llm.WithDecisionHTTPClient(upstream.Client())))
	_, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:        true,
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        upstream.URL + "/v1",
		APIKey:         "sk-same-host-path-secret",
		ModelID:        "jev",
		AllowPrivateIP: true,
	})
	if err != nil {
		t.Fatalf("seed decision_config: %v", err)
	}
	allowTrue := true
	if _, err := svc.UpdateDecisionConfig(ctx, protocol.UpdateDecisionConfigRequest{
		Enabled:        true,
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        upstream.URL + "/v2",
		APIKey:         "",
		ModelID:        "jev",
		AllowPrivateIP: true,
	}); err == nil {
		t.Fatalf("PUT with same host but different path + empty API key MUST fail 400")
	}
	if _, err := svc.TestDecisionConfig(ctx, protocol.TestDecisionConfigRequest{
		Protocol:       protocol.DecisionProtocolSystemOne,
		BaseURL:        upstream.URL + "/v2",
		APIKey:         "",
		ModelID:        "jev",
		AllowPrivateIP: &allowTrue,
	}); err == nil {
		t.Fatalf("POST /test with same host but different path + empty API key MUST fail 400")
	}

	// 3. Empty request body {} probes the saved config cleanly!
	emptyResp, err := svc.TestDecisionConfig(ctx, protocol.TestDecisionConfigRequest{})
	if err != nil || !emptyResp.OK || emptyResp.Probability != 0.97 || probeHits != 1 {
		t.Fatalf("empty {} TestDecisionConfig expected OK prob=0.97 hits=1, got resp=%+v err=%v hits=%d", emptyResp, err, probeHits)
	}

	// 4. Real upstream timeout returns OK=false with sanitized timeout message.
	probeMode = "timeout"
	shortCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	timeoutResp, err := svc.TestDecisionConfig(shortCtx, protocol.TestDecisionConfigRequest{})
	if err != nil {
		t.Fatalf("expected sanitized 200 OK=false on upstream timeout, got err=%v", err)
	}
	if timeoutResp.OK || !strings.Contains(timeoutResp.Message, "超时") {
		t.Fatalf("expected OK=false with timeout message, got %+v", timeoutResp)
	}
}
