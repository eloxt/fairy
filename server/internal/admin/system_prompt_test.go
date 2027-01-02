package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	chatctx "github.com/eloxt/fairy/server/internal/context"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

type adminSystemPromptEnv struct {
	svc        *Service
	mux        *http.ServeMux
	store      *store.MemoryStore
	bus        *realtime.MemoryBus
	adminToken string
	adminID    string
	userToken  string
}

func setupAdminSystemPromptTest(t *testing.T) *adminSystemPromptEnv {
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
		JWTSecret:       "test-jwt-secret-v211-sysprompt-32b!!",
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 24 * time.Hour,
	})
	if err := authSvc.BootstrapOwner(ctx, "owner@v211.test", "OwnerPass123!", "ZaneOwner"); err != nil {
		t.Fatalf("BootstrapOwner: %v", err)
	}
	adminLogin, err := authSvc.Login(ctx, protocol.LoginRequest{
		Email:    "owner@v211.test",
		Password: "OwnerPass123!",
		DeviceID: "dev-admin",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Login admin: %v", err)
	}

	regUser, err := authSvc.Register(ctx, protocol.RegisterRequest{
		Email:    "member@v211.test",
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
		Email:    "member@v211.test",
		Password: "MemberPass123!",
		DeviceID: "dev-member",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Login member: %v", err)
	}

	usageSvc := usage.NewService(st)
	svc := NewService(st, authSvc, usageSvc, bus)
	handler := NewHandler(svc, authSvc)
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)

	return &adminSystemPromptEnv{
		svc:        svc,
		mux:        mux,
		store:      st,
		bus:        bus,
		adminToken: adminLogin.AccessToken,
		adminID:    adminLogin.User.ID,
		userToken:  userLogin.AccessToken,
	}
}

func (e *adminSystemPromptEnv) doJSON(t *testing.T, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, req)
	return rr
}

func decodeAPIEnvelope[T any](t *testing.T, rr *httptest.ResponseRecorder) (protocol.APIResponse[T], []byte) {
	t.Helper()
	raw := rr.Body.Bytes()
	var env protocol.APIResponse[T]
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode envelope (status=%d body=%s): %v", rr.Code, string(raw), err)
	}
	return env, raw
}

func TestNonAdminForbiddenOnSystemPromptEndpoints(t *testing.T) {
	env := setupAdminSystemPromptTest(t)

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/admin/system-prompt", nil},
		{http.MethodPut, "/v1/admin/system-prompt", protocol.UpdateAdminSystemPromptRequest{Template: "hello"}},
		{http.MethodPost, "/v1/admin/system-prompt/reset", protocol.ResetAdminSystemPromptRequest{}},
		{http.MethodPost, "/v1/admin/system-prompt/preview", protocol.PreviewAdminSystemPromptRequest{Template: "hello"}},
	}

	for _, tc := range cases {
		// Unauthenticated -> 401
		rrUnauth := env.doJSON(t, tc.method, tc.path, "", tc.body)
		if rrUnauth.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauth status = %d, want 401", tc.method, tc.path, rrUnauth.Code)
		}
		// Non-admin active member -> 403 ERR_FORBIDDEN
		rrUser := env.doJSON(t, tc.method, tc.path, env.userToken, tc.body)
		if rrUser.Code != http.StatusForbidden {
			t.Fatalf("%s %s non-admin status = %d, want 403 (body=%s)", tc.method, tc.path, rrUser.Code, rrUser.Body.String())
		}
	}
}

