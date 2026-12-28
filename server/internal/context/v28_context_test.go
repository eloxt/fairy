package context

import (
	stdctx "context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestV28_D1_ProceduralShortSlot_15TurnKVCacheZeroBust_OverrideAndDeleteReanchor(t *testing.T) {
	st, memSvc, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	botID := bot.ID

	// Seed 1 global procedural, 1 bot procedural, and 1 regular semantic hot memory.
	pGlobal, err := memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: "user-1", Scope: protocol.MemoryScopeGlobal, Content: "以后回复先给结论再展开", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("seed global procedural: %v", err)
	}
	pBot, err := memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: "user-1", Scope: protocol.MemoryScopeBot, BotID: &botID, Content: "代码规范：Go 错误必须 wrap", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("seed bot procedural: %v", err)
	}
	_, err = memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: "user-1", Scope: protocol.MemoryScopeGlobal, Content: "用户目前住在杭州", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("seed semantic hot: %v", err)
	}

	var (
		segID        string
		pinnedPrefix string
		pinnedHash   string
		seq          int64
	)

	runTurn := func(turn int, userText string) AssembleOutput {
		seq++
		var segPtr *string
		if segID != "" {
			s := segID
			segPtr = &s
		}
		uMsg, err := st.CreateMessage(ctx, store.Message{
			ID:             fmt.Sprintf("v28-u-%d", turn),
			UserID:         "user-1",
			BotID:          bot.ID,
			Seq:            seq,
			Role:           protocol.MessageRoleUser,
			Content:        userText,
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: segPtr,
			CreatedAt:      now.Add(time.Duration(turn) * time.Minute),
		})
		if err != nil {
			t.Fatalf("turn %d CreateMessage user: %v", turn, err)
		}
		out, err := asm.Assemble(ctx, AssembleInput{
			UserID:      "user-1",
			Bot:         bot,
			Model:       model,
			UserMessage: uMsg,
			Timezone:    "UTC",
			Now:         now.Add(time.Duration(turn) * time.Minute),
		})
		if err != nil {
			t.Fatalf("turn %d Assemble: %v", turn, err)
		}
		if segID == "" {
			segID = out.SegmentID
			uMsg.TopicSegmentID = &segID
			_, _ = st.UpdateMessage(ctx, uMsg)
		}
		seq++
		_, err = st.CreateMessage(ctx, store.Message{
			ID:             fmt.Sprintf("v28-a-%d", turn),
			UserID:         "user-1",
			BotID:          bot.ID,
			Seq:            seq,
			Role:           protocol.MessageRoleAssistant,
			Content:        fmt.Sprintf("Assistant reply %d", turn),
			Status:         protocol.MessageStatusCompleted,
			TopicSegmentID: &segID,
			CreatedAt:      now.Add(time.Duration(turn)*time.Minute + 10*time.Second),
		})
		if err != nil {
			t.Fatalf("turn %d CreateMessage assistant: %v", turn, err)
		}
		return out
	}

	// Turn 1: Anchor procedural short slot into SystemPrefix; regular <hot_memories> MUST NOT duplicate procedural rules.
	out1 := runTurn(1, "你好，今天开始工作")
	pinnedPrefix = out1.SystemPrefix
	pinnedHash = sha256Hex(pinnedPrefix)
	if !strings.Contains(pinnedPrefix, "## Interaction & Workflow Preferences") {
		t.Fatalf("expected procedural section in SystemPrefix:\n%s", pinnedPrefix)
	}
	gIdx := strings.Index(pinnedPrefix, "以后回复先给结论再展开")
	bIdx := strings.Index(pinnedPrefix, "代码规范：Go 错误必须 wrap")
	if gIdx < 0 || bIdx < 0 || gIdx > bIdx {
		t.Fatalf("expected global procedural before bot procedural in SystemPrefix:\n%s", pinnedPrefix)
	}
	wire1 := out1.Messages[len(out1.Messages)-1].CombinedText()
	if !strings.Contains(wire1, "用户目前住在杭州") {
		t.Fatalf("expected regular hot memory in <hot_memories>:\n%s", wire1)
	}
	if strings.Contains(wire1, "以后回复先给结论再展开") || strings.Contains(wire1, "代码规范：Go 错误必须 wrap") {
		t.Fatalf("procedural rules MUST NOT duplicate inside regular <hot_memories>:\n%s", wire1)
	}

	// Verify persisted topic_segments.procedural_snapshot.
	seg, err := st.GetOpenTopicSegment(ctx, "user-1", bot.ID)
	if err != nil || seg == nil || !strings.Contains(seg.ProceduralSnapshot, "以后回复先给结论再展开") {
		t.Fatalf("expected persisted topic_segments.procedural_snapshot, seg=%+v err=%v", seg, err)
	}

	// Turns 2..15: mid-Epoch ADD, panel MODIFY, and supersede MODIFY MUST keep sha256(SystemPrefix) 100% byte-identical!
	for turn := 2; turn <= 15; turn++ {
		switch turn {
		case 4:
			// Mid-Epoch ADD procedural rule.
			if _, err := memSvc.UpsertMemory(ctx, memory.UpsertInput{
				UserID: "user-1", Scope: protocol.MemoryScopeGlobal, Content: "回复风格：不要使用 emoji", Source: protocol.MemorySourceManual, Actor: protocol.MemoryActorUser,
			}); err != nil {
				t.Fatalf("turn 4 add procedural: %v", err)
			}
		case 6:
			// Mid-Epoch MODIFY anchored global procedural rule via panel UpdateMemory.
			updatedText := "以后回复先给结论，并附带 3 条行动项"
			if _, err := memSvc.UpdateMemory(ctx, "user-1", pGlobal.Memory.ID, protocol.UpdateMemoryRequest{
				Content: &updatedText,
				Version: pGlobal.Memory.Version,
			}); err != nil {
				t.Fatalf("turn 6 update procedural: %v", err)
			}
		case 8:
			// Mid-Epoch MODIFY anchored bot procedural rule via bi-temporal supersede!
			if _, err := memSvc.UpsertMemory(ctx, memory.UpsertInput{
				UserID: "user-1", Scope: protocol.MemoryScopeBot, BotID: &botID, Content: "代码规范：Go 错误必须用 fmt.Errorf(\"%w\") 包装", MemoryKind: store.MemoryKindProcedural, Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorAssistantTool, TargetMemoryID: &pBot.Memory.ID,
			}); err != nil {
				t.Fatalf("turn 8 supersede procedural: %v", err)
			}
		}

		out := runTurn(turn, fmt.Sprintf("第 %d 轮普通技术问答", turn))
		if sha256Hex(out.SystemPrefix) != pinnedHash {
			t.Fatalf("turn %d KV cache busted! SystemPrefix mutated mid-Epoch:\nwant:\n%s\ngot:\n%s", turn, pinnedPrefix, out.SystemPrefix)
		}
		if out.ReanchorReason != "" {
			t.Fatalf("turn %d expected no re-anchor on add/modify, got %q", turn, out.ReanchorReason)
		}

		wire := out.Messages[len(out.Messages)-1].CombinedText()
		switch turn {
		case 4:
			if !strings.Contains(wire, "<procedural_update>") || !strings.Contains(wire, "回复风格：不要使用 emoji") {
				t.Fatalf("turn 4 expected <procedural_update> with new rule:\n%s", wire)
			}
		case 5:
			if strings.Contains(wire, "<procedural_update>") {
				t.Fatalf("turn 5 unchanged procedural MUST NOT emit duplicate <procedural_update>:\n%s", wire)
			}
		case 6:
			if !strings.Contains(wire, "<procedural_update>") || !strings.Contains(wire, "(override)") || !strings.Contains(wire, "附带 3 条行动项") || !strings.Contains(wire, "supersede any earlier rules") {
				t.Fatalf("turn 6 expected PM D1 (override) directive in <procedural_update>:\n%s", wire)
			}
		case 8:
			if !strings.Contains(wire, "<procedural_update>") || !strings.Contains(wire, "(override)") || !strings.Contains(wire, "fmt.Errorf") {
				t.Fatalf("turn 8 expected PM D1 (override) on superseded procedural rule:\n%s", wire)
			}
		}
	}

	// Turn 16: Mid-Epoch DELETE of an anchored procedural rule MUST immediately trigger controlled re-anchor!
	if _, err := memSvc.DeleteMemory(ctx, "user-1", pGlobal.Memory.ID); err != nil {
		t.Fatalf("DeleteMemory anchored procedural: %v", err)
	}
	out16 := runTurn(16, "删除规则后的下一轮对话")
	if out16.ReanchorReason != "procedural_deleted" {
		t.Fatalf("turn 16 expected ReanchorReason=procedural_deleted, got %q", out16.ReanchorReason)
	}
	if strings.Contains(out16.SystemPrefix, "以后回复先给结论") {
		t.Fatalf("turn 16 deleted procedural rule MUST be physically purged from SystemPrefix:\n%s", out16.SystemPrefix)
	}
	if !strings.Contains(out16.SystemPrefix, "回复风格：不要使用 emoji") {
		t.Fatalf("turn 16 re-anchored SystemPrefix should incorporate active mid-Epoch procedural rules:\n%s", out16.SystemPrefix)
	}
	wire16 := out16.Messages[len(out16.Messages)-1].CombinedText()
	if strings.Contains(wire16, "<procedural_update>") {
		t.Fatalf("turn 16 re-anchor turn should not emit redundant <procedural_update>:\n%s", wire16)
	}
	seg16, _ := st.GetOpenTopicSegment(ctx, "user-1", bot.ID)
	if seg16 == nil || strings.Contains(seg16.ProceduralSnapshot, "以后回复先给结论") {
		t.Fatalf("turn 16 persisted procedural_snapshot still contains deleted rule: %+v", seg16)
	}

	// Turn 17: Mid-Epoch FORGET of another anchored procedural rule MUST also trigger procedural_deleted re-anchor!
	if _, err := memSvc.ForgetMemories(ctx, memory.ForgetInput{
		UserID: "user-1", Scope: protocol.MemoryScopeGlobal, Query: "emoji", Actor: protocol.MemoryActorAssistantTool,
	}); err != nil {
		t.Fatalf("ForgetMemories anchored procedural: %v", err)
	}
	out17 := runTurn(17, "遗忘规则后的下一轮对话")
	if out17.ReanchorReason != "procedural_deleted" {
		t.Fatalf("turn 17 expected ReanchorReason=procedural_deleted on ForgetMemories, got %q", out17.ReanchorReason)
	}
	if strings.Contains(out17.SystemPrefix, "emoji") {
		t.Fatalf("turn 17 forgotten procedural rule MUST be physically purged from SystemPrefix:\n%s", out17.SystemPrefix)
	}
}

