package chat

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func TestPreviewSnippet_StripsMarkdownAndProtectsBusinessContent(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "strips markdown formatting across headings lists links code and tables",
			in:   "## 汇总\n- [x] 检查 `allow_shell_exec` 与 [文档](https://example.com/a)\n| 项目 | 状态 |\n|---|---|\n| **API** | _OK_ |",
			want: "汇总 检查 allow_shell_exec 与 文档 项目 状态 API OK",
		},
		{
			name: "preserves business prefixes",
			in:   "[待回答] 请确认是否启用 foo_bar_baz",
			want: "[待回答] 请确认是否启用 foo_bar_baz",
		},
		{
			name: "preserves document prefix",
			in:   "[文档] spec.pdf",
			want: "[文档] spec.pdf",
		},
		{
			name: "preserves image prefix",
			in:   "[图片]",
			want: "[图片]",
		},
		{
			name: "preserves normal conversational opening",
			in:   "好的，我已经帮你整理了 **三点建议**。",
			want: "好的，我已经帮你整理了 三点建议。",
		},
		{
			name: "handles fenced code and html breaks",
			in:   "输出如下<br/>```go\nfmt.Println(\"ok\")\n```",
			want: `输出如下 fmt.Println("ok")`,
		},
		{
			name: "truncation strips markdown before 120-rune cut so no trailing fragments leak",
			in:   "**" + strings.Repeat("中", 118) + "** [详情](https://example.com/very-long-url) ```go\nfmt.Println()\n```",
			want: strings.Repeat("中", 118) + " 详...",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := previewSnippet(tc.in)
			if got != tc.want {
				t.Fatalf("previewSnippet(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
			if utf8.RuneCountInString(got) > 123 {
				t.Fatalf("expected truncated preview <= 123 runes (120 + '...'), got %d", utf8.RuneCountInString(got))
			}
		})
	}
}

func TestBuildMessagePreview_AttachmentsAndMarkdown(t *testing.T) {
	if got := buildMessagePreview("", []store.Attachment{{Kind: protocol.AttachmentKindImage}}); got != "[图片]" {
		t.Fatalf("expected [图片], got %q", got)
	}
	if got := buildMessagePreview("", []store.Attachment{{Kind: protocol.AttachmentKindDocument, Filename: "spec_v2.pdf"}}); got != "[文档] spec_v2.pdf" {
		t.Fatalf("expected [文档] spec_v2.pdf, got %q", got)
	}
	if got := buildMessagePreview("**请查收** `spec_v2.pdf`", []store.Attachment{{Kind: protocol.AttachmentKindDocument, Filename: "spec_v2.pdf"}}); got != "请查收 spec_v2.pdf" {
		t.Fatalf("expected stripped text preview, got %q", got)
	}
}