func TestAdminSystemPromptCRUDAndMultiReplicaInvalidation(t *testing.T) {
	env := setupAdminSystemPromptTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Wire two replica providers subscribed to the shared RealtimeBus + local invalidator on Service.
	replicaA := chatctx.NewCachedAdminSystemPromptProvider(env.store, 30*time.Second)
	replicaB := chatctx.NewCachedAdminSystemPromptProvider(env.store, 30*time.Second)
	env.svc.SetSystemPromptInvalidator(replicaA)

	subA, err := replicaA.StartInvalidationSubscriber(ctx, env.bus)
	if err != nil {
		t.Fatalf("subA: %v", err)
	}
	defer subA.Close()
	subB, err := replicaB.StartInvalidationSubscriber(ctx, env.bus)
	if err != nil {
		t.Fatalf("subB: %v", err)
	}
	defer subB.Close()

	// 1. Initial GET returns built-in default (Version=0, IsDefault=true, 6 placeholders).
	rrGet0 := env.doJSON(t, http.MethodGet, "/v1/admin/system-prompt", env.adminToken, nil)
	if rrGet0.Code != http.StatusOK {
		t.Fatalf("GET initial status=%d body=%s", rrGet0.Code, rrGet0.Body.String())
	}
	env0, _ := decodeAPIEnvelope[protocol.AdminSystemPromptDTO](t, rrGet0)
	if !env0.Data.IsDefault || env0.Data.Version != 0 || env0.Data.ForceEffectiveVersion != 0 {
		t.Fatalf("unexpected initial DTO: %+v", env0.Data)
	}
	if env0.Data.Template != prompttmpl.DefaultSystemPromptTemplate || env0.Data.DefaultTemplate != prompttmpl.DefaultSystemPromptTemplate {
		t.Fatalf("initial template must equal PRD Appendix A default")
	}
	if len(env0.Data.Placeholders) != 6 || !env0.Data.Validation.Valid || len(env0.Data.Validation.Blockers) != 0 || len(env0.Data.Validation.Warnings) != 0 {
		t.Fatalf("expected 6 placeholders and clean valid default (0 blockers, 0 warnings), got len=%d validation=%+v", len(env0.Data.Placeholders), env0.Data.Validation)
	}
	if !strings.Contains(env0.Data.Template, "## 2. Output (`send_message`) & Status (`<fairy_status>`)") ||
		!strings.Contains(env0.Data.Template, "## 3. Context, Attachments, Search & Memory") ||
		!strings.Contains(env0.Data.Template, "**Summary Pointers**") ||
		env0.Data.SHA256Prefix != "1f952179d161b3b6" ||
		env0.Data.Validation.RuneCount != 7637 {
		t.Fatalf("initial default template must match V2.21.1 streamlined English baseline (sha=%s runes=%d)", env0.Data.SHA256Prefix, env0.Data.Validation.RuneCount)
	}

	// Warm both replica caches at v0.
	if cA, _ := replicaA.Get(ctx); cA.Version != 0 {
		t.Fatalf("expected replicaA v0, got v%d", cA.Version)
	}
	if cB, _ := replicaB.Get(ctx); cB.Version != 0 {
		t.Fatalf("expected replicaB v0, got v%d", cB.Version)
	}

	// 2. PUT custom template (ApplyImmediately=false, CRLF normalized to LF).
	customV1 := "You are {{bot_name}}.\r\nDate: {{local_date}}\r\nUse send_message, <fairy_status>, <retrieved_context>.\r\n{{procedural_preferences}}"
	v0 := int64(0)
	rrPut1 := env.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", env.adminToken, protocol.UpdateAdminSystemPromptRequest{
		Template:         customV1,
		ApplyImmediately: false,
		ExpectedVersion:  &v0,
	})
	if rrPut1.Code != http.StatusOK {
		t.Fatalf("PUT v1 status=%d body=%s", rrPut1.Code, rrPut1.Body.String())
	}
	env1, _ := decodeAPIEnvelope[protocol.AdminSystemPromptDTO](t, rrPut1)
	if env1.Data.Version != 1 || env1.Data.ForceEffectiveVersion != 0 || env1.Data.IsDefault {
		t.Fatalf("unexpected v1 DTO: %+v", env1.Data)
	}
	if strings.Contains(env1.Data.Template, "\r") {
		t.Fatalf("expected CRLF normalized to LF")
	}
	if env1.Data.UpdatedBy != env.adminID || env1.Data.UpdatedByName != "ZaneOwner" || env1.Data.UpdatedAt == nil {
		t.Fatalf("expected actor metadata populated, got by=%q name=%q at=%v", env1.Data.UpdatedBy, env1.Data.UpdatedByName, env1.Data.UpdatedAt)
	}
	// Subsequent GET must keep saved custom template untouched while exposing unified English DefaultTemplate.
	rrGetCustom := env.doJSON(t, http.MethodGet, "/v1/admin/system-prompt", env.adminToken, nil)
	if rrGetCustom.Code != http.StatusOK {
		t.Fatalf("GET custom status=%d body=%s", rrGetCustom.Code, rrGetCustom.Body.String())
	}
	envCustom, _ := decodeAPIEnvelope[protocol.AdminSystemPromptDTO](t, rrGetCustom)
	if envCustom.Data.IsDefault || envCustom.Data.Template != env1.Data.Template {
		t.Fatalf("expected persisted custom template preserved without overwrite, got %+v", envCustom.Data)
	}
	if envCustom.Data.DefaultTemplate != prompttmpl.DefaultSystemPromptTemplate {
		t.Fatalf("expected DefaultTemplate to remain unified English PRD Appendix A baseline")
	}

	// Verify both replicas immediately invalidate and observe v1 (despite 30s TTL).
	deadline := time.Now().Add(time.Second)
	for {
		cA, _ := replicaA.Get(ctx)
		cB, _ := replicaB.Get(ctx)
		if cA.Version == 1 && cB.Version == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("multi-replica invalidation failed after PUT: A=v%d B=v%d", cA.Version, cB.Version)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 3. ExpectedVersion conflict returns 409 ERR_CONFLICT with current_version details.
	staleV0 := int64(0)
	rrConflict := env.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", env.adminToken, protocol.UpdateAdminSystemPromptRequest{
		Template:        customV1,
		ExpectedVersion: &staleV0,
	})
	if rrConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict, got %d body=%s", rrConflict.Code, rrConflict.Body.String())
	}
	conflictEnv, _ := decodeAPIEnvelope[any](t, rrConflict)
	if conflictEnv.Error == nil || conflictEnv.Error.Code != protocol.ErrConflict {
		t.Fatalf("expected ERR_CONFLICT error code, got %+v", conflictEnv.Error)
	}
	conflictDetails, ok := conflictEnv.Error.Details.(map[string]any)
	if !ok || conflictDetails["current_version"] != float64(1) {
		t.Fatalf("expected 409 details.current_version=1, got %#v", conflictEnv.Error.Details)
	}

	// 4. POST /reset restores PRD Appendix A default, bumps Version to 2, ApplyImmediately=true sets ForceEffectiveVersion=2.
	rrReset := env.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/reset", env.adminToken, protocol.ResetAdminSystemPromptRequest{
		ApplyImmediately: true,
	})
	if rrReset.Code != http.StatusOK {
		t.Fatalf("POST reset status=%d body=%s", rrReset.Code, rrReset.Body.String())
	}
	envReset, _ := decodeAPIEnvelope[protocol.AdminSystemPromptDTO](t, rrReset)
	if !envReset.Data.IsDefault || envReset.Data.Version != 2 || envReset.Data.ForceEffectiveVersion != 2 {
		t.Fatalf("unexpected reset DTO: %+v", envReset.Data)
	}
	if envReset.Data.Template != prompttmpl.DefaultSystemPromptTemplate {
		t.Fatalf("reset must restore PRD Appendix A default verbatim")
	}

	deadline = time.Now().Add(time.Second)
	for {
		cA, _ := replicaA.Get(ctx)
		cB, _ := replicaB.Get(ctx)
		if cA.Version == 2 && cB.Version == 2 && cB.ForceEffectiveVersion == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("multi-replica invalidation failed after reset: A=%+v B=%+v", cA, cB)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// POST /reset with empty body also succeeds cleanly (Version=3).
	rrResetEmpty := env.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/reset", env.adminToken, nil)
	if rrResetEmpty.Code != http.StatusOK {
		t.Fatalf("POST reset empty body status=%d body=%s", rrResetEmpty.Code, rrResetEmpty.Body.String())
	}
	envReset2, _ := decodeAPIEnvelope[protocol.AdminSystemPromptDTO](t, rrResetEmpty)
	if envReset2.Data.Version != 3 || !envReset2.Data.IsDefault {
		t.Fatalf("expected version 3 after second reset, got %+v", envReset2.Data)
	}
}

