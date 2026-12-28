package store

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestPostgresV25A_SQLContractsAndTenantIsolation(t *testing.T) {
	raw, err := os.ReadFile("postgres_v25a.go")
	if err != nil {
		t.Fatalf("read postgres_v25a.go: %v", err)
	}
	src := string(raw)

	extractFunc := func(sig string) string {
		idx := strings.Index(src, sig)
		if idx < 0 {
			t.Fatalf("%s not found in postgres_v25a.go", sig)
		}
		end := strings.Index(src[idx+len(sig):], "\nfunc (s *PostgresStore)")
		if end < 0 {
			return src[idx:]
		}
		return src[idx : idx+len(sig)+end]
	}

	// ListMemoryRevisionsByBatch must strictly filter by user_id and batch_id.
	batchBody := extractFunc("func (s *PostgresStore) ListMemoryRevisionsByBatch(")
	if !strings.Contains(batchBody, "user_id = $1::uuid") || !strings.Contains(batchBody, "batch_id = $2::uuid") {
		t.Fatalf("ListMemoryRevisionsByBatch must enforce user_id and batch_id isolation:\n%s", batchBody)
	}

	// TryStartMemorySleepRun must rely on unique partial index conflict handling without crashing.
	startBody := extractFunc("func (s *PostgresStore) TryStartMemorySleepRun(")
	if !strings.Contains(startBody, "isUniqueViolation") && !strings.Contains(startBody, "ON CONFLICT") {
		t.Fatalf("TryStartMemorySleepRun must handle unique running conflict:\n%s", startBody)
	}

	// HealInterruptedSleepRuns must only transition stale running rows.
	healBody := extractFunc("func (s *PostgresStore) HealInterruptedSleepRuns(")
	if !strings.Contains(healBody, "status = 'running'") || !strings.Contains(healBody, "heartbeat_at <") {
		t.Fatalf("HealInterruptedSleepRuns must guard status='running' and heartbeat_at:\n%s", healBody)
	}

	// ListMemorySleepDueUsers must check active users and exclude currently running sleep runs.
	dueBody := extractFunc("func (s *PostgresStore) ListMemorySleepDueUsers(")
	if !strings.Contains(dueBody, "u.status = 'active'") || !strings.Contains(dueBody, "NOT EXISTS") {
		t.Fatalf("ListMemorySleepDueUsers must filter active users and exclude running runs:\n%s", dueBody)
	}

	// GetActiveScheduledSend & CancelScheduledSend must isolate by user_id and bot_id.
	getSS := extractFunc("func (s *PostgresStore) GetActiveScheduledSend(")
	if !strings.Contains(getSS, "user_id = $1::uuid") || !strings.Contains(getSS, "bot_id = $2::uuid") {
		t.Fatalf("GetActiveScheduledSend must isolate by user_id and bot_id:\n%s", getSS)
	}
	cancelSS := extractFunc("func (s *PostgresStore) CancelScheduledSend(")
	if !strings.Contains(cancelSS, "user_id = $1::uuid") || !strings.Contains(cancelSS, "bot_id = $2::uuid") || !strings.Contains(cancelSS, "status IN ('pending', 'holding')") {
		t.Fatalf("CancelScheduledSend must isolate by user_id/bot_id and guard active statuses:\n%s", cancelSS)
	}

	// ClaimAndMarkScheduledSendSent must atomically guard status IN ('pending', 'holding').
	claimSS := extractFunc("func (s *PostgresStore) ClaimAndMarkScheduledSendSent(")
	if !strings.Contains(claimSS, "status IN ('pending', 'holding')") {
		t.Fatalf("ClaimAndMarkScheduledSendSent must CAS guard pending/holding:\n%s", claimSS)
	}
}

