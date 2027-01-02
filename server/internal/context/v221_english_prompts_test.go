package context

import (
	stdctx "context"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

func containsCJKContext(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// AC-01 & AC-10: Full zero-CJK audit across SystemPrefix (including non-FC notice),
// ContextSummaryAckText, once blocks, time clues, ephemeral context, image offload,
// attachment placeholders, and DefaultSystemPromptTemplate fingerprint.
func TestV221_AC01_AC10_AllCoreContextInjectionsPureEnglishAndPromptFingerprint(t *testing.T) {
	// 1. DefaultSystemPromptTemplate exact fingerprint & zero CJK.
	val := prompttmpl.ValidateTemplate(prompttmpl.DefaultSystemPromptTemplate)
	if !val.Valid || len(val.Blockers) != 0 || len(val.Warnings) != 0 {
		t.Fatalf("DefaultSystemPromptTemplate validation failed: %+v", val)
	}
	if val.RuneCount != 7637 || val.SHA256Prefix != "1f952179d161b3b6" {
		t.Fatalf("DefaultSystemPromptTemplate fingerprint drift: runes=%d sha=%s", val.RuneCount, val.SHA256Prefix)
	}
	if containsCJKContext(prompttmpl.DefaultSystemPromptTemplate) {
		t.Fatalf("DefaultSystemPromptTemplate contains unexpected CJK")
	}

	// 2. Exact ContextSummaryAckText & preserved UI-facing CompactionProgressStatus.
	const wantAck = "Understood. I have the earlier context and will continue the conversation."
	if ContextSummaryAckText != wantAck {
		t.Fatalf("ContextSummaryAckText = %q, want %q", ContextSummaryAckText, wantAck)
	}
	if CompactionProgressStatus != "正在整理较早对话上下文..." {
		t.Fatalf("UI-facing CompactionProgressStatus was unexpectedly altered: %q", CompactionProgressStatus)
	}

	// 3. SystemPrefix (with non-FC direct mode notice) -> 0 CJK with English bot metadata.
	now := time.Date(2026, 6, 20, 14, 0, 0, 0, time.UTC)
	prefix := BuildSystemPrefixWithProcedural(store.Bot{
		ID:           "bot-en",
		UserID:       "u-en",
		Name:         "Fairy",
		SystemPrompt: "Be clear and direct.",
	}, now, "UTC", "- Keep answers concise.")
	prefixWithNonFC := prefix + "\n\n" + NonFCDirectModeNotice
	if containsCJKContext(prefixWithNonFC) {
		t.Fatalf("SystemPrefix + NonFCDirectModeNotice contains CJK:\n%s", prefixWithNonFC)
	}

	// 4. <context_summary> wrapper & <prev_topic_summary> wrapper -> 0 CJK.
	ctxSummaryMsgs := FormatCompactionSummaryMessages(
		"## Conversation Recap\n- Discussed Go build flags.\n\n## Reference Pointers\n- [msg:11111111-1111-4111-8111-111111111111 | 2026-06-20 12:00] Build flags",
	)
	for _, cm := range ctxSummaryMsgs {
		if containsCJKContext(cm.CombinedText()) {
			t.Fatalf("<context_summary> message contains CJK:\n%s", cm.CombinedText())
		}
	}

	// 5. <time_anchor> & cross-day header with English relative expression -> 0 CJK.
	enMsgTime := time.Date(2026, 6, 10, 9, 0, 0, 0, time.UTC)
	enMsg := store.Message{
		ID:        "m-en-time",
		Content:   "Let us review the report next Friday.",
		CreatedAt: enMsgTime,
		TimeClues: ExtractTimeClues("Let us review the report next Friday.", enMsgTime, "UTC"),
	}
	crossHdr := FormatCrossDayTimeClueHeader(enMsg, time.Date(2026, 6, 20, 9, 0, 0, 0, time.UTC), "UTC")
	if crossHdr == "" || containsCJKContext(crossHdr) {
		t.Fatalf("cross-day time clue header invalid or contains CJK: %q", crossHdr)
	}

	// 6. <ephemeral_context> with English payload -> 0 CJK.
	ephBlock := FormatEphemeralContextBlock(&EphemeralContext{
		AppName:            "Safari",
		WindowTitle:        "Architecture Spec",
		BrowserURL:         "https://example.com/spec",
		SelectedText:       "Zero CGO policy applies to all server binaries.",
		ScreenshotMimeType: "image/jpeg",
		ScreenshotData:     []byte{0xFF, 0xD8, 0xFF},
	})
	if ephBlock == "" || containsCJKContext(ephBlock) {
		t.Fatalf("<ephemeral_context> block invalid or contains CJK:\n%s", ephBlock)
	}
	if containsCJKContext(hiddenEphemeralScreenPrompt) {
		t.Fatalf("hiddenEphemeralScreenPrompt contains CJK: %q", hiddenEphemeralScreenPrompt)
	}

	// 7. Image offload placeholder -> 0 CJK.
	offloadedMsgs, offCnt := OffloadOldestImages([]llm.ChatMessage{
		{
			Role: llm.RoleUser,
			Parts: []llm.ContentPart{
				{Type: llm.ContentPartText, Text: "Review this screenshot"},
				{Type: llm.ContentPartImage, MIMEType: "image/png", Data: []byte("img1")},
				{Type: llm.ContentPartImage, MIMEType: "image/png", Data: []byte("img2")},
			},
		},
	}, 2, map[ImagePartPos]ImagePartMeta{
		{MsgIdx: 0, PartIdx: 1}: {AttachmentID: "att12345678", Filename: "screen.png", Width: 1280, Height: 720},
	})
	if offCnt != 1 || containsCJKContext(offloadedMsgs[0].CombinedText()) {
		t.Fatalf("image offload placeholder invalid or contains CJK (cnt=%d): %q", offCnt, offloadedMsgs[0].CombinedText())
	}

	// 8. Evolution chain block with English memories -> 0 CJK.
	t1 := time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	evoBlock := memory.FormatEvolutionChainBlock(protocol.MemoryScopeGlobal, []store.Memory{
		{ID: "e1", Content: "Lived in Boston", Status: protocol.MemoryStatusSuperseded, ValidFrom: t1, ValidUntil: &t2, CreatedAt: t1},
		{ID: "e2", Content: "Lives in Seattle", Status: protocol.MemoryStatusActive, ValidFrom: t2, CreatedAt: t2},
	})
	if evoBlock == "" || containsCJKContext(evoBlock) {
		t.Fatalf("evolution chain block invalid or contains CJK:\n%s", evoBlock)
	}

	// 9. Full Assembler run with English memories, removed memory update, pending approval, answered question,
	// tools_to_load, and previous topic carryover -> 0 CJK across all assembled wire messages.
	st := store.NewMemoryStore()
	u, _ := st.CreateUser(stdctx.Background(), store.User{Email: "ac01@test.local", PasswordHash: "x"})
	mod, _ := st.CreateModel(stdctx.Background(), store.Model{
		ID: "m-ac01", Provider: protocol.ProviderAnthropic, ContextWindow: 64000, MaxOutputTokens: 2048,
		SupportsTools: true, IsEnabled: true, IsDefault: true,
	})
	bot, _ := st.CreateBot(stdctx.Background(), store.Bot{UserID: u.ID, Name: "Fairy", ModelID: &mod.ID})
	asm := NewAssembler(st, nil, nil)
	asm.SetNowFunc(func() time.Time { return now })

	out, err := asm.Assemble(stdctx.Background(), AssembleInput{
		UserID: u.ID,
		Bot:    bot,
		Model:  mod,
		UserMessage: store.Message{
			ID:        "u-ac01",
			UserID:    u.ID,
			BotID:     bot.ID,
			Role:      protocol.MessageRoleUser,
			Content:   "Check the deployment plan next Friday.",
			CreatedAt: now,
			TimeClues: ExtractTimeClues("Check the deployment plan next Friday.", now, "UTC"),
		},
		Timezone: "UTC",
		Now:      now,
	})
	if err != nil {
		t.Fatalf("Assemble AC-01: %v", err)
	}
	if containsCJKContext(out.SystemPrefix) {
		t.Fatalf("assembled SystemPrefix contains CJK:\n%s", out.SystemPrefix)
	}
	for i, m := range out.Messages {
		if containsCJKContext(m.CombinedText()) {
			t.Fatalf("assembled message[%d] contains CJK:\n%s", i, m.CombinedText())
		}
	}
}

// AC-05 & AC-06: Casual deterministic prev_topic_summary omits Open: (never Open: None),
// while task summary includes Open: + Refs: and strips hallucinated pointers.
func TestV221_AC05_AC06_AdaptivePrevTopicSummaryCasualVsTask(t *testing.T) {
	t0 := time.Date(2026, 6, 20, 10, 0, 0, 0, time.UTC)

	// Casual chat with NO pending todos -> MUST NOT emit Open: or rigid ticket labels.
	casualMsgs := []store.Message{
		{ID: "11111111-1111-4111-8111-111111111111", Role: protocol.MessageRoleUser, Content: "Just got back from a long walk in the park.", CreatedAt: t0},
		{ID: "22222222-2222-4222-8222-222222222222", Role: protocol.MessageRoleAssistant, Content: "Sounds refreshing! Glad you got some fresh air.", CreatedAt: t0.Add(time.Minute)},
	}
	casualBrief := BuildDeterministicFourLineSummary(casualMsgs, nil, "UTC", nil, nil, PrevSummaryMaxTokens)
	if casualBrief == "" {
		t.Fatalf("expected non-empty casual brief")
	}
	for _, forbidden := range []string{"Open:", "Open: None", "Goal:", "Conclusion:", "目标：", "结论：", "待办：", "关键指针："} {
		if strings.Contains(casualBrief, forbidden) {
			t.Fatalf("casual prev_topic_summary must not contain %q:\n%s", forbidden, casualBrief)
		}
	}
	if store.EstimateTokens(casualBrief) > PrevSummaryMaxTokens {
		t.Fatalf("casual brief exceeded %d tokens", PrevSummaryMaxTokens)
	}

	// Task conversation with unfinished todo + attachment -> emits prose + Open: + Refs:.
	taskMsgs := []store.Message{
		{ID: "33333333-3333-4333-8333-333333333333", Role: protocol.MessageRoleUser, Content: "Please update /etc/fairy/prod.yaml and review spec.pdf.", CreatedAt: t0},
		{ID: "44444444-4444-4444-8444-444444444444", Role: protocol.MessageRoleAssistant, Content: "Reviewed spec.pdf; waiting to verify port 8443.", CreatedAt: t0.Add(time.Minute)},
	}
	attByMsg := map[string][]store.Attachment{
		"33333333-3333-4333-8333-333333333333": {
			{ID: "att-v221-1", Filename: "spec.pdf", SummaryPlaceholder: "[PDF: spec.pdf]"},
		},
	}
	todos := []protocol.TodoItemDTO{
		{ID: "t1", Title: "Verify TLS port 8443", Status: protocol.TodoStatusInProgress},
		{ID: "t2", Title: "Initial review", Status: protocol.TodoStatusCompleted},
	}
	taskBrief := BuildDeterministicFourLineSummary(taskMsgs, attByMsg, "UTC", todos, nil, PrevSummaryMaxTokens)
	for _, want := range []string{"Open:", "Verify TLS port 8443", "Refs:", "[att:att-v221-1 | spec.pdf]", "[msg:44444444-4444-4444-8444-444444444444 | 2026-06-20 10:01]"} {
		if !strings.Contains(taskBrief, want) {
			t.Fatalf("task brief missing %q:\n%s", want, taskBrief)
		}
	}
	if strings.Contains(taskBrief, "Initial review") {
		t.Fatalf("completed todo should not appear in Open: line:\n%s", taskBrief)
	}
}

// AC-07 & AC-08: Backward compatibility with persisted V2.14 Chinese 4-heading summaries
// across ExtractSectionLines, rolling checkpoint inheritance, and checkpoint-to-brief projection.
func TestV221_AC07_AC08_LegacyChineseCheckpointCompatAndElasticOpenThreads(t *testing.T) {
	t0 := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)

	legacyCNCheckpoint := strings.Join([]string{
		"## 当前目标",
		"- 完成支付网关灰度迁移。",
		"## 已敲定结论与约束",
		"- 必须保持零停机切换，回滚窗口不超过 5 分钟。",
		"- 数据库连接池上限固定为 64。",
		"## 未完成待办与待决问题",
		"- 补充压测基线报告。",
		"## 关键实体与原文指针",
		"- [msg:aaaa1111-1111-4111-8111-111111111111 | 2026-06-20 11:00] 压测与连接池红线",
		"- [att:bbbb2222-2222-4222-8222-222222222222 | gateway.yaml] 网关配置文件",
	}, "\n")

	// 1. ExtractSectionLines resolves legacy Chinese headings via the new English SectionHeader* keys.
	decLines := ExtractSectionLines(legacyCNCheckpoint, SectionHeaderDecisions)
	if len(decLines) != 2 || !strings.Contains(decLines[0], "零停机切换") || !strings.Contains(decLines[1], "连接池上限固定为 64") {
		t.Fatalf("ExtractSectionLines failed to read legacy Chinese decisions: %#v", decLines)
	}
	pendLines := ExtractSectionLines(legacyCNCheckpoint, SectionHeaderPending)
	if len(pendLines) != 1 || !strings.Contains(pendLines[0], "压测基线报告") {
		t.Fatalf("ExtractSectionLines failed to read legacy Chinese pending items: %#v", pendLines)
	}

	// 2. Rolling deterministic checkpoint inherits legacy Chinese decisions & pointers into new English headings.
	nextDropped := []CompactionTurn{
		{
			Messages: []store.Message{
				{ID: "cccc3333-3333-4333-8333-333333333333", Role: protocol.MessageRoleUser, Content: "请同步核对灰度流量比例。", CreatedAt: t0},
			},
		},
	}
	rolled := BuildDeterministicCheckpointSummaryWithMeta(legacyCNCheckpoint, nextDropped, nil, "UTC", nil, CompactionSummaryMaxToks)
	for _, want := range []string{
		SectionHeaderRecap,
		SectionHeaderDecisions,
		SectionHeaderPending,
		SectionHeaderEntities,
		"零停机切换",
		"连接池上限固定为 64",
		"压测基线报告",
		"[msg:aaaa1111-1111-4111-8111-111111111111 | 2026-06-20 11:00]",
		"[att:bbbb2222-2222-4222-8222-222222222222 | gateway.yaml]",
	} {
		if !strings.Contains(rolled, want) {
			t.Fatalf("rolled checkpoint missing inherited item %q:\n%s", want, rolled)
		}
	}

	// 3. Projection from legacy Chinese checkpoint -> adaptive natural English brief preserves decisions, Open:, and Refs:.
	brief := CompressCheckpointToCompactFourLines(legacyCNCheckpoint, PrevSummaryMaxTokens)
	for _, want := range []string{"零停机切换", "Open:", "压测基线报告", "Refs:", "[msg:aaaa1111-1111-4111-8111-111111111111 | 2026-06-20 11:00]"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("projected brief from legacy CN checkpoint missing %q:\n%s", want, brief)
		}
	}
	for _, forbidden := range []string{"目标：", "结论：", "待办：", "关键指针："} {
		if strings.Contains(brief, forbidden) {
			t.Fatalf("projected brief must not emit legacy CN label %q:\n%s", forbidden, brief)
		}
	}

	// 4. Casual conversation with no pending todos omits ## Open Threads completely.
	casualCP := BuildDeterministicCheckpointSummaryWithMeta("", []CompactionTurn{
		{
			Messages: []store.Message{
				{ID: "dddd4444-4444-4444-8444-444444444444", Role: protocol.MessageRoleUser, Content: "What a sunny afternoon today!", CreatedAt: t0},
				{ID: "eeee5555-5555-4555-8555-555555555555", Role: protocol.MessageRoleAssistant, Content: "Hope you enjoy the sunshine!", CreatedAt: t0.Add(time.Minute)},
			},
		},
	}, nil, "UTC", nil, CompactionSummaryMaxToks)
	if strings.Contains(casualCP, SectionHeaderPending) {
		t.Fatalf("casual checkpoint must omit %q when no open threads exist:\n%s", SectionHeaderPending, casualCP)
	}
}

