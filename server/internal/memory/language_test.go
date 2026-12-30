package memory

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestV221_DetectPrimaryMemoryLanguage_AndCodePathImmunity(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{
			name: "pure_chinese",
			text: "我目前住在上海，偏好后端用 Go 语言开发，不要使用 CGO。",
			want: "Chinese",
		},
		{
			name: "chinese_with_heavy_paths_urls_and_fenced_code",
			text: "请记住我的配置文件在 ~/Library/Application Support/Fairy/config.json，仓库地址是 https://github.com/eloxt/fairy-server/blob/main/server/internal/memory/sleep.go，数据库用 PostgreSQL：\n```go\nfunc BuildConnectionPool(dsn string, maxOpenConns int) (*sql.DB, error) {\n\treturn sql.Open(\"pgx\", dsn)\n}\n```\n平时开发请默认走 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64` 交叉编译。",
			want: "Chinese",
		},
		{
			name: "pure_english",
			text: "I live in San Francisco and prefer concise Go code without external dependencies.",
			want: "",
		},
		{
			name: "english_with_small_chinese_quote",
			text: "Please translate the greeting 你好 into a longer English paragraph explaining cultural nuances and etiquette.",
			want: "",
		},
		{
			name: "japanese_with_kana",
			text: "私は東京に住んでいて、毎日コーヒーを飲みます。",
			want: "Japanese",
		},
		{
			name: "korean_with_hangul",
			text: "저는 서울에 살고 있으며 Go 언어를 선호합니다.",
			want: "Korean",
		},
		{
			name: "code_only",
			text: "```go\npackage main\nfunc main() { println(\"hello\") }\n```",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectPrimaryMemoryLanguage(tc.text); got != tc.want {
				t.Fatalf("DetectPrimaryMemoryLanguage() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestV221_DetectMemoriesMajorityLanguage_AndDirectives(t *testing.T) {
	cnMemories := []string{
		"用户使用 macOS 和 PostgreSQL 16 进行本地开发",
		"项目配置文件路径为 ~/Library/Application Support/Fairy/config.json",
		"喜欢简洁直接的回复风格",
	}
	if got := DetectMemoriesMajorityLanguage(cnMemories); got != "Chinese" {
		t.Fatalf("expected Chinese majority, got %q", got)
	}

	enMemories := []string{
		"User lives in Seattle and works on distributed systems.",
		"Prefers concise bullet summaries without greetings.",
	}
	if got := DetectMemoriesMajorityLanguage(enMemories); got != "" {
		t.Fatalf("expected empty majority language for English memories, got %q", got)
	}

	extDir := MemoryExtractionLanguageDirective("Chinese")
	if !strings.Contains(extDir, "LANGUAGE: The user writes in Chinese.") || !strings.Contains(extDir, "NOT English") {
		t.Fatalf("unexpected extraction language directive: %q", extDir)
	}
	if MemoryExtractionLanguageDirective("") != "" {
		t.Fatalf("expected empty extraction directive for empty lang")
	}

	sleepDir := SleepSynthesisLanguageDirective("Chinese")
	if !strings.Contains(sleepDir, "LANGUAGE: The source memories are written in Chinese.") || !strings.Contains(sleepDir, "NOT English") {
		t.Fatalf("unexpected sleep synthesis language directive: %q", sleepDir)
	}
	if SleepSynthesisLanguageDirective("") != "" {
		t.Fatalf("expected empty sleep directive for empty lang")
	}
}

func TestV221_AC12_SleepSynthesisInjectsLanguageDirectiveForChineseAndOmitsForEnglish(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 20, 3, 0, 0, 0, time.UTC)

	runSleepCase := func(t *testing.T, mem1Content, mem2Content, mergedContent string) (capturedSys string, capturedUser string) {
		t.Helper()
		st := store.NewMemoryStore()
		u, err := st.CreateUser(ctx, store.User{Email: "sleep-lang@test.local", PasswordHash: "x", Status: protocol.UserStatusActive})
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		mod, err := st.CreateModel(ctx, store.Model{
			ID:              "m-sleep-lang",
			Provider:        protocol.ProviderAnthropic,
			ProviderModelID: "claude-sonnet-4",
			DisplayName:     "SleepModel",
			ContextWindow:   64000,
			MaxOutputTokens: 2048,
			IsEnabled:       true,
			IsDefault:       true,
		})
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		_ = mod

		// Create two semantically close memories (cosine ~0.85, inside [0.75, 0.90) so Layer 3 LLM runs).
		vec1 := []float32{1, 0, 0, 0, 0, 0, 0, 0}
		vec2 := []float32{0.84, 0.5425, 0, 0, 0, 0, 0, 0}

		m1, err := st.CreateMemory(ctx, store.Memory{
			UserID:     u.ID,
			Tier:       protocol.MemoryTierHot,
			Status:     protocol.MemoryStatusActive,
			MemoryKind: store.MemoryKindSemantic,
			Source:     protocol.MemorySourceAuto,
			Content:    mem1Content,
			Embedding:  vec1,
			ValidFrom:  now.Add(-48 * time.Hour),
			CreatedAt:  now.Add(-48 * time.Hour),
			UpdatedAt:  now.Add(-48 * time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateMemory m1: %v", err)
		}
		m2, err := st.CreateMemory(ctx, store.Memory{
			UserID:     u.ID,
			Tier:       protocol.MemoryTierHot,
			Status:     protocol.MemoryStatusActive,
			MemoryKind: store.MemoryKindSemantic,
			Source:     protocol.MemorySourceAuto,
			Content:    mem2Content,
			Embedding:  vec2,
			ValidFrom:  now.Add(-24 * time.Hour),
			CreatedAt:  now.Add(-24 * time.Hour),
			UpdatedAt:  now.Add(-24 * time.Hour),
		})
		if err != nil {
			t.Fatalf("CreateMemory m2: %v", err)
		}

		var mu sync.Mutex
		fp := llm.NewFakeProvider()
		fp.Handler = func(_ context.Context, req llm.StreamRequest, _ int) llm.FakeStreamStep {
			mu.Lock()
			capturedSys = req.SystemPrefix
			if len(req.Messages) > 0 {
				capturedUser = req.Messages[0].Content
			}
			mu.Unlock()
			resp := `{"actions":[{"op":"merge","source_ids":["` + m1.ID + `","` + m2.ID + `"],"content":"` + mergedContent + `","kind":"semantic"}]}`
			return llm.FakeStreamStep{
				Chunks: []string{resp},
				Usage:  llm.TokenUsage{InputTokens: 120, OutputTokens: 40},
			}
		}

		usageSvc := usage.NewService(st)
		router := llm.NewRouter(st, usageSvc, nil)
		router.RegisterProvider(protocol.ProviderAnthropic, fp)
		router.SetEmbedder(llm.NewFakeEmbedder(8))

		cons := NewSleepConsolidator(st, nil, router, usageSvc, nil)
		runRow, err := cons.RunForUser(ctx, u.ID, store.MemorySleepTriggerManual, now)
		if err != nil || runRow.Status != store.MemorySleepStatusCompleted {
			t.Fatalf("RunUser failed: status=%s err=%v", runRow.Status, err)
		}
		return capturedSys, capturedUser
	}

	// 1. Chinese source memories -> both system guardrail & explicit LANGUAGE: Chinese directive injected!
	cnSys, cnUser := runSleepCase(
		t,
		"用户日常使用 Go 语言和 PostgreSQL 开发服务端程序",
		"用户服务端开发要求禁用 CGO 且使用 PostgreSQL 作为主数据库",
		"用户使用 Go（禁用 CGO）和 PostgreSQL 开发服务端程序",
	)
	if !strings.Contains(cnSys, "preserve the original natural language of the source memories") {
		t.Fatalf("sleepSynthesisSystemPrompt missing language preservation rule:\n%s", cnSys)
	}
	if !strings.Contains(cnUser, "LANGUAGE: The source memories are written in Chinese.") {
		t.Fatalf("expected Chinese LANGUAGE directive in L3 user prompt, got:\n%s", cnUser)
	}

	// 2. English source memories -> system guardrail present, no CJK LANGUAGE directive appended.
	enSys, enUser := runSleepCase(
		t,
		"User builds backend services in Go with PostgreSQL",
		"User requires CGO disabled when building Go backend services",
		"User builds backend services in Go with CGO disabled and PostgreSQL",
	)
	if !strings.Contains(enSys, "preserve the original natural language of the source memories") {
		t.Fatalf("sleepSynthesisSystemPrompt missing language preservation rule")
	}
	if strings.Contains(enUser, "LANGUAGE: The source memories are written in") {
		t.Fatalf("did not expect CJK LANGUAGE directive for English source memories, got:\n%s", enUser)
	}
}

func TestV221_R2_P1_1_MajorityLanguageDoesNotLetMinorityChineseHijackEnglish(t *testing.T) {
	// 5 English + 1 Chinese -> must return "" (strict majority denominator includes non-CJK items).
	fiveEnOneCn := []string{
		"User prefers Go with PostgreSQL for backend APIs.",
		"User deploys production workloads on Linux arm64 containers.",
		"User dislikes verbose greetings in technical replies.",
		"User works in Pacific time zone.",
		"User tracks tasks in Linear.",
		"用户平时喜欢喝手冲黑咖啡",
	}
	if got := DetectMemoriesMajorityLanguage(fiveEnOneCn); got != "" {
		t.Fatalf("5 English + 1 Chinese must return empty lang, got %q", got)
	}

	// 5 Chinese + 1 English -> strict Chinese majority -> "Chinese".
	fiveCnOneEn := []string{
		"用户目前常驻上海从事后端研发",
		"用户偏好使用 Go 语言且禁用 CGO",
		"用户主数据库使用 PostgreSQL 16",
		"用户习惯在周五下午做周报复盘",
		"用户喜欢简洁直接的回复风格",
		"User keeps dotfiles in a private GitHub repository.",
	}
	if got := DetectMemoriesMajorityLanguage(fiveCnOneEn); got != "Chinese" {
		t.Fatalf("5 Chinese + 1 English must return Chinese, got %q", got)
	}

	// All English + small Chinese quote -> must return "".
	enWithQuote := []string{
		"User asked how to pronounce \"你好\" naturally.",
		"User is preparing a presentation for an international engineering summit.",
		"User prefers concise bullet summaries.",
	}
	if got := DetectMemoriesMajorityLanguage(enWithQuote); got != "" {
		t.Fatalf("all English + small Chinese quote must return empty lang, got %q", got)
	}
}

func TestV221_R2_P1_2_ExtractPureUserTextStripsV221EnglishTimeHeaders(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "v221_sent_on_header",
			raw:  "[Sent on 2026-12-20; resolved time references: \"next Friday\"=2026-12-25]\n下周五提醒我开会",
			want: "下周五提醒我开会",
		},
		{
			name: "v221_sent_date_header",
			raw:  "[sent_date=2026-12-20, time_clues: \"tomorrow\"=2026-12-21]\n明天下午三点见",
			want: "明天下午三点见",
		},
		{
			name: "legacy_cn_header",
			raw:  "[消息发送于 2026-12-20，时间线索：明天=2026-12-21]\n记得带充电器",
			want: "记得带充电器",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractPureUserText(tc.raw)
			if got != tc.want {
				t.Fatalf("ExtractPureUserText() = %q, want %q", got, tc.want)
			}
			// Stripping the long English header ensures short Chinese messages still detect as Chinese.
			if lang := DetectPrimaryMemoryLanguage(got); lang != "Chinese" {
				t.Fatalf("DetectPrimaryMemoryLanguage(%q) = %q, want Chinese", got, lang)
			}
		})
	}
}

func TestV221_R2_P2_3_IsCodeishTokenBoundaryPrecision(t *testing.T) {
	// Outer sentence punctuation on short English words must NOT cause them to be ignored as codeish.
	for _, tok := range []string{"Hi.", "Yes.", "OK.", "Go.", "(optional).", "\"hello\"!"} {
		if isCodeishToken(tok) {
			t.Fatalf("natural-language token %q should NOT be classified as codeish", tok)
		}
	}
	// Actual code/path/camelCase/PascalCase tokens MUST be classified as codeish.
	for _, tok := range []string{".env", "./run.sh", "foo.bar", "foo()", "foo(bar)", "camelCaseVar", "PascalCaseType", "DetectPrimaryMemoryLanguage", "snake_case_id", "[msg:123]"} {
		if !isCodeishToken(tok) {
			t.Fatalf("codeish token %q MUST be classified as codeish", tok)
		}
	}

	// Short punctuated English with a Chinese quote must NOT be misclassified as Chinese.
	if got := DetectPrimaryMemoryLanguage(`Yes. OK. Let's check "你好".`); got != "" {
		t.Fatalf("punctuated English with short Chinese quote misclassified as %q", got)
	}
	if got := DetectPrimaryMemoryLanguage(`Yes. OK. Go. Hi. Let's check "你好世界".`); got != "" {
		t.Fatalf("punctuated English with 4-char Chinese quote misclassified as %q", got)
	}

	// Chinese technical sentence with unbackticked camelCase / PascalCase identifiers must still detect as Chinese.
	if got := DetectPrimaryMemoryLanguage("请排查 DetectPrimaryMemoryLanguage 和 buildUserContextPrompt 以及 handleTopicCompact 的逻辑"); got != "Chinese" {
		t.Fatalf("Chinese technical sentence with camelCase/PascalCase identifiers = %q, want Chinese", got)
	}
}
