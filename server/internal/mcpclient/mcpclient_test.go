package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func boolPtr(v bool) *bool { return &v }

func TestClassifyMCPToolWrite_ConservativePolicy(t *testing.T) {
	userSrv := store.MCPServer{Scope: protocol.MCPScopeUser, ForceReadOnly: false}
	globalSrv := store.MCPServer{Scope: protocol.MCPScopeGlobal, ForceReadOnly: false}
	globalReadOnlySrv := store.MCPServer{Scope: protocol.MCPScopeGlobal, ForceReadOnly: true}

	// No annotations => conservative WRITE!
	req, dest := ClassifyMCPToolWrite(userSrv, protocol.MCPToolMeta{Name: "mystery_tool"})
	if !req || dest {
		t.Fatalf("expected unannotated tool to require approval (non-destructive), got req=%v dest=%v", req, dest)
	}

	// Explicit readOnlyHint=true => read-only (silent)
	req, dest = ClassifyMCPToolWrite(userSrv, protocol.MCPToolMeta{
		Name:        "weather_get",
		Annotations: &protocol.MCPToolAnnotations{ReadOnlyHint: boolPtr(true)},
	})
	if req || dest {
		t.Fatalf("expected readOnlyHint=true tool to be silent, got req=%v dest=%v", req, dest)
	}

	// Explicit destructiveHint=true => requires approval + destructive
	req, dest = ClassifyMCPToolWrite(globalSrv, protocol.MCPToolMeta{
		Name:        "delete_record",
		Annotations: &protocol.MCPToolAnnotations{DestructiveHint: boolPtr(true)},
	})
	if !req || !dest {
		t.Fatalf("expected destructive tool to require destructive approval, got req=%v dest=%v", req, dest)
	}

	// Global force_read_only overrides unannotated tools,
	// but explicit destructiveHint=true MUST ALWAYS still require confirmation (P2-5).
	req, dest = ClassifyMCPToolWrite(globalReadOnlySrv, protocol.MCPToolMeta{
		Name: "search_web",
	})
	if req || dest {
		t.Fatalf("expected global force_read_only to mark unannotated tool silent, got req=%v dest=%v", req, dest)
	}
	req, dest = ClassifyMCPToolWrite(globalReadOnlySrv, protocol.MCPToolMeta{
		Name:        "purge_index",
		Annotations: &protocol.MCPToolAnnotations{DestructiveHint: boolPtr(true)},
	})
	if !req || !dest {
		t.Fatalf("expected explicit destructiveHint=true to ALWAYS require confirmation even with force_read_only=true, got req=%v dest=%v", req, dest)
	}
}

func TestStreamableHTTP_DiscoverAndCallTool_WithEventStreamResponse(t *testing.T) {
	var gotAuth string
	var gotSession string
	var gotProtoVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var rpc struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		switch rpc.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-123")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result":  map[string]any{"protocolVersion": "2025-06-18"},
			})
		case "notifications/initialized":
			gotSession = r.Header.Get("Mcp-Session-Id")
			gotProtoVersion = r.Header.Get("MCP-Protocol-Version")
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			// Standard Streamable HTTP POST response returning text/event-stream with a leading notification frame.
			w.Header().Set("Content-Type", "text/event-stream")
			notifJSON, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"method":  "notifications/progress",
				"params":  map[string]any{"progress": 50},
			})
			respJSON, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "zeta_write", "description": "writes data"},
						{"name": "alpha_read", "description": "reads data", "annotations": map[string]any{"readOnlyHint": true}},
					},
				},
			})
			fmt.Fprintf(w, "event: message\ndata: %s\n\nevent: message\ndata: %s\n\n", notifJSON, respJSON)
		case "tools/call":
			w.Header().Set("Content-Type", "text/event-stream")
			respJSON, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "sunny 24C"}},
				},
			})
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", respJSON)
		}
	}))
	defer srv.Close()

	client, err := New(Config{
		EndpointURL: srv.URL,
		Transport:   protocol.MCPTransportStreamableHTTP,
		Auth:        AuthConfig{Type: protocol.MCPAuthBearer, Secret: "tok-secret"},
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowHTTPForPrivate: true},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	tools, truncated, err := client.DiscoverToolsWithMeta(context.Background())
	if err != nil {
		t.Fatalf("DiscoverToolsWithMeta: %v", err)
	}
	if truncated {
		t.Fatalf("expected truncated=false for 2 tools")
	}
	if len(tools) != 2 || tools[0].Name != "alpha_read" || tools[1].Name != "zeta_write" {
		t.Fatalf("expected deterministically sorted tools, got %+v", tools)
	}
	if gotAuth != "Bearer tok-secret" || gotSession != "sess-123" || gotProtoVersion != "2025-06-18" {
		t.Fatalf("unexpected auth=%q session=%q proto=%q", gotAuth, gotSession, gotProtoVersion)
	}

	out, isErr, err := client.CallTool(context.Background(), "alpha_read", json.RawMessage(`{"city":"Tokyo"}`))
	if err != nil || isErr || out != "sunny 24C" {
		t.Fatalf("unexpected CallTool: out=%q isErr=%v err=%v", out, isErr, err)
	}
}

