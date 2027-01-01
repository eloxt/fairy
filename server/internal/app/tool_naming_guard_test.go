package app_test

import (
	"context"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// TestToolNamingGuard_AllProductionBuiltinProviders enforces Guard 2 from tool-naming-audit.md:
// every Fairy built-in tool across all production ToolProviders registered in app.New must use
// strict lowercase snake_case for both its tool ID/Name and every recursive InputSchema property key,
// remain globally collision-free, and stay within canonicalCoreOrder / MaxAlwaysLoadedCore bounds.
func TestToolNamingGuard_AllProductionBuiltinProviders(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Activate web_search so web_search + web_fetch are both included in the production catalog.
	if _, err := env.app.AdminSvc.UpdateWebSearchConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderExa,
		APIKey:         "exa-guard-test-key",
		TimeoutSeconds: 8,
	}); err != nil {
		t.Fatalf("UpdateWebSearchConfig: %v", err)
	}

	reg := env.app.ChatSvc.ToolRegistry()
	if reg == nil {
		t.Fatal("ChatSvc.ToolRegistry() returned nil")
	}

	execCtx := agent.ExecutionContext{
		UserID: "u-guard",
		BotID:  "bot-guard",
		Model: store.Model{
			ID:            "m-guard",
			SupportsTools: true,
		},
		AllowClientTools: true,
		ClientOnline:     true,
		ClientPlatform:   "darwin",
		IsScheduled:      false,
		Unattended:       false,
	}

	cat := reg.BuildCatalog(ctx, execCtx)
	if cat == nil {
		t.Fatal("BuildCatalog returned nil")
	}

	seenBuiltinIDs := make(map[string]struct{})
	alwaysLoadedBuiltinCount := 0
	deferredSet := make(map[string]struct{}, len(cat.DeferredIDs))
	for _, id := range cat.DeferredIDs {
		deferredSet[id] = struct{}{}
	}

	for _, d := range cat.All {
		if !agent.IsBuiltinToolSource(d.Source) {
			continue
		}

		if d.ID != d.Definition.Name {
			t.Errorf("builtin tool descriptor mismatch: ID=%q != Definition.Name=%q (provider=%q)", d.ID, d.Definition.Name, d.ProviderName)
		}
		if !agent.IsValidBuiltinToolName(d.ID) {
			t.Errorf("builtin tool ID=%q violates strict snake_case (source=%q provider=%q)", d.ID, d.Source, d.ProviderName)
		}
		if !agent.IsValidBuiltinToolName(d.Definition.Name) {
			t.Errorf("builtin tool Definition.Name=%q violates strict snake_case (source=%q provider=%q)", d.Definition.Name, d.Source, d.ProviderName)
		}

		if _, dup := seenBuiltinIDs[d.ID]; dup {
			t.Errorf("duplicate builtin tool ID=%q in production catalog", d.ID)
		}
		seenBuiltinIDs[d.ID] = struct{}{}

		if orig, ok := cat.OriginalIDMap[d.ID]; ok && orig != d.ID {
			t.Errorf("builtin tool ID=%q suffered hash collision disambiguation from %q", d.ID, orig)
		}

		if badKeys := agent.ValidateBuiltinSchemaPropertyKeys(d.Definition.InputSchema); len(badKeys) > 0 {
			t.Errorf("builtin tool %q has non-snake_case InputSchema property keys: %v", d.ID, badKeys)
		}

		if d.AlwaysLoaded {
			alwaysLoadedBuiltinCount++
			if !agent.IsCanonicalCoreTool(d.ID) {
				t.Errorf("always-loaded builtin tool %q is missing from canonicalCoreOrder", d.ID)
			}
			if _, spilled := deferredSet[d.ID]; spilled {
				t.Errorf("always-loaded builtin tool %q silently spilled into DeferredIDs (check MaxAlwaysLoadedCore=%d)", d.ID, agent.MaxAlwaysLoadedCore)
			}
		}
	}

	if alwaysLoadedBuiltinCount > agent.MaxAlwaysLoadedCore {
		t.Errorf("always-loaded builtin tool count=%d exceeds MaxAlwaysLoadedCore=%d", alwaysLoadedBuiltinCount, agent.MaxAlwaysLoadedCore)
	}

	// Sanity check: production registry must expose at least 31 built-in tools (todo_write removed),
	// preventing silent partial-catalog false positives.
	if len(seenBuiltinIDs) < 31 {
		names := make([]string, 0, len(seenBuiltinIDs))
		for id := range seenBuiltinIDs {
			names = append(names, id)
		}
		t.Fatalf("expected at least 31 production built-in tools in catalog, got %d (%s)", len(seenBuiltinIDs), strings.Join(names, ", "))
	}
	if _, forbidden := seenBuiltinIDs["todo_write"]; forbidden {
		t.Fatalf("todo_write has been removed and must NOT appear in production built-in catalog")
	}
	if _, ok := seenBuiltinIDs[agent.ToolNameSendMessage]; !ok {
		t.Fatalf("expected %q to be present in production built-in catalog", agent.ToolNameSendMessage)
	}
	if _, ok := seenBuiltinIDs[agent.ToolNameSearchConversations]; !ok {
		t.Fatalf("expected %q to be present in production built-in catalog", agent.ToolNameSearchConversations)
	}
}
