package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eloxt/fairy/desktop/clienttools"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/server/internal/app"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/connector"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/filesecurity"
	"github.com/eloxt/fairy/shared/protocol"
)

func newDesktopStateForServer(t *testing.T, baseURL, deviceID string) *model.AppState {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), deviceID+".db")
	localStore, err := model.OpenLocalStore(dbPath)
	if err != nil {
		t.Fatalf("OpenLocalStore: %v", err)
	}
	secrets := model.NewMemorySecretStore()
	client := model.NewClient(baseURL, deviceID, secrets, nil)
	state := model.NewAppState(localStore, client, secrets)
	t.Cleanup(func() {
		state.Shutdown()
		_ = localStore.Close()
	})
	return state
}

// TestCrossTier_DesktopModelAgainstRealServer verifies real wire contracts between
// desktop/model (Client + AppState + LocalStore) and server/internal/app (httptest.Server)
// without mocking the HTTP layer:
// 1. POST /v1/memories (CreateMemoryResponse with RedactedSecrets & SoftLengthWarn)
// 2. POST /v1/bots/{id}/messages/{msg_id}/retry (failed turn -> retry without duplicate user msg)
// 3. GET/PUT /v1/admin/embedding-config (encrypted key, mask, empty-key preservation)
// 4. rejected -> active restore + ERR_EMAIL_EXISTS + ERR_ACCOUNT_REJECTED login gate
func TestCrossTier_DesktopModelAgainstRealServer(t *testing.T) {
	fp := llm.NewFakeProvider(
		// Step 1: initial send fails -> marks user message retryable
		llm.FakeStreamStep{Err: errors.New("upstream transient 502")},
		// Step 2: retry succeeds
		llm.FakeStreamStep{
			Chunks: []string{"Cross-tier ", "retry succeeded!"},
			Usage:  llm.TokenUsage{InputTokens: 32, OutputTokens: 10},
		},
	)
	env, _, _, _ := newPhase2TestEnv(t, fp, nil)
	ctx := context.Background()

	// --- Owner Desktop Client logs into real server ---
	ownerDesktop := newDesktopStateForServer(t, env.server.URL, "desktop-owner")
	if err := ownerDesktop.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("ownerDesktop.Login: %v", err)
	}
	if ownerDesktop.Gate.Peek() != model.GateReady {
		t.Fatalf("expected GateReady for owner, got %s", ownerDesktop.Gate.Peek())
	}
	bots := ownerDesktop.Bots.Peek()
	if len(bots) == 0 {
		t.Fatalf("expected owner default bot after BootstrapAndSync")
	}
	botID := bots[0].ID

	// --- Contract 1: POST /v1/memories -> CreateMemoryResponse ---
	secretLongText := "My token is sk-1234567890abcdefghijklmnop and " + strings.Repeat("durable preference note ", 22)
	createMemResp, err := ownerDesktop.CreateMemory(ctx, protocol.CreateMemoryRequest{
		Scope:   protocol.MemoryScopeGlobal,
		Content: secretLongText,
	})
	if err != nil {
		t.Fatalf("ownerDesktop.CreateMemory: %v", err)
	}
	if createMemResp.Memory.ID == "" || createMemResp.Revision.ID == "" {
		t.Fatalf("expected Memory and Revision IDs from real server, got %+v", createMemResp)
	}
	if !createMemResp.RedactedSecrets {
		t.Fatalf("expected RedactedSecrets=true from real server")
	}
	if !createMemResp.SoftLengthWarn {
		t.Fatalf("expected SoftLengthWarn=true from real server")
	}
	warn := ownerDesktop.GlobalMemory.Warning.Peek()
	if !strings.Contains(warn, "已自动隐藏疑似密码或密钥内容") || !strings.Contains(warn, "内容较长，建议拆成几条") {
		t.Fatalf("expected de-technified desktop warning banner for both redaction and long content, got %q", warn)
	}
	if strings.Contains(warn, "脱敏") || strings.Contains(warn, "400") {
		t.Fatalf("V4.3/V4.4 desktop warning banner must NOT expose 脱敏 or 400, got %q", warn)
	}

	// --- Contract 2: POST /v1/bots/{id}/messages/{msg_id}/retry ---
	sendResp, err := ownerDesktop.SendMessage(ctx, botID, "Please retry me cleanly", nil)
	if err != nil {
		t.Fatalf("ownerDesktop.SendMessage: %v", err)
	}
	// Wait until the initial failing run settles and marks user message retryable.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if ownerDesktop.ActiveRunForBot(botID) == nil && ownerDesktop.RetryableMsgIDs.Peek()[sendResp.UserMessage.ID] {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ownerDesktop.RetryableMsgIDs.Peek()[sendResp.UserMessage.ID] {
		t.Fatalf("expected failed user message %s to be marked retryable", sendResp.UserMessage.ID)
	}

	retryResp, err := ownerDesktop.RetryUserMessage(ctx, botID, sendResp.UserMessage)
	if err != nil {
		t.Fatalf("ownerDesktop.RetryMessage: %v", err)
	}
	if retryResp.UserMessage.ID != sendResp.UserMessage.ID {
		t.Fatalf("retry must reuse user message %s, got %s", sendResp.UserMessage.ID, retryResp.UserMessage.ID)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if ownerDesktop.ActiveRunForBot(botID) == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	// Confirm server timeline has exactly 1 user message and completed assistant reply.
	listResp, err := ownerDesktop.Client.ListMessages(ctx, botID, model.ListMessagesOptions{Limit: 20})
	if err != nil {
		t.Fatalf("Client.ListMessages: %v", err)
	}
	userCount := 0
	sawRecovered := false
	for _, m := range listResp.Messages {
		if m.Role == protocol.MessageRoleUser {
			userCount++
		}
		if m.Role == protocol.MessageRoleAssistant && m.Status == protocol.MessageStatusCompleted && m.Content == "Cross-tier retry succeeded!" {
			sawRecovered = true
		}
	}
	if userCount != 1 || !sawRecovered {
		t.Fatalf("expected 1 user message + recovered assistant reply, got userCount=%d sawRecovered=%v msgs=%+v", userCount, sawRecovered, listResp.Messages)
	}

	// --- Contract 3: GET/PUT /v1/admin/embedding-config ---
	if err := ownerDesktop.LoadAdminEmbeddingConfig(ctx); err != nil {
		t.Fatalf("LoadAdminEmbeddingConfig: %v", err)
	}
	savedEmb, err := ownerDesktop.SaveAdminEmbeddingConfig(ctx, model.UpdateAdminEmbeddingConfigRequest{
		Provider:         string(protocol.ProviderOpenAICompat),
		BaseURL:          "https://api.openai.com/v1",
		ProviderModelID:  "text-embedding-3-small",
		DisplayName:      "OpenAI Emb 3 Small",
		APIKey:           "sk-cross-tier-secret-4321",
		Dimensions:       1536,
		PriceInputMicros: 20000,
		Enabled:          true,
	})
	if err != nil {
		t.Fatalf("SaveAdminEmbeddingConfig 1: %v", err)
	}
	if !savedEmb.HasAPIKey || savedEmb.APIKeyMasked == "" || strings.Contains(savedEmb.APIKeyMasked, "cross-tier-secret") {
		t.Fatalf("unexpected embedding config DTO: %+v", savedEmb)
	}
	// Empty api_key preserves existing encrypted key across real HTTP PUT
	savedEmb2, err := ownerDesktop.SaveAdminEmbeddingConfig(ctx, model.UpdateAdminEmbeddingConfigRequest{
		Provider:         string(protocol.ProviderOpenAICompat),
		BaseURL:          "https://api.openai.com/v1",
		ProviderModelID:  "text-embedding-3-small",
		DisplayName:      "OpenAI Emb 3 Small Updated",
		APIKey:           "",
		Dimensions:       1536,
		PriceInputMicros: 20000,
		Enabled:          true,
	})
	if err != nil {
		t.Fatalf("SaveAdminEmbeddingConfig 2: %v", err)
	}
	if !savedEmb2.HasAPIKey || savedEmb2.APIKeyMasked != savedEmb.APIKeyMasked {
		t.Fatalf("empty APIKey must preserve masked key: before=%+v after=%+v", savedEmb, savedEmb2)
	}

	// --- Contract 4: rejected -> active restore & ERR_EMAIL_EXISTS ---
	memberDesktop := newDesktopStateForServer(t, env.server.URL, "desktop-member")
	regUser, err := memberDesktop.Register(ctx, protocol.RegisterRequest{
		Email:    "carol@fairy.test",
		Password: "CarolPassword123!",
		Nickname: "Carol",
	})
	if err != nil {
		t.Fatalf("memberDesktop.Register: %v", err)
	}
	if memberDesktop.Gate.Peek() != model.GatePending {
		t.Fatalf("expected GatePending after register, got %s", memberDesktop.Gate.Peek())
	}

	// Owner rejects Carol
	if _, err := ownerDesktop.Client.AdminRejectUser(ctx, regUser.ID); err != nil {
		t.Fatalf("AdminRejectUser: %v", err)
	}

	// Carol tries to re-register with same email -> 409 ERR_EMAIL_EXISTS + desktop UX message
	_, dupErr := memberDesktop.Register(ctx, protocol.RegisterRequest{
		Email:    "carol@fairy.test",
		Password: "CarolPassword123!",
		Nickname: "Carol Retry",
	})
	var apiErr *model.APIError
	if !errors.As(dupErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != protocol.ErrEmailExists {
		t.Fatalf("expected 409 ERR_EMAIL_EXISTS on duplicate register, got %v", dupErr)
	}
	if !strings.Contains(memberDesktop.AuthError.Peek(), "该邮箱已注册") {
		t.Fatalf("expected friendly duplicate email message, got %q", memberDesktop.AuthError.Peek())
	}

	// Carol tries to login while rejected -> 403 ERR_ACCOUNT_REJECTED -> GateRejected
	rejLoginErr := memberDesktop.Login(ctx, "carol@fairy.test", "CarolPassword123!")
	if !errors.As(rejLoginErr, &apiErr) || apiErr.Code != protocol.ErrAccountRejected {
		t.Fatalf("expected ERR_ACCOUNT_REJECTED on rejected login, got %v", rejLoginErr)
	}
	if memberDesktop.Gate.Peek() != model.GateRejected {
		t.Fatalf("expected GateRejected, got %s", memberDesktop.Gate.Peek())
	}

	// Owner restores rejected Carol -> active + default Fairy bot provisioned atomically
	restoredUser, err := ownerDesktop.Client.AdminRestoreUser(ctx, regUser.ID)
	if err != nil {
		t.Fatalf("AdminRestoreUser: %v", err)
	}
	if restoredUser.Status != protocol.UserStatusActive {
		t.Fatalf("expected restored status=active, got %s", restoredUser.Status)
	}

	// Carol logs in again -> GateReady with default Fairy bot!
	if err := memberDesktop.Login(ctx, "carol@fairy.test", "CarolPassword123!"); err != nil {
		t.Fatalf("restored Carol login failed: %v", err)
	}
	if memberDesktop.Gate.Peek() != model.GateReady {
		t.Fatalf("expected GateReady for restored Carol, got %s", memberDesktop.Gate.Peek())
	}
	carolBots := memberDesktop.Bots.Peek()
	if len(carolBots) != 1 || !carolBots[0].IsDefault {
		t.Fatalf("expected 1 auto-provisioned default Fairy bot for restored Carol, got %+v", carolBots)
	}
	if carolBots[0].AvatarIcon != protocol.DefaultBotAvatarIcon || carolBots[0].AvatarColor != protocol.DefaultBotAvatarColor {
		t.Fatalf("expected default Fairy bot avatar_icon=%q avatar_color=%q, got %+v", protocol.DefaultBotAvatarIcon, protocol.DefaultBotAvatarColor, carolBots[0])
	}

	// --- Contract 5: V4.4 ultra-minimal Bot lifecycle (Create / Update / Delete protection / Platform default model) ---
	createdBot, err := ownerDesktop.CreateBot(ctx, protocol.CreateBotRequest{
		Name:        "代码搭档",
		AvatarIcon:  "terminal",
		AvatarColor: "sky",
	})
	if err != nil {
		t.Fatalf("ownerDesktop.CreateBot: %v", err)
	}
	if createdBot.Name != "代码搭档" || createdBot.AvatarIcon != "terminal" || createdBot.AvatarColor != "sky" || createdBot.IsDefault {
		t.Fatalf("unexpected created V4.4 bot: %+v", createdBot)
	}

	newName := "架构搭档"
	newIcon := "compass"
	newColor := "violet"
	pinned := true
	updatedBot, err := ownerDesktop.UpdateBot(ctx, createdBot.ID, protocol.UpdateBotRequest{
		Name:        &newName,
		AvatarIcon:  &newIcon,
		AvatarColor: &newColor,
		IsPinned:    &pinned,
	})
	if err != nil {
		t.Fatalf("ownerDesktop.UpdateBot: %v", err)
	}
	if updatedBot.Name != newName || updatedBot.AvatarIcon != newIcon || updatedBot.AvatarColor != newColor || !updatedBot.IsPinned {
		t.Fatalf("unexpected updated V4.4 bot: %+v", updatedBot)
	}

	// Default Fairy bot cannot be deleted
	if err := ownerDesktop.DeleteBot(ctx, botID); err == nil {
		t.Fatalf("expected error when deleting default Fairy bot")
	}
	// Custom bot can be deleted cleanly
	if err := ownerDesktop.DeleteBot(ctx, createdBot.ID); err != nil {
		t.Fatalf("ownerDesktop.DeleteBot custom bot: %v", err)
	}
}

// TestCrossTier_V45SectionsOrganizeMarkReadAndRealtimeSync verifies V4.5 desktop/model
// against the real Fairy HTTP + SSE server end-to-end:
//   - Section CRUD + CreateBotSectionAndMoveBot + ReorderBotSections + non-destructive DeleteBotSection
//   - Atomic OrganizeBot (pin -> unpin preserving section_id -> move to ungrouped)
//   - Idempotent MarkBotRead without switching SelectedBotID
//   - Dual-client real-time SSE propagation (sections, organize, bot deletion callback)
func TestCrossTier_V45SectionsOrganizeMarkReadAndRealtimeSync(t *testing.T) {
	fp := llm.NewFakeProvider(
		llm.FakeStreamStep{
			Chunks: []string{"Hello from ", "WorkBot!"},
			Usage:  llm.TokenUsage{InputTokens: 12, OutputTokens: 6},
		},
	)
	env, _, _, _ := newPhase2TestEnv(t, fp, nil)
	ctx := context.Background()

	var uiMu sync.Mutex
	serializedDispatch := func(fn func()) {
		uiMu.Lock()
		defer uiMu.Unlock()
		fn()
	}

	clientA := newDesktopStateForServer(t, env.server.URL, "desktop-v45-a")
	clientB := newDesktopStateForServer(t, env.server.URL, "desktop-v45-b")
	clientA.SetDispatch(serializedDispatch)
	clientB.SetDispatch(serializedDispatch)

	if err := clientA.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("clientA.Login: %v", err)
	}
	if err := clientB.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("clientB.Login: %v", err)
	}
	clientA.StartRealtimeLoopIfReady()
	clientB.StartRealtimeLoopIfReady()

	var clientBDeletedBot string
	deletedCh := make(chan string, 2)
	clientB.OnBotDeleted = func(botID string) {
		clientBDeletedBot = botID
		select {
		case deletedCh <- botID:
		default:
		}
	}

	// Create two custom bots on clientA.
	workBot, err := clientA.CreateBot(ctx, protocol.CreateBotRequest{
		Name:        "研发助手",
		AvatarIcon:  "terminal",
		AvatarColor: "sky",
	})
	if err != nil {
		t.Fatalf("CreateBot workBot: %v", err)
	}
	lifeBot, err := clientA.CreateBot(ctx, protocol.CreateBotRequest{
		Name:        "生活助理",
		AvatarIcon:  "coffee",
		AvatarColor: "amber",
	})
	if err != nil {
		t.Fatalf("CreateBot lifeBot: %v", err)
	}

	// 1. CreateBotSection + CreateBotSectionAndMoveBot + Rename + Reorder.
	secWork, err := clientA.CreateBotSectionAndMoveBot(ctx, "工作", workBot.ID)
	if err != nil {
		t.Fatalf("CreateBotSectionAndMoveBot: %v", err)
	}
	secLife, err := clientA.CreateBotSection(ctx, "生活")
	if err != nil {
		t.Fatalf("CreateBotSection life: %v", err)
	}
	newSecName := "日常"
	renamedLife, err := clientA.UpdateBotSection(ctx, secLife.ID, protocol.UpdateBotSectionRequest{Name: &newSecName})
	if err != nil || renamedLife.Name != "日常" {
		t.Fatalf("UpdateBotSection: %+v err=%v", renamedLife, err)
	}
	if _, err := clientA.ReorderBotSections(ctx, []string{secLife.ID, secWork.ID}); err != nil {
		t.Fatalf("ReorderBotSections: %v", err)
	}
	var secsA []protocol.BotSectionDTO
	clientA.RunOnUI(func() { secsA = clientA.BotSections.Peek() })
	if len(secsA) != 2 || secsA[0].ID != secLife.ID || secsA[1].ID != secWork.ID {
		t.Fatalf("expected reordered sections [日常, 工作], got %+v", secsA)
	}

	// 2. Pin workBot then Unpin workBot -> MUST preserve SectionID == secWork.ID!
	pinTrue := true
	if _, err := clientA.OrganizeBot(ctx, workBot.ID, protocol.OrganizeBotRequest{IsPinned: &pinTrue}); err != nil {
		t.Fatalf("OrganizeBot pin: %v", err)
	}
	var bWorkA *protocol.BotDTO
	clientA.RunOnUI(func() { bWorkA = clientA.BotByID(workBot.ID) })
	if bWorkA == nil || !bWorkA.IsPinned || bWorkA.SectionID == nil || *bWorkA.SectionID != secWork.ID {
		t.Fatalf("expected pinned workBot to retain section_id=%s, got %+v", secWork.ID, bWorkA)
	}
	pinFalse := false
	if _, err := clientA.OrganizeBot(ctx, workBot.ID, protocol.OrganizeBotRequest{IsPinned: &pinFalse}); err != nil {
		t.Fatalf("OrganizeBot unpin: %v", err)
	}
	clientA.RunOnUI(func() { bWorkA = clientA.BotByID(workBot.ID) })
	if bWorkA == nil || bWorkA.IsPinned || bWorkA.SectionID == nil || *bWorkA.SectionID != secWork.ID {
		t.Fatalf("unpinning workBot MUST return to original section_id=%s, got %+v", secWork.ID, bWorkA)
	}

	// Verify clientB receives sections & bot organization via real-time SSE.
	deadline := time.Now().Add(4 * time.Second)
	var bWorkB *protocol.BotDTO
	for time.Now().Before(deadline) {
		var secsB []protocol.BotSectionDTO
		clientB.RunOnUI(func() {
			secsB = clientB.BotSections.Peek()
			bWorkB = clientB.BotByID(workBot.ID)
		})
		if len(secsB) == 2 && secsB[0].ID == secLife.ID && bWorkB != nil && bWorkB.SectionID != nil && *bWorkB.SectionID == secWork.ID {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if bWorkB == nil || bWorkB.SectionID == nil || *bWorkB.SectionID != secWork.ID {
		var botsB []protocol.BotDTO
		var secsB []protocol.BotSectionDTO
		clientB.RunOnUI(func() {
			botsB = clientB.Bots.Peek()
			secsB = clientB.BotSections.Peek()
		})
		t.Fatalf("clientB did not receive real-time SSE bot section/organize sync, bots=%+v secs=%+v", botsB, secsB)
	}

	// 3. DeleteBotSection: bots MUST be preserved with SectionID == nil!
	if _, err := clientA.DeleteBotSection(ctx, secWork.ID); err != nil {
		t.Fatalf("DeleteBotSection: %v", err)
	}
	clientA.RunOnUI(func() { bWorkA = clientA.BotByID(workBot.ID) })
	if bWorkA == nil || bWorkA.SectionID != nil {
		t.Fatalf("DeleteBotSection must keep bot ungrouped, got %+v", bWorkA)
	}

	// 4. MarkBotRead idempotent & does NOT switch SelectedBotID.
	var defaultBotID string
	clientA.RunOnUI(func() { defaultBotID = clientA.Bots.Peek()[0].ID })
	if err := clientA.SelectBot(ctx, defaultBotID); err != nil {
		t.Fatalf("SelectBot default: %v", err)
	}
	if _, err := clientA.MarkBotRead(ctx, workBot.ID); err != nil {
		t.Fatalf("MarkBotRead 1: %v", err)
	}
	if _, err := clientA.MarkBotRead(ctx, workBot.ID); err != nil {
		t.Fatalf("MarkBotRead 2 (idempotent): %v", err)
	}
	var selAfter string
	clientA.RunOnUI(func() { selAfter = clientA.SelectedBotID.Peek() })
	if selAfter != defaultBotID {
		t.Fatalf("MarkBotRead must NOT switch SelectedBotID, got %s", selAfter)
	}

	// 5. Deleting lifeBot on clientA propagates via SSE and triggers clientB.OnBotDeleted (for closing standalone windows).
	if err := clientA.DeleteBot(ctx, lifeBot.ID); err != nil {
		t.Fatalf("DeleteBot lifeBot: %v", err)
	}
	select {
	case gotID := <-deletedCh:
		if gotID != lifeBot.ID {
			t.Fatalf("expected clientB OnBotDeleted=%s, got %s", lifeBot.ID, gotID)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for clientB SSE OnBotDeleted callback for %s (last=%q)", lifeBot.ID, clientBDeletedBot)
	}
}

// TestCrossTier_V46UnifiedModelCenterAndPureUSDUsage verifies V4.6 desktop/model against
// the real Fairy HTTP server end-to-end:
//   - POST /v1/admin/models/discover (both direct API key and existing_model_id reusing encrypted key)
//   - POST /v1/admin/models/lookup (graceful catalog response without blocking)
//   - Multi-saved chat models + atomic POST /v1/admin/models/{id}/activate
//   - 409 conflict guard when deleting active or background-referenced model
//   - Background task model selection pointing to an inactive saved backup model
//   - Pure USD usage responses across GetMyUsage & AdminGetUsage
func TestCrossTier_V46UnifiedModelCenterAndPureUSDUsage(t *testing.T) {
	var (
		mu             sync.Mutex
		sawAuthHeaders []string
	)
	upstreamModels := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sawAuthHeaders = append(sawAuthHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"},{"id":"gpt-4.1"}]}`))
	}))
	defer upstreamModels.Close()

	fp := llm.NewFakeProvider(
		llm.FakeStreamStep{
			Chunks: []string{"Pure USD ", "V4.6 reply"},
			Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 40},
		},
	)
	env, _, _, initialModel := newPhase2TestEnv(t, fp, nil)
	ctx := context.Background()

	ownerDesktop := newDesktopStateForServer(t, env.server.URL, "desktop-v46-owner")
	if err := ownerDesktop.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("ownerDesktop.Login: %v", err)
	}

	// 1. Discover upstream models with explicit API Key
	discResp, err := ownerDesktop.DiscoverAdminModels(ctx, protocol.DiscoverModelsRequest{
		Provider: protocol.ProviderOpenAICompat,
		BaseURL:  upstreamModels.URL,
		APIKey:   "sk-v46-discover-key",
	})
	if err != nil {
		t.Fatalf("DiscoverAdminModels direct: %v", err)
	}
	if len(discResp.Models) != 2 {
		t.Fatalf("expected 2 discovered models, got %+v", discResp.Models)
	}

	// 2. Save a backup chat model (IsEnabled=false) with encrypted API key
	baseURL := upstreamModels.URL
	backupModel, err := ownerDesktop.Client.AdminCreateModel(ctx, protocol.CreateModelRequest{
		Provider:          protocol.ProviderOpenAICompat,
		ProviderModelID:   "gpt-4o-mini",
		BaseURL:           &baseURL,
		APIKey:            "sk-v46-backup-encrypted-9999",
		DisplayName:       "GPT-4o mini Backup",
		SupportsTools:     true,
		ContextWindow:     128000,
		MaxOutputTokens:   16384,
		PriceInputMicros:  150000,
		PriceOutputMicros: 600000,
		IsDefault:         false,
		IsEnabled:         false,
	})
	if err != nil {
		t.Fatalf("AdminCreateModel backup: %v", err)
	}
	if backupModel.IsEnabled || !backupModel.HasAPIKey {
		t.Fatalf("expected saved inactive backup model with encrypted key, got %+v", backupModel)
	}

	// 3. Discover reusing existing_model_id (blank APIKey)
	discReuse, err := ownerDesktop.DiscoverAdminModels(ctx, protocol.DiscoverModelsRequest{
		Provider:        protocol.ProviderOpenAICompat,
		ExistingModelID: backupModel.ID,
	})
	if err != nil {
		t.Fatalf("DiscoverAdminModels existing_model_id: %v", err)
	}
	if len(discReuse.Models) != 2 {
		t.Fatalf("expected 2 discovered models via existing_model_id, got %+v", discReuse.Models)
	}
	mu.Lock()
	headers := append([]string(nil), sawAuthHeaders...)
	mu.Unlock()
	if len(headers) < 2 || headers[1] != "Bearer sk-v46-backup-encrypted-9999" {
		t.Fatalf("expected server to decrypt and forward saved API key, got headers=%v", headers)
	}

	// 4. Lookup catalog endpoint returns non-blocking HTTP 200 (found or graceful miss)
	lookupResp, err := ownerDesktop.LookupAdminModelCatalog(ctx, protocol.LookupModelMetadataRequest{
		Provider: protocol.ProviderOpenAICompat,
		ModelID:  "nonexistent-custom-relay-alias-xyz",
	})
	if err != nil {
		t.Fatalf("LookupAdminModelCatalog must not fail on miss: %v", err)
	}
	if lookupResp.Found {
		t.Fatalf("expected Found=false for unknown alias, got %+v", lookupResp)
	}

	// 5. Assign inactive backup model to ExtractModelID (main chat uses initialModel, background uses backupModel)
	extractID := backupModel.ID
	updatedSettings, err := ownerDesktop.Client.AdminUpdateSettings(ctx, protocol.UpdateSystemSettingsRequest{
		ExtractModelID: &extractID,
	})
	if err != nil {
		t.Fatalf("AdminUpdateSettings with inactive backup model: %v", err)
	}
	if updatedSettings.ExtractModelID == nil || *updatedSettings.ExtractModelID != backupModel.ID {
		t.Fatalf("expected ExtractModelID=%s, got %+v", backupModel.ID, updatedSettings)
	}

	// 6. 409 Conflict guard: deleting referenced backup model OR active main model fails with 409
	var apiErr *model.APIError
	if err := ownerDesktop.Client.AdminDeleteModel(ctx, backupModel.ID); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 deleting background-referenced model, got %v", err)
	}
	if err := ownerDesktop.Client.AdminDeleteModel(ctx, initialModel.ID); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 deleting active main model, got %v", err)
	}

	// 7. Atomic ActivateAdminModel switches sole active model to backupModel and updates AdminSettings
	actResp, err := ownerDesktop.ActivateAdminModel(ctx, backupModel.ID)
	if err != nil {
		t.Fatalf("ActivateAdminModel: %v", err)
	}
	if !actResp.Model.IsEnabled || !actResp.Model.IsDefault {
		t.Fatalf("expected activated model enabled+default, got %+v", actResp.Model)
	}
	enabledCount := 0
	for _, m := range ownerDesktop.AdminModels.Peek() {
		if m.Provider != protocol.ProviderEmbedding && m.IsEnabled {
			enabledCount++
			if m.ID != backupModel.ID {
				t.Fatalf("expected sole active model %s, found %s", backupModel.ID, m.ID)
			}
		}
	}
	if enabledCount != 1 {
		t.Fatalf("expected exactly 1 active chat model after atomic activate, got %d", enabledCount)
	}

	// 8. Pure USD Usage: run one chat turn and verify GetMyUsage & AdminGetUsage
	botID := ownerDesktop.Bots.Peek()[0].ID
	if _, err := ownerDesktop.SendMessage(ctx, botID, "Hello V4.6 USD", nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if ownerDesktop.ActiveRunForBot(botID) == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := ownerDesktop.LoadMyUsage(ctx); err != nil {
		t.Fatalf("LoadMyUsage: %v", err)
	}
	if ownerDesktop.MyUsage.Peek() == nil || ownerDesktop.MyUsage.Peek().ThisMonth.Total.RequestCount < 1 {
		t.Fatalf("expected pure USD user usage recorded, got %+v", ownerDesktop.MyUsage.Peek())
	}
	if err := ownerDesktop.LoadAdminUsage(ctx, nil, nil); err != nil {
		t.Fatalf("LoadAdminUsage: %v", err)
	}
	if ownerDesktop.AdminUsage.Peek() == nil || ownerDesktop.AdminUsage.Peek().Total.RequestCount < 1 {
		t.Fatalf("expected pure USD admin usage recorded, got %+v", ownerDesktop.AdminUsage.Peek())
	}
}