func TestV28_D1_ProceduralSnapshot_PerScope15ItemAnd600TokenCap(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var globalProc, botProc []store.Memory
	botID := "bot-1"
	for i := 0; i < 20; i++ {
		globalProc = append(globalProc, store.Memory{
			ID:            fmt.Sprintf("g%07d-0000", i),
			FactGroupID:   fmt.Sprintf("g%07d-0000", i),
			Content:       fmt.Sprintf("Global rule %02d", i),
			TokenEstimate: 10,
			CreatedAt:     base.Add(time.Duration(i) * time.Second),
		})
		botProc = append(botProc, store.Memory{
			ID:            fmt.Sprintf("b%07d-0000", i),
			FactGroupID:   fmt.Sprintf("b%07d-0000", i),
			BotID:         &botID,
			Content:       fmt.Sprintf("Bot rule %02d", i),
			TokenEstimate: 10,
			CreatedAt:     base.Add(time.Duration(i) * time.Second),
		})
	}
	snap := memory.FormatProceduralSnapshot(globalProc, botProc, 15, 600)
	lines := strings.Split(snap, "\n")
	if len(lines) != 30 {
		t.Fatalf("expected 15 global + 15 bot = 30 capped procedural lines, got %d", len(lines))
	}
	if strings.Contains(snap, "Global rule 15") || strings.Contains(snap, "Bot rule 15") {
		t.Fatalf("expected items beyond 15 per scope to be capped:\n%s", snap)
	}

	// Token cap check (600 tokens per scope).
	var heavyGlobal []store.Memory
	for i := 0; i < 10; i++ {
		heavyGlobal = append(heavyGlobal, store.Memory{
			ID:            fmt.Sprintf("h%07d-0000", i),
			FactGroupID:   fmt.Sprintf("h%07d-0000", i),
			Content:       fmt.Sprintf("Heavy rule %d", i),
			TokenEstimate: 250,
			CreatedAt:     base.Add(time.Duration(i) * time.Second),
		})
	}
	heavySnap := memory.FormatProceduralSnapshot(heavyGlobal, nil, 15, 600)
	heavyLines := strings.Split(heavySnap, "\n")
	if len(heavyLines) != 2 {
		t.Fatalf("expected 2 heavy rules (500 <= 600 tokens), got %d:\n%s", len(heavyLines), heavySnap)
	}
}

