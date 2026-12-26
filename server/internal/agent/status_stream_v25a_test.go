package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
)

func feedOneByteAtATime(p *StatusTagParser, s string) {
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		p.Feed(string(b[i : i+1]))
	}
	p.Flush()
}

func TestStatusTagParserV25A_ThreeProtocolsAndByteSplits(t *testing.T) {
	t.Run("status_body_and_notification_1byte_split", func(t *testing.T) {
		var statuses []string
		var body strings.Builder
		var notif string

		p := NewStatusTagParser(
			false,
			func(d string) { body.WriteString(d) },
			func(s string) { statuses = append(statuses, s) },
		)
		p.SetOnNotification(func(n string) { notif = n })

		raw := "<fairy_status>正在核对今日服务器状态</fairy_status>\n今日检查发现磁盘占用已达 92%，请尽快清理日志。\n<fairy_notification>**磁盘告警**：主节点磁盘占用达 92%，请及时清理。</fairy_notification>"
		feedOneByteAtATime(p, raw)

		if len(statuses) != 1 || statuses[0] != "正在核对今日服务器状态" {
			t.Fatalf("unexpected statuses: %+v", statuses)
		}
		if strings.Contains(body.String(), "fairy_notification") || strings.Contains(body.String(), "fairy_status") {
			t.Fatalf("protocol tag leaked into body: %q", body.String())
		}
		if !strings.Contains(body.String(), "磁盘占用已达 92%") {
			t.Fatalf("expected body text intact, got %q", body.String())
		}
		if notif == "" || strings.Contains(notif, "**") {
			t.Fatalf("expected sanitized plain-text notification, got %q", notif)
		}
		if p.NotificationSummary() != notif {
			t.Fatalf("NotificationSummary mismatch: %q vs %q", p.NotificationSummary(), notif)
		}
		if p.SuppressedNoOutput() {
			t.Fatalf("expected SuppressedNoOutput=false for normal response")
		}
	})

	t.Run("silent_no_output_tag_suppresses_all_deltas", func(t *testing.T) {
		sentinels := []string{
			"<fairy_no_output/>",
			"  \n<fairy_status>正在巡检服务健康</fairy_status>\n  <fairy_no_output/>  ",
			"(no output)",
			"（无输出）",
			"没有输出",
			"nothing to report",
			"HEARTBEAT_OK",
			"\"HEARTBEAT_OK\"",
			"**(no output)**",
		}
		for _, tc := range sentinels {
			var body strings.Builder
			p := NewStatusTagParser(false, func(d string) { body.WriteString(d) }, nil)
			p.SetSilentIfNoChange(true)
			feedOneByteAtATime(p, tc)

			if !p.SuppressedNoOutput() {
				t.Fatalf("sentinel %q: expected SuppressedNoOutput=true", tc)
			}
			if body.Len() != 0 {
				t.Fatalf("sentinel %q: anti-flash violated, emitted body %q", tc, body.String())
			}
		}
	})

	t.Run("silent_mode_flushes_real_body_starting_like_sentinel", func(t *testing.T) {
		var body strings.Builder
		p := NewStatusTagParser(false, func(d string) { body.WriteString(d) }, nil)
		p.SetSilentIfNoChange(true)

		input := "(注意) 今天有 3 条新异常告警需要处理！"
		feedOneByteAtATime(p, input)

		if p.SuppressedNoOutput() {
			t.Fatalf("expected non-silent for real alert body")
		}
		if body.String() != input {
			t.Fatalf("expected exact body %q, got %q", input, body.String())
		}
	})

	t.Run("unclosed_or_oversized_notification_never_leaks", func(t *testing.T) {
		var body strings.Builder
		p := NewStatusTagParser(false, func(d string) { body.WriteString(d) }, nil)

		// Unclosed notification at EOF
		feedOneByteAtATime(p, "正文结论。<fairy_notification>未闭合的通知草稿")
		if strings.Contains(body.String(), "未闭合的通知草稿") || strings.Contains(body.String(), "fairy_notification") {
			t.Fatalf("unclosed notification leaked into body: %q", body.String())
		}

		// Oversized notification (>160 runes)
		var body2 strings.Builder
		p2 := NewStatusTagParser(false, func(d string) { body2.WriteString(d) }, nil)
		longNotif := strings.Repeat("长", 200)
		feedOneByteAtATime(p2, "简明回答。<fairy_notification>"+longNotif+"</fairy_notification>后续文本")
		if strings.Contains(body2.String(), "长长长") || strings.Contains(body2.String(), "fairy_notification") {
			t.Fatalf("oversized notification leaked into body: %q", body2.String())
		}
		if p2.NotificationSummary() != "" {
			t.Fatalf("expected oversized notification dropped, got %q", p2.NotificationSummary())
		}
	})
}