func TestMemoryStoreV25A_MemorySleepRunSingleRunningConcurrency(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)

	u1, _ := st.CreateUser(ctx, User{ID: "u1", Email: "u1@test.local", Status: protocol.UserStatusActive, Timezone: "Asia/Shanghai"})
	u2, _ := st.CreateUser(ctx, User{ID: "u2", Email: "u2@test.local", Status: protocol.UserStatusActive, Timezone: "America/New_York"})

	// 16 concurrent goroutines race to start a sleep run for u1 -> strictly 1 wins.
	var wins atomic.Int32
	var wg sync.WaitGroup
	var wonRun MemorySleepRun
	var wonMu sync.Mutex

	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, ok, err := st.TryStartMemorySleepRun(ctx, MemorySleepRun{
				UserID:      u1.ID,
				RunDate:     "2026-12-26",
				Timezone:    "Asia/Shanghai",
				Trigger:     MemorySleepTriggerScheduled,
				Status:      MemorySleepStatusRunning,
				StartedAt:   now,
				HeartbeatAt: now,
			})
			if err != nil {
				t.Errorf("TryStartMemorySleepRun err: %v", err)
				return
			}
			if ok {
				wins.Add(1)
				wonMu.Lock()
				wonRun = r
				wonMu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("expected strictly 1 concurrent sleep run winner for u1, got %d", wins.Load())
	}

	// u2 is completely isolated and can start concurrently while u1 is running.
	_, okU2, err := st.TryStartMemorySleepRun(ctx, MemorySleepRun{
		UserID:      u2.ID,
		RunDate:     "2026-12-25",
		Timezone:    "America/New_York",
		Trigger:     MemorySleepTriggerManual,
		Status:      MemorySleepStatusRunning,
		StartedAt:   now,
		HeartbeatAt: now,
	})
	if err != nil || !okU2 {
		t.Fatalf("expected u2 independent sleep run to start, ok=%v err=%v", okU2, err)
	}

	// Heal stale running runs (>10m old heartbeat): u1 has fresh heartbeat, u2 stays stale.
	if err := st.UpdateMemorySleepRunHeartbeat(ctx, wonRun.ID, now.Add(15*time.Minute)); err != nil {
		t.Fatalf("heartbeat update: %v", err)
	}
	healed, err := st.HealInterruptedSleepRuns(ctx, now.Add(5*time.Minute), now.Add(16*time.Minute))
	if err != nil || healed != 1 {
		t.Fatalf("expected 1 healed stale run (u2), got healed=%d err=%v", healed, err)
	}

	// ListMemorySleepDueUsers timezone check:
	// At 2026-12-26 04:00 UTC -> Asia/Shanghai is 12:00 (past 03:00), America/New_York is 2026-12-25 23:00 (past 03:00).
	// u1 is still running so excluded; u2 was healed (1 failure < 3) so u2 is due!
	due, err := st.ListMemorySleepDueUsers(ctx, now.Add(16*time.Minute), "03:00", 3, 20)
	if err != nil {
		t.Fatalf("ListMemorySleepDueUsers: %v", err)
	}
	if len(due) != 1 || due[0].ID != u2.ID {
		t.Fatalf("expected only u2 due, got %+v", due)
	}
}

func TestMemoryStoreV25A_ScheduledSendAtomicityAndIsolation(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	u1, _ := st.CreateUser(ctx, User{ID: "u1", Email: "u1@ss.local", Status: protocol.UserStatusActive})
	u2, _ := st.CreateUser(ctx, User{ID: "u2", Email: "u2@ss.local", Status: protocol.UserStatusActive})
	b1, _ := st.CreateBot(ctx, Bot{ID: "b1", UserID: u1.ID, Name: "Bot1"})
	b2, _ := st.CreateBot(ctx, Bot{ID: "b2", UserID: u2.ID, Name: "Bot2"})

	first, err := st.UpsertScheduledSend(ctx, BotScheduledSend{
		UserID: u1.ID, BotID: b1.ID, Content: "first", SendAt: now.Add(-time.Minute), Source: ScheduledSendSourceManual,
	})
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	second, err := st.UpsertScheduledSend(ctx, BotScheduledSend{
		UserID: u1.ID, BotID: b1.ID, Content: "second", SendAt: now.Add(-30 * time.Second), Source: ScheduledSendSourceRateLimitResume,
	})
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if second.ID == first.ID {
		t.Fatalf("expected replacement to create a fresh row ID")
	}

	// u2's bot is untouched.
	_, err = st.UpsertScheduledSend(ctx, BotScheduledSend{
		UserID: u2.ID, BotID: b2.ID, Content: "u2-msg", SendAt: now.Add(time.Hour), Source: ScheduledSendSourceManual,
	})
	if err != nil {
		t.Fatalf("u2 upsert: %v", err)
	}

	activeU1, err := st.ListActiveScheduledSendsByUser(ctx, u1.ID)
	if err != nil || len(activeU1) != 1 || activeU1[0].Content != "second" {
		t.Fatalf("expected strictly 1 active scheduled send for u1 ('second'), got %+v err=%v", activeU1, err)
	}

	// 16 concurrent goroutines race to claim `second` -> strictly 1 succeeds!
	var claims atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ok, cErr := st.ClaimAndMarkScheduledSendSent(ctx, second.ID, now)
			if cErr != nil {
				t.Errorf("claim err: %v", cErr)
				return
			}
			if ok {
				claims.Add(1)
			}
		}()
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatalf("expected strictly 1 atomic claim winner, got %d", claims.Load())
	}

	// u2's scheduled send is still active and unaffected.
	activeU2, err := st.GetActiveScheduledSend(ctx, u2.ID, b2.ID)
	if err != nil || activeU2 == nil || activeU2.Content != "u2-msg" {
		t.Fatalf("expected u2 scheduled send intact, got %+v err=%v", activeU2, err)
	}
}

