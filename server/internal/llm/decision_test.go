package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV215_NormalizeDecisionEndpoint(t *testing.T) {
	cases := []struct {
		name     string
		proto    protocol.DecisionProtocol
		raw      string
		wantEnd  string
		wantBase string
		wantErr  bool
	}{
		{
			name:     "openai_default",
			proto:    protocol.DecisionProtocolOpenAI,
			raw:      "",
			wantEnd:  "https://api.openai.com/v1/decisions",
			wantBase: "https://api.openai.com/v1",
		},
		{
			name:     "openai_full_endpoint_no_double_suffix",
			proto:    protocol.DecisionProtocolOpenAI,
			raw:      "https://api.openai.com:443/v1/decisions/",
			wantEnd:  "https://api.openai.com/v1/decisions",
			wantBase: "https://api.openai.com/v1",
		},
		{
			name:     "systemone_default",
			proto:    protocol.DecisionProtocolSystemOne,
			raw:      "",
			wantEnd:  "https://api.typesafe.ai/v1/systemone",
			wantBase: "https://api.typesafe.ai/v1",
		},
		{
			name:     "systemone_dashscope_compatible_mode",
			proto:    protocol.DecisionProtocolSystemOne,
			raw:      "https://dashscope.aliyuncs.com/compatible-mode/v1/",
			wantEnd:  "https://dashscope.aliyuncs.com/compatible-mode/v1/systemone",
			wantBase: "https://dashscope.aliyuncs.com/compatible-mode/v1",
		},
		{
			name:     "gemini_official_empty_path",
			proto:    protocol.DecisionProtocolGemini,
			raw:      "https://generativelanguage.googleapis.com",
			wantEnd:  "https://generativelanguage.googleapis.com/v1beta/decisions",
			wantBase: "https://generativelanguage.googleapis.com/v1beta",
		},
		{
			name:     "gemini_official_v1_rewritten_to_v1beta",
			proto:    protocol.DecisionProtocolGemini,
			raw:      "https://generativelanguage.googleapis.com/v1/",
			wantEnd:  "https://generativelanguage.googleapis.com/v1beta/decisions",
			wantBase: "https://generativelanguage.googleapis.com/v1beta",
		},
		{
			name:     "gemini_custom_proxy_preserves_prefix",
			proto:    protocol.DecisionProtocolGemini,
			raw:      "https://proxy.example.com/gemini/v1beta",
			wantEnd:  "https://proxy.example.com/gemini/v1beta/decisions",
			wantBase: "https://proxy.example.com/gemini/v1beta",
		},
		{
			name:    "reject_query_key_leak",
			proto:   protocol.DecisionProtocolGemini,
			raw:     "https://generativelanguage.googleapis.com/v1beta?key=secret",
			wantErr: true,
		},
		{
			name:    "reject_userinfo",
			proto:   protocol.DecisionProtocolOpenAI,
			raw:     "https://user:pass@api.openai.com/v1",
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			end, base, err := NormalizeDecisionEndpoint(tc.proto, tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got end=%q base=%q", end, base)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if end != tc.wantEnd || base != tc.wantBase {
				t.Fatalf("got end=%q base=%q, want end=%q base=%q", end, base, tc.wantEnd, tc.wantBase)
			}
		})
	}
}

