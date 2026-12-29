package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
)

func TestIsValidBuiltinToolName(t *testing.T) {
	valid := []string{
		"a",
		"send_message",
		"tool_search",
		"read_tool_overflow",
		"web_search",
		"memory_upsert",
		"search_conversations",
		"file_read2",
		strings.Repeat("a", 64),
	}
	for _, name := range valid {
		if !IsValidBuiltinToolName(name) {
			t.Errorf("expected valid snake_case tool name %q", name)
		}
	}

	invalid := []string{
		"",
		"sendMessage",
		"Send_Message",
		"send-message",
		"send.message",
		"send:message",
		"send message",
		"1tool",
		"_leading",
		"trailing_",
		"double__underscore",
		strings.Repeat("a", 65),
	}
	for _, name := range invalid {
		if IsValidBuiltinToolName(name) {
			t.Errorf("expected invalid tool name %q to be rejected", name)
		}
	}
}

func TestIsBuiltinToolSourceExemption(t *testing.T) {
	for _, src := range []ToolSource{
		ToolSourceBuiltinCloud,
		ToolSourceBuiltinServer,
		ToolSourceBuiltinClient,
	} {
		if !IsBuiltinToolSource(src) {
			t.Errorf("expected %q to be treated as builtin source", src)
		}
	}
	for _, src := range []ToolSource{
		ToolSourceRemoteMCP,
		ToolSourceConnectorOAuth,
	} {
		if IsBuiltinToolSource(src) {
			t.Errorf("expected external source %q to be exempt from builtin naming guard", src)
		}
	}
}

func TestValidateBuiltinSchemaPropertyKeys(t *testing.T) {
	good := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string"},
			"nested_items": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"item_id": map[string]any{"type": "string"},
					},
				},
			},
		},
	}
	if bad := ValidateBuiltinSchemaPropertyKeys(good); len(bad) != 0 {
		t.Fatalf("expected valid schema to pass, got violations: %v", bad)
	}

	badSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"camelCase": map[string]any{"type": "string"},
			"nested_obj": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"bad-key": map[string]any{"type": "string"},
				},
			},
		},
	}
	got := ValidateBuiltinSchemaPropertyKeys(badSchema)
	if len(got) != 2 {
		t.Fatalf("expected 2 schema key violations, got %v", got)
	}
}

func TestToolNamingGuard_AgentRegistryAndBuiltinTables(t *testing.T) {
	// 1. canonicalCoreOrder keys must all be strict snake_case.
	if len(canonicalCoreOrder) == 0 {
		t.Fatal("canonicalCoreOrder must not be empty")
	}
	for name := range canonicalCoreOrder {
		if !IsValidBuiltinToolName(name) {
			t.Errorf("canonicalCoreOrder contains invalid non-snake_case tool name %q", name)
		}
	}

	// 2. builtInCompanions keys and companion targets must all be strict snake_case.
	for name, companions := range builtInCompanions {
		if !IsValidBuiltinToolName(name) {
			t.Errorf("builtInCompanions key %q violates snake_case", name)
		}
		for _, comp := range companions {
			if !IsValidBuiltinToolName(comp) {
				t.Errorf("builtInCompanions[%q] contains invalid companion %q", name, comp)
			}
		}
	}

	// 3. BuiltinAttachmentToolIDs(), ToolNameSendMessage, and ToolNameSearchConversations must be strict snake_case.
	if !IsValidBuiltinToolName(ToolNameSendMessage) {
		t.Errorf("ToolNameSendMessage=%q violates snake_case", ToolNameSendMessage)
	}
	if !IsValidBuiltinToolName(ToolNameSearchConversations) {
		t.Errorf("ToolNameSearchConversations=%q violates snake_case", ToolNameSearchConversations)
	}
	for _, id := range BuiltinAttachmentToolIDs() {
		if !IsValidBuiltinToolName(id) {
			t.Errorf("BuiltinAttachmentToolIDs contains invalid name %q", id)
		}
	}

	// 4. Built-in agent providers (ToolSearchProvider, OverflowToolProvider, SendMessageProvider, ConversationSearchProvider)
	// must expose ID == Definition.Name, valid snake_case names, and valid recursive InputSchema keys.
	st := store.NewMemoryStore()
	overflowMgr := NewOverflowManager(st)
	providers := []ToolCatalogProvider{
		NewToolSearchProvider(st, nil, nil, nil),
		NewOverflowToolProvider(overflowMgr),
		NewSendMessageProvider(),
		NewConversationSearchProvider(st, nil),
	}
	execCtx := ExecutionContext{
		UserID: "u-guard",
		BotID:  "bot-guard",
		Model: store.Model{
			SupportsTools: true,
		},
		AllowClientTools: true,
	}
	ctx := context.Background()
	for _, p := range providers {
		descs := p.Descriptors(ctx, execCtx)
		if len(descs) == 0 {
			t.Fatalf("provider %T returned 0 descriptors", p)
		}
		for _, d := range descs {
			if d.ID != d.Definition.Name {
				t.Errorf("provider %T descriptor ID=%q != Definition.Name=%q", p, d.ID, d.Definition.Name)
			}
			if !IsValidBuiltinToolName(d.ID) {
				t.Errorf("provider %T descriptor ID=%q violates snake_case", p, d.ID)
			}
			if !IsValidBuiltinToolName(d.Definition.Name) {
				t.Errorf("provider %T Definition.Name=%q violates snake_case", p, d.Definition.Name)
			}
			if badKeys := ValidateBuiltinSchemaPropertyKeys(d.Definition.InputSchema); len(badKeys) > 0 {
				t.Errorf("tool %q has non-snake_case InputSchema property keys: %v", d.ID, badKeys)
			}
		}
	}
}
