package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestSafeToolName_RegexSanitizationAndCollisionDedup(t *testing.T) {
	re := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

	cases := []struct {
		serverID string
		rawName  string
	}{
		{"srv-1234-5678", "github/issues.create:v2 (beta)"},
		{"srv-1234-5678", "查询/订单 详情"},
		{"srv-1234-5678", strings.Repeat("very_long_tool_name_", 10)},
		{"srv-1234-5678", "a__b///c"},
	}

	seen := make(map[string]string)
	for _, tc := range cases {
		safe := SafeToolName(tc.serverID, tc.rawName)
		if !re.MatchString(safe) {
			t.Fatalf("SafeToolName(%q, %q) = %q failed regex ^[a-zA-Z0-9_-]{1,64}$", tc.serverID, tc.rawName, safe)
		}
		if strings.Contains(safe, "__") {
			t.Fatalf("expected collapsed underscores in %q", safe)
		}
		if prev, dup := seen[safe]; dup {
			t.Fatalf("collision between %q and %q -> %q", prev, tc.rawName, safe)
		}
		seen[safe] = tc.rawName
	}

	// Distinct raw names that sanitize to the same slug must NOT collide.
	n1 := SafeToolName("srv-1", "foo/bar")
	n2 := SafeToolName("srv-1", "foo.bar")
	if n1 == n2 {
		t.Fatalf("expected distinct hashed names for foo/bar vs foo.bar, both got %q", n1)
	}
}

func TestStreamableHTTP_AutoFallbackToSSE(t *testing.T) {
	var postInitHits atomic.Int32
	var sseHits atomic.Int32

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/mcp":
			// Simulate legacy SSE-only MCP server rejecting Streamable HTTP POST with 405.
			postInitHits.Add(1)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/mcp":
			sseHits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "event: endpoint\ndata: /messages\n\n")
			flusher.Flush()
			// Wait for client close or messages posted via /messages (handled below via shared channel).
			<-r.Context().Done()
			return
		default:
			http.NotFound(w, r)
		}
	}))
	srv.Close()

	// Full working SSE-only server that rejects Streamable HTTP POST on /mcp with 405,
	// accepts GET /mcp SSE + POST /messages JSON-RPC.
	msgCh := make(chan string, 16)
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/mcp":
			postInitHits.Add(1)
			http.Error(w, "streamable http unsupported", http.StatusMethodNotAllowed)
		case r.Method == http.MethodGet && r.URL.Path == "/mcp":
			sseHits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "event: endpoint\ndata: /messages\n\n")
			flusher.Flush()
			for {
				select {
				case <-r.Context().Done():
					return
				case payload := <-msgCh:
					_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
					flusher.Flush()
				}
			}
		case r.Method == http.MethodPost && r.URL.Path == "/messages":
			var req jsonRPCRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.WriteHeader(http.StatusAccepted)
			if req.Method == "initialize" {
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"protocolVersion": MCPProtocolVersion},
				})
				msgCh <- string(resp)
			} else if req.Method == "tools/list" {
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"tools": []map[string]any{
							{"name": "legacy_sse_tool", "description": "from sse fallback"},
						},
					},
				})
				msgCh <- string(resp)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer sseSrv.Close()

	clearSSEFallback(sseSrv.URL + "/mcp")
	client, err := New(Config{
		EndpointURL: sseSrv.URL + "/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		SSRFOptions: ssrfguard.Options{AllowPrivate: true, AllowInsecureHTTP: true},
		HTTPClient:  sseSrv.Client(),
	})
	if err != nil {
		t.Fatalf("new mcp client: %v", err)
	}

	tools, err := client.DiscoverTools(context.Background())
	if err != nil {
		t.Fatalf("expected auto fallback to SSE to succeed, got %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "legacy_sse_tool" {
		t.Fatalf("unexpected tools from SSE fallback: %+v", tools)
	}
	if postInitHits.Load() != 1 || sseHits.Load() != 1 {
		t.Fatalf("expected 1 streamable attempt + 1 sse fallback, got post=%d sse=%d", postInitHits.Load(), sseHits.Load())
	}

	// Second call within 15m TTL should go straight to SSE without hitting POST /mcp again.
	tools2, err := client.DiscoverTools(context.Background())
	if err != nil || len(tools2) != 1 {
		t.Fatalf("second discover via cached SSE failed: %+v err=%v", tools2, err)
	}
	if postInitHits.Load() != 1 || sseHits.Load() != 2 {
		t.Fatalf("expected cached SSE preference (post still 1, sse=2), got post=%d sse=%d", postInitHits.Load(), sseHits.Load())
	}
}