func TestPostgresV25A_ReviewP2SQLContracts(t *testing.T) {
	// B-P2-1: Verify SQL contracts for UpdateUserTimezone, SetScheduledSendMessageID, TryStartMemorySleepRun, and ListMemorySleepDueUsers.
	raw, err := os.ReadFile("postgres_v25a.go")
	if err != nil {
		t.Fatalf("read postgres_v25a.go: %v", err)
	}
	src := string(raw)
	extractFunc := func(sig string) string {
		idx := strings.Index(src, sig)
		if idx < 0 {
			t.Fatalf("%s not found in postgres_v25a.go", sig)
		}
		end := strings.Index(src[idx+len(sig):], "\nfunc (s *PostgresStore)")
		if end < 0 {
			return src[idx:]
		}
		return src[idx : idx+len(sig)+end]
	}

	tzBody := extractFunc("func (s *PostgresStore) UpdateUserTimezone(")
	if !strings.Contains(tzBody, "RowsAffected() == 0") || !strings.Contains(tzBody, "ErrNotFound") {
		t.Fatalf("UpdateUserTimezone must check RowsAffected()==0 -> ErrNotFound:\n%s", tzBody)
	}
	setMsgBody := extractFunc("func (s *PostgresStore) SetScheduledSendMessageID(")
	if !strings.Contains(setMsgBody, "RowsAffected() == 0") || !strings.Contains(setMsgBody, "ErrNotFound") {
		t.Fatalf("SetScheduledSendMessageID must check RowsAffected()==0 -> ErrNotFound:\n%s", setMsgBody)
	}
	startBody := extractFunc("func (s *PostgresStore) TryStartMemorySleepRun(")
	if !strings.Contains(startBody, "ON CONFLICT (user_id) WHERE status = 'running' DO NOTHING") {
		t.Fatalf("TryStartMemorySleepRun must use ON CONFLICT DO NOTHING:\n%s", startBody)
	}
	dueBody := extractFunc("func (s *PostgresStore) ListMemorySleepDueUsers(")
	if !strings.Contains(dueBody, "COALESCE(r.finished_at, r.started_at)") || !strings.Contains(dueBody, "LIMIT $5") {
		t.Fatalf("ListMemorySleepDueUsers must use COALESCE(r.finished_at, r.started_at) and LIMIT $5:\n%s", dueBody)
	}
	reclaimBody := extractFunc("func (s *PostgresStore) ReclaimStaleDispatchingScheduledSends(")
	idxActive := strings.Index(reclaimBody, "if hasActive")
	idxHold := strings.Index(reclaimBody, "now.Sub(ss.SendAt) < maxHoldDuration")
	if idxActive < 0 || idxHold < 0 || idxActive > idxHold || !strings.Contains(reclaimBody, "status = 'canceled'") {
		t.Fatalf("PostgresStore.ReclaimStaleDispatchingScheduledSends must check hasActive -> canceled BEFORE maxHoldDuration:\n%s", reclaimBody)
	}
}