func TestSanitizeNotificationSummary(t *testing.T) {
	got := SanitizeNotificationSummary("好的，我来看一下：# **核心结论** 已完成 `部署` [链接](https://example.com) 并验证全部通过，系统目前运行非常稳定没有任何异常。")
	if strings.Contains(got, "**") || strings.Contains(got, "#") || strings.Contains(got, "https://") {
		t.Fatalf("expected markdown & URL stripped, got %q", got)
	}
	if strings.HasPrefix(got, "好的") {
		t.Fatalf("expected filler opener stripped, got %q", got)
	}
	if len([]rune(got)) > MaxNotifSummaryRunes {
		t.Fatalf("expected <= %d runes, got %d (%q)", MaxNotifSummaryRunes, len([]rune(got)), got)
	}
}

func TestStatusTagParserV25A_WrappedNoOutputTag(t *testing.T) {
	// B-P1-1: Wrapped <fairy_no_output/> forms must be suppressed without anti-flash body leakage.
	cases := []string{
		"`<fairy_no_output/>`",
		"\"<fairy_no_output/>\"",
		"**<fairy_no_output/>**",
		"'<fairy_no_output/>'",
		"  `<fairy_no_output/>`  \n",
		"<fairy_status>正在巡检</fairy_status>\n`<fairy_no_output/>`",
	}
	for _, tc := range cases {
		var body strings.Builder
		p := NewStatusTagParser(false, func(d string) { body.WriteString(d) }, nil)
		p.SetSilentIfNoChange(true)
		feedOneByteAtATime(p, tc)
		if !p.SuppressedNoOutput() {
			t.Fatalf("case %q: expected SuppressedNoOutput=true", tc)
		}
		if body.Len() != 0 {
			t.Fatalf("case %q: expected 0 emitted body bytes, got %q", tc, body.String())
		}
	}
}

func TestStatusTagParserV25A_TrailingAlertRevokesSilent(t *testing.T) {
	// B-P1-2: Trailing real alert content after <fairy_no_output/> MUST revoke silent suppression and emit the alert!
	cases := []struct {
		raw      string
		wantSub  string
	}{
		{"<fairy_no_output/> 实际上主库连接池已耗尽", "主库连接池已耗尽"},
		{"\"<fairy_no_output/>\" 警告：磁盘满", "警告：磁盘满"},
		{"`<fairy_no_output/>`\n发现 2 个高危异常", "发现 2 个高危异常"},
	}
	for _, tc := range cases {
		var body strings.Builder
		p := NewStatusTagParser(false, func(d string) { body.WriteString(d) }, nil)
		p.SetSilentIfNoChange(true)
		feedOneByteAtATime(p, tc.raw)
		if p.SuppressedNoOutput() {
			t.Fatalf("case %q: expected SuppressedNoOutput=false when trailing alert exists", tc.raw)
		}
		if !strings.Contains(body.String(), tc.wantSub) {
			t.Fatalf("case %q: expected trailing alert %q in body, got %q", tc.raw, tc.wantSub, body.String())
		}
		if strings.Contains(body.String(), "fairy_no_output") {
			t.Fatalf("case %q: tag leaked into body: %q", tc.raw, body.String())
		}
	}
}

func TestTurnExecutor_SilentModeEmptyResponseNotSuppressed(t *testing.T) {
	// B-P1-3: An empty/truncated LLM turn without an explicit no-output sentinel must NOT be marked SuppressedNoOutput.
	fakeLLM := llm.NewFakeProvider(llm.FakeStreamStep{
		Chunks: []string{""},
		Usage:  llm.TokenUsage{InputTokens: 50, OutputTokens: 0},
	})
	exec := NewTurnExecutor(fakeLLM, NewToolRegistry(), nil)
	res, err := exec.Execute(context.Background(), TurnRequest{
		ExecCtx: ExecutionContext{
			UserID:           "u-empty-silent",
			BotID:            "b-empty-silent",
			Model:            store.Model{ID: "m1", ProviderModelID: "fake-model"},
			SilentIfNoChange: true,
		},
		Messages: []llm.ChatMessage{{Role: llm.RoleUser, Content: "巡检"}},
		MaxSteps: 2,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.SuppressedNoOutput {
		t.Fatalf("expected SuppressedNoOutput=false for empty response without explicit no-output sentinel")
	}
}

func TestBuildSSEErrorPayload_RateLimitTextExtractsRetryAfter(t *testing.T) {
	// B-P2-7: Plain rate-limit error text (not *llm.RateLimitError) must still extract retry_after_at.
	payload := buildSSEErrorPayload(errors.New("429 Too Many Requests: please try again in 90s"))
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var decoded struct {
		RateLimited  bool   `json:"rate_limited"`
		RetryAfterAt string `json:"retry_after_at"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if !decoded.RateLimited {
		t.Fatalf("expected rate_limited=true, got %s", string(raw))
	}
	if decoded.RetryAfterAt == "" {
		t.Fatalf("expected non-empty retry_after_at extracted from text, got %s", string(raw))
	}
}
