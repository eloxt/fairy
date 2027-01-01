package app_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

func containsCJKApp(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func scanSchemaForCJK(t *testing.T, toolID, path string, node any) {
	t.Helper()
	switch v := node.(type) {
	case string:
		if containsCJKApp(v) {
			t.Errorf("builtin tool %q schema %s contains CJK: %q", toolID, path, v)
		}
	case map[string]any:
		for k, val := range v {
			scanSchemaForCJK(t, toolID, path+"."+k, val)
		}
	case []any:
		for i, item := range v {
			scanSchemaForCJK(t, toolID, fmt.Sprintf("%s[%d]", path, i), item)
		}
	case []string:
		for i, item := range v {
			if containsCJKApp(item) {
				t.Errorf("builtin tool %q schema %s[%d] contains CJK: %q", toolID, path, i, item)
			}
		}
	}
}

// AC-03, AC-04, AC-10: Exhaustive automated scan across all >= 32 production built-in tools:
// - 0 CJK in Description, all InputSchema string fields (including dynamic aliasHint), DomainGroup, DisplayLabel
// - tool_search references <available_capabilities> (not [可用能力概览])
// - send_message.final description is self-explanatory
// - RenderCapabilityOverview emits [Available Capabilities] with 0 CJK
// - DefaultSystemPromptTemplate matches byte-exact fingerprint (7243 runes, SHA256 prefix e10ca7c0a56f897f)
func TestV221_AC03_AC04_AC10_AllBuiltinToolSchemasAndCapabilityOverviewPureEnglish(t *testing.T) {
	val := prompttmpl.ValidateTemplate(prompttmpl.DefaultSystemPromptTemplate)
	if !val.Valid || len(val.Blockers) != 0 || len(val.Warnings) != 0 {
		t.Fatalf("DefaultSystemPromptTemplate validation failed: %+v", val)
	}
	if val.RuneCount != 7243 || val.SHA256Prefix != "e10ca7c0a56f897f" {
		t.Fatalf("DefaultSystemPromptTemplate fingerprint mismatch: runes=%d sha=%s", val.RuneCount, val.SHA256Prefix)
	}

	env := newTestEnv(t)
	ctx := context.Background()

	if _, err := env.app.AdminSvc.UpdateWebSearchConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderExa,
		APIKey:         "exa-v221-english-guard",
		TimeoutSeconds: 8,
	}); err != nil {
		t.Fatalf("UpdateWebSearchConfig: %v", err)
	}

	reg := env.app.ChatSvc.ToolRegistry()
	if reg == nil {
		t.Fatal("ChatSvc.ToolRegistry() returned nil")
	}

	execCtx := agent.ExecutionContext{
		UserID: "u-v221-guard",
		BotID:  "bot-v221-guard",
		Model: store.Model{
			ID:             "m-v221-guard",
			SupportsTools:  true,
			SupportsVision: true,
		},
		AllowClientTools: true,
		ClientOnline:     true,
		ClientPlatform:   "darwin",
		ClientCapabilities: &protocol.ClientCapabilitiesDTO{
			Platform:             "macos",
			PermissionMode:       protocol.ClientPermissionTiered,
			ScreenCapture:        true,
			ClipboardRead:        true,
			ClipboardWrite:       true,
			OpenResource:         true,
			UIRich:               true,
			FileRead:             true,
			FileWrite:            true,
			ShellExec:            true,
			AuthorizedDirCount:   2,
			AuthorizedDirAliases: []string{"Workspace", "Documents"},
		},
	}

	zhCtx := httpx.WithLocale(ctx, protocol.LocaleZhCN)
	enCtx := httpx.WithLocale(ctx, protocol.LocaleEn)
	cat := reg.BuildCatalog(zhCtx, execCtx)
	if cat == nil {
		t.Fatal("BuildCatalog(zhCtx) returned nil")
	}
	catEn := reg.BuildCatalog(enCtx, execCtx)
	if catEn == nil {
		t.Fatal("BuildCatalog(enCtx) returned nil")
	}

	builtinCount := 0
	var toolSearchDesc string
	var sendMsgFinalDesc string

	for _, d := range cat.All {
		if !agent.IsBuiltinToolSource(d.Source) {
			continue
		}
		builtinCount++

		if containsCJKApp(d.Definition.Description) {
			t.Errorf("builtin tool %q Description contains CJK: %q", d.ID, d.Definition.Description)
		}
		if containsCJKApp(d.DomainGroup) {
			t.Errorf("builtin tool %q DomainGroup contains CJK: %q", d.ID, d.DomainGroup)
		}
		if containsCJKApp(d.DisplayLabel) {
			t.Errorf("builtin tool %q DisplayLabel contains CJK: %q", d.ID, d.DisplayLabel)
		}
		scanSchemaForCJK(t, d.ID, "input_schema", d.Definition.InputSchema)

		if d.ID == "tool_search" {
			toolSearchDesc = d.Definition.Description
		}
		if d.ID == agent.ToolNameSendMessage {
			if props, ok := d.Definition.InputSchema["properties"].(map[string]any); ok {
				if finalProp, ok := props["final"].(map[string]any); ok {
					sendMsgFinalDesc, _ = finalProp["description"].(string)
				}
			}
		}
	}

	if builtinCount < 31 {
		t.Fatalf("expected at least 31 built-in tools scanned, got %d", builtinCount)
	}
	if !strings.Contains(toolSearchDesc, "<available_capabilities>") || strings.Contains(toolSearchDesc, "[可用能力概览]") {
		t.Fatalf("tool_search Description must reference <available_capabilities> and not legacy Chinese tag, got: %q", toolSearchDesc)
	}
	if sendMsgFinalDesc == "" || !strings.Contains(strings.ToLower(sendMsgFinalDesc), "true") || !strings.Contains(strings.ToLower(sendMsgFinalDesc), "false") {
		t.Fatalf("send_message.final description must clearly explain true/false semantics, got: %q", sendMsgFinalDesc)
	}

	overview := cat.RenderCapabilityOverview()
	if !strings.HasPrefix(overview, "[Available Capabilities]") {
		t.Fatalf("expected CapabilityOverview to start with [Available Capabilities], got:\n%s", overview)
	}
	if containsCJKApp(overview) {
		t.Fatalf("CapabilityOverview must contain 0 CJK characters even under zh-CN locale, got:\n%s", overview)
	}
	if overviewEn := catEn.RenderCapabilityOverview(); overview != overviewEn {
		t.Fatalf("CapabilityOverview must be locale-independent (zh-CN vs en mismatch):\nzh:\n%s\nen:\n%s", overview, overviewEn)
	}
	if cat.Hash() != catEn.Hash() {
		t.Fatalf("ToolCatalog.Hash() must be locale-independent (zh=%s en=%s)", cat.Hash(), catEn.Hash())
	}
}