// AC-1: OpenAI Decisions protocol contract (binary/choice/score batch, predicate merges descriptions with no criteria key, refusal, usage).
func TestV215_OpenAIDecisions_BatchRefusalAndUsage(t *testing.T) {
	var (
		gotPath string
		gotAuth string
		gotBody map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": []map[string]any{
				{"type": "predicate", "name": "related", "probability": 0.87},
				{"type": "choice", "name": "intent", "choice": "coding", "probabilities": map[string]float64{"coding": 0.8, "chat": 0.2}, "confidence": 0.8},
				{"type": "score", "name": "urgency", "score": 2.5, "confidence": 0.9},
			},
			"usage": map[string]any{
				"input_tokens": 500,
				"input_tokens_details": map[string]any{
					"cached_tokens": 300,
				},
			},
		})
	}))
	defer srv.Close()

	dc := NewHTTPDecisionClient(WithDecisionHTTPClient(srv.Client()))
	resp, err := dc.Decide(context.Background(), DecisionRequest{
		Config: DecisionRuntimeConfig{
			Protocol: protocol.DecisionProtocolOpenAI,
			BaseURL:  srv.URL + "/v1",
			APIKey:   "sk-openai-dec-test",
			ModelID:  "gpt-6-luna",
		},
		InputText: "user: continue refactoring router.go",
		Questions: []DecisionQuestion{
			{
				Name:             "related",
				Type:             DecisionQuestionBinary,
				Instructions:     "Is this related?",
				TrueDescription:  "Same topic",
				FalseDescription: "New topic",
			},
			{
				Name:         "intent",
				Type:         DecisionQuestionChoice,
				Instructions: "Classify intent",
				Choices: []DecisionChoiceOption{
					{Value: "coding", Description: "Code editing"},
					{Value: "chat", Description: "Casual chat"},
				},
			},
			{
				Name:         "urgency",
				Type:         DecisionQuestionScore,
				Instructions: "Rate urgency",
				ScoreLevels: []DecisionScoreLevel{
					{Label: "low", Description: "Not urgent"},
					{Label: "medium", Description: "Soon"},
					{Label: "high", Description: "Immediate"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Decide failed: %v", err)
	}
	if gotPath != "/v1/decisions" {
		t.Fatalf("path = %q, want /v1/decisions", gotPath)
	}
	if gotAuth != "Bearer sk-openai-dec-test" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	qs, ok := gotBody["questions"].([]any)
	if !ok || len(qs) != 3 {
		t.Fatalf("expected questions JSON array of 3, got %#v", gotBody["questions"])
	}
	q0 := qs[0].(map[string]any)
	if q0["type"] != "predicate" {
		t.Fatalf("q0.type = %v, want predicate", q0["type"])
	}
	if _, hasCriteria := q0["criteria"]; hasCriteria {
		t.Fatalf("OpenAI predicate must NEVER include criteria key: %#v", q0)
	}
	if !strings.Contains(q0["instructions"].(string), "True: Same topic") || !strings.Contains(q0["instructions"].(string), "False: New topic") {
		t.Fatalf("expected merged true/false descriptions in predicate instructions, got %q", q0["instructions"])
	}
	if resp.Answers["related"].TrueProbability != 0.87 {
		t.Fatalf("related prob = %v, want 0.87", resp.Answers["related"].TrueProbability)
	}
	if resp.Answers["intent"].Choice != "coding" || resp.Answers["urgency"].Score != 2.5 {
		t.Fatalf("unexpected choice/score answers: %+v", resp.Answers)
	}
	if resp.Usage.InputTokens != 500 || resp.Usage.CachedInputTokens != 300 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}

	// Refusal response returns RefusedOrBlocked=true and err=nil (never trips breaker).
	refusalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": []map[string]any{
				{"type": "refusal", "name": "related", "refusal": "policy_violation"},
			},
		})
	}))
	defer refusalSrv.Close()
	dcRefusal := NewHTTPDecisionClient(WithDecisionHTTPClient(refusalSrv.Client()))
	refResp, refErr := dcRefusal.Decide(context.Background(), DecisionRequest{
		Config: DecisionRuntimeConfig{
			Protocol: protocol.DecisionProtocolOpenAI,
			BaseURL:  refusalSrv.URL + "/v1",
			ModelID:  "gpt-6-luna",
		},
		InputText: "sensitive content",
		Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "Is related?"}},
	})
	if refErr != nil {
		t.Fatalf("refusal must return err=nil, got %v", refErr)
	}
	if !refResp.Answers["related"].RefusedOrBlocked {
		t.Fatalf("expected RefusedOrBlocked=true, got %+v", refResp.Answers["related"])
	}
}

