package store

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestMemoryStore_V22OAuthMCPAndApprovalCAS(t *testing.T) {
	st := NewMemoryStore()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Dynamic OAuth connector app + state single-use consumption (15m TTL + nonce) + per-user tools + cascade delete.
	app, err := st.CreateOAuthConnectorApp(ctx, OAuthConnectorApp{
		Name:           "团队文档",
		Icon:           "book",
		Color:          "sky",
		MCPEndpointURL: "https://mcp.example.com/mcp",
		AllowPrivateIP: true,
		ConfigMode:     protocol.OAuthConfigModeAuto,
		IsEnabled:      true,
	})
	if err != nil {
		t.Fatalf("CreateOAuthConnectorApp: %v", err)
	}
	_, err = st.CreateOAuthState(ctx, OAuthState{
		StateHash:        "hash-1",
		UserID:           "u1",
		AppID:            app.ID,
		RedirectURI:      "https://fairy.example.com/v1/oauth/callback",
		TokenEndpoint:    "https://auth.example.com/token",
		ClientID:         "cid-1",
		ClientAuthMethod: "none",
		CodeVerifierEnc:  "enc:v1:pkce",
		Nonce:            "nonce-1",
		Scopes:           []string{"read", "write"},
		ExpiresAt:        now.Add(15 * time.Minute),
		CreatedAt:        now,
	})
	if err != nil {
		t.Fatalf("CreateOAuthState: %v", err)
	}
	consumed, err := st.ConsumeOAuthState(ctx, "hash-1", now.Add(time.Minute))
	if err != nil || consumed.AppID != app.ID || consumed.Nonce != "nonce-1" || len(consumed.Scopes) != 2 {
		t.Fatalf("ConsumeOAuthState: err=%v state=%+v", err, consumed)
	}
	if _, err := st.ConsumeOAuthState(ctx, "hash-1", now.Add(2*time.Minute)); err == nil {
		t.Fatal("expected error on second consume of single-use state")
	}

	// Per-user OAuth connection & tools snapshot + cascade delete.
	_, err = st.UpsertUserOAuthConnection(ctx, UserOAuthConnection{
		UserID:         "u1",
		AppID:          app.ID,
		AccessTokenEnc: "enc:v1:tok",
		Status:         protocol.OAuthStatusConnected,
	})
	if err != nil {
		t.Fatalf("UpsertUserOAuthConnection: %v", err)
	}
	updatedConn, err := st.UpdateUserOAuthConnectionTools(ctx, "u1", app.ID, []protocol.MCPToolMeta{{Name: "list_docs"}}, true, now, "")
	if err != nil || updatedConn.ToolCount != 1 || !updatedConn.ToolsTruncated {
		t.Fatalf("UpdateUserOAuthConnectionTools: err=%v conn=%+v", err, updatedConn)
	}
	_, _ = st.UpsertBotConnectorOverride(ctx, BotConnectorOverride{
		BotID:     "b1",
		UserID:    "u1",
		SourceKey: protocol.OAuthAppSourceKey(app.ID),
		IsEnabled: false,
	})
	affected, err := st.DeleteOAuthConnectorApp(ctx, app.ID)
	if err != nil || len(affected) != 1 || affected[0] != "u1" {
		t.Fatalf("DeleteOAuthConnectorApp: affected=%v err=%v", affected, err)
	}
	if _, err := st.GetUserOAuthConnection(ctx, "u1", app.ID); err == nil {
		t.Fatal("expected cascade deletion of user OAuth connection")
	}
	if ovs, _ := st.ListBotConnectorOverrides(ctx, "u1", "b1"); len(ovs) != 0 {
		t.Fatalf("expected cascade deletion of bot overrides, got %+v", ovs)
	}

	// ToolApproval CAS + UIMeta connector_icon/connector_color passthrough.
	app1ID := uuid.NewString()
	createdApproval, err := st.CreateToolApproval(ctx, ToolApproval{
		ID:           app1ID,
		OperationID:  uuid.NewString(),
		UserID:       "u1",
		BotID:        "b1",
		MessageID:    "m1",
		Source:       protocol.ToolApprovalSourceChat,
		SourceKey:    protocol.OAuthAppSourceKey(app.ID),
		ServiceLabel: "团队文档",
		ToolCallID:   "tc1",
		ToolName:     "oauth_12345678_create_page",
		HumanTitle:   "在团队文档中创建页面",
		RiskLevel:    protocol.ToolApprovalRiskWrite,
		ArgumentsEnc: "enc:v1:abc",
		UIMeta:       map[string]any{"connector_icon": "book", "connector_color": "sky"},
		Status:       protocol.ToolApprovalPending,
		ExpiresAt:    now.Add(15 * time.Minute),
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil {
		t.Fatalf("CreateToolApproval: %v", err)
	}
	dto := createdApproval.ToDTO()
	if dto.Icon != "book" || dto.Color != "sky" {
		t.Fatalf("expected connector icon/color in ToolApprovalDTO, got icon=%q color=%q", dto.Icon, dto.Color)
	}

	claimedRow, ok, err := st.ClaimToolApprovalForExecution(ctx, "u1", app1ID, nil, now.Add(time.Minute))
	if err != nil || !ok || claimedRow.Status != protocol.ToolApprovalExecuting {
		t.Fatalf("first claim failed: ok=%v err=%v row=%+v", ok, err, claimedRow)
	}
	secondRow, ok2, err := st.ClaimToolApprovalForExecution(ctx, "u1", app1ID, nil, now.Add(2*time.Minute))
	if err != nil || ok2 || secondRow.Status != protocol.ToolApprovalExecuting {
		t.Fatalf("second claim should return claimed=false: ok=%v err=%v row=%+v", ok2, err, secondRow)
	}

	// Expired pending card transitions to expired on claim attempt.
	app2ID := uuid.NewString()
	_, _ = st.CreateToolApproval(ctx, ToolApproval{
		ID:           app2ID,
		OperationID:  uuid.NewString(),
		UserID:       "u1",
		BotID:        "b1",
		MessageID:    "m2",
		Source:       protocol.ToolApprovalSourceChat,
		SourceKey:    "oauth:google_calendar",
		ServiceLabel: "Google 日历",
		ToolCallID:   "tc2",
		ToolName:     "google_calendar_delete_event",
		HumanTitle:   "删除日程",
		RiskLevel:    protocol.ToolApprovalRiskDestructive,
		ArgumentsEnc: "enc:v1:def",
		Status:       protocol.ToolApprovalPending,
		ExpiresAt:    now.Add(15 * time.Minute),
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	expRow, ok3, err := st.ClaimToolApprovalForExecution(ctx, "u1", app2ID, nil, now.Add(20*time.Minute))
	if err != nil || ok3 || expRow.Status != protocol.ToolApprovalExpired {
		t.Fatalf("expired claim should transition to expired: ok=%v err=%v row=%+v", ok3, err, expRow)
	}
}