func TestUpdateRejectsAllFiveBlockerTypes(t *testing.T) {
	env := setupAdminSystemPromptTest(t)

	cases := []struct {
		name     string
		template string
		wantCode string
	}{
		{
			name:     "empty template",
			template: "   \n\t  ",
			wantCode: prompttmpl.CodeEmptyTemplate,
		},
		{
			name:     "exceeds 32000 runes",
			template: strings.Repeat("你", prompttmpl.MaxTemplateRunes+1),
			wantCode: prompttmpl.CodeTooLong,
		},
		{
			name:     "unknown dynamic placeholder",
			template: "Hello {{bot_name}} now={{current_time}}",
			wantCode: prompttmpl.CodeUnknownPlaceholder,
		},
		{
			name:     "fullwidth braces",
			template: "Hello ｛｛bot_name｝｝",
			wantCode: prompttmpl.CodeFullwidthBrace,
		},
		{
			name:     "unclosed brace",
			template: "Hello {{bot_name",
			wantCode: prompttmpl.CodeUnclosedBrace,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := env.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", env.adminToken, protocol.UpdateAdminSystemPromptRequest{
				Template: tc.template,
			})
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%s)", rr.Code, rr.Body.String())
			}
			errEnv, raw := decodeAPIEnvelope[any](t, rr)
			if errEnv.Error == nil || errEnv.Error.Code != protocol.ErrValidation {
				t.Fatalf("expected ERR_VALIDATION, got %+v", errEnv.Error)
			}
			if !strings.Contains(string(raw), tc.wantCode) {
				t.Fatalf("expected blocker code %q in error details, got: %s", tc.wantCode, string(raw))
			}
		})
	}

	// Ensure none of the invalid updates mutated the persisted config.
	cfg, err := env.store.GetAdminSystemPromptConfig(context.Background())
	if err != nil || cfg != nil {
		t.Fatalf("rejected updates must not persist anything, got cfg=%+v err=%v", cfg, err)
	}
}