// AC-13: Verify web_fetch focus extractor in app wiring includes the source/query language preservation guardrail.
func TestV221_AC13_WebFetchFocusExtractorLanguageGuardrail(t *testing.T) {
	longText := strings.Repeat("The 2026 release cuts latency by 40 percent and ships pure Go binaries without CGO. ", 250)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"results":[{"id":"https://docs.example.com/release-notes","url":"https://docs.example.com/release-notes","title":"Release Notes","text":%q}]}`, longText)))
	}))
	defer srv.Close()

	var mu sync.Mutex
	var capturedFocusSys string
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		mu.Lock()
		capturedFocusSys = req.SystemPrefix
		mu.Unlock()
		return llm.FakeStreamStep{
			Chunks: []string{"2026 版本延迟降低 40%，且采用纯 Go 零 CGO 编译。"},
			Usage:  llm.TokenUsage{InputTokens: 200, OutputTokens: 30},
		}
	}

	env, _, _ := newV24ATestEnv(t, fp, nil, newMockExaHTTPClient(srv), nil)
	ctx := context.Background()
	if _, err := env.app.AdminSvc.UpdateWebSearchConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderExa,
		APIKey:         "exa-ac13-focus-key",
		TimeoutSeconds: 10,
	}); err != nil {
		t.Fatalf("UpdateWebSearchConfig: %v", err)
	}
	mod, err := env.store.GetDefaultModel(ctx)
	if err != nil {
		t.Fatalf("GetDefaultModel: %v", err)
	}

	_, res, err := env.app.ChatSvc.ToolRegistry().Execute(ctx, agent.ExecutionContext{
		UserID: "u-wf-lang",
		BotID:  "b-wf-lang",
		Model:  *mod,
	}, llm.ToolCall{
		ID:        "tc-wf-lang",
		Name:      "web_fetch",
		Arguments: []byte(`{"url":"https://docs.example.com/release-notes","focus":"总结核心性能提升"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("web_fetch execute failed: err=%v res=%+v", err, res)
	}

	mu.Lock()
	gotSys := capturedFocusSys
	mu.Unlock()
	if !strings.Contains(gotSys, "Write the summary in the same language as the focus query") {
		t.Fatalf("web_fetch focus extractor missing language preservation guardrail, got:\n%s", gotSys)
	}
}
