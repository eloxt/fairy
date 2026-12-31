package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV44BrowserHandoffsSQLContracts(t *testing.T) {
	raw, err := os.ReadFile("postgres_v44.go")
	if err != nil {
		t.Fatalf("read postgres_v44.go: %v", err)
	}
	src := string(raw)

	// ResumeBrowserHandoff must enforce CAS (status = 'waiting_human' AND expires_at > $5),
	// optimistic lock (session_epoch = $3), atomic session_epoch = session_epoch + 1, and UUID guards.
	rIdx := strings.Index(src, "func (s *PostgresStore) ResumeBrowserHandoff(")
	if rIdx < 0 {
		t.Fatalf("ResumeBrowserHandoff not found")
	}
	rBody := src[rIdx:]
	if endIdx := strings.Index(rBody, "\nfunc "); endIdx > 0 {
		rBody = rBody[:endIdx]
	}
	for _, needle := range []string{
		"isValidUUIDString(userID)",
		"isValidUUIDString(handoffID)",
		"status = 'resumed'",
		"session_epoch = session_epoch + 1",
		"session_epoch = $3",
		"AND session_epoch = 0",
		"status = 'waiting_human'",
		"expires_at > $5",
		"expires_at <= $3",
		"status = 'expired'",
		"ErrConflict",
	} {
		if !strings.Contains(rBody, needle) {
			t.Fatalf("ResumeBrowserHandoff missing required SQL fragment %q", needle)
		}
	}

	// BumpBrowserHandoffEpoch must restrict updates to status = 'waiting_human'.
	bIdx := strings.Index(src, "func (s *PostgresStore) BumpBrowserHandoffEpoch(")
	if bIdx < 0 {
		t.Fatalf("BumpBrowserHandoffEpoch not found")
	}
	bBody := src[bIdx:]
	if endIdx := strings.Index(bBody, "\nfunc "); endIdx > 0 {
		bBody = bBody[:endIdx]
	}
	for _, needle := range []string{
		"isValidUUIDString(userID)",
		"isValidUUIDString(handoffID)",
		"status = 'waiting_human'",
		"GREATEST(session_epoch, $3)",
	} {
		if !strings.Contains(bBody, needle) {
			t.Fatalf("BumpBrowserHandoffEpoch missing required SQL fragment %q", needle)
		}
	}

	// BumpWaitingBrowserHandoffsEpoch must update waiting_human rows scoped by (user_id, client_instance_id).
	bwIdx := strings.Index(src, "func (s *PostgresStore) BumpWaitingBrowserHandoffsEpoch(")
	if bwIdx < 0 {
		t.Fatalf("BumpWaitingBrowserHandoffsEpoch not found")
	}
	bwBody := src[bwIdx:]
	if endIdx := strings.Index(bwBody, "\nfunc "); endIdx > 0 {
		bwBody = bwBody[:endIdx]
	}
	for _, needle := range []string{
		"isValidUUIDString(userID)",
		"client_instance_id = $2",
		"status = 'waiting_human'",
		"GREATEST(session_epoch, $3)",
	} {
		if !strings.Contains(bwBody, needle) {
			t.Fatalf("BumpWaitingBrowserHandoffsEpoch missing required SQL fragment %q", needle)
		}
	}

	// ExpireOverdueBrowserHandoffs must use FOR UPDATE SKIP LOCKED.
	eIdx := strings.Index(src, "func (s *PostgresStore) ExpireOverdueBrowserHandoffs(")
	if eIdx < 0 {
		t.Fatalf("ExpireOverdueBrowserHandoffs not found")
	}
	eBody := src[eIdx:]
	if endIdx := strings.Index(eBody, "\nfunc "); endIdx > 0 {
		eBody = eBody[:endIdx]
	}
	if !strings.Contains(eBody, "FOR UPDATE SKIP LOCKED") {
		t.Fatalf("ExpireOverdueBrowserHandoffs must use FOR UPDATE SKIP LOCKED")
	}

	// PostgresStore.DeleteBotIsolated must delete browser_handoffs explicitly.
	pgRaw, err := os.ReadFile("postgres.go")
	if err != nil {
		t.Fatalf("read postgres.go: %v", err)
	}
	pgSrc := string(pgRaw)
	dIdx := strings.Index(pgSrc, "func (s *PostgresStore) DeleteBotIsolated(")
	if dIdx < 0 {
		t.Fatalf("DeleteBotIsolated not found in postgres.go")
	}
	dBody := pgSrc[dIdx:]
	if endIdx := strings.Index(dBody, "\nfunc "); endIdx > 0 {
		dBody = dBody[:endIdx]
	}
	if !strings.Contains(dBody, "DELETE FROM browser_handoffs") {
		t.Fatalf("PostgresStore.DeleteBotIsolated must explicitly delete browser_handoffs")
	}
}

