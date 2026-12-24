package app_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestE2E_V16_BotSections_Organize_PinPreservation_DeleteSafety_AndMarkReadSync(t *testing.T) {
	env := newTestEnv(t)
	ownerAuth := env.loginOwner(t)
	token := ownerAuth.AccessToken

	// Subscribe to real SSE /v1/sync/events to verify multi-window realtime sync.
	sseCtx, cancelSSE := context.WithCancel(context.Background())
	defer cancelSSE()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, env.server.URL+"/v1/sync/events", nil)
	if err != nil {
		t.Fatalf("new sse request: %v", err)
	}
	sseReq.Header.Set("Authorization", "Bearer "+token)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("connect /v1/sync/events: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/sync/events status=%d", sseResp.StatusCode)
	}

	eventCh := make(chan protocol.UserEventEnvelope, 64)
	go func() {
		scanner := bufio.NewScanner(sseResp.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var envlp protocol.UserEventEnvelope
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &envlp) == nil {
					eventCh <- envlp
				}
			}
		}
	}()

	waitForEvent := func(want protocol.UserEventType) protocol.UserEventEnvelope {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case ev := <-eventCh:
				if ev.Event == want {
					return ev
				}
			case <-deadline:
				t.Fatalf("timed out waiting for SSE event %s", want)
			}
		}
	}

	// 1. Initially empty bot sections.
	resp, raw := env.doJSON(t, http.MethodGet, "/v1/bot-sections", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/bot-sections status=%d body=%s", resp.StatusCode, raw)
	}
	initSecs := decodeEnvelope[protocol.ListBotSectionsResponse](t, raw).Data.Sections
	if len(initSecs) != 0 {
		t.Fatalf("expected 0 initial sections, got %d", len(initSecs))
	}

	// 2. Create sections (including validation checks).
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bot-sections", token, protocol.CreateBotSectionRequest{Name: "   "})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty section name, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bot-sections", token, protocol.CreateBotSectionRequest{Name: "  工作  "})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create Work section status=%d body=%s", resp.StatusCode, raw)
	}
	secWork := decodeEnvelope[protocol.BotSectionDTO](t, raw).Data
	if secWork.Name != "工作" || secWork.SortOrder != 0 {
		t.Fatalf("unexpected secWork: %+v", secWork)
	}
	waitForEvent(protocol.UserEventBotSectionUpdated)

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bot-sections", token, protocol.CreateBotSectionRequest{Name: "学习"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create Study section status=%d body=%s", resp.StatusCode, raw)
	}
	secStudy := decodeEnvelope[protocol.BotSectionDTO](t, raw).Data
	if secStudy.SortOrder != 1 {
		t.Fatalf("expected secStudy sort_order=1, got %d", secStudy.SortOrder)
	}
	waitForEvent(protocol.UserEventBotSectionUpdated)

	// 3. Rename section & reorder sections.
	renamed := "专注学习"
	resp, raw = env.doJSON(t, http.MethodPatch, "/v1/bot-sections/"+secStudy.ID, token, protocol.UpdateBotSectionRequest{Name: &renamed})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rename section status=%d body=%s", resp.StatusCode, raw)
	}
	secStudy = decodeEnvelope[protocol.BotSectionDTO](t, raw).Data
	if secStudy.Name != "专注学习" {
		t.Fatalf("expected renamed section, got %+v", secStudy)
	}
	waitForEvent(protocol.UserEventBotSectionUpdated)

	resp, raw = env.doJSON(t, http.MethodPut, "/v1/bot-sections/reorder", token, protocol.ReorderBotSectionsRequest{
		SectionIDs: []string{secStudy.ID, secWork.ID},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reorder sections status=%d body=%s", resp.StatusCode, raw)
	}
	reorderedSecs := decodeEnvelope[protocol.ListBotSectionsResponse](t, raw).Data.Sections
	if len(reorderedSecs) != 2 || reorderedSecs[0].ID != secStudy.ID || reorderedSecs[1].ID != secWork.ID {
		t.Fatalf("unexpected reordered sections: %+v", reorderedSecs)
	}
	waitForEvent(protocol.UserEventBotSectionUpdated)

	// 4. Create custom bots + fetch default Fairy bot.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	fairyBot := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data.Bots[0]
	if !fairyBot.IsDefault {
		t.Fatalf("expected default Fairy bot first, got %+v", fairyBot)
	}

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots", token, protocol.CreateBotRequest{
		Name:        "Code",
		AvatarIcon:  "terminal",
		AvatarColor: "sky",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create Code bot status=%d body=%s", resp.StatusCode, raw)
	}
	codeBot := decodeEnvelope[protocol.BotDTO](t, raw).Data
	waitForEvent(protocol.UserEventBotUpdated)

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots", token, protocol.CreateBotRequest{
		Name:        "Writer",
		AvatarIcon:  "feather",
		AvatarColor: "violet",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create Writer bot status=%d body=%s", resp.StatusCode, raw)
	}
	writerBot := decodeEnvelope[protocol.BotDTO](t, raw).Data
	waitForEvent(protocol.UserEventBotUpdated)

	// 5. Move Code & Writer into Work; pin Code (must keep section_id == secWork.ID!); unpin -> returns to Work!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+codeBot.ID+"/organize", token, protocol.OrganizeBotRequest{
		SectionID: &secWork.ID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("move Code to Work status=%d body=%s", resp.StatusCode, raw)
	}
	waitForEvent(protocol.UserEventBotUpdated)

	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+writerBot.ID+"/organize", token, protocol.OrganizeBotRequest{
		SectionID: &secWork.ID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("move Writer to Work status=%d body=%s", resp.StatusCode, raw)
	}
	waitForEvent(protocol.UserEventBotUpdated)

	pinTrue := true
	pinFalse := false
	idx0 := 0
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+codeBot.ID+"/organize", token, protocol.OrganizeBotRequest{
		IsPinned:    &pinTrue,
		TargetIndex: &idx0,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pin Code at 0 status=%d body=%s", resp.StatusCode, raw)
	}
	orgPin := decodeEnvelope[protocol.OrganizeBotResponse](t, raw).Data
	if !orgPin.Bot.IsPinned || orgPin.Bot.PinnedOrder != 0 || orgPin.Bot.SectionID == nil || *orgPin.Bot.SectionID != secWork.ID {
		t.Fatalf("pinning must preserve section_id and place at index 0: %+v", orgPin.Bot)
	}
	waitForEvent(protocol.UserEventBotUpdated)

	// Unpin Code without specifying section_id -> automatically returns to Work!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+codeBot.ID+"/organize", token, protocol.OrganizeBotRequest{
		IsPinned: &pinFalse,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unpin Code status=%d body=%s", resp.StatusCode, raw)
	}
	orgUnpin := decodeEnvelope[protocol.OrganizeBotResponse](t, raw).Data
	if orgUnpin.Bot.IsPinned || orgUnpin.Bot.SectionID == nil || *orgUnpin.Bot.SectionID != secWork.ID {
		t.Fatalf("unpinned Code must return to Work: %+v", orgUnpin.Bot)
	}
	waitForEvent(protocol.UserEventBotUpdated)

	// Drag Fairy from pinned grid into Study at index 0 -> allowed! Still cannot be deleted!
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+fairyBot.ID+"/organize", token, protocol.OrganizeBotRequest{
		IsPinned:    &pinFalse,
		SectionID:   &secStudy.ID,
		TargetIndex: &idx0,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("organize Fairy status=%d body=%s", resp.StatusCode, raw)
	}
	waitForEvent(protocol.UserEventBotUpdated)

	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/bots/"+fairyBot.ID, token, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("default Fairy must remain undeletable, got %d %s", resp.StatusCode, raw)
	}

	// 6. Sync bootstrap includes ordered bot_sections and bots with section_id/sort_order/pinned_order.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/sync/bootstrap", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap status=%d body=%s", resp.StatusCode, raw)
	}
	boot := decodeEnvelope[protocol.SyncBootstrapResponse](t, raw).Data
	if len(boot.BotSections) != 2 || boot.BotSections[0].ID != secStudy.ID || boot.BotSections[1].ID != secWork.ID {
		t.Fatalf("bootstrap bot_sections mismatch: %+v", boot.BotSections)
	}

	// 7. Delete Work section -> bots Code & Writer MUST survive with section_id == nil!
	resp, raw = env.doJSON(t, http.MethodDelete, "/v1/bot-sections/"+secWork.ID, token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete Work section status=%d body=%s", resp.StatusCode, raw)
	}
	delSecResp := decodeEnvelope[protocol.DeleteBotSectionResponse](t, raw).Data
	if !delSecResp.Deleted || len(delSecResp.UngroupedBotIDs) != 2 {
		t.Fatalf("unexpected DeleteBotSectionResponse: %+v", delSecResp)
	}
	waitForEvent(protocol.UserEventBotSectionUpdated)
	waitForEvent(protocol.UserEventBotUpdated)

	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", token, nil)
	botsAfterDel := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data.Bots
	if len(botsAfterDel) != 3 {
		t.Fatalf("deleting section MUST NOT delete bots, got %d bots", len(botsAfterDel))
	}
	for _, b := range botsAfterDel {
		if (b.ID == codeBot.ID || b.ID == writerBot.ID) && b.SectionID != nil {
			t.Fatalf("expected bot %s to be ungrouped after Work deletion, got %+v", b.Name, b.SectionID)
		}
	}

	// 8. Mark as read: zero-unread idempotency (with empty body AND JSON body) + unread clearing + realtime broadcast.
	// Zero unread with empty body:
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+codeBot.ID+"/read", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("MarkRead empty body status=%d body=%s", resp.StatusCode, raw)
	}
	readZero := decodeEnvelope[protocol.BotDTO](t, raw).Data
	if readZero.UnreadCount != 0 {
		t.Fatalf("expected 0 unread, got %d", readZero.UnreadCount)
	}
	waitForEvent(protocol.UserEventBotUpdated)

	// Simulate unread messages, then mark read via context menu (empty body) and verify SSE broadcast.
	now := time.Now().UTC()
	owner, _ := env.store.GetUserByEmail(context.Background(), "owner@fairy.test")
	if err := env.store.UpdateBotLastMessage(context.Background(), owner.ID, codeBot.ID, 6, &now, "new message"); err != nil {
		t.Fatalf("UpdateBotLastMessage: %v", err)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/bots/"+codeBot.ID+"/read", token, protocol.MarkBotReadRequest{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("MarkRead unread status=%d body=%s", resp.StatusCode, raw)
	}
	readCleared := decodeEnvelope[protocol.BotDTO](t, raw).Data
	if readCleared.LastReadSeq != 6 || readCleared.UnreadCount != 0 {
		t.Fatalf("expected unread cleared to seq 6, got %+v", readCleared)
	}
	readEv := waitForEvent(protocol.UserEventBotUpdated)
	if readEv.ChangeSeq == 0 {
		t.Fatalf("expected non-zero ChangeSeq on MarkRead SSE event: %+v", readEv)
	}

	// 9. Cross-user isolation over HTTP.
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/register", "", protocol.RegisterRequest{
		Email:    "bob-sec@fairy.test",
		Password: "BobPassword123!",
		Nickname: "Bob",
	})
	bobUser := decodeEnvelope[protocol.RegisterResponse](t, raw).Data.User
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/admin/users/"+bobUser.ID+"/approve", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve Bob status=%d", resp.StatusCode)
	}
	resp, raw = env.doJSON(t, http.MethodPost, "/v1/auth/login", "", protocol.LoginRequest{
		Email:    "bob-sec@fairy.test",
		Password: "BobPassword123!",
		DeviceID: "bob-mac",
		Platform: protocol.PlatformMacOS,
	})
	bobToken := decodeEnvelope[protocol.AuthTokenResponse](t, raw).Data.AccessToken
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/bots", bobToken, nil)
	bobBot := decodeEnvelope[protocol.ListBotsResponse](t, raw).Data.Bots[0]

	// Bob cannot rename, delete, reorder, or move his bot into Owner's secStudy!
	hijackName := "Hijack"
	resp, _ = env.doJSON(t, http.MethodPatch, "/v1/bot-sections/"+secStudy.ID, bobToken, protocol.UpdateBotSectionRequest{Name: &hijackName})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user PATCH section want 404, got %d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodDelete, "/v1/bot-sections/"+secStudy.ID, bobToken, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user DELETE section want 404, got %d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodPut, "/v1/bot-sections/reorder", bobToken, protocol.ReorderBotSectionsRequest{SectionIDs: []string{secStudy.ID}})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user PUT reorder want 404, got %d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodPost, "/v1/bots/"+bobBot.ID+"/organize", bobToken, protocol.OrganizeBotRequest{SectionID: &secStudy.ID})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user organize into owner section want 404, got %d", resp.StatusCode)
	}
	resp, _ = env.doJSON(t, http.MethodPatch, "/v1/bots/"+bobBot.ID, bobToken, protocol.UpdateBotRequest{SectionID: &secStudy.ID})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user PATCH bot into owner section want 404, got %d", resp.StatusCode)
	}

	// Verify incremental /v1/sync/changes recorded bot_section events.
	resp, raw = env.doJSON(t, http.MethodGet, "/v1/sync/changes?since_seq=0&limit=100", token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/sync/changes status=%d body=%s", resp.StatusCode, raw)
	}
	changes := decodeEnvelope[protocol.SyncChangesResponse](t, raw).Data
	var sawBotSectionEvent bool
	for _, ev := range changes.Events {
		if ev.EntityType == protocol.SyncEntityBotSection {
			sawBotSectionEvent = true
			break
		}
	}
	if !sawBotSectionEvent {
		t.Fatalf("expected bot_section events in /v1/sync/changes, got %d events", len(changes.Events))
	}
}
