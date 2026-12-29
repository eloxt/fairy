package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV216_StoreUnreadCountExcludesSystemEventsWhenUnreadPositive(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u, err := st.CreateUser(ctx, User{ID: "u-unread", Email: "u@fairy.test", PasswordHash: "x", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	b, err := st.CreateBot(ctx, Bot{ID: "b-unread", UserID: u.ID, Name: "Fairy"})
	if err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	now := time.Now().UTC()

	// Real messages seq 1, 2, 3
	for i := 1; i <= 3; i++ {
		m, err := st.CreateMessage(ctx, Message{
			UserID: u.ID, BotID: b.ID, Role: protocol.MessageRoleUser, Content: "msg", Status: protocol.MessageStatusCompleted,
		})
		if err != nil {
			t.Fatalf("CreateMessage %d: %v", i, err)
		}
		if err := st.UpdateBotLastMessage(ctx, u.ID, b.ID, m.Seq, &now, "msg"); err != nil {
			t.Fatalf("UpdateBotLastMessage: %v", err)
		}
	}
	// Mark read through seq 1 -> unread = 2 (seqs 2, 3)
	bRead, err := st.MarkBotRead(ctx, u.ID, b.ID, 1)
	if err != nil || bRead.ToDTO().UnreadCount != 2 {
		t.Fatalf("expected unread=2 after MarkBotRead(1), got %+v err=%v", bRead.ToDTO(), err)
	}

	// Insert two system_events at seq 4 and 5 while unread > 0 -> unread must remain 2
	for i := 0; i < 2; i++ {
		if _, err := st.CreateMessage(ctx, Message{
			UserID: u.ID, BotID: b.ID, Role: protocol.MessageRoleSystemEvent, Content: "已设置提醒", Status: protocol.MessageStatusCompleted,
			SystemEvent: &protocol.SystemEventDTO{Type: protocol.SystemEventScheduleChanged, Action: protocol.ScheduleEventCreated, ScheduleID: "sc-1", Title: "喝水"},
		}); err != nil {
			t.Fatalf("CreateMessage system_event %d: %v", i, err)
		}
	}
	bMid, err := st.GetBotByID(ctx, u.ID, b.ID)
	if err != nil || bMid.ToDTO().UnreadCount != 2 {
		t.Fatalf("expected unread=2 after system_events, got %+v err=%v", bMid.ToDTO(), err)
	}

	// Insert real message at seq 6 -> unread MUST be 3 (seqs 2, 3, 6), NOT 5!
	m6, err := st.CreateMessage(ctx, Message{
		UserID: u.ID, BotID: b.ID, Role: protocol.MessageRoleAssistant, Content: "real reply", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("CreateMessage seq 6: %v", err)
	}
	if m6.Seq != 6 {
		t.Fatalf("expected seq 6, got %d", m6.Seq)
	}
	if err := st.UpdateBotLastMessage(ctx, u.ID, b.ID, m6.Seq, &now, "real reply"); err != nil {
		t.Fatalf("UpdateBotLastMessage seq 6: %v", err)
	}
	bAfter, err := st.GetBotByID(ctx, u.ID, b.ID)
	if err != nil || bAfter.ToDTO().UnreadCount != 3 {
		t.Fatalf("P2-1: expected unread=3 (excluding system_events seq 4,5), got %d (bot=%+v err=%v)", bAfter.ToDTO().UnreadCount, bAfter.ToDTO(), err)
	}

	// ListBots must also report unread=3.
	bots, err := st.ListBots(ctx, u.ID, "")
	if err != nil || len(bots) != 1 || bots[0].ToDTO().UnreadCount != 3 {
		t.Fatalf("P2-1: expected ListBots unread=3, got %+v err=%v", bots, err)
	}

	// Partial MarkBotRead(3) -> unread MUST be 1 (only seq 6), NOT 3!
	bPart, err := st.MarkBotRead(ctx, u.ID, b.ID, 3)
	if err != nil || bPart.ToDTO().UnreadCount != 1 {
		t.Fatalf("P2-1: expected unread=1 after MarkBotRead(3), got %d err=%v", bPart.ToDTO().UnreadCount, err)
	}
}

func TestV216_StoreSystemEventIsolation_LatestOwnedSearchTokensAndExcludeRoles(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	u, _ := st.CreateUser(ctx, User{ID: "u-iso", Email: "iso@fairy.test", PasswordHash: "x", Role: protocol.RoleUser, Status: protocol.UserStatusActive})
	b, _ := st.CreateBot(ctx, Bot{ID: "b-iso", UserID: u.ID, Name: "Fairy"})

	realMsg, err := st.CreateMessage(ctx, Message{
		ID: "msg-real-1", UserID: u.ID, BotID: b.ID, Role: protocol.MessageRoleUser, Content: "hello real", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("create realMsg: %v", err)
	}
	sysMsg, err := st.CreateMessage(ctx, Message{
		ID: "msg-sys-1", UserID: u.ID, BotID: b.ID, Role: protocol.MessageRoleSystemEvent, Content: "SYS_UNIQUE_TOKEN_882", Status: protocol.MessageStatusCompleted,
	})
	if err != nil {
		t.Fatalf("create sysMsg: %v", err)
	}

	// P2-2: GetLatestMessage skips system_event.
	latest, err := st.GetLatestMessage(ctx, u.ID, b.ID)
	if err != nil || latest.ID != realMsg.ID {
		t.Fatalf("P2-2: expected GetLatestMessage=%s, got %+v err=%v", realMsg.ID, latest, err)
	}

	// P2-2: FilterOwnedMessageIDs excludes system_event.
	owned, err := st.FilterOwnedMessageIDs(ctx, u.ID, b.ID, []string{realMsg.ID, sysMsg.ID})
	if err != nil {
		t.Fatalf("FilterOwnedMessageIDs: %v", err)
	}
	if _, ok := owned[realMsg.ID]; !ok {
		t.Fatalf("expected realMsg in FilterOwnedMessageIDs")
	}
	if _, ok := owned[sysMsg.ID]; ok {
		t.Fatalf("P2-2: system_event must be excluded from FilterOwnedMessageIDs")
	}

	// P2-3: UpdateMessage on system_event keeps SearchTokens empty.
	sysMsg.Content = "UPDATED_SYS_TOKEN_993"
	updatedSys, err := st.UpdateMessage(ctx, sysMsg)
	if err != nil {
		t.Fatalf("UpdateMessage: %v", err)
	}
	if updatedSys.SearchTokens != "" {
		t.Fatalf("P2-3: expected empty SearchTokens on updated system_event, got %q", updatedSys.SearchTokens)
	}
	hits, err := st.SearchMessages(ctx, u.ID, &b.ID, "UPDATED_SYS_TOKEN_993", 10)
	if err != nil || len(hits) != 0 {
		t.Fatalf("P2-3: SearchMessages must not match updated system_event, got %+v err=%v", hits, err)
	}

	// P1-4: ListMessages ExcludeRoles filters out system_event.
	filtered, _, _, err := st.ListMessages(ctx, MessageListFilter{
		UserID:       u.ID,
		BotID:        b.ID,
		Limit:        10,
		ExcludeRoles: []protocol.MessageRole{protocol.MessageRoleSystemEvent},
	})
	if err != nil {
		t.Fatalf("ListMessages ExcludeRoles: %v", err)
	}
	if len(filtered) != 1 || filtered[0].ID != realMsg.ID {
		t.Fatalf("P1-4: expected only realMsg, got %+v", filtered)
	}
}

func TestV216_MemoryStoreUpdateMCPServerPreservesImmutableScopeAndOwners(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	uid := "u-1"
	bid := "b-1"
	created, err := st.CreateMCPServer(ctx, MCPServer{
		ID:          "mcp-1",
		Scope:       protocol.MCPScopeBot,
		OwnerUserID: &uid,
		BotID:       &bid,
		Name:        "Bot MCP",
		EndpointURL: "https://example.com/mcp",
		Transport:   protocol.MCPTransportStreamableHTTP,
		AuthType:    protocol.MCPAuthNone,
		IsEnabled:   true,
	})
	if err != nil {
		t.Fatalf("CreateMCPServer: %v", err)
	}

	evilUID := "u-evil"
	evilBID := "b-evil"
	mutated := created
	mutated.Scope = protocol.MCPScopeGlobal
	mutated.OwnerUserID = &evilUID
	mutated.BotID = &evilBID
	mutated.ForceReadOnly = true
	mutated.Name = "Renamed"

	saved, err := st.UpdateMCPServer(ctx, mutated)
	if err != nil {
		t.Fatalf("UpdateMCPServer: %v", err)
	}
	if saved.Scope != protocol.MCPScopeBot || saved.OwnerUserID == nil || *saved.OwnerUserID != uid || saved.BotID == nil || *saved.BotID != bid || saved.ForceReadOnly {
		t.Fatalf("P2-8: immutable fields were mutated: %+v", saved)
	}
	if saved.Name != "Renamed" {
		t.Fatalf("expected mutable Name updated, got %q", saved.Name)
	}
}

func TestV216_PostgresSQLAndMigrationGuards(t *testing.T) {
	migBytes, err := os.ReadFile(filepath.Join("..", "..", "migrations", "0023_v216_sidebar_inspector_refinement.sql"))
	if err != nil {
		t.Fatalf("read 0023 migration: %v", err)
	}
	mig := string(migBytes)
	for _, want := range []string{
		"format('%I.%I', current_schema(), 'messages')::regclass",
		"format('%I.%I', current_schema(), 'mcp_servers')::regclass",
	} {
		if !strings.Contains(mig, want) {
			t.Fatalf("P2-5: 0023 migration missing %q", want)
		}
	}

	pgBots, err := os.ReadFile("postgres.go")
	if err != nil {
		t.Fatalf("read postgres.go: %v", err)
	}
	if !strings.Contains(string(pgBots), "m.role = 'system_event' AND m.seq > bots.last_read_seq AND m.seq <= bots.last_message_seq") {
		t.Fatalf("P2-1: postgres.go botSelectCols must exclude unread system_events")
	}

	pgP2, err := os.ReadFile("postgres_phase2.go")
	if err != nil {
		t.Fatalf("read postgres_phase2.go: %v", err)
	}
	for _, want := range []string{
		"AND NOT (role = ANY($%d::text[]))",
		"status <> 'superseded' AND role <> 'system_event'",
	} {
		if !strings.Contains(string(pgP2), want) {
			t.Fatalf("postgres_phase2.go missing %q", want)
		}
	}

	pgV214, err := os.ReadFile("postgres_v214.go")
	if err != nil {
		t.Fatalf("read postgres_v214.go: %v", err)
	}
	if !strings.Contains(string(pgV214), "AND role <> 'system_event'") {
		t.Fatalf("P2-2: postgres_v214.go FilterOwnedMessageIDs must exclude system_event")
	}

	pgV22, err := os.ReadFile("postgres_v22.go")
	if err != nil {
		t.Fatalf("read postgres_v22.go: %v", err)
	}
	if !strings.Contains(string(pgV22), "pg_advisory_xact_lock(hashtext('mcp_quota:' || $1))") {
		t.Fatalf("P2-7: postgres_v22.go AcquireUserMCPLock must use pg_advisory_xact_lock")
	}
}
