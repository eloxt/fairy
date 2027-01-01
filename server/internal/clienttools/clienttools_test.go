package clienttools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

type kvWriteRecord struct {
	Key string
	TTL time.Duration
}

type recordingStateCache struct {
	*realtime.MemoryStateCache
	mu     sync.Mutex
	writes []kvWriteRecord
}

func newRecordingStateCache() *recordingStateCache {
	return &recordingStateCache{MemoryStateCache: realtime.NewMemoryStateCache()}
}

func (c *recordingStateCache) SetKV(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	c.mu.Lock()
	c.writes = append(c.writes, kvWriteRecord{Key: key, TTL: ttl})
	c.mu.Unlock()
	return c.MemoryStateCache.SetKV(ctx, key, value, ttl)
}

func (c *recordingStateCache) snapshotWrites() []kvWriteRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]kvWriteRecord(nil), c.writes...)
}

func newTestAuthAndUser(t *testing.T, st store.Store, bus realtime.RealtimeBus, cache realtime.StateCache, status protocol.UserStatus) (*auth.Service, store.User, string) {
	t.Helper()
	authSvc := auth.NewService(st, cache, bus, auth.ServiceConfig{
		JWTSecret:       "test-v24b-secret-key-at-least-32-chars",
		AccessTokenTTL:  time.Hour,
		RefreshTokenTTL: 24 * time.Hour,
	})
	hash, err := auth.HashPassword("Password123!")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	u, err := st.CreateUser(context.Background(), store.User{
		ID:           uuid.NewString(),
		Email:        "user-" + uuid.NewString()[:8] + "@example.com",
		PasswordHash: hash,
		Nickname:     "Alice",
		Role:         protocol.RoleUser,
		Status:       status,
		TokenVersion: 1,
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	sess, err := st.CreateSession(context.Background(), store.UserSession{
		ID:               uuid.NewString(),
		UserID:           u.ID,
		RefreshTokenHash: uuid.NewString(),
		ExpiresAt:        time.Now().UTC().Add(24 * time.Hour),
		CreatedAt:        time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	tok, _, err := authSvc.Signer().SignAccessTokenWithSession(u.ID, u.Role, u.TokenVersion, sess.ID, time.Hour)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	return authSvc, u, tok
}

func wsURL(httpURL string) string {
	return "ws" + strings.TrimPrefix(httpURL, "http")
}

func sendHelloAndReadAck(t *testing.T, ctx context.Context, conn *websocket.Conn, caps protocol.ClientCapabilitiesDTO) protocol.WSHelloAckPayload {
	t.Helper()
	helloRaw, _ := json.Marshal(protocol.WSHelloPayload{Capabilities: caps})
	helloEnv, _ := json.Marshal(protocol.WSClientEnvelope{
		Type:    protocol.WSMsgHello,
		Payload: helloRaw,
	})
	if err := conn.Write(ctx, websocket.MessageText, helloEnv); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read hello_ack: %v", err)
	}
	var env protocol.WSClientEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal hello_ack: %v", err)
	}
	if env.Type != protocol.WSMsgHelloAck {
		t.Fatalf("expected hello_ack, got %q", env.Type)
	}
	var ack protocol.WSHelloAckPayload
	if err := json.Unmarshal(env.Payload, &ack); err != nil {
		t.Fatalf("unmarshal ack payload: %v", err)
	}
	return ack
}

func TestWSAuthSecurityBoundaries(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := newRecordingStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, activeUser, activeToken := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	_, _, pendingToken := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusPending)
	_, _, disabledToken := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusDisabled)

	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-auth"})
	defer hub.Shutdown(context.Background())

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Reject JWT passed in URL query string even when valid Authorization header is also present.
	_, resp, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws?token="+activeToken, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + activeToken},
			protocol.HeaderFairyClientInstanceID: []string{"mac-1"},
		},
	})
	if err == nil {
		t.Fatalf("expected WS dial with URL query token to be rejected")
	}
	if resp != nil && resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for query token, got %d", resp.StatusCode)
	}

	// 2. Reject missing X-Fairy-Client-Instance-ID.
	_, resp, err = websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + activeToken},
		},
	})
	if err == nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing instance id, got err=%v resp=%v", err, resp)
	}

	// 3. Reject invalid X-Fairy-Client-Instance-ID containing path traversal.
	_, resp, err = websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + activeToken},
			protocol.HeaderFairyClientInstanceID: []string{"../evil"},
		},
	})
	if err == nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid instance id, got err=%v resp=%v", err, resp)
	}

	// 4. Reject pending user.
	_, resp, err = websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + pendingToken},
			protocol.HeaderFairyClientInstanceID: []string{"mac-pending"},
		},
	})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for pending user, got err=%v resp=%v", err, resp)
	}

	// 5. Reject disabled user.
	_, resp, err = websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + disabledToken},
			protocol.HeaderFairyClientInstanceID: []string{"mac-disabled"},
		},
	})
	if err == nil || resp == nil || (resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden) {
		t.Fatalf("expected 401/403 for disabled user, got err=%v resp=%v", err, resp)
	}

	// 6. Active user with valid header auth succeeds and receives hello_ack + finite presence TTL.
	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + activeToken},
			protocol.HeaderFairyClientInstanceID: []string{"mac-ok-1"},
		},
	})
	if err != nil {
		t.Fatalf("expected valid WS dial to succeed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	ack := sendHelloAndReadAck(t, ctx, conn, protocol.ClientCapabilitiesDTO{
		Platform:       "darwin",
		PermissionMode: protocol.ClientPermissionTiered,
	})
	if ack.InstanceID != "mac-ok-1" || ack.PresenceTTL != 90 || ack.HeartbeatInterval != 45 {
		t.Fatalf("unexpected hello_ack payload: %+v", ack)
	}

	rec, err := hub.GetPresence(ctx, activeUser.ID, "mac-ok-1")
	if err != nil || rec == nil {
		t.Fatalf("expected live presence record, got rec=%v err=%v", rec, err)
	}
	// Verify finite TTL written to StateCache (OPS-2).
	writes := cache.snapshotWrites()
	if len(writes) == 0 {
		t.Fatalf("expected StateCache presence write")
	}
	for _, w := range writes {
		if w.TTL <= 0 {
			t.Fatalf("OPS-2 violation: non-positive TTL %v for key %q", w.TTL, w.Key)
		}
	}
}

