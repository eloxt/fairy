package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV27_ModelAPIFormatOptionsAndResolution(t *testing.T) {
	vals := ModelAPIFormatOptionValues()
	wantVals := []string{
		string(protocol.ModelAPIFormatAuto),
		string(protocol.ModelAPIFormatOpenAIChat),
		string(protocol.ModelAPIFormatOpenAIResponses),
	}
	if len(vals) != len(wantVals) {
		t.Fatalf("unexpected option count: got %v want %v", vals, wantVals)
	}
	for i := range wantVals {
		if vals[i] != wantVals[i] {
			t.Fatalf("option[%d] = %q, want %q", i, vals[i], wantVals[i])
		}
	}

	labelCases := map[string]string{
		"":                                            "自动探测（推荐）",
		string(protocol.ModelAPIFormatAuto):            "自动探测（推荐）",
		string(protocol.ModelAPIFormatOpenAIChat):      "Chat Completions",
		string(protocol.ModelAPIFormatOpenAIResponses): "Responses API",
		" OPENAI_RESPONSES ":                          "Responses API",
		"unknown-value":                               "自动探测（推荐）",
	}
	for in, want := range labelCases {
		if got := ModelAPIFormatOptionLabel(in); got != want {
			t.Fatalf("ModelAPIFormatOptionLabel(%q) = %q, want %q", in, got, want)
		}
	}

	resolveCases := []struct {
		provider protocol.ModelProvider
		raw      string
		want     protocol.ModelAPIFormat
	}{
		{protocol.ProviderOpenAICompat, "", protocol.ModelAPIFormatAuto},
		{protocol.ProviderOpenAICompat, "auto", protocol.ModelAPIFormatAuto},
		{protocol.ProviderOpenAICompat, "openai_chat", protocol.ModelAPIFormatOpenAIChat},
		{protocol.ProviderOpenAICompat, "openai_responses", protocol.ModelAPIFormatOpenAIResponses},
		{protocol.ProviderOpenAICompat, "  OPENAI_RESPONSES ", protocol.ModelAPIFormatOpenAIResponses},
		{protocol.ProviderOpenAICompat, "bogus", protocol.ModelAPIFormatAuto},
		{protocol.ProviderAnthropic, "openai_responses", protocol.ModelAPIFormatAuto},
		{protocol.ProviderAnthropic, "openai_chat", protocol.ModelAPIFormatAuto},
		{protocol.ProviderGemini, "openai_responses", protocol.ModelAPIFormatAuto},
		{protocol.ProviderGemini, "", protocol.ModelAPIFormatAuto},
	}
	for _, tc := range resolveCases {
		if got := ResolveModelAPIFormat(tc.provider, tc.raw); got != tc.want {
			t.Fatalf("ResolveModelAPIFormat(%q, %q) = %q, want %q", tc.provider, tc.raw, got, tc.want)
		}
	}
}

func TestV27_ResolveCreateSupportsCaching(t *testing.T) {
	if got := ResolveCreateSupportsCaching(true, false, false); got != nil {
		t.Fatalf("untouched & unmatched should return nil, got %v", *got)
	}
	if got := ResolveCreateSupportsCaching(false, false, false); got != nil {
		t.Fatalf("untouched & unmatched (false) should return nil, got %v", *got)
	}
	if got := ResolveCreateSupportsCaching(true, false, true); got == nil || !*got {
		t.Fatalf("catalog matched true should return &true, got %v", got)
	}
	if got := ResolveCreateSupportsCaching(false, false, true); got == nil || *got {
		t.Fatalf("catalog matched false should return &false, got %v", got)
	}
	if got := ResolveCreateSupportsCaching(true, true, false); got == nil || !*got {
		t.Fatalf("user toggled true should return &true, got %v", got)
	}
	if got := ResolveCreateSupportsCaching(false, true, false); got == nil || *got {
		t.Fatalf("user toggled false should return &false, got %v", got)
	}
	if got := ResolveCreateSupportsCaching(false, true, true); got == nil || *got {
		t.Fatalf("user override after catalog match should return &false, got %v", got)
	}
}