// AC-2: System One protocol contract (TypeSafe & DashScope /compatible-mode/v1, non-null state, omit empty criteria).
func TestV215_SystemOne_WireFormatAndGuardrails(t *testing.T) {
	var (
		gotPath string
		gotAuth string
		rawBody string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var buf map[string]any
		b, _ := ssrfguard.ReadLimitedBody(r.Body, 1<<20)
		rawBody = string(b)
		_ = json.Unmarshal(b, &buf)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"related": map[string]any{"type": "noul", "noul": 0.23},
				"bare":    map[string]any{"type": "noul", "noul": 0.91},
			},
			"usage": map[string]any{"input_tokens": 180},
		})
	}))
	defer srv.Close()

	dc := NewHTTPDecisionClient(WithDecisionHTTPClient(srv.Client()))
	resp, err := dc.Decide(context.Background(), DecisionRequest{
		Config: DecisionRuntimeConfig{
			Protocol: protocol.DecisionProtocolSystemOne,
			BaseURL:  srv.URL + "/compatible-mode/v1",
			APIKey:   "sk-dashscope-jev",
			ModelID:  "jev-latest",
		},
		// Empty InputText and nil StructuredData -> state MUST be "" (NEVER null)!
		InputText: "",
		Questions: []DecisionQuestion{
			{
				Name:             "related",
				Type:             DecisionQuestionBinary,
				Instructions:     "Continue topic?",
				TrueDescription:  "Continues",
				FalseDescription: "New topic",
			},
			{
				Name:         "bare",
				Type:         DecisionQuestionBinary,
				Instructions: "Simple check",
				// Empty TrueDescription & FalseDescription -> criteria MUST be omitted completely!
			},
		},
	})
	if err != nil {
		t.Fatalf("System One Decide failed: %v", err)
	}
	if gotPath != "/compatible-mode/v1/systemone" {
		t.Fatalf("path = %q, want /compatible-mode/v1/systemone", gotPath)
	}
	if gotAuth != "Bearer sk-dashscope-jev" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if strings.Contains(rawBody, `"state":null`) {
		t.Fatalf("System One state MUST NEVER be null, body=%s", rawBody)
	}
	var decoded map[string]any
	_ = json.Unmarshal([]byte(rawBody), &decoded)
	if decoded["state"] != "" {
		t.Fatalf("expected empty string state, got %#v", decoded["state"])
	}
	qMap := decoded["questions"].(map[string]any)
	qRel := qMap["related"].(map[string]any)
	crit := qRel["criteria"].(map[string]any)
	if crit["true"] != "Continues" || crit["false"] != "New topic" {
		t.Fatalf("unexpected System One criteria: %#v", crit)
	}
	qBare := qMap["bare"].(map[string]any)
	if _, hasCrit := qBare["criteria"]; hasCrit {
		t.Fatalf("System One bare binary question MUST omit criteria key, got %#v", qBare)
	}
	if resp.Answers["related"].TrueProbability != 0.23 || resp.Usage.InputTokens != 180 {
		t.Fatalf("unexpected System One response: %+v", resp)
	}
}

