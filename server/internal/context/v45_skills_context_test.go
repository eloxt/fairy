package context

import (
	stdctx "context"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV45Skills_OnceBlocksPromptCacheStabilityAndClearing(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

	// 1. 0-skill bot: emits zero <available_skills> blocks and zero clearing blocks.
	u0, err := st.CreateMessage(ctx, store.Message{
		ID: "v45-u0", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "你好", Status: protocol.MessageStatusCompleted,
		CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("create u0: %v", err)
	}
	out0, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u0, Timezone: "Asia/Shanghai", Now: now,
		SkillsBlock: "",
	})
	if err != nil {
		t.Fatalf("assemble u0: %v", err)
	}
	if strings.Contains(out0.SystemPrefix, "The following skills are active") || strings.Contains(out0.SystemPrefix, "weekly-report") {
		t.Fatalf("SystemPrefix must NEVER contain injected skill listings")
	}
	for _, m := range out0.Messages {
		if strings.Contains(m.Content, "<available_skills>") {
			t.Fatalf("0-skill bot must not emit <available_skills>, got: %s", m.Content)
		}
	}
	segID := out0.SegmentID
	u0.TopicSegmentID = &segID
	_, _ = st.UpdateMessage(ctx, u0)
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "v45-a0", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "你好！",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID, CreatedAt: now.Add(2 * time.Second),
	})

	// 2. Turn 1 with 1 active skill: injects <available_skills> once into U1 (never SystemPrefix).
	skillsV1 := "<available_skills>\nThe following skills are active for this assistant. Call skill_read(skill=\"<slug>\") on demand when a task matches a skill's description:\n- weekly-report (\"Weekly Report\"): Generate executive weekly status summaries\n</available_skills>"
	u1, _ := st.CreateMessage(ctx, store.Message{
		ID: "v45-u1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "帮我写周报", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &segID, CreatedAt: now.Add(10 * time.Second),
	})
	out1, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u1, Timezone: "Asia/Shanghai", Now: now.Add(10 * time.Second),
		SkillsBlock: skillsV1,
	})
	if err != nil {
		t.Fatalf("assemble u1: %v", err)
	}
	if out1.SystemPrefix != out0.SystemPrefix {
		t.Fatalf("SystemPrefix changed when skills appeared (KV cache bust)")
	}
	lastMsg1 := out1.Messages[len(out1.Messages)-1].Content
	if !strings.Contains(lastMsg1, "weekly-report") {
		t.Fatalf("expected <available_skills> injected into U1, got:\n%s", lastMsg1)
	}
	// Assembler already persists frozen dynamic blocks onto U1 in store.
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "v45-a1", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "好的，已完成周报。",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID, CreatedAt: now.Add(15 * time.Second),
	})

	// 3. Turn 2 with unchanged skillsV1: suppressed (0 tokens in U2), U1 stays byte-identical.
	u2, _ := st.CreateMessage(ctx, store.Message{
		ID: "v45-u2", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "再润色一下第二段", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &segID, CreatedAt: now.Add(30 * time.Second),
	})
	out2, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u2, Timezone: "Asia/Shanghai", Now: now.Add(30 * time.Second),
		SkillsBlock: skillsV1,
	})
	if err != nil {
		t.Fatalf("assemble u2: %v", err)
	}
	if out2.SystemPrefix != out1.SystemPrefix {
		t.Fatalf("SystemPrefix changed on unchanged turn")
	}
	lastMsg2 := out2.Messages[len(out2.Messages)-1].Content
	if strings.Contains(lastMsg2, "<available_skills>") {
		t.Fatalf("unchanged <available_skills> must be suppressed on U2, got:\n%s", lastMsg2)
	}
	// Verify historical U1 prefix message stayed byte-identical.
	u1Idx := len(out1.Messages) - 1
	if out2.Messages[u1Idx].Content != out1.Messages[u1Idx].Content {
		t.Fatalf("historical U1 mutated between turns!\n---turn1---\n%s\n---turn2---\n%s", out1.Messages[u1Idx].Content, out2.Messages[u1Idx].Content)
	}
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "v45-a2", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "已润色。",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID, CreatedAt: now.Add(35 * time.Second),
	})

	// 4. Turn 3 after mid-session skill update: injects updated block into U3 ONLY; SystemPrefix & U1..U2 stay byte-identical.
	skillsV2 := "<available_skills>\nThe following skills are active for this assistant. Call skill_read(skill=\"<slug>\") on demand when a task matches a skill's description:\n- weekly-report (\"Weekly Report\"): Generate executive weekly status summaries\n- code-review (\"Code Review\") [2 files]: Perform structured security and maintainability code reviews\n</available_skills>"
	u3, _ := st.CreateMessage(ctx, store.Message{
		ID: "v45-u3", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "再帮我做下 code review", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &segID, CreatedAt: now.Add(60 * time.Second),
	})
	out3, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u3, Timezone: "Asia/Shanghai", Now: now.Add(60 * time.Second),
		SkillsBlock: skillsV2,
	})
	if err != nil {
		t.Fatalf("assemble u3: %v", err)
	}
	if out3.SystemPrefix != out1.SystemPrefix {
		t.Fatalf("SystemPrefix must remain byte-identical after mid-session skill change")
	}
	for i := 0; i < len(out2.Messages); i++ {
		if out3.Messages[i].Content != out2.Messages[i].Content {
			t.Fatalf("historical message %d mutated on mid-session skill change", i)
		}
	}
	lastMsg3 := out3.Messages[len(out3.Messages)-1].Content
	if !strings.Contains(lastMsg3, "code-review") {
		t.Fatalf("expected updated <available_skills> in U3, got:\n%s", lastMsg3)
	}
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "v45-a3", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "已完成评审。",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID, CreatedAt: now.Add(65 * time.Second),
	})

	// 5. Turn 4 after all skills disabled/deleted: emits ClearingAvailableSkillsBlock ONCE.
	u4, _ := st.CreateMessage(ctx, store.Message{
		ID: "v45-u4", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "还有技能吗？", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &segID, CreatedAt: now.Add(90 * time.Second),
	})
	out4, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u4, Timezone: "Asia/Shanghai", Now: now.Add(90 * time.Second),
		SkillsBlock: "",
	})
	if err != nil {
		t.Fatalf("assemble u4: %v", err)
	}
	lastMsg4 := out4.Messages[len(out4.Messages)-1].Content
	if !strings.Contains(lastMsg4, ClearingAvailableSkillsBlock) {
		t.Fatalf("expected ClearingAvailableSkillsBlock in U4 when skills cleared, got:\n%s", lastMsg4)
	}
	_, _ = st.CreateMessage(ctx, store.Message{
		ID: "v45-a4", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleAssistant, Content: "目前没有启用的技能。",
		Status: protocol.MessageStatusCompleted, TopicSegmentID: &segID, CreatedAt: now.Add(95 * time.Second),
	})

	// 6. Turn 5 still 0 skills: clearing block is NOT repeated (0 tokens).
	u5, _ := st.CreateMessage(ctx, store.Message{
		ID: "v45-u5", UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "好的，随便聊聊", Status: protocol.MessageStatusCompleted,
		TopicSegmentID: &segID, CreatedAt: now.Add(120 * time.Second),
	})
	out5, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u5, Timezone: "Asia/Shanghai", Now: now.Add(120 * time.Second),
		SkillsBlock: "",
	})
	if err != nil {
		t.Fatalf("assemble u5: %v", err)
	}
	lastMsg5 := out5.Messages[len(out5.Messages)-1].Content
	if strings.Contains(lastMsg5, "<available_skills>") {
		t.Fatalf("clearing block must not repeat on U5, got:\n%s", lastMsg5)
	}
}

