package app_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/server/internal/llm"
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