// AC-3: Gemini Decisions wire format, x-goog-api-key only, dual-mode safety blocks, and non-safety 400.
func TestV215_GeminiDecisions_WireFormatAndDualModeSafety(t *testing.T) {
	var (
		gotPath  string
		gotQuery string
		gotKey   string
		gotAuth  string
		gotBody  map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotKey = r.Header.Get("x-goog-api-key")
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"related": map[string]any{"type": "noul", "noul": 0.64},
			},
			"usage": map[string]any{"total_input_tokens": 310},
		})
	}))
	defer srv.Close()

	dc := NewHTTPDecisionClient(WithDecisionHTTPClient(srv.Client()))
	resp, err := dc.Decide(context.Background(), DecisionRequest{
		Config: DecisionRuntimeConfig{
			Protocol: protocol.DecisionProtocolGemini,
			BaseURL:  srv.URL + "/gemini/v1beta",
			APIKey:   "AIza-test-gemini-key",
			ModelID:  "gemini-decision-1",
		},
		InputText: "hello world",
		Questions: []DecisionQuestion{{
			Name:             "related",
			Type:             DecisionQuestionBinary,
			Instructions:     "Is related?",
			TrueDescription:  "Yes",
			FalseDescription: "No",
		}},
	})
	if err != nil {
		t.Fatalf("Gemini Decide failed: %v", err)
	}
	if gotPath != "/gemini/v1beta/decisions" || gotQuery != "" {
		t.Fatalf("path=%q query=%q, want /gemini/v1beta/decisions with empty query", gotPath, gotQuery)
	}
	if gotKey != "AIza-test-gemini-key" || gotAuth != "" {
		t.Fatalf("expected x-goog-api-key only, got x-goog-api-key=%q Authorization=%q", gotKey, gotAuth)
	}
	if _, hasState := gotBody["state"]; hasState {
		t.Fatalf("Gemini payload must use top-level input, NOT state: %#v", gotBody)
	}
	if gotBody["input"] != "hello world" {
		t.Fatalf("unexpected Gemini input: %#v", gotBody["input"])
	}
	qMap := gotBody["questions"].(map[string]any)
	crit := qMap["related"].(map[string]any)["criteria"].(map[string]any)
	if crit["true_description"] != "Yes" || crit["false_description"] != "No" {
		t.Fatalf("unexpected Gemini noul criteria: %#v", crit)
	}
	if resp.Answers["related"].TrueProbability != 0.64 || resp.Usage.InputTokens != 310 {
		t.Fatalf("unexpected Gemini response: %+v", resp)
	}

	// Invalid question key fails client-side validation.
	if _, err := dc.Decide(context.Background(), DecisionRequest{
		Config:    DecisionRuntimeConfig{Protocol: protocol.DecisionProtocolGemini, BaseURL: srv.URL, ModelID: "m"},
		InputText: "x",
		Questions: []DecisionQuestion{{Name: "bad key!", Type: DecisionQuestionBinary, Instructions: "check"}},
	}); err == nil {
		t.Fatalf("expected validation error for invalid question key")
	}

	// Dual-mode safety block A: HTTP 400 with structured safety code -> RefusedOrBlocked=true, err=nil.
	srv400Safety := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":   400,
				"status": "PROHIBITED_CONTENT",
				"details": []map[string]any{
					{"reason": "SAFETY"},
				},
			},
		})
	}))
	defer srv400Safety.Close()
	rA, errA := NewHTTPDecisionClient(WithDecisionHTTPClient(srv400Safety.Client())).Decide(context.Background(), DecisionRequest{
		Config:    DecisionRuntimeConfig{Protocol: protocol.DecisionProtocolGemini, BaseURL: srv400Safety.URL, ModelID: "m"},
		InputText: "blocked",
		Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "check"}},
	})
	if errA != nil || !rA.Answers["related"].RefusedOrBlocked {
		t.Fatalf("Gemini 400 safety block must return RefusedOrBlocked=true & err=nil, got resp=%+v err=%v", rA, errA)
	}

	// Ordinary HTTP 400 whose free-form message mentions "safety" MUST remain an error (NOT safety block).
	srv400BadParam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":    400,
				"status":  "INVALID_ARGUMENT",
				"message": "Invalid model name for safety check parameter",
			},
		})
	}))
	defer srv400BadParam.Close()
	if _, err := NewHTTPDecisionClient(WithDecisionHTTPClient(srv400BadParam.Client())).Decide(context.Background(), DecisionRequest{
		Config:    DecisionRuntimeConfig{Protocol: protocol.DecisionProtocolGemini, BaseURL: srv400BadParam.URL, ModelID: "bad"},
		InputText: "x",
		Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "check"}},
	}); err == nil {
		t.Fatalf("ordinary 400 mentioning safety in error.message must NOT be misclassified as safety block")
	}

	// Dual-mode safety block B: HTTP 200 with prompt_feedback.block_reason & empty answers -> RefusedOrBlocked=true, err=nil.
	srv200Block := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers":         map[string]any{},
			"prompt_feedback": map[string]any{"block_reason": "SAFETY"},
		})
	}))
	defer srv200Block.Close()
	rB, errB := NewHTTPDecisionClient(WithDecisionHTTPClient(srv200Block.Client())).Decide(context.Background(), DecisionRequest{
		Config:    DecisionRuntimeConfig{Protocol: protocol.DecisionProtocolGemini, BaseURL: srv200Block.URL, ModelID: "m"},
		InputText: "blocked2",
		Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "check"}},
	})
	if errB != nil || !rB.Answers["related"].RefusedOrBlocked {
		t.Fatalf("Gemini 200 block_reason must return RefusedOrBlocked=true & err=nil, got resp=%+v err=%v", rB, errB)
	}
}

