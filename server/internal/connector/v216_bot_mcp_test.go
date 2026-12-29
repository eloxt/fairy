package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func newMockBotMCPServer(t *testing.T, readToolName, writeToolName string, writeCalls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-bot-mcp")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}}}}`, rpc.ID)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"tools":[{"name":%q,"description":"Read tool","annotations":{"readOnlyHint":true}},{"name":%q,"description":"Write tool","annotations":{"readOnlyHint":false}}]}}`, rpc.ID, readToolName, writeToolName)
		case "tools/call":
			if rpc.Params.Name == writeToolName && writeCalls != nil {
				writeCalls.Add(1)
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"content":[{"type":"text","text":"ok:%s"}]}}`, rpc.ID, rpc.Params.Name)
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	}))
}

func TestV216_BotExclusiveMCP_IsolationQuotaPolicyAndCascadeDelete(t *testing.T) {
	ctx := context.Background()
	svc, st, _, _ := newTestConnectorService(t, nil)
	user, botA := seedActiveUserAndBot(t, st, "v216-bot-mcp@fairy.test")
	botB, err := st.CreateBot(ctx, store.Bot{
		UserID: user.ID,
		Name:   "助手 B",
	})
	if err != nil {
		t.Fatalf("create botB: %v", err)
	}
	otherUser, otherBot := seedActiveUserAndBot(t, st, "v216-other@fairy.test")

	var botAWriteCalls atomic.Int32
	srvA := newMockBotMCPServer(t, "bot_a_read", "bot_a_write", &botAWriteCalls)
	defer srvA.Close()
	srvPersonal := newMockBotMCPServer(t, "personal_read", "personal_write", nil)
	defer srvPersonal.Close()

	// Set personal policy max_per_user = 2 so we can test unified quota across user + bot scopes.
	if _, err := svc.UpdatePersonalMCPPolicy(ctx, protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: true,
		MaxPerUser:       2,
	}); err != nil {
		t.Fatalf("UpdatePersonalMCPPolicy: %v", err)
	}

	// 1. Create 1 personal MCP + 1 bot-exclusive MCP (total 2 / 2).
	personalMCP, err := svc.CreateUserMCPServer(ctx, user.ID, protocol.CreateMCPServerRequest{
		Name:           "全局个人连接",
		EndpointURL:    srvPersonal.URL,
		Transport:      protocol.MCPTransportStreamableHTTP,
		AuthType:       protocol.MCPAuthNone,
		AllowPrivateIP: true,
		ForceReadOnly:  true, // personal & bot scopes MUST force ForceReadOnly=false
	})
	if err != nil {
		t.Fatalf("CreateUserMCPServer: %v", err)
	}
	if personalMCP.ForceReadOnly {
		t.Fatalf("expected ForceReadOnly=false for personal MCP")
	}
	if resp, err := svc.TestUserMCPServer(ctx, user.ID, personalMCP.ID); err != nil || !resp.OK || resp.ToolCount != 2 {
		t.Fatalf("TestUserMCPServer failed: resp=%+v err=%v", resp, err)
	}

	botAMCP, err := svc.CreateBotMCPServer(ctx, user.ID, botA.ID, protocol.CreateMCPServerRequest{
		Name:           "助手 A 专属连接",
		EndpointURL:    srvA.URL,
		Transport:      protocol.MCPTransportStreamableHTTP,
		AuthType:       protocol.MCPAuthNone,
		AllowPrivateIP: true,
		ForceReadOnly:  true, // MUST be normalized to false
	})
	if err != nil {
		t.Fatalf("CreateBotMCPServer: %v", err)
	}
	if botAMCP.Scope != protocol.MCPScopeBot || botAMCP.BotID == nil || *botAMCP.BotID != botA.ID || botAMCP.ForceReadOnly {
		t.Fatalf("unexpected botAMCP metadata: %+v", botAMCP)
	}
	if resp, err := svc.TestBotMCPServer(ctx, user.ID, botA.ID, botAMCP.ID); err != nil || !resp.OK || resp.ToolCount != 2 {
		t.Fatalf("TestBotMCPServer failed: resp=%+v err=%v", resp, err)
	}

	// 2. Unified quota check: 3rd creation (either user or bot scope) MUST fail with 400.
	_, err = svc.CreateBotMCPServer(ctx, user.ID, botB.ID, protocol.CreateMCPServerRequest{
		Name:           "超额连接",
		EndpointURL:    srvA.URL,
		Transport:      protocol.MCPTransportStreamableHTTP,
		AuthType:       protocol.MCPAuthNone,
		AllowPrivateIP: true,
	})
	var appErr *httpx.AppError
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("expected 400 quota exceeded on 3rd MCP server, got %v", err)
	}

	// Overview must report TotalPersonalMCPCount == 2 while PersonalMCPServers only contains scope='user'.
	ov, err := svc.GetUserConnectionsOverview(ctx, user.ID)
	if err != nil {
		t.Fatalf("GetUserConnectionsOverview: %v", err)
	}
	if ov.TotalPersonalMCPCount != 2 || len(ov.PersonalMCPServers) != 1 {
		t.Fatalf("expected TotalPersonalMCPCount=2 and len(PersonalMCPServers)=1, got total=%d len=%d", ov.TotalPersonalMCPCount, len(ov.PersonalMCPServers))
	}

	// 3. Cross-bot & cross-user & user-endpoint ownership isolation (strictly 404).
	if _, err := svc.UpdateBotMCPServer(ctx, user.ID, botB.ID, botAMCP.ID, protocol.UpdateMCPServerRequest{}); !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusNotFound {
		t.Fatalf("cross-bot UpdateBotMCPServer must 404, got %v", err)
	}
	if _, err := svc.TestBotMCPServer(ctx, otherUser.ID, otherBot.ID, botAMCP.ID); !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusNotFound {
		t.Fatalf("cross-user TestBotMCPServer must 404, got %v", err)
	}
	if err := svc.DeleteUserMCPServer(ctx, user.ID, botAMCP.ID); !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusNotFound {
		t.Fatalf("user-scope DeleteUserMCPServer must NOT delete bot-scope server, got %v", err)
	}

	// 4. ToolProvider visibility: Bot A sees personal + botA MCP; Bot B sees ONLY personal MCP!
	tp := svc.NewToolProvider()
	defsA := tp.Definitions(ctx, agent.ExecutionContext{UserID: user.ID, BotID: botA.ID})
	defsB := tp.Definitions(ctx, agent.ExecutionContext{UserID: user.ID, BotID: botB.ID})

	hasSub := func(defs []llm.ToolDefinition, sub string) bool {
		for _, d := range defs {
			if strings.Contains(d.Name, sub) {
				return true
			}
		}
		return false
	}
	if !hasSub(defsA, "personal_read") || !hasSub(defsA, "bot_a_read") || !hasSub(defsA, "bot_a_write") {
		t.Fatalf("Bot A expected personal + bot_a tools, got %+v", defsA)
	}
	if !hasSub(defsB, "personal_read") || hasSub(defsB, "bot_a_read") || hasSub(defsB, "bot_a_write") {
		t.Fatalf("Bot B must see personal tools ONLY and NEVER bot_a tools, got %+v", defsB)
	}

	// 5. ExecuteApprovedTool enforces strict (OwnerUserID, BotID) check for scope='bot'.
	var botAWriteToolName string
	for _, d := range defsA {
		if strings.Contains(d.Name, "bot_a_write") {
			botAWriteToolName = d.Name
			break
		}
	}
	_, _, crossIsErr, err := svc.ExecuteApprovedTool(
		ctx,
		user.ID,
		botB.ID,
		protocol.MCPSourceKey(botAMCP.ID),
		botAWriteToolName,
		json.RawMessage(`{}`),
		"ap-cross-bot",
	)
	if err == nil && !crossIsErr {
		t.Fatalf("ExecuteApprovedTool for Bot B against Bot A exclusive MCP must fail")
	}
	if botAWriteCalls.Load() != 0 {
		t.Fatalf("cross-bot ExecuteApprovedTool must not hit upstream, got %d calls", botAWriteCalls.Load())
	}

	// Valid Bot A execution succeeds.
	resText, _, isErr, err := svc.ExecuteApprovedTool(
		ctx,
		user.ID,
		botA.ID,
		protocol.MCPSourceKey(botAMCP.ID),
		botAWriteToolName,
		json.RawMessage(`{}`),
		"ap-bot-a",
	)
	if err != nil || isErr || botAWriteCalls.Load() != 1 || !strings.Contains(resText, "ok:bot_a_write") {
		t.Fatalf("valid Bot A ExecuteApprovedTool failed: res=%q isErr=%v err=%v calls=%d", resText, isErr, err, botAWriteCalls.Load())
	}

	// 6. Admin turning off allow_personal_mcp hides bot-exclusive MCP & rejects new writes with 403.
	if _, err := svc.UpdatePersonalMCPPolicy(ctx, protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: false,
		MaxPerUser:       2,
	}); err != nil {
		t.Fatalf("disable personal policy: %v", err)
	}
	defsADisabled := tp.Definitions(ctx, agent.ExecutionContext{UserID: user.ID, BotID: botA.ID})
	if hasSub(defsADisabled, "bot_a_read") || hasSub(defsADisabled, "personal_read") {
		t.Fatalf("disabling allow_personal_mcp must hide both personal & bot MCP tools, got %+v", defsADisabled)
	}
	if _, err := svc.CreateBotMCPServer(ctx, user.ID, botA.ID, protocol.CreateMCPServerRequest{
		Name:        "被策略禁止",
		EndpointURL: srvA.URL,
	}); !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 when allow_personal_mcp=false, got %v", err)
	}

	// Re-enable policy, then test DeleteBotIsolated cascades deletion of bot-exclusive MCP & frees quota.
	if _, err := svc.UpdatePersonalMCPPolicy(ctx, protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: true,
		MaxPerUser:       2,
	}); err != nil {
		t.Fatalf("re-enable policy: %v", err)
	}
	if err := st.DeleteBotIsolated(ctx, user.ID, botA.ID); err != nil {
		t.Fatalf("DeleteBotIsolated: %v", err)
	}
	remainingBotA, err := st.ListBotMCPServers(ctx, user.ID, botA.ID)
	if err != nil || len(remainingBotA) != 0 {
		t.Fatalf("expected 0 botA MCP servers after DeleteBotIsolated, got %+v err=%v", remainingBotA, err)
	}
	countAfter, err := st.CountUserMCPServers(ctx, user.ID)
	if err != nil || countAfter != 1 {
		t.Fatalf("expected CountUserMCPServers=1 after DeleteBotIsolated, got %d err=%v", countAfter, err)
	}
}

func TestV216_R1Hardening_PrivateIPCredentialGuardQuotaTOCTOUOAuthRejectAndDisableCancel(t *testing.T) {
	ctx := context.Background()
	svc, st, bus, _ := newTestConnectorService(t, nil)
	user, botA := seedActiveUserAndBot(t, st, "v216-r1-sec@fairy.test")

	if _, err := svc.UpdatePersonalMCPPolicy(ctx, protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: true,
		MaxPerUser:       10,
	}); err != nil {
		t.Fatalf("UpdatePersonalMCPPolicy: %v", err)
	}

	// Subscribe to realtime user events to verify P2-9 BotID propagation.
	sub, err := bus.Subscribe(ctx, realtime.UserEventsChannel(user.ID))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer func() { _ = sub.Close() }()
	evCh := sub.Messages()

	// P2-8: Static MCP rejects MCPAuthOAuth across Create / Update / TestConfig.
	var appErr *httpx.AppError
	if _, err := svc.CreateBotMCPServer(ctx, user.ID, botA.ID, protocol.CreateMCPServerRequest{
		Name:        "Bad OAuth",
		EndpointURL: "https://example.com/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		AuthType:    protocol.MCPAuthOAuth,
	}); !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("P2-8: CreateBotMCPServer with MCPAuthOAuth must return 400, got %v", err)
	}
	if _, err := svc.TestBotMCPServerConfig(ctx, user.ID, botA.ID, protocol.TestMCPServerRequest{
		EndpointURL: "https://example.com/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		AuthType:    protocol.MCPAuthOAuth,
	}); !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("P2-8: TestBotMCPServerConfig with MCPAuthOAuth must return 400, got %v", err)
	}

	// Create a public bot MCP with saved Bearer credential (AllowPrivateIP=false).
	created, err := svc.CreateBotMCPServer(ctx, user.ID, botA.ID, protocol.CreateMCPServerRequest{
		Name:           "Public Sec MCP",
		EndpointURL:    "https://example.com/mcp",
		Transport:      protocol.MCPTransportStreamableHTTP,
		AllowPrivateIP: false,
		AuthType:       protocol.MCPAuthBearer,
		AuthSecret:     "top-secret-token-1",
	})
	if err != nil {
		t.Fatalf("CreateBotMCPServer: %v", err)
	}

	// P2-9: Verify CreateBotMCPServer published ConnectionUpdatedEventData with BotID == botA.ID.
	select {
	case rawEv := <-evCh:
		var env struct {
			Event string                              `json:"event"`
			Data  protocol.ConnectionUpdatedEventData `json:"data"`
		}
		if err := json.Unmarshal(rawEv, &env); err != nil {
			t.Fatalf("unmarshal event: %v", err)
		}
		if env.Event != string(protocol.UserEventConnectionUpdated) || env.Data.BotID != botA.ID {
			t.Fatalf("P2-9: expected connection_updated with BotID=%s, got %+v", botA.ID, env)
		}
	case <-time.After(time.Second):
		t.Fatalf("P2-9: timed out waiting for connection_updated event")
	}

	// P2-8: UpdateBotMCPServer rejects MCPAuthOAuth.
	oauthType := protocol.MCPAuthOAuth
	if _, err := svc.UpdateBotMCPServer(ctx, user.ID, botA.ID, created.ID, protocol.UpdateMCPServerRequest{
		AuthType: &oauthType,
	}); !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("P2-8: UpdateBotMCPServer with MCPAuthOAuth must return 400, got %v", err)
	}

	// P2-6: Escalating allow_private_ip false -> true without supplying new credentials must be rejected
	// in both UpdateBotMCPServer and TestBotMCPServerConfig.
	allowPriv := true
	if _, err := svc.UpdateBotMCPServer(ctx, user.ID, botA.ID, created.ID, protocol.UpdateMCPServerRequest{
		AllowPrivateIP: &allowPriv,
	}); !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("P2-6: UpdateBotMCPServer allow_private_ip false->true without new secret must 400, got %v", err)
	}
	if _, err := svc.TestBotMCPServerConfig(ctx, user.ID, botA.ID, protocol.TestMCPServerRequest{
		ServerID:       created.ID,
		EndpointURL:    "https://example.com/mcp",
		Transport:      protocol.MCPTransportStreamableHTTP,
		AllowPrivateIP: true,
		AuthType:       protocol.MCPAuthBearer,
	}); !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("P2-6: TestBotMCPServerConfig allow_private_ip false->true without new secret must 400, got %v", err)
	}
	// Providing a new credential alongside allow_private_ip=true succeeds.
	newSecret := "top-secret-token-2"
	if _, err := svc.UpdateBotMCPServer(ctx, user.ID, botA.ID, created.ID, protocol.UpdateMCPServerRequest{
		AllowPrivateIP: &allowPriv,
		AuthSecret:     &newSecret,
	}); err != nil {
		t.Fatalf("P2-6: UpdateBotMCPServer allow_private_ip false->true WITH new secret must succeed, got %v", err)
	}

	// P2-10: Disabling MCP via PATCH cancels pending tool approvals for that source_key.
	pendingAp, err := st.CreateToolApproval(ctx, store.ToolApproval{
		ID:        "ap-disable-1",
		UserID:    user.ID,
		BotID:     botA.ID,
		MessageID: "msg-ap-1",
		ToolName:  "ext_write",
		Source:    protocol.ToolApprovalSourceChat,
		SourceKey: protocol.MCPSourceKey(created.ID),
		Status:    protocol.ToolApprovalPending,
		ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval: %v", err)
	}
	disabled := false
	if _, err := svc.UpdateBotMCPServer(ctx, user.ID, botA.ID, created.ID, protocol.UpdateMCPServerRequest{
		IsEnabled: &disabled,
	}); err != nil {
		t.Fatalf("disable bot MCP: %v", err)
	}
	gotAp, err := st.GetToolApprovalByID(ctx, user.ID, pendingAp.ID)
	if err != nil || gotAp.Status != protocol.ToolApprovalCanceled {
		t.Fatalf("P2-10: expected pending approval canceled on PATCH disable, got status=%s err=%v", gotAp.Status, err)
	}

	// P2-7: Concurrent CreateUserMCPServer + CreateBotMCPServer respects MaxPerUser quota without TOCTOU overflow.
	user2, bot2 := seedActiveUserAndBot(t, st, "v216-quota-race@fairy.test")
	if _, err := svc.UpdatePersonalMCPPolicy(ctx, protocol.PersonalMCPPolicyDTO{
		AllowPersonalMCP: true,
		MaxPerUser:       3,
	}); err != nil {
		t.Fatalf("set MaxPerUser=3: %v", err)
	}
	var wg sync.WaitGroup
	var okCount atomic.Int32
	for i := 0; i < 12; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := protocol.CreateMCPServerRequest{
				Name:        fmt.Sprintf("Concurrent-%d", idx),
				EndpointURL: "https://example.com/mcp",
				Transport:   protocol.MCPTransportStreamableHTTP,
				AuthType:    protocol.MCPAuthNone,
			}
			var cErr error
			if idx%2 == 0 {
				_, cErr = svc.CreateBotMCPServer(ctx, user2.ID, bot2.ID, req)
			} else {
				_, cErr = svc.CreateUserMCPServer(ctx, user2.ID, req)
			}
			if cErr == nil {
				okCount.Add(1)
			}
		}()
	}
	wg.Wait()
	finalCount, err := st.CountUserMCPServers(ctx, user2.ID)
	if err != nil {
		t.Fatalf("CountUserMCPServers: %v", err)
	}
	if okCount.Load() != 3 || finalCount != 3 {
		t.Fatalf("P2-7: expected exactly 3 creations under MaxPerUser=3, got ok=%d count=%d", okCount.Load(), finalCount)
	}
}