func TestUpdateAllowsSoftWarningsAndReturnsWarningList(t *testing.T) {
	env := setupAdminSystemPromptTest(t)

	// Valid syntax, but missing all 4 key protocol markers:
	// send_message, <fairy_status>, <retrieved_context>, {{procedural_preferences}}.
	minimal := "You are {{bot_name}}. Today is {{date}}."
	rr := env.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", env.adminToken, protocol.UpdateAdminSystemPromptRequest{
		Template: minimal,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected soft warnings to allow save (200 OK), got %d body=%s", rr.Code, rr.Body.String())
	}
	resp, _ := decodeAPIEnvelope[protocol.AdminSystemPromptDTO](t, rr)
	if !resp.Data.Validation.Valid || len(resp.Data.Validation.Blockers) != 0 {
		t.Fatalf("expected Valid=true with 0 blockers, got %+v", resp.Data.Validation)
	}
	if len(resp.Data.Validation.Warnings) != 4 {
		t.Fatalf("expected 4 soft warnings, got %d: %+v", len(resp.Data.Validation.Warnings), resp.Data.Validation.Warnings)
	}
	wantWarnings := map[string]bool{
		prompttmpl.CodeMissingSendMessage:           false,
		prompttmpl.CodeMissingFairyStatus:           false,
		prompttmpl.CodeMissingRetrievedContext:      false,
		prompttmpl.CodeMissingProceduralPlaceholder: false,
	}
	for _, w := range resp.Data.Validation.Warnings {
		wantWarnings[w.Code] = true
	}
	for code, seen := range wantWarnings {
		if !seen {
			t.Fatalf("missing expected soft warning %q", code)
		}
	}
}