// AC-10: SSRF blocking, allow_private_ip local allowance while still blocking cloud metadata, and 302 redirect disallowance.
func TestV215_DecisionClient_SSRFAndNoRedirect(t *testing.T) {
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{"related": map[string]any{"type": "noul", "noul": 0.77}},
		})
	}))
	defer localSrv.Close()

	strictPol := ssrfguard.DefaultOutboundPolicy()
	dc := NewHTTPDecisionClient(WithDecisionSSRFPolicy(&strictPol))

	// 1. allow_private_ip=false blocks loopback & metadata IPs.
	for _, blockedURL := range []string{localSrv.URL, "http://169.254.169.254/latest", "http://10.0.0.1:8000/v1"} {
		_, err := dc.Decide(context.Background(), DecisionRequest{
			Config: DecisionRuntimeConfig{
				Protocol:       protocol.DecisionProtocolSystemOne,
				BaseURL:        blockedURL,
				ModelID:        "jev",
				AllowPrivateIP: false,
			},
			InputText: "hi",
			Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "check"}},
		})
		var decErr *DecisionError
		if !errors.As(err, &decErr) || decErr.Kind != DecisionErrSSRF {
			t.Fatalf("expected SSRF block for %s with allow_private_ip=false, got %v", blockedURL, err)
		}
	}

	// 2. allow_private_ip=true permits 127.0.0.1 HTTP mock System One...
	resp, err := dc.Decide(context.Background(), DecisionRequest{
		Config: DecisionRuntimeConfig{
			Protocol:       protocol.DecisionProtocolSystemOne,
			BaseURL:        localSrv.URL,
			ModelID:        "jev",
			AllowPrivateIP: true,
		},
		InputText: "hi",
		Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "check"}},
	})
	if err != nil || resp.Answers["related"].TrueProbability != 0.77 {
		t.Fatalf("allow_private_ip=true must allow local System One server, got resp=%+v err=%v", resp, err)
	}

	// ...but STILL permanently blocks AWS/GCP/Alibaba Cloud metadata IPs!
	for _, metaURL := range []string{"http://169.254.169.254/v1", "http://100.100.100.200/v1"} {
		_, err := dc.Decide(context.Background(), DecisionRequest{
			Config: DecisionRuntimeConfig{
				Protocol:       protocol.DecisionProtocolSystemOne,
				BaseURL:        metaURL,
				ModelID:        "jev",
				AllowPrivateIP: true,
			},
			InputText: "hi",
			Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "check"}},
		})
		var decErr *DecisionError
		if !errors.As(err, &decErr) || decErr.Kind != DecisionErrSSRF {
			t.Fatalf("cloud metadata %s MUST remain blocked even with allow_private_ip=true, got %v", metaURL, err)
		}
	}

	// 3. 302 redirect MUST NOT be followed (0 requests hit redirect target; API key never forwarded).
	var evilHits atomic.Int32
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer evilSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evilSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = dc.Decide(ctx, DecisionRequest{
		Config: DecisionRuntimeConfig{
			Protocol:       protocol.DecisionProtocolOpenAI,
			BaseURL:        redirSrv.URL,
			APIKey:         "sk-super-secret",
			ModelID:        "gpt-6-luna",
			AllowPrivateIP: true,
		},
		InputText: "hi",
		Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "check"}},
	})
	var decErr *DecisionError
	if !errors.As(err, &decErr) || decErr.Kind != DecisionErrSSRF {
		t.Fatalf("expected SSRF redirect disallow error, got %v", err)
	}
	if evilHits.Load() != 0 {
		t.Fatalf("redirect target must receive 0 requests, got %d", evilHits.Load())
	}
}