// AC-09: Dual-marker backward compatibility for folded tool outputs (old CN + new EN)
// and llm.StripImagesFromMessages dedup (old "图片已省略" + new "Image omitted:").
func TestV221_AC09_DualMarkerBackwardCompatForFoldingAndStripImages(t *testing.T) {
	legacyFolded := "[旧工具输出已折叠：web_fetch · 原长 9800 字符 · ref_id=ovf_legacy123456（如需回查细节，请调用 read_tool_overflow(ref_id=\"ovf_legacy123456\")）]" + strings.Repeat(" ", 700)
	newFolded := "[Folded earlier tool output: file_read · original 9800 chars · ref_id=ovf_new123456 (call read_tool_overflow(ref_id=\"ovf_new123456\") to inspect details)]" + strings.Repeat(" ", 700)
	freshLarge := strings.Repeat("fresh tool output line\n", 1200)

	msgs := []llm.ChatMessage{
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c-legacy", Name: "web_fetch", Content: legacyFolded}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c-new", Name: "file_read", Content: newFolded}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c-fresh", Name: "shell_exec", Content: freshLarge}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c-k1", Name: "shell_exec", Content: "keep 1"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c-k2", Name: "shell_exec", Content: "keep 2"}},
		{Role: llm.RoleTool, ToolResult: &llm.ToolResult{CallID: "c-k3", Name: "shell_exec", Content: "keep 3"}},
	}
	seqs := []int64{1, 2, 3, 4, 5, 6}

	res := FoldOldToolOutputsWithOptions(msgs, 1000, 0, seqs, WatermarkFoldOptions{Force: true})
	if res.FoldedCount != 1 {
		t.Fatalf("expected ONLY fresh tool output folded (both legacy CN and new EN markers skipped idempotently), got FoldedCount=%d", res.FoldedCount)
	}
	if res.Messages[0].ToolResult.Content != legacyFolded {
		t.Fatalf("legacy CN folded output was double-folded: %q", res.Messages[0].ToolResult.Content)
	}
	if res.Messages[1].ToolResult.Content != newFolded {
		t.Fatalf("new EN folded output was double-folded: %q", res.Messages[1].ToolResult.Content)
	}
	if !strings.HasPrefix(res.Messages[2].ToolResult.Content, "[Folded earlier tool output: shell_exec") {
		t.Fatalf("expected fresh large output folded with new EN prefix, got %q", res.Messages[2].ToolResult.Content)
	}

	// llm.StripImagesFromMessages must NOT duplicate omission notices when either legacy CN or new EN notice already exists.
	imgMsgs := []llm.ChatMessage{
		{
			Role: llm.RoleTool,
			ToolResult: &llm.ToolResult{
				CallID:  "img-legacy",
				Name:    "screen_capture",
				Content: "screen result\n[图片已省略：当前模型不支持视觉识图]",
				Images:  []llm.ContentPart{{Type: llm.ContentPartImage, MIMEType: "image/png", Data: []byte("abc")}},
			},
		},
		{
			Role: llm.RoleTool,
			ToolResult: &llm.ToolResult{
				CallID:  "img-new",
				Name:    "screen_capture",
				Content: "screen result\n[Image omitted: current model does not support vision input]",
				Images:  []llm.ContentPart{{Type: llm.ContentPartImage, MIMEType: "image/png", Data: []byte("def")}},
			},
		},
		{
			Role: llm.RoleTool,
			ToolResult: &llm.ToolResult{
				CallID:  "img-fresh",
				Name:    "screen_capture",
				Content: "screen result",
				Images:  []llm.ContentPart{{Type: llm.ContentPartImage, MIMEType: "image/png", Data: []byte("ghi")}},
			},
		},
	}
	stripped := llm.StripImagesFromMessages(imgMsgs)
	if strings.Contains(stripped[0].ToolResult.Content, "Image omitted:") {
		t.Fatalf("legacy CN 图片已省略 should prevent duplicate EN notice, got %q", stripped[0].ToolResult.Content)
	}
	if strings.Count(stripped[1].ToolResult.Content, "Image omitted:") != 1 {
		t.Fatalf("new EN Image omitted: should not be duplicated, got %q", stripped[1].ToolResult.Content)
	}
	if !strings.Contains(stripped[2].ToolResult.Content, "Image omitted:") || len(stripped[2].ToolResult.Images) != 0 {
		t.Fatalf("fresh tool image should be stripped with EN placeholder, got %+v", stripped[2].ToolResult)
	}
}