func TestZeroPrivacyCapabilitiesSanitization(t *testing.T) {
	caps := SanitizeCapabilities(protocol.ClientCapabilitiesDTO{
		Platform:             "darwin",
		AppVersion:           "2.4.0",
		PermissionMode:       protocol.ClientPermissionTiered,
		ScreenCapture:        true,
		ClipboardRead:        true,
		AuthorizedDirCount:   3,
		AuthorizedDirAliases: []string{"/Users/alice/Documents", `C:\Users\alice\Work`, "../etc/passwd", "~/Desktop", "我的文档", "项目A"},
	}, "mac-1")

	for _, alias := range caps.AuthorizedDirAliases {
		if strings.ContainsAny(alias, `/\:~`) || strings.Contains(alias, "..") {
			t.Fatalf("privacy leak: unsafe path alias retained: %q", alias)
		}
	}
	if len(caps.AuthorizedDirAliases) != 2 || caps.AuthorizedDirAliases[0] != "我的文档" || caps.AuthorizedDirAliases[1] != "项目A" {
		t.Fatalf("unexpected sanitized aliases: %#v", caps.AuthorizedDirAliases)
	}
}

func TestWSCrossReplicaRPCRoutingProgressThrottleAndFiniteTTLs(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := newRecordingStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)

	hubA := NewHub(authSvc, bus, cache, HubOptions{NodeID: "replica-A", ProgressThrottle: 250 * time.Millisecond})
	hubB := NewHub(authSvc, bus, cache, HubOptions{NodeID: "replica-B", ProgressThrottle: 250 * time.Millisecond})
	defer hubA.Shutdown(context.Background())
	defer hubB.Shutdown(context.Background())

	muxB := http.NewServeMux()
	hubB.RegisterRoutes(muxB)
	srvB := httptest.NewServer(muxB)
	defer srvB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Connect Desktop C1 to Replica B.
	conn, _, err := websocket.Dial(ctx, wsURL(srvB.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"desktop-c1"},
		},
	})
	if err != nil {
		t.Fatalf("dial replica B: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	// Handshake hello -> hello_ack, then send capabilities_update so Replica A sees C1 via Redis/StateCache presence.
	_ = sendHelloAndReadAck(t, ctx, conn, protocol.ClientCapabilitiesDTO{Platform: "darwin"})
	capsRaw, _ := json.Marshal(protocol.ClientCapabilitiesDTO{
		Platform:       "darwin",
		PermissionMode: protocol.ClientPermissionAllowAll,
		ClipboardWrite: true,
	})
	updEnv, _ := json.Marshal(protocol.WSClientEnvelope{
		Type:    protocol.WSMsgCapabilitiesUpdate,
		Payload: capsRaw,
	})
	if err := conn.Write(ctx, websocket.MessageText, updEnv); err != nil {
		t.Fatalf("write capabilities_update: %v", err)
	}

	// Wait briefly for presence update to land in shared cache.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := hubA.GetPresence(ctx, u.ID, "desktop-c1")
		if rec != nil && rec.Capabilities.ClipboardWrite {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Verify strict multi-device isolation: hubA must NOT see a different device ID.
	if other, _ := hubA.GetPresence(ctx, u.ID, "desktop-c2"); other != nil {
		t.Fatalf("expected desktop-c2 to be offline, got %+v", other)
	}

	// Desktop mock handler on Replica B: receives tool_invoke, fires 8 rapid progress events (testing 250ms throttle), then returns tool_result.
	go func() {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var env protocol.WSClientEnvelope
		if json.Unmarshal(raw, &env) != nil || env.Type != protocol.WSMsgToolInvoke {
			return
		}
		var inv protocol.WSToolInvokePayload
		_ = json.Unmarshal(env.Payload, &inv)

		for i := 0; i < 8; i++ {
			pRaw, _ := json.Marshal(protocol.WSToolProgressPayload{
				CallID:     inv.CallID,
				ToolName:   inv.ToolName,
				Status:     "running",
				OutputTail: "chunk",
				ElapsedMs:  int64(i * 10),
			})
			pEnv, _ := json.Marshal(protocol.WSClientEnvelope{
				Type:    protocol.WSMsgToolProgress,
				CallID:  inv.CallID,
				Payload: pRaw,
			})
			_ = conn.Write(ctx, websocket.MessageText, pEnv)
		}

		resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
			CallID:  inv.CallID,
			OK:      true,
			Summary: "已复制到剪贴板（5 字）",
		})
		resEnv, _ := json.Marshal(protocol.WSClientEnvelope{
			Type:    protocol.WSMsgToolResult,
			CallID:  inv.CallID,
			Payload: resRaw,
		})
		_ = conn.Write(ctx, websocket.MessageText, resEnv)
	}()

	var progressCount atomic.Int32
	res, err := hubA.InvokeTool(ctx, u.ID, "desktop-c1", protocol.WSToolInvokePayload{
		CallID:    "cross_call_1",
		ToolName:  "clipboard_write",
		Arguments: json.RawMessage(`{"text":"hello"}`),
	}, 5*time.Second, func(_ protocol.WSToolProgressPayload) {
		progressCount.Add(1)
	})
	if err != nil {
		t.Fatalf("cross-replica InvokeTool failed: %v", err)
	}
	if !res.OK || !strings.Contains(res.Summary, "已复制") {
		t.Fatalf("unexpected tool result: %+v", res)
	}
	if got := progressCount.Load(); got > 2 {
		t.Fatalf("expected 250ms throttle to collapse 8 rapid progress bursts to <=2 callbacks, got %d", got)
	}

	// Verify OPS-2: every single StateCache SetKV call had finite positive TTL, including presence and call result cache.
	writes := cache.snapshotWrites()
	sawPresence := false
	sawCallRes := false
	for _, w := range writes {
		if w.TTL <= 0 {
			t.Fatalf("OPS-2 violation: key %q written with non-finite TTL %v", w.Key, w.TTL)
		}
		if strings.HasPrefix(w.Key, "fairy:client:presence:") {
			sawPresence = true
			if w.TTL != DefaultPresenceTTL {
				t.Fatalf("expected presence TTL %v, got %v", DefaultPresenceTTL, w.TTL)
			}
		}
		if strings.HasPrefix(w.Key, "fairy:client:call:") && strings.HasSuffix(w.Key, ":res") {
			sawCallRes = true
			if w.TTL < 60*time.Second || w.TTL > 120*time.Second {
				t.Fatalf("expected call result TTL in [60s,120s], got %v", w.TTL)
			}
		}
	}
	if !sawPresence || !sawCallRes {
		t.Fatalf("expected both presence and call result finite-TTL cache writes, sawPresence=%v sawCallRes=%v", sawPresence, sawCallRes)
	}
}