func TestPreviewSystemPrompt_EmptyProceduralAndBlockers(t *testing.T) {
	env := setupAdminSystemPromptTest(t)

	// 1. EmptyProcedural=false renders sample preferences.
	rrWithProc := env.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/preview", env.adminToken, protocol.PreviewAdminSystemPromptRequest{
		Template:        prompttmpl.DefaultSystemPromptTemplate,
		BotName:         "Nova",
		Timezone:        "Asia/Shanghai",
		EmptyProcedural: false,
	})
	if rrWithProc.Code != http.StatusOK {
		t.Fatalf("preview with proc status=%d body=%s", rrWithProc.Code, rrWithProc.Body.String())
	}
	p1, _ := decodeAPIEnvelope[protocol.PreviewAdminSystemPromptResponse](t, rrWithProc)
	if !p1.Data.Validation.Valid || p1.Data.RuneCount <= 0 || p1.Data.EstTokens <= 0 {
		t.Fatalf("unexpected preview response: %+v", p1.Data)
	}
	if !strings.Contains(p1.Data.Rendered, "You are Nova,") || !strings.Contains(p1.Data.Rendered, "## Interaction & Workflow Preferences") {
		t.Fatalf("expected bot name and preferences heading in preview:\n%s", p1.Data.Rendered)
	}

	// 2. EmptyProcedural=true folds the empty heading and excess blank lines.
	rrEmptyProc := env.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/preview", env.adminToken, protocol.PreviewAdminSystemPromptRequest{
		Template:        prompttmpl.DefaultSystemPromptTemplate,
		BotName:         "Nova",
		Timezone:        "Asia/Shanghai",
		EmptyProcedural: true,
	})
	if rrEmptyProc.Code != http.StatusOK {
		t.Fatalf("preview empty proc status=%d body=%s", rrEmptyProc.Code, rrEmptyProc.Body.String())
	}
	p2, _ := decodeAPIEnvelope[protocol.PreviewAdminSystemPromptResponse](t, rrEmptyProc)
	if strings.Contains(p2.Data.Rendered, "## Interaction & Workflow Preferences") {
		t.Fatalf("expected empty procedural heading folded in preview:\n%s", p2.Data.Rendered)
	}
	if p2.Data.SampleVars.ProceduralPreferences != "" {
		t.Fatalf("expected empty ProceduralPreferences sample var")
	}

	// 3. Blocker syntax error returns 200 with Blockers and empty Rendered (never 500).
	rrBad := env.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/preview", env.adminToken, protocol.PreviewAdminSystemPromptRequest{
		Template: "Bad {{current_time}}",
	})
	if rrBad.Code != http.StatusOK {
		t.Fatalf("preview with syntax blocker should return 200 (not 500), got %d body=%s", rrBad.Code, rrBad.Body.String())
	}
	pBad, _ := decodeAPIEnvelope[protocol.PreviewAdminSystemPromptResponse](t, rrBad)
	if pBad.Data.Validation.Valid || len(pBad.Data.Validation.Blockers) == 0 || pBad.Data.Rendered != "" {
		t.Fatalf("expected invalid preview with blockers and empty rendered text, got %+v", pBad.Data)
	}
}

func TestSystemPromptAuditLogContainsNoPlaintext(t *testing.T) {
	env := setupAdminSystemPromptTest(t)

	var logBuf bytes.Buffer
	origLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(origLogger) })

	secretBody := "SUPER_SECRET_ADMIN_PROMPT_BODY_PM083_SENTINEL_777"
	tmpl := "You are {{bot_name}}. " + secretBody + " send_message <fairy_status> <retrieved_context> {{procedural_preferences}}"

	// Update -> Preview -> Reset
	rrPut := env.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", env.adminToken, protocol.UpdateAdminSystemPromptRequest{
		Template:         tmpl,
		ApplyImmediately: true,
	})
	if rrPut.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", rrPut.Code, rrPut.Body.String())
	}
	rrPrev := env.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/preview", env.adminToken, protocol.PreviewAdminSystemPromptRequest{
		Template: tmpl,
	})
	if rrPrev.Code != http.StatusOK {
		t.Fatalf("PREVIEW status=%d body=%s", rrPrev.Code, rrPrev.Body.String())
	}
	rrReset := env.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/reset", env.adminToken, protocol.ResetAdminSystemPromptRequest{
		ApplyImmediately: false,
	})
	if rrReset.Code != http.StatusOK {
		t.Fatalf("RESET status=%d body=%s", rrReset.Code, rrReset.Body.String())
	}

	logged := logBuf.String()
	if strings.Contains(logged, secretBody) {
		t.Fatalf("PM-083 violation: admin audit logs leaked custom template plaintext!\n%s", logged)
	}
	if strings.Contains(logged, "You are {{bot_name}}") || strings.Contains(logged, "## 2. Output (`send_message`)") {
		t.Fatalf("PM-083 violation: admin audit logs leaked default template plaintext!\n%s", logged)
	}
	for _, wantField := range []string{
		`"actor_user_id"`,
		`"version"`,
		`"force_effective_version"`,
		`"is_default"`,
		`"apply_immediately"`,
		`"rune_count"`,
		`"sha256_prefix"`,
		`"warning_count"`,
	} {
		if !strings.Contains(logged, wantField) {
			t.Fatalf("expected audit metadata field %s in logs:\n%s", wantField, logged)
		}
	}
}