type decisionRoundTripFunc func(*http.Request) (*http.Response, error)

func (f decisionRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// P1-1 regression: transport returning wrapped context.Canceled while caller ctx is NOT canceled
// MUST return non-nil *DecisionError (Kind == DecisionErrNetwork), NEVER nil.
func TestV215_DecisionClient_TransportCanceledWithActiveCtxReturnsNetworkError(t *testing.T) {
	httpClient := &http.Client{
		Transport: decisionRoundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, errors.Join(errors.New("http2 stream reset"), context.Canceled)
		}),
	}
	dc := NewHTTPDecisionClient(WithDecisionHTTPClient(httpClient))

	// Active caller context -> must return non-nil DecisionErrNetwork.
	_, err := dc.Decide(context.Background(), DecisionRequest{
		Config: DecisionRuntimeConfig{
			Protocol:       protocol.DecisionProtocolOpenAI,
			BaseURL:        "http://127.0.0.1:9999/v1",
			ModelID:        "gpt-5-decision-mini",
			AllowPrivateIP: true,
		},
		InputText: "hello",
		Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "check"}},
	})
	if err == nil {
		t.Fatalf("expected non-nil DecisionError when transport cancels with active ctx, got nil")
	}
	var decErr *DecisionError
	if !errors.As(err, &decErr) || decErr.Kind != DecisionErrNetwork {
		t.Fatalf("expected DecisionErrNetwork, got %T %v", err, err)
	}

	// Caller-canceled context -> returns context.Canceled.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, errCanceled := dc.Decide(canceledCtx, DecisionRequest{
		Config: DecisionRuntimeConfig{
			Protocol:       protocol.DecisionProtocolOpenAI,
			BaseURL:        "http://127.0.0.1:9999/v1",
			ModelID:        "gpt-5-decision-mini",
			AllowPrivateIP: true,
		},
		InputText: "hello",
		Questions: []DecisionQuestion{{Name: "related", Type: DecisionQuestionBinary, Instructions: "check"}},
	})
	if !errors.Is(errCanceled, context.Canceled) {
		t.Fatalf("expected context.Canceled for caller-canceled ctx, got %v", errCanceled)
	}
}

