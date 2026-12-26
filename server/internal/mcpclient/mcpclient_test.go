package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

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

func TestStreamableHTTP_DiscoverAndCallTool(t *testing.T) {
	var gotAuth string
	var gotSession string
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
				"result":  map[string]any{"protocolVersion": MCPProtocolVersion},
			})
		case "notifications/initialized":
			gotSession = r.Header.Get("Mcp-Session-Id")
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream")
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
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", respJSON)
		case "tools/call":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "sunny 24C"}},
				},
			})
		}
	}))
	defer srv.Close()

	client, err := New(Config{
		EndpointURL: srv.URL,
		Transport:   protocol.MCPTransportStreamableHTTP,
		Auth:        AuthConfig{Type: protocol.MCPAuthBearer, Secret: "tok-secret"},
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowInsecureHTTP: true},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	tools, err := client.DiscoverTools(context.Background())
	if err != nil {
		t.Fatalf("DiscoverTools: %v", err)
	}
	if len(tools) != 2 || tools[0].Name != "alpha_read" || tools[1].Name != "zeta_write" {
		t.Fatalf("expected deterministically sorted tools, got %+v", tools)
	}
	if gotAuth != "Bearer tok-secret" || gotSession != "sess-123" {
		t.Fatalf("unexpected auth=%q session=%q", gotAuth, gotSession)
	}

	out, isErr, err := client.CallTool(context.Background(), "alpha_read", json.RawMessage(`{"city":"Tokyo"}`))
	if err != nil || isErr || out != "sunny 24C" {
		t.Fatalf("unexpected CallTool: out=%q isErr=%v err=%v", out, isErr, err)
	}
}

func TestLegacySSE_DiscoverAndCallTool(t *testing.T) {
	var mu sync.Mutex
	var sseCh chan string

	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		ch := make(chan string, 16)
		mu.Lock()
		sseCh = ch
		mu.Unlock()

		fmt.Fprintf(w, "event: endpoint\ndata: /message?session=abc\n\n")
		flusher.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-ch:
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
				flusher.Flush()
			}
		}
	})
	mux.HandleFunc("/message", func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		if rpc.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch rpc.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05"}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{
					{"name": "sse_search", "annotations": map[string]any{"readOnlyHint": true}},
				},
			}
		case "tools/call":
			result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "sse-result-ok"}},
			}
		}
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
		mu.Lock()
		ch := sseCh
		mu.Unlock()
		ch <- string(raw)
		w.WriteHeader(http.StatusAccepted)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client, err := New(Config{
		EndpointURL: srv.URL + "/sse",
		Transport:   protocol.MCPTransportSSE,
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowInsecureHTTP: true},
	})
	if err != nil {
		t.Fatalf("New SSE client: %v", err)
	}

	tools, err := client.DiscoverTools(context.Background())
	if err != nil {
		t.Fatalf("DiscoverTools SSE: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "sse_search" {
		t.Fatalf("unexpected SSE tools: %+v", tools)
	}

	out, isErr, err := client.CallTool(context.Background(), "sse_search", json.RawMessage(`{"q":"test"}`))
	if err != nil || isErr || out != "sse-result-ok" {
		t.Fatalf("unexpected SSE CallTool: out=%q isErr=%v err=%v", out, isErr, err)
	}
}

func TestLegacySSE_BlocksCrossOriginEndpointEscape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: endpoint\ndata: http://169.254.169.254/latest/meta-data/\n\n")
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()

	client, err := New(Config{
		EndpointURL: srv.URL,
		Transport:   protocol.MCPTransportSSE,
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowInsecureHTTP: true},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.DiscoverTools(context.Background())
	if err == nil || !errors.Is(err, ssrfguard.ErrSSRFBlocked) {
		t.Fatalf("expected SSRF block on cross-origin SSE endpoint, got %v", err)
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
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowInsecureHTTP: true},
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