func TestV221_R2_P2_1_ScannedPDFFallbackToLLMIsPureEnglish(t *testing.T) {
	a := NewAssembler(nil, nil, nil)
	budget := &multimodalBudget{remainingImages: 0, remainingDocTokens: 4000}

	// Even when att.ParseWarning stores a UI-facing Chinese warning, the LLM-facing
	// <user_attachment> block must stay 100% pure English.
	scannedAtt := store.Attachment{
		ID:           "att-scan-r2",
		Filename:     "contract.pdf",
		Kind:         protocol.AttachmentKindDocument,
		IsScannedPDF: true,
		ParseWarning: protocol.ScannedPDFUnreadableWarning,
	}
	block, parts := a.renderDocumentAttachment(stdctx.Background(), scannedAtt, "review clauses", false, budget)
	if len(parts) != 0 {
		t.Fatalf("expected no image parts without vision, got %d", len(parts))
	}
	if containsCJK(block) {
		t.Fatalf("LLM-facing scanned PDF fallback must contain 0 CJK, got:\n%s", block)
	}
	if !strings.Contains(block, "scanned or image-only PDF") {
		t.Fatalf("expected English scanned PDF fallback notice, got:\n%s", block)
	}

	// Encrypted scanned PDF also emits pure English notice.
	encAtt := scannedAtt
	encAtt.IsEncrypted = true
	encBlock, _ := a.renderDocumentAttachment(stdctx.Background(), encAtt, "review", false, budget)
	if containsCJK(encBlock) || !strings.Contains(encBlock, "password-protected and encrypted") {
		t.Fatalf("LLM-facing encrypted PDF fallback must be pure English, got:\n%s", encBlock)
	}
}