func TestRejectsLegacySSETransport_AndNeverFallsBack(t *testing.T) {
	if _, err := New(Config{
		EndpointURL: "https://mcp.example.com/sse",
		Transport:   protocol.MCPTransport("sse"),
	}); err == nil || !strings.Contains(err.Error(), "Streamable HTTP") {
		t.Fatalf("expected explicit SSE rejection error, got %v", err)
	}

	// A server returning 405 on POST MUST fail directly without issuing any GET SSE fallback.
	var getCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			getCalled = true
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}))
	defer srv.Close()

	client, err := New(Config{
		EndpointURL: srv.URL + "/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowHTTPForPrivate: true},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := client.DiscoverTools(context.Background()); err == nil {
		t.Fatalf("expected 405 failure without SSE fallback")
	}
	if getCalled {
		t.Fatalf("Streamable HTTP client MUST NEVER issue a GET legacy SSE fallback")
	}
}

func TestStreamableHTTP_ReturnsStructuredAuthRequiredErrorOn401(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource", scope="docs:read docs:write", error="invalid_token"`)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("unauthorized"))
	}))
	defer srv.Close()

	client, err := New(Config{
		EndpointURL: srv.URL + "/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowHTTPForPrivate: true},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.DiscoverTools(context.Background())
	var authErr *AuthRequiredError
	if !errors.As(err, &authErr) {
		t.Fatalf("expected *AuthRequiredError on HTTP 401, got %T: %v", err, err)
	}
	if authErr.StatusCode != 401 ||
		authErr.ResourceMetadataURL != "https://mcp.example.com/.well-known/oauth-protected-resource" ||
		authErr.Scope != "docs:read docs:write" ||
		authErr.AuthError != "invalid_token" {
		t.Fatalf("unexpected AuthRequiredError fields: %+v", authErr)
	}
}

func TestDiscoverToolsWithMeta_TruncatesDeterministicallyAt64(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{"protocolVersion": MCPProtocolVersion},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			tools := make([]map[string]any, 0, 80)
			for i := 79; i >= 0; i-- {
				tools = append(tools, map[string]any{
					"name": fmt.Sprintf("tool_%03d", i),
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{"tools": tools},
			})
		}
	}))
	defer srv.Close()

	client, err := New(Config{
		EndpointURL: srv.URL,
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowHTTPForPrivate: true},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tools, truncated, err := client.DiscoverToolsWithMeta(context.Background())
	if err != nil {
		t.Fatalf("DiscoverToolsWithMeta: %v", err)
	}
	if !truncated || len(tools) != MaxDiscoveredTools {
		t.Fatalf("expected 64 truncated tools, got len=%d truncated=%v", len(tools), truncated)
	}
	if tools[0].Name != "tool_000" || tools[63].Name != "tool_063" {
		t.Fatalf("expected deterministic sorted first 64 tools, got first=%q last=%q", tools[0].Name, tools[63].Name)
	}
}