func TestV27_AppStateAdminModelAPIFormatAndSessionGuards(t *testing.T) {
	var (
		mu              sync.Mutex
		createRawBodies []map[string]any
		patchRawBodies  []map[string]any
		slowHit         = make(chan struct{}, 1)
		releaseSlow     = make(chan struct{})
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/models":
			var raw map[string]any
			_ = json.NewDecoder(r.Body).Decode(&raw)
			if raw["provider_model_id"] == "slow-cancel-model" {
				select {
				case slowHit <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					return
				case <-releaseSlow:
				}
			}
			mu.Lock()
			createRawBodies = append(createRawBodies, raw)
			mu.Unlock()
			writeOK(w, http.StatusCreated, protocol.AdminModelDTO{
				ModelDTO: protocol.ModelDTO{
					ID:              "m-created",
					Provider:        protocol.ModelProvider(raw["provider"].(string)),
					ProviderModelID: raw["provider_model_id"].(string),
					APIFormat:       raw["api_format"].(string),
					DisplayName:     raw["display_name"].(string),
				},
			})

		case r.Method == http.MethodPatch && r.URL.Path == "/v1/admin/models/m-1":
			var raw map[string]any
			_ = json.NewDecoder(r.Body).Decode(&raw)
			mu.Lock()
			patchRawBodies = append(patchRawBodies, raw)
			mu.Unlock()
			writeOK(w, http.StatusOK, protocol.AdminModelDTO{
				ModelDTO: protocol.ModelDTO{
					ID:        "m-1",
					APIFormat: raw["api_format"].(string),
				},
			})

		default:
			writeOK(w, http.StatusOK, map[string]any{})
		}
	}))
	defer srv.Close()

	st, err := OpenLocalStore(filepath.Join(t.TempDir(), "v27_admin_models.db"))
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	defer st.Close()
	secrets := NewMemorySecretStore()
	client := NewClient(srv.URL, "dev-v27", secrets, srv.Client())
	app := NewAppState(st, client, secrets)
	defer app.Shutdown()

	ctx := app.SessionContext()

	// 1. Create openai_compat with openai_responses & nil SupportsCaching (omitted in JSON)
	_, err = app.CreateAdminModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-5",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIResponses),
		DisplayName:     "GPT-5",
		SupportsCaching: nil,
	})
	if err != nil {
		t.Fatalf("CreateAdminModel openai_responses: %v", err)
	}

	// 2. Create openai_compat with explicit SupportsCaching=false & openai_chat
	_, err = app.CreateAdminModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "gpt-4o",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIChat),
		DisplayName:     "GPT-4o",
		SupportsCaching: protocol.BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("CreateAdminModel openai_chat: %v", err)
	}

	// 3. Create anthropic with dirty APIFormat -> normalized to "auto"
	_, err = app.CreateAdminModel(ctx, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4",
		APIFormat:       string(protocol.ModelAPIFormatOpenAIResponses),
		DisplayName:     "Claude Sonnet 4",
		SupportsCaching: protocol.BoolPtr(true),
	})
	if err != nil {
		t.Fatalf("CreateAdminModel anthropic: %v", err)
	}

	// 4. Update openai_compat -> preserves openai_responses; Update gemini -> forces "auto"
	respFmt := string(protocol.ModelAPIFormatOpenAIResponses)
	_, err = app.UpdateAdminModel(ctx, "m-1", protocol.ProviderOpenAICompat, protocol.UpdateModelRequest{
		APIFormat:       &respFmt,
		SupportsCaching: protocol.BoolPtr(true),
	})
	if err != nil {
		t.Fatalf("UpdateAdminModel openai_compat: %v", err)
	}
	chatFmt := string(protocol.ModelAPIFormatOpenAIChat)
	_, err = app.UpdateAdminModel(ctx, "m-1", protocol.ProviderGemini, protocol.UpdateModelRequest{
		APIFormat:       &chatFmt,
		SupportsCaching: protocol.BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("UpdateAdminModel gemini: %v", err)
	}

	mu.Lock()
	if len(createRawBodies) != 3 {
		mu.Unlock()
		t.Fatalf("expected 3 create requests, got %d", len(createRawBodies))
	}
	if createRawBodies[0]["api_format"] != "openai_responses" {
		mu.Unlock()
		t.Fatalf("create[0] api_format = %v, want openai_responses", createRawBodies[0]["api_format"])
	}
	if _, exists := createRawBodies[0]["supports_caching"]; exists {
		mu.Unlock()
		t.Fatalf("create[0] supports_caching should be omitted when nil, got %v", createRawBodies[0]["supports_caching"])
	}
	if createRawBodies[1]["api_format"] != "openai_chat" || createRawBodies[1]["supports_caching"] != false {
		mu.Unlock()
		t.Fatalf("create[1] unexpected payload: %+v", createRawBodies[1])
	}
	if createRawBodies[2]["api_format"] != "auto" || createRawBodies[2]["supports_caching"] != true {
		mu.Unlock()
		t.Fatalf("create[2] anthropic should normalize api_format to auto, got %+v", createRawBodies[2])
	}
	if len(patchRawBodies) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 patch requests, got %d", len(patchRawBodies))
	}
	if patchRawBodies[0]["api_format"] != "openai_responses" || patchRawBodies[0]["supports_caching"] != true {
		mu.Unlock()
		t.Fatalf("patch[0] unexpected payload: %+v", patchRawBodies[0])
	}
	if patchRawBodies[1]["api_format"] != "auto" || patchRawBodies[1]["supports_caching"] != false {
		mu.Unlock()
		t.Fatalf("patch[1] gemini should normalize api_format to auto, got %+v", patchRawBodies[1])
	}
	mu.Unlock()

	// 5. Auth session cancellation: Logout cancels in-flight CreateAdminModel via SessionContext
	errCh := make(chan error, 1)
	go func() {
		_, cErr := app.CreateAdminModel(app.SessionContext(), protocol.CreateModelRequest{
			Provider:        protocol.ProviderOpenAICompat,
			ProviderModelID: "slow-cancel-model",
			DisplayName:     "Slow Cancel",
		})
		errCh <- cErr
	}()
	select {
	case <-slowHit:
	case <-time.After(2 * time.Second):
		t.Fatalf("slow CreateAdminModel did not reach server")
	}
	app.Logout(context.Background(), false)
	select {
	case cErr := <-errCh:
		if cErr == nil || (!errors.Is(cErr, context.Canceled) && !errors.Is(cErr, context.DeadlineExceeded)) {
			t.Fatalf("expected context cancellation on Logout, got %v", cErr)
		}
	case <-time.After(2 * time.Second):
		close(releaseSlow)
		t.Fatalf("in-flight CreateAdminModel was not canceled by Logout")
	}
	close(releaseSlow)
}