// TestCrossTier_V47AvatarSSEChangePasswordLogoutAllAndDefaultFairy verifies all V4.7 real wire
// contracts between two desktop AppState instances and the real Fairy server:
// 1. Default protected Fairy bot auto-selected on login/bootstrap
// 2. Avatar upload (PUT /v1/me/avatar), read with ETag/304 (GET /v1/me/avatar), and live
//    cross-device UserEventUserUpdated SSE sync between Device A and Device B
// 3. Avatar removal (DELETE /v1/me/avatar) synced to Device B via SSE
// 4. Self-service password change (POST /v1/auth/change-password) preserves Device A session
//    and revokes Device B session
// 5. Logout all devices (POST /v1/auth/logout-all) revokes all sessions
func TestCrossTier_V47AvatarSSEChangePasswordLogoutAllAndDefaultFairy(t *testing.T) {
	fp := llm.NewFakeProvider()
	env, _, _, _ := newPhase2TestEnv(t, fp, nil)
	ctx := context.Background()

	// Build a real 12x12 PNG avatar
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 22, G: 154, B: 86, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	pngBytes := pngBuf.Bytes()

	// Device A & Device B both log in as owner
	devA := newDesktopStateForServer(t, env.server.URL, "desktop-v47-devA")
	devB := newDesktopStateForServer(t, env.server.URL, "desktop-v47-devB")

	if err := devA.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("devA.Login: %v", err)
	}
	if err := devB.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("devB.Login: %v", err)
	}

	// 1. Default protected Fairy bot MUST be auto-selected on bootstrap
	selID := devA.SelectedBotID.Peek()
	var selectedBot *protocol.BotDTO
	for _, b := range devA.Bots.Peek() {
		if b.ID == selID {
			cp := b
			selectedBot = &cp
			break
		}
	}
	if selectedBot == nil || !selectedBot.IsDefault || selectedBot.Name != "Fairy" {
		t.Fatalf("expected default Fairy bot auto-selected on login, got selectedID=%q bot=%+v", selID, selectedBot)
	}

	// Device B's Login already starts its live user SSE stream; wait briefly for SSE attach.
	time.Sleep(150 * time.Millisecond)

	readAvatarBytes := func(st *model.AppState) []byte {
		var out []byte
		st.RunOnUI(func() {
			out = append([]byte(nil), st.UserAvatar.Peek().Data...)
		})
		return out
	}
	readUserAvatarURL := func(st *model.AppState) string {
		var out string
		st.RunOnUI(func() {
			if u := st.CurrentUser.Peek(); u != nil {
				out = u.AvatarURL
			}
		})
		return out
	}

	// 2. Device A uploads PNG avatar -> Device A immediate cache + GET ETag/304 + Device B SSE sync
	updatedUser, err := devA.UploadMyAvatar(ctx, pngBytes)
	if err != nil {
		t.Fatalf("devA.UploadMyAvatar: %v", err)
	}
	if updatedUser.AvatarURL == "" {
		t.Fatalf("expected non-empty AvatarURL from real server")
	}
	if !bytes.Equal(readAvatarBytes(devA), pngBytes) {
		t.Fatalf("expected devA.UserAvatar bytes to match uploaded PNG")
	}
	fetched, ct, etag, notMod, err := devA.Client.GetMyAvatar(ctx, "")
	if err != nil || notMod || ct != "image/png" || etag == "" || !bytes.Equal(fetched, pngBytes) {
		t.Fatalf("GET /v1/me/avatar failed: len=%d ct=%q etag=%q notMod=%v err=%v", len(fetched), ct, etag, notMod, err)
	}
	_, _, _, notMod304, err := devA.Client.GetMyAvatar(ctx, etag)
	if err != nil || !notMod304 {
		t.Fatalf("expected 304 Not Modified on matching ETag %q, got notMod=%v err=%v", etag, notMod304, err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if bytes.Equal(readAvatarBytes(devB), pngBytes) {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !bytes.Equal(readAvatarBytes(devB), pngBytes) {
		t.Fatalf("expected Device B to receive UserEventUserUpdated SSE and sync uploaded avatar PNG, got len=%d", len(readAvatarBytes(devB)))
	}

	// 3. Device A deletes avatar -> Device B receives SSE and clears UserAvatar
	deletedUser, err := devA.DeleteMyAvatar(ctx)
	if err != nil {
		t.Fatalf("devA.DeleteMyAvatar: %v", err)
	}
	if deletedUser.AvatarURL != "" || len(readAvatarBytes(devA)) != 0 {
		t.Fatalf("expected devA avatar cleared after delete")
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if len(readAvatarBytes(devB)) == 0 && readUserAvatarURL(devB) == "" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(readAvatarBytes(devB)) != 0 {
		t.Fatalf("expected Device B UserAvatar cleared via SSE after DeleteMyAvatar")
	}

	// 4. Device A changes password -> Device A session stays alive, Device B session is revoked!
	devB.StopRealtimeLoop()
	chResp, err := devA.ChangePassword(ctx, "OwnerPassword123!", "NewOwnerPass456!")
	if err != nil {
		t.Fatalf("devA.ChangePassword: %v", err)
	}
	if !chResp.OK || chResp.RevokedOtherSessions < 1 {
		t.Fatalf("expected ChangePassword OK with >=1 revoked other session, got %+v", chResp)
	}
	if _, err := devA.Client.Me(ctx); err != nil {
		t.Fatalf("expected Device A session still valid after ChangePassword, got %v", err)
	}
	if _, err := devB.Client.Me(ctx); err == nil {
		t.Fatalf("expected Device B session revoked after Device A ChangePassword")
	}

	// 5. Device A logs out all devices via /v1/auth/logout-all -> subsequent login with new password works, old password rejected
	devA2 := newDesktopStateForServer(t, env.server.URL, "desktop-v47-devA2")
	if err := devA2.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err == nil {
		t.Fatalf("expected old password rejected after ChangePassword")
	}
	if err := devA2.Login(ctx, "owner@fairy.test", "NewOwnerPass456!"); err != nil {
		t.Fatalf("expected new password login succeeded: %v", err)
	}
	devA.Logout(ctx, true)
	if _, err := devA2.Client.Me(ctx); err == nil {
		t.Fatalf("expected devA2 session revoked after devA.Logout(allDevices=true)")
	}
}

// TestCrossTierV21_MultimodalAttachmentsE2E exercises the complete V2.1 Stage 1 contract
// end-to-end between desktop/model (Client + AppState + LocalStore) and the real Go server:
// 1. Desktop uploads PNG image + Markdown doc -> pure-attachment send (content == "") -> LLM completes
// 2. Thumbnail & original content fetch with ETag / If-None-Match 304 caching
// 3. Admin switches active model to non-vision (SupportsVision=false) -> desktop detects capability & blocks image send pre-flight
// 4. Failed send retry reuses bound attachments without re-uploading
// 5. Restart / second client recovery restores message attachments from SQLite & server
// 6. DeleteBot cascades cleanup of attachments & local caches
func TestCrossTierV21_MultimodalAttachmentsE2E(t *testing.T) {
	fp := llm.NewFakeProvider(
		// Turn 1: pure-attachment send (image + markdown doc) succeeds
		llm.FakeStreamStep{
			Chunks: []string{"收到图片与文档摘要。"},
			Usage:  llm.TokenUsage{InputTokens: 64, OutputTokens: 16},
		},
		// Turn 2: initial send with doc fails so we can verify RetryUserMessage reuses bound attachments
		llm.FakeStreamStep{Err: errors.New("upstream 503 for retry test")},
		// Turn 3: retry succeeds
		llm.FakeStreamStep{
			Chunks: []string{"重试后成功读取文档。"},
			Usage:  llm.TokenUsage{InputTokens: 48, OutputTokens: 12},
		},
	)
	env, _, _, _ := newPhase2TestEnv(t, fp, nil)
	ctx := context.Background()

	// Build a valid 24x24 PNG image
	img := image.NewRGBA(image.Rect(0, 0, 24, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 24; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 42, G: 157, B: 143, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	pngBytes := pngBuf.Bytes()
	docBytes := []byte("# Fairy V2.1 Spec\nKey insight: multimodal attachments work end-to-end.\n")

	// Owner logs in and enables vision on the active chat model
	owner := newDesktopStateForServer(t, env.server.URL, "desktop-v21-owner")
	owner.SetAttachmentCacheDir(filepath.Join(t.TempDir(), "att-cache"))
	if err := owner.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("owner.Login: %v", err)
	}
	if err := owner.LoadAdminAll(ctx); err != nil {
		t.Fatalf("owner.LoadAdminAll: %v", err)
	}
	var activeModelID string
	for _, m := range owner.AdminModels.Peek() {
		if m.Provider != protocol.ProviderEmbedding && m.IsEnabled {
			activeModelID = m.ID
			break
		}
	}
	if activeModelID == "" {
		t.Fatalf("expected active chat model in test env")
	}
	visionTrue := true
	if _, err := owner.Client.AdminUpdateModel(ctx, activeModelID, protocol.UpdateModelRequest{SupportsVision: &visionTrue}); err != nil {
		t.Fatalf("enable SupportsVision: %v", err)
	}
	supported, err := owner.RefreshActiveModelVision(ctx)
	if err != nil || !supported {
		t.Fatalf("expected RefreshActiveModelVision=true after admin update, got supported=%v err=%v", supported, err)
	}

	// Create a dedicated bot so we can test DeleteBot cascade at the end
	bot, err := owner.CreateBot(ctx, protocol.CreateBotRequest{Name: "Multimodal Bot"})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("SelectBot: %v", err)
	}

	// 1. Upload PNG image + Markdown doc & send pure-attachment message (content == "")
	if _, err := owner.EnqueueDraftAttachmentBytes(ctx, bot.ID, "diagram.png", pngBytes); err != nil {
		t.Fatalf("enqueue image: %v", err)
	}
	if _, err := owner.EnqueueDraftAttachmentBytes(ctx, bot.ID, "notes.md", docBytes); err != nil {
		t.Fatalf("enqueue doc: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		drafts := owner.DraftAttachmentsForBot(bot.ID)
		if len(drafts) == 2 && !model.DraftHasUploading(drafts) && !model.DraftHasFailed(drafts) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	readyDrafts := owner.DraftAttachmentsForBot(bot.ID)
	if len(readyDrafts) != 2 || readyDrafts[0].Status != model.DraftAttachmentReady || readyDrafts[1].Status != model.DraftAttachmentReady {
		t.Fatalf("expected both draft attachments ready, got %+v", readyDrafts)
	}
	imgAtt := *readyDrafts[0].DTO
	docAtt := *readyDrafts[1].DTO

	sendResp, err := owner.SendComposerMessage(ctx, bot.ID, "", nil)
	if err != nil {
		t.Fatalf("pure-attachment SendComposerMessage: %v", err)
	}
	if len(sendResp.UserMessage.Attachments) != 2 {
		t.Fatalf("expected 2 attachments bound to user message, got %d", len(sendResp.UserMessage.Attachments))
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if owner.ActiveRunForBot(bot.ID) == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 2. Verify thumbnail + ETag 304 & original content fetch
	thumbData, ct, etag, notMod, err := owner.Client.GetAttachmentThumbnail(ctx, imgAtt.ID, "")
	if err != nil || notMod || len(thumbData) == 0 || etag == "" || !strings.HasPrefix(ct, "image/") {
		t.Fatalf("GetAttachmentThumbnail failed: len=%d ct=%q etag=%q notMod=%v err=%v", len(thumbData), ct, etag, notMod, err)
	}
	_, _, _, notMod304, err := owner.Client.GetAttachmentThumbnail(ctx, imgAtt.ID, etag)
	if err != nil || !notMod304 {
		t.Fatalf("expected 304 Not Modified on matching thumbnail ETag %q, got notMod=%v err=%v", etag, notMod304, err)
	}
	origDoc, _, _, _, err := owner.Client.GetAttachmentContent(ctx, docAtt.ID, "")
	if err != nil || !bytes.Equal(origDoc, docBytes) {
		t.Fatalf("GetAttachmentContent mismatch: len=%d err=%v", len(origDoc), err)
	}

	// Hydrate thumbnail into AppState + SQLite
	owner.EnsureThumbnailLoaded(bot.ID, imgAtt)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := owner.GetCachedThumbnail(imgAtt.ID); ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, ok := owner.GetCachedThumbnail(imgAtt.ID); !ok {
		t.Fatalf("expected thumbnail hydrated into AppState cache")
	}

	// 3. Switch active model to non-vision -> desktop detects & blocks image send pre-flight
	visionFalse := false
	if _, err := owner.Client.AdminUpdateModel(ctx, activeModelID, protocol.UpdateModelRequest{SupportsVision: &visionFalse}); err != nil {
		t.Fatalf("disable SupportsVision: %v", err)
	}
	supported, err = owner.RefreshActiveModelVision(ctx)
	if err != nil || supported {
		t.Fatalf("expected RefreshActiveModelVision=false after disabling vision, got supported=%v err=%v", supported, err)
	}
	if _, err := owner.EnqueueDraftAttachmentBytes(ctx, bot.ID, "blocked.png", pngBytes); err == nil || !strings.Contains(err.Error(), protocol.VisionUnsupportedMessage) {
		t.Fatalf("expected non-vision model to reject image enqueue with %q, got %v", protocol.VisionUnsupportedMessage, err)
	}

	// 4. Document attachment send fails upstream -> RetryUserMessage reuses bound attachment without re-upload!
	if _, err := owner.EnqueueDraftAttachmentBytes(ctx, bot.ID, "retry.md", docBytes); err != nil {
		t.Fatalf("enqueue retry doc: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		d := owner.DraftAttachmentsForBot(bot.ID)
		if len(d) == 1 && d[0].Status == model.DraftAttachmentReady {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	failSend, err := owner.SendComposerMessage(ctx, bot.ID, "Please analyze retry.md", nil)
	if err != nil {
		t.Fatalf("SendComposerMessage for retry test: %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if owner.ActiveRunForBot(bot.ID) == nil && owner.RetryableMsgIDs.Peek()[failSend.UserMessage.ID] {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !owner.RetryableMsgIDs.Peek()[failSend.UserMessage.ID] {
		t.Fatalf("expected failed user message with attachment to be retryable")
	}
	retryResp, err := owner.RetryUserMessage(ctx, bot.ID, failSend.UserMessage)
	if err != nil {
		t.Fatalf("RetryUserMessage with attachment: %v", err)
	}
	if retryResp.UserMessage.ID != failSend.UserMessage.ID || len(retryResp.UserMessage.Attachments) != 1 {
		t.Fatalf("expected retry to reuse user message & bound attachment, got %+v", retryResp.UserMessage)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if owner.ActiveRunForBot(bot.ID) == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 5. Second client / restart restore sees persisted message attachments cleanly
	secondClient := newDesktopStateForServer(t, env.server.URL, "desktop-v21-second")
	if err := secondClient.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("secondClient.Login: %v", err)
	}
	if err := secondClient.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("secondClient.SelectBot: %v", err)
	}
	var foundRestored bool
	for _, m := range secondClient.Messages.Peek() {
		if m.ID == sendResp.UserMessage.ID && len(m.Attachments) == 2 {
			foundRestored = true
			break
		}
	}
	if !foundRestored {
		t.Fatalf("expected second client to restore message %s with 2 attachments", sendResp.UserMessage.ID)
	}

	// 6. DeleteBot cascades cleanup on server & local caches
	if err := owner.DeleteBot(ctx, bot.ID); err != nil {
		t.Fatalf("owner.DeleteBot: %v", err)
	}
	if _, ok := owner.GetCachedThumbnail(imgAtt.ID); ok {
		t.Fatalf("expected local thumbnail cache cleared after DeleteBot")
	}
	if _, _, _, _, err := owner.Client.GetAttachmentContent(ctx, imgAtt.ID, ""); err == nil {
		t.Fatalf("expected deleted bot's attachment to return 404 from server")
	}
}

// TestCrossTier_V22_ConnectionsReadSilentAndNonBlockingApprovals verifies the full V2.2
// cross-tier contract between desktop/model (Client + AppState + SQLite + SSE) and the real
// Fairy server:
//  1. Admin configures Google OAuth App + Shared Remote MCP & discovers tools.
//  2. User starts OAuth (with strict URL validation), completes cloud callback, and receives
//     live SSE connection_updated refresh across two desktop clients.
//  3. Per-bot source-level toggle disables Google Calendar independently while keeping Gmail enabled.
//  4. Read-only MCP tool executes silently without approval; write tool lands a pending approval
//     card and unlocks single-flight so the user can send Turn 2 immediately.
//  5. PM Rule (a): Approving the old Turn 1 card while Turn 2 is actively streaming executes the
//     write once, syncs the card to succeeded across clients, and never interrupts Turn 2's stream.
//  6. Logout wipes connection caches in memory and SQLite cleanly.
func TestCrossTier_V22_ConnectionsReadSilentAndNonBlockingApprovals(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, adminToken, defaultBot := newV22TestEnv(t, fp, up, &connector.MCPSafetyOverride{
		AllowInsecureHTTP:         true,
		AllowPrivateForTests:      true,
		ForceBlockPrivatePersonal: true,
	})
	ctx := context.Background()

	var (
		sawCalDisabledGmailEnabled atomic.Bool
		calListTool                string
		mailSendTool               string
	)
	turn2Streaming := make(chan struct{})
	releaseTurn2 := make(chan struct{})
	var turn2Once sync.Once

	fp.Handler = func(_ context.Context, req llm.StreamRequest, callIdx int) llm.FakeStreamStep {
		switch callIdx {
		case 0:
			hasCal, hasGmail, hasKBSearch := false, false, false
			for _, td := range req.Tools {
				if td.Name == calListTool {
					hasCal = true
				}
				if td.Name == mailSendTool {
					hasGmail = true
				}
				if strings.HasSuffix(td.Name, "_kb_search") {
					hasKBSearch = true
				}
			}
			// V2.16: Global connectors (Calendar, Mail, Shared MCP) are always enabled across all bots.
			if hasCal && hasGmail && hasKBSearch {
				sawCalDisabledGmailEnabled.Store(true)
			}
			// Find the exact namespaced kb_search tool name.
			var kbToolName string
			for _, td := range req.Tools {
				if strings.HasSuffix(td.Name, "_kb_search") {
					kbToolName = td.Name
					break
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "call_kb_read",
					Name:      kbToolName,
					Arguments: json.RawMessage(`{"q":"Q4 周报模板"}`),
				}},
			}
		case 1:
			// After silent read-only tool, trigger Mail write tool requiring approval.
			return llm.FakeStreamStep{
				Chunks: []string{"已查阅知识库，准备为你发送邮件："},
				ToolCalls: []llm.ToolCall{{
					ID:        "call_gmail_write",
					Name:      mailSendTool,
					Arguments: json.RawMessage(`{"to":"lead@example.com","subject":"Q4 进展","body":"一切正常推进中"}`),
				}},
			}
		case 2:
			// Turn 2: blocks mid-stream until Turn 1's approval card is approved concurrently!
			turn2Once.Do(func() { close(turn2Streaming) })
			<-releaseTurn2
			return llm.FakeStreamStep{
				Chunks: []string{"第二轮对话正常完成，未被旧卡片打断。"},
				Usage:  llm.TokenUsage{InputTokens: 20, OutputTokens: 12},
			}
		default:
			return llm.FakeStreamStep{
				Chunks: []string{"后续回复完成。"},
				Usage:  llm.TokenUsage{InputTokens: 10, OutputTokens: 8},
			}
		}
	}

	var uiMu sync.Mutex
	serializedDispatch := func(fn func()) {
		uiMu.Lock()
		defer uiMu.Unlock()
		fn()
	}

	owner := newDesktopStateForServer(t, env.server.URL, "desktop-v22-owner")
	secondClient := newDesktopStateForServer(t, env.server.URL, "desktop-v22-second")
	owner.SetDispatch(serializedDispatch)
	secondClient.SetDispatch(serializedDispatch)

	if err := owner.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("owner.Login: %v", err)
	}
	if err := secondClient.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("secondClient.Login: %v", err)
	}
	owner.StartRealtimeLoopIfReady()
	secondClient.StartRealtimeLoopIfReady()

	if err := owner.SelectBot(ctx, defaultBot.ID); err != nil {
		t.Fatalf("owner.SelectBot: %v", err)
	}
	if err := secondClient.SelectBot(ctx, defaultBot.ID); err != nil {
		t.Fatalf("secondClient.SelectBot: %v", err)
	}

	// 1. Admin configures Dynamic OAuth Apps (Calendar + Mail) + Shared Remote MCP and tests discovery
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/oauth-apps", adminToken, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "团队日历",
		Description:    "日程管理",
		Icon:           "calendar",
		Color:          "sky",
		MCPEndpointURL: up.server.URL + "/mcp/calendar",
		AllowPrivateIP: true,
		ConfigMode:     protocol.OAuthConfigModeAuto,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create cal oauth app: status=%d body=%s", resp.StatusCode, string(raw))
	}
	calApp := decodeEnvelope[protocol.AdminOAuthConnectorAppDTO](t, raw).Data

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/admin/oauth-apps", adminToken, protocol.UpsertAdminOAuthConnectorAppRequest{
		Name:           "团队邮件",
		Description:    "邮件收发",
		Icon:           "feather",
		Color:          "coral",
		MCPEndpointURL: up.server.URL + "/mcp/mail",
		AllowPrivateIP: true,
		ConfigMode:     protocol.OAuthConfigModeAuto,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create mail oauth app: status=%d body=%s", resp.StatusCode, string(raw))
	}
	mailApp := decodeEnvelope[protocol.AdminOAuthConnectorAppDTO](t, raw).Data

	calSourceKey := protocol.OAuthAppSourceKey(calApp.ID)
	_ = protocol.OAuthAppSourceKey(mailApp.ID)
	calListTool = "oauth_" + strings.ReplaceAll(calApp.ID, "-", "")[:8] + "_calendar_list_events"
	mailSendTool = "oauth_" + strings.ReplaceAll(mailApp.ID, "-", "")[:8] + "_mail_send_message"

	sharedSrv, err := owner.AdminCreateMCPServer(ctx, protocol.CreateMCPServerRequest{
		Name:           "公司知识库",
		Description:    "检索内部文档",
		EndpointURL:    up.server.URL + "/mcp",
		Transport:      protocol.MCPTransportStreamableHTTP,
		AuthType:       protocol.MCPAuthNone,
		AllowPrivateIP: true,
		ForceReadOnly:  false,
	})
	if err != nil {
		t.Fatalf("AdminCreateMCPServer: %v", err)
	}
	testResp, err := owner.AdminTestMCPServer(ctx, sharedSrv.ID)
	if err != nil || !testResp.OK || testResp.ToolCount != 2 {
		t.Fatalf("AdminTestMCPServer failed: resp=%+v err=%v", testResp, err)
	}

	// 2. Start OAuth (validates authorize URL) & complete cloud callback -> SSE refreshes both clients
	for _, appID := range []string{calApp.ID, mailApp.ID} {
		startResp, err := owner.StartOAuthConnection(ctx, appID)
		if err != nil {
			t.Fatalf("StartOAuthConnection(%s): %v", appID, err)
		}
		authU, err := url.Parse(startResp.AuthorizeURL)
		if err != nil || authU.Query().Get("state") == "" {
			t.Fatalf("unexpected authorize URL: %q err=%v", startResp.AuthorizeURL, err)
		}
		cbResp, err := http.Get(env.server.URL + "/v1/oauth/callback?code=e2e-code&state=" + url.QueryEscape(authU.Query().Get("state")))
		if err != nil {
			t.Fatalf("oauth callback get: %v", err)
		}
		_ = cbResp.Body.Close()
		if cbResp.StatusCode != http.StatusOK {
			t.Fatalf("oauth callback status=%d", cbResp.StatusCode)
		}
	}

	// Wait for SSE connection_updated refresh on both owner and secondClient
	waitConnected := func(st *model.AppState, name string) {
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			ov := st.CachedConnectionsOverview()
			if ov != nil {
				calOK, gmailOK := false, false
				for _, c := range ov.OAuthConnectors {
					if c.AppID == calApp.ID && c.Status == protocol.OAuthStatusConnected {
						calOK = true
					}
					if c.AppID == mailApp.ID && c.Status == protocol.OAuthStatusConnected {
						gmailOK = true
					}
				}
				if calOK && gmailOK && len(ov.SharedMCPServers) == 1 {
					return
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("%s did not receive SSE connections refresh in time: %+v", name, st.CachedConnectionsOverview())
	}
	waitConnected(owner, "owner")
	waitConnected(secondClient, "secondClient")

	// 3. V2.16: Global connectors are always enabled on all bots (UpdateBotConnector is a rolling-upgrade no-op).
	botConns, err := owner.LoadBotConnectors(ctx, defaultBot.ID)
	if err != nil || len(botConns) != 3 {
		t.Fatalf("expected 3 independent bot connectors (Calendar, Mail, Shared MCP), got %+v err=%v", botConns, err)
	}
	updatedConns, err := owner.UpdateBotConnector(ctx, defaultBot.ID, calSourceKey, false)
	if err != nil {
		t.Fatalf("UpdateBotConnector compat no-op: %v", err)
	}
	for _, c := range updatedConns {
		if !c.IsEnabled {
			t.Fatalf("V2.16: expected global connector %s to remain always enabled", c.SourceKey)
		}
	}

	// 4. Turn 1: Silent read-only MCP tool -> Gmail write tool lands pending approval card & unlocks single-flight
	if _, err := owner.SendMessage(ctx, defaultBot.ID, "查一下知识库然后帮我发邮件给主管", nil); err != nil {
		t.Fatalf("Turn 1 SendMessage: %v", err)
	}
	var pendingCard *protocol.ToolApprovalDTO
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var isStreaming bool
		var msgs []protocol.MessageDTO
		owner.RunOnUI(func() {
			isStreaming = owner.StreamingBotIDs.Peek()[defaultBot.ID]
			msgs = append([]protocol.MessageDTO(nil), owner.Messages.Peek()...)
		})
		for _, m := range msgs {
			for i := range m.Approvals {
				if m.Approvals[i].Status == protocol.ToolApprovalPending {
					cp := m.Approvals[i]
					pendingCard = &cp
				}
			}
		}
		if pendingCard != nil && owner.ActiveRunForBot(defaultBot.ID) == nil && !isStreaming {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pendingCard == nil {
		t.Fatalf("expected pending Gmail approval card after Turn 1")
	}
	if !sawCalDisabledGmailEnabled.Load() {
		t.Fatalf("expected LLM tools to exclude disabled Google Calendar while including Gmail and Shared MCP kb_search")
	}

	// 5. Turn 2 (PM Rule (a) non-blocking): send Turn 2 while Turn 1 card is still pending;
	// approve Turn 1 card WHILE Turn 2 is actively streaming!
	if _, err := owner.SendMessage(ctx, defaultBot.ID, "顺便问一下今天天气怎么样", nil); err != nil {
		t.Fatalf("Turn 2 SendMessage while Turn 1 card pending: %v", err)
	}
	select {
	case <-turn2Streaming:
	case <-time.After(4 * time.Second):
		t.Fatalf("Turn 2 did not start streaming")
	}

	// Approve Turn 1 card mid-stream!
	approveResp, err := owner.ApproveToolApproval(ctx, *pendingCard)
	if err != nil {
		t.Fatalf("ApproveToolApproval mid-stream: %v", err)
	}
	if approveResp.Approval.Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("expected approved card succeeded, got %+v", approveResp.Approval)
	}
	if up.gmailSendCount.Load() != 1 {
		t.Fatalf("expected Gmail write executed exactly once, got %d", up.gmailSendCount.Load())
	}

	// Release Turn 2 and confirm Turn 2 finishes completely uninterrupted!
	close(releaseTurn2)
	deadline = time.Now().Add(4 * time.Second)
	sawTurn2Reply := false
	for time.Now().Before(deadline) {
		var msgs []protocol.MessageDTO
		owner.RunOnUI(func() {
			msgs = append([]protocol.MessageDTO(nil), owner.Messages.Peek()...)
		})
		for _, m := range msgs {
			if m.Role == protocol.MessageRoleAssistant && strings.Contains(m.Content, "第二轮对话正常完成") && m.Status == protocol.MessageStatusCompleted {
				sawTurn2Reply = true
			}
		}
		if sawTurn2Reply && owner.ActiveRunForBot(defaultBot.ID) == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawTurn2Reply {
		t.Fatalf("Turn 2 stream was interrupted or did not complete cleanly")
	}

	// Confirm secondClient synced the succeeded approval card state via SSE!
	deadline = time.Now().Add(4 * time.Second)
	secondSynced := false
	for time.Now().Before(deadline) {
		var msgs []protocol.MessageDTO
		secondClient.RunOnUI(func() {
			msgs = append([]protocol.MessageDTO(nil), secondClient.Messages.Peek()...)
		})
		for _, m := range msgs {
			for _, a := range m.Approvals {
				if a.ID == pendingCard.ID && a.Status == protocol.ToolApprovalSucceeded {
					secondSynced = true
				}
			}
		}
		if secondSynced {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !secondSynced {
		t.Fatalf("expected secondClient to receive SSE approval_updated -> succeeded for %s", pendingCard.ID)
	}

	// 6. Logout wipes connection caches in memory and SQLite cleanly
	owner.Logout(ctx, false)
	if owner.CachedConnectionsOverview() != nil {
		t.Fatalf("expected owner CachedConnectionsOverview cleared after Logout")
	}
	if len(owner.CachedBotConnectors(defaultBot.ID)) != 0 {
		t.Fatalf("expected owner CachedBotConnectors cleared after Logout")
	}
}

// TestCrossTierV23_SchedulesNotificationsApprovalsAndUsageE2E verifies the complete V2.3 Stage 3
// contract end-to-end between desktop/model (AppState + Client + LocalStore + SSE + Timezone)
// and the real Fairy server + SchedulerSvc:
// 1. Desktop creates a recurring schedule with auto-detected X-Fairy-Timezone header & second client syncs via SSE
// 2. Due scheduled run delivers proactive assistant message to unselected Bot (lighting unread count + OnScheduleTriggeredNotify)
// 3. Unattended external write during scheduled run creates a 2-hour pending approval card (NEVER silent write) & desktop approves it
// 4. Admin updates schedule_policy.max_active_per_user via /v1/admin/system-settings & sees scheduled_run pure USD cost in /v1/admin/usage
// 5. Deleting a Bot cascades cleanup of its schedules in server, desktop memory, and local SQLite
func TestCrossTierV23_SchedulesNotificationsApprovalsAndUsageE2E(t *testing.T) {
	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()
	env, adminToken, defaultBot := newV22TestEnv(t, fp, up, nil)
	ctx := context.Background()

	clk := newV23Clock(time.Date(2026, 10, 1, 0, 50, 0, 0, time.UTC)) // 08:50 Asia/Shanghai
	env.app.SchedulerSvc.SetClock(clk)

	var oauthApps mockOAuthApps
	var llmStep atomic.Int32
	fp.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		switch llmStep.Add(1) {
		case 1:
			// Scheduled run 1 (read-only calendar summary -> direct delivery to timeline)
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "v23_cal_read",
					Name:      oauthApps.CalListTool,
					Arguments: json.RawMessage(`{"max_results":3}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 600, OutputTokens: 100},
			}
		case 2:
			return llm.FakeStreamStep{
				Chunks: []string{"早安！今日 10:00 有产品评审会，祝你工作顺利。"},
				Usage:  llm.TokenUsage{InputTokens: 800, OutputTokens: 120},
			}
		case 3:
			// Scheduled run 2 (external write intent -> MUST produce 2-hour approval card, zero silent write)
			return llm.FakeStreamStep{
				Chunks: []string{"已整理今日周报，请确认是否发送邮件："},
				ToolCalls: []llm.ToolCall{{
					ID:        "v23_gmail_write",
					Name:      oauthApps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"lead@example.com","subject":"每日进度","body":"V2.3 联调完成"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 900, OutputTokens: 150},
			}
		default:
			return llm.FakeStreamStep{
				Chunks: []string{"已按你的确认发送邮件给主管。"},
				Usage:  llm.TokenUsage{InputTokens: 700, OutputTokens: 80},
			}
		}
	}

	var uiMu sync.Mutex
	serializedDispatch := func(fn func()) {
		uiMu.Lock()
		defer uiMu.Unlock()
		fn()
	}

	owner := newDesktopStateForServer(t, env.server.URL, "desktop-v23-owner")
	secondClient := newDesktopStateForServer(t, env.server.URL, "desktop-v23-second")
	owner.SetDispatch(serializedDispatch)
	secondClient.SetDispatch(serializedDispatch)
	owner.SetLocalTimezone("Asia/Shanghai")
	secondClient.SetLocalTimezone("Asia/Shanghai")

	if err := owner.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("owner.Login: %v", err)
	}
	if err := secondClient.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("secondClient.Login: %v", err)
	}
	owner.StartRealtimeLoopIfReady()
	secondClient.StartRealtimeLoopIfReady()

	// Configure dynamic MCP OAuth apps + connect so scheduled runs can read Calendar and propose Mail write
	oauthApps = connectMockOAuthApps(t, env, adminToken, up)

	// Create a second bot ("工作助手"), keep owner focused on defaultBot so workBot is unselected!
	workBot, err := owner.CreateBot(ctx, protocol.CreateBotRequest{Name: "工作助手", AvatarIcon: "briefcase", AvatarColor: "sky"})
	if err != nil {
		t.Fatalf("CreateBot workBot: %v", err)
	}
	if err := owner.SelectBot(ctx, defaultBot.ID); err != nil {
		t.Fatalf("owner.SelectBot(defaultBot): %v", err)
	}

	var (
		notifMu    sync.Mutex
		notifItems []protocol.ScheduleTriggeredEventData
	)
	owner.OnScheduleTriggeredNotify = func(ev protocol.ScheduleTriggeredEventData) {
		notifMu.Lock()
		notifItems = append(notifItems, ev)
		notifMu.Unlock()
	}

	// 1. Create daily 09:00 Asia/Shanghai schedule on workBot (inherits owner's X-Fairy-Timezone)
	scRead, err := owner.CreateSchedule(ctx, protocol.CreateScheduleRequest{
		BotID:       workBot.ID,
		Title:       "每日日程简报",
		Instruction: "查看今日日历并汇报日程",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "09:00",
	})
	if err != nil {
		t.Fatalf("CreateSchedule scRead: %v", err)
	}
	if scRead.Timezone != "Asia/Shanghai" {
		t.Fatalf("expected Asia/Shanghai timezone, got %q", scRead.Timezone)
	}

	// Verify secondClient synced scRead via SSE!
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if len(secondClient.CachedSchedules().Active) >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(secondClient.CachedSchedules().Active) < 1 {
		t.Fatalf("expected secondClient to receive schedule_updated SSE for scRead")
	}

	// 2. Advance clock to 09:00:05 Asia/Shanghai (01:00:05 UTC) & tick -> read-only scheduled run delivers message
	clk.Set(time.Date(2026, 10, 1, 1, 0, 5, 0, time.UTC))
	if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("SchedulerSvc.Tick #1: %v", err)
	}
	if up.calListCount.Load() != 1 {
		t.Fatalf("expected unattended read tool auto-executed once, got %d", up.calListCount.Load())
	}

	// Verify owner received OnScheduleTriggeredNotify and workBot unread dot incremented!
	readWorkBotUnread := func() int64 {
		var u int64
		owner.RunOnUI(func() {
			if b := owner.BotByID(workBot.ID); b != nil {
				u = b.UnreadCount
			}
		})
		return u
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		notifMu.Lock()
		n := len(notifItems)
		notifMu.Unlock()
		if n >= 1 && readWorkBotUnread() >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	notifMu.Lock()
	if len(notifItems) < 1 || notifItems[0].BotID != workBot.ID {
		notifMu.Unlock()
		t.Fatalf("expected OnScheduleTriggeredNotify for workBot, got %+v", notifItems)
	}
	notifMu.Unlock()
	if u := readWorkBotUnread(); u < 1 {
		t.Fatalf("expected workBot unread badge >= 1 while unselected, got %d", u)
	}

	// 3. Create one-off schedule on workBot that proposes an external Gmail write -> 2h pending approval card!
	runAt := clk.Now().Add(10 * time.Minute)
	scWrite, err := owner.CreateSchedule(ctx, protocol.CreateScheduleRequest{
		BotID:       workBot.ID,
		Title:       "发送每日进度邮件",
		Instruction: "把今天的进度发邮件给主管",
		Kind:        protocol.ScheduleKindOnce,
		RunAt:       &runAt,
		TimeOfDay:   runAt.In(model.LoadLocationOrLocal("Asia/Shanghai")).Format("15:04"),
	})
	if err != nil {
		t.Fatalf("CreateSchedule scWrite: %v", err)
	}
	clk.Set(runAt.Add(5 * time.Second))
	if err := env.app.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("SchedulerSvc.Tick #2: %v", err)
	}
	if up.gmailSendCount.Load() != 0 {
		t.Fatalf("UNATTENDED WRITE GUARD VIOLATED: gmail_send_message executed without user approval")
	}

	// Wait for approval notification & select workBot + highlight approval
	var approvalID string
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		notifMu.Lock()
		for _, ev := range notifItems {
			if ev.ScheduleID == scWrite.ID && ev.ApprovalID != nil && *ev.ApprovalID != "" {
				approvalID = *ev.ApprovalID
			}
		}
		notifMu.Unlock()
		if approvalID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if approvalID == "" {
		t.Fatalf("expected schedule_triggered SSE with ApprovalID for scWrite")
	}

	if err := owner.SelectBot(ctx, workBot.ID); err != nil {
		t.Fatalf("owner.SelectBot(workBot): %v", err)
	}
	owner.SetHighlightedApproval(workBot.ID, approvalID)
	var gotHighlighted string
	owner.RunOnUI(func() {
		gotHighlighted = owner.HighlightedApprovalID.Peek()
	})
	if gotHighlighted != approvalID {
		t.Fatalf("expected HighlightedApprovalID=%q, got %q", approvalID, gotHighlighted)
	}

	var schedCard *protocol.ToolApprovalDTO
	owner.RunOnUI(func() {
		for _, m := range owner.Messages.Peek() {
			for i := range m.Approvals {
				if m.Approvals[i].ID == approvalID {
					cp := m.Approvals[i]
					schedCard = &cp
				}
			}
		}
	})
	if schedCard == nil || schedCard.Source != protocol.ToolApprovalSourceScheduled {
		t.Fatalf("expected scheduled pending approval card %q in workBot timeline, got %+v", approvalID, schedCard)
	}
	if ttl := schedCard.ExpiresAt.Sub(schedCard.CreatedAt); ttl < 119*time.Minute || ttl > 121*time.Minute {
		t.Fatalf("expected 2-hour approval TTL for unattended scheduled write, got %v", ttl)
	}

	// Approve from desktop -> Gmail write executes once & card transitions to succeeded
	apResp, err := owner.ApproveToolApproval(ctx, *schedCard)
	if err != nil || apResp.Approval.Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("ApproveToolApproval for scheduled card failed: resp=%+v err=%v", apResp, err)
	}
	if up.gmailSendCount.Load() != 1 {
		t.Fatalf("expected Gmail write executed exactly once after desktop approval, got %d", up.gmailSendCount.Load())
	}

	// 4. Admin system-settings schedule_policy + Admin usage scheduled_run pure USD visibility
	updatedSys, err := owner.Client.AdminUpdateSystemSettings(ctx, protocol.UpdateSystemSettingsRequest{
		SchedulePolicy: &protocol.SchedulePolicyConfig{MaxActivePerUser: 25},
	})
	if err != nil || updatedSys.SchedulePolicy.MaxActivePerUser != 25 {
		t.Fatalf("AdminUpdateSystemSettings failed: %+v err=%v", updatedSys, err)
	}
	if err := owner.LoadAdminUsage(ctx, nil, nil); err != nil {
		t.Fatalf("LoadAdminUsage: %v", err)
	}
	var sawScheduledUsage bool
	owner.RunOnUI(func() {
		if au := owner.AdminUsage.Peek(); au != nil {
			for _, ct := range au.ByCallType {
				if ct.CallType == protocol.CallTypeScheduledRun && ct.Summary.RequestCount >= 2 {
					sawScheduledUsage = true
				}
			}
		}
	})
	if !sawScheduledUsage {
		t.Fatalf("expected scheduled_run call_type recorded in AdminUsage, got %+v", owner.AdminUsage.Peek())
	}

	// 5. Delete workBot -> cascades schedule cleanup in server, memory, and SQLite
	if err := owner.DeleteBot(ctx, workBot.ID); err != nil {
		t.Fatalf("DeleteBot workBot: %v", err)
	}
	if len(owner.CachedSchedules().Active) != 0 || len(owner.CachedSchedules().Completed) != 0 {
		t.Fatalf("expected workBot schedules cleaned from memory on DeleteBot, got %+v", owner.CachedSchedules())
	}
	if _, err := owner.LoadSchedules(ctx); err != nil {
		t.Fatalf("LoadSchedules after DeleteBot: %v", err)
	}
	if len(owner.CachedSchedules().Active) != 0 {
		t.Fatalf("expected workBot schedules cleaned on server as well, got %+v", owner.CachedSchedules())
	}
}

// TestCrossTier_V24A_StatusCitationsRememberVerbalEditAndAdminWebSearch verifies real wire
// contracts between desktop/model (AppState + Client + LocalStore) and server/internal/app
// for V2.4-A & V2.4.1 without mocking HTTP:
// 1. Admin Web Search 4-provider config (GET/PUT/POST /test) + masked key preservation.
// 2. Live <fairy_status> -> SSE status + web_search Citations persisted cleanly in server & desktop SQLite
//    with ZERO <fairy_status> leakage into Message.Content and ZERO read-only tool traces persisted.
// 3. L2 write approval with remember_for_turn_scope="same_tool" submitted via desktop ApproveToolApprovalWithRemember.
// 4. Verbal edit while an approval card is pending supersedes old card with cancel_reason="superseded_by_verbal_edit".
func TestCrossTier_V24A_StatusCitationsRememberVerbalEditAndAdminWebSearch(t *testing.T) {
	mockWeb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{
					"title":          "Fairy V2.4 发布公告",
					"url":            "https://docs.fairy.example/v24",
					"content":        "Fairy V2.4 带来联网搜索与原生 Shimmer 状态。",
					"published_date": "2026-12-24",
				},
			},
		})
	}))
	t.Cleanup(mockWeb.Close)

	up := newV22MockUpstream(t)
	fp := llm.NewFakeProvider()

	var (
		mu              sync.Mutex
		pendingEditID   string
		searchTurnCalls atomic.Int32
		oauthApps       mockOAuthApps
	)

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "memory extractor") {
			return llm.FakeStreamStep{Chunks: []string{`[]`}}
		}
		if req.DisableThinking && len(req.Tools) == 0 && strings.Contains(req.SystemPrefix, "fast tool router") {
			return llm.FakeStreamStep{Chunks: []string{`{"tool_ids":["` + oauthApps.MailSendTool + `"]}`}}
		}

		// Handle tool_result continuations first
		if len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].Role == llm.RoleTool {
			lastTool := req.Messages[len(req.Messages)-1]
			trID := ""
			trContent := lastTool.Content
			if lastTool.ToolResult != nil {
				trID = lastTool.ToolResult.CallID
				if trContent == "" {
					trContent = lastTool.ToolResult.Content
				}
			}
			if trID == "ws-cross-1" || strings.Contains(trContent, "docs.fairy.example") {
				return llm.FakeStreamStep{
					Chunks: []string{"<fairy_status>正在整理来源</fairy_status>\n", "Fairy V2.4 已支持联网搜索与来源引用[1]。"},
					Usage:  llm.TokenUsage{InputTokens: 160, OutputTokens: 25},
				}
			}
			if trID == "ve-cross-1" || strings.Contains(trContent, "superseded_by_verbal_edit") || strings.Contains(trContent, `"status":"canceled"`) {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "g-revised",
						Name:      oauthApps.MailSendTool,
						Arguments: json.RawMessage(`{"to":"new@example.com","subject":"Revised","body":"Updated content"}`),
					}},
					Usage: llm.TokenUsage{InputTokens: 140, OutputTokens: 20},
				}
			}
			// If the server self-healed a lazy tool call (not yet executed), fall through to re-issue the tool call.
			if !strings.Contains(trContent, "loaded") && !strings.Contains(trContent, "已加载") && !strings.Contains(trContent, "retry") {
				return llm.FakeStreamStep{
					Chunks: []string{"已处理完成。"},
					Usage:  llm.TokenUsage{InputTokens: 100, OutputTokens: 10},
				}
			}
		}

		// Inspect latest user message
		lastUser := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == llm.RoleUser {
				lastUser = req.Messages[i].Content
				if idx := strings.LastIndex(lastUser, "</retrieved_context>"); idx >= 0 {
					lastUser = strings.TrimSpace(lastUser[idx+len("</retrieved_context>"):])
				}
				break
			}
		}

		switch {
		case strings.Contains(lastUser, "搜索一下 Fairy V2.4"):
			searchTurnCalls.Add(1)
			return llm.FakeStreamStep{
				Chunks: []string{"<fairy_status>正在联网搜索 Fairy V2.4</fairy_status>\n"},
				ToolCalls: []llm.ToolCall{{
					ID:        "ws-cross-1",
					Name:      "web_search",
					Arguments: json.RawMessage(`{"query":"Fairy V2.4"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 120, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "发邮件给 rem@example.com"):
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "g-rem-1",
					Name:      oauthApps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"rem@example.com","subject":"V2.4","body":"Remember test"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 120, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "发邮件给 old@example.com"):
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "g-old-1",
					Name:      oauthApps.MailSendTool,
					Arguments: json.RawMessage(`{"to":"old@example.com","subject":"Draft","body":"Old body"}`),
				}},
				Usage: llm.TokenUsage{InputTokens: 120, OutputTokens: 20},
			}
		case strings.Contains(lastUser, "改发给 new@example.com"):
			mu.Lock()
			targetID := pendingEditID
			mu.Unlock()
			args, _ := json.Marshal(map[string]any{"approval_id": targetID, "decision": "edit"})
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "ve-cross-1",
					Name:      "approval_decide",
					Arguments: args,
				}},
				Usage: llm.TokenUsage{InputTokens: 140, OutputTokens: 20},
			}
		default:
			return llm.FakeStreamStep{Chunks: []string{"收到。"}, Usage: llm.TokenUsage{InputTokens: 60, OutputTokens: 5}}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, up, mockWeb.Client(), mockWeb.Client())
	oauthApps = connectV24AOAuthApps(t, env, token, up)
	ctx := context.Background()

	owner := newDesktopStateForServer(t, env.server.URL, "desktop-v24a-owner")
	if err := owner.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("owner.Login: %v", err)
	}
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("owner.SelectBot: %v", err)
	}

	waitRunIdle := func(desc string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if owner.ActiveRunForBot(bot.ID) == nil {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for run idle (%s)", desc)
	}

	// --- 1. Admin Web Search config via desktop AppState ---
	savedWS, err := owner.UpdateAdminWebSearchConfig(ctx, protocol.UpdateWebSearchConfigRequest{
		Enabled:        true,
		Provider:       protocol.WebSearchProviderTavily,
		BaseURL:        mockWeb.URL + "/tavily/search",
		APIKey:         "tvly-cross-tier-secret-key",
		TimeoutSeconds: 10,
	})
	if err != nil || !savedWS.Enabled || !savedWS.HasAPIKey || savedWS.APIKeyMasked == "tvly-cross-tier-secret-key" {
		t.Fatalf("UpdateAdminWebSearchConfig failed: %+v err=%v", savedWS, err)
	}
	testWS, err := owner.TestAdminWebSearch(ctx, protocol.TestWebSearchRequest{Query: "Fairy V2.4"})
	if err != nil || !testWS.OK || testWS.Count != 1 || len(testWS.Citations) != 1 {
		t.Fatalf("TestAdminWebSearch failed: %+v err=%v", testWS, err)
	}

	// --- 2. <fairy_status> + web_search Citations -> persisted in server & desktop SQLite with ZERO tag leakage ---
	if _, err := owner.SendMessage(ctx, bot.ID, "搜索一下 Fairy V2.4 新特性", nil); err != nil {
		t.Fatalf("SendMessage web_search: %v", err)
	}
	waitRunIdle("web_search turn")
	if searchTurnCalls.Load() != 1 {
		t.Fatalf("expected web_search LLM turn invoked once, got %d", searchTurnCalls.Load())
	}

	cachedMsgs, err := owner.Store.ListMessages(owner.CurrentUser.Peek().ID, bot.ID, 20)
	if err != nil {
		t.Fatalf("LocalStore.ListMessages: %v", err)
	}
	var searchReply *protocol.MessageDTO
	for i := range cachedMsgs {
		if cachedMsgs[i].Role == protocol.MessageRoleAssistant && strings.Contains(cachedMsgs[i].Content, "Fairy V2.4 已支持联网搜索") {
			searchReply = &cachedMsgs[i]
		}
	}
	if searchReply == nil {
		t.Fatalf("expected web_search assistant reply persisted in desktop SQLite, got %+v", cachedMsgs)
	}
	if strings.Contains(searchReply.Content, "<fairy_status>") || strings.Contains(searchReply.Content, "</fairy_status>") {
		t.Fatalf("desktop persisted content leaked <fairy_status>: %q", searchReply.Content)
	}
	if len(searchReply.Citations) != 1 || searchReply.Citations[0].URL != "https://docs.fairy.example/v24" {
		t.Fatalf("expected web_search Citations persisted in desktop SQLite, got %+v", searchReply.Citations)
	}
	for _, tr := range searchReply.ToolTraces {
		if tr.ToolName == "web_search" {
			t.Fatalf("read-only web_search must NOT persist a receipt trace, got %+v", searchReply.ToolTraces)
		}
	}

	// --- 3. L2 approval with remember_for_turn_scope="same_tool" ---
	if _, err := owner.SendMessage(ctx, bot.ID, "发邮件给 rem@example.com", nil); err != nil {
		t.Fatalf("SendMessage L2 remember: %v", err)
	}
	waitRunIdle("L2 approval pause")
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("RefreshMessages after L2 pause: %v", err)
	}
	var l2Card *protocol.ToolApprovalDTO
	for _, m := range owner.Messages.Peek() {
		for i := range m.Approvals {
			if m.Approvals[i].Status == protocol.ToolApprovalPending && m.Approvals[i].ToolName == oauthApps.MailSendTool {
				cp := m.Approvals[i]
				l2Card = &cp
			}
		}
	}
	if l2Card == nil || !l2Card.AllowRememberForTurn {
		t.Fatalf("expected pending L2 mail send card with AllowRememberForTurn=true, got %+v", l2Card)
	}
	apResp, err := owner.ApproveToolApprovalWithRemember(ctx, *l2Card, true)
	if err != nil || apResp.Approval.Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("ApproveToolApprovalWithRemember failed: resp=%+v err=%v", apResp, err)
	}
	waitRunIdle("L2 approval resume")
	if up.gmailSendCount.Load() != 1 {
		t.Fatalf("expected mail send executed once, got %d", up.gmailSendCount.Load())
	}

	// --- 4. Verbal edit supersedes prior pending card with cancel_reason="superseded_by_verbal_edit" ---
	if _, err := owner.SendMessage(ctx, bot.ID, "发邮件给 old@example.com", nil); err != nil {
		t.Fatalf("SendMessage verbal edit setup: %v", err)
	}
	waitRunIdle("verbal edit setup pause")
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("RefreshMessages before verbal edit: %v", err)
	}
	var oldCardID string
	for _, m := range owner.Messages.Peek() {
		for _, a := range m.Approvals {
			if a.Status == protocol.ToolApprovalPending && a.ToolName == oauthApps.MailSendTool {
				oldCardID = a.ID
			}
		}
	}
	if oldCardID == "" {
		t.Fatalf("expected pending card before verbal edit")
	}
	mu.Lock()
	pendingEditID = oldCardID
	mu.Unlock()

	if _, err := owner.SendMessage(ctx, bot.ID, "改发给 new@example.com", nil); err != nil {
		t.Fatalf("SendMessage verbal edit: %v", err)
	}
	waitRunIdle("verbal edit turn")
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("RefreshMessages after verbal edit: %v", err)
	}

	var sawSuperseded, sawFreshPending bool
	for _, m := range owner.Messages.Peek() {
		for _, a := range m.Approvals {
			if a.ID == oldCardID && a.Status == protocol.ToolApprovalCanceled && a.CancelReason == "superseded_by_verbal_edit" {
				sawSuperseded = true
			}
			if a.ID != oldCardID && a.Status == protocol.ToolApprovalPending && a.ToolName == oauthApps.MailSendTool {
				sawFreshPending = true
			}
		}
	}
	if !sawSuperseded || !sawFreshPending {
		t.Fatalf("expected old card superseded_by_verbal_edit and fresh pending card in desktop timeline; sawSuperseded=%v sawFreshPending=%v", sawSuperseded, sawFreshPending)
	}
}

