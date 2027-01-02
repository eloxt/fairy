package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestV45SkillsSQLContracts(t *testing.T) {
	raw, err := os.ReadFile("postgres_v45_skills.go")
	if err != nil {
		t.Fatalf("read postgres_v45_skills.go: %v", err)
	}
	src := string(raw)

	for _, forbidden := range []string{"bot_skill_overrides", "default_enabled", "skill_changed"} {
		if strings.Contains(strings.ToLower(src), forbidden) {
			t.Fatalf("postgres_v45_skills.go must not reference forbidden symbol %q", forbidden)
		}
	}
	for _, required := range []string{
		"version = version + 1",
		"WHERE id = $1::uuid AND version = $10",
		"WHERE scope = 'bot' AND owner_user_id = $1::uuid AND bot_id = $2::uuid",
		"ORDER BY sort_order ASC, slug ASC",
		"ON CONFLICT (skill_id, path) DO UPDATE",
		"isValidUUIDString(",
	} {
		if !strings.Contains(src, required) {
			t.Fatalf("postgres_v45_skills.go missing required SQL contract fragment %q", required)
		}
	}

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
	if !strings.Contains(dBody, "DELETE FROM skills WHERE owner_user_id = $1::uuid AND bot_id = $2::uuid AND scope = 'bot'") {
		t.Fatalf("PostgresStore.DeleteBotIsolated must explicitly delete bot-scoped skills")
	}
}

func TestMemoryStore_SkillsLifecycleAndCascade(t *testing.T) {
	ctx := context.Background()
	st := NewMemoryStore()

	user, err := st.CreateUser(ctx, User{
		ID:     uuid.NewString(),
		Email:  "skills@example.com",
		Role:   protocol.RoleUser,
		Status: protocol.UserStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	botA, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: user.ID, Name: "BotA"})
	if err != nil {
		t.Fatalf("CreateBot A: %v", err)
	}
	botB, err := st.CreateBot(ctx, Bot{ID: uuid.NewString(), UserID: user.ID, Name: "BotB"})
	if err != nil {
		t.Fatalf("CreateBot B: %v", err)
	}

	assetBytes := []byte("excel-template-bytes")
	sum := sha256.Sum256(assetBytes)
	assetSHA := hex.EncodeToString(sum[:])

	// 1. Global skill with asset
	gSkill, gAssets, err := st.CreateSkill(ctx, Skill{
		Scope:       protocol.SkillScopeGlobal,
		Slug:        "weekly-report",
		Name:        "Weekly Report",
		Description: "Generate a structured weekly report whenever the user asks for weekly progress.",
		Content:     "# Weekly Report\nUse 3 sections.",
		IsEnabled:   true,
		CreatedBy:   protocol.SkillCreatedByAdmin,
	}, []SkillAsset{{
		Path:      "assets/tpl.xlsx",
		Filename:  "tpl.xlsx",
		MIMEType:  protocol.AttachmentMIMEXLSX,
		SizeBytes: len(assetBytes),
		SHA256:    assetSHA,
		Data:      assetBytes,
	}})
	if err != nil {
		t.Fatalf("CreateSkill global: %v", err)
	}
	if gSkill.Version != 1 || len(gAssets) != 1 || len(gAssets[0].Data) != 0 {
		t.Fatalf("unexpected global skill create result: v=%d assets=%+v", gSkill.Version, gAssets)
	}

	// Duplicate global slug rejected
	if _, _, err := st.CreateSkill(ctx, Skill{
		Scope:       protocol.SkillScopeGlobal,
		Slug:        "weekly-report",
		Name:        "Dup",
		Description: "Duplicate slug description for test.",
		Content:     "body",
		IsEnabled:   true,
	}, nil); err != ErrConflict {
		t.Fatalf("expected ErrConflict for duplicate global slug, got %v", err)
	}

	// 2. Bot-scoped skill with same slug as global is allowed!
	bSkill, _, err := st.CreateSkill(ctx, Skill{
		Scope:       protocol.SkillScopeBot,
		OwnerUserID: &user.ID,
		BotID:       &botA.ID,
		Slug:        "weekly-report",
		Name:        "BotA Weekly Report",
		Description: "Custom weekly report for BotA when summarizing sprints.",
		Content:     "# Custom\n4 sections.",
		IsEnabled:   true,
		CreatedBy:   protocol.SkillCreatedByChat,
	}, []SkillAsset{{
		Path:      "assets/bot.xlsx",
		Filename:  "bot.xlsx",
		MIMEType:  protocol.AttachmentMIMEXLSX,
		SizeBytes: len(assetBytes),
		SHA256:    assetSHA,
		Data:      assetBytes,
	}})
	if err != nil {
		t.Fatalf("CreateSkill botA: %v", err)
	}

	// Optimistic lock mismatch -> ErrConflict
	wrongVer := 99
	if _, _, err := st.UpdateSkill(ctx, bSkill, &wrongVer, false, nil, nil); err != ErrConflict {
		t.Fatalf("expected ErrConflict for stale version, got %v", err)
	}
	v1 := 1
	bSkill.Name = "BotA Weekly Report v2"
	updated, _, err := st.UpdateSkill(ctx, bSkill, &v1, false, nil, nil)
	if err != nil || updated.Version != 2 {
		t.Fatalf("UpdateSkill v1->v2: err=%v v=%d", err, updated.Version)
	}

	// Verify asset data roundtrip
	loadedAsset, err := st.GetSkillAssetByPath(ctx, gSkill.ID, "assets/tpl.xlsx")
	if err != nil || string(loadedAsset.Data) != string(assetBytes) {
		t.Fatalf("GetSkillAssetByPath: err=%v data=%q", err, string(loadedAsset.Data))
	}

	// Verify BotB does not see BotA's private skill
	botBSkills, _, err := st.ListBotSkills(ctx, user.ID, botB.ID, false)
	if err != nil || len(botBSkills) != 0 {
		t.Fatalf("expected 0 skills on botB, got %d err=%v", len(botBSkills), err)
	}

	// DeleteBotIsolated removes BotA's skills & assets, while preserving global skills!
	if err := st.DeleteBotIsolated(ctx, user.ID, botA.ID); err != nil {
		t.Fatalf("DeleteBotIsolated: %v", err)
	}
	if _, _, err := st.GetSkillByID(ctx, bSkill.ID); err != ErrNotFound {
		t.Fatalf("expected BotA skill deleted on DeleteBotIsolated, got %v", err)
	}
	if _, err := st.GetSkillAssetByPath(ctx, bSkill.ID, "assets/bot.xlsx"); err != ErrNotFound {
		t.Fatalf("expected BotA skill asset deleted on DeleteBotIsolated, got %v", err)
	}
	if _, _, err := st.GetSkillByID(ctx, gSkill.ID); err != nil {
		t.Fatalf("expected global skill preserved after DeleteBotIsolated, got %v", err)
	}
}