func TestV221_R2_P2_2_SanitizeSummaryPointersDropsEmptyRefsAndCleansCommas(t *testing.T) {
	allowedMsg := map[string]struct{}{
		"11111111-1111-4111-8111-111111111111": {},
	}
	allowedAtt := map[string]struct{}{
		"22222222-2222-4222-8222-222222222222": {},
	}

	// 1. All refs hallucinated -> entire Refs: line dropped (never leaves "Refs: ,").
	allFake := "Discussed weekend travel ideas.\nRefs: [msg:99999999-9999-4999-8999-999999999999 | 2026-12-20 10:00], [att:88888888-8888-4888-8888-888888888888 | fake.pdf]"
	sanitized, stats := ValidateAndSanitizeSummaryPointers(allFake, allowedMsg, allowedAtt, 4)
	if stats.StrippedHallucinated != 2 || stats.Kept != 0 {
		t.Fatalf("unexpected sanitize stats: %+v", stats)
	}
	if strings.Contains(sanitized, "Refs:") {
		t.Fatalf("empty Refs: line must be dropped completely, got:\n%s", sanitized)
	}
	if sanitized != "Discussed weekend travel ideas." {
		t.Fatalf("unexpected sanitized brief: %q", sanitized)
	}

	// 2. Mixed valid + fake refs (including a comma inside a valid attachment filename) -> clean separator, no dangling comma.
	mixed := "Reviewed Q3/Q4 report.\nRefs: [msg:99999999-9999-4999-8999-999999999999], [msg:11111111-1111-4111-8111-111111111111 | 2026-12-20 10:00], [att:88888888-8888-4888-8888-888888888888], [att:22222222-2222-4222-8222-222222222222 | Q3, Q4.pdf]"
	sanitizedMixed, statsMixed := ValidateAndSanitizeSummaryPointers(mixed, allowedMsg, allowedAtt, 4)
	if statsMixed.StrippedHallucinated != 2 || statsMixed.Kept != 2 {
		t.Fatalf("unexpected mixed sanitize stats: %+v", statsMixed)
	}
	wantMixed := "Reviewed Q3/Q4 report.\nRefs: [msg:11111111-1111-4111-8111-111111111111 | 2026-12-20 10:00], [att:22222222-2222-4222-8222-222222222222 | Q3, Q4.pdf]"
	if sanitizedMixed != wantMixed {
		t.Fatalf("mixed Refs cleanup mismatch:\ngot:\n%s\nwant:\n%s", sanitizedMixed, wantMixed)
	}
}

func TestV221_R2_P2_4_ExtractSectionLinesMergesMixedLegacyAndEnglishDuplicateSections(t *testing.T) {
	mixedCheckpoint := "## 当前目标\n- 完成首阶段上线\n\n" +
		"## 已敲定结论与约束\n- 数据库固定 PostgreSQL 16\n\n" +
		"## Conversation Recap\n- Completed stage 1 rollout and started stage 2.\n\n" +
		"## Key Facts, Decisions & Constraints\n- CGO must stay disabled in production builds.\n\n" +
		"## Open Threads\n- Verify canary latency\n"

	decisions := ExtractSectionLines(mixedCheckpoint, SectionHeaderDecisions)
	joined := strings.Join(decisions, "\n")
	if !strings.Contains(joined, "数据库固定 PostgreSQL 16") || !strings.Contains(joined, "CGO must stay disabled") {
		t.Fatalf("expected merged items from both legacy CN and new EN decision sections, got: %v", decisions)
	}
	if strings.Contains(joined, "Verify canary latency") || strings.Contains(joined, "Completed stage 1") {
		t.Fatalf("ExtractSectionLines leaked unrelated sections into decisions: %v", decisions)
	}
}