// P2-2 regression: Gemini HTTP 200 with prompt_feedback.block_reason AND empty answer object placeholders {}.
func TestV215_GeminiDecisions_BlockReasonWithEmptyAnswerPlaceholder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"prompt_feedback":{"block_reason":"SAFETY"},
			"answers":{"related":{},"category":{},"quality":{}},
			"usage":{"total_input_tokens":140}
		}`))
	}))
	defer srv.Close()

	dc := NewHTTPDecisionClient(WithDecisionHTTPClient(srv.Client()))
	resp, err := dc.Decide(context.Background(), DecisionRequest{
		Config: DecisionRuntimeConfig{
			Protocol:       protocol.DecisionProtocolGemini,
			BaseURL:        srv.URL + "/v1beta",
			APIKey:         "gemini-key",
			ModelID:        "gemini-decision-1",
			AllowPrivateIP: true,
		},
		InputText: "test",
		Questions: []DecisionQuestion{
			{Name: "related", Type: DecisionQuestionBinary, Instructions: "is related"},
			{Name: "category", Type: DecisionQuestionChoice, Instructions: "pick", Choices: []DecisionChoiceOption{{Value: "a"}, {Value: "b"}}},
			{Name: "quality", Type: DecisionQuestionScore, Instructions: "rate", ScoreLevels: []DecisionScoreLevel{{Label: "1"}, {Label: "2"}}},
		},
	})
	if err != nil {
		t.Fatalf("expected nil error on Gemini 200 block_reason + empty placeholder answers, got %v", err)
	}
	for _, name := range []string{"related", "category", "quality"} {
		ans, ok := resp.Answers[name]
		if !ok || !ans.RefusedOrBlocked {
			t.Fatalf("question %q expected RefusedOrBlocked=true, got %+v (ok=%v)", name, ans, ok)
		}
	}
}

// P2-3 regression: choice whitelist and score scale bounds enforced across all 3 protocols.
func TestV215_DecisionClient_ChoiceWhitelistAndScoreScaleBounds(t *testing.T) {
	protocols := []struct {
		proto      protocol.DecisionProtocol
		badChoice  string
		badScoreLo string
		badScoreHi string
		goodBody   string
	}{
		{
			proto:      protocol.DecisionProtocolOpenAI,
			badChoice:  `{"answers":[{"name":"cat","type":"choice","choice":"invented"},{"name":"rate","type":"score","score":2}]}`,
			badScoreLo: `{"answers":[{"name":"cat","type":"choice","choice":"a"},{"name":"rate","type":"score","score":-0.5}]}`,
			badScoreHi: `{"answers":[{"name":"cat","type":"choice","choice":"a"},{"name":"rate","type":"score","score":4}]}`,
			goodBody:   `{"answers":[{"name":"cat","type":"choice","choice":"b"},{"name":"rate","type":"score","score":3}]}`,
		},
		{
			proto:      protocol.DecisionProtocolSystemOne,
			badChoice:  `{"answers":{"cat":{"choice":"invented"},"rate":{"score":2}}}`,
			badScoreLo: `{"answers":{"cat":{"choice":"a"},"rate":{"score":-1}}}`,
			badScoreHi: `{"answers":{"cat":{"choice":"a"},"rate":{"score":3.1}}}`,
			goodBody:   `{"answers":{"cat":{"choice":"a"},"rate":{"score":0}}}`,
		},
		{
			proto:      protocol.DecisionProtocolGemini,
			badChoice:  `{"answers":{"cat":{"choice":"invented"},"rate":{"score":2}}}`,
			badScoreLo: `{"answers":{"cat":{"choice":"a"},"rate":{"score":-0.1}}}`,
			badScoreHi: `{"answers":{"cat":{"choice":"a"},"rate":{"score":99}}}`,
			goodBody:   `{"answers":{"cat":{"choice":"b"},"rate":{"score":2.5}}}`,
		},
	}

	questions := []DecisionQuestion{
		{Name: "cat", Type: DecisionQuestionChoice, Instructions: "pick", Choices: []DecisionChoiceOption{{Value: "a"}, {Value: "b"}}},
		{Name: "rate", Type: DecisionQuestionScore, Instructions: "score", ScoreLevels: []DecisionScoreLevel{{Label: "low"}, {Label: "mid"}, {Label: "high"}}},
	}

	for _, tc := range protocols {
		t.Run(string(tc.proto), func(t *testing.T) {
			var payload string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(payload))
			}))
			defer srv.Close()

			dc := NewHTTPDecisionClient(WithDecisionHTTPClient(srv.Client()))
			call := func(body string) (DecisionResponse, error) {
				payload = body
				return dc.Decide(context.Background(), DecisionRequest{
					Config: DecisionRuntimeConfig{
						Protocol:       tc.proto,
						BaseURL:        srv.URL,
						ModelID:        "test-model",
						AllowPrivateIP: true,
					},
					InputText: "sample",
					Questions: questions,
				})
			}

			for name, bad := range map[string]string{
				"badChoice":  tc.badChoice,
				"badScoreLo": tc.badScoreLo,
				"badScoreHi": tc.badScoreHi,
			} {
				_, err := call(bad)
				var decErr *DecisionError
				if !errors.As(err, &decErr) || decErr.Kind != DecisionErrParse {
					t.Fatalf("%s/%s expected DecisionErrParse, got %v", tc.proto, name, err)
				}
			}

			resp, err := call(tc.goodBody)
			if err != nil {
				t.Fatalf("%s/goodBody unexpected error: %v", tc.proto, err)
			}
			if resp.Answers["cat"].Choice != "a" && resp.Answers["cat"].Choice != "b" {
				t.Fatalf("unexpected choice: %+v", resp.Answers["cat"])
			}
		})
	}
}
