package app_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/email"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV43EmailPhase1_HTTPAndApprovalRememberBlocked(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()

	// Self-signed TLS cert for local mock dialer hook.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "mail.e2e.test"},
		DNSNames:     []string{"mail.e2e.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	pool := x509.NewCertPool()
	certObj, _ := x509.ParseCertificate(der)
	pool.AddCert(certObj)

	cfg := config.Config{
		Mode:                   "single",
		Env:                    "dev",
		JWTSecret:              "e2e-test-secret-key-at-least-32-chars",
		AccessTokenTTL:         time.Hour,
		RefreshTokenTTL:        24 * time.Hour,
		BootstrapAdminEmail:    "admin@fairy.test",
		BootstrapAdminPassword: "Password123!",
		BootstrapAdminNickname: "Admin",
	}
	application, err := app.NewWithOptions(cfg, st, bus, cache, app.Options{
		EmailDialerHooks: &email.DialerHooks{
			TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool},
			DialTCP: func(ctx context.Context, host string, port int, opts ssrfguard.TCPDialOptions) (net.Conn, string, error) {
				return nil, "", context.DeadlineExceeded
			},
		},
	})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := application.Bootstrap(ctx); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	ts := httptest.NewServer(application.Handler())
	defer ts.Close()

	// Login as bootstrap admin.
	loginBody, _ := json.Marshal(map[string]string{
		"email":    "admin@fairy.test",
		"password": "Password123!",
	})
	resp, err := http.Post(ts.URL+"/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: err=%v status=%v", err, resp)
	}
	var loginRes struct {
		Data struct {
			AccessToken string `json:"access_token"`
			User        struct {
				ID string `json:"id"`
			} `json:"user"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&loginRes)
	_ = resp.Body.Close()
	token := loginRes.Data.AccessToken
	userID := loginRes.Data.User.ID

	doReq := func(method, path string, body any) (*http.Response, []byte) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer r.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		return r, buf.Bytes()
	}

	// 1. GET /v1/connections/email-presets returns 14 presets (13 providers + custom).
	rPresets, bPresets := doReq("GET", "/v1/connections/email-presets", nil)
	if rPresets.StatusCode != http.StatusOK {
		t.Fatalf("GET presets failed: %d %s", rPresets.StatusCode, string(bPresets))
	}
	var presetsEnv struct {
		Data protocol.ListEmailPresetsResponse `json:"data"`
	}
	_ = json.Unmarshal(bPresets, &presetsEnv)
	if len(presetsEnv.Data.Presets) != 14 {
		t.Fatalf("expected 14 presets, got %d", len(presetsEnv.Data.Presets))
	}

	// 2. POST /v1/connections/email-accounts (with skip_test=true for HTTP wiring check).
	rCreate, bCreate := doReq("POST", "/v1/connections/email-accounts", protocol.CreateEmailAccountRequest{
		ProviderPreset: "gmail",
		DisplayName:    "Admin Gmail",
		EmailAddress:   "admin@gmail.com",
		Password:       "app-pass-1234",
		SkipTest:       true,
	})
	if rCreate.StatusCode != http.StatusCreated {
		t.Fatalf("POST email-accounts failed: %d %s", rCreate.StatusCode, string(bCreate))
	}
	if strings.Contains(string(bCreate), "app-pass-1234") {
		t.Fatalf("POST response leaked password: %s", string(bCreate))
	}
	var createdEnv struct {
		Data protocol.EmailAccountDTO `json:"data"`
	}
	_ = json.Unmarshal(bCreate, &createdEnv)
	acctID := createdEnv.Data.ID

	// 3. GET /v1/connections overview includes email_accounts!
	rConn, bConn := doReq("GET", "/v1/connections", nil)
	if rConn.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/connections failed: %d %s", rConn.StatusCode, string(bConn))
	}
	var connEnv struct {
		Data protocol.ConnectionsOverviewResponse `json:"data"`
	}
	_ = json.Unmarshal(bConn, &connEnv)
	if len(connEnv.Data.EmailAccounts) != 1 || connEnv.Data.EmailAccounts[0].ID != acctID {
		t.Fatalf("expected 1 email account in /v1/connections, got %+v", connEnv.Data.EmailAccounts)
	}

	// 4. Verify ToolApprovalDTO for email_send explicitly serializes "allow_remember_for_turn":false and "risk_level":"write".
	encArgs, err := config.EncryptSecret(cfg.JWTSecret, fmt.Sprintf(`{"account_id":%q,"to":["bob@example.com"],"subject":"Hello","body":"Hi"}`, acctID))
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	appr, err := st.CreateToolApproval(ctx, store.ToolApproval{
		ID:           "appr-e2e-email-1",
		OperationID:  "op-e2e-email-1",
		UserID:       userID,
		BotID:        "bot-1",
		MessageID:    "msg-1",
		Source:       protocol.ToolApprovalSourceChat,
		SourceKey:    "email:" + acctID,
		ServiceLabel: "admin@gmail.com",
		ToolCallID:   "tc-1",
		ToolName:     "email_send",
		ArgumentsEnc: encArgs,
		HumanTitle:   "发送邮件",
		HumanFields: []protocol.ToolApprovalFieldDTO{
			{Label: "收件人", Value: "bob@example.com"},
			{Label: "正文", Value: "Hello", Expandable: true},
		},
		RiskLevel: protocol.ToolApprovalRiskWrite,
		Status:    protocol.ToolApprovalPending,
		ExpiresAt: time.Now().UTC().Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval: %v", err)
	}
	rawDTO, _ := json.Marshal(appr.ToDTO())
	if !strings.Contains(string(rawDTO), `"allow_remember_for_turn":false`) {
		t.Fatalf("expected explicit allow_remember_for_turn:false in JSON, got: %s", string(rawDTO))
	}
	if !strings.Contains(string(rawDTO), `"risk_level":"write"`) {
		t.Fatalf("expected risk_level:write in JSON, got: %s", string(rawDTO))
	}
	if !strings.Contains(string(rawDTO), `"expandable":true`) {
		t.Fatalf("expected expandable:true on Body field in JSON, got: %s", string(rawDTO))
	}

	// 4b. Force remember_for_turn_scope="same_tool" on email_send approval via real POST /v1/approvals/{id}/approve -> must return 200 and NEVER grant remember_for_turn.
	rApprove, bApprove := doReq("POST", "/v1/approvals/"+appr.ID+"/approve", protocol.ApproveToolApprovalRequest{
		RememberForTurnScope: protocol.RememberForTurnScopeSameTool,
		RememberForTurn:      true,
	})
	if rApprove.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/approvals/%s/approve failed: status=%d body=%s", appr.ID, rApprove.StatusCode, string(bApprove))
	}
	var approveEnv struct {
		Data protocol.ApprovalDecisionResponse `json:"data"`
	}
	if err := json.Unmarshal(bApprove, &approveEnv); err != nil {
		t.Fatalf("decode approve response: %v body=%s", err, string(bApprove))
	}
	if approveEnv.Data.Approval.ID != appr.ID {
		t.Fatalf("unexpected approval id in response: %+v", approveEnv.Data.Approval)
	}
	if approveEnv.Data.Approval.AllowRememberForTurn {
		t.Fatalf("email_send approval must NEVER allow remember_for_turn: %s", string(bApprove))
	}
	if approveEnv.Data.Approval.Status != protocol.ToolApprovalFailed {
		t.Fatalf("expected mock dialer execution to transition approval to failed (proving real decrypt+route), got %s", approveEnv.Data.Approval.Status)
	}
	if approveEnv.Data.RunID != "" {
		t.Fatalf("expected no remembered resume run_id, got %q", approveEnv.Data.RunID)
	}
	persistedAppr, err := st.GetToolApprovalByID(ctx, userID, appr.ID)
	if err != nil {
		t.Fatalf("GetToolApprovalByID after approve: %v", err)
	}
	if persistedAppr.Status != protocol.ToolApprovalFailed || persistedAppr.ToDTO().AllowRememberForTurn || !protocol.ToolDisallowsRememberForTurn(email.ToolNameEmailSend) {
		t.Fatalf("unexpected persisted approval state: %+v", persistedAppr)
	}

	// Re-create a fresh pending email_send approval to verify DELETE cancellation as well.
	appr2, err := st.CreateToolApproval(ctx, store.ToolApproval{
		ID:           "appr-e2e-email-2",
		OperationID:  "op-e2e-email-2",
		UserID:       userID,
		BotID:        "bot-1",
		MessageID:    "msg-1",
		Source:       protocol.ToolApprovalSourceChat,
		SourceKey:    "email:" + acctID,
		ServiceLabel: "admin@gmail.com",
		ToolCallID:   "tc-2",
		ToolName:     "email_send",
		ArgumentsEnc: "enc:test",
		HumanTitle:   "发送邮件",
		RiskLevel:    protocol.ToolApprovalRiskWrite,
		Status:       protocol.ToolApprovalPending,
		ExpiresAt:    time.Now().UTC().Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateToolApproval 2: %v", err)
	}

	// 5. DELETE /v1/connections/email-accounts/{id} cancels pending approval and removes account.
	rDel, bDel := doReq("DELETE", "/v1/connections/email-accounts/"+acctID, nil)
	if rDel.StatusCode != http.StatusOK {
		t.Fatalf("DELETE email-accounts failed: %d %s", rDel.StatusCode, string(bDel))
	}
	after, err := st.GetToolApprovalByID(ctx, userID, appr2.ID)
	if err != nil || after.Status != protocol.ToolApprovalCanceled {
		t.Fatalf("expected approval canceled on DELETE, got err=%v status=%s", err, after.Status)
	}
}

func TestP11_EmailDownloadAttachment_RealAttachmentService_ReadAndSearch(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	user, err := st.CreateUser(ctx, store.User{
		ID:           "u-att-real-1",
		Email:        "realatt@example.com",
		PasswordHash: "hash",
		Nickname:     "RealAtt",
		Role:         protocol.RoleUser,
		Status:       protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	botRow, err := st.CreateBot(ctx, store.Bot{
		ID:     "bot-att-real-1",
		UserID: user.ID,
		Name:   "MailBot",
	})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}

	// Real attachment.Service + real attachment.ToolProvider!
	attSvc := attachment.NewService(st, attachment.NewMemoryAttachmentStorage())
	attCache := attachment.NewParsedDocCache(
		attachment.DefaultDocCacheMaxTotalBytes,
		attachment.DefaultDocCacheMaxEntryBytes,
		attachment.DefaultDocCacheTTL,
	)
	attProvider := attachment.NewAttachmentToolProvider(
		st,
		func(oCtx context.Context, att *store.Attachment) (io.ReadCloser, error) {
			if att == nil {
				return nil, fmt.Errorf("nil attachment")
			}
			return attSvc.OpenContentForAttachment(oCtx, *att)
		},
		attCache,
	)

	// SaveInternalAttached simulates email_download_attachment writing into real attachment.Service.
	savedDTO, err := attSvc.SaveInternalAttached(
		ctx,
		user.ID,
		botRow.ID,
		"q4-summary.txt",
		"text/plain",
		[]byte("Quarterly Revenue Report\nTotal ARR: $9,876,543\nStatus: Approved by CFO\n"),
	)
	if err != nil {
		t.Fatalf("SaveInternalAttached: %v", err)
	}
	if savedDTO.Status != protocol.AttachmentStatusAttached {
		t.Fatalf("expected saved attachment status=attached, got %q", savedDTO.Status)
	}

	execCtx := agent.ExecutionContext{UserID: user.ID, BotID: botRow.ID}

	// attachment_read MUST succeed immediately on the downloaded attachment.
	readArgs, _ := json.Marshal(map[string]any{
		"attachment_id": savedDTO.ID,
		"offset":        0,
		"limit":         2000,
	})
	readRes, err := attProvider.Execute(ctx, execCtx, llm.ToolCall{
		Name:      agent.ToolNameAttachmentRead,
		Arguments: readArgs,
	})
	if err != nil || readRes.IsError || !strings.Contains(readRes.Content, "9,876,543") {
		t.Fatalf("attachment_read failed on SaveInternalAttached file: err=%v res=%+v", err, readRes)
	}

	// attachment_search MUST also succeed immediately on the downloaded attachment.
	searchArgs, _ := json.Marshal(map[string]any{
		"attachment_id": savedDTO.ID,
		"query":         "Approved by CFO",
	})
	searchRes, err := attProvider.Execute(ctx, execCtx, llm.ToolCall{
		Name:      agent.ToolNameAttachmentSearch,
		Arguments: searchArgs,
	})
	if err != nil || searchRes.IsError || !strings.Contains(searchRes.Content, "Approved by CFO") {
		t.Fatalf("attachment_search failed on SaveInternalAttached file: err=%v res=%+v", err, searchRes)
	}
}