func TestV28_ContextRecall_DualModeEvolutionChainAndAsyncTouch(t *testing.T) {
	st, memSvc, asm, bot, model := setupContextEnv(t, map[string][]float32{
		"北京": {1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"上海": {0.9, 0.435, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"住在哪": {0.95, 0.312, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	})
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	// Seed superseded Beijing -> active Shanghai, and demote Shanghai to cold so dynamic recall retrieves it.
	v1, err := memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: "user-1", Scope: protocol.MemoryScopeGlobal, Content: "以前住在北京海淀区", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorUser,
	})
	if err != nil {
		t.Fatalf("v1: %v", err)
	}
	v2, err := memSvc.UpsertMemory(ctx, memory.UpsertInput{
		UserID: "user-1", Scope: protocol.MemoryScopeGlobal, Content: "现在住在上海浦东新区", Source: protocol.MemorySourceExplicit, Actor: protocol.MemoryActorAssistantTool, TargetMemoryID: &v1.Memory.ID,
	})
	if err != nil {
		t.Fatalf("v2: %v", err)
	}
	coldTier := protocol.MemoryTierCold
	v2DTO, err := memSvc.UpdateMemory(ctx, "user-1", v2.Memory.ID, protocol.UpdateMemoryRequest{
		Tier:    &coldTier,
		Version: v2.Memory.Version,
	})
	if err != nil {
		t.Fatalf("demote v2 to cold: %v", err)
	}
	v2ColdBefore, _ := st.GetMemoryByID(ctx, "user-1", v2DTO.ID)

	// Turn 1: Present-tense Mode A query -> retrieves active Shanghai only, NO evolution chain.
	u1, _ := st.CreateMessage(ctx, store.Message{
		ID: "rec-u1", UserID: "user-1", BotID: bot.ID, Seq: 1, Role: protocol.MessageRoleUser, Content: "我现在住在哪", Status: protocol.MessageStatusCompleted, CreatedAt: now,
	})
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u1, Timezone: "UTC", Now: now,
	})
	if err != nil {
		t.Fatalf("Assemble Mode A: %v", err)
	}
	wire1 := out1.Messages[len(out1.Messages)-1].CombinedText()
	if !strings.Contains(wire1, "<retrieved_context") || !strings.Contains(wire1, "上海浦东新区") {
		t.Fatalf("Mode A expected active Shanghai in <retrieved_context>:\n%s", wire1)
	}
	if strings.Contains(wire1, "Memory Evolution Chain") || strings.Contains(wire1, "北京海淀区") {
		t.Fatalf("Mode A MUST NOT include superseded Beijing or evolution chain:\n%s", wire1)
	}

	// Verify async TouchMemoryAccess fired on recalled v2 without mutating updated_at or version.
	deadline := time.Now().Add(2 * time.Second)
	var touched store.Memory
	for time.Now().Before(deadline) {
		touched, _ = st.GetMemoryByID(ctx, "user-1", v2ColdBefore.ID)
		if touched.AccessCount >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if touched.AccessCount < 1 || !touched.UpdatedAt.Equal(v2ColdBefore.UpdatedAt) || touched.Version != v2ColdBefore.Version {
		t.Fatalf("expected async touch without updated_at/version mutation, before=(%v,v%d) after=(count=%d,%v,v%d)", v2ColdBefore.UpdatedAt, v2ColdBefore.Version, touched.AccessCount, touched.UpdatedAt, touched.Version)
	}

	// Persist segment link + a1, then Turn 2: Historical Mode B query -> injects [Memory Evolution Chain (global)] in <retrieved_context> (NOT SystemPrefix).
	segID := out1.SegmentID
	u1.TopicSegmentID = &segID
	_, _ = st.UpdateMessage(ctx, u1)
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "rec-a1", UserID: "user-1", BotID: bot.ID, Seq: 2, Role: protocol.MessageRoleAssistant, Content: "你现在住在上海浦东新区。", Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID, CreatedAt: now.Add(10 * time.Second),
	})
	u2, _ := st.CreateMessage(ctx, store.Message{
		ID: "rec-u2", UserID: "user-1", BotID: bot.ID, Seq: 3, Role: protocol.MessageRoleUser, Content: "我搬家前以前住在哪", Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID, CreatedAt: now.Add(time.Minute),
	})
	out2, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u2, Timezone: "UTC", Now: now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("Assemble Mode B: %v", err)
	}
	if out2.SystemPrefix != out1.SystemPrefix {
		t.Fatalf("Mode B recall MUST NOT touch SystemPrefix!")
	}
	wire2 := out2.Messages[len(out2.Messages)-1].CombinedText()
	if !strings.Contains(wire2, "<retrieved_context") || !strings.Contains(wire2, "[Memory Evolution Chain (global)]") || !strings.Contains(wire2, "北京海淀区") || !strings.Contains(wire2, "上海浦东新区") {
		t.Fatalf("Mode B expected full evolution chain in <retrieved_context>:\n%s", wire2)
	}
}