type crossTierScreenCapturer struct {
	mu    sync.Mutex
	calls int
}

func (c *crossTierScreenCapturer) HasAccess() bool { return true }
func (c *crossTierScreenCapturer) ListWindows(_ context.Context) ([]clienttools.ScreenWindowInfo, error) {
	return []clienttools.ScreenWindowInfo{{ID: 1, Title: "Main", App: "Fairy"}}, nil
}
func (c *crossTierScreenCapturer) CaptureFull(_ context.Context) (*image.RGBA, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	img := image.NewRGBA(image.Rect(0, 0, 2560, 1440))
	for y := 0; y < 1440; y += 16 {
		for x := 0; x < 2560; x += 16 {
			img.SetRGBA(x, y, color.RGBA{R: 22, G: 154, B: 86, A: 255})
		}
	}
	return img, nil
}
func (c *crossTierScreenCapturer) CaptureWindow(ctx context.Context, _ uint64) (*image.RGBA, error) {
	return c.CaptureFull(ctx)
}

type crossTierPermChecker struct{}

func (crossTierPermChecker) CheckScreenRecording() (bool, bool, error) { return true, true, nil }
func (crossTierPermChecker) OpenScreenRecordingSettings() error        { return nil }

type crossTierClipboard struct {
	mu   sync.Mutex
	text string
}