func TestWSDisconnectMillisecondConvergenceAndGracefulShutdown(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-dc"})

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Part 1: Abrupt client disconnect converges in-flight InvokeTool immediately (not 30s).
	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"dc-dev"},
		},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = sendHelloAndReadAck(t, ctx, conn, protocol.ClientCapabilitiesDTO{Platform: "darwin"})

	go func() {
		_, _, _ = conn.Read(ctx) // wait for tool_invoke
		_ = conn.CloseNow()
	}()

	start := time.Now()
	_, err = hub.InvokeTool(ctx, u.ID, "dc-dev", protocol.WSToolInvokePayload{
		CallID:   "dc_call_1",
		ToolName: "screen_capture",
	}, 30*time.Second, nil)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrClientDisconnected) {
		t.Fatalf("expected ErrClientDisconnected, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected fast disconnect convergence (<2s), took %v", elapsed)
	}

	// Part 2: Hub.Shutdown sends CloseGoingAway (1001) to connected clients.
	conn2, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"shutdown-dev"},
		},
	})
	if err != nil {
		t.Fatalf("dial conn2: %v", err)
	}
	_ = sendHelloAndReadAck(t, ctx, conn2, protocol.ClientCapabilitiesDTO{Platform: "darwin"})

	go func() {
		time.Sleep(30 * time.Millisecond)
		hub.Shutdown(context.Background())
	}()

	_, _, readErr := conn2.Read(ctx)
	if status := websocket.CloseStatus(readErr); status != websocket.StatusGoingAway {
		t.Fatalf("expected CloseGoingAway (1001) on hub shutdown, got status=%v err=%v", status, readErr)
	}
}

