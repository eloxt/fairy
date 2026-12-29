package agent

import (
	"context"
	"testing"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

func TestToolCatalogAlwaysLoadsSendMessageWithoutEvictingCore(t *testing.T) {
	if MaxAlwaysLoadedCore != 11 {
		t.Fatalf("expected MaxAlwaysLoadedCore=11, got %d", MaxAlwaysLoadedCore)
	}

	existingCore := &catalogStubProvider{
		name: "existing_core",
		descs: []ToolDescriptor{
			{ID: "approval_decide", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "approval_decide"}},
			{ID: "todo_write", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "todo_write"}},
			{ID: "ask_user_question", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "ask_user_question"}},
			{ID: "memory_forget", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "memory_forget"}},
			{ID: "memory_upsert", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "memory_upsert"}},
			{ID: "memory_search", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "memory_search"}},
			{ID: "web_search", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "web_search"}},
			{ID: "read_tool_overflow", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "read_tool_overflow"}},
			{ID: "tool_search", Source: ToolSourceBuiltinServer, AlwaysLoaded: true, Definition: llm.ToolDefinition{Name: "tool_search"}},
		},
	}
	deferredProv := &catalogStubProvider{
		name: "deferred",
		descs: []ToolDescriptor{
			{ID: "web_fetch", Source: ToolSourceBuiltinServer, AlwaysLoaded: false, Definition: llm.ToolDefinition{Name: "web_fetch"}},
		},
	}

	reg := NewToolRegistry(existingCore, NewSendMessageProvider(), NewConversationSearchProvider(store.NewMemoryStore(), nil), deferredProv)

	// 1. FC model: all 11 core tools loaded, send_message at slot 0, search_conversations at slot 10, zero eviction.
	cat := reg.BuildCatalog(context.Background(), ExecutionContext{
		UserID: "u1",
		BotID:  "b1",
		Model:  store.Model{SupportsTools: true},
	})
	wantCore := []string{
		ToolNameSendMessage,
		"tool_search",
		"read_tool_overflow",
		"web_search",
		"memory_search",
		"memory_upsert",
		"memory_forget",
		"ask_user_question",
		"todo_write",
		"approval_decide",
		ToolNameSearchConversations,
	}
	if len(cat.CoreIDs) != len(wantCore) {
		t.Fatalf("expected %d core tools, got %d: %v", len(wantCore), len(cat.CoreIDs), cat.CoreIDs)
	}
	for i, want := range wantCore {
		if cat.CoreIDs[i] != want {
			t.Fatalf("core slot %d: got %q, want %q (all=%v)", i, cat.CoreIDs[i], want, cat.CoreIDs)
		}
	}
	for _, deferred := range cat.DeferredIDs {
		for _, coreID := range wantCore {
			if deferred == coreID {
				t.Fatalf("core tool %q was unexpectedly evicted to DeferredIDs: %v", coreID, cat.DeferredIDs)
			}
		}
	}

	smDesc, ok := cat.ByID[ToolNameSendMessage]
	if !ok {
		t.Fatal("send_message descriptor missing from catalog.ByID")
	}
	if smDesc.RiskLevel != RiskL0Safe || smDesc.Category != ToolCategoryCore || smDesc.CapsuleMode != CapsuleModeHidden || !smDesc.AlwaysLoaded || !smDesc.SilentStatus || smDesc.RequiresApproval {
		t.Fatalf("unexpected send_message descriptor metadata: %+v", smDesc)
	}

	// 2. Non-FC model: SendMessageProvider MUST NOT expose send_message.
	catNonFC := reg.BuildCatalog(context.Background(), ExecutionContext{
		UserID: "u1",
		BotID:  "b1",
		Model:  store.Model{SupportsTools: false},
	})
	if _, exists := catNonFC.ByID[ToolNameSendMessage]; exists {
		t.Fatalf("non-FC model must never receive send_message in catalog")
	}
}
