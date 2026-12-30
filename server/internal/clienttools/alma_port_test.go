package clienttools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestDecodeClientImage_512KiBCap(t *testing.T) {
	// Exactly 512 KiB passes.
	okBytes := bytes.Repeat([]byte{0x42}, MaxClientImageBytes)
	decoded, mt, err := decodeClientImage(base64.StdEncoding.EncodeToString(okBytes), "image/png")
	if err != nil || len(decoded) != MaxClientImageBytes || mt != "image/png" {
		t.Fatalf("expected 512 KiB image accepted, len=%d mt=%q err=%v", len(decoded), mt, err)
	}

	// 512 KiB + 1 byte is rejected with actionable guidance.
	tooBig := bytes.Repeat([]byte{0x42}, MaxClientImageBytes+1)
	_, _, err = decodeClientImage(base64.StdEncoding.EncodeToString(tooBig), "image/jpeg")
	if err == nil || !strings.Contains(err.Error(), "512 KiB") {
		t.Fatalf("expected >512 KiB rejection with actionable limit message, got err=%v", err)
	}
}

func TestExecScreenCapture_RejectsMalformedJSONArgs(t *testing.T) {
	prov := NewClientToolProvider(nil, nil)
	res, err := prov.execScreenCapture(context.Background(), agent.ExecutionContext{
		Model: store.Model{SupportsVision: true},
	}, llm.ToolCall{
		ID:        "sc-bad",
		Name:      "screen_capture",
		Arguments: json.RawMessage(`{"region": invalid}`),
	})
	if err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "invalid JSON arguments") || !strings.Contains(res.Content, "window") {
		t.Fatalf("expected malformed JSON error listing valid regions, got %+v", res)
	}
}

func TestFileEdit_ErrorIncludesFileReadGuidance(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := newRecordingStateCache()
	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)

	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-edit-err"})
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"dev-edit-err"},
		},
	})
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	caps := protocol.ClientCapabilitiesDTO{
		Platform:             "macos",
		PermissionMode:       protocol.ClientPermissionTiered,
		FileRead:             true,
		FileWrite:            true,
		AuthorizedDirCount:   1,
		AuthorizedDirAliases: []string{"工作区"},
	}
	sendHelloAndReadAck(t, ctx, conn, caps)

	go func() {
		for {
			_, raw, rErr := conn.Read(ctx)
			if rErr != nil {
				return
			}
			var env protocol.WSClientEnvelope
			if json.Unmarshal(raw, &env) != nil || env.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			_ = json.Unmarshal(env.Payload, &inv)
			// Deliberately return a terse error WITHOUT mentioning file_read.
			res := protocol.WSToolResultPayload{
				CallID:       inv.CallID,
				ToolName:     inv.ToolName,
				OK:           false,
				ErrorCode:    "old_text_not_found",
				ErrorMessage: "文件中未找到指定的 old_text",
			}
			pRaw, _ := json.Marshal(res)
			out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: inv.CallID, Payload: pRaw})
			_ = conn.Write(ctx, websocket.MessageText, out)
		}
	}()

	prov := NewClientToolProvider(hub, nil)
	insp := prov.InspectTool(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              "b1",
		RunID:              "r1",
		AllowClientTools:   true,
		ClientInstanceID:   "dev-edit-err",
		ClientOnline:       true,
		ClientCapabilities: &caps,
	}, llm.ToolCall{
		ID:        "fe-1",
		Name:      "file_edit",
		Arguments: json.RawMessage(`{"path":"工作区/a.txt","old_text":"missing","new_text":"new"}`),
	})
	if insp.PrecheckError == "" || !strings.Contains(insp.PrecheckError, "file_read") {
		t.Fatalf("expected file_edit precheck failure to append file_read retry guidance, got %q", insp.PrecheckError)
	}
}