func TestUIChartAndUIWidgetStrictValidation(t *testing.T) {
	mustUnmarshalChart := func(raw string) protocol.UIChartSpec {
		var s protocol.UIChartSpec
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatalf("unmarshal chart: %v", err)
		}
		return s
	}
	mustUnmarshalWidget := func(raw string) protocol.UIWidgetSpec {
		var s protocol.UIWidgetSpec
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatalf("unmarshal widget: %v", err)
		}
		return s
	}

	// Valid pie chart defaults Donut=true.
	pieSpec, err := ValidateUIChartSpec(mustUnmarshalChart(`{
		"chart_type": "pie",
		"title": "Q1 Expense",
		"center_label": "合计",
		"center_value": "¥12,000",
		"labels": ["餐饮", "交通"],
		"series": [{"name": "支出", "values": [8000, 4000], "semantic_tone": "emerald"}]
	}`))
	if err != nil {
		t.Fatalf("valid pie chart rejected: %v", err)
	}
	if pieSpec.Donut == nil || !*pieSpec.Donut {
		t.Fatalf("expected pie chart Donut to default to true")
	}

	// Reject unknown semantic tone.
	if _, err := ValidateUIChartSpec(mustUnmarshalChart(`{
		"chart_type": "bar",
		"title": "Bad Color",
		"labels": ["A"],
		"series": [{"name": "S1", "values": [1], "semantic_tone": "#ff0000"}]
	}`)); err == nil {
		t.Fatalf("expected invalid semantic_tone to be rejected")
	}

	// Reject > 50 labels (DoS guard).
	labels := make([]string, 51)
	vals := make([]float64, 51)
	for i := range labels {
		labels[i] = "L"
		vals[i] = 1
	}
	if _, err := ValidateUIChartSpec(protocol.UIChartSpec{
		ChartType: protocol.UIChartTypeLine,
		Title:     "Too Many",
		Labels:    labels,
		Series:    []protocol.UIChartSeries{{Name: "S", Values: vals}},
	}); err == nil {
		t.Fatalf("expected >50 labels to be rejected")
	}

	// Valid summary_card with allowed icon & https open_url.
	validIcon := protocol.ValidSceneIcons[0]
	validSummary := mustUnmarshalWidget(`{
		"widget_type": "summary_card",
		"summary_card": {
			"icon_id": "` + validIcon + `",
			"title": "周报摘要",
			"bullets": ["完成 A", "完成 B", "推进 C"],
			"actions": [
				{"type": "copy", "label": "复制", "payload": "内容"},
				{"type": "open_url", "label": "查看", "payload": "https://example.com/report"}
			]
		}
	}`)
	if _, _, err := ValidateUIWidgetSpec(validSummary); err != nil {
		t.Fatalf("valid summary_card rejected: %v", err)
	}

	// Reject Bot-only 3D shape ID (strict decoupling: summary_card only accepts 16 flat scene icons).
	if _, _, err := ValidateUIWidgetSpec(mustUnmarshalWidget(`{
		"widget_type": "summary_card",
		"summary_card": {
			"icon_id": "clover",
			"title": "Decoupled",
			"bullets": ["1", "2", "3"]
		}
	}`)); err == nil {
		t.Fatalf("expected bot-only 3D shape icon_id 'clover' to be rejected by summary_card")
	}

	// Reject unknown icon_id (anti-injection / strict 16-icon allowlist).
	if _, _, err := ValidateUIWidgetSpec(mustUnmarshalWidget(`{
		"widget_type": "summary_card",
		"summary_card": {
			"icon_id": "evil-svg",
			"title": "Bad",
			"bullets": ["1", "2", "3"]
		}
	}`)); err == nil {
		t.Fatalf("expected unknown icon_id to be rejected")
	}

	// Reject javascript: URL in summary_card open_url action.
	if _, _, err := ValidateUIWidgetSpec(mustUnmarshalWidget(`{
		"widget_type": "summary_card",
		"summary_card": {
			"icon_id": "` + validIcon + `",
			"title": "XSS",
			"bullets": ["1", "2", "3"],
			"actions": [{"type": "open_url", "label": "Click", "payload": "javascript:alert(1)"}]
		}
	}`)); err == nil {
		t.Fatalf("expected javascript: open_url to be rejected")
	}

	// Reject > 4 columns in comparison widget.
	if _, _, err := ValidateUIWidgetSpec(mustUnmarshalWidget(`{
		"widget_type": "comparison",
		"comparison": {
			"dimensions": ["价格"],
			"options": [
				{"name": "A", "values": ["1"]},
				{"name": "B", "values": ["2"]},
				{"name": "C", "values": ["3"]},
				{"name": "D", "values": ["4"]},
				{"name": "E", "values": ["5"]}
			]
		}
	}`)); err == nil {
		t.Fatalf("expected 5 comparison columns to be rejected")
	}
}

func TestOpenResourceProtocolAllowlist(t *testing.T) {
	if _, _, err := ValidateOpenResourceArgs(json.RawMessage(`{"action":"url","target":"https://example.com/path?a=1"}`)); err != nil {
		t.Fatalf("expected https url allowed: %v", err)
	}
	for _, bad := range []string{
		`{"action":"url","target":"file:///etc/passwd"}`,
		`{"action":"url","target":"javascript:alert(1)"}`,
		`{"action":"url","target":"vbscript:msgbox(1)"}`,
		`{"action":"url","target":"data:text/html,<script>alert(1)</script>"}`,
		`{"action":"url","target":"https://trusted.com@evil.com/phish"}`,
		`{"action":"url","target":"http://admin:secret@evil.com"}`,
		`{"action":"url","target":"smb://10.0.0.1/share"}`,
		`{"action":"url","target":"ssh://root@host"}`,
		`{"action":"url","target":"ms-msdt:/id"}`,
		`{"action":"app","target":"Safari; rm -rf /"}`,
		`{"action":"app","target":"../../bin/sh"}`,
		`{"action":"file","target":"~/.ssh/id_rsa"}`,
		`{"action":"reveal","target":"~/Library/Application Support/Google/Chrome/Default/Cookies"}`,
		`{"action":"file","target":"~otheruser/secret.txt"}`,
		`{"action":"reveal","target":"~/Documents/../../etc/hosts"}`,
	} {
		if _, _, err := ValidateOpenResourceArgs(json.RawMessage(bad)); err == nil {
			t.Fatalf("expected unsafe open_resource args to be rejected: %s", bad)
		}
	}
	if _, _, err := ValidateOpenResourceArgs(json.RawMessage(`{"action":"file","target":"~/Documents/report.pdf"}`)); err != nil {
		t.Fatalf("expected benign ~/Documents file target allowed: %v", err)
	}
}

