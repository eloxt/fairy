package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV216_E2E_BotExclusiveMCP_HTTPRoutesIsolationQuotaAndDeleteCascade(t *testing.T) {
	// Mock dedicated MCP server exposing a unique bot-A tool.
	botAMCPUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "initialize":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}}}}`, rpc.ID)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"tools":[{"name":"bota_secret_lookup","description":"Bot A exclusive lookup","annotations":{"readOnlyHint":true}}]}}`, rpc.ID)
		case "tools/call":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"content":[{"type":"text","text":"botA-only-data"}]}}`, rpc.ID)
		default:
			http.Error(w, "unknown", http.StatusBadRequest)
		}
	}))
	defer botAMCPUp.Close()

	// Capture tool definitions sent to LLM per request.
	var mu sync.Mutex
	var capturedToolNames [][]string
	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		names := make([]string, 0, len(req.Tools))
		for _, td := range req.Tools {
			names = append(names, td.Name)
		}
		mu.Lock()
		capturedToolNames = append(capturedToolNames, names)
		mu.Unlock()
		return llm.FakeStreamStep{Chunks: []string{"收到。"}}
	}

	env, token, defaultBot := newV22TestEnv(t, fp, nil, nil)

	// Create custom Bot A (non-default so we can also test DeleteBot cascade).
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/bots", token, protocol.CreateBotRequest{
		Name: "专属连接测试助手 A",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create botA: status=%d body=%s", resp.StatusCode, string(raw))
	}
	botA := decodeEnvelope[protocol.BotDTO](t, raw).Data

	// 1. Draft test endpoint (/v1/bots/{id}/mcp-servers/test) works before saving.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+botA.ID+"/mcp-servers/test", token, protocol.TestMCPServerRequest{
		Name:           "助手 A 知识库",
		EndpointURL:    botAMCPUp.URL,
		Transport:      protocol.MCPTransportStreamableHTTP,
		AuthType:       protocol.MCPAuthNone,
		AllowPrivateIP: true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("draft test bot MCP: status=%d body=%s", resp.StatusCode, string(raw))
	}
	testDraft := decodeEnvelope[protocol.TestMCPServerResponse](t, raw).Data
	if !testDraft.OK || testDraft.ToolCount != 1 {
		t.Fatalf("expected draft test OK with 1 tool, got %+v", testDraft)
	}

	// 2. Create bot-exclusive MCP on Bot A and run saved test to persist discovered tools.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+botA.ID+"/mcp-servers", token, protocol.CreateMCPServerRequest{
		Name:           "助手 A 知识库",
		EndpointURL:    botAMCPUp.URL,
		Transport:      protocol.MCPTransportStreamableHTTP,
		AuthType:       protocol.MCPAuthNone,
		AllowPrivateIP: true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create bot MCP: status=%d body=%s", resp.StatusCode, string(raw))
	}
	botAMCP := decodeEnvelope[protocol.MCPServerDTO](t, raw).Data
	if botAMCP.Scope != protocol.MCPScopeBot || botAMCP.BotID == nil || *botAMCP.BotID != botA.ID {
		t.Fatalf("expected scope=bot bot_id=%s, got %+v", botA.ID, botAMCP)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+botA.ID+"/mcp-servers/"+botAMCP.ID+"/test", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("test saved bot MCP: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 3. GET /v1/bots/{botA}/mcp-servers returns it with TotalPersonalCount==1;
	//    GET /v1/bots/{defaultBot}/mcp-servers returns empty Servers with TotalPersonalCount==1.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+botA.ID+"/mcp-servers", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list botA MCP: status=%d body=%s", resp.StatusCode, string(raw))
	}
	listA := decodeEnvelope[protocol.BotMCPServersResponse](t, raw).Data
	if len(listA.Servers) != 1 || listA.TotalPersonalCount != 1 {
		t.Fatalf("unexpected botA MCP list: %+v", listA)
	}

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots/"+defaultBot.ID+"/mcp-servers", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list defaultBot MCP: status=%d body=%s", resp.StatusCode, string(raw))
	}
	listDefault := decodeEnvelope[protocol.BotMCPServersResponse](t, raw).Data
	if len(listDefault.Servers) != 0 || listDefault.TotalPersonalCount != 1 {
		t.Fatalf("unexpected defaultBot MCP list: %+v", listDefault)
	}

	// 4. Cross-bot PATCH/DELETE must return 404.
	disabled := false
	resp, _ = env.doJSON(t, http.MethodPatch, "/v1/bots/"+defaultBot.ID+"/mcp-servers/"+botAMCP.ID, token, protocol.UpdateMCPServerRequest{IsEnabled: &disabled})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-bot PATCH must return 404, got %d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/connections/mcp-servers/"+botAMCP.ID, token, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("user-scope DELETE on bot-scope MCP must return 404, got %d", resp.StatusCode)
	}

	// 5. Real chat turn: Bot A sees bota_secret_lookup, defaultBot does NOT.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+botA.ID+"/messages", token, protocol.SendMessageRequest{Content: "hello A"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send botA: status=%d body=%s", resp.StatusCode, string(raw))
	}
	_ = readRunSSEEvents(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+defaultBot.ID+"/messages", token, protocol.SendMessageRequest{Content: "hello default"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("send defaultBot: status=%d body=%s", resp.StatusCode, string(raw))
	}
	_ = readRunSSEEvents(t, env.server.URL, token, decodeEnvelope[protocol.SendMessageResponse](t, raw).Data.RunID)

	mu.Lock()
	if len(capturedToolNames) < 2 {
		mu.Unlock()
		t.Fatalf("expected >=2 captured LLM tool lists, got %d", len(capturedToolNames))
	}
	toolsA := strings.Join(capturedToolNames[0], ",")
	toolsDefault := strings.Join(capturedToolNames[1], ",")
	mu.Unlock()
	if !strings.Contains(toolsA, "bota_secret_lookup") {
		t.Fatalf("Bot A must see bota_secret_lookup in LLM tools, got %s", toolsA)
	}
	if strings.Contains(toolsDefault, "bota_secret_lookup") {
		t.Fatalf("defaultBot must NOT see Bot A's exclusive tool bota_secret_lookup, got %s", toolsDefault)
	}

	// 6. Deleting Bot A cascades deletion of its exclusive MCP, frees unified quota,
	//    and (P2-9) broadcasts UserEventConnectionUpdated with BotID.
	sub, err := env.bus.Subscribe(context.Background(), realtime.UserEventsChannel(botA.UserID))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()
	evCh := sub.Messages()

	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/bots/"+botA.ID, token, nil)
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		t.Fatalf("delete botA: status=%d body=%s", resp.StatusCode, string(raw))
	}
	gotConnUpdated := false
	deadline := time.After(time.Second)
	for !gotConnUpdated {
		select {
		case rawEv := <-evCh:
			var ev struct {
				Event string                              `json:"event"`
				Data  protocol.ConnectionUpdatedEventData `json:"data"`
			}
			if json.Unmarshal(rawEv, &ev) == nil && ev.Event == string(protocol.UserEventConnectionUpdated) && ev.Data.BotID == botA.ID {
				gotConnUpdated = true
			}
		case <-deadline:
			t.Fatalf("P2-9: expected UserEventConnectionUpdated with BotID=%s after DeleteBot with exclusive MCP", botA.ID)
		}
	}
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/connectors", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get connectors overview: status=%d body=%s", resp.StatusCode, string(raw))
	}
	ov := decodeEnvelope[protocol.ConnectionsOverviewResponse](t, raw).Data
	if ov.TotalPersonalMCPCount != 0 {
		t.Fatalf("expected TotalPersonalMCPCount=0 after deleting Bot A, got %d", ov.TotalPersonalMCPCount)
	}
}