func TestUpdateConflictAtInitialVersionZeroReturnsCurrentVersionDetails(t *testing.T) {
	env := setupAdminSystemPromptTest(t)

	wrongVer := int64(5)
	rr := env.doJSON(t, http.MethodPut, "/v1/admin/system-prompt", env.adminToken, protocol.UpdateAdminSystemPromptRequest{
		Template:        "You are {{bot_name}}. send_message <fairy_status> <retrieved_context> {{procedural_preferences}}",
		ExpectedVersion: &wrongVer,
	})
	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict at initial version 0, got %d body=%s", rr.Code, rr.Body.String())
	}
	conflictEnv, _ := decodeAPIEnvelope[any](t, rr)
	if conflictEnv.Error == nil || conflictEnv.Error.Code != protocol.ErrConflict {
		t.Fatalf("expected ERR_CONFLICT, got %+v", conflictEnv.Error)
	}
	details, ok := conflictEnv.Error.Details.(map[string]any)
	if !ok {
		t.Fatalf("expected 409 details map even when current_version=0, got %#v", conflictEnv.Error.Details)
	}
	if details["current_version"] != float64(0) {
		t.Fatalf("expected details.current_version=0, got %#v", details["current_version"])
	}
}

func TestAdminSystemPromptUpgrade_LegacyPersistedIsDefaultFalseUntilReset(t *testing.T) {
	env := setupAdminSystemPromptTest(t)
	ctx := context.Background()

	// Simulate an existing deployment that previously clicked "恢复默认" on the older Chinese default template,
	// persisting IsDefault=true alongside the legacy template text.
	legacyTmpl := "你是 {{bot_name}}，旧版默认系统提示词。send_message <fairy_status> <retrieved_context> {{procedural_preferences}}"
	if _, err := env.store.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template:         legacyTmpl,
		IsDefault:        true,
		ApplyImmediately: false,
		UpdatedBy:        env.adminID,
		UpdatedByName:    "ZaneOwner",
		SHA256Prefix:     prompttmpl.ValidateTemplate(legacyTmpl).SHA256Prefix,
		Now:              time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed legacy default config: %v", err)
	}

	// 1. GET after upgrading to the new English default MUST NOT overwrite DB template,
	//    and MUST compute IsDefault=false so the admin UI enables "恢复默认".
	rrGet := env.doJSON(t, http.MethodGet, "/v1/admin/system-prompt", env.adminToken, nil)
	if rrGet.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", rrGet.Code, rrGet.Body.String())
	}
	envGet, _ := decodeAPIEnvelope[protocol.AdminSystemPromptDTO](t, rrGet)
	if envGet.Data.Template != legacyTmpl {
		t.Fatalf("upgrade GET must preserve persisted legacy template verbatim, got %q", envGet.Data.Template)
	}
	if envGet.Data.DefaultTemplate != prompttmpl.DefaultSystemPromptTemplate {
		t.Fatalf("expected DefaultTemplate to reflect new English default")
	}
	if envGet.Data.IsDefault {
		t.Fatalf("P1-1 regression: persisted legacy template with IsDefault=true must report IsDefault=false after default upgrade")
	}
	if envGet.Data.Version != 1 {
		t.Fatalf("expected version 1 preserved, got %d", envGet.Data.Version)
	}
	storedAfterGet, err := env.store.GetAdminSystemPromptConfig(ctx)
	if err != nil || storedAfterGet == nil || storedAfterGet.Template != legacyTmpl {
		t.Fatalf("GET must never mutate persisted DB template, got %+v err=%v", storedAfterGet, err)
	}

	// 2. Calling ResetSystemPrompt explicitly upgrades to the new English default and flips IsDefault=true.
	rrReset := env.doJSON(t, http.MethodPost, "/v1/admin/system-prompt/reset", env.adminToken, protocol.ResetAdminSystemPromptRequest{
		ApplyImmediately: true,
	})
	if rrReset.Code != http.StatusOK {
		t.Fatalf("POST reset status=%d body=%s", rrReset.Code, rrReset.Body.String())
	}
	envReset, _ := decodeAPIEnvelope[protocol.AdminSystemPromptDTO](t, rrReset)
	if envReset.Data.Template != prompttmpl.DefaultSystemPromptTemplate {
		t.Fatalf("reset must switch template to new English default")
	}
	if !envReset.Data.IsDefault || envReset.Data.Version != 2 || envReset.Data.ForceEffectiveVersion != 2 {
		t.Fatalf("unexpected reset DTO: %+v", envReset.Data)
	}
}