func TestBrowserUploadFileDirectExecuteFailsClosed(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	defer bus.Close()
	defer cache.Close()

	_, u, _ := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	bot, err := st.CreateBot(context.Background(), store.Bot{
		ID:               uuid.NewString(),
		UserID:           u.ID,
		Name:             "UploadGuard",
		AllowClientTools: true,
	})
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}

	prov := NewClientToolProvider(nil, st)

	caps := &protocol.ClientCapabilitiesDTO{
		Platform:          "macos",
		PermissionMode:    protocol.ClientPermissionAllowAll,
		BrowserAutomation: true,
		BrowserMode:       protocol.BrowserModeSystemChromium,
	}

	execCtx := agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              bot.ID,
		AllowClientTools:   true,
		ClientInstanceID:   "mac-1",
		ClientOnline:       true,
		ClientCapabilities: caps,
	}
	uploadCall := llm.ToolCall{
		ID:        "up_direct_1",
		Name:      "browser_upload_file",
		Arguments: json.RawMessage(`{"ref":"e1","files":["~/Documents/report.pdf"],"site_origin":"https://example.com"}`),
	}

	res, err, handled := prov.executeBrowserTool(context.Background(), execCtx, caps, uploadCall, nil)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !handled {
		t.Fatalf("expected executeBrowserTool to handle browser_upload_file")
	}
	if !res.IsError || res.ErrorCode != "approval_required" {
		t.Fatalf("expected direct browser_upload_file to fail closed with approval_required, got isError=%v code=%q content=%s", res.IsError, res.ErrorCode, res.Content)
	}

	// Approved execution path must also fail closed if approval.ID is empty.
	emptyApprovalRes, err, handled := prov.executeApprovedBrowserTool(
		context.Background(),
		store.ToolApproval{ID: "", ToolName: "browser_upload_file"},
		caps,
		u.ID,
		bot.ID,
		"mac-1",
		uploadCall.Arguments,
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected err on empty approval ID: %v", err)
	}
	if !handled || !emptyApprovalRes.IsError || emptyApprovalRes.ErrorCode != "approval_required" {
		t.Fatalf("expected empty approval.ID to fail closed with approval_required, got handled=%v isError=%v code=%q", handled, emptyApprovalRes.IsError, emptyApprovalRes.ErrorCode)
	}
}

func TestScreenCaptureVisionPreGuardAndLinuxFallback(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	bot, err := st.CreateBot(context.Background(), store.Bot{
		ID:               uuid.NewString(),
		UserID:           u.ID,
		Name:             "Helper",
		AllowClientTools: true,
	})
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}

	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-sc"})
	defer hub.Shutdown(context.Background())
	prov := NewClientToolProvider(hub, st)

	caps := &protocol.ClientCapabilitiesDTO{
		Platform:      "linux",
		ScreenCapture: true,
	}

	// 1. Vision pre-guard: when SupportsVision == false, returns guidance without needing WS!
	resNoVision, err := prov.Execute(context.Background(), agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              bot.ID,
		AllowClientTools:   true,
		ClientInstanceID:   "linux-1",
		ClientOnline:       true,
		ClientCapabilities: caps,
		Model:              store.Model{SupportsVision: false},
	}, llm.ToolCall{ID: "sc_1", Name: "screen_capture", Arguments: json.RawMessage(`{"region":"window"}`)})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resNoVision.IsError || !strings.Contains(resNoVision.Content, "does not support vision") {
		t.Fatalf("expected vision pre-guard message, got %+v", resNoVision)
	}

	// 2. SupportsVision == true + Linux region="window" fallback to region_actual="full" (PM-5).
	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"linux-1"},
		},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")
	_ = sendHelloAndReadAck(t, ctx, conn, *caps)

	fakeJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0xAA, 0xBB}
	go func() {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var env protocol.WSClientEnvelope
		_ = json.Unmarshal(raw, &env)
		var inv protocol.WSToolInvokePayload
		_ = json.Unmarshal(env.Payload, &inv)
		resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
			CallID:       inv.CallID,
			OK:           true,
			MediaType:    "image/jpeg",
			ImageBase64:  base64.StdEncoding.EncodeToString(fakeJPEG),
			RegionActual: "full",
		})
		outEnv, _ := json.Marshal(protocol.WSClientEnvelope{
			Type:    protocol.WSMsgToolResult,
			CallID:  inv.CallID,
			Payload: resRaw,
		})
		_ = conn.Write(ctx, websocket.MessageText, outEnv)
	}()

	resVision, err := prov.Execute(ctx, agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              bot.ID,
		AllowClientTools:   true,
		ClientInstanceID:   "linux-1",
		ClientOnline:       true,
		ClientCapabilities: caps,
		Model:              store.Model{SupportsVision: true},
	}, llm.ToolCall{ID: "sc_2", Name: "screen_capture", Arguments: json.RawMessage(`{"region":"window"}`)})
	if err != nil {
		t.Fatalf("screen_capture failed: %v", err)
	}
	if resVision.IsError || len(resVision.Images) != 1 || string(resVision.Images[0].Data) != string(fakeJPEG) {
		t.Fatalf("expected decoded image part, got %+v", resVision)
	}
	if !strings.Contains(resVision.Content, `"region_actual":"full"`) || !strings.Contains(resVision.Content, "Linux") {
		t.Fatalf("expected PM-5 Linux window->full fallback metadata, got %s", resVision.Content)
	}
}

