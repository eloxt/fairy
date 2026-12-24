package app_test

import (
	"context"
	"errors"
	"net/http"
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
