package push

import (
	"strings"
	"testing"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestEmailSendApprovalPushFormatting(t *testing.T) {
	approval := protocol.ToolApprovalDTO{
		ID:         "appr-1",
		ToolName:   "email_send",
		HumanTitle: "发送邮件",
		HumanFields: []protocol.ToolApprovalFieldDTO{
			{Label: "收件人", Value: "alice@example.com"},
			{Label: "主题", Value: "Confidential Project"},
			{Label: "正文", Value: "Secret token sk-1234567890abcdef", Expandable: true},
		},
		UIMeta: map[string]any{
			"recipient_summary": "alice@example.com (+1)",
		},
	}

	zhTitle := FormatApprovalPushTitleForLocale("Fairy", approval, "zh-CN")
	if zhTitle != "Fairy 需要你的确认" {
		t.Fatalf("unexpected zh title: %q", zhTitle)
	}
	zhBody := FormatApprovalPushBodyForLocale(approval, "zh-CN")
	if zhBody != "待发送邮件给 alice@example.com (+1)" {
		t.Fatalf("unexpected zh body: %q", zhBody)
	}
	if strings.Contains(zhBody, "sk-1234567890abcdef") || strings.Contains(zhBody, "Confidential") {
		t.Fatalf("push body leaked email content: %q", zhBody)
	}

	enTitle := FormatApprovalPushTitleForLocale("Fairy", approval, "en")
	if enTitle != "Fairy needs your confirmation" {
		t.Fatalf("unexpected en title: %q", enTitle)
	}
	enBody := FormatApprovalPushBodyForLocale(approval, "en")
	if enBody != "Ready to send email to alice@example.com (+1)" {
		t.Fatalf("unexpected en body: %q", enBody)
	}
}