func TestWSCrossUserToolResultHijackingAndCallIDCollisionIsolation(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := newRecordingStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, userA, tokenA := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	_, userB, tokenB := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)

	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-iso"})
	defer hub.Shutdown(context.Background())

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dial := func(tok, inst string) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
			HTTPHeader: http.Header{
				"Authorization":                      []string{"Bearer " + tok},
				protocol.HeaderFairyClientInstanceID: []string{inst},
			},
		})
		if err != nil {
			t.Fatalf("dial %s: %v", inst, err)
		}
		_ = sendHelloAndReadAck(t, ctx, c, protocol.ClientCapabilitiesDTO{Platform: "darwin", ClipboardRead: true})
		return c
	}

	connA := dial(tokenA, "dev-shared-name")
	defer connA.Close(websocket.StatusNormalClosure, "done")
	connB := dial(tokenB, "dev-shared-name")
	defer connB.Close(websocket.StatusNormalClosure, "done")

	// User A holds its tool_invoke briefly while User B tries to inject a forged tool_progress + tool_result
	// for the exact same CallID ("call_1"). Then both User A and User B resolve legitimately with the same CallID.
	aInvoked := make(chan struct{})
	bSpoofSent := make(chan struct{})

	go func() {
		_, raw, err := connA.Read(ctx)
		if err != nil {
			return
		}
		var env protocol.WSClientEnvelope
		if json.Unmarshal(raw, &env) != nil || env.Type != protocol.WSMsgToolInvoke {
			return
		}
		close(aInvoked)
		<-bSpoofSent
		time.Sleep(30 * time.Millisecond)

		resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
			CallID:  "call_1",
			OK:      true,
			Summary: "legit-result-for-user-A",
		})
		out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: "call_1", Payload: resRaw})
		_ = connA.Write(ctx, websocket.MessageText, out)
	}()

	var aSpoofedProgress atomic.Bool
	var wg sync.WaitGroup
	var resA, resB protocol.WSToolResultPayload
	var errA, errB error

	wg.Add(1)
	go func() {
		defer wg.Done()
		resA, errA = hub.InvokeTool(ctx, userA.ID, "dev-shared-name", protocol.WSToolInvokePayload{
			CallID:   "call_1",
			ToolName: "clipboard_read",
		}, 5*time.Second, func(p protocol.WSToolProgressPayload) {
			if strings.Contains(p.OutputTail, "hijack") {
				aSpoofedProgress.Store(true)
			}
		})
	}()

	<-aInvoked

	// User B attempts unsolicited progress + result injection for User A's active call_1.
	forgedProg, _ := json.Marshal(protocol.WSToolProgressPayload{
		CallID:     "call_1",
		ToolName:   "clipboard_read",
		Status:     "running",
		OutputTail: "hijack-from-user-B",
	})
	forgedProgEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolProgress, CallID: "call_1", Payload: forgedProg})
	_ = connB.Write(ctx, websocket.MessageText, forgedProgEnv)

	forgedRes, _ := json.Marshal(protocol.WSToolResultPayload{
		CallID:  "call_1",
		OK:      true,
		Summary: "HIJACKED-BY-USER-B",
	})
	forgedResEnv, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: "call_1", Payload: forgedRes})
	_ = connB.Write(ctx, websocket.MessageText, forgedResEnv)

	// Wait briefly so the server's read loop processes and drops User B's unsolicited frames
	// before User B's own legitimate InvokeTool("call_1") begins.
	time.Sleep(50 * time.Millisecond)

	// Simultaneously invoke User B with the exact same CallID ("call_1") to verify scoped waiters.
	go func() {
		_, raw, err := connB.Read(ctx)
		if err != nil {
			return
		}
		var env protocol.WSClientEnvelope
		if json.Unmarshal(raw, &env) != nil || env.Type != protocol.WSMsgToolInvoke {
			return
		}
		resRaw, _ := json.Marshal(protocol.WSToolResultPayload{
			CallID:  "call_1",
			OK:      true,
			Summary: "legit-result-for-user-B",
		})
		out, _ := json.Marshal(protocol.WSClientEnvelope{Type: protocol.WSMsgToolResult, CallID: "call_1", Payload: resRaw})
		_ = connB.Write(ctx, websocket.MessageText, out)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		resB, errB = hub.InvokeTool(ctx, userB.ID, "dev-shared-name", protocol.WSToolInvokePayload{
			CallID:   "call_1",
			ToolName: "clipboard_read",
		}, 5*time.Second, nil)
	}()

	close(bSpoofSent)
	wg.Wait()

	if errA != nil || !resA.OK || resA.Summary != "legit-result-for-user-A" {
		t.Fatalf("User A call hijacked or failed: res=%+v err=%v", resA, errA)
	}
	if aSpoofedProgress.Load() {
		t.Fatalf("User A received forged tool_progress from User B")
	}
	if errB != nil || !resB.OK || resB.Summary != "legit-result-for-user-B" {
		t.Fatalf("User B call failed or collided: res=%+v err=%v", resB, errB)
	}
}