func TestSafeToolName_AndOutputTruncation(t *testing.T) {
	name1 := SafeToolName("12345678-abcd-efgh", "search.docs/v2")
	name2 := SafeToolName("12345678-abcd-efgh", "search_docs_v2")
	if name1 == name2 {
		t.Fatalf("expected distinct sanitized names, got %q == %q", name1, name2)
	}
	if len(name1) > 64 || !strings.HasPrefix(name1, "mcp_12345678_") {
		t.Fatalf("invalid SafeToolName: %q", name1)
	}
	oauthName := SafeOAuthToolName("12345678-abcd-efgh", "create_page")
	if !strings.HasPrefix(oauthName, "oauth_12345678_") || oauthName == SafeToolName("12345678-abcd-efgh", "create_page") {
		t.Fatalf("invalid or colliding SafeOAuthToolName: %q", oauthName)
	}

	// 44 KB output passes through MCP transport untouched so outer agent 30/70 + OverflowStore preserves it.
	medium := strings.Repeat("你好world", 4000)
	if got := TruncateToolOutput(medium); got != medium {
		t.Fatalf("expected 44KB output to pass through untouched (limit=%d bytes)", MaxToolOutputBytes)
	}

	// > 512 KiB transport cap truncates cleanly on UTF-8 rune boundary with notice.
	big := strings.Repeat("你好world", 60000)
	trunc := TruncateToolOutput(big)
	if len(trunc) > MaxToolOutputBytes {
		t.Fatalf("truncated output exceeded limit: %d > %d", len(trunc), MaxToolOutputBytes)
	}
	if !strings.Contains(trunc, "已截断") {
		t.Fatalf("expected truncation notice")
	}
}

func TestP1_7_UpstreamErrorSanitizedAndBounded(t *testing.T) {
	hugeBody := "<html>\x00\x07\x1b[31mBOOM\n\r\t" + strings.Repeat("恶意错误载荷A", 100000) + "</html>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(hugeBody))
	}))
	defer srv.Close()

	client, err := New(Config{
		EndpointURL: srv.URL,
		Transport:   protocol.MCPTransportStreamableHTTP,
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowHTTPForPrivate: true},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.DiscoverTools(context.Background())
	if err == nil {
		t.Fatal("expected error on HTTP 500")
	}
	msg := err.Error()
	if len([]rune(msg)) > 320 {
		t.Fatalf("expected bounded error message, got %d runes", len([]rune(msg)))
	}
	for _, r := range msg {
		if r < 0x20 || r == 0x7f {
			t.Fatalf("expected control chars stripped from error message, found %q in %q", r, msg)
		}
	}
}

func TestR2_P1_4_StreamableHTTP_SSE_ReturnsWithoutWaitingForEOF(t *testing.T) {
	serverCanceled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		switch rpc.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result":  map[string]any{"protocolVersion": MCPProtocolVersion},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", http.StatusInternalServerError)
				return
			}
			// Send a leading notification frame, then the matching response frame,
			// then hold the stream open indefinitely until the client closes it!
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":50}}\n\n")
			flusher.Flush()
			respJSON, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "streamed-ok"}},
				},
			})
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", respJSON)
			flusher.Flush()
			<-r.Context().Done()
			select {
			case serverCanceled <- struct{}{}:
			default:
			}
		}
	}))
	defer srv.Close()

	client, err := New(Config{
		EndpointURL: srv.URL + "/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowHTTPForPrivate: true},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	out, isErr, err := client.CallTool(ctx, "live_tool", json.RawMessage(`{}`))
	elapsed := time.Since(start)
	if err != nil || isErr || out != "streamed-ok" {
		t.Fatalf("P1-4: expected immediate streamed result, got out=%q isErr=%v err=%v", out, isErr, err)
	}
	if elapsed > time.Second {
		t.Fatalf("P1-4: CallTool took %v; expected immediate return upon matching SSE frame without waiting for EOF", elapsed)
	}
	select {
	case <-serverCanceled:
	case <-time.After(time.Second):
		t.Fatalf("P1-4: expected server to observe client closing SSE body after matching frame")
	}
}