func TestMemoryStore_ReclaimExpiredSupersededDispatchingCancelsConsistently(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	u, _ := st.CreateUser(ctx, User{ID: "u-reclaim", Email: "reclaim@local", Status: protocol.UserStatusActive})
	b, _ := st.CreateBot(ctx, Bot{ID: "b-reclaim", UserID: u.ID, Name: "ReclaimBot"})

	// Create and claim an old scheduled send (>3h ago, beyond 2h maxHoldDuration).
	oldSend, err := st.UpsertScheduledSend(ctx, BotScheduledSend{
		UserID: u.ID, BotID: b.ID, Content: "stale-old", SendAt: now.Add(-3 * time.Hour), Source: ScheduledSendSourceManual,
	})
	if err != nil {
		t.Fatalf("upsert old: %v", err)
	}
	if _, claimed, err := st.ClaimScheduledSendForDispatch(ctx, oldSend.ID, now.Add(-10*time.Minute)); err != nil || !claimed {
		t.Fatalf("claim old: claimed=%v err=%v", claimed, err)
	}
	// User creates a newer active scheduled send while the old one is stuck in dispatching.
	newer, err := st.UpsertScheduledSend(ctx, BotScheduledSend{
		UserID: u.ID, BotID: b.ID, Content: "newer-active", SendAt: now.Add(time.Hour), Source: ScheduledSendSourceManual,
	})
	if err != nil {
		t.Fatalf("upsert newer: %v", err)
	}
	reclaimed, err := st.ReclaimStaleDispatchingScheduledSends(ctx, now.Add(-2*time.Minute), now, 2*time.Hour)
	if err != nil || reclaimed != 1 {
		t.Fatalf("expected 1 reclaimed stale dispatching row, got %d err=%v", reclaimed, err)
	}
	st.mu.Lock()
	gotOld := st.state.scheduledSends[oldSend.ID]
	gotNew := st.state.scheduledSends[newer.ID]
	st.mu.Unlock()
	if gotOld.Status != ScheduledSendStatusCanceled {
		t.Fatalf("expected expired+superseded dispatching row to terminate as canceled, got %s", gotOld.Status)
	}
	if gotNew.Status != ScheduledSendStatusPending {
		t.Fatalf("expected newer active scheduled send untouched (pending), got %s", gotNew.Status)
	}
}

func TestMemoryStore_DeleteMessageRecomputesNextSeqForUnreadCount(t *testing.T) {
	// B-P2-8: Deleting a silent monitoring message must roll back botNextSeq so 1 silent run + 1 alert leaves UnreadCount == 1.
	ctx := context.Background()
	st := NewMemoryStore()
	u, _ := st.CreateUser(ctx, User{ID: "u-seq", Email: "seq@local", Status: protocol.UserStatusActive})
	b, _ := st.CreateBot(ctx, Bot{ID: "b-seq", UserID: u.ID, Name: "OpsBot"})

	// Silent run creates a placeholder assistant message (seq=1) then deletes it.
	mSilent, err := st.CreateMessage(ctx, Message{
		UserID: u.ID, BotID: b.ID, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusStreaming, Content: "",
	})
	if err != nil || mSilent.Seq != 1 {
		t.Fatalf("expected silent message seq=1, got %+v err=%v", mSilent, err)
	}
	if err := st.DeleteMessage(ctx, u.ID, b.ID, mSilent.ID); err != nil {
		t.Fatalf("DeleteMessage: %v", err)
	}

	// Next alerting message should receive seq=1 (matching Postgres COALESCE(MAX(seq),0)+1), so UnreadCount == 1!
	mAlert, err := st.CreateMessage(ctx, Message{
		UserID: u.ID, BotID: b.ID, Role: protocol.MessageRoleAssistant, Status: protocol.MessageStatusCompleted, Content: "告警：磁盘 95%",
	})
	if err != nil || mAlert.Seq != 1 {
		t.Fatalf("expected alert message seq=1 after silent delete, got seq=%d err=%v", mAlert.Seq, err)
	}
	now := time.Now().UTC()
	if err := st.UpdateBotLastMessage(ctx, u.ID, b.ID, mAlert.Seq, &now, mAlert.Content); err != nil {
		t.Fatalf("UpdateBotLastMessage: %v", err)
	}
	gotBot, err := st.GetBotByID(ctx, u.ID, b.ID)
	if err != nil {
		t.Fatalf("GetBotByID: %v", err)
	}
	if gotBot.ToDTO().UnreadCount != 1 {
		t.Fatalf("B-P2-8: expected UnreadCount=1 after 1 silent run + 1 alert, got %d", gotBot.ToDTO().UnreadCount)
	}
}