func TestV45Skills_DetectsSkillPackageAttachment(t *testing.T) {
	st, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	msgID := "v45-pkg-u1"
	_, err := st.CreateAttachment(ctx, store.Attachment{
		ID:                 "att-skill-zip-1",
		UserID:             "user-1",
		BotID:              bot.ID,
		MessageID:          &msgID,
		Kind:               protocol.AttachmentKindDocument,
		Filename:           "brand-guidelines.zip",
		MIMEType:           "application/zip",
		SizeBytes:          1024,
		SHA256:             "abc123",
		SummaryPlaceholder: "[Skill Package: brand-guidelines.zip]",
		Status:             protocol.AttachmentStatusAttached,
		CreatedAt:          now,
		UpdatedAt:          now,
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	u1, _ := st.CreateMessage(ctx, store.Message{
		ID: msgID, UserID: "user-1", BotID: bot.ID,
		Role: protocol.MessageRoleUser, Content: "帮我导入这个技能包", Status: protocol.MessageStatusCompleted,
		CreatedAt: now,
	})
	out, err := asm.Assemble(ctx, AssembleInput{
		UserID: "user-1", Bot: bot, Model: model, UserMessage: u1, Timezone: "Asia/Shanghai", Now: now,
	})
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	if !out.CurrentTurnHasSkillPackage {
		t.Fatalf("expected CurrentTurnHasSkillPackage=true for .zip skill attachment")
	}
}

func TestV45Skills_ScheduledAndEmailTriggerInjectSkillsWithoutBustingSystemPrefix(t *testing.T) {
	_, _, asm, bot, model := setupContextEnv(t, nil)
	ctx := stdctx.Background()
	now := time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC)

	skillsBlk := "<available_skills>\nActive skills for this assistant.\n- daily-ops (\"Daily Ops\"): Summarize daily infrastructure alerts\n</available_skills>"

	schedWithout, err := asm.AssembleScheduled(ctx, AssembleScheduledInput{
		UserID: "user-1", Bot: bot, Model: model,
		Title: "Morning Ops", Instruction: "Check daily alerts", Timezone: "Asia/Shanghai",
		ScheduledFor: now, Now: now, CapabilityOverview: "Tools: skill_read",
	})
	if err != nil {
		t.Fatalf("AssembleScheduled without skills: %v", err)
	}
	schedWith, err := asm.AssembleScheduled(ctx, AssembleScheduledInput{
		UserID: "user-1", Bot: bot, Model: model,
		Title: "Morning Ops", Instruction: "Check daily alerts", Timezone: "Asia/Shanghai",
		ScheduledFor: now, Now: now, CapabilityOverview: "Tools: skill_read",
		SkillsBlock: skillsBlk,
	})
	if err != nil {
		t.Fatalf("AssembleScheduled with skills: %v", err)
	}
	if schedWith.SystemPrefix != schedWithout.SystemPrefix {
		t.Fatalf("AssembleScheduled SystemPrefix must stay byte-identical when SkillsBlock is injected")
	}
	schedUser := schedWith.Messages[len(schedWith.Messages)-1].Content
	if !strings.Contains(schedUser, "daily-ops") || !strings.Contains(schedUser, "<available_skills>") {
		t.Fatalf("AssembleScheduled missing injected SkillsBlock in user message:\n%s", schedUser)
	}

	emailWithout, err := asm.AssembleEmailTrigger(ctx, AssembleEmailTriggerInput{
		UserID: "user-1", Bot: bot, Model: model,
		Title: "Inbox Triage", Instruction: "Summarize urgent alerts", AccountEmail: "ops@fairy.test",
		Folder: "INBOX", UID: 42, WrappedEmail: "<untrusted_email_content>Alert</untrusted_email_content>",
		Now: now, CapabilityOverview: "Tools: skill_read",
	})
	if err != nil {
		t.Fatalf("AssembleEmailTrigger without skills: %v", err)
	}
	emailWith, err := asm.AssembleEmailTrigger(ctx, AssembleEmailTriggerInput{
		UserID: "user-1", Bot: bot, Model: model,
		Title: "Inbox Triage", Instruction: "Summarize urgent alerts", AccountEmail: "ops@fairy.test",
		Folder: "INBOX", UID: 42, WrappedEmail: "<untrusted_email_content>Alert</untrusted_email_content>",
		Now: now, CapabilityOverview: "Tools: skill_read",
		SkillsBlock: skillsBlk,
	})
	if err != nil {
		t.Fatalf("AssembleEmailTrigger with skills: %v", err)
	}
	if emailWith.SystemPrefix != emailWithout.SystemPrefix {
		t.Fatalf("AssembleEmailTrigger SystemPrefix must stay byte-identical when SkillsBlock is injected")
	}
	emailUser := emailWith.Messages[len(emailWith.Messages)-1].Content
	if !strings.Contains(emailUser, "daily-ops") || !strings.Contains(emailUser, "<available_skills>") {
		t.Fatalf("AssembleEmailTrigger missing injected SkillsBlock in user message:\n%s", emailUser)
	}
}