// TestClientToolProviderLiveCapabilityGating verifies P1-2: per-tool capability toggles are
// enforced in InspectTool, Execute, and ExecuteApprovedClientTool against live Presence with 0 WS dispatch when disabled.
func TestClientToolProviderLiveCapabilityGating(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	bot, err := st.CreateBot(context.Background(), store.Bot{
		ID:               uuid.NewString(),
		UserID:           u.ID,
		Name:             "GateBot",
		AllowClientTools: true,
	})
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}

	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-p12"})
	defer hub.Shutdown(context.Background())
	prov := NewClientToolProvider(hub, st)

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"mac-p12"},
		},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	_ = sendHelloAndReadAck(t, ctx, conn, protocol.ClientCapabilitiesDTO{
		Platform:       "macos",
		PermissionMode: protocol.ClientPermissionTiered,
		ClipboardRead:  true,
		ClipboardWrite: false, // explicitly disabled
		OpenResource:   false,
	})

	var wsInvokes atomic.Int32
	go func() {
		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var env protocol.WSClientEnvelope
			if json.Unmarshal(raw, &env) == nil && env.Type == protocol.WSMsgToolInvoke {
				wsInvokes.Add(1)
			}
		}
	}()

	staleCaps := &protocol.ClientCapabilitiesDTO{
		Platform:       "macos",
		PermissionMode: protocol.ClientPermissionTiered,
		ClipboardRead:  true,
		ClipboardWrite: true, // stale snapshot claims enabled, live presence has false!
		OpenResource:   true,
	}
	execCtx := agent.ExecutionContext{
		UserID:             u.ID,
		BotID:              bot.ID,
		AllowClientTools:   true,
		ClientInstanceID:   "mac-p12",
		ClientOnline:       true,
		ClientCapabilities: staleCaps,
	}

	// 1. InspectTool MUST return Found=false for disabled clipboard_write and open_resource.
	if insp := prov.InspectTool(ctx, execCtx, llm.ToolCall{ID: "c1", Name: "clipboard_write", Arguments: json.RawMessage(`{"text":"hi"}`)}); insp.Found || insp.RequiresApproval {
		t.Fatalf("expected InspectTool to skip disabled clipboard_write, got %+v", insp)
	}
	if insp := prov.InspectTool(ctx, execCtx, llm.ToolCall{ID: "c2", Name: "open_resource", Arguments: json.RawMessage(`{"action":"url","target":"https://example.com"}`)}); insp.Found || insp.RequiresApproval {
		t.Fatalf("expected InspectTool to skip disabled open_resource, got %+v", insp)
	}
	// Enabled clipboard_read MUST still be found.
	if insp := prov.InspectTool(ctx, execCtx, llm.ToolCall{ID: "c3", Name: "clipboard_read"}); !insp.Found {
		t.Fatalf("expected enabled clipboard_read to be found in InspectTool")
	}

	// 2. Execute MUST block disabled clipboard_write with IsError=true and 0 WS frames dispatched.
	execRes, err := prov.Execute(ctx, execCtx, llm.ToolCall{ID: "c4", Name: "clipboard_write", Arguments: json.RawMessage(`{"text":"hi"}`)})
	if err != nil || !execRes.IsError || !strings.Contains(execRes.Content, "disabled") {
		t.Fatalf("expected Execute to block disabled clipboard_write, res=%+v err=%v", execRes, err)
	}

	// 3. ExecuteApprovedClientTool MUST block disabled clipboard_write with IsError=true and 0 WS frames dispatched.
	apprRes, err := prov.ExecuteApprovedClientTool(ctx, store.ToolApproval{
		ID:               uuid.NewString(),
		UserID:           u.ID,
		BotID:            bot.ID,
		ToolName:         "clipboard_write",
		ToolCallID:       "c5",
		ClientInstanceID: "mac-p12",
	}, json.RawMessage(`{"text":"hi"}`), nil)
	if err != nil || !apprRes.IsError || !strings.Contains(apprRes.Content, "disabled") {
		t.Fatalf("expected ExecuteApprovedClientTool to block disabled tool, res=%+v err=%v", apprRes, err)
	}

	time.Sleep(40 * time.Millisecond)
	if wsInvokes.Load() != 0 {
		t.Fatalf("expected ZERO WS tool_invoke frames for disabled tools, got %d", wsInvokes.Load())
	}
}

// TestMultiReplicaPresenceCASReconnectDoesNotDeleteNewerNode verifies P2-1:
// when a device flash-reconnects from Replica A to Replica B, Replica A's disconnect
// uses CompareAndDeleteKV and MUST NOT delete Replica B's newer Presence record.
func TestMultiReplicaPresenceCASReconnectDoesNotDeleteNewerNode(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	hubA := NewHub(authSvc, bus, cache, HubOptions{NodeID: "replica-A"})
	hubB := NewHub(authSvc, bus, cache, HubOptions{NodeID: "replica-B"})
	defer hubA.Shutdown(context.Background())
	defer hubB.Shutdown(context.Background())

	muxA := http.NewServeMux()
	hubA.RegisterRoutes(muxA)
	srvA := httptest.NewServer(muxA)
	defer srvA.Close()

	muxB := http.NewServeMux()
	hubB.RegisterRoutes(muxB)
	srvB := httptest.NewServer(muxB)
	defer srvB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Connect to Replica A first.
	connA, _, err := websocket.Dial(ctx, wsURL(srvA.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"mac-roam"},
		},
	})
	if err != nil {
		t.Fatalf("dial A: %v", err)
	}
	_ = sendHelloAndReadAck(t, ctx, connA, protocol.ClientCapabilitiesDTO{Platform: "macos", ClipboardRead: true})

	// 2. Reconnect same device to Replica B BEFORE Replica A disconnects.
	connB, _, err := websocket.Dial(ctx, wsURL(srvB.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"mac-roam"},
		},
	})
	if err != nil {
		t.Fatalf("dial B: %v", err)
	}
	defer connB.Close(websocket.StatusNormalClosure, "done")
	_ = sendHelloAndReadAck(t, ctx, connB, protocol.ClientCapabilitiesDTO{Platform: "macos", ClipboardRead: true, OpenResource: true})

	// 3. Now close Replica A's stale connection and wait for Replica A's unregisterConn to finish.
	_ = connA.Close(websocket.StatusGoingAway, "roamed")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		hubA.mu.RLock()
		_, stillOnA := hubA.conns[connMapKey(u.ID, "mac-roam")]
		hubA.mu.RUnlock()
		if !stillOnA {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 4. Shared StateCache Presence MUST still point to Replica B!
	rec, err := hubA.GetPresence(ctx, u.ID, "mac-roam")
	if err != nil || rec == nil {
		t.Fatalf("expected Replica B presence to survive Replica A disconnect, rec=%v err=%v", rec, err)
	}
	if rec.NodeID != "replica-B" || !rec.Capabilities.OpenResource {
		t.Fatalf("expected Replica B presence record intact, got %+v", rec)
	}
}