func TestMemoryStore_BrowserHandoffLifecycleAndCascade(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	user, err := st.CreateUser(ctx, User{
		ID:     uuid.NewString(),
		Email:  "browser@example.com",
		Role:   protocol.RoleUser,
		Status: protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	otherUser, err := st.CreateUser(ctx, User{
		ID:     uuid.NewString(),
		Email:  "other-browser@example.com",
		Role:   protocol.RoleUser,
		Status: protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser other: %v", err)
	}
	botA, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: user.ID, Name: "BrowserBotA"})
	if err != nil {
		t.Fatalf("CreateBot A: %v", err)
	}
	botB, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: user.ID, Name: "BrowserBotB"})
	if err != nil {
		t.Fatalf("CreateBot B: %v", err)
	}
	msgA := uuid.NewString()
	msgB := uuid.NewString()
	now := time.Now().UTC()

	hA, err := st.CreateBrowserHandoff(ctx, BrowserHandoff{
		UserID:               user.ID,
		BotID:                botA.ID,
		MessageID:            msgA,
		ToolCallID:           "tc_1",
		ClientInstanceID:     "desk_1",
		DeviceName:           "MacBook Pro",
		Kind:                 protocol.BrowserHandoffKindLogin,
		Reason:               "Please sign in",
		URLAtPause:           "https://example.com/login",
		TabID:                "tab_1",
		SessionEpoch:         2,
		ContinuationStateEnc: "enc:v1:secret",
		ExpiresAt:            now.Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateBrowserHandoff A: %v", err)
	}

	// IDOR guard: otherUser cannot read or mutate hA.
	if _, err := st.GetBrowserHandoffByID(ctx, otherUser.ID, hA.ID); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for cross-user read, got %v", err)
	}
	ep3 := 3
	if _, _, err := st.ResumeBrowserHandoff(ctx, otherUser.ID, hA.ID, &ep3, nil, now); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for cross-user resume, got %v", err)
	}

	// DTO must omit ContinuationStateEnc (type has no such field, verify basic fields).
	dto := hA.ToDTO()
	if dto.Kind != protocol.BrowserHandoffKindLogin || dto.Status != protocol.BrowserHandoffWaitingHuman {
		t.Fatalf("unexpected DTO: %+v", dto)
	}

	// Optimistic lock guard: stale/mismatched expectedEpoch OR omitted expectedEpoch (nil) when session_epoch > 0
	// returns ErrConflict with latest row.
	staleEp := 1
	conflictRow, conflictTrans, conflictErr := st.ResumeBrowserHandoff(ctx, user.ID, hA.ID, &staleEp, nil, now.Add(30*time.Second))
	if conflictErr != ErrConflict || conflictTrans || conflictRow.SessionEpoch != 2 || conflictRow.Status != protocol.BrowserHandoffWaitingHuman {
		t.Fatalf("expected ErrConflict with latest waiting row (epoch=2), got trans=%v err=%v row=%+v", conflictTrans, conflictErr, conflictRow)
	}
	nilConflictRow, nilConflictTrans, nilConflictErr := st.ResumeBrowserHandoff(ctx, user.ID, hA.ID, nil, nil, now.Add(35*time.Second))
	if nilConflictErr != ErrConflict || nilConflictTrans || nilConflictRow.SessionEpoch != 2 || nilConflictRow.Status != protocol.BrowserHandoffWaitingHuman {
		t.Fatalf("expected ErrConflict when expectedEpoch is nil on epoch=2 row, got trans=%v err=%v row=%+v", nilConflictTrans, nilConflictErr, nilConflictRow)
	}

	// Batch bump waiting handoffs by (userID, clientInstanceID) advances waiting row from 2 -> 4.
	bumpedRows, err := st.BumpWaitingBrowserHandoffsEpoch(ctx, user.ID, "desk_1", 4, now.Add(40*time.Second))
	if err != nil || len(bumpedRows) != 1 || bumpedRows[0].SessionEpoch != 4 {
		t.Fatalf("BumpWaitingBrowserHandoffsEpoch: got %+v err=%v", bumpedRows, err)
	}

	// CAS resume with matching expectedEpoch=4 transitions waiting_human -> resumed and bumps epoch 4 -> 5.
	resumeRun := uuid.NewString()
	ep4 := 4
	resumed, transitioned, err := st.ResumeBrowserHandoff(ctx, user.ID, hA.ID, &ep4, &resumeRun, now.Add(time.Minute))
	if err != nil || !transitioned {
		t.Fatalf("ResumeBrowserHandoff first: transitioned=%v err=%v", transitioned, err)
	}
	if resumed.SessionEpoch != 5 {
		t.Fatalf("expected atomic session_epoch increment 4 -> 5, got %d", resumed.SessionEpoch)
	}
	if resumed.Status != protocol.BrowserHandoffResumed || resumed.ResumeRunID == nil || *resumed.ResumeRunID != resumeRun {
		t.Fatalf("unexpected resumed state: %+v", resumed)
	}
	// Terminal row cannot be mutated by BumpBrowserHandoffEpoch.
	if _, bErr := st.BumpBrowserHandoffEpoch(ctx, user.ID, hA.ID, 99, now.Add(90*time.Second)); bErr != ErrNotFound {
		t.Fatalf("expected ErrNotFound bumping terminal handoff epoch, got %v", bErr)
	}
	ep5 := 5
	_, transitioned2, err := st.ResumeBrowserHandoff(ctx, user.ID, hA.ID, &ep5, nil, now.Add(2*time.Minute))
	if err != nil || transitioned2 {
		t.Fatalf("expected second ResumeBrowserHandoff to be no-op CAS, got transitioned=%v err=%v", transitioned2, err)
	}

	// Lazy expiration on overdue handoff.
	hOverdue, err := st.CreateBrowserHandoff(ctx, BrowserHandoff{
		UserID:     user.ID,
		BotID:      botA.ID,
		MessageID:  msgA,
		ToolCallID: "tc_2",
		Kind:       protocol.BrowserHandoffKindCaptcha,
		Reason:     "Solve captcha",
		ExpiresAt:  now.Add(-time.Second),
	})
	if err != nil {
		t.Fatalf("CreateBrowserHandoff overdue: %v", err)
	}
	expH, expTrans, err := st.ResumeBrowserHandoff(ctx, user.ID, hOverdue.ID, nil, nil, now)
	if err != nil || expTrans || expH.Status != protocol.BrowserHandoffExpired {
		t.Fatalf("expected lazy expiry, got status=%s transitioned=%v err=%v", expH.Status, expTrans, err)
	}

	// Batch expiry sweep.
	hSweep, err := st.CreateBrowserHandoff(ctx, BrowserHandoff{
		UserID:     user.ID,
		BotID:      botB.ID,
		MessageID:  msgB,
		ToolCallID: "tc_3",
		Kind:       protocol.BrowserHandoffKindConfirm,
		Reason:     "Confirm checkout",
		ExpiresAt:  now.Add(-5 * time.Second),
	})
	if err != nil {
		t.Fatalf("CreateBrowserHandoff sweep: %v", err)
	}
	expiredList, err := st.ExpireOverdueBrowserHandoffs(ctx, now, 10)
	if err != nil || len(expiredList) != 1 || expiredList[0].ID != hSweep.ID {
		t.Fatalf("expected 1 expired handoff from sweep, got %d (err=%v)", len(expiredList), err)
	}

	// Bot deletion cascades browser_handoffs for botA while preserving botB.
	if err := st.DeleteBotIsolated(ctx, user.ID, botA.ID); err != nil {
		t.Fatalf("DeleteBotIsolated: %v", err)
	}
	if _, err := st.GetBrowserHandoffByID(ctx, user.ID, hA.ID); err != ErrNotFound {
		t.Fatalf("expected botA handoff deleted on DeleteBotIsolated, got %v", err)
	}
	if _, err := st.GetBrowserHandoffByID(ctx, user.ID, hSweep.ID); err != nil {
		t.Fatalf("expected botB handoff preserved, got %v", err)
	}
}

func TestToolApprovalToDTO_TaintedByWebDisallowsRememberForTurn(t *testing.T) {
	a := ToolApproval{
		ID:        uuid.NewString(),
		ToolName:  "file_write",
		RiskLevel: protocol.ToolApprovalRiskWrite,
		Source:    protocol.ToolApprovalSourceChat,
		UIMeta: map[string]any{
			"tainted_by_web": true,
		},
	}
	dto := a.ToDTO()
	if dto.AllowRememberForTurn {
		t.Fatalf("expected AllowRememberForTurn=false when tainted_by_web=true")
	}

	b := ToolApproval{
		ID:        uuid.NewString(),
		ToolName:  "browser_upload_file",
		RiskLevel: protocol.ToolApprovalRiskWrite,
		Source:    protocol.ToolApprovalSourceChat,
	}
	if b.ToDTO().AllowRememberForTurn {
		t.Fatalf("expected AllowRememberForTurn=false for browser_upload_file")
	}
}