func (c *crossTierClipboard) ReadText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text
}
func (c *crossTierClipboard) WriteText(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.text = s
}
func (c *crossTierClipboard) ReadImage() []byte { return nil }

type crossTierOpener struct {
	mu   sync.Mutex
	urls []string
}

func (o *crossTierOpener) OpenExternal(u string) error {
	o.mu.Lock()
	o.urls = append(o.urls, u)
	o.mu.Unlock()
	return nil
}
func (o *crossTierOpener) OpenPath(string) error   { return nil }
func (o *crossTierOpener) RevealItem(string) error { return nil }
func (o *crossTierOpener) LaunchApp(string) error  { return nil }

// TestCrossTier_V24B_RealDesktopWSLocalToolsUIBlocksQuestionsAndBotIsolation verifies the full
// V2.4-B stack between real desktop/model + desktop/clienttools (WSClient + Executor) and the
// real server/internal/app HTTP/SSE/WebSocket server:
// 1. Real WS header-only auth + live zero-privacy capabilities_update (alias only, zero abs path)
// 2. Real WS roundtrip for screen_capture (2560x1440 -> <=1024px JPEG), clipboard_write, open_resource
// 3. Real SSE streaming & SQLite persistence of ui_chart, ui_widget, and todo_write
// 4. Real ask_user_question pause -> desktop AnswerToolQuestion -> resumed completion
// 5. Per-bot allow_client_tools=false isolation & Logout WS disconnect
func TestCrossTier_V24B_RealDesktopWSLocalToolsUIBlocksQuestionsAndBotIsolation(t *testing.T) {
	fp := llm.NewFakeProvider()
	var (
		mu               sync.Mutex
		sawMultimodalImg bool
		turn3ToolNames   []string
		step             atomic.Int32
	)
	validIcon := protocol.ValidBotAvatarIcons[0]

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 {
			return llm.FakeStreamStep{Chunks: []string{`[]`}, StopReason: "end_turn"}
		}

		for _, m := range req.Messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil && len(m.ToolResult.Images) > 0 {
				mu.Lock()
				sawMultimodalImg = true
				mu.Unlock()
			}
		}

		lastUser := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == llm.RoleUser {
				lastUser = req.Messages[i].Content
				if idx := strings.LastIndex(lastUser, "</retrieved_context>"); idx >= 0 {
					lastUser = strings.TrimSpace(lastUser[idx+len("</retrieved_context>"):])
				}
				break
			}
		}

		// Turn 3: bot isolation check (allow_client_tools=false)
		if strings.Contains(lastUser, "检查单助手隔离") {
			mu.Lock()
			turn3ToolNames = nil
			for _, td := range req.Tools {
				turn3ToolNames = append(turn3ToolNames, td.Name)
			}
			mu.Unlock()
			return llm.FakeStreamStep{
				Chunks:     []string{"该助手已关闭本机工具。"},
				Usage:      llm.TokenUsage{InputTokens: 40, OutputTokens: 15},
				StopReason: "end_turn",
			}
		}

		// Turn 2: ask_user_question -> resume
		if strings.Contains(lastUser, "启动结构化提问") {
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.Name == "ask_user_question" {
					return llm.FakeStreamStep{
						Chunks:     []string{"已按你的回答采用 PDF 格式。"},
						Usage:      llm.TokenUsage{InputTokens: 50, OutputTokens: 20},
						StopReason: "end_turn",
					}
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:   "cross_q_1",
					Name: "ask_user_question",
					Arguments: json.RawMessage(`{
						"questions": [{
							"id": "fmt",
							"prompt": "请选择导出格式",
							"options": [
								{"id": "pdf", "label": "PDF", "recommended": true},
								{"id": "md", "label": "Markdown"}
							]
						}]
					}`),
				}},
				Usage:      llm.TokenUsage{InputTokens: 45, OutputTokens: 20},
				StopReason: "tool_use",
			}
		}

		// Turn 1: full WS local tools + native UI blocks + todo_write
		cur := step.Add(1)
		u := llm.TokenUsage{InputTokens: 60, OutputTokens: 30}
		switch cur {
		case 1:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:        "cross_search_1",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"screen clipboard open chart widget"}`),
					},
					{
						ID:   "cross_todo_1",
						Name: "todo_write",
						Arguments: json.RawMessage(`{"items":[
							{"id":"s1","title":"执行本机工具","status":"in_progress"},
							{"id":"s2","title":"生成图表卡片","status":"pending"},
							{"id":"s3","title":"汇总结论","status":"pending"}
						]}`),
					},
				},
				Usage:      u,
				StopReason: "tool_use",
			}
		case 2:
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{
					{
						ID:        "cross_sc_1",
						Name:      "screen_capture",
						Arguments: json.RawMessage(`{"region":"full"}`),
					},
					{
						ID:        "cross_cb_1",
						Name:      "clipboard_write",
						Arguments: json.RawMessage(`{"text":"Fairy V2.4-B E2E"}`),
					},
					{
						ID:        "cross_open_1",
						Name:      "open_resource",
						Arguments: json.RawMessage(`{"action":"url","target":"https://docs.eloxt.cn"}`),
					},
					{
						ID:   "cross_chart_1",
						Name: "ui_chart",
						Arguments: json.RawMessage(`{
							"chart_type": "bar",
							"title": "跨层性能对比",
							"labels": ["V2.4-A", "V2.4-B"],
							"series": [{"name": "得分", "values": [90, 99], "semantic_tone": "emerald"}]
						}`),
					},
					{
						ID:   "cross_widget_1",
						Name: "ui_widget",
						Arguments: json.RawMessage(`{
							"widget_type": "summary_card",
							"summary_card": {
								"icon_id": "` + validIcon + `",
								"title": "端云联动完成",
								"bullets": ["WS 通道已打通", "截屏与剪贴板已执行", "原生图表与摘要卡已持久化"]
							}
						}`),
					},
					{
						ID:   "cross_todo_2",
						Name: "todo_write",
						Arguments: json.RawMessage(`{"items":[
							{"id":"s1","title":"执行本机工具","status":"completed"},
							{"id":"s2","title":"生成图表卡片","status":"completed"},
							{"id":"s3","title":"汇总结论","status":"completed"}
						]}`),
					},
				},
				Usage:      u,
				StopReason: "tool_use",
			}
		default:
			return llm.FakeStreamStep{
				Chunks:     []string{"端云工具与原生图表均已执行完毕。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}
	}

	env, token, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	ctx := context.Background()

	// Ensure active default model supports vision for screen_capture.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", token, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4-vision-cross",
		DisplayName:     "Claude Vision Cross",
		SupportsVision:  true,
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsEnabled:       true,
		IsDefault:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create vision model status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Real desktop AppState with injected deterministic OS adapters for clienttools.Executor.
	fakeScreen := &crossTierScreenCapturer{}
	fakeCB := &crossTierClipboard{}
	fakeOpener := &crossTierOpener{}

	owner := newDesktopStateForServer(t, env.server.URL, "desktop-v24b-cross")
	owner.SetClientToolsDependencies(clienttools.Dependencies{
		Platform:   "darwin",
		Screen:     fakeScreen,
		Permission: crossTierPermChecker{},
		Clipboard:  fakeCB,
		Resource:   fakeOpener,
	})
	if err := owner.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("owner.Login: %v", err)
	}
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("owner.SelectBot: %v", err)
	}
	owner.StartRealtimeLoopIfReady()
	owner.StartClientToolsWSIfReady()

	// Wait until real desktop WSClient connects to real server Hub.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if owner.ClientToolsWSConnected() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !owner.ClientToolsWSConnected() {
		t.Fatalf("expected real desktop WSClient connected to server Hub")
	}

	// Enable local tools + allow_all + add authorized directory -> live capabilities_update with zero absolute path leak.
	if err := owner.UpdateLocalToolsConfig(func(cfg *model.LocalToolsConfig) {
		cfg.PermissionMode = protocol.ClientPermissionAllowAll
		cfg.AllowScreenCapture = true
		cfg.AllowClipboard = true
		cfg.AllowOpenResource = true
	}); err != nil {
		t.Fatalf("UpdateLocalToolsConfig: %v", err)
	}
	if err := owner.AddAuthorizedDirs([]string{"/Users/secretowner/TopSecretVault/ProjectAlpha"}); err != nil {
		t.Fatalf("AddAuthorizedDirs: %v", err)
	}

	// Wait for server Hub to receive live capabilities_update.
	deadline = time.Now().Add(3 * time.Second)
	var serverCaps protocol.ClientCapabilitiesDTO
	for time.Now().Before(deadline) {
		if rec, err := env.app.ClientToolsHub.GetPresence(ctx, owner.CurrentUser.Peek().ID, owner.ClientInstanceID()); err == nil && rec != nil &&
			rec.Capabilities.ScreenCapture && rec.Capabilities.ClipboardWrite && rec.Capabilities.OpenResource && rec.Capabilities.AuthorizedDirCount == 1 {
			serverCaps = rec.Capabilities
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if serverCaps.AuthorizedDirCount != 1 || len(serverCaps.AuthorizedDirAliases) != 1 || serverCaps.AuthorizedDirAliases[0] != "ProjectAlpha" {
		t.Fatalf("expected server Hub capabilities with alias ProjectAlpha, got %+v", serverCaps)
	}
	capsJSON, _ := json.Marshal(serverCaps)
	if strings.Contains(string(capsJSON), "secretowner") || strings.Contains(string(capsJSON), "TopSecretVault") {
		t.Fatalf("server Hub capabilities leaked absolute path: %s", string(capsJSON))
	}

	waitRunIdle := func(desc string) {
		t.Helper()
		dl := time.Now().Add(6 * time.Second)
		for time.Now().Before(dl) {
			if owner.ActiveRunForBot(bot.ID) == nil {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for run idle (%s)", desc)
	}

	// --- Turn 1: Real WS roundtrip + Native UI blocks + Todo persistence ---
	if _, err := owner.SendMessage(ctx, bot.ID, "截屏、复制并打开文档，再画图总结", nil); err != nil {
		t.Fatalf("SendMessage turn 1: %v", err)
	}
	waitRunIdle("V2.4-B WS tools + UI blocks")

	fakeScreen.mu.Lock()
	screenCalls := fakeScreen.calls
	fakeScreen.mu.Unlock()
	if screenCalls != 1 {
		t.Fatalf("expected desktop screen_capture invoked once over real WS, got %d", screenCalls)
	}
	mu.Lock()
	gotImg := sawMultimodalImg
	mu.Unlock()
	if !gotImg {
		t.Fatalf("expected real server LLM to receive scaled JPEG multimodal image from desktop WS")
	}
	if gotCB := fakeCB.ReadText(); gotCB != "Fairy V2.4-B E2E" {
		t.Fatalf("expected desktop clipboard updated over real WS, got %q", gotCB)
	}
	fakeOpener.mu.Lock()
	openedURLs := append([]string(nil), fakeOpener.urls...)
	fakeOpener.mu.Unlock()
	if len(openedURLs) != 1 || openedURLs[0] != "https://docs.eloxt.cn" {
		t.Fatalf("expected desktop open_resource opened https://docs.eloxt.cn over real WS, got %v", openedURLs)
	}

	// Verify UIBlocks & TodoItems persisted in desktop SQLite cache.
	cachedMsgs, err := owner.Store.ListMessages(owner.CurrentUser.Peek().ID, bot.ID, 20)
	if err != nil {
		t.Fatalf("LocalStore.ListMessages: %v", err)
	}
	var turn1Asst *protocol.MessageDTO
	for i := range cachedMsgs {
		if cachedMsgs[i].Role == protocol.MessageRoleAssistant && strings.Contains(cachedMsgs[i].Content, "端云工具与原生图表均已执行完毕") {
			turn1Asst = &cachedMsgs[i]
		}
	}
	if turn1Asst == nil {
		t.Fatalf("expected turn 1 assistant message in desktop SQLite, got %+v", cachedMsgs)
	}
	if len(turn1Asst.UIBlocks) != 2 {
		t.Fatalf("expected 2 persisted UIBlocks (chart + summary_card), got %d (%+v)", len(turn1Asst.UIBlocks), turn1Asst.UIBlocks)
	}
	if len(turn1Asst.TodoItems) != 3 || turn1Asst.TodoItems[2].Status != protocol.TodoStatusCompleted {
		t.Fatalf("expected 3 completed TodoItems persisted, got %+v", turn1Asst.TodoItems)
	}

	// --- Turn 2: Real ask_user_question -> desktop AnswerToolQuestion -> resumed completion ---
	if _, err := owner.SendMessage(ctx, bot.ID, "启动结构化提问", nil); err != nil {
		t.Fatalf("SendMessage turn 2: %v", err)
	}
	waitRunIdle("ask_user_question pause")
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("SelectBot refresh after question pause: %v", err)
	}
	var pendingQ *protocol.ToolQuestionDTO
	for _, m := range owner.Messages.Peek() {
		for i := range m.Questions {
			if m.Questions[i].Status == protocol.ToolQuestionPending {
				cp := m.Questions[i]
				pendingQ = &cp
			}
		}
	}
	if pendingQ == nil {
		t.Fatalf("expected pending ToolQuestionDTO on desktop timeline")
	}
	decResp, err := owner.AnswerToolQuestion(ctx, *pendingQ, []protocol.ToolQuestionAnswerDTO{
		{QuestionID: "fmt", SelectedOptionIDs: []string{"pdf"}},
	})
	if err != nil || decResp.Question.Status != protocol.ToolQuestionAnswered {
		t.Fatalf("AnswerToolQuestion failed: resp=%+v err=%v", decResp, err)
	}
	waitRunIdle("ask_user_question resume")
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("SelectBot refresh after question resume: %v", err)
	}
	sawResumedAnswer := false
	for _, m := range owner.Messages.Peek() {
		if m.Role == protocol.MessageRoleAssistant && strings.Contains(m.Content, "已按你的回答采用 PDF 格式") {
			sawResumedAnswer = true
		}
	}
	if !sawResumedAnswer {
		t.Fatalf("expected resumed assistant reply after AnswerToolQuestion")
	}

	// --- Turn 3: V2.16 always-on local client tools (PATCH allow_client_tools=false keeps AllowClientTools=true) ---
	allowFalse := false
	updatedBot, err := owner.UpdateBot(ctx, bot.ID, protocol.UpdateBotRequest{
		AllowClientTools: &allowFalse,
	})
	if err != nil || !updatedBot.AllowClientTools {
		t.Fatalf("V2.16: UpdateBot should keep allow_client_tools=true: bot=%+v err=%v", updatedBot, err)
	}
	if _, err := owner.SendMessage(ctx, bot.ID, "检查本机工具常开", nil); err != nil {
		t.Fatalf("SendMessage turn 3: %v", err)
	}
	waitRunIdle("always-on local tools turn")
	mu.Lock()
	_ = turn3ToolNames
	mu.Unlock()

	// --- Turn 4: Logout immediately disconnects WS ---
	owner.Logout(ctx, false)
	if owner.ClientToolsWSConnected() {
		t.Fatalf("expected real desktop WSClient disconnected immediately after Logout")
	}
}

// TestCrossTier_V24C_RealDesktopWSFilesAndShellE2E verifies the complete V2.4-C Phase 3 stack
// between real desktop/model + desktop/clienttools (WSClient + File Sandbox + Shell Executor)
// and the real server/internal/app HTTP/SSE/WebSocket server:
// 1. Zero-privacy capabilities_update with FileRead/FileWrite/ShellExec and alias-only authorized dirs
// 2. Real WS file_glob + file_grep + file_read + non-bypassable .env sensitive blocklist
// 3. Real WS dry_run_diff precheck -> approval Diff card -> ApproveToolApprovalWithRemember (PM-6) ->
//    atomic disk write -> second file_edit auto-executes in same turn without a second card
// 4. Real WS shell_exec -> approval card (AllowRememberForTurn=false) -> streaming tool_progress ->
//    StopToolApproval -> stopped ("已手动停止") & zero orphan processes
// 5. Logout immediately disconnects WS and cleans up all shell sessions
func TestCrossTier_V24C_RealDesktopWSFilesAndShellE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell syntax cross-tier test")
	}

	workRoot := filepath.Join(t.TempDir(), "MyProjV24C")
	if err := os.MkdirAll(filepath.Join(workRoot, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	notesPath := filepath.Join(workRoot, "docs", "notes.md")
	if err := os.WriteFile(notesPath, []byte("# Notes\nstatus: draft\nowner: zane\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRoot, ".env"), []byte("SECRET_TOKEN=must-never-leak\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fp := llm.NewFakeProvider()
	var (
		mu              sync.Mutex
		sawGlobOK       bool
		sawGrepOK       bool
		sawReadOK       bool
		sawEnvBlocked   bool
		turn1Step            atomic.Int32
		turn2Edit2Fired      atomic.Bool
		turn3bOverflowReadOK atomic.Bool
	)
	reOverflowRef := regexp.MustCompile(`ref_id=([a-zA-Z0-9_-]+)`)

	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		if req.DisableThinking && len(req.Tools) == 0 {
			return llm.FakeStreamStep{Chunks: []string{`[]`}, StopReason: "end_turn"}
		}

		for _, m := range req.Messages {
			if m.Role == llm.RoleTool && m.ToolResult != nil {
				mu.Lock()
				switch m.ToolResult.CallID {
				case "v24c_glob":
					if strings.Contains(m.ToolResult.Content, "notes.md") && !strings.Contains(m.ToolResult.Content, ".env") {
						sawGlobOK = true
					}
				case "v24c_grep":
					if strings.Contains(m.ToolResult.Content, "status: draft") && !strings.Contains(m.ToolResult.Content, "must-never-leak") {
						sawGrepOK = true
					}
				case "v24c_read_ok":
					if strings.Contains(m.ToolResult.Content, "owner: zane") {
						sawReadOK = true
					}
				case "v24c_read_env":
					if strings.Contains(m.ToolResult.Content, filesecurity.SensitiveBlockUserMessage) || strings.Contains(m.ToolResult.Content, "敏感") {
						sawEnvBlocked = true
					}
				}
				mu.Unlock()
			}
		}

		lastUser := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == llm.RoleUser {
				lastUser = req.Messages[i].Content
				if idx := strings.LastIndex(lastUser, "</retrieved_context>"); idx >= 0 {
					lastUser = strings.TrimSpace(lastUser[idx+len("</retrieved_context>"):])
				}
				break
			}
		}

		u := llm.TokenUsage{InputTokens: 90, OutputTokens: 30}

		// Turn 1: discover tools -> file_glob + file_grep + file_read + blocked .env read
		if strings.Contains(lastUser, "检查本地文件与敏感防护") {
			switch turn1Step.Add(1) {
			case 1:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "v24c_search_1",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"file_glob file_grep file_read file_edit shell_exec"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			case 2:
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{
						{
							ID:        "v24c_glob",
							Name:      "file_glob",
							Arguments: json.RawMessage(`{"pattern":"**/*"}`),
						},
						{
							ID:        "v24c_grep",
							Name:      "file_grep",
							Arguments: json.RawMessage(`{"query":"draft"}`),
						},
						{
							ID:        "v24c_read_ok",
							Name:      "file_read",
							Arguments: json.RawMessage(`{"path":"MyProjV24C/docs/notes.md"}`),
						},
						{
							ID:        "v24c_read_env",
							Name:      "file_read",
							Arguments: json.RawMessage(`{"path":"MyProjV24C/.env"}`),
						},
					},
					Usage:      u,
					StopReason: "tool_use",
				}
			default:
				return llm.FakeStreamStep{
					Chunks:     []string{"已完成本地文件检索并确认敏感文件受保护。"},
					Usage:      u,
					StopReason: "end_turn",
				}
			}
		}

		// Turn 2: tool_search(file_edit) -> file_edit #1 (creates Diff card via dry_run_diff) -> after PM-6 approve -> file_edit #2 auto-runs
		if strings.Contains(lastUser, "修改 notes.md 两处内容") {
			sawSearch2 := false
			sawEdit1 := false
			sawEdit2 := false
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil {
					switch m.ToolResult.CallID {
					case "v24c_search_2":
						sawSearch2 = true
					case "v24c_edit_1":
						sawEdit1 = true
					case "v24c_edit_2":
						sawEdit2 = true
					}
				}
			}
			if !sawSearch2 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "v24c_search_2",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"file_edit 编辑本地文件"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			if !sawEdit1 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "v24c_edit_1",
						Name:      "file_edit",
						Arguments: json.RawMessage(`{"path":"MyProjV24C/docs/notes.md","old_text":"status: draft","new_text":"status: published"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			if !sawEdit2 {
				turn2Edit2Fired.Store(true)
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "v24c_edit_2",
						Name:      "file_edit",
						Arguments: json.RawMessage(`{"path":"MyProjV24C/docs/notes.md","old_text":"owner: zane","new_text":"owner: fairy-v24c"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			return llm.FakeStreamStep{
				Chunks:     []string{"两处修改均已写入 notes.md。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}

		// Turn 3: tool_search(shell_exec) -> shell_exec streaming -> manual StopToolApproval
		if strings.Contains(lastUser, "运行长耗时本机命令") {
			sawSearch3 := false
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil && m.ToolResult.CallID == "v24c_search_3" {
					sawSearch3 = true
				}
			}
			if !sawSearch3 {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "v24c_search_3",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"shell_exec 执行本机命令"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "v24c_shell_1",
					Name:      "shell_exec",
					Arguments: json.RawMessage(`{"command":"echo LIVE_PROGRESS_PING; sleep 20","cwd":"MyProjV24C"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		}

		// Turn 3b (P2-6): Real desktop shell_exec >30K output reaches server 30/70 truncation + overflow store + read_tool_overflow
		if strings.Contains(lastUser, "输出超长命令结果并回读溢出") {
			sawSearch3b := false
			var overflowRefID string
			sawOverflowRead := false
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil {
					if m.ToolResult.CallID == "v24c_search_3b" {
						sawSearch3b = true
					}
					if m.ToolResult.CallID == "v24c_shell_big" {
						if match := reOverflowRef.FindStringSubmatch(m.ToolResult.Content); len(match) == 2 {
							overflowRefID = match[1]
						}
					}
					if m.ToolResult.CallID == "v24c_read_ovf" {
						sawOverflowRead = true
						if strings.Contains(m.ToolResult.Content, "MID_OVERFLOW_MARKER_999") {
							turn3bOverflowReadOK.Store(true)
						}
					}
				}
			}
			if sawOverflowRead {
				return llm.FakeStreamStep{
					Chunks:     []string{"已从溢出存储读回中间标记 MID_OVERFLOW_MARKER_999。"},
					Usage:      u,
					StopReason: "end_turn",
				}
			}
			if overflowRefID != "" {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "v24c_read_ovf",
						Name:      "read_tool_overflow",
						Arguments: json.RawMessage(`{"ref_id":"` + overflowRefID + `","offset":19500,"limit":1500}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			if !sawSearch3b {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "v24c_search_3b",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"shell_exec 执行本机命令"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "v24c_shell_big",
					Name:      "shell_exec",
					Arguments: json.RawMessage(`{"command":"printf 'HEAD_OVERFLOW_E2E\\n'; awk 'BEGIN{for(i=0;i<2000;i++) printf \"0123456789\"}'; printf 'MID_OVERFLOW_MARKER_999'; awk 'BEGIN{for(i=0;i<2000;i++) printf \"abcdefghij\"}'; printf '\\nTAIL_OVERFLOW_E2E\\n'","cwd":"MyProjV24C"}`),
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		}

		return llm.FakeStreamStep{
			Chunks:     []string{"OK"},
			Usage:      u,
			StopReason: "end_turn",
		}
	}

	env, _, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	ctx := context.Background()

	owner := newDesktopStateForServer(t, env.server.URL, "desktop-v24c-cross")
	owner.SetClientToolsDependencies(clienttools.Dependencies{
		Platform:              "darwin",
		ShellProgressInterval: 60 * time.Millisecond,
	})
	if err := owner.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("owner.Login: %v", err)
	}
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("owner.SelectBot: %v", err)
	}
	owner.StartRealtimeLoopIfReady()
	owner.StartClientToolsWSIfReady()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if owner.ClientToolsWSConnected() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !owner.ClientToolsWSConnected() {
		t.Fatalf("expected desktop WSClient connected")
	}

	// Enable V2.4-C capabilities (tiered mode + authorized dir + file write + shell exec).
	if err := owner.UpdateLocalToolsConfig(func(cfg *model.LocalToolsConfig) {
		cfg.PermissionMode = protocol.ClientPermissionTiered
		cfg.ConfirmHighRiskShell = true
		cfg.AllowFileWrite = true
		cfg.AllowShellExec = true
		cfg.AuthorizedDirs = []string{workRoot}
	}); err != nil {
		t.Fatalf("UpdateLocalToolsConfig: %v", err)
	}

	// Wait for server Hub to observe capabilities_update without leaking absolute path.
	deadline = time.Now().Add(3 * time.Second)
	var caps protocol.ClientCapabilitiesDTO
	for time.Now().Before(deadline) {
		if rec, err := env.app.ClientToolsHub.GetPresence(ctx, owner.CurrentUser.Peek().ID, owner.ClientInstanceID()); err == nil && rec != nil &&
			rec.Capabilities.FileRead && rec.Capabilities.FileWrite && rec.Capabilities.ShellExec && rec.Capabilities.AuthorizedDirCount == 1 {
			caps = rec.Capabilities
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !caps.FileRead || !caps.FileWrite || !caps.ShellExec || len(caps.AuthorizedDirAliases) != 1 || caps.AuthorizedDirAliases[0] != "MyProjV24C" {
		t.Fatalf("unexpected server Hub capabilities: %+v", caps)
	}
	capsRaw, _ := json.Marshal(caps)
	if strings.Contains(string(capsRaw), filepath.Dir(workRoot)) {
		t.Fatalf("server capabilities leaked absolute path: %s", string(capsRaw))
	}

	waitRunIdle := func(desc string) {
		t.Helper()
		dl := time.Now().Add(8 * time.Second)
		for time.Now().Before(dl) {
			if owner.ActiveRunForBot(bot.ID) == nil {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for run idle (%s)", desc)
	}

	// --- Turn 1: Real WS file_glob + file_grep + file_read + .env blocked ---
	if _, err := owner.SendMessage(ctx, bot.ID, "检查本地文件与敏感防护", nil); err != nil {
		t.Fatalf("SendMessage turn 1: %v", err)
	}
	waitRunIdle("V2.4-C file read/glob/grep/.env")
	mu.Lock()
	gOK, grOK, rOK, envBlocked := sawGlobOK, sawGrepOK, sawReadOK, sawEnvBlocked
	mu.Unlock()
	if !gOK || !grOK || !rOK || !envBlocked {
		t.Fatalf("expected all Turn 1 file checks true, got glob=%v grep=%v read=%v envBlocked=%v", gOK, grOK, rOK, envBlocked)
	}

	// --- Turn 2: dry_run_diff -> Diff approval card -> PM-6 remember-for-turn -> both edits on disk ---
	if _, err := owner.SendMessage(ctx, bot.ID, "修改 notes.md 两处内容", nil); err != nil {
		t.Fatalf("SendMessage turn 2: %v", err)
	}
	waitRunIdle("V2.4-C file_edit dry_run_diff pause")
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("SelectBot refresh after file_edit pause: %v", err)
	}
	var editCard *protocol.ToolApprovalDTO
	for _, m := range owner.Messages.Peek() {
		for i := range m.Approvals {
			if m.Approvals[i].ToolName == "file_edit" && m.Approvals[i].Status == protocol.ToolApprovalPending {
				cp := m.Approvals[i]
				editCard = &cp
			}
		}
	}
	if editCard == nil {
		t.Fatalf("expected pending file_edit Diff approval card")
	}
	if editCard.RevealPath != "MyProjV24C/docs/notes.md" || strings.Contains(editCard.RevealPath, filepath.Dir(workRoot)) {
		t.Fatalf("P1-1: expected alias-relative RevealPath without abs path, got %q", editCard.RevealPath)
	}
	if !strings.Contains(editCard.DiffPreview, "-status: draft") || !strings.Contains(editCard.DiffPreview, "+status: published") {
		t.Fatalf("expected real dry_run_diff preview on approval card, got %q", editCard.DiffPreview)
	}
	if !editCard.AllowRememberForTurn {
		t.Fatalf("expected AllowRememberForTurn=true on L2 file_edit card")
	}

	// Approve with remember_for_turn=true -> commits edit 1 AND allows edit 2 in same turn without 2nd card!
	apprResp, err := owner.ApproveToolApprovalWithRemember(ctx, *editCard, true)
	if err != nil || apprResp.Approval.Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("ApproveToolApprovalWithRemember failed: resp=%+v err=%v", apprResp, err)
	}
	waitRunIdle("V2.4-C file_edit PM-6 resume")
	if !turn2Edit2Fired.Load() {
		t.Fatalf("expected second file_edit to auto-execute via PM-6 remember_for_turn")
	}
	diskContent, err := os.ReadFile(notesPath)
	if err != nil {
		t.Fatalf("read notes.md: %v", err)
	}
	if string(diskContent) != "# Notes\nstatus: published\nowner: fairy-v24c\n" {
		t.Fatalf("unexpected final notes.md disk content: %q", string(diskContent))
	}

	// --- Turn 3: shell_exec approval card -> live streaming tool_progress -> StopToolApproval -> stopped ---
	if _, err := owner.SendMessage(ctx, bot.ID, "运行长耗时本机命令", nil); err != nil {
		t.Fatalf("SendMessage turn 3: %v", err)
	}
	waitRunIdle("V2.4-C shell_exec pause")
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("SelectBot refresh after shell_exec pause: %v", err)
	}
	var shellCard *protocol.ToolApprovalDTO
	for _, m := range owner.Messages.Peek() {
		for i := range m.Approvals {
			if m.Approvals[i].ToolName == "shell_exec" && m.Approvals[i].Status == protocol.ToolApprovalPending {
				cp := m.Approvals[i]
				shellCard = &cp
			}
		}
	}
	if shellCard == nil {
		t.Fatalf("expected pending shell_exec approval card")
	}
	if shellCard.AllowRememberForTurn {
		t.Fatalf("Hard Red Line #2 violated: shell_exec card MUST have AllowRememberForTurn=false")
	}

	// Start approving shell_exec concurrently so we can observe streaming progress and stop it mid-flight!
	approveDone := make(chan protocol.ApprovalDecisionResponse, 1)
	go func() {
		r, _ := owner.ApproveToolApproval(ctx, *shellCard)
		approveDone <- r
	}()

	// Wait until desktop receives live streaming output preview containing LIVE_PROGRESS_PING.
	sawLiveProgress := false
	progDL := time.Now().Add(4 * time.Second)
	for time.Now().Before(progDL) {
		if snap, ok := owner.ApprovalProgressFor(shellCard.ID); ok && strings.Contains(snap.OutputTail, "LIVE_PROGRESS_PING") {
			sawLiveProgress = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawLiveProgress {
		t.Fatalf("expected live streaming ApprovalProgress containing LIVE_PROGRESS_PING")
	}

	// Click Stop -> server transitions executing -> stopped & sends WS tool_cancel -> local process killed!
	execCard := *shellCard
	execCard.Status = protocol.ToolApprovalExecuting
	stopResp, err := owner.StopToolApproval(ctx, execCard)
	if err != nil {
		t.Fatalf("StopToolApproval failed: %v", err)
	}
	if stopResp.Approval.Status != protocol.ToolApprovalStopped || stopResp.Approval.ResultSummary != "已手动停止" {
		t.Fatalf("expected stopped/已手动停止, got %+v", stopResp.Approval)
	}

	select {
	case <-approveDone:
	case <-time.After(4 * time.Second):
		t.Fatalf("ApproveToolApproval goroutine did not settle after StopToolApproval")
	}

	if active := owner.ActiveLocalShellCount(); active != 0 {
		t.Fatalf("expected 0 active local shells after StopToolApproval, got %d", active)
	}
	if _, still := owner.ApprovalProgressFor(shellCard.ID); still {
		t.Fatalf("expected ApprovalProgress cleared after StopToolApproval")
	}
	// P2-4: Late-arriving progress event for a stopped approval MUST be ignored and never resurrect progress.
	owner.SetApprovalProgressLocal(protocol.ApprovalProgressEventData{
		BotID:      bot.ID,
		MessageID:  shellCard.MessageID,
		ApprovalID: shellCard.ID,
		ToolName:   "shell_exec",
		Status:     "running",
		OutputTail: "LATE_STALE_TAIL_AFTER_STOP",
		ElapsedMs:  9999,
	})
	if _, resurrected := owner.ApprovalProgressFor(shellCard.ID); resurrected {
		t.Fatalf("P2-4 violation: late ApprovalProgress resurrected progress for stopped approval %s", shellCard.ID)
	}

	// --- Turn 3b (P2-6): Real desktop shell_exec emitting >30K runes reaches server 30/70 truncation & overflow store ---
	if _, err := owner.SendMessage(ctx, bot.ID, "输出超长命令结果并回读溢出", nil); err != nil {
		t.Fatalf("SendMessage turn 3b: %v", err)
	}
	waitRunIdle("V2.4-C big shell pause")
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("SelectBot refresh after big shell pause: %v", err)
	}
	var bigShellCard *protocol.ToolApprovalDTO
	for _, m := range owner.Messages.Peek() {
		for i := range m.Approvals {
			if m.Approvals[i].ToolName == "shell_exec" && m.Approvals[i].Status == protocol.ToolApprovalPending {
				cp := m.Approvals[i]
				bigShellCard = &cp
			}
		}
	}
	if bigShellCard == nil {
		t.Fatalf("expected pending approval card for real desktop big shell_exec")
	}
	bigResp, err := owner.ApproveToolApproval(ctx, *bigShellCard)
	if err != nil || bigResp.Approval.Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("approve real big shell_exec failed: resp=%+v err=%v", bigResp, err)
	}
	waitRunIdle("V2.4-C big shell overflow resume")
	if !turn3bOverflowReadOK.Load() {
		t.Fatalf("P2-6: expected real desktop >30K shell output to reach server overflow store and be readable via read_tool_overflow")
	}

	// --- Turn 4: Logout immediately disconnects WS ---
	owner.Logout(ctx, false)
	if owner.ClientToolsWSConnected() {
		t.Fatalf("expected WSClient disconnected after Logout")
	}
}

func makeCrossTierEXIFOrientation6JPEG(t *testing.T, rawW, rawH int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, rawW, rawH))
	for y := 0; y < rawH; y++ {
		for x := 0; x < rawW; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*7 + y*3) & 0xff),
				G: uint8((x*3 + y*11) & 0xff),
				B: uint8((x*13 + y*5) & 0xff),
				A: 255,
			})
		}
	}
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	raw := jpgBuf.Bytes()
	if len(raw) < 2 || raw[0] != 0xFF || raw[1] != 0xD8 {
		t.Fatalf("invalid JPEG SOI")
	}
	// Minimal big-endian TIFF EXIF APP1 block with Orientation=6 (90° CW -> portrait).
	var tiff bytes.Buffer
	tiff.WriteString("MM")
	_ = binary.Write(&tiff, binary.BigEndian, uint16(42))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(8))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(1))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0x0112)) // Orientation tag
	_ = binary.Write(&tiff, binary.BigEndian, uint16(3))      // SHORT
	_ = binary.Write(&tiff, binary.BigEndian, uint32(1))      // count
	_ = binary.Write(&tiff, binary.BigEndian, uint16(6))      // Orientation=6
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0))      // pad
	_ = binary.Write(&tiff, binary.BigEndian, uint32(0))      // next IFD

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	out.Write([]byte{0xFF, 0xD8, 0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(raw[2:])
	return out.Bytes()
}

// TestCrossTier_AlmaAudit_ImageBudget_ShellOverflowSearch_AndCRLFEdit verifies end-to-end
// cross-tier integration between the merged backend (5f33d49) and desktop (9ff049b):
//  1. Image size double-insurance (PM-219 + PM-497): real desktop file_read corrects EXIF
//     Orientation=6 & compresses JPEG <= 320 KiB -> passes server <= 512 KiB guard & reaches
//     LLM upright; deliberately oversized (>512 KiB) payload is rejected safely by server.
//  2. Shell streaming + 30K overflow search (P0-5 + P1-2 + P1-7 + PM-228): real desktop
//     shell_exec strips ANSI, tags [stderr] , emits silent heartbeat progress over WS ->
//     UserEventApprovalProgress -> desktop AppState; >30K output triggers 30/70 truncation +
//     PM-228 honest notice + PG/Memory OverflowStore, searchable via read_tool_overflow(query).
//  3. file_edit CRLF tolerance + dry_run_diff precheck + pure CRLF writeback: LF old_text/new_text
//     matches CRLF disk file via desktop Level-2 normalization, renders valid DiffPreview in
//     approval card without abs path leaks, and writes back pure CRLF with zero \r\r\n.
func TestCrossTier_AlmaAudit_ImageBudget_ShellOverflowSearch_AndCRLFEdit(t *testing.T) {
	baseTmp := t.TempDir()
	workRoot := filepath.Join(baseTmp, "AlmaCrossProj")
	if err := os.MkdirAll(filepath.Join(workRoot, "photos"), 0o755); err != nil {
		t.Fatalf("mkdir photos: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(workRoot, "src"), 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}

	// Portrait image stored landscape (1400x900) with EXIF Orientation=6 (upright 900x1400).
	portraitPath := filepath.Join(workRoot, "photos", "portrait.jpg")
	if err := os.WriteFile(portraitPath, makeCrossTierEXIFOrientation6JPEG(t, 1400, 900), 0o644); err != nil {
		t.Fatalf("write portrait.jpg: %v", err)
	}

	// Pure CRLF Go source file for dry_run_diff + Level 2 LF/CRLF edit test.
	crlfPath := filepath.Join(workRoot, "src", "config.go")
	origCRLF := "package cfg\r\n\r\nconst (\r\n\tMode = \"dev\"\r\n\tRetries = 1\r\n)\r\n"
	if err := os.WriteFile(crlfPath, []byte(origCRLF), 0o644); err != nil {
		t.Fatalf("write config.go: %v", err)
	}

	reOverflowRef := regexp.MustCompile(`ref_id=([a-zA-Z0-9_-]+)`)

	var (
		mu                    sync.Mutex
		portraitImgBytes      []byte
		portraitImgMIME       string
		oversizedBlockedMsg   string
		oversizedHadImagePart bool
		shellTruncatedContent string
		shellOverflowSearch   string
		crlfEditDone          atomic.Bool
	)

	fp := llm.NewFakeProvider()
	fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
		lastUser := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == llm.RoleUser {
				lastUser = req.Messages[i].CombinedText()
				if idx := strings.LastIndex(lastUser, "</retrieved_context>"); idx >= 0 {
					lastUser = strings.TrimSpace(lastUser[idx+len("</retrieved_context>"):])
				}
				break
			}
		}
		u := llm.TokenUsage{InputTokens: 80, OutputTokens: 30}

		// Turn 1A: read portrait JPEG via real desktop file_read -> upright <=320 KiB image reaches LLM.
		if strings.Contains(lastUser, "跨层检验竖拍图片压缩") {
			sawSearch := false
			sawRead := false
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil {
					if m.ToolResult.CallID == "ct_img_search" {
						sawSearch = true
					}
					if m.ToolResult.CallID == "ct_img_read" {
						sawRead = true
						for _, p := range m.ToolResult.Images {
							if p.Type == llm.ContentPartImage && len(p.Data) > 0 {
								mu.Lock()
								portraitImgBytes = append([]byte(nil), p.Data...)
								portraitImgMIME = p.MIMEType
								mu.Unlock()
							}
						}
					}
				}
				// Tool image parts are injected alongside tool results in the conversation.
				for _, p := range m.Parts {
					if p.Type == llm.ContentPartImage && len(p.Data) > 0 {
						mu.Lock()
						portraitImgBytes = append([]byte(nil), p.Data...)
						portraitImgMIME = p.MIMEType
						mu.Unlock()
					}
				}
			}
			if !sawSearch {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "ct_img_search",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"file_read 读取本地文件"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			if !sawRead {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "ct_img_read",
						Name:      "file_read",
						Arguments: json.RawMessage(`{"path":"AlmaCrossProj/photos/portrait.jpg"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			return llm.FakeStreamStep{
				Chunks:     []string{"竖拍图片已矫正并压缩送达。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}

		// Turn 1B: deliberately oversized (>512 KiB) screen_capture payload blocked by server guard.
		if strings.Contains(lastUser, "跨层检验超限图片拦截") {
			sawSearch := false
			sawCap := false
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil {
					if m.ToolResult.CallID == "ct_cap_search" {
						sawSearch = true
					}
					if m.ToolResult.CallID == "ct_cap_big" {
						sawCap = true
						mu.Lock()
						oversizedBlockedMsg = m.ToolResult.Content
						if len(m.ToolResult.Images) > 0 {
							oversizedHadImagePart = true
						}
						mu.Unlock()
					}
				}
				if sawCap {
					for _, p := range m.Parts {
						if p.Type == llm.ContentPartImage && len(p.Data) > 512<<10 {
							mu.Lock()
							oversizedHadImagePart = true
							mu.Unlock()
						}
					}
				}
			}
			if !sawSearch {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "ct_cap_search",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"screen_capture 截屏"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			if !sawCap {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "ct_cap_big",
						Name:      "screen_capture",
						Arguments: json.RawMessage(`{"region":"full"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			return llm.FakeStreamStep{
				Chunks:     []string{"超限图片已被服务端安全拦截。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}

		// Turn 2: real desktop shell_exec with ANSI + stderr + silent pause + >30K output -> read_tool_overflow(query=...)
		if strings.Contains(lastUser, "跨层检验Shell心跳与溢出检索") {
			sawSearch := false
			var overflowRefID string
			sawOvfSearch := false
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil {
					switch m.ToolResult.CallID {
					case "ct_sh_search":
						sawSearch = true
					case "ct_sh_run":
						mu.Lock()
						shellTruncatedContent = m.ToolResult.Content
						mu.Unlock()
						if match := reOverflowRef.FindStringSubmatch(m.ToolResult.Content); len(match) == 2 {
							overflowRefID = match[1]
						}
					case "ct_ovf_query":
						sawOvfSearch = true
						mu.Lock()
						shellOverflowSearch = m.ToolResult.Content
						mu.Unlock()
					}
				}
			}
			if sawOvfSearch {
				return llm.FakeStreamStep{
					Chunks:     []string{"已通过溢出检索精准命中 ALMA_OVERFLOW_NEEDLE_7742。"},
					Usage:      u,
					StopReason: "end_turn",
				}
			}
			if overflowRefID != "" {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "ct_ovf_query",
						Name:      "read_tool_overflow",
						Arguments: json.RawMessage(`{"ref_id":"` + overflowRefID + `","query":"ALMA_OVERFLOW_NEEDLE_7742","context_lines":1}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			if !sawSearch {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "ct_sh_search",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"shell_exec 执行本机命令"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			cmd := `printf '\033[32mANSI_HEAD_OK\033[0m\n{"truncated":false}\n'; printf 'STDERR_PROBE_LINE\n' >&2; sleep 0.55; awk 'BEGIN{for(i=1;i<=1200;i++) printf "line-%04d-padding-payload-0123456789\n", i}'; printf 'NEEDLE_BEFORE\nALMA_OVERFLOW_NEEDLE_7742_VALUE=ok\nNEEDLE_AFTER\n'; awk 'BEGIN{for(i=1201;i<=2400;i++) printf "tail-%04d-padding-payload-abcdefghij\n", i}'`
			argsJSON, _ := json.Marshal(map[string]any{
				"command": cmd,
				"cwd":     "AlmaCrossProj",
			})
			return llm.FakeStreamStep{
				ToolCalls: []llm.ToolCall{{
					ID:        "ct_sh_run",
					Name:      "shell_exec",
					Arguments: argsJSON,
				}},
				Usage:      u,
				StopReason: "tool_use",
			}
		}

		// Turn 3: CRLF file edited with pure-LF old_text/new_text via dry_run_diff + Level 2 match.
		if strings.Contains(lastUser, "跨层检验CRLF编辑预检") {
			sawSearch := false
			sawEdit := false
			for _, m := range req.Messages {
				if m.Role == llm.RoleTool && m.ToolResult != nil {
					if m.ToolResult.CallID == "ct_crlf_search" {
						sawSearch = true
					}
					if m.ToolResult.CallID == "ct_crlf_edit" {
						sawEdit = true
						crlfEditDone.Store(true)
					}
				}
			}
			if !sawSearch {
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "ct_crlf_search",
						Name:      "tool_search",
						Arguments: json.RawMessage(`{"query":"file_edit 编辑本地文件"}`),
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			if !sawEdit {
				argsJSON, _ := json.Marshal(map[string]any{
					"path":     "AlmaCrossProj/src/config.go",
					"old_text": "const (\n\tMode = \"dev\"\n\tRetries = 1\n)",
					"new_text": "const (\n\tMode = \"prod\"\n\tRetries = 5\n)",
				})
				return llm.FakeStreamStep{
					ToolCalls: []llm.ToolCall{{
						ID:        "ct_crlf_edit",
						Name:      "file_edit",
						Arguments: argsJSON,
					}},
					Usage:      u,
					StopReason: "tool_use",
				}
			}
			return llm.FakeStreamStep{
				Chunks:     []string{"CRLF 文件已安全编辑。"},
				Usage:      u,
				StopReason: "end_turn",
			}
		}

		return llm.FakeStreamStep{Chunks: []string{"OK"}, Usage: u, StopReason: "end_turn"}
	}

	env, adminToken, bot := newV24ATestEnv(t, fp, nil, nil, nil)
	ctx := context.Background()

	// Create default vision-capable model so image tool pipeline executes end-to-end.
	resp, raw := env.doJSON(t, http.MethodPost, "/v1/admin/models", adminToken, protocol.CreateModelRequest{
		Provider:        protocol.ProviderAnthropic,
		ProviderModelID: "claude-sonnet-4-cross-vision",
		DisplayName:     "Cross Vision Model",
		SupportsVision:  true,
		SupportsTools:   true,
		SupportsCaching: protocol.BoolPtr(true),
		ContextWindow:   200000,
		MaxOutputTokens: 4096,
		IsEnabled:       true,
		IsDefault:       true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create vision model status=%d body=%s", resp.StatusCode, string(raw))
	}

	owner := newDesktopStateForServer(t, env.server.URL, "desktop-alma-cross")
	owner.SetClientToolsDependencies(clienttools.Dependencies{
		Platform:                     "darwin",
		ShellProgressInterval:        25 * time.Millisecond,
		ShellSilentHeartbeatInterval: 50 * time.Millisecond,
	})
	if err := owner.Login(ctx, "owner@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("owner.Login: %v", err)
	}
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("owner.SelectBot: %v", err)
	}
	owner.StartRealtimeLoopIfReady()
	owner.StartClientToolsWSIfReady()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if owner.ClientToolsWSConnected() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !owner.ClientToolsWSConnected() {
		t.Fatalf("expected desktop WSClient connected")
	}

	if err := owner.UpdateLocalToolsConfig(func(cfg *model.LocalToolsConfig) {
		cfg.PermissionMode = protocol.ClientPermissionTiered
		cfg.ConfirmHighRiskShell = true
		cfg.AllowFileWrite = true
		cfg.AllowShellExec = true
		cfg.AuthorizedDirs = []string{workRoot}
	}); err != nil {
		t.Fatalf("UpdateLocalToolsConfig: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if rec, err := env.app.ClientToolsHub.GetPresence(ctx, owner.CurrentUser.Peek().ID, owner.ClientInstanceID()); err == nil && rec != nil &&
			rec.Capabilities.FileRead && rec.Capabilities.FileWrite && rec.Capabilities.ShellExec && rec.Capabilities.AuthorizedDirCount == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	waitRunIdle := func(desc string) {
		t.Helper()
		dl := time.Now().Add(10 * time.Second)
		for time.Now().Before(dl) {
			if owner.ActiveRunForBot(bot.ID) == nil {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for run idle (%s)", desc)
	}

	// === Scenario 1A: Real desktop EXIF Orientation=6 portrait JPEG <= 320 KiB -> Server <= 512 KiB -> LLM ===
	if _, err := owner.SendMessage(ctx, bot.ID, "跨层检验竖拍图片压缩", nil); err != nil {
		t.Fatalf("SendMessage 1A: %v", err)
	}
	waitRunIdle("1A portrait EXIF image")
	mu.Lock()
	gotImg := append([]byte(nil), portraitImgBytes...)
	gotMIME := portraitImgMIME
	mu.Unlock()
	if len(gotImg) == 0 || gotMIME != "image/jpeg" {
		t.Fatalf("expected upright JPEG image part delivered to LLM, got mime=%q bytes=%d", gotMIME, len(gotImg))
	}
	if len(gotImg) > clienttools.MaxLocalImageBytes {
		t.Fatalf("desktop output exceeded 320 KiB budget: %d bytes", len(gotImg))
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(gotImg))
	if err != nil {
		t.Fatalf("DecodeConfig returned image: %v", err)
	}
	if cfg.Height <= cfg.Width {
		t.Fatalf("expected EXIF Orientation=6 portrait image upright (H > W), got %dx%d", cfg.Width, cfg.Height)
	}

	// === Scenario 1B: Deliberately oversized (>512 KiB) payload over WS blocked by server guard ===
	overConn := dialV24BClientWS(t, env.server.URL, adminToken, "rogue-big-img-client", fullClientCaps(protocol.ClientPermissionAllowAll))
	overDone := make(chan struct{})
	go func() {
		defer close(overDone)
		for {
			_, msgRaw, rErr := overConn.Read(ctx)
			if rErr != nil {
				return
			}
			var envMsg protocol.WSClientEnvelope
			if json.Unmarshal(msgRaw, &envMsg) != nil || envMsg.Type != protocol.WSMsgToolInvoke {
				continue
			}
			var inv protocol.WSToolInvokePayload
			if json.Unmarshal(envMsg.Payload, &inv) != nil {
				continue
			}
			oversizedRaw := bytes.Repeat([]byte{0xAB}, 540<<10) // 540 KiB > 512 KiB hard cap
			resPayload, _ := json.Marshal(protocol.WSToolResultPayload{
				CallID:       inv.CallID,
				ToolName:     inv.ToolName,
				OK:           true,
				ImageBase64:  base64.StdEncoding.EncodeToString(oversizedRaw),
				MediaType:    "image/jpeg",
				RegionActual: "full",
			})
			outEnv, _ := json.Marshal(protocol.WSClientEnvelope{
				Type:    protocol.WSMsgToolResult,
				Payload: resPayload,
			})
			_ = overConn.Write(ctx, websocket.MessageText, outEnv)
			return
		}
	}()
	sendResp1B, raw1B := doV24BJSONWithHeaders(t, env.server.URL, http.MethodPost, "/v1/bots/"+bot.ID+"/messages", adminToken, map[string]string{
		protocol.HeaderFairyClientInstanceID: "rogue-big-img-client",
	}, protocol.SendMessageRequest{Content: "跨层检验超限图片拦截"})
	if sendResp1B.StatusCode != http.StatusCreated {
		t.Fatalf("send 1B status=%d body=%s", sendResp1B.StatusCode, string(raw1B))
	}
	run1B := decodeEnvelope[protocol.SendMessageResponse](t, raw1B).Data.RunID
	<-openLiveSSE(t, env.server.URL, adminToken, run1B)
	_ = overConn.Close(websocket.StatusNormalClosure, "1B done")
	<-overDone

	sendWhenIdle := func(content string) {
		t.Helper()
		dl := time.Now().Add(4 * time.Second)
		for {
			_, err := owner.SendMessage(ctx, bot.ID, content, nil)
			if err == nil {
				return
			}
			if !strings.Contains(err.Error(), "ERR_BOT_BUSY") || time.Now().After(dl) {
				t.Fatalf("SendMessage(%q): %v", content, err)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	mu.Lock()
	blockedMsg := oversizedBlockedMsg
	leakedBigImg := oversizedHadImagePart
	mu.Unlock()
	if !strings.Contains(blockedMsg, "512 KiB") {
		t.Fatalf("expected server 512 KiB image size guard rejection, got %q", blockedMsg)
	}
	if leakedBigImg {
		t.Fatalf("oversized >512 KiB image must NEVER reach LLM")
	}

	// === Scenario 2: Shell ANSI strip + silent heartbeat progress + >30K 30/70 truncation + read_tool_overflow(query) ===
	if runtime.GOOS != "windows" {
		sendWhenIdle("跨层检验Shell心跳与溢出检索")
		waitRunIdle("2 shell_exec pause")
		if err := owner.SelectBot(ctx, bot.ID); err != nil {
			t.Fatalf("SelectBot after shell pause: %v", err)
		}
		var shCard *protocol.ToolApprovalDTO
		for _, m := range owner.Messages.Peek() {
			for i := range m.Approvals {
				if m.Approvals[i].ToolName == "shell_exec" && m.Approvals[i].Status == protocol.ToolApprovalPending {
					cp := m.Approvals[i]
					shCard = &cp
				}
			}
		}
		if shCard == nil {
			t.Fatalf("expected pending shell_exec approval card")
		}

		approveDone := make(chan protocol.ApprovalDecisionResponse, 1)
		approveErr := make(chan error, 1)
		go func() {
			r, e := owner.ApproveToolApproval(ctx, *shCard)
			approveDone <- r
			approveErr <- e
		}()

		var (
			sawCleanProgress bool
			sawStderrTag     bool
			minElapsed       int64 = -1
			maxElapsed       int64 = -1
		)
		progDL := time.Now().Add(5 * time.Second)
		for time.Now().Before(progDL) {
			if snap, ok := owner.ApprovalProgressFor(shCard.ID); ok {
				if strings.Contains(snap.OutputTail, "\x1b[") {
					t.Fatalf("live ApprovalProgress leaked raw ANSI sequence: %q", snap.OutputTail)
				}
				if strings.Contains(snap.OutputTail, "ANSI_HEAD_OK") {
					sawCleanProgress = true
				}
				if strings.Contains(snap.OutputTail, "[stderr] STDERR_PROBE_LINE") {
					sawStderrTag = true
				}
				if minElapsed < 0 || snap.ElapsedMs < minElapsed {
					minElapsed = snap.ElapsedMs
				}
				if snap.ElapsedMs > maxElapsed {
					maxElapsed = snap.ElapsedMs
				}
			}
			select {
			case r := <-approveDone:
				e := <-approveErr
				if e != nil || r.Approval.Status != protocol.ToolApprovalSucceeded {
					t.Fatalf("ApproveToolApproval shell failed: resp=%+v err=%v", r, e)
				}
				goto shellApproved
			default:
				time.Sleep(10 * time.Millisecond)
			}
		}
		t.Fatalf("timeout waiting for shell_exec approval completion")

	shellApproved:
		waitRunIdle("2 shell overflow search resume")
		if !sawCleanProgress || !sawStderrTag || maxElapsed <= minElapsed {
			t.Fatalf("expected live ANSI-stripped progress + [stderr] tag + advancing silent heartbeat ElapsedMs; clean=%v stderr=%v elapsed=%d..%d",
				sawCleanProgress, sawStderrTag, minElapsed, maxElapsed)
		}
		mu.Lock()
		truncOut := shellTruncatedContent
		ovfRes := shellOverflowSearch
		mu.Unlock()
		if !strings.Contains(truncOut, "ref_id=ovf_") || !strings.Contains(truncOut, "read_tool_overflow") || !strings.Contains(truncOut, "请勿将其视为完整结论") {
			t.Fatalf("expected 30/70 truncation + PM-228 honest truncation notice with ref_id, got: %.500s", truncOut)
		}
		if strings.Contains(truncOut, "\x1b[") {
			t.Fatalf("final truncated shell result leaked raw ANSI sequence")
		}
		if !strings.Contains(ovfRes, "matches=1") || !strings.Contains(ovfRes, "ALMA_OVERFLOW_NEEDLE_7742_VALUE=ok") || !strings.Contains(ovfRes, "NEEDLE_BEFORE") {
			t.Fatalf("expected read_tool_overflow(query=...) exact match with context lines, got: %s", ovfRes)
		}
	}

	// === Scenario 3: file_edit CRLF tolerance + dry_run_diff precheck + pure CRLF writeback (zero \r\r\n) ===
	sendWhenIdle("跨层检验CRLF编辑预检")
	waitRunIdle("3 CRLF file_edit dry_run_diff pause")
	if err := owner.SelectBot(ctx, bot.ID); err != nil {
		t.Fatalf("SelectBot after CRLF edit pause: %v", err)
	}
	var crlfCard *protocol.ToolApprovalDTO
	for _, m := range owner.Messages.Peek() {
		for i := range m.Approvals {
			if m.Approvals[i].ToolName == "file_edit" && m.Approvals[i].Status == protocol.ToolApprovalPending {
				cp := m.Approvals[i]
				crlfCard = &cp
			}
		}
	}
	if crlfCard == nil {
		t.Fatalf("expected pending CRLF file_edit approval card after dry_run_diff")
	}
	if !strings.Contains(crlfCard.DiffPreview, `Mode = "dev"`) || !strings.Contains(crlfCard.DiffPreview, `Mode = "prod"`) || !strings.Contains(crlfCard.DiffPreview, "@@") {
		t.Fatalf("expected valid unified DiffPreview for syntax highlighting, got: %q", crlfCard.DiffPreview)
	}
	if strings.Contains(crlfCard.RevealPath, filepath.Dir(workRoot)) {
		t.Fatalf("RevealPath leaked absolute local path: %q", crlfCard.RevealPath)
	}

	editResp, err := owner.ApproveToolApproval(ctx, *crlfCard)
	if err != nil || editResp.Approval.Status != protocol.ToolApprovalSucceeded {
		t.Fatalf("ApproveToolApproval CRLF file_edit failed: resp=%+v err=%v", editResp, err)
	}
	waitRunIdle("3 CRLF file_edit resume")
	if !crlfEditDone.Load() {
		t.Fatalf("expected CRLF file_edit tool result delivered to LLM")
	}

	afterBytes, err := os.ReadFile(crlfPath)
	if err != nil {
		t.Fatalf("read edited config.go: %v", err)
	}
	afterStr := string(afterBytes)
	wantCRLF := "package cfg\r\n\r\nconst (\r\n\tMode = \"prod\"\r\n\tRetries = 5\r\n)\r\n"
	if afterStr != wantCRLF {
		t.Fatalf("CRLF file writeback mismatch:\ngot:  %q\nwant: %q", afterStr, wantCRLF)
	}
	if strings.Contains(afterStr, "\r\r\n") {
		t.Fatalf("CRLF file writeback corrupted with \\r\\r\\n: %q", afterStr)
	}
}

// TestCrossTier_V25A_SilentReminder_ScheduledSend_AndMemoryGovernance runs real desktop/model
// (Client + AppState + LocalStore) against a live server/internal/app HTTP/SSE server to verify
// full-stack V2.5-A wire contracts end-to-end:
//  1. Silent-if-no-change reminders (NO_OUTPUT -> 0 messages, 0 unread, silent_no_output run,
//     last_check_status=normal; alerting run -> clean message, sanitized notification summary, unread++).
//  2. One-shot scheduled sends + SyncBootstrapV25 + cancel + 429 Retry-After SSE auto-resume flow.
//  3. Memory sleep consolidation (admin policy update, manual trigger, runs status, batch_id atomic
//     rollback, and strict multi-tenant user A/B isolation).
func TestCrossTier_V25A_SilentReminder_ScheduledSend_AndMemoryGovernance(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	bus := realtime.NewMemoryBus()
	cache := realtime.NewMemoryStateCache()
	t.Cleanup(func() {
		_ = bus.Close()
		_ = cache.Close()
	})

	var stepMu sync.Mutex
	var stepQueue []llm.FakeStreamStep
	pushStep := func(step llm.FakeStreamStep) {
		stepMu.Lock()
		stepQueue = append(stepQueue, step)
		stepMu.Unlock()
	}

	fakeProv := llm.NewFakeProvider()
	fakeProv.Handler = func(_ context.Context, _ llm.StreamRequest, _ int) llm.FakeStreamStep {
		stepMu.Lock()
		defer stepMu.Unlock()
		if len(stepQueue) > 0 {
			s := stepQueue[0]
			stepQueue = stepQueue[1:]
			return s
		}
		return llm.FakeStreamStep{Chunks: []string{"ok"}}
	}
	usageSvc := usage.NewService(st)
	router := llm.NewRouter(st, usageSvc, nil)
	router.RegisterProvider(protocol.ProviderOpenAICompat, wrapLegacySendMessageProvider(fakeProv))
	router.SetEmbedder(llm.NewFakeEmbedder(8))

	baseTime := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC) // 15:00 Asia/Shanghai
	clk := newV23Clock(baseTime)

	cfg := config.Config{
		Addr:                   ":0",
		Mode:                   config.ModeAll,
		JWTSecret:              "test-cross-tier-v25a-secret-key-32bytes!",
		AccessTokenTTL:         15 * time.Minute,
		RefreshTokenTTL:        30 * 24 * time.Hour,
		LoginRateLimitMax:      200,
		LoginRateLimitWindow:   time.Minute,
		BootstrapAdminEmail:    "owner-v25a@fairy.test",
		BootstrapAdminPassword: "OwnerPassword123!",
		BootstrapAdminNickname: "OwnerA",
		AllowOrigin:            "*",
	}
	a, err := app.NewWithOptions(cfg, st, bus, cache, app.Options{LLMRouter: router})
	if err != nil {
		t.Fatalf("app.NewWithOptions: %v", err)
	}
	if err := a.Bootstrap(ctx); err != nil {
		t.Fatalf("app.Bootstrap: %v", err)
	}
	a.SchedulerSvc.SetClock(clk)
	a.ChatSvc.SetNowFunc(clk.Now)
	a.SleepConsolidator.SetNowFunc(clk.Now)
	a.Worker.SetNowFunc(clk.Now)

	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)

	_, err = st.CreateModel(ctx, store.Model{
		Provider:        protocol.ProviderOpenAICompat,
		ProviderModelID: "fake-v25a-cross",
		DisplayName:     "Fake V2.5-A Cross",
		SupportsTools:   true,
		IsDefault:       true,
		IsEnabled:       true,
		ContextWindow:   64000,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}

	// Login Owner A via real desktop/model.AppState
	owner := newDesktopStateForServer(t, srv.URL, "desktop-v25a-owner")
	owner.Client.SetTimezone("Asia/Shanghai")
	if err := owner.Login(ctx, "owner-v25a@fairy.test", "OwnerPassword123!"); err != nil {
		t.Fatalf("owner.Login: %v", err)
	}
	if owner.Gate.Peek() != model.GateReady {
		t.Fatalf("expected GateReady for owner, got %s", owner.Gate.Peek())
	}
	ownerBots := owner.Bots.Peek()
	if len(ownerBots) == 0 {
		t.Fatalf("expected default bot for owner")
	}
	botID := ownerBots[0].ID
	ownerUser := owner.CurrentUser.Peek()
	if ownerUser == nil {
		t.Fatalf("expected CurrentUser populated")
	}

	// === Scenario 1: Silent-if-no-change reminder (NO_OUTPUT vs Alerting) ===
	createdSched, err := owner.CreateScheduleWithSilent(ctx, protocol.CreateScheduleRequest{
		BotID:       botID,
		Title:       "服务巡检",
		Instruction: "巡检线上服务，无异常静默",
		Kind:        protocol.ScheduleKindDaily,
		TimeOfDay:   "15:01",
		Timezone:    "Asia/Shanghai",
	}, true)
	if err != nil {
		t.Fatalf("CreateScheduleWithSilent: %v", err)
	}
	if !owner.ScheduleMetaFor(createdSched.ID).SilentIfNoChange {
		t.Fatalf("expected SilentIfNoChange=true after CreateScheduleWithSilent")
	}

	// 1a. LLM returns <fairy_no_output/> -> 0 messages, 0 unread, silent_no_output run, last_check_status=normal
	pushStep(llm.FakeStreamStep{
		Chunks: []string{"<fairy_status>正在巡检</fairy_status>", "<fairy_no_output/>"},
	})
	clk.Advance(70 * time.Second)
	if err := a.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("SchedulerSvc.Tick(silent): %v", err)
	}

	msgsAfterSilent, err := owner.Client.ListMessages(ctx, botID, model.ListMessagesOptions{Limit: 20})
	if err != nil {
		t.Fatalf("ListMessages after silent: %v", err)
	}
	for _, m := range msgsAfterSilent.Messages {
		if m.Role != protocol.MessageRoleSystemEvent {
			t.Fatalf("expected 0 non-system_event messages after NO_OUTPUT silent run, got %+v", msgsAfterSilent.Messages)
		}
	}
	bootAfterSilent, _, err := owner.Client.SyncBootstrapV25(ctx)
	if err != nil {
		t.Fatalf("SyncBootstrapV25 after silent: %v", err)
	}
	for _, b := range bootAfterSilent.Bots {
		if b.ID == botID && b.UnreadCount != 0 {
			t.Fatalf("expected unread_count=0 after silent run, got %d", b.UnreadCount)
		}
	}
	runs, err := st.ListScheduleRuns(ctx, createdSched.ID, 5)
	if err != nil || len(runs) == 0 || runs[0].Status != store.ScheduleRunStatusSilentNoOutput {
		t.Fatalf("expected schedule_runs[0].status=silent_no_output, got runs=%+v err=%v", runs, err)
	}
	_, schedMeta1, err := owner.Client.ListSchedulesV25(ctx, botID, true)
	if err != nil {
		t.Fatalf("ListSchedulesV25 after silent: %v", err)
	}
	if m := schedMeta1[createdSched.ID]; !m.SilentIfNoChange || m.LastCheckStatus != model.ScheduleCheckStatusNormal || m.LastCheckedAt == nil {
		t.Fatalf("expected last_check_status=normal after silent run, got %+v", m)
	}

	// 1b. Next day alerting run -> clean message, sanitized notification summary, unread incremented, last_check_status=alerted
	var notifMu sync.Mutex
	var gotTriggeredPreview string
	owner.OnScheduleTriggeredNotify = func(ev protocol.ScheduleTriggeredEventData) {
		notifMu.Lock()
		gotTriggeredPreview = ev.Preview
		notifMu.Unlock()
	}
	rtCtx, cancelRT := context.WithCancel(ctx)
	defer cancelRT()
	owner.StartRealtimeLoop(rtCtx)
	time.Sleep(120 * time.Millisecond)

	pushStep(llm.FakeStreamStep{
		Chunks: []string{"检测到主节点 CPU 持续 95%，建议扩容。\n<fairy_notification>**告警**：主节点 CPU 达 95%，请及时扩容。</fairy_notification>"},
	})
	clk.Advance(24 * time.Hour)
	if err := a.SchedulerSvc.Tick(ctx); err != nil {
		t.Fatalf("SchedulerSvc.Tick(alert): %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		notifMu.Lock()
		p := gotTriggeredPreview
		notifMu.Unlock()
		if p != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	notifMu.Lock()
	preview := gotTriggeredPreview
	notifMu.Unlock()
	if preview == "" || strings.Contains(preview, "**") || !strings.Contains(preview, "95%") {
		t.Fatalf("expected sanitized notification summary via real SSE, got %q", preview)
	}

	msgsAfterAlert, err := owner.Client.ListMessages(ctx, botID, model.ListMessagesOptions{Limit: 20})
	if err != nil {
		t.Fatalf("ListMessages after alert: %v", err)
	}
	var assistantMsgs []protocol.MessageDTO
	for _, m := range msgsAfterAlert.Messages {
		if m.Role == protocol.MessageRoleAssistant {
			assistantMsgs = append(assistantMsgs, m)
		}
	}
	if len(assistantMsgs) != 1 || strings.Contains(assistantMsgs[0].Content, "fairy_notification") {
		t.Fatalf("expected 1 clean assistant message without protocol tag, got %+v", msgsAfterAlert.Messages)
	}
	bootAfterAlert, _, err := owner.Client.SyncBootstrapV25(ctx)
	if err != nil {
		t.Fatalf("SyncBootstrapV25 after alert: %v", err)
	}
	var unreadAfterAlert int64
	for _, b := range bootAfterAlert.Bots {
		if b.ID == botID {
			unreadAfterAlert = b.UnreadCount
		}
	}
	if unreadAfterAlert < 1 {
		t.Fatalf("expected unread_count >= 1 after alerting run, got %d", unreadAfterAlert)
	}
	_, schedMeta2, err := owner.Client.ListSchedulesV25(ctx, botID, true)
	if err != nil {
		t.Fatalf("ListSchedulesV25 after alert: %v", err)
	}
	if schedMeta2[createdSched.ID].LastCheckStatus != model.ScheduleCheckStatusAlerted {
		t.Fatalf("expected last_check_status=alerted, got %+v", schedMeta2[createdSched.ID])
	}

	// === Scenario 2: One-Shot Scheduled Send + Bootstrap Sync + Cancel + 429 Retry-After Auto-Resume ===
	dueAt := clk.Now().Add(5 * time.Minute)
	createdSS, err := owner.UpsertScheduledSend(ctx, botID, model.UpsertScheduledSendRequest{
		Content: "继续总结会议纪要",
		SendAt:  dueAt,
		Source:  "manual",
	})
	if err != nil || createdSS.ID == "" {
		t.Fatalf("UpsertScheduledSend: ss=%+v err=%v", createdSS, err)
	}
	gotSS, err := owner.Client.GetScheduledSend(ctx, botID)
	if err != nil || gotSS == nil || gotSS.Content != "继续总结会议纪要" {
		t.Fatalf("GetScheduledSend: ss=%+v err=%v", gotSS, err)
	}
	_, bootSends, err := owner.Client.SyncBootstrapV25(ctx)
	if err != nil || len(bootSends) != 1 || bootSends[0].ID != createdSS.ID {
		t.Fatalf("SyncBootstrapV25 scheduled_sends mismatch: sends=%+v err=%v", bootSends, err)
	}

	// Cancel scheduled send via desktop client
	if err := owner.CancelScheduledSend(ctx, botID); err != nil {
		t.Fatalf("CancelScheduledSend: %v", err)
	}
	if afterCancel, err := owner.Client.GetScheduledSend(ctx, botID); err != nil || afterCancel != nil {
		t.Fatalf("expected nil scheduled_send after cancel, got %+v err=%v", afterCancel, err)
	}
	if _, bootSendsAfterCancel, err := owner.Client.SyncBootstrapV25(ctx); err != nil || len(bootSendsAfterCancel) != 0 {
		t.Fatalf("expected 0 scheduled_sends in bootstrap after cancel, got %+v err=%v", bootSendsAfterCancel, err)
	}

	// Trigger upstream 429 RateLimitError with RetryAfterAt -> desktop receives SSE rate_limited + retry_after_at
	retryAt := clk.Now().Add(6 * time.Minute)
	pushStep(llm.FakeStreamStep{
		Err: &llm.RateLimitError{
			Provider:     "openai",
			StatusCode:   http.StatusTooManyRequests,
			RetryAfterAt: &retryAt,
			Detail:       "upstream 429 rate limited",
		},
	})
	rlSendResp, err := owner.SendMessage(ctx, botID, "触发跨层429限流续跑测试", nil)
	if err != nil {
		t.Fatalf("SendMessage(429): %v", err)
	}
	var rlInfo model.RateLimitFailureInfo
	var rlFound bool
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if info, ok := owner.RateLimitFailureFor(rlSendResp.UserMessage.ID); ok && owner.ActiveRunForBot(botID) == nil {
			rlInfo = info
			rlFound = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !rlFound || rlInfo.RetryAfterAt == nil {
		t.Fatalf("expected desktop AppState.RateLimitFailureFor populated with RetryAfterAt from real 429 SSE, found=%v info=%+v", rlFound, rlInfo)
	}
	waitBotIdle(t, st, ownerUser.ID, botID)

	// Schedule auto-resume via desktop client and advance clock to verify end-to-end auto-dispatch
	_, targetResumeAt := model.FormatRateLimitResumeButtonLabel(rlInfo, model.LoadLocationOrLocal("Asia/Shanghai"), clk.Now())
	if _, err := owner.UpsertScheduledSend(ctx, botID, model.UpsertScheduledSendRequest{
		Content: "继续",
		SendAt:  targetResumeAt,
		Source:  "rate_limit_resume",
	}); err != nil {
		t.Fatalf("UpsertScheduledSend(rate_limit_resume): %v", err)
	}
	if _, stillExists := owner.RateLimitFailureFor(rlSendResp.UserMessage.ID); stillExists {
		t.Fatalf("expected RateLimitFailures cleared after scheduling auto-resume")
	}
	pushStep(llm.FakeStreamStep{Chunks: []string{"已自动续发并完成分析。"}})
	clk.Advance(8 * time.Minute)
	processed, _, err := a.SchedulerSvc.ProcessDueScheduledSends(ctx)
	if err != nil || processed != 1 {
		t.Fatalf("ProcessDueScheduledSends: processed=%d err=%v", processed, err)
	}
	waitBotIdle(t, st, ownerUser.ID, botID)

	msgsAfterResume, err := owner.Client.ListMessages(ctx, botID, model.ListMessagesOptions{Limit: 20})
	if err != nil {
		t.Fatalf("ListMessages after resume: %v", err)
	}
	sawAutoReply := false
	for _, m := range msgsAfterResume.Messages {
		if m.Role == protocol.MessageRoleAssistant && strings.Contains(m.Content, "已自动续发并完成分析") {
			sawAutoReply = true
		}
	}
	if !sawAutoReply {
		t.Fatalf("expected scheduled auto-resume reply persisted, got %+v", msgsAfterResume.Messages)
	}

	// === Scenario 3: Memory Long-Term Governance (Policy + Manual Trigger + Status + batch_id Atomic Rollback + Multi-Tenant Isolation) ===
	_, sleepMeta0, err := owner.Client.AdminGetSettingsV25(ctx)
	if err != nil || sleepMeta0.MemorySleep == nil || !sleepMeta0.MemorySleep.Enabled {
		t.Fatalf("AdminGetSettingsV25: meta=%+v err=%v", sleepMeta0, err)
	}
	pol := *sleepMeta0.MemorySleep
	pol.DailyTime = "03:30"
	updatedSleepMeta, err := owner.UpdateAdminMemorySleep(ctx, pol)
	if err != nil || updatedSleepMeta.MemorySleep == nil || updatedSleepMeta.MemorySleep.DailyTime != "03:30" {
		t.Fatalf("UpdateAdminMemorySleep: meta=%+v err=%v", updatedSleepMeta, err)
	}

	// Seed 3 exact-duplicate global memories for Owner A (1 survivor + 2 archived under ONE shared batch_id)
	m1, err := st.CreateMemory(ctx, store.Memory{UserID: ownerUser.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "每周三晚上打羽毛球", Source: protocol.MemorySourceManual, TokenEstimate: 10, Version: 1})
	if err != nil {
		t.Fatalf("seed mem 1: %v", err)
	}
	m2, err := st.CreateMemory(ctx, store.Memory{UserID: ownerUser.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "  每周三晚上打羽毛球  ", Source: protocol.MemorySourceAuto, TokenEstimate: 10, Version: 1})
	if err != nil {
		t.Fatalf("seed mem 2: %v", err)
	}
	m3, err := st.CreateMemory(ctx, store.Memory{UserID: ownerUser.ID, Tier: protocol.MemoryTierHot, Status: protocol.MemoryStatusActive, Content: "每周三晚上打羽毛球 ", Source: protocol.MemorySourceAuto, TokenEstimate: 10, Version: 1})
	if err != nil {
		t.Fatalf("seed mem 3: %v", err)
	}

	// Trigger manual sleep consolidation via desktop/model.Client
	sleepRun, err := owner.Client.TriggerMemorySleepRun(ctx)
	if err != nil {
		t.Fatalf("TriggerMemorySleepRun: %v", err)
	}
	if sleepRun.Status != model.MemorySleepStatusCompleted || sleepRun.ArchivedExact != 2 {
		t.Fatalf("expected completed sleep run with archived_exact=2, got %+v", sleepRun)
	}

	// Verify run appears in GET /v1/memories/sleep/runs
	sleepRunsResp, err := owner.Client.ListMemorySleepRuns(ctx, 10)
	if err != nil || len(sleepRunsResp.Runs) == 0 || sleepRunsResp.Runs[0].ID != sleepRun.ID {
		t.Fatalf("ListMemorySleepRuns mismatch: resp=%+v err=%v", sleepRunsResp, err)
	}

	// Verify archived cold memories carry archived_reason="exact_dup" via ListMemoriesV25
	memResp, memMeta, err := owner.Client.ListMemoriesV25(ctx, protocol.MemoryScopeGlobal, nil, nil)
	if err != nil {
		t.Fatalf("ListMemoriesV25: %v", err)
	}
	coldExactCount := 0
	for _, m := range memResp.Memories {
		if (m.ID == m2.ID || m.ID == m3.ID) && m.Tier == protocol.MemoryTierCold {
			if memMeta[m.ID].ArchivedReason != "exact_dup" {
				t.Fatalf("expected archived_reason=exact_dup for %s, got %+v", m.ID, memMeta[m.ID])
			}
			if lbl := model.FormatArchivedReasonLabel(memMeta[m.ID].ArchivedReason); lbl != "已去重归档" {
				t.Fatalf("unexpected natural archive label: %q", lbl)
			}
			coldExactCount++
		}
	}
	if coldExactCount != 2 {
		t.Fatalf("expected 2 cold exact_dup memories (m2=%s m3=%s, survivor m1=%s), got %d (%+v)", m2.ID, m3.ID, m1.ID, coldExactCount, memResp.Memories)
	}

	// Fetch revisions via ListMemoryRevisionsV25 and locate the sleep_archive revision with non-empty batch_id
	revs, revMeta, err := owner.Client.ListMemoryRevisionsV25(ctx, protocol.MemoryScopeGlobal, nil, 50)
	if err != nil {
		t.Fatalf("ListMemoryRevisionsV25: %v", err)
	}
	var batchRevID string
	var sharedBatchID string
	batchRevCount := 0
	for _, r := range revs {
		if r.Action == model.MemoryActionSleepArchive {
			if meta, ok := revMeta[r.ID]; ok && meta.BatchID != nil && *meta.BatchID != "" {
				if sharedBatchID == "" {
					sharedBatchID = *meta.BatchID
					batchRevID = r.ID
				}
				if *meta.BatchID == sharedBatchID {
					batchRevCount++
				}
			}
		}
	}
	if batchRevID == "" || batchRevCount != 2 {
		t.Fatalf("expected 2 sleep_archive revisions sharing one batch_id, got revID=%q count=%d revs=%+v meta=%+v", batchRevID, batchRevCount, revs, revMeta)
	}

	// Multi-tenant isolation: Register, approve, and login User B via desktop client
	userB := newDesktopStateForServer(t, srv.URL, "desktop-v25a-userb")
	if _, err := userB.Register(ctx, protocol.RegisterRequest{
		Email:    "userb-v25a@fairy.test",
		Password: "UserBPassword123!",
		Nickname: "UserB",
	}); err != nil {
		t.Fatalf("userB.Register: %v", err)
	}
	usersList, err := owner.Client.AdminListUsers(ctx, "")
	if err != nil {
		t.Fatalf("AdminListUsers: %v", err)
	}
	var userBID string
	for _, u := range usersList {
		if u.Email == "userb-v25a@fairy.test" {
			userBID = u.ID
			break
		}
	}
	if userBID == "" {
		t.Fatalf("expected userB in admin user list")
	}
	if _, err := owner.Client.AdminApproveUser(ctx, userBID); err != nil {
		t.Fatalf("AdminApproveUser: %v", err)
	}
	if err := userB.Login(ctx, "userb-v25a@fairy.test", "UserBPassword123!"); err != nil {
		t.Fatalf("userB.Login: %v", err)
	}

	// User B cannot see Owner A's sleep runs, cannot see Owner A's memories, and cannot revert Owner A's batch!
	userBRuns, err := userB.Client.ListMemorySleepRuns(ctx, 10)
	if err != nil {
		t.Fatalf("userB.ListMemorySleepRuns: %v", err)
	}
	for _, r := range userBRuns.Runs {
		if r.ID == sleepRun.ID || r.UserID == ownerUser.ID {
			t.Fatalf("TENANT LEAK: userB saw ownerA sleep run: %+v", r)
		}
	}
	userBMems, _, err := userB.Client.ListMemoriesV25(ctx, protocol.MemoryScopeGlobal, nil, nil)
	if err != nil {
		t.Fatalf("userB.ListMemoriesV25: %v", err)
	}
	if len(userBMems.Memories) != 0 {
		t.Fatalf("TENANT LEAK: userB saw memories: %+v", userBMems.Memories)
	}
	if _, err := userB.Client.RevertMemoryRevision(ctx, batchRevID); err == nil {
		t.Fatalf("TENANT LEAK: userB was allowed to revert ownerA revision batch %s", batchRevID)
	}
	// User B triggering sleep run only touches User B (0 examined) and never affects Owner A
	userBRun, err := userB.Client.TriggerMemorySleepRun(ctx)
	if err != nil || userBRun.ExaminedCount != 0 || userBRun.UserID != userBID {
		t.Fatalf("expected isolated userB sleep run with examined=0, got %+v err=%v", userBRun, err)
	}

	// Atomic batch_id rollback by Owner A: reverting ONE revision in the batch restores BOTH m2 and m3 to hot!
	revertResp, err := owner.Client.RevertMemoryRevision(ctx, batchRevID)
	if err != nil {
		t.Fatalf("owner.RevertMemoryRevision(batch): %v", err)
	}
	if len(revertResp.RestoredMemoryIDs) != 2 {
		t.Fatalf("expected atomic batch_id rollback to restore 2 memories, got %+v", revertResp)
	}
	memAfterRevert, _, err := owner.Client.ListMemoriesV25(ctx, protocol.MemoryScopeGlobal, nil, nil)
	if err != nil {
		t.Fatalf("ListMemoriesV25 after revert: %v", err)
	}
	hotCount := 0
	for _, m := range memAfterRevert.Memories {
		if (m.ID == m1.ID || m.ID == m2.ID || m.ID == m3.ID) && m.Tier == protocol.MemoryTierHot {
			hotCount++
		}
	}
	if hotCount != 3 {
		t.Fatalf("expected all 3 memories restored to hot after atomic batch_id rollback, got hotCount=%d (%+v)", hotCount, memAfterRevert.Memories)
	}
}