// TestCapabilitiesUpdateAllFalseAndBrokerCancelCleansRemoteCalls verifies P2-5.
func TestCapabilitiesUpdateAllFalseAndBrokerCancelCleansRemoteCalls(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, u, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-p25"})
	defer hub.Shutdown(context.Background())

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"mac-p25"},
		},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	_ = sendHelloAndReadAck(t, ctx, conn, protocol.ClientCapabilitiesDTO{
		Platform:       "macos",
		ScreenCapture:  true,
		ClipboardRead:  true,
		ClipboardWrite: true,
		OpenResource:   true,
	})

	// Send flat JSON capabilities_update turning EVERY toggle false (all zero booleans!).
	allFalseRaw := json.RawMessage(`{"platform":"macos","permission_mode":"tiered","screen_capture":false,"clipboard_read":false,"clipboard_write":false,"open_resource":false}`)
	updEnv, _ := json.Marshal(protocol.WSClientEnvelope{
		Type:    protocol.WSMsgCapabilitiesUpdate,
		Payload: allFalseRaw,
	})
	if err := conn.Write(ctx, websocket.MessageText, updEnv); err != nil {
		t.Fatalf("write all-false capabilities_update: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := hub.GetPresence(ctx, u.ID, "mac-p25")
		if rec != nil && !rec.Capabilities.ScreenCapture && !rec.Capabilities.ClipboardRead && !rec.Capabilities.ClipboardWrite && !rec.Capabilities.OpenResource {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	rec, err := hub.GetPresence(ctx, u.ID, "mac-p25")
	if err != nil || rec == nil {
		t.Fatalf("GetPresence failed: rec=%v err=%v", rec, err)
	}
	if rec.Capabilities.ScreenCapture || rec.Capabilities.ClipboardRead || rec.Capabilities.ClipboardWrite || rec.Capabilities.OpenResource {
		t.Fatalf("expected all-false capabilities persisted, got %+v", rec.Capabilities)
	}

	// Verify broker cancel removes remoteCalls entry cleanly.
	hub.mu.RLock()
	cc := hub.conns[connMapKey(u.ID, "mac-p25")]
	hub.mu.RUnlock()
	if cc == nil {
		t.Fatalf("expected registered clientConn")
	}
	cc.mu.Lock()
	cc.remoteCalls["call-leak-check"] = struct{}{}
	cc.mu.Unlock()

	cancelCmdRaw, _ := json.Marshal(brokerCommand{
		Kind: "cancel",
		Cancel: &protocol.WSToolCancelPayload{
			CallID: "call-leak-check",
			Reason: "user_stopped",
		},
	})
	hub.handleBrokerCommand(ctx, cc, cancelCmdRaw)

	cc.mu.Lock()
	_, stillPresent := cc.remoteCalls["call-leak-check"]
	cc.mu.Unlock()
	if stillPresent {
		t.Fatalf("expected broker cancel to delete remoteCalls entry")
	}
}

// TestWSOriginCheckAndBoundedCloseOnReplaceAndShutdown verifies P2-6 (WS Origin validation)
// and P2-7 (non-blocking bounded close when replacing or shutting down stalled peers).
func TestWSOriginCheckAndBoundedCloseOnReplaceAndShutdown(t *testing.T) {
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	defer bus.Close()
	defer cache.Close()

	authSvc, _, tok := newTestAuthAndUser(t, st, bus, cache, protocol.UserStatusActive)
	hub := NewHub(authSvc, bus, cache, HubOptions{NodeID: "node-p26-p27"})

	mux := http.NewServeMux()
	hub.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// P2-6: Cross-origin browser CSWSH attempt MUST be rejected with 403 Forbidden.
	_, resp, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"mac-origin"},
			"Origin":                             []string{"https://evil.example.com"},
		},
	})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin WS upgrade, err=%v resp=%v", err, resp)
	}

	// P2-6: Same-origin Origin header succeeds.
	stalledConn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"mac-origin"},
			"Origin":                             []string{srv.URL},
		},
	})
	if err != nil {
		t.Fatalf("expected same-origin WS upgrade to succeed: %v", err)
	}
	defer stalledConn.CloseNow()
	_ = sendHelloAndReadAck(t, ctx, stalledConn, protocol.ClientCapabilitiesDTO{Platform: "macos"})
	// Intentionally stop reading from stalledConn to simulate a half-open / unresponsive peer.

	// P2-7: Replacing stalledConn with a new connection MUST complete hello_ack rapidly (< 1.5s, not 5s).
	replaceStart := time.Now()
	newConn, _, err := websocket.Dial(ctx, wsURL(srv.URL)+"/v1/client-tools/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":                      []string{"Bearer " + tok},
			protocol.HeaderFairyClientInstanceID: []string{"mac-origin"},
		},
	})
	if err != nil {
		t.Fatalf("replacement WS dial failed: %v", err)
	}
	defer newConn.CloseNow()
	_ = sendHelloAndReadAck(t, ctx, newConn, protocol.ClientCapabilitiesDTO{Platform: "macos"})
	if elapsed := time.Since(replaceStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("replacing stalled peer took too long (%v); expected async bounded close", elapsed)
	}

	// P2-7: Hub.Shutdown with an unresponsive/stalled peer MUST finish within bounded timeout (< 1.5s).
	shutdownStart := time.Now()
	hub.Shutdown(context.Background())
	if elapsed := time.Since(shutdownStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("Hub.Shutdown with stalled peer took too long (%v); expected bounded concurrent close", elapsed)
	}
}