func TestV28_ProceduralSoftBufferOver15_EvolvedAnchoredRuleEmitsOverride(t *testing.T) {
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	globalProc := make([]store.Memory, 0, 16)
	for i := 1; i <= 16; i++ {
		id := fmt.Sprintf("proc%04d-0000-0000-0000-000000000001", i)
		globalProc = append(globalProc, store.Memory{
			ID:          id,
			FactGroupID: id,
			MemoryKind:  store.MemoryKindProcedural,
			Content:     fmt.Sprintf("固定协作规则编号 %d", i),
			IsPinned:    true,
			CreatedAt:   base.Add(time.Duration(i) * time.Minute),
		})
	}
	// Anchor Top-15 rules in Epoch SystemPrefix (rules 1..15).
	anchored := memory.FormatProceduralSnapshot(globalProc, nil, 15, 600)
	rule1Key := memory.ProceduralRuleKey(globalProc[0])
	if !strings.Contains(anchored, "[p:"+rule1Key+"]") {
		t.Fatalf("expected rule #1 anchored in snapshot, got:\n%s", anchored)
	}

	// Simulate D3 supersede of rule #1: new active version shares FactGroupID of rule #1
	// but has CreatedAt = now (strictly newer than rule #16, pushing it to position #16 outside Top-15!).
	evolvedProc := make([]store.Memory, 0, 16)
	evolvedProc = append(evolvedProc, globalProc[1:]...)
	evolvedProc = append(evolvedProc, store.Memory{
		ID:          "proc9999-0000-0000-0000-000000000001",
		FactGroupID: globalProc[0].FactGroupID,
		MemoryKind:  store.MemoryKindProcedural,
		Content:     "演进后的固定协作规则编号 1：回复先给表格",
		IsPinned:    true,
		CreatedAt:   base.Add(24 * time.Hour),
	})

	if memory.HasDeletedAnchoredProcedural(anchored, evolvedProc, nil) {
		t.Fatal("evolved anchored procedural rule must NOT trigger procedural_deleted re-anchor")
	}

	upd := ComputeProceduralUpdateBlockForTurn(anchored, nil, evolvedProc, nil, 15, 600)
	wantOverride := fmt.Sprintf("+ [p:%s] (override) (global) 演进后的固定协作规则编号 1：回复先给表格", rule1Key)
	if !strings.Contains(upd, wantOverride) {
		t.Fatalf("expected evolved anchored rule past Top-15 to emit override %q, got:\n%s", wantOverride, upd)
	}
}
